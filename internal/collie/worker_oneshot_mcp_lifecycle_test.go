package collie

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lihuanyu0w0/collie/internal/nodetest"
)

// Generic, upstream-safe fixtures. All paths, worker names and machine labels
// are synthetic public examples; no real environment data is used.

func TestPaneMCPServerRecognizesAgentMemoryStandalone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		argv []string
		want bool
	}{
		{"node runtime with opt path", []string{"node", "/opt/mcp-tools/agentmemory/dist/standalone.mjs"}, true},
		{"absolute script as argv0", []string{"/opt/mcp-tools/agentmemory/dist/standalone.mjs"}, true},
		{"usr local share bundle", []string{"node", "/usr/local/share/mcp/agentmemory/dist/standalone.mjs"}, true},
		{"bun runtime js bundle", []string{"bun", "/srv/mcp/agentmemory/dist/standalone.js"}, true},
		{"cjs bundle", []string{"node", "/srv/mcp/agentmemory/dist/standalone.cjs"}, true},
		{"similar memory package but wrong leaf", []string{"node", "/opt/tools/memory/dist/standalone.mjs"}, false},
		{"agentmemory but not dist standalone", []string{"node", "/opt/agentmemory/dist/cli.mjs"}, false},
		{"standalone.mjs outside agentmemory/dist", []string{"node", "/opt/jobs/dist/standalone.mjs"}, false},
		{"plain unrelated node script", []string{"node", "/opt/tools/build.js"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := paneMCPServerArgv(normalizePaneArgv(tc.argv)); got != tc.want {
				t.Fatalf("paneMCPServerArgv(%q) = %v, want %v", tc.argv, got, tc.want)
			}
			if got := panePersistentHelper(tc.argv); got != tc.want {
				t.Fatalf("panePersistentHelper(%q) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
}

func TestPaneHasWorkDescendantAgentMemorySidecar(t *testing.T) {
	t.Parallel()
	srv := &Server{}
	info := PaneProcessInfo{
		ShellPID: 10, ForegroundGroupID: 20,
		ForegroundProcesses: []PaneProcess{{PID: 20, Name: "claude", Argv: []string{"claude"}}},
	}
	tree := []procTreeEntry{
		{PID: 20, PPID: 10, PGID: 20}, // agent TUI
		{PID: 30, PPID: 20, PGID: 20}, // resident agentmemory MCP bundle
	}
	args := map[int][]string{
		20: {"claude"},
		30: {"node", "/opt/mcp-tools/agentmemory/dist/standalone.mjs"},
	}
	if srv.paneHasWorkDescendant(info, "claude", tree, args) {
		t.Fatal("agent TUI with only the resident agentmemory MCP sidecar must be idle")
	}

	// A real job spawned directly by the agent must still count as work.
	withJob := append(append([]procTreeEntry(nil), tree...), procTreeEntry{PID: 40, PPID: 20, PGID: 40})
	jobArgs := map[int][]string{
		20: {"claude"},
		30: {"node", "/opt/mcp-tools/agentmemory/dist/standalone.mjs"},
		40: {"go", "test", "./..."},
	}
	if !srv.paneHasWorkDescendant(info, "claude", withJob, jobArgs) {
		t.Fatal("real go test job alongside the MCP sidecar must still count as work")
	}
}

func TestPaneHasWorkDescendantAgyRelayParentRestricted(t *testing.T) {
	t.Parallel()
	srv := &Server{}

	t.Run("relay under agy agent is idle", func(t *testing.T) {
		t.Parallel()
		info := PaneProcessInfo{
			ShellPID: 10, ForegroundGroupID: 20,
			ForegroundProcesses: []PaneProcess{{PID: 20, Name: "agy", Argv: []string{"/opt/agy/bin/agy", "--model", "demo"}}},
		}
		tree := []procTreeEntry{
			{PID: 20, PPID: 10, PGID: 20},
			{PID: 30, PPID: 20, PGID: 30}, // built-in agy-relay sidecar
		}
		args := map[int][]string{
			20: {"/opt/agy/bin/agy", "--model", "demo"},
			30: {"agy-relay"},
		}
		if srv.paneHasWorkDescendant(info, "agy", tree, args) {
			t.Fatal("agy-relay directly under the agy TUI must be treated as a persistent helper")
		}
	})

	t.Run("real job beneath relay still counts", func(t *testing.T) {
		t.Parallel()
		info := PaneProcessInfo{
			ShellPID: 10, ForegroundGroupID: 20,
			ForegroundProcesses: []PaneProcess{{PID: 20, Name: "agy", Argv: []string{"/opt/agy/bin/agy"}}},
		}
		tree := []procTreeEntry{
			{PID: 20, PPID: 10, PGID: 20},
			{PID: 30, PPID: 20, PGID: 30},
			{PID: 40, PPID: 30, PGID: 40},
		}
		args := map[int][]string{
			20: {"/opt/agy/bin/agy"},
			30: {"agy-relay"},
			40: {"python3", "-m", "pytest", "-q"},
		}
		if !srv.paneHasWorkDescendant(info, "agy", tree, args) {
			t.Fatal("real python job spawned under agy-relay must still count as work")
		}
	})

	t.Run("bare relay under a plain shell is still work", func(t *testing.T) {
		t.Parallel()
		info := PaneProcessInfo{ShellPID: 10, ForegroundGroupID: 20}
		tree := []procTreeEntry{
			{PID: 20, PPID: 10, PGID: 20}, // plain shell
			{PID: 30, PPID: 20, PGID: 30}, // agy-relay launched manually
		}
		args := map[int][]string{
			20: {"/bin/bash"},
			30: {"agy-relay"},
		}
		if !srv.paneHasWorkDescendant(info, "claude", tree, args) {
			t.Fatal("agy-relay without an agy agent ancestor must not be exempted")
		}
	})

	if panePersistentHelper([]string{"agy-relay"}) {
		t.Fatal("bare agy-relay argv must not be a global persistent helper (parent restriction)")
	}
}

func TestPaneHasWorkDescendantRealJobsNeverMissed(t *testing.T) {
	t.Parallel()
	srv := &Server{}
	jobs := [][]string{
		{"go", "test", "./..."},
		{"python", "run_pipeline.py"},
		{"python3", "-m", "pytest", "-q"},
		{"npm", "run", "build"},
		{"make", "-j4", "all"},
		{"curl", "-fsSL", "https://example.invalid/install.sh"},
		{"cargo", "build", "--release"},
		{"bash", "-c", "while true; do sleep 1; done"},
	}
	for _, job := range jobs {
		job := job
		t.Run(strings.Join(job, "_"), func(t *testing.T) {
			t.Parallel()
			info := PaneProcessInfo{
				ShellPID: 10, ForegroundGroupID: 20,
				ForegroundProcesses: []PaneProcess{{PID: 20, Name: "claude", Argv: []string{"claude"}}},
			}
			tree := []procTreeEntry{
				{PID: 20, PPID: 10, PGID: 20},
				{PID: 30, PPID: 20, PGID: 30}, // agentmemory helper
				{PID: 40, PPID: 20, PGID: 40}, // real job
			}
			args := map[int][]string{
				20: {"claude"},
				30: {"node", "/opt/mcp-tools/agentmemory/dist/standalone.mjs"},
				40: job,
			}
			if !srv.paneHasWorkDescendant(info, "claude", tree, args) {
				t.Fatalf("real background job %q was missed", job)
			}
		})
	}
}

func TestVerifyOneShotRetireAllowsWaitingReportedDone(t *testing.T) {
	_, sp := newWorkerGCTestEnv(t, &gcMockNode{}, nil)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

	newWaiting := func(name string, oneShot bool) *Worker {
		return &Worker{
			Name: name, Kind: "claude", Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "w1", Session: "sess-" + name,
			Status: workerStatusWaiting, OneShot: oneShot,
			ReportAt: now, LastReport: "all checks passed", CreatedAt: now.Add(-time.Hour),
		}
	}

	t.Run("oneshot waiting with matching report passes", func(t *testing.T) {
		w := newWaiting("worker-a", true)
		sp.st.Workers[w.Name] = w
		ref := sp.workerRefLocked(w)
		sp.workerOneShotGen = map[string]uint64{w.Name: ref.generation}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		got, ok := sp.verifyOneShotRetireLocked(ref, ref.generation, now, false, true)
		if !ok || got == nil || got.Name != w.Name {
			t.Fatalf("expected waiting oneshot to pass verify, ok=%v got=%+v", ok, got)
		}
	})

	t.Run("non-oneshot waiting pool rejected without done opt-in", func(t *testing.T) {
		w := newWaiting("pool-b", false)
		sp.st.Workers[w.Name] = w
		ref := sp.workerRefLocked(w)
		sp.workerOneShotGen = map[string]uint64{w.Name: ref.generation}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if _, ok := sp.verifyOneShotRetireLocked(ref, ref.generation, now, false, true); ok {
			t.Fatal("ordinary non-oneshot waiting pool must not enter oneshot retire")
		}
	})

	t.Run("non-oneshot waiting with report --done opt-in passes", func(t *testing.T) {
		w := newWaiting("done-c", false)
		sp.st.Workers[w.Name] = w
		sp.workerReportState = map[string]workerReportTrack{
			w.Name: {reportAt: now, oneShotDone: true},
		}
		ref := sp.workerRefLocked(w)
		sp.workerOneShotGen = map[string]uint64{w.Name: ref.generation}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if _, ok := sp.verifyOneShotRetireLocked(ref, ref.generation, now, false, true); !ok {
			t.Fatal("explicit report --done opt-in should allow waiting retire")
		}
	})

	t.Run("blocked report rejected", func(t *testing.T) {
		w := newWaiting("blocked-d", true)
		w.LastReport = "BLOCKED: need credentials"
		sp.st.Workers[w.Name] = w
		ref := sp.workerRefLocked(w)
		sp.workerOneShotGen = map[string]uint64{w.Name: ref.generation}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if _, ok := sp.verifyOneShotRetireLocked(ref, ref.generation, now, false, true); ok {
			t.Fatal("BLOCKED report must not retire")
		}
	})

	t.Run("post-report activity rejects", func(t *testing.T) {
		w := newWaiting("active-e", true)
		sp.st.Workers[w.Name] = w
		sp.gc.activity = map[string]time.Time{w.Name: now.Add(time.Minute)}
		ref := sp.workerRefLocked(w)
		sp.workerOneShotGen = map[string]uint64{w.Name: ref.generation}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if _, ok := sp.verifyOneShotRetireLocked(ref, ref.generation, now, false, true); ok {
			t.Fatal("post-report activity must veto retire")
		}
	})
}

func TestGCSelectsLongWaitingReportedOneShot(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	oldReport := now.Add(-defaultWorkerOneShotWaitingGC - time.Minute)
	recentReport := now.Add(-time.Minute)

	mkWorker := func(name string, mutate func(*Worker)) *Worker {
		w := &Worker{
			Name: name, Kind: "claude", Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "ws1", Session: "sess-" + name,
			Status: workerStatusWaiting, OneShot: true, CreatedBy: routerName,
			ReportAt: oldReport, LastReport: "done", CreatedAt: now.Add(-2 * time.Hour),
		}
		if mutate != nil {
			mutate(w)
		}
		return w
	}

	env := func(workers ...*Worker) (*Super, map[string]liveAgent) {
		_, sp := newWorkerGCTestEnv(t, &gcMockNode{}, nil)
		live := map[string]liveAgent{}
		for _, w := range workers {
			sp.st.Workers[w.Name] = w
			live[w.Name] = liveAgent{Pane: w.PaneID, Status: "done", Session: w.Session}
		}
		return sp, live
	}

	findRule := func(cands []workerGCCandidate, name string) (string, bool) {
		for _, c := range cands {
			if c.name == name {
				return c.rule, true
			}
		}
		return "", false
	}

	t.Run("old reported oneshot selected", func(t *testing.T) {
		w := mkWorker("worker-old", nil)
		sp, live := env(w)
		sp.mu.Lock()
		cands := sp.selectWorkerGCCandidatesLocked(live, map[string]bool{"": true}, now)
		sp.mu.Unlock()
		if rule, ok := findRule(cands, w.Name); !ok || rule != gcRuleOneShotWaiting {
			t.Fatalf("expected oneshot-waiting candidate, got rule=%q ok=%v cands=%+v", rule, ok, cands)
		}
	})

	t.Run("recent report not selected", func(t *testing.T) {
		w := mkWorker("worker-recent", func(x *Worker) { x.ReportAt = recentReport })
		sp, live := env(w)
		sp.mu.Lock()
		cands := sp.selectWorkerGCCandidatesLocked(live, map[string]bool{"": true}, now)
		sp.mu.Unlock()
		if _, ok := findRule(cands, w.Name); ok {
			t.Fatal("recently reported waiting oneshot must not enter the GC safety tier")
		}
	})

	t.Run("non-oneshot waiting pool preserved", func(t *testing.T) {
		w := mkWorker("pool-waiting", func(x *Worker) { x.OneShot = false })
		sp, live := env(w)
		sp.mu.Lock()
		cands := sp.selectWorkerGCCandidatesLocked(live, map[string]bool{"": true}, now)
		sp.mu.Unlock()
		if _, ok := findRule(cands, w.Name); ok {
			t.Fatal("non-oneshot waiting reuse pool must not be reclaimed by the safety net")
		}
	})

	t.Run("blocked report excluded", func(t *testing.T) {
		w := mkWorker("worker-blocked", func(x *Worker) { x.LastReport = "BLOCKED: waiting on input" })
		sp, live := env(w)
		sp.mu.Lock()
		cands := sp.selectWorkerGCCandidatesLocked(live, map[string]bool{"": true}, now)
		sp.mu.Unlock()
		if _, ok := findRule(cands, w.Name); ok {
			t.Fatal("BLOCKED-report oneshot must not be GC candidates")
		}
	})

	t.Run("live working excluded", func(t *testing.T) {
		w := mkWorker("worker-live", nil)
		_, sp := newWorkerGCTestEnv(t, &gcMockNode{}, nil)
		sp.st.Workers[w.Name] = w
		live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Status: "working", Session: w.Session}}
		sp.mu.Lock()
		cands := sp.selectWorkerGCCandidatesLocked(live, map[string]bool{"": true}, now)
		sp.mu.Unlock()
		if _, ok := findRule(cands, w.Name); ok {
			t.Fatal("worker whose agent is still working must not be reclaimed")
		}
	})
}

func TestGCSweepReclaimsStrandedWaitingOneShot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	reportAt := now.Add(-defaultWorkerOneShotWaitingGC - 5*time.Minute)
	const pane = "w1:p1"
	node := &gcMockNode{panes: []gcMockPane{{
		name: "worker-a", paneID: pane, wsID: "ws1", kind: "claude", status: "done",
		sess: "sess-a", screen: "Task complete.\n❯ ",
	}}}
	_, sp := newWorkerGCTestEnv(t, node, nil)
	sp.nowFn = func() time.Time { return now }
	w := &Worker{
		Name: "worker-a", Kind: "claude", Thread: mainThread,
		PaneID: pane, WorkspaceID: "ws1", Session: "sess-a",
		Status: workerStatusWaiting, OneShot: true,
		ReportAt: reportAt, LastReport: "all checks green",
		CreatedBy: routerName, CreatedAt: reportAt.Add(-time.Hour),
	}
	sp.st.Workers[w.Name] = w
	live := map[string]liveAgent{w.Name: {Pane: pane, Status: "done", Session: "sess-a"}}

	if got := sp.runWorkerGCSweep(ctx, live, map[string]bool{"": true}, now); got != 1 {
		t.Fatalf("expected 1 reclaimed worker, got %d", got)
	}
	sp.mu.Lock()
	cur := sp.st.Workers[w.Name]
	ended, hibernating, ws := cur.Ended, cur.Hibernating, cur.WorkspaceID
	session := cur.Session
	sp.mu.Unlock()
	if !ended || hibernating || ws != "" || session != "sess-a" {
		t.Fatalf("expected lossless hibernation with session preserved: ended=%v hib=%v ws=%q sess=%q", ended, hibernating, ws, session)
	}
	if len(node.closedWS) != 1 || node.closedWS[0] != "ws1" {
		t.Fatalf("expected workspace ws1 closed once, got %v", node.closedWS)
	}
}

func TestGCSweepKeepsWaitingNonOneShotPool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	reportAt := now.Add(-3 * time.Hour)
	const pane = "w2:p1"
	node := &gcMockNode{panes: []gcMockPane{{
		name: "pool-a", paneID: pane, wsID: "ws2", kind: "claude", status: "done",
		sess: "sess-pool", screen: "❯ ",
	}}}
	_, sp := newWorkerGCTestEnv(t, node, nil)
	sp.nowFn = func() time.Time { return now }
	w := &Worker{
		Name: "pool-a", Kind: "claude", Thread: mainThread,
		PaneID: pane, WorkspaceID: "ws2", Session: "sess-pool",
		Status: workerStatusWaiting, OneShot: false,
		ReportAt: reportAt, LastReport: "reported but reusable pool",
		CreatedBy: routerName, CreatedAt: reportAt.Add(-time.Hour),
	}
	sp.st.Workers[w.Name] = w
	live := map[string]liveAgent{w.Name: {Pane: pane, Status: "done", Session: "sess-pool"}}

	if got := sp.runWorkerGCSweep(ctx, live, map[string]bool{"": true}, now); got != 0 {
		t.Fatalf("non-oneshot waiting pool must not be reclaimed, got %d", got)
	}
	sp.mu.Lock()
	ended := w.Ended
	sp.mu.Unlock()
	if ended || len(node.closedWS) != 0 {
		t.Fatalf("reusable waiting pool was killed: ended=%v closed=%v", ended, node.closedWS)
	}
}

// TestPaneHasLocalWorkRealAgentMemorySidecar runs the real /proc classifier
// against a long-lived stub launched with a generic node + agentmemory layout.
func TestPaneHasLocalWorkRealAgentMemorySidecar(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires local Unix process inspection")
	}
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	stubSrc := filepath.Join(t.TempDir(), "stub.go")
	if err := os.WriteFile(stubSrc, []byte("package main\nimport (\"io\"; \"os\")\nfunc main() { _, _ = io.Copy(io.Discard, os.Stdin) }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stubBin := filepath.Join(t.TempDir(), "stub")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", stubBin, stubSrc).CombinedOutput(); err != nil {
		t.Fatalf("build stub: %v\n%s", err, out)
	}
	binDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nodeLink := filepath.Join(binDir, "node")
	if err := os.Symlink(stubBin, nodeLink); err != nil {
		t.Fatal(err)
	}
	scriptDir := filepath.Join(t.TempDir(), "agentmemory", "dist")
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(scriptDir, "standalone.mjs")
	if err := os.WriteFile(script, []byte("// generic standalone MCP bundle placeholder\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	shellCmd := exec.CommandContext(ctx, "sh", "-c",
		`"$1" "$2" <&0 & child=$!; echo "$child"; read _; kill "$child" 2>/dev/null; wait "$child" 2>/dev/null`,
		"sh", nodeLink, script)
	stdin, err := shellCmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := shellCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := shellCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = shellCmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pid <= 1 {
		t.Fatalf("stub child pid invalid: %q err=%v", line, err)
	}

	srv := &Server{}
	info := PaneProcessInfo{ShellPID: shellCmd.Process.Pid}
	descendants := listDescendantProcs(shellCmd.Process.Pid)
	args := paneProcessArgs(ctx, descendants)
	if srv.paneHasWorkDescendant(info, "claude", descendants, args) {
		t.Fatal("real node agentmemory standalone sidecar must not be classified as local work")
	}
}

// A done-report oneshot that settlement still classifies as background work
// must have its retire timer armed in the hasBg branch instead of being
// stranded forever.
func TestSettleHasBgArmsDoneOneShotRetire(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	reportAt := now.Add(-2 * time.Minute)
	const pane = "w3:p1"
	node := &gcMockNode{panes: []gcMockPane{{
		name: "worker-bg", paneID: pane, wsID: "ws3", kind: "claude", status: "done",
		sess: "sess-bg", screen: "Working…\n❯\n  1 background task running · /ps to view\n",
	}}}
	_, sp := newWorkerGCTestEnv(t, node, nil)
	sp.nowFn = func() time.Time { return now }
	sp.workerOneShotGrace = time.Hour // keep the timer pending; assert arming only
	t.Cleanup(sp.cancelAllWorkerOneShotRetires)

	w := &Worker{
		Name: "worker-bg", Kind: "claude", Thread: mainThread,
		PaneID: pane, WorkspaceID: "ws3", Session: "sess-bg",
		Status: workerStatusWaiting, OneShot: true, CreatedBy: routerName,
		ReportAt: reportAt, LastReport: "done", CreatedAt: reportAt.Add(-time.Hour),
	}
	sp.st.Workers[w.Name] = w
	sp.mu.Lock()
	sp.installWorkerGenerationLocked(w)
	sp.mu.Unlock()

	sp.testSettleWorker(ctx, w, false, workerStatusDone, false)

	sp.mu.Lock()
	timerArmed := sp.workerOneShotTimers[w.Name] != nil
	status := sp.st.Workers[w.Name].Status
	sp.mu.Unlock()
	if !timerArmed {
		t.Fatal("hasBg branch must arm the oneshot retire timer for a successful report")
	}
	if status != workerStatusWaiting {
		t.Fatalf("background worker should remain waiting, got %q", status)
	}
}

func TestTopicReleaseDoneOneShotsSelectionAndClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	oldReport := now.Add(-3 * time.Hour)
	const topic = "Generic Finished Task"
	node := &gcMockNode{panes: []gcMockPane{
		{name: "worker-done", paneID: "w4:p1", wsID: "ws4", kind: "claude", status: "done", sess: "sess-worker-done", screen: "❯ "},
		{name: "worker-run", paneID: "w5:p1", wsID: "ws5", kind: "claude", status: "working", sess: "sess-worker-run", screen: "Working…\n"},
		{name: "pool-wait", paneID: "w6:p1", wsID: "ws6", kind: "claude", status: "done", sess: "sess-pool-wait", screen: "❯ "},
	}}
	srv, sp := newWorkerGCTestEnv(t, node, nil)
	stopDrainTimingsMu.Lock()
	stopDrainTimingsOverride[sp] = stopDrainTimings{
		freshWindow: 90 * time.Second, maxWait: 20 * time.Millisecond,
		poll: 5 * time.Millisecond, idleSettle: 5 * time.Millisecond, escSettle: 1 * time.Millisecond,
	}
	stopDrainTimingsMu.Unlock()
	t.Cleanup(func() {
		stopDrainTimingsMu.Lock()
		delete(stopDrainTimingsOverride, sp)
		stopDrainTimingsMu.Unlock()
	})

	mk := func(name, pane, ws, status string, oneShot bool) *Worker {
		return &Worker{
			Name: name, Kind: "claude", Thread: mainThread, Topic: topic,
			PaneID: pane, WorkspaceID: ws, Session: "sess-" + name,
			Status: status, OneShot: oneShot, CreatedBy: routerName,
			ReportAt: oldReport, LastReport: "completed", CreatedAt: oldReport.Add(-time.Hour),
		}
	}
	sp.st.Workers["worker-done"] = mk("worker-done", "w4:p1", "ws4", workerStatusWaiting, true)
	sp.st.Workers["worker-run"] = mk("worker-run", "w5:p1", "ws5", workerStatusWorking, true)
	sp.st.Workers["pool-wait"] = mk("pool-wait", "w6:p1", "ws6", workerStatusWaiting, false)

	key := cleanClosedTopicKey(topic)
	sp.mu.Lock()
	releasable := sp.releasableDoneOneShotLocked(key)
	blocker := sp.activeTopicBlockerLocked(key)
	sp.mu.Unlock()
	if len(releasable) != 1 || releasable[0].ref.name != "worker-done" {
		t.Fatalf("only the quiescent reported oneshot is releasable, got %+v", releasable)
	}
	if blocker == "" {
		t.Fatal("default close must still be blocked by non-ended workers")
	}

	// Releasing the done oneshot must not clear the genuinely running worker.
	released, err := srv.ReleaseDoneOneShotsForTopic(ctx, topic)
	if err != nil {
		t.Fatal(err)
	}
	if len(released) != 1 || released[0] != "worker-done" {
		t.Fatalf("expected worker-done released, got %v", released)
	}
	sp.mu.Lock()
	blockerAfter := sp.activeTopicBlockerLocked(key)
	doneW := sp.st.Workers["worker-done"]
	doneEnded, doneAborted, doneStopped, doneSess := doneW.Ended, doneW.Aborted, doneW.Stopped, doneW.Session
	sp.mu.Unlock()
	if !doneEnded || doneAborted || doneStopped || doneSess != "sess-worker-done" {
		t.Fatalf("released worker must hibernate losslessly without Aborted/Stopped: ended=%v aborted=%v stopped=%v sess=%q", doneEnded, doneAborted, doneStopped, doneSess)
	}
	if blockerAfter == "" || strings.Contains(blockerAfter, "worker-done") {
		t.Fatalf("released worker must no longer block, got %q", blockerAfter)
	}
	if !strings.Contains(blockerAfter, "pool-wait") && !strings.Contains(blockerAfter, "worker-run") {
		t.Fatalf("other active workers must still block close, got %q", blockerAfter)
	}

	// A topic containing only the safe oneshot closes after release.
	const soloTopic = "Solo Done Topic"
	solo := mk("worker-solo", "w7:p1", "ws7", workerStatusWaiting, true)
	solo.Topic = soloTopic
	node.mu.Lock()
	node.panes = append(node.panes, gcMockPane{name: "worker-solo", paneID: "w7:p1", wsID: "ws7", kind: "claude", status: "done", sess: "sess-worker-solo", screen: "❯ "})
	node.mu.Unlock()
	sp.st.Workers["worker-solo"] = solo
	if _, err := srv.ReleaseDoneOneShotsForTopic(ctx, soloTopic); err != nil {
		t.Fatal(err)
	}
	res, err := sp.SetTopicClosed(ctx, soloTopic, true)
	if err != nil {
		t.Fatalf("topic with only released done oneshot should close: %v", err)
	}
	if !res.Closed {
		t.Fatalf("expected closed result, got %+v", res)
	}
}

func TestTopicCloseCLIFlagMapsToRequest(t *testing.T) {
	var captured topicCloseRequest
	caller := func(method, path string, body any) ([]byte, error) {
		raw, _ := json.Marshal(body)
		if err := json.Unmarshal(raw, &captured); err != nil {
			t.Fatal(err)
		}
		return []byte(`{"ok":true,"topic":"T","closed":true,"changed":true}`), nil
	}
	var out, errOut bytes.Buffer
	err := runTopicCLI([]string{"close", "Generic Topic", "--release-done-oneshots", "--json"}, caller, &out, &errOut)
	if err != nil {
		t.Fatalf("runTopicCLI: %v stderr=%s", err, errOut.String())
	}
	if !captured.ReleaseDoneOneShots {
		t.Fatalf("flag did not map to request body: %+v", captured)
	}
	if captured.Topic != "Generic Topic" {
		t.Fatalf("topic not passed: %q", captured.Topic)
	}
}

func TestPaneClassifierRejectsScriptArgsNestedDirsAndShellRelay(t *testing.T) {
	t.Parallel()
	const bundle = "/opt/tasks/agentmemory/dist/standalone.mjs"

	// Direct MCP/helper argv checks must also enforce JS-entrypoint + exact last-3-segment matching.
	for _, argv := range [][]string{
		{"node", "analyze.js", bundle},
		{"python3", "check.py", bundle},
		{"npm", "run", "build", "--", bundle},
		{"node", "--check", bundle},
		{"node", "/opt/tasks/agentmemory/dist/examples/standalone.js"},
		{"agy-relay", "--export", "x"},
	} {
		if paneMCPServerArgv(normalizePaneArgv(argv)) {
			t.Errorf("paneMCPServerArgv(%q) = true, want false", argv)
		}
		if panePersistentHelper(argv) {
			t.Errorf("panePersistentHelper(%q) = true, want false", argv)
		}
	}

	cases := []struct {
		name string
		kind string
		seq  [][]string
		work bool
	}{
		{"node script data argument", "claude", [][]string{{"node", "analyze.js", bundle}}, true},
		{"python script data argument", "claude", [][]string{{"python3", "check.py", bundle}}, true},
		{"npm build data argument", "claude", [][]string{{"npm", "run", "build", "--", bundle}}, true},
		{"node syntax check flag", "claude", [][]string{{"node", "--check", bundle}}, true},
		{"nested examples dir rejected", "claude", [][]string{{"node", "/opt/tasks/agentmemory/dist/examples/standalone.js"}}, true},
		{"env plus node flags allowed", "claude", [][]string{{"env", "TZ=UTC", "node", "--no-warnings", bundle}}, false},
		{"direct sidecar with real child", "claude", [][]string{{"node", bundle}, {"go", "test", "./..."}}, true},
		{"shell wrapped sidecar idle", "claude", [][]string{{"sh", "-c", "node " + bundle + "; wait"}, {"node", bundle}}, false},
		{"shell wrapped sidecar with real child", "claude", [][]string{{"sh", "-c", "node " + bundle + "; wait"}, {"node", bundle}, {"go", "test", "./..."}}, true},
		{"codex app-server sidecar idle", "codex", [][]string{{"codex", "app-server"}, {"node", bundle}}, false},
		{"codex app-server sidecar with curl child", "codex", [][]string{{"codex", "app-server"}, {"node", bundle}, {"curl", "-O", "https://example.invalid/"}}, true},
		{"codex code-mode-host sidecar idle", "codex", [][]string{{"codex-code-mode-host"}, {"node", bundle}}, false},
		{"codex code-mode-host sidecar with go test child", "codex", [][]string{{"codex-code-mode-host"}, {"node", bundle}, {"go", "test", "./..."}}, true},
		{"agy bare relay under agy agent", "agy", [][]string{{"agy-relay"}}, false},
		{"agy relay with extra flags rejected", "agy", [][]string{{"agy-relay", "--export", "x"}}, true},
		{"agy relay behind user bash -c with flags rejected", "agy", [][]string{{"bash", "-c", "agy-relay --export x; wait"}, {"agy-relay", "--export", "x"}}, true},
		{"agy bare relay behind user bash -c rejected", "agy", [][]string{{"bash", "-c", "agy-relay; wait"}, {"agy-relay"}}, true},
		{"agy relay with real child counts as work", "agy", [][]string{{"agy-relay"}, {"cargo", "test"}}, true},
		{"agy relay under plain shell rejected", "bash", [][]string{{"agy-relay"}}, true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			info := PaneProcessInfo{
				ShellPID: 10, ForegroundGroupID: 20,
				ForegroundProcesses: []PaneProcess{{PID: 20, Name: tc.kind, Argv: []string{tc.kind}}},
			}
			tree := []procTreeEntry{{PID: 20, PPID: 10, PGID: 20}}
			args := map[int][]string{20: {tc.kind}}
			for i, a := range tc.seq {
				p := 21 + i
				tree = append(tree, procTreeEntry{PID: p, PPID: p - 1, PGID: p})
				args[p] = a
			}
			if got := (&Server{}).paneHasWorkDescendant(info, tc.kind, tree, args); got != tc.work {
				t.Fatalf("paneHasWorkDescendant = %v, want %v", got, tc.work)
			}
		})
	}

	t.Run("unconfirmed parent conservatively treated as work", func(t *testing.T) {
		t.Parallel()
		info := PaneProcessInfo{ShellPID: 10, ForegroundGroupID: 20}
		tree := []procTreeEntry{{PID: 30, PPID: 999, PGID: 30}}
		args := map[int][]string{30: {"node", bundle}}
		if !(&Server{}).paneHasWorkDescendant(info, "claude", tree, args) {
			t.Fatal("sidecar with unconfirmed parent must conservatively count as work")
		}
	})
}

func TestPaneHasLocalWorkRealNodeBundleAliasAndJobGC(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires local Unix process inspection")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	entry := filepath.Join(dir, "agentmemory", "dist", "standalone.mjs")
	if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte("console.log('ready');process.stdin.resume()"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias.mjs")
	if err := os.Symlink(entry, alias); err != nil {
		t.Fatal(err)
	}
	job := filepath.Join(dir, "analyze.js")
	if err := os.WriteFile(job, []byte("console.log('ready');setInterval(()=>require('node:fs').statSync(process.argv[2]),100)"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		argv []string
		work bool
	}{
		{"direct_bundle", []string{entry}, false},
		{"symlink_alias", []string{alias}, false},
		{"job_passing_bundle_arg", []string{job, entry}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proc := nodetest.Start(t, nodetest.Options{Timeout: 10 * time.Second}, tc.argv...)
			if line, err := bufio.NewReader(proc.Stdout).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("node not ready: line=%q err=%v", line, err)
			}
			tree := []procTreeEntry{{PID: proc.PID, PPID: os.Getpid(), PGID: proc.PID}}
			args := paneProcessArgs(t.Context(), tree)
			gotArgv := args[proc.PID]
			if len(gotArgv) < 1+len(tc.argv) || !slices.Equal(gotArgv[len(gotArgv)-len(tc.argv):], tc.argv) {
				t.Fatalf("expected cmdline for pid %d ending in %q, got %q", proc.PID, tc.argv, gotArgv)
			}
			if got := (&Server{}).paneHasWorkDescendant(PaneProcessInfo{ShellPID: os.Getpid()}, "claude", tree, args); got != tc.work {
				t.Fatalf("paneHasWorkDescendant = %v, want %v", got, tc.work)
			}
			if tc.work {
				// Confirm full GC sweep also vetoes closing the live job.
				node := &gcMockNode{
					panes:       []gcMockPane{{name: "sample", paneID: "w1:p1", wsID: "w1", status: "done", kind: "claude", sess: "sess-1", screen: "❯ "}},
					processInfo: map[string]PaneProcessInfo{"w1:p1": {ShellPID: os.Getpid()}},
				}
				_, sp := newWorkerGCTestEnv(t, node, nil)
				sp.gc.activityCooldown = 0
				w := &Worker{
					Name: "sample", Kind: "claude", Thread: mainThread, PaneID: "w1:p1", WorkspaceID: "w1",
					Session: "sess-1", Status: workerStatusWaiting, OneShot: true, CreatedBy: routerName,
					CreatedAt: time.Now().Add(-2 * time.Hour), ReportAt: time.Now().Add(-30 * time.Minute), LastReport: "done",
				}
				sp.mu.Lock()
				sp.installWorkerGenerationLocked(w)
				sp.mu.Unlock()
				live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Workspace: w.WorkspaceID, Status: "done", Kind: w.Kind, Session: w.Session}}
				if closed := sp.runWorkerGCSweep(t.Context(), live, map[string]bool{"": true}, time.Now()); closed != 0 || len(node.closedWS) != 0 {
					t.Fatalf("active node job must veto GC: closed=%d closedWS=%v", closed, node.closedWS)
				}
			}
		})
	}
}

func TestOneShotHasBgFullFlowAndTimerIdempotence(t *testing.T) {
	const bgFooter = "❯ \n  1 background task running · /ps to view\n"

	newEnv := func(t *testing.T) (*Super, *gcMockNode, *Worker) {
		t.Helper()
		node := &gcMockNode{panes: []gcMockPane{{
			name: "worker-bg", paneID: "w1:p1", wsID: "w1", status: "done", kind: "claude", sess: "sess-bg", screen: "❯ ",
		}}}
		_, sp := newWorkerGCTestEnv(t, node, nil)
		sp.gc.activityCooldown = 0
		sp.workerOneShotGrace = 40 * time.Millisecond
		stopDrainTimingsMu.Lock()
		stopDrainTimingsOverride[sp] = stopDrainTimings{
			freshWindow: 90 * time.Second, maxWait: 80 * time.Millisecond,
			poll: time.Millisecond, idleSettle: time.Millisecond,
		}
		stopDrainTimingsMu.Unlock()
		t.Cleanup(func() {
			sp.cancelAllWorkerOneShotRetires()
			stopDrainTimingsMu.Lock()
			delete(stopDrainTimingsOverride, sp)
			stopDrainTimingsMu.Unlock()
		})
		w := &Worker{
			Name: "worker-bg", Kind: "claude", Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "w1", Cwd: sp.dir, Session: "sess-bg",
			Status: workerStatusWorking, CreatedAt: time.Now().Add(-time.Hour),
			CreatedBy: routerName, OneShot: true,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.initWorkerRetryMapsLocked()
		sp.workerTurnAt[w.Name] = time.Now().Add(-time.Minute)
		sp.mu.Unlock()
		return sp, node, w
	}

	for _, mode := range []string{"spawn-oneshot", "done-optin", "pool", "blocked", "send-cancels"} {
		t.Run(mode, func(t *testing.T) {
			sp, node, w := newEnv(t)
			w.OneShot = mode != "pool" && mode != "done-optin"
			if mode == "send-cancels" {
				sp.workerOneShotGrace = 200 * time.Millisecond
			}
			text := "all checks green"
			if mode == "blocked" {
				text = "BLOCKED: need confirmation"
			}
			if err := sp.reportWorkerWithOpts(w.Name, "", text, mode == "done-optin" || mode == "blocked"); err != nil {
				t.Fatal(err)
			}
			node.mu.Lock()
			node.panes[0].screen = bgFooter
			node.mu.Unlock()
			sp.testSettleWorker(context.Background(), w, false, workerStatusDone, false)

			sp.mu.Lock()
			rt := sp.workerReportState[w.Name]
			if mode == "spawn-oneshot" || mode == "done-optin" || mode == "send-cancels" {
				if rt.lifecycleWorked {
					sp.mu.Unlock()
					t.Fatal("transient waiting entry must not set lifecycleWorked=true")
				}
				if !rt.waitingBg {
					sp.mu.Unlock()
					t.Fatal("transient waiting entry should set waitingBg=true")
				}
				if sp.workerOneShotTimers[w.Name] == nil {
					sp.mu.Unlock()
					t.Fatal("expected oneshot retire timer armed during hasBg")
				}
			}
			if mode == "send-cancels" {
				sp.transitionWorkerPromptLocked(w, workerTransitionManualSend, time.Now())
			}
			sp.mu.Unlock()

			node.mu.Lock()
			node.panes[0].screen = "❯ "
			node.mu.Unlock()
			sp.workerOneShotWG.Wait()

			if !w.Ended && mode != "send-cancels" {
				sp.mu.Lock()
				plan := &tickPlan{}
				sp.reconcileWorkerWaitingLocked(w, liveAgent{Status: "done", Pane: w.PaneID}, time.Now().Add(8*time.Second), plan)
				sp.mu.Unlock()
				if len(plan.fin) == 1 {
					sp.workerSettled(context.Background(), plan.fin[0])
					sp.workerOneShotWG.Wait()
				}
			}

			wantEnded := mode == "spawn-oneshot" || mode == "done-optin"
			sp.mu.Lock()
			ended, aborted := w.Ended, w.Aborted
			sp.mu.Unlock()
			if ended != wantEnded {
				t.Fatalf("mode=%s ended=%v want=%v closedWS=%v", mode, ended, wantEnded, node.closedWS)
			}
			if wantEnded && aborted {
				t.Fatal("oneshot retire must preserve non-aborted completion")
			}
		})
	}

	t.Run("repeated hasBg recheck is idempotent and post-restart clear keeps timer", func(t *testing.T) {
		sp, node, w := newEnv(t)
		sp.workerOneShotGrace = time.Hour
		sp.mu.Lock()
		w.Status = workerStatusWaiting
		w.ReportAt = time.Now().Add(-30 * time.Minute)
		w.LastReport = "complete"
		delete(sp.workerTurnAt, w.Name)
		delete(sp.workerReportState, w.Name)
		sp.mu.Unlock()

		node.mu.Lock()
		node.panes[0].screen = bgFooter
		node.mu.Unlock()
		sp.testSettleWorker(context.Background(), w, false, workerStatusDone, false)
		sp.mu.Lock()
		g1 := sp.workerOneShotGen[w.Name]
		sp.mu.Unlock()
		sp.testSettleWorker(context.Background(), w, false, workerStatusDone, false)
		sp.mu.Lock()
		g2 := sp.workerOneShotGen[w.Name]
		sp.mu.Unlock()
		if g1 == 0 || g2 != g1 {
			t.Fatalf("repeated hasBg recheck must not reset timer gen: g1=%d g2=%d", g1, g2)
		}

		node.mu.Lock()
		node.panes[0].screen = "❯ "
		node.mu.Unlock()
		sp.testSettleWorker(context.Background(), w, false, workerStatusDone, false)
		sp.mu.Lock()
		armed := sp.workerOneShotTimers[w.Name] != nil
		sp.mu.Unlock()
		if !armed {
			t.Fatal("clearing background on restored waiting oneshot must retain armed retire timer")
		}
	})
}

func TestOneShotWaitingNoTrackerLocalTranscriptModes(t *testing.T) {
	const bgFooter = "❯ \n  1 background task running · /ps to view\n"

	for _, mode := range []string{"with-post-report-tool", "no-post-report-tool", "no-transcript"} {
		t.Run(mode, func(t *testing.T) {
			node := &gcMockNode{panes: []gcMockPane{{
				name: "worker-tx", paneID: "w1:p1", wsID: "w1", status: "done", kind: "cursor", sess: "sess-tx", screen: bgFooter,
			}}}
			_, sp := newWorkerGCTestEnv(t, node, nil)
			sp.gc.activityCooldown = 0
			sp.workerOneShotGrace = 40 * time.Millisecond
			stopDrainTimingsMu.Lock()
			stopDrainTimingsOverride[sp] = stopDrainTimings{
				freshWindow: 90 * time.Second, maxWait: 80 * time.Millisecond,
				poll: time.Millisecond, idleSettle: time.Millisecond,
			}
			stopDrainTimingsMu.Unlock()
			t.Cleanup(func() {
				sp.cancelAllWorkerOneShotRetires()
				stopDrainTimingsMu.Lock()
				delete(stopDrainTimingsOverride, sp)
				stopDrainTimingsMu.Unlock()
			})

			w := &Worker{
				Name: "worker-tx", Kind: "cursor", Thread: mainThread,
				PaneID: "w1:p1", WorkspaceID: "w1", Cwd: sp.dir, Session: "sess-tx",
				Status: workerStatusWaiting, OneShot: true, CreatedBy: routerName,
				CreatedAt: time.Now().Add(-2 * time.Hour),
				ReportAt:  time.Now().Add(-20 * time.Minute), LastReport: "complete",
			}
			sp.mu.Lock()
			sp.installWorkerGenerationLocked(w)
			sp.mu.Unlock()

			switch mode {
			case "with-post-report-tool":
				writeACPTestTranscript(t, sp, w.Kind, w.Session, w.PaneID, []map[string]any{
					{"type": "user", "text": "run checks"},
					{"type": "tool", "id": "rep", "title": "Bash", "kind": "command", "input": "collie report complete", "output": "ok", "status": "done"},
					{"type": "tool", "id": "next", "title": "Bash", "kind": "command", "input": "go test ./...", "output": "OK", "status": "done"},
					{"type": "assistant", "text": "continuing"},
				})
			case "no-post-report-tool":
				writeACPTestTranscript(t, sp, w.Kind, w.Session, w.PaneID, []map[string]any{
					{"type": "user", "text": "run checks"},
					{"type": "tool", "id": "rep", "title": "Bash", "kind": "command", "input": "collie report complete", "output": "ok", "status": "done"},
					{"type": "assistant", "text": "all done"},
				})
			}

			// First settle with bg footer (no workerReportState tracker, simulating Hub restart).
			sp.testSettleWorker(context.Background(), w, false, workerStatusDone, false)
			node.mu.Lock()
			node.panes[0].screen = "❯ "
			node.mu.Unlock()
			sp.workerOneShotWG.Wait()

			// Even if retire is triggered directly without workerSettled, transcript must still veto.
			if mode == "with-post-report-tool" {
				sp.mu.Lock()
				delete(sp.workerReportState, w.Name)
				sp.scheduleWorkerOneShotRetireLocked(w, w.ReportAt)
				sp.mu.Unlock()
				sp.workerOneShotWG.Wait()
			}

			wantEnded := mode != "with-post-report-tool"
			sp.mu.Lock()
			ended := w.Ended
			sp.mu.Unlock()
			if ended != wantEnded {
				t.Fatalf("mode=%s ended=%v want=%v closedWS=%v", mode, ended, wantEnded, node.closedWS)
			}
		})
	}
}

func TestGCWaitingOneShotRejectsStaleReportAndSessionMismatch(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, tc := range []string{"matching", "live-session-changed", "later-turn", "screen-worked-no-tx", "delivered-trigger-after", "later-activity", "missing-session", "fill-missing-local-session"} {
		t.Run(tc, func(t *testing.T) {
			node := &gcMockNode{panes: []gcMockPane{{
				name: "sample", paneID: "w1:p1", wsID: "w1", status: "done", kind: "claude", sess: "s1", screen: "❯ ",
			}}}
			_, sp := newWorkerGCTestEnv(t, node, nil)
			sp.gc.activityCooldown = 0
			sp.nowFn = func() time.Time { return now }
			w := &Worker{
				Name: "sample", Kind: "claude", Thread: mainThread, PaneID: "w1:p1", WorkspaceID: "w1",
				Session: "s1", Status: workerStatusWaiting, OneShot: true, CreatedBy: routerName,
				CreatedAt: now.Add(-2 * time.Hour), ReportAt: now.Add(-32 * time.Minute), LastReport: "complete",
			}
			sp.mu.Lock()
			sp.installWorkerGenerationLocked(w)
			switch tc {
			case "live-session-changed":
				node.panes[0].sess = "s2"
			case "later-turn":
				sp.transitionWorkerLiveLocked(w, workerStatusWorking, workerTransitionLiveWorking, "", now.Add(-time.Minute))
				sp.transitionWorkerSettledLocked(w, workerStatusWaiting, now.Add(-5*time.Second))
			case "screen-worked-no-tx":
				sp.workerReportState = map[string]workerReportTrack{w.Name: {reportAt: w.ReportAt, screenWorked: true}}
			case "delivered-trigger-after":
				sp.st.Triggers = append(sp.st.Triggers, &Trigger{ID: "t1", At: now.Add(-10 * time.Minute), Status: "delivered", Targets: []string{w.Name}})
			case "later-activity":
				sp.recordWorkerActivityLocked(w.Name, now.Add(-20*time.Minute))
			case "missing-session":
				w.Session = ""
				node.panes[0].sess = ""
			case "fill-missing-local-session":
				w.Session = ""
				node.panes[0].sess = "s-live"
			}
			sp.mu.Unlock()

			live := map[string]liveAgent{w.Name: {
				Pane: w.PaneID, Workspace: w.WorkspaceID, Status: "done", Kind: w.Kind, Session: node.panes[0].sess,
			}}
			got := sp.runWorkerGCSweep(context.Background(), live, map[string]bool{"": true}, now)
			want := 0
			if tc == "matching" || tc == "fill-missing-local-session" {
				want = 1
			}
			if got != want {
				t.Fatalf("case=%s closed=%d want=%d sess=%q", tc, got, want, w.Session)
			}
			if tc == "fill-missing-local-session" && w.Session != "s-live" {
				t.Fatalf("expected live session copied when local missing, got %q", w.Session)
			}
			if tc == "live-session-changed" && w.Session != "s1" {
				t.Fatalf("mismatched live session must not overwrite local session, got %q", w.Session)
			}
		})
	}
}

func TestHibernationPostFlushLiveRecheckAndWaitingRollback(t *testing.T) {
	const bgFooter = "❯ \n  1 background task running · /ps to view\n"

	for _, flow := range []string{"gc", "retire"} {
		for _, mutation := range []string{"working", "blocked", "footer", "late-blocked-report", "clean"} {
			t.Run(flow+"_"+mutation, func(t *testing.T) {
				node := &gcMockNode{panes: []gcMockPane{{
					name: "sample", paneID: "w1:p1", wsID: "w1", status: "done", kind: "claude", sess: "sess-1", screen: "❯ ",
				}}}
				_, sp := newWorkerGCTestEnv(t, node, nil)
				sp.gc.activityCooldown = 0
				sp.workerOneShotGrace = 20 * time.Millisecond
				stopDrainTimingsMu.Lock()
				stopDrainTimingsOverride[sp] = stopDrainTimings{
					freshWindow: 90 * time.Second, maxWait: 80 * time.Millisecond,
					poll: time.Millisecond, idleSettle: time.Millisecond,
				}
				stopDrainTimingsMu.Unlock()
				t.Cleanup(func() {
					sp.cancelAllWorkerOneShotRetires()
					stopDrainTimingsMu.Lock()
					delete(stopDrainTimingsOverride, sp)
					stopDrainTimingsMu.Unlock()
				})

				w := &Worker{
					Name: "sample", Kind: "claude", Thread: mainThread, PaneID: "w1:p1", WorkspaceID: "w1",
					Cwd: sp.dir, Session: "sess-1", Status: workerStatusWaiting, OneShot: true, CreatedBy: routerName,
					CreatedAt: time.Now().Add(-2 * time.Hour), ReportAt: time.Now().Add(-30 * time.Minute), LastReport: "complete",
				}
				sp.mu.Lock()
				sp.installWorkerGenerationLocked(w)
				sp.mu.Unlock()

				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				sp.flushMu.Lock()
				gcDone := make(chan int, 1)
				if flow == "gc" {
					live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Workspace: w.WorkspaceID, Status: "done", Kind: w.Kind, Session: w.Session}}
					go func() { gcDone <- sp.runWorkerGCSweep(ctx, live, map[string]bool{"": true}, time.Now()) }()
				} else {
					sp.mu.Lock()
					sp.scheduleWorkerOneShotRetireLocked(w, w.ReportAt)
					sp.mu.Unlock()
				}

				for {
					sp.mu.Lock()
					hib := w.Hibernating
					sp.mu.Unlock()
					if hib {
						break
					}
					if ctx.Err() != nil {
						sp.flushMu.Unlock()
						t.Fatal("timed out waiting for Phase 1 hibernation flush barrier")
					}
					time.Sleep(time.Millisecond)
				}

				switch mutation {
				case "working", "blocked":
					node.mu.Lock()
					node.panes[0].status = mutation
					node.mu.Unlock()
				case "footer":
					node.mu.Lock()
					node.panes[0].screen = bgFooter
					node.mu.Unlock()
				case "late-blocked-report":
					sp.mu.Lock()
					sp.recordWorkerReportLocked(w, "BLOCKED: need reply", time.Now())
					sp.mu.Unlock()
				}
				sp.flushMu.Unlock()

				if flow == "gc" {
					got := <-gcDone
					if (got == 1) != (mutation == "clean") {
						t.Fatalf("gc closed=%d want=%v", got, mutation == "clean")
					}
				} else {
					sp.workerOneShotWG.Wait()
				}

				sp.mu.Lock()
				status, ended, hib, lastRep := w.Status, w.Ended, w.Hibernating, w.LastReport
				sp.mu.Unlock()
				if mutation == "clean" {
					if !ended || hib || status != workerStatusDone || len(node.closedWS) != 1 {
						t.Fatalf("clean hibernation failed: status=%q ended=%v hib=%v closedWS=%v", status, ended, hib, node.closedWS)
					}
				} else {
					if ended || hib || status != workerStatusWaiting || len(node.closedWS) != 0 {
						t.Fatalf("late %s must veto close and retain waiting: status=%q ended=%v hib=%v closedWS=%v",
							mutation, status, ended, hib, node.closedWS)
					}
					if mutation == "late-blocked-report" && !isBlockedWorkerReport(lastRep) {
						t.Fatalf("late blocked report must be preserved, got %q", lastRep)
					}
					if sp.db != nil {
						var raw string
						if err := sp.db.QueryRow(`SELECT data FROM workers WHERE name=?`, w.Name).Scan(&raw); err != nil {
							t.Fatalf("query persisted worker: %v", err)
						}
						var persisted Worker
						if err := json.Unmarshal([]byte(raw), &persisted); err != nil {
							t.Fatalf("unmarshal persisted worker: %v", err)
						}
						if persisted.Status != workerStatusWaiting || persisted.Hibernating || persisted.Ended {
							t.Fatalf("DB row must match memory (waiting, hibernating=false, ended=false), got status=%q hib=%v ended=%v",
								persisted.Status, persisted.Hibernating, persisted.Ended)
						}
						if mutation == "late-blocked-report" && !isBlockedWorkerReport(persisted.LastReport) {
							t.Fatalf("persisted row must preserve late blocked report, got %q", persisted.LastReport)
						}
					}
				}
			})
		}
	}
}

func TestGCWaitingStarvationPreventionAndCap(t *testing.T) {
	const bgFooter = "❯ \n  1 background task running · /ps to view\n"
	now := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	node := &gcMockNode{}
	_, sp := newWorkerGCTestEnv(t, node, nil)
	sp.gc.activityCooldown = 0
	sp.nowFn = func() time.Time { return now }

	live := map[string]liveAgent{}
	for i, name := range []string{"busy-1", "busy-2", "quiet-3", "quiet-4", "quiet-5"} {
		screen := "❯ "
		if i < 2 {
			screen = bgFooter
		}
		p := gcMockPane{name: name, paneID: name + ":p1", wsID: name, kind: "claude", status: "done", sess: "sess-" + name, screen: screen}
		node.panes = append(node.panes, p)
		w := &Worker{
			Name: name, Kind: "claude", Thread: mainThread, PaneID: p.paneID, WorkspaceID: p.wsID,
			Session: p.sess, Status: workerStatusWaiting, OneShot: true, CreatedBy: routerName,
			CreatedAt: now.Add(-2 * time.Hour), ReportAt: now.Add(-40*time.Minute + time.Duration(i)*time.Minute), LastReport: "done",
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.mu.Unlock()
		live[name] = liveAgent{Pane: p.paneID, Workspace: p.wsID, Status: "done", Kind: p.kind, Session: p.sess}
	}

	closed := sp.runWorkerGCSweep(context.Background(), live, map[string]bool{"": true}, now)
	if closed != workerGCMaxPerCycle {
		t.Fatalf("expected %d quiet closures despite 2 busy waiting workers ahead, got %d", workerGCMaxPerCycle, closed)
	}
	if sp.st.Workers["busy-1"].Ended || sp.st.Workers["busy-2"].Ended {
		t.Fatal("busy waiting workers with active background footers must remain alive")
	}
	if !sp.st.Workers["quiet-3"].Ended || !sp.st.Workers["quiet-4"].Ended {
		t.Fatal("quiet waiting workers behind busy ones must be reached and reclaimed")
	}
	if sp.st.Workers["quiet-5"].Ended {
		t.Fatal("per-cycle cap of 2 actual closures must still bound reclamation")
	}
}

func TestTopicCloseReleaseDoneOneShotsSafetyAndReplacement(t *testing.T) {
	const bgFooter = "❯ \n  1 background task running · /ps to view\n"
	const optIn = `,"release_done_oneshots":true`

	setupTopic := func(t *testing.T, names ...string) (*Server, *Super, *gcMockNode) {
		t.Helper()
		node := &gcMockNode{}
		srv, sp := newWorkerGCTestEnv(t, node, nil)
		for _, name := range names {
			p := gcMockPane{name: name, paneID: "ws" + name + ":p1", wsID: "ws" + name, status: "done", kind: "claude", sess: "sess-" + name, screen: "❯ "}
			node.panes = append(node.panes, p)
			w := &Worker{
				Name: name, Thread: mainThread, Topic: "Sample", CreatedAt: time.Now().Add(-time.Hour),
				CreatedBy: routerName, Session: p.sess, Status: workerStatusWaiting, OneShot: true,
				Kind: p.kind, WorkspaceID: p.wsID, PaneID: p.paneID, Cwd: sp.dir,
				LastReport: "complete", ReportAt: time.Now().Add(-20 * time.Minute),
			}
			sp.mu.Lock()
			sp.installWorkerGenerationLocked(w)
			sp.mu.Unlock()
		}
		stopDrainTimingsMu.Lock()
		stopDrainTimingsOverride[sp] = stopDrainTimings{
			freshWindow: 90 * time.Second, maxWait: 50 * time.Millisecond,
			poll: time.Millisecond, idleSettle: time.Millisecond,
		}
		stopDrainTimingsMu.Unlock()
		t.Cleanup(func() {
			sp.cancelAllWorkerOneShotRetires()
			stopDrainTimingsMu.Lock()
			delete(stopDrainTimingsOverride, sp)
			stopDrainTimingsMu.Unlock()
		})
		return srv, sp, node
	}
	postClose := func(s *Server, extra string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Sample"`+extra+`}`))
		s.superTopicClose(rec, req)
		return rec
	}

	for _, tc := range []string{
		"default", "false", "reopen", "blocked-report", "pool", "working-row", "blocked-row",
		"live-working", "live-blocked", "fresh-blocked", "fresh-working-timeout",
		"real-footer", "missing-session", "additional-pane", "queued-followup",
		"post-report-transcript", "safe-waiting", "conflict-after-release", "close-error",
	} {
		t.Run(tc, func(t *testing.T) {
			srv, sp, node := setupTopic(t, "a")
			w := sp.st.Workers["a"]
			extra := optIn
			wantCode := http.StatusConflict
			switch tc {
			case "default":
				extra = ""
			case "false":
				extra = `,"release_done_oneshots":false`
			case "reopen":
				extra += `,"closed":false`
				wantCode = http.StatusOK
			case "blocked-report":
				w.LastReport = "  bLocKed: need input"
			case "pool":
				w.OneShot = false
			case "working-row":
				w.Status = workerStatusWorking
			case "blocked-row":
				w.Status = workerStatusBlocked
			case "live-working":
				node.panes[0].status = "working"
			case "live-blocked":
				node.panes[0].status = "blocked"
			case "fresh-blocked":
				node.panes[0].status = "blocked"
				w.ReportAt = time.Now()
			case "fresh-working-timeout":
				node.panes[0].status = "working"
				w.ReportAt = time.Now()
			case "real-footer":
				node.panes[0].screen = bgFooter
			case "missing-session":
				w.Session = ""
				node.panes[0].sess = ""
			case "additional-pane":
				node.panes = append(node.panes, gcMockPane{name: "other", paneID: "wsa:p2", wsID: "wsa", kind: "claude", status: "working"})
			case "queued-followup":
				sp.st.Triggers = append(sp.st.Triggers, &Trigger{ID: "next", At: time.Now(), Status: "queued", Targets: []string{w.Name}})
			case "post-report-transcript":
				w.Kind = "cursor"
				node.panes[0].kind = "cursor"
				writeACPTestTranscript(t, sp, w.Kind, w.Session, w.PaneID, []map[string]any{
					{"type": "user", "text": "multi step"},
					{"type": "tool", "id": "rep", "title": "Bash", "kind": "command", "input": "collie report complete", "output": "ok", "status": "done"},
					{"type": "tool", "id": "next", "title": "Bash", "kind": "command", "input": "go test ./...", "output": "OK", "status": "done"},
				})
			case "safe-waiting":
				wantCode = http.StatusOK
			case "conflict-after-release":
				sp.st.Workers["pool"] = &Worker{Name: "pool", Status: workerStatusWaiting, Topic: w.Topic, Thread: mainThread}
			case "close-error":
				node.closeErr = &HerdrError{Code: "busy", Message: "temporary failure"}
			}

			rec := postClose(srv, extra)
			if tc == "safe-waiting" {
				if rec.Code != http.StatusOK || !w.Ended || w.Stopped || w.Aborted || w.Session != "sess-a" || !strings.Contains(rec.Body.String(), `"released_workers":["a"]`) {
					t.Fatalf("safe release failed: code=%d body=%s ended=%v stopped=%v aborted=%v sess=%q",
						rec.Code, rec.Body.String(), w.Ended, w.Stopped, w.Aborted, w.Session)
				}
				return
			}
			if tc == "conflict-after-release" {
				if rec.Code != http.StatusConflict || !w.Ended || !strings.Contains(rec.Body.String(), `"released_workers":["a"]`) {
					t.Fatalf("conflict after partial release should surface released_workers: code=%d body=%s", rec.Code, rec.Body.String())
				}
				return
			}
			if tc == "close-error" {
				if !strings.Contains(rec.Body.String(), `"release_failed"`) || strings.Contains(rec.Body.String(), `"active_work"`) {
					t.Fatalf("close RPC error must not masquerade as active_work: code=%d body=%s", rec.Code, rec.Body.String())
				}
				if w.Ended || w.Hibernating || w.Status != workerStatusWaiting {
					t.Fatalf("failed close must roll back cleanly to waiting: status=%q ended=%v hib=%v", w.Status, w.Ended, w.Hibernating)
				}
				return
			}
			if rec.Code != wantCode || w.Stopped || w.Ended || len(node.closedWS) != 0 {
				t.Fatalf("case=%s must not release: code=%d want=%d stopped=%v ended=%v closedWS=%v",
					tc, rec.Code, wantCode, w.Stopped, w.Ended, node.closedWS)
			}
			if tc == "queued-followup" {
				if len(sp.st.Triggers) != 1 || sp.st.Triggers[0].Status != "queued" || !slices.Contains(sp.st.Triggers[0].Targets, w.Name) {
					t.Fatalf("queued trigger must remain intact: %+v", sp.st.Triggers)
				}
			}
		})
	}

	for _, change := range []string{"new-generation", "same-generation-blocked", "same-generation-moved"} {
		t.Run("concurrent_"+change, func(t *testing.T) {
			srv, sp, node := setupTopic(t, "a", "b")
			old := sp.st.Workers["b"]
			node.onClose = func(ws string) (bool, error) {
				if ws != "wsa" {
					return true, nil
				}
				sp.mu.Lock()
				defer sp.mu.Unlock()
				switch change {
				case "new-generation":
					nw := &Worker{
						Name: "b", Kind: "claude", Thread: mainThread, OneShot: false,
						CreatedBy: routerName, CreatedAt: time.Now(), Topic: "Elsewhere",
						PaneID: "new:p1", WorkspaceID: "new", Session: "other", Status: workerStatusWorking,
					}
					sp.installWorkerGenerationLocked(nw)
					node.mu.Lock()
					node.panes[1] = gcMockPane{name: nw.Name, paneID: nw.PaneID, wsID: nw.WorkspaceID, kind: nw.Kind, status: nw.Status, sess: nw.Session}
					node.mu.Unlock()
				case "same-generation-blocked":
					sp.recordWorkerReportLocked(old, "BLOCKED: need reply", time.Now())
				case "same-generation-moved":
					old.Topic = "Elsewhere"
				}
				return true, nil
			}

			rec := postClose(srv, optIn)
			sp.mu.Lock()
			cur := sp.st.Workers["b"]
			ended, stopped := cur.Ended, cur.Stopped
			sp.mu.Unlock()
			if ended || stopped || !slices.Equal(node.closedWS, []string{"wsa"}) {
				t.Fatalf("change=%s must not close second candidate: code=%d closedWS=%v ended=%v stopped=%v",
					change, rec.Code, node.closedWS, ended, stopped)
			}
		})
	}
}

func TestPaneClassifierNodeModesSymlinksAndIgnoredParentTrees(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFile := func(p string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("void 0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	symlink := func(target, link string) {
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	bundle := filepath.Join(root, "agentmemory", "dist", "standalone.mjs")
	writeFile(bundle)
	alias := filepath.Join(root, "alias.js")
	symlink(bundle, alias)
	chain := filepath.Join(root, "chain.js")
	symlink(alias, chain)

	realJob := filepath.Join(root, "work.mjs")
	writeFile(realJob)
	linkToJob := filepath.Join(root, "wrong", "agentmemory", "dist", "standalone.mjs")
	symlink(realJob, linkToJob)

	selfLoop := filepath.Join(root, "loop", "agentmemory", "dist", "standalone.mjs")
	symlink(selfLoop, selfLoop)

	dangling := filepath.Join(root, "dangling", "agentmemory", "dist", "standalone.mjs")
	symlink(filepath.Join(root, "missing-job.mjs"), dangling)

	writeFile(filepath.Join(root, "jobs", "standalone.mjs"))
	if err := os.MkdirAll(filepath.Join(root, "jobs", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	symlink(filepath.Join(root, "jobs", "nested"), filepath.Join(root, "agentmemory", "dist", "sub"))
	traverse := root + "/agentmemory/dist/sub/../standalone.mjs"

	runSingle := func(kind string, seq ...[]string) bool {
		info := PaneProcessInfo{
			ShellPID: 10, ForegroundGroupID: 20,
			ForegroundProcesses: []PaneProcess{{PID: 20, Name: kind, Argv: []string{kind}}},
		}
		tree := []procTreeEntry{{PID: 20, PPID: 10, PGID: 20}}
		args := map[int][]string{20: {kind}}
		for i, a := range seq {
			pid := 21 + i
			tree = append(tree, procTreeEntry{PID: pid, PPID: pid - 1, PGID: pid})
			args[pid] = a
		}
		return (&Server{}).paneHasWorkDescendant(info, kind, tree, args)
	}

	for _, tc := range []struct {
		name string
		argv []string
		work bool
	}{
		{"direct-bundle", []string{bundle}, false},
		{"symlink-chain", []string{"node", chain}, false},
		{"env-import-bundle", []string{"env", "LANG=C", "node", "--import", "setup.mjs", bundle}, false},
		{"node-stdin-with-bundle-arg", []string{"node", "-", bundle}, true},
		{"node-inline-eval-eq", []string{"node", "--eval=setInterval(()=>{},100)", bundle}, true},
		{"node-inline-print-eq", []string{"node", "--print=1+1", bundle}, true},
		{"node-short-pe", []string{"node", "-pe", "1+1", bundle}, true},
		{"node-test-runner", []string{"node", "--test", bundle}, true},
		{"node-check", []string{"node", "--check", bundle}, true},
		{"canonical-link-to-job", []string{"node", linkToJob}, true},
		{"canonical-self-loop", []string{"node", selfLoop}, true},
		{"canonical-dangling-link", []string{"node", dangling}, true},
		{"symlink-dir-dotdot-traverse", []string{traverse}, true},
		{"node-stdin-mcp-server-arg", []string{"node", "-", "/opt/plugin/mcp/server.mjs"}, true},
		{"node-eval-mcp-server-arg", []string{"node", "--eval=1", "/opt/plugin/mcp/server.mjs"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := runSingle("claude", tc.argv); got != tc.work {
				t.Fatalf("paneHasWorkDescendant(%q) = %v, want %v", tc.argv, got, tc.work)
			}
			if got := paneMCPServer(tc.argv); got != !tc.work {
				t.Fatalf("paneMCPServer(%q) = %v, want %v", tc.argv, got, !tc.work)
			}
		})
	}

	bundleArgv := []string{"node", "/opt/mcp-tools/agentmemory/dist/standalone.js"}
	for _, tc := range []struct {
		name string
		kind string
		seq  [][]string
		work bool
	}{
		{"ignored-parent-agentmemory-child-job", "codex", [][]string{{"node", "helper-mcp.js"}, bundleArgv, {"go", "test"}}, true},
		{"ignored-parent-agentmemory-quiet", "codex", [][]string{{"node", "helper-mcp.js"}, bundleArgv}, false},
		{"rejected-agy-relay-stdio-with-child", "agy", [][]string{{"agy-relay", "--stdio"}, {"go", "test"}}, true},
		{"rejected-agy-relay-worker-flag", "agy", [][]string{{"agy-relay", "--worker"}}, true},
		{"bare-agy-relay-under-agy", "agy", [][]string{{"agy-relay"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := runSingle(tc.kind, tc.seq...); got != tc.work {
				t.Fatalf("tree %s: work=%v, want %v", tc.name, got, tc.work)
			}
		})
	}
	if panePersistentHelper([]string{"agy-relay", "--stdio"}) || paneMCPServer([]string{"agy-relay", "--mcp"}) {
		t.Fatal("rejected agy-relay forms must not be exempted by generic helper/MCP rules")
	}
}

func TestPaneLocalProbeFailureVetoesShutdownAndKeepsRemoteSemantics(t *testing.T) {
	newLocal := func(t *testing.T) (*Server, *Super, *gcMockNode, *Worker) {
		t.Helper()
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-wk", screen: "❯ ",
		}}}
		srv, sp := newWorkerGCTestEnv(t, node, nil)
		w := &Worker{
			Name: "wk", Thread: mainThread, Topic: "Probe Topic", Kind: "claude",
			CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
			PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-wk",
			Status: workerStatusWaiting, OneShot: true,
			LastReport: "complete", ReportAt: time.Now().Add(-20 * time.Minute),
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.mu.Unlock()
		return srv, sp, node, w
	}

	t.Run("process_info RPC error vetoes topic close and GC", func(t *testing.T) {
		srv, sp, node, w := newLocal(t)
		node.processErr = &HerdrError{Code: "temporarily_unavailable", Message: "probe unavailable"}
		if st := srv.probeLocalPaneWork(t.Context(), w.PaneID, w.Kind); st != localPaneWorkUncertain {
			t.Fatalf("probeLocalPaneWork = %v, want localPaneWorkUncertain", st)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Probe Topic","release_done_oneshots":true}`))
		srv.superTopicClose(rec, req)
		if rec.Code != http.StatusConflict || w.Ended || len(node.closedWS) != 0 || len(sp.gc.closing) != 0 {
			t.Fatalf("RPC error must veto close: code=%d ended=%v closed=%v closing=%d", rec.Code, w.Ended, node.closedWS, len(sp.gc.closing))
		}
		live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Workspace: w.WorkspaceID, Kind: w.Kind, Status: "done", Session: w.Session}}
		if got := sp.runWorkerGCSweep(t.Context(), live, map[string]bool{"": true}, time.Now()); got != 0 || w.Ended {
			t.Fatalf("RPC error must veto GC: got=%d ended=%v", got, w.Ended)
		}
	})

	t.Run("invalid ShellPID vetoes shutdown", func(t *testing.T) {
		srv, _, node, w := newLocal(t)
		node.processInfo = map[string]PaneProcessInfo{w.PaneID: {ShellPID: 0}}
		if st := srv.probeLocalPaneWork(t.Context(), w.PaneID, w.Kind); st != localPaneWorkUncertain {
			t.Fatalf("ShellPID=0 must be uncertain, got %v", st)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Probe Topic","release_done_oneshots":true}`))
		srv.superTopicClose(rec, req)
		if rec.Code != http.StatusConflict || w.Ended || len(node.closedWS) != 0 {
			t.Fatalf("invalid ShellPID must veto close: code=%d ended=%v closed=%v", rec.Code, w.Ended, node.closedWS)
		}
	})

	t.Run("canceled context reports uncertain on local pane", func(t *testing.T) {
		srv, _, _, w := newLocal(t)
		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		if st := srv.probeLocalPaneWork(cctx, w.PaneID, w.Kind); st != localPaneWorkUncertain {
			t.Fatalf("canceled local probe = %v, want localPaneWorkUncertain", st)
		}
	})

	t.Run("remote pane preserves non-local quiet semantics", func(t *testing.T) {
		srv, _, _, _ := newLocal(t)
		if st := srv.probeLocalPaneWork(t.Context(), "ws1:p1@remote-box", "claude"); st != localPaneWorkQuiet {
			t.Fatalf("remote pane probe = %v, want localPaneWorkQuiet", st)
		}
	})
}

func TestHibernationPostFlushDetectsLateTranscriptAndScreenToolEvidence(t *testing.T) {
	for _, mode := range []string{"topic", "retire", "gc"} {
		for _, kind := range []string{"late-tx", "late-screen-tool", "control"} {
			t.Run(mode+"_"+kind, func(t *testing.T) {
				node := &gcMockNode{panes: []gcMockPane{{
					name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "cursor", status: "done", sess: "sess-post", screen: "❯ ",
				}}}
				srv, sp := newWorkerGCTestEnv(t, node, nil)
				sp.workerOneShotGrace = 5 * time.Millisecond
				stopDrainTimingsMu.Lock()
				stopDrainTimingsOverride[sp] = stopDrainTimings{freshWindow: 90 * time.Second, maxWait: 50 * time.Millisecond, poll: time.Millisecond, idleSettle: time.Millisecond}
				stopDrainTimingsMu.Unlock()
				t.Cleanup(func() {
					sp.cancelAllWorkerOneShotRetires()
					stopDrainTimingsMu.Lock()
					delete(stopDrainTimingsOverride, sp)
					stopDrainTimingsMu.Unlock()
				})

				w := &Worker{
					Name: "wk", Thread: mainThread, Topic: "PostFlush", Kind: "cursor", Cwd: sp.dir,
					CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
					PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-post",
					Status: workerStatusWaiting, OneShot: true,
					LastReport: "complete", ReportAt: time.Now().Add(-20 * time.Minute),
				}
				sp.mu.Lock()
				sp.installWorkerGenerationLocked(w)
				sp.mu.Unlock()

				if kind == "late-tx" {
					writeACPTestTranscript(t, sp, w.Kind, w.Session, w.PaneID, []map[string]any{
						{"type": "user", "text": "task"},
						{"type": "tool", "id": "t1", "title": "Bash", "kind": "command", "input": "collie report complete", "output": "ok", "status": "done"},
					})
				}

				injected := false
				sp.flushSaveFn = func(db *sql.DB, st *State, del []string, cache *flushCache) (map[string]string, error) {
					delta, err := saveStateCachedWithSearchDelta(db, st, del, cache)
					if err != nil || injected || st.Workers["wk"] == nil || !st.Workers["wk"].Hibernating {
						return delta, err
					}
					injected = true
					switch kind {
					case "late-tx":
						writeACPTestTranscript(t, sp, w.Kind, w.Session, w.PaneID, []map[string]any{
							{"type": "user", "text": "task"},
							{"type": "tool", "id": "t1", "title": "Bash", "kind": "command", "input": "collie report complete", "output": "ok", "status": "done"},
							{"type": "tool", "id": "t2", "title": "Bash", "kind": "command", "input": "go test ./...", "output": "running", "status": "running"},
						})
					case "late-screen-tool":
						node.mu.Lock()
						node.panes[0].screen = "⏺ Bash(collie report complete)\n⏺ Bash(go test ./...)\n❯ "
						node.mu.Unlock()
					}
					return delta, nil
				}

				code := 0
				switch mode {
				case "topic":
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"PostFlush","release_done_oneshots":true}`))
					srv.superTopicClose(rec, req)
					code = rec.Code
				case "retire":
					sp.mu.Lock()
					sp.scheduleWorkerOneShotRetireLocked(w, w.ReportAt)
					sp.mu.Unlock()
					sp.workerOneShotWG.Wait()
				case "gc":
					live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Workspace: w.WorkspaceID, Kind: w.Kind, Status: "done", Session: w.Session}}
					sp.runWorkerGCSweep(t.Context(), live, map[string]bool{"": true}, time.Now())
				}

				if !injected {
					t.Fatal("phase 1 flush barrier was not reached")
				}
				if kind == "control" {
					if !w.Ended || w.Status != workerStatusDone || len(node.closedWS) != 1 {
						t.Fatalf("control failed to close: ended=%v status=%s closed=%v", w.Ended, w.Status, node.closedWS)
					}
					return
				}
				if w.Ended || w.Hibernating || w.Status != workerStatusWaiting || len(node.closedWS) != 0 || (mode == "topic" && code != http.StatusConflict) {
					t.Fatalf("late %s must veto %s close and roll back: code=%d ended=%v hib=%v status=%s closed=%v",
						kind, mode, code, w.Ended, w.Hibernating, w.Status, node.closedWS)
				}
			})
		}
	}
}

func TestOneShotReportBindingInvalidationAcrossRebindAndSQLiteReload(t *testing.T) {
	for _, tc := range []string{"session-rebind", "pane-rebind", "workspace-rebind", "empty-session-fill"} {
		t.Run(tc, func(t *testing.T) {
			node := &gcMockNode{panes: []gcMockPane{{
				name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "cursor", status: "done", sess: "sess-1", screen: "❯ ",
			}}}
			srv, sp := newWorkerGCTestEnv(t, node, nil)
			now := time.Now()
			w := &Worker{
				Name: "wk", Thread: mainThread, Topic: "Rebind", Kind: "cursor", Cwd: sp.dir,
				CreatedBy: routerName, CreatedAt: now.Add(-time.Hour),
				PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-1",
				Status: workerStatusWaiting, OneShot: true,
				LastReport: "complete", ReportAt: now.Add(-20 * time.Minute),
			}
			if tc == "empty-session-fill" {
				w.Session = ""
			}
			sp.mu.Lock()
			sp.installWorkerGenerationLocked(w)
			sp.initWorkerRetryMapsLocked()
			sp.workerBgCheckAt[w.Name] = now
			sp.mu.Unlock()

			la := liveAgent{Pane: w.PaneID, Name: w.Name, Workspace: w.WorkspaceID, Kind: w.Kind, Status: "done", Session: "sess-2"}
			switch tc {
			case "pane-rebind":
				la.Pane = "ws1:p2"
				la.Session = w.Session
				node.panes[0].paneID = la.Pane
			case "workspace-rebind":
				la.Workspace = "ws2"
				la.Session = w.Session
				node.panes[0].wsID = la.Workspace
			case "session-rebind", "empty-session-fill":
				node.panes[0].sess = la.Session
			}
			live := map[string]liveAgent{w.Name: la}
			byPane := map[string]liveAgent{la.Pane: la}
			sp.tickWorker(t.Context(), t.Context(), w.Name, live, byPane, map[string]bool{"": true}, nil, false, now, now)

			if err := sp.flushErr(); err != nil {
				t.Fatalf("flushErr: %v", err)
			}
			reloaded, err := loadState(sp.db, sp.dir)
			if err != nil {
				t.Fatalf("loadState: %v", err)
			}
			rw := reloaded.Workers[w.Name]
			if rw == nil {
				t.Fatal("reloaded worker missing")
			}
			wantValid := tc == "empty-session-fill"
			if got := workerReportMatchesBinding(rw, rw.ReportAt); got != wantValid {
				t.Fatalf("reloaded workerReportMatchesBinding = %v, want %v (reportInvalidatedAt=%v, reportSess=%q, sess=%q)",
					got, wantValid, rw.ReportInvalidatedAt, rw.ReportSession, rw.Session)
			}

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Rebind","release_done_oneshots":true}`))
			srv.superTopicClose(rec, req)
			if wantValid {
				if rec.Code != http.StatusOK || !w.Ended {
					t.Fatalf("empty-session fill should still allow release: code=%d ended=%v", rec.Code, w.Ended)
				}
			} else {
				if rec.Code != http.StatusConflict || w.Ended || len(node.closedWS) != 0 {
					t.Fatalf("%s must invalidate prior report: code=%d ended=%v closed=%v", tc, rec.Code, w.Ended, node.closedWS)
				}
			}
		})
	}
}

func TestHibernationLiveIdentityRequiresAgentAndMatchingEngine(t *testing.T) {
	setup := func(t *testing.T, workerKind, paneKind, liveSess string) (*Server, *Super, *gcMockNode, *Worker) {
		t.Helper()
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: paneKind, status: "done", sess: liveSess, screen: "❯ ",
		}}}
		srv, sp := newWorkerGCTestEnv(t, node, nil)
		w := &Worker{
			Name: "wk", Thread: mainThread, Topic: "Identity", Kind: workerKind, Cwd: sp.dir,
			CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
			PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-1",
			Status: workerStatusWaiting, OneShot: true,
			LastReport: "complete", ReportAt: time.Now().Add(-20 * time.Minute),
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.mu.Unlock()
		return srv, sp, node, w
	}

	t.Run("empty agent.list rejects resumable hibernation", func(t *testing.T) {
		srv, sp, node, w := setup(t, "claude", "claude", "sess-1")
		srv.herdr.local.conn = &herdrConn{dial: func(ctx context.Context) (net.Conn, error) {
			c, s := net.Pipe()
			go func() {
				defer s.Close()
				var req struct {
					ID     string
					Method string
					Params map[string]any
				}
				if err := json.NewDecoder(bufio.NewReader(s)).Decode(&req); err != nil {
					return
				}
				env := map[string]any{"id": req.ID}
				if req.Method == "agent.list" {
					env["result"] = map[string]any{"agents": []any{}}
				} else if res, err := node.handle(req.Method, req.Params); err == nil {
					env["result"] = res
				} else {
					env["error"] = err
				}
				_ = json.NewEncoder(s).Encode(env)
			}()
			return c, nil
		}}
		if ok, _, err := sp.verifyLivePaneForHibernation(t.Context(), w, w.Session, false); err != nil || ok {
			t.Fatalf("empty agent.list must fail verification: ok=%v err=%v", ok, err)
		}
		// Startup fault cleanup still accepts empty agent.list for an empty shell.
		faultW := *w
		faultW.Session = ""
		faultW.StartupFailed = true
		faultW.Status = workerStatusFailed
		if ok, _, err := sp.verifyLivePaneForHibernation(t.Context(), &faultW, "", true); err != nil || !ok {
			t.Fatalf("startup fault with empty agent.list should remain allowed: ok=%v err=%v", ok, err)
		}
	})

	t.Run("engine mismatch with empty live session is rejected", func(t *testing.T) {
		_, sp, _, w := setup(t, "cursor", "codex", "")
		if ok, _, err := sp.verifyLivePaneForHibernation(t.Context(), w, w.Session, false); err != nil || ok {
			t.Fatalf("cursor vs codex engine conflict must fail verification: ok=%v err=%v", ok, err)
		}
	})

	t.Run("canonical engine aliases match", func(t *testing.T) {
		for _, pair := range [][2]string{{"antigravity", "agy"}, {"cursor-agent", "cursor"}, {"oh-my-pi", "omp"}} {
			_, sp, _, w := setup(t, pair[0], pair[1], "sess-1")
			if ok, _, err := sp.verifyLivePaneForHibernation(t.Context(), w, w.Session, false); err != nil || !ok {
				t.Fatalf("alias pair %v should pass verification: ok=%v err=%v", pair, ok, err)
			}
		}
	})
}

func TestOneShotPostReportVetoSurvivesWaitingToDoneSettlement(t *testing.T) {
	for _, kind := range []string{"lifecycle", "screen"} {
		t.Run(kind, func(t *testing.T) {
			node := &gcMockNode{panes: []gcMockPane{{
				name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-1", screen: "❯ ",
			}}}
			srv, sp := newWorkerGCTestEnv(t, node, nil)
			sp.workerOneShotGrace = time.Hour
			now := time.Now()
			w := &Worker{
				Name: "wk", Thread: mainThread, Topic: "Veto", Kind: "claude", Cwd: sp.dir,
				CreatedBy: routerName, CreatedAt: now.Add(-time.Hour),
				PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-1",
				Status: workerStatusWaiting, OneShot: true,
				LastReport: "complete", ReportAt: now.Add(-20 * time.Minute),
			}
			sp.mu.Lock()
			sp.installWorkerGenerationLocked(w)
			sp.initWorkerRetryMapsLocked()
			sp.workerReportState[w.Name] = workerReportTrack{reportAt: w.ReportAt, paneID: w.PaneID, waitingBg: true}
			if kind == "lifecycle" {
				sp.markWorkerPostReportWorkLocked(w.Name)
			} else {
				sp.observeWorkerPostReportScreenLocked(w.Name, w.PaneID, ReadResult{
					Text: "⏺ Bash(collie report complete)\n⏺ Bash(go test ./...)\n❯ ",
				}, now)
			}
			sp.mu.Unlock()

			// Settle waiting -> done (deletes workerReportState for notification dedup).
			sp.testSettleWorker(t.Context(), w, false, "done", false)
			if _, stillTracked := sp.workerReportState[w.Name]; stillTracked {
				t.Fatal("settlement should clear workerReportState notification dedup")
			}

			// Old report must STILL be vetoed for topic release.
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Veto","release_done_oneshots":true}`))
			srv.superTopicClose(rec, req)
			if rec.Code != http.StatusConflict || w.Ended || len(node.closedWS) != 0 {
				t.Fatalf("%s veto lost across settlement: code=%d ended=%v closed=%v", kind, rec.Code, w.Ended, node.closedWS)
			}

			// A fresh completion report supersedes the old veto.
			if err := sp.reportWorkerWithOpts(w.Name, "", "final complete", true); err != nil {
				t.Fatal(err)
			}
			sp.cancelAllWorkerOneShotRetires()
			rec2 := httptest.NewRecorder()
			req2 := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Veto","release_done_oneshots":true}`))
			srv.superTopicClose(rec2, req2)
			if rec2.Code != http.StatusOK || !w.Ended {
				t.Fatalf("new report should supersede prior veto: code=%d ended=%v", rec2.Code, w.Ended)
			}
		})
	}
}

func TestHibernationPhase1PersistFailureAbortsAndRollsBack(t *testing.T) {
	for _, mode := range []string{"topic", "retire", "gc"} {
		t.Run(mode, func(t *testing.T) {
			node := &gcMockNode{panes: []gcMockPane{{
				name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-fill-" + mode, screen: "❯ ",
			}}}
			srv, sp := newWorkerGCTestEnv(t, node, nil)
			sp.workerOneShotGrace = 5 * time.Millisecond
			t.Cleanup(func() { sp.cancelAllWorkerOneShotRetires() })

			w := &Worker{
				Name: "wk", Thread: mainThread, Topic: "PersistFail", Kind: "claude", Cwd: sp.dir,
				CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
				PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "",
				Status: workerStatusWaiting, OneShot: true,
				LastReport: "complete", ReportAt: time.Now().Add(-20 * time.Minute),
			}
			sp.mu.Lock()
			sp.installWorkerGenerationLocked(w)
			sp.changedLocked()
			sp.mu.Unlock()
			if err := sp.flushErr(); err != nil {
				t.Fatal(err)
			}
			if _, err := sp.db.Exec("CREATE TRIGGER reject_hib BEFORE INSERT ON workers WHEN json_extract(NEW.data,'$.hibernating')=1 BEGIN SELECT RAISE(ABORT,'phase1-reject'); END"); err != nil {
				t.Fatal(err)
			}

			var rec *httptest.ResponseRecorder
			switch mode {
			case "topic":
				rec = httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"PersistFail","release_done_oneshots":true}`))
				srv.superTopicClose(rec, req)
			case "retire":
				sp.mu.Lock()
				sp.scheduleWorkerOneShotRetireLocked(w, w.ReportAt)
				sp.mu.Unlock()
				sp.workerOneShotWG.Wait()
			case "gc":
				live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Workspace: w.WorkspaceID, Kind: w.Kind, Status: "done", Session: node.panes[0].sess}}
				sp.runWorkerGCSweep(t.Context(), live, map[string]bool{"": true}, time.Now())
			}

			if len(node.closedWS) != 0 || w.Ended || w.Hibernating || w.Status != workerStatusWaiting || w.Session != "" || len(sp.gc.closing) != 0 {
				t.Fatalf("mode=%s failed phase 1 persist must abort and restore original binding: closed=%v ended=%v hib=%v status=%s sess=%q closing=%d",
					mode, node.closedWS, w.Ended, w.Hibernating, w.Status, w.Session, len(sp.gc.closing))
			}
			if mode == "topic" && (rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"release_persist_failed"`)) {
				t.Fatalf("topic close should report persist failure: code=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestTopicCloseConcurrentRollbackableHibernationBlocksClose(t *testing.T) {
	node := &gcMockNode{panes: []gcMockPane{{
		name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-1", screen: "❯ ",
	}}}
	srv, sp := newWorkerGCTestEnv(t, node, nil)
	w := &Worker{
		Name: "wk", Thread: mainThread, Topic: "ConcurrentTopic", Kind: "claude", Cwd: sp.dir,
		CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
		PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-1",
		Status: workerStatusWaiting, OneShot: true,
		LastReport: "complete", ReportAt: time.Now().Add(-20 * time.Minute),
	}
	sp.mu.Lock()
	sp.installWorkerGenerationLocked(w)
	sp.mu.Unlock()

	entered := make(chan struct{})
	release := make(chan struct{})
	node.onClose = func(ws string) (bool, error) {
		close(entered)
		<-release
		return false, &HerdrError{Code: "busy", Message: "node busy"}
	}

	post := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"ConcurrentTopic","release_done_oneshots":true}`))
		srv.superTopicClose(rec, req)
		return rec
	}

	firstCh := make(chan *httptest.ResponseRecorder, 1)
	go func() { firstCh <- post() }()
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		t.Fatal("first close did not reach workspace.close")
	}

	second := post()
	close(release)
	first := <-firstCh

	_, closed := sp.st.ClosedTopics[cleanClosedTopicKey(w.Topic)]
	if second.Code != http.StatusConflict || closed || first.Code != http.StatusConflict || w.Ended || w.Hibernating || w.Status != workerStatusWaiting || len(sp.gc.closing) != 0 {
		t.Fatalf("concurrent close must not commit while hibernation can roll back: first=%d second=%d closed=%v ended=%v hib=%v status=%s closing=%d",
			first.Code, second.Code, closed, w.Ended, w.Hibernating, w.Status, len(sp.gc.closing))
	}
}

func TestPaneRealNodeRelativeSymlinkParentResolutionAndValueFlags(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires /proc/<pid>/cwd inspection")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFile := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linkFile := func(target, link string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	const jobCode = "console.log('ready');process.stdin.resume()"
	job := filepath.Join(dir, "jobs", "standalone.mjs")
	writeFile(job, jobCode)
	bundle := filepath.Join(dir, "agentmemory", "dist", "standalone.mjs")
	genericMCP := filepath.Join(dir, "plugin", "mcp", "server.mjs")

	cases := []struct {
		name string
		prep func() []string
	}{
		{
			name: "relative_symlink_to_job",
			prep: func() []string {
				_ = os.Remove(bundle)
				linkFile(job, bundle)
				return []string{"./agentmemory/dist/standalone.mjs"}
			},
		},
		{
			name: "node_parent_resolution_divergence",
			prep: func() []string {
				_ = os.Remove(bundle)
				writeFile(bundle, "throw Error('must not run bundle')")
				sub := filepath.Join(filepath.Dir(bundle), "sub")
				if err := os.MkdirAll(sub, 0o700); err != nil {
					t.Fatal(err)
				}
				alias := filepath.Join(dir, "jobs", "alias")
				_ = os.Remove(alias)
				linkFile(sub, alias)
				return []string{filepath.Join(dir, "jobs", "alias") + "/../standalone.mjs"}
			},
		},
		{
			name: "generic_mcp_symlink_to_job",
			prep: func() []string {
				_ = os.Remove(genericMCP)
				linkFile(job, genericMCP)
				return []string{genericMCP}
			},
		},
		{
			name: "generic_package_fallback_symlink_to_job",
			prep: func() []string {
				p := filepath.Join(dir, "node_modules", "mcp-support", "agentmemory", "dist", "standalone.mjs")
				_ = os.Remove(p)
				linkFile(job, p)
				return []string{p}
			},
		},
		{
			name: "value_flag_bundle_then_eval",
			prep: func() []string {
				_ = os.Remove(bundle)
				writeFile(bundle, "void 0")
				return []string{"--trace-event-categories", bundle, "--eval=" + jobCode}
			},
		},
		{
			name: "value_flag_generic_mcp_then_eval",
			prep: func() []string {
				_ = os.Remove(genericMCP)
				writeFile(genericMCP, "void 0")
				return []string{"--trace-event-categories", genericMCP, "--eval=" + jobCode}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argv := tc.prep()
			proc := nodetest.Start(t, nodetest.Options{Dir: dir, Timeout: 10 * time.Second}, argv...)
			if line, err := bufio.NewReader(proc.Stdout).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("node not ready: line=%q err=%v", line, err)
			}
			node := &gcMockNode{
				panes:       []gcMockPane{{name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-1", screen: "❯ "}},
				processInfo: map[string]PaneProcessInfo{"ws1:p1": {ShellPID: os.Getpid()}},
			}
			srv, _ := newWorkerGCTestEnv(t, node, nil)
			if got := srv.probeLocalPaneWork(t.Context(), "ws1:p1", "claude"); got != localPaneWorkActive {
				t.Fatalf("%s: probeLocalPaneWork = %v, want localPaneWorkActive", tc.name, got)
			}
		})
	}

	// Unknown value-taking flags must fail closed, while known flags (--import, --no-warnings) keep working.
	if got := nodeScriptArg([]string{"--unknown-future-opt", "/opt/agentmemory/dist/standalone.mjs"}); got != "" {
		t.Fatalf("unknown node flag must fail closed, got %q", got)
	}
	if got := nodeScriptArg([]string{"--import", "./preload.mjs", "--no-warnings", "/opt/agentmemory/dist/standalone.mjs"}); got != "/opt/agentmemory/dist/standalone.mjs" {
		t.Fatalf("known flags must preserve script entrypoint, got %q", got)
	}
}

func TestProbeLocalPaneWorkMissingRootPIDUncertain(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux /proc verification")
	}
	const missingPID = 9999999
	if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(missingPID), "stat")); !os.IsNotExist(err) {
		t.Skip("missingPID unexpectedly exists on host")
	}
	node := &gcMockNode{
		panes:       []gcMockPane{{name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-1", screen: "❯ "}},
		processInfo: map[string]PaneProcessInfo{"ws1:p1": {ShellPID: missingPID}},
	}
	srv, sp := newWorkerGCTestEnv(t, node, nil)
	if got := srv.probeLocalPaneWork(t.Context(), "ws1:p1", "claude"); got != localPaneWorkUncertain {
		t.Fatalf("missing positive ShellPID must return localPaneWorkUncertain, got %v", got)
	}
	// Remote pane retains non-applicable quiet semantics without local PID probing.
	if got := srv.probeLocalPaneWork(t.Context(), "ws1:p1@remote-box", "claude"); got != localPaneWorkQuiet {
		t.Fatalf("remote pane must stay quiet, got %v", got)
	}
	w := &Worker{
		Name: "wk", Thread: mainThread, Topic: "MissingRoot", Kind: "claude", Cwd: sp.dir,
		CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
		PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-1",
		Status: workerStatusWaiting, OneShot: true,
		LastReport: "complete", ReportAt: time.Now().Add(-20 * time.Minute),
	}
	sp.mu.Lock()
	sp.installWorkerGenerationLocked(w)
	sp.mu.Unlock()
	rec := httptest.NewRecorder()
	srv.superTopicClose(rec, httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"MissingRoot","release_done_oneshots":true}`)))
	if rec.Code != http.StatusConflict || w.Ended || len(node.closedWS) != 0 {
		t.Fatalf("missing root PID must block topic release: code=%d ended=%v closed=%v", rec.Code, w.Ended, node.closedWS)
	}
}

func TestTranscriptPostReportImmediateNewTurnAndMissingTimestamps(t *testing.T) {
	t.Parallel()
	reportAt := time.Now().Add(-2 * time.Second).Truncate(time.Millisecond)
	at := reportAt.UnixMilli()

	t.Run("immediate_new_user_and_running_tool", func(t *testing.T) {
		msgs := []*Message{
			{Kind: "user", StartedAt: at - 10000},
			{Kind: "tool", Category: "command", Name: "Bash", Input: "collie report --done complete", Status: "done", StartedAt: at - 20},
			{Kind: "user", StartedAt: at + 700},
			{Kind: "tool", Category: "command", Name: "Bash", Input: "go test ./...", Status: "running", StartedAt: at + 800},
		}
		if !transcriptHasPostReportWork(msgs, reportAt, time.Time{}) {
			t.Fatal("immediate post-report user turn + running tool must be detected")
		}
	})

	t.Run("missing_timestamps_after_report_anchor", func(t *testing.T) {
		msgs := []*Message{
			{Kind: "user", StartedAt: at - 10000},
			{Kind: "tool", Category: "command", Name: "Bash", Input: "collie report --done complete", Status: "done", StartedAt: at - 20},
			{Kind: "user", StartedAt: 0},
			{Kind: "tool", Category: "command", Name: "Bash", Input: "go test ./...", Status: "running", StartedAt: 0},
		}
		if !transcriptHasPostReportWork(msgs, reportAt, time.Time{}) {
			t.Fatal("untimestamped follow-up turn after report anchor must be detected")
		}
	})

	t.Run("quiet_control", func(t *testing.T) {
		msgs := []*Message{
			{Kind: "user", StartedAt: at - 10000},
			{Kind: "tool", Category: "command", Name: "Bash", Input: "collie report --done complete", Status: "done", StartedAt: at - 20},
		}
		if transcriptHasPostReportWork(msgs, reportAt, time.Time{}) {
			t.Fatal("quiet report transcript must not report post-report work")
		}
	})
}

func TestHibernationPostFlushLastAgentGetConflictErrorAndProvisionalSessionRollback(t *testing.T) {
	for _, scenario := range []string{"working", "blocked", "session_conflict", "agent_get_error", "provisional_session_conflict"} {
		t.Run(scenario, func(t *testing.T) {
			node := &gcMockNode{panes: []gcMockPane{{
				name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "cursor", status: "done", sess: "sess-a", screen: "❯ ",
			}}}
			srv, sp := newWorkerGCTestEnv(t, node, nil)
			origSess := "sess-a"
			if scenario == "provisional_session_conflict" {
				origSess = ""
			}
			reportAt := time.Now().Add(-20 * time.Minute).Truncate(time.Millisecond)
			w := &Worker{
				Name: "wk", Thread: mainThread, Topic: "DetailTopic", Kind: "cursor", Cwd: sp.dir,
				CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
				PaneID: "ws1:p1", WorkspaceID: "ws1", Session: origSess,
				Status: workerStatusWaiting, OneShot: true,
				LastReport: "complete", ReportAt: reportAt,
			}
			sp.mu.Lock()
			sp.installWorkerGenerationLocked(w)
			sp.changedLocked()
			sp.mu.Unlock()
			if err := sp.flushErr(); err != nil {
				t.Fatal(err)
			}

			phase1Done := false
			sp.flushSaveFn = func(db *sql.DB, st *State, del []string, cache *flushCache) (map[string]string, error) {
				delta, err := saveStateCachedWithSearchDelta(db, st, del, cache)
				if err != nil || phase1Done || !st.Workers["wk"].Hibernating {
					return delta, err
				}
				phase1Done = true
				if scenario == "provisional_session_conflict" {
					node.mu.Lock()
					node.panes[0].sess = "sess-b"
					node.mu.Unlock()
				}
				return delta, nil
			}

			if scenario != "provisional_session_conflict" {
				srv.herdr.local.conn = &herdrConn{dial: func(_ context.Context) (net.Conn, error) {
					c1, c2 := net.Pipe()
					go func() {
						defer c2.Close()
						var req struct {
							ID     string         `json:"id"`
							Method string         `json:"method"`
							Params map[string]any `json:"params"`
						}
						if err := json.NewDecoder(bufio.NewReader(c2)).Decode(&req); err != nil {
							return
						}
						env := map[string]any{"id": req.ID}
						if phase1Done && req.Method == "agent.get" {
							if scenario == "agent_get_error" {
								env["error"] = &HerdrError{Code: "unavailable", Message: "temp"}
							} else {
								st, sess := "done", "sess-a"
								switch scenario {
								case "working", "blocked":
									st = scenario
								case "session_conflict":
									sess = "sess-b"
								}
								env["result"] = map[string]any{
									"agent": map[string]any{
										"name":          "wk",
										"agent":         "cursor",
										"agent_status":  st,
										"agent_session": map[string]any{"kind": "id", "value": sess},
									},
								}
							}
						} else if res, herr := node.handle(req.Method, req.Params); herr != nil {
							env["error"] = herr
						} else {
							env["result"] = res
						}
						_ = json.NewEncoder(c2).Encode(env)
					}()
					return c1, nil
				}}
			}

			rec := httptest.NewRecorder()
			srv.superTopicClose(rec, httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"DetailTopic","release_done_oneshots":true}`)))
			if !phase1Done || rec.Code != http.StatusConflict || w.Ended || w.Hibernating || len(node.closedWS) != 0 {
				t.Fatalf("%s: expected 409 rollback, got code=%d ended=%v hib=%v closed=%v", scenario, rec.Code, w.Ended, w.Hibernating, node.closedWS)
			}
			if scenario == "provisional_session_conflict" {
				if w.Session != "" {
					t.Fatalf("provisional session must be restored to empty on conflict rollback, got %q", w.Session)
				}
				loaded, err := loadState(sp.db, sp.dir)
				if err != nil {
					t.Fatal(err)
				}
				lw := loaded.Workers["wk"]
				if lw == nil || lw.Session != "" || lw.ReportInvalidatedAt.IsZero() {
					t.Fatalf("SQLite reload must preserve cleared provisional session and persisted invalidation: %+v", lw)
				}
			}
		})
	}
}

func TestConfirmedPostReportWorkVetoPersistsAcrossRetryAndReload(t *testing.T) {
	node := &gcMockNode{panes: []gcMockPane{{
		name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-1", screen: "❯ ",
	}}}
	srv, sp := newWorkerGCTestEnv(t, node, nil)
	reportAt := time.Now().Add(-20 * time.Minute).Truncate(time.Millisecond)
	w := &Worker{
		Name: "wk", Thread: mainThread, Topic: "PersistVetoTopic", Kind: "claude", Cwd: sp.dir,
		CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
		PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-1",
		Status: workerStatusWaiting, OneShot: true,
		LastReport: "complete", ReportAt: reportAt,
	}
	sp.mu.Lock()
	sp.installWorkerGenerationLocked(w)
	sp.changedLocked()
	sp.mu.Unlock()
	if err := sp.flushErr(); err != nil {
		t.Fatal(err)
	}

	injected := false
	sp.flushSaveFn = func(db *sql.DB, st *State, del []string, cache *flushCache) (map[string]string, error) {
		delta, err := saveStateCachedWithSearchDelta(db, st, del, cache)
		if err == nil && !injected && st.Workers["wk"].Hibernating {
			injected = true
			node.mu.Lock()
			node.panes[0].screen = "⏺ Bash(collie report --done complete)\n⏺ Bash(go test ./...)\n❯ "
			node.mu.Unlock()
		}
		return delta, err
	}

	rec1 := httptest.NewRecorder()
	srv.superTopicClose(rec1, httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"PersistVetoTopic","release_done_oneshots":true}`)))
	if !injected || rec1.Code != http.StatusConflict || w.Ended || w.Hibernating || len(node.closedWS) != 0 {
		t.Fatalf("first attempt must veto on screen post-report tool: code=%d ended=%v hib=%v", rec1.Code, w.Ended, w.Hibernating)
	}
	// Clear the screen (simulating scroll-off) and reload from SQLite into a fresh Super.
	node.mu.Lock()
	node.panes[0].screen = "❯ "
	node.mu.Unlock()

	loaded, err := loadState(sp.db, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	srv2, sp2 := newWorkerGCTestEnv(t, node, nil)
	sp2.st = loaded
	sp2.db = sp.db
	sp2.dir = sp.dir
	srv2.home = sp.dir
	w2 := sp2.st.Workers["wk"]
	if w2 == nil || !sp2.workerReportRetireVetoedLocked(w2, reportAt, false) {
		t.Fatalf("confirmed post-report work veto must survive SQLite reload: %+v", w2)
	}
	rec2 := httptest.NewRecorder()
	srv2.superTopicClose(rec2, httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"PersistVetoTopic","release_done_oneshots":true}`)))
	if rec2.Code != http.StatusConflict || w2.Ended || len(node.closedWS) != 0 {
		t.Fatalf("stale report must remain vetoed after screen scroll-off and reload: code=%d ended=%v closed=%v", rec2.Code, w2.Ended, node.closedWS)
	}
}

func TestPaneRealNodePathAmbiguityAndOptionModes(t *testing.T) {
	// Unknown --no-* and --*=* options must fail closed.
	for _, flag := range []string{"--never-supported", "--no-never-supported", "--never-supported=1"} {
		for _, p := range []string{"/opt/agentmemory/dist/standalone.js", "/opt/mcp/server.js"} {
			argv := []string{"node", flag, p}
			if nodeScriptArg(argv[1:]) != "" || paneAgentMemorySidecarArgv(argv) || paneMCPServer(argv) || panePersistentHelper(argv) {
				t.Fatalf("unrecognized option %q must fail closed for %s", flag, p)
			}
		}
	}
	if runtime.GOOS != "linux" {
		t.Skip("real /proc cwd and live file checks require Linux")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	const heartbeat = "setInterval(()=>console.log('alive'),25)"
	for _, scenario := range []string{"control-bundle", "trailing", "chdir", "removed-alias", "folder", "snapshot", "run"} {
		t.Run(scenario, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			bundle := filepath.Join(dir, "agentmemory", "dist", "standalone.js")
			work := filepath.Join(dir, "work.js")
			writeF := func(p, body string) {
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			linkF := func(dst, src string) {
				if err := os.MkdirAll(filepath.Dir(src), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dst, src); err != nil {
					t.Fatal(err)
				}
			}
			writeF(work, heartbeat)
			if scenario != "folder" && scenario != "removed-alias" {
				writeF(bundle, "throw new Error('wrong entrypoint')")
			}
			runDir := dir
			var args []string
			switch scenario {
			case "control-bundle":
				writeF(bundle, heartbeat)
				args = []string{bundle}
			case "trailing":
				linkF(work, bundle+" ")
				args = []string{bundle + " "}
			case "chdir":
				linkF(work, filepath.Join(dir, "before", "agentmemory", "dist", "standalone.js"))
				writeF(work, "process.chdir('..');"+heartbeat)
				runDir = filepath.Join(dir, "before")
				args = []string{"./agentmemory/dist/standalone.js"}
			case "removed-alias":
				linkF(work, bundle)
				writeF(work, "require('fs').unlinkSync(process.argv[1]);"+heartbeat)
				args = []string{bundle}
			case "folder":
				linkF(work, filepath.Join(bundle, "index.js"))
				args = []string{bundle}
			case "snapshot":
				args = []string{"--build-snapshot", work, bundle}
			case "run":
				writeF(filepath.Join(dir, "package.json"), `{"scripts":{"task":"node work.js"}}`)
				args = []string{"--run=task", bundle}
			}
			proc := nodetest.Start(t, nodetest.Options{Dir: runDir, Timeout: 20 * time.Second}, args...)
			rd := bufio.NewReader(proc.Stdout)
			if line, err := rd.ReadString('\n'); err != nil || line != "alive\n" {
				t.Fatalf("missing heartbeat: %q %v", line, err)
			}
			node := &gcMockNode{
				panes: []gcMockPane{{name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "s1", screen: "❯ "}},
				processInfo: map[string]PaneProcessInfo{
					"ws1:p1": {ShellPID: os.Getpid()},
				},
			}
			srv, _ := newWorkerGCTestEnv(t, node, nil)
			probe := srv.probeLocalPaneWork(context.Background(), "ws1:p1", "claude")
			if scenario == "control-bundle" {
				if probe != localPaneWorkQuiet {
					t.Fatalf("control-bundle expected quiet, got %v", probe)
				}
				return
			}
			if probe != localPaneWorkActive {
				t.Fatalf("%s expected localPaneWorkActive, got %v", scenario, probe)
			}
		})
	}
}

func TestTranscriptAnchorParallelToolsAndStrictFreshness(t *testing.T) {
	t.Parallel()
	reportAt := time.Now().Add(-5 * time.Second).Truncate(time.Millisecond)
	at := reportAt.UnixMilli()

	// Parallel running sibling tool with durationMs=0 must veto.
	parallelMsgs := []*Message{
		{Kind: "user", StartedAt: at - 4000},
		{Kind: "tool", Category: "command", Name: "Bash", Input: "go test ./...", Status: "running", StartedAt: at - 1500, DurationMs: 0},
		{Kind: "tool", Category: "command", Name: "Bash", Input: "collie report --done ok", Status: "done", StartedAt: at - 20},
	}
	if !transcriptHasPostReportWork(parallelMsgs, reportAt, time.Time{}) {
		t.Fatal("parallel running tool with durationMs=0 must veto")
	}

	// Subsequent failed or still-running report command must not preempt the earlier committed anchor.
	for _, st := range []string{"failed", "running"} {
		msgs := []*Message{
			{Kind: "user", StartedAt: at - 10000},
			{Kind: "tool", Category: "command", Name: "Bash", Input: "collie report --done ok", Status: "done", StartedAt: at - 600},
			{Kind: "user", StartedAt: at + 700},
			{Kind: "tool", Category: "command", Name: "Bash", Input: "go test ./...", Status: "running", StartedAt: at + 800},
			{Kind: "tool", Category: "command", Name: "Bash", Input: "collie report retry", Status: st, Error: st == "failed", StartedAt: at + 1000},
		}
		if !transcriptHasPostReportWork(msgs, reportAt, time.Time{}) {
			t.Fatalf("trailing %s report command must not hide post-report work", st)
		}
	}

	// Clock-shifted follow-up user turn after report anchor.
	shifted := []*Message{
		{Kind: "user", StartedAt: at - 10000},
		{Kind: "tool", Category: "command", Name: "Bash", Input: "collie report --done ok", Status: "done", StartedAt: at - 600},
		{Kind: "user", StartedAt: at - 100},
		{Kind: "tool", Category: "command", Name: "Bash", Input: "go test ./...", Status: "done", StartedAt: at + 800},
	}
	if !transcriptHasPostReportWork(shifted, reportAt, time.Time{}) {
		t.Fatal("clock-shifted follow-up turn after report anchor must be detected")
	}

	// Strict freshness check rejects same-size rewrite, removed file, directory replacement,
	// empty truncation, and unterminated trailing JSONL lines.
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	line1 := `{"type":"user","text":"init","ts":1}` + "\n"
	line2 := `{"type":"tool","id":"r","kind":"command","title":"Bash","input":"collie report --done ok","status":"done","ts":2}` + "\n"
	pad := `{"type":"assistant","id":"n","text":"` + strings.Repeat(".", 120) + `"}` + "\n"
	if err := os.WriteFile(path, []byte(line1+line2+pad), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, ok := readFreshStrictTranscript(path, "cursor")
	if !ok || len(tr.view()) != 3 {
		t.Fatalf("expected initial strict transcript read to succeed, ok=%v", ok)
	}
	// Same-size rewrite containing a running tool.
	origLen := len(line1 + line2 + pad)
	jobLine := `{"type":"tool","id":"j","kind":"command","title":"Bash","input":"go test ./...","status":"running","ts":3}`
	rewritten := line1 + line2 + jobLine + strings.Repeat(" ", origLen-len(line1+line2+jobLine)-1) + "\n"
	if len(rewritten) != origLen {
		t.Fatalf("fixture length mismatch: %d vs %d", len(rewritten), origLen)
	}
	if err := os.WriteFile(path, []byte(rewritten), 0o600); err != nil {
		t.Fatal(err)
	}
	tr2, ok := readFreshStrictTranscript(path, "cursor")
	if !ok || !transcriptHasPostReportWork(tr2.view(), time.UnixMilli(2), time.Time{}) {
		t.Fatalf("same-size rewrite with running tool must be detected: ok=%v msgs=%d", ok, len(tr2.view()))
	}
	// Partial unterminated line.
	if err := os.WriteFile(path, []byte(line1+line2+jobLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFreshStrictTranscript(path, "cursor"); ok {
		t.Fatal("unterminated trailing line must fail strict transcript read")
	}
	// Empty file.
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFreshStrictTranscript(path, "cursor"); ok {
		t.Fatal("empty file must fail strict transcript read")
	}
	// Removed file.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFreshStrictTranscript(path, "cursor"); ok {
		t.Fatal("removed file must fail strict transcript read")
	}
	// Directory at path.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFreshStrictTranscript(path, "cursor"); ok {
		t.Fatal("directory at transcript path must fail strict transcript read")
	}
}

func TestHibernationDetailIdentityFirstFillAndCompoundVetoPersistence(t *testing.T) {
	t.Run("detail_error_plus_read_error_preserves_veto_and_session_invalidation", func(t *testing.T) {
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-a", screen: "❯ ",
		}}}
		srv, sp := newWorkerGCTestEnv(t, node, nil)
		reportAt := time.Now().Add(-20 * time.Minute).Truncate(time.Millisecond)
		w := &Worker{
			Name: "wk", Thread: mainThread, Topic: "ComboTopic", Kind: "claude", Cwd: sp.dir,
			CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
			PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-a",
			Status: workerStatusWaiting, OneShot: true,
			LastReport: "complete", ReportAt: reportAt,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.changedLocked()
		sp.mu.Unlock()
		if err := sp.flushErr(); err != nil {
			t.Fatal(err)
		}
		phase1 := false
		sp.flushSaveFn = func(db *sql.DB, st *State, del []string, cache *flushCache) (map[string]string, error) {
			delta, err := saveStateCachedWithSearchDelta(db, st, del, cache)
			if err == nil && st.Workers["wk"].Hibernating {
				phase1 = true
			}
			return delta, err
		}
		// Intercept post-flush agent.get with conflicting session AND fail the follow-up pane.read.
		origDial := srv.herdr.local.conn.dial
		seenGetAfterPhase1 := false
		srv.herdr.local.conn = &herdrConn{
			dial: func(ctx context.Context) (net.Conn, error) {
				c1, c2 := net.Pipe()
				go func() {
					defer c2.Close()
					line, err := bufio.NewReader(c2).ReadBytes('\n')
					if err != nil {
						return
					}
					var req struct {
						ID     string         `json:"id"`
						Method string         `json:"method"`
						Params map[string]any `json:"params"`
					}
					_ = json.Unmarshal(line, &req)
					if phase1 && req.Method == "agent.get" {
						seenGetAfterPhase1 = true
						b, _ := json.Marshal(map[string]any{
							"id": req.ID,
							"result": map[string]any{"agent": map[string]any{
								"name": "wk", "pane_id": "ws1:p1", "workspace_id": "ws1",
								"agent": "claude", "agent_status": "done",
								"agent_session": map[string]string{"kind": "id", "value": "sess-b"},
							}},
						})
						_, _ = c2.Write(append(b, '\n'))
						return
					}
					if phase1 && seenGetAfterPhase1 && req.Method == "pane.read" {
						b, _ := json.Marshal(map[string]any{
							"id":    req.ID,
							"error": &HerdrError{Code: "unavailable", Message: "read failed"},
						})
						_, _ = c2.Write(append(b, '\n'))
						return
					}
					up, err := origDial(ctx)
					if err != nil {
						return
					}
					defer up.Close()
					_, _ = up.Write(line)
					resp, err := bufio.NewReader(up).ReadBytes('\n')
					if err == nil {
						_, _ = c2.Write(resp)
					}
				}()
				return c1, nil
			},
		}
		rec := httptest.NewRecorder()
		srv.superTopicClose(rec, httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"ComboTopic","release_done_oneshots":true}`)))
		if !phase1 || rec.Code != http.StatusConflict || w.Ended || w.Hibernating || len(node.closedWS) != 0 {
			t.Fatalf("expected 409 rollback, got code=%d ended=%v hib=%v closed=%v", rec.Code, w.Ended, w.Hibernating, node.closedWS)
		}
		loaded, err := loadState(sp.db, sp.dir)
		if err != nil {
			t.Fatal(err)
		}
		if lw := loaded.Workers["wk"]; lw == nil || !lw.ReportInvalidatedAt.Equal(reportAt) {
			t.Fatalf("session conflict + read error must persist ReportInvalidatedAt: %+v", lw)
		}
	})

	t.Run("explicit_busy_close_reject_rolls_back_provisional_session", func(t *testing.T) {
		node := &gcMockNode{
			panes:    []gcMockPane{{name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-provisional", screen: "❯ "}},
			closeErr: &HerdrError{Code: "busy", Message: "busy"},
		}
		srv, sp := newWorkerGCTestEnv(t, node, nil)
		reportAt := time.Now().Add(-20 * time.Minute).Truncate(time.Millisecond)
		w := &Worker{
			Name: "wk", Thread: mainThread, Topic: "BusyTopic", Kind: "claude", Cwd: sp.dir,
			CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
			PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "",
			Status: workerStatusWaiting, OneShot: true,
			LastReport: "complete", ReportAt: reportAt,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.changedLocked()
		sp.mu.Unlock()
		if err := sp.flushErr(); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		srv.superTopicClose(rec, httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"BusyTopic","release_done_oneshots":true}`)))
		if rec.Code != http.StatusConflict || w.Ended || w.Hibernating || w.Session != "" {
			t.Fatalf("explicit HerdrError close reject must rollback provisional session: code=%d ended=%v hib=%v sess=%q", rec.Code, w.Ended, w.Hibernating, w.Session)
		}
		loaded, err := loadState(sp.db, sp.dir)
		if err != nil {
			t.Fatal(err)
		}
		if lw := loaded.Workers["wk"]; lw == nil || lw.Session != "" {
			t.Fatalf("SQLite must not retain rolled-back provisional session: %+v", lw)
		}
	})
}

func TestPromptAgentCoordinatesWithIrreversibleHibernationClose(t *testing.T) {
	sendPrompt := func(srv *Server, target string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/agents/"+target+"/prompt", strings.NewReader(`{"text":"new user task"}`))
		req.SetPathValue("target", target)
		rec := httptest.NewRecorder()
		srv.promptAgent(rec, req)
		return rec.Code
	}

	t.Run("inflight_phase1_prompt_aborts_close_and_persists_invalidation", func(t *testing.T) {
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-1", screen: "❯ ",
		}}}
		srv, sp := newWorkerGCTestEnv(t, node, nil)
		reportAt := time.Now().Add(-20 * time.Minute).Truncate(time.Millisecond)
		w := &Worker{
			Name: "wk", Thread: mainThread, Topic: "PromptInflight", Kind: "claude", Cwd: sp.dir,
			CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
			PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-1",
			Status: workerStatusWaiting, OneShot: true,
			LastReport: "complete", ReportAt: reportAt,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.changedLocked()
		sp.mu.Unlock()
		if err := sp.flushErr(); err != nil {
			t.Fatal(err)
		}
		promptCode := 0
		fired := false
		sp.flushSaveFn = func(db *sql.DB, st *State, del []string, cache *flushCache) (map[string]string, error) {
			delta, err := saveStateCachedWithSearchDelta(db, st, del, cache)
			if err == nil && !fired && st.Workers["wk"].Hibernating {
				fired = true
				promptCode = sendPrompt(srv, "ws1:p1")
			}
			return delta, err
		}
		rec := httptest.NewRecorder()
		srv.superTopicClose(rec, httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"PromptInflight","release_done_oneshots":true}`)))
		if !fired || promptCode != http.StatusOK || len(node.prompted) != 1 {
			t.Fatalf("inflight prompt must succeed: fired=%v code=%d prompts=%v", fired, promptCode, node.prompted)
		}
		if rec.Code != http.StatusConflict || w.Ended || w.Hibernating || len(node.closedWS) != 0 {
			t.Fatalf("accepted prompt must abort close: code=%d ended=%v hib=%v closed=%v", rec.Code, w.Ended, w.Hibernating, node.closedWS)
		}
		loaded, err := loadState(sp.db, sp.dir)
		if err != nil {
			t.Fatal(err)
		}
		if lw := loaded.Workers["wk"]; lw == nil || !lw.ReportInvalidatedAt.Equal(reportAt) {
			t.Fatalf("inflight prompt must persist ReportInvalidatedAt across reload: %+v", lw)
		}
	})

	t.Run("irreversible_phase2_close_rejects_prompt_before_delivery", func(t *testing.T) {
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude", status: "done", sess: "sess-1", screen: "❯ ",
		}}}
		srv, sp := newWorkerGCTestEnv(t, node, nil)
		reportAt := time.Now().Add(-20 * time.Minute).Truncate(time.Millisecond)
		w := &Worker{
			Name: "wk", Thread: mainThread, Topic: "PromptDuringClose", Kind: "claude", Cwd: sp.dir,
			CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
			PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-1",
			Status: workerStatusWaiting, OneShot: true,
			LastReport: "complete", ReportAt: reportAt,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.changedLocked()
		sp.mu.Unlock()
		if err := sp.flushErr(); err != nil {
			t.Fatal(err)
		}
		promptCode := 0
		node.onClose = func(_ string) (bool, error) {
			promptCode = sendPrompt(srv, "ws1:p1")
			return true, nil
		}
		rec := httptest.NewRecorder()
		srv.superTopicClose(rec, httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"PromptDuringClose","release_done_oneshots":true}`)))
		if promptCode != http.StatusConflict || len(node.prompted) != 0 {
			t.Fatalf("prompt during irreversible Phase 2 close must be rejected with 409 before agent.prompt: code=%d prompts=%v", promptCode, node.prompted)
		}
		if rec.Code != http.StatusOK || !w.Ended || len(node.closedWS) != 1 {
			t.Fatalf("close should complete cleanly after rejecting late prompt: code=%d ended=%v closed=%v", rec.Code, w.Ended, node.closedWS)
		}
	})
}
