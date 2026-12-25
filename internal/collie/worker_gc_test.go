package collie

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

var (
	testIdleRootOnce sync.Once
	testIdleRootPID  int
	testIdleRootPipe *os.File
)

// testIdleShellPID returns the PID of a verified-alive, childless process that
// is detached from os.Getpid()'s process tree (reparented via intermediate sh)
// and exits automatically via stdin pipe EOF when the test binary terminates.
// This lets mock quiet-pane tests supply a real idle root PID without being
// polluted by parallel tests spawning children under os.Getpid().
func testIdleShellPID() int {
	testIdleRootOnce.Do(func() {
		if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
			pr, pw, err := os.Pipe()
			if err == nil {
				cmd := exec.Command("sh", "-c", "exec 3<&0; cat <&3 >/dev/null 2>&1 & echo $!")
				cmd.Stdin = pr
				out, runErr := cmd.Output()
				_ = pr.Close()
				if runErr == nil {
					if pid, perr := strconv.Atoi(strings.TrimSpace(string(out))); perr == nil && pid > 1 {
						if desc, derr := listDescendantProcsErr(context.Background(), pid); derr == nil && len(desc) == 0 {
							testIdleRootPipe = pw
							testIdleRootPID = pid
							return
						}
					}
				}
				_ = pw.Close()
			}
		}
		testIdleRootPID = os.Getpid()
	})
	return testIdleRootPID
}

// startTestIdleShellPID starts a dedicated, verified-alive, childless process
// detached from os.Getpid()'s tree and registers t.Cleanup to terminate it via
// stdin pipe EOF. Useful when a test needs distinct live idle PIDs per pane
// without relying on arbitrary host PIDs.
func startTestIdleShellPID(t *testing.T) int {
	t.Helper()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatalf("startTestIdleShellPID pipe: %v", err)
		}
		cmd := exec.Command("sh", "-c", "exec 3<&0; cat <&3 >/dev/null 2>&1 & echo $!")
		cmd.Stdin = pr
		out, runErr := cmd.Output()
		_ = pr.Close()
		if runErr != nil {
			_ = pw.Close()
			t.Fatalf("startTestIdleShellPID spawn: %v", runErr)
		}
		pid, perr := strconv.Atoi(strings.TrimSpace(string(out)))
		if perr != nil || pid <= 1 {
			_ = pw.Close()
			t.Fatalf("startTestIdleShellPID bad pid %q: %v", string(out), perr)
		}
		t.Cleanup(func() { _ = pw.Close() })
		return pid
	}
	return testIdleShellPID()
}

type gcMockPane struct {
	name   string
	paneID string
	wsID   string
	kind   string
	status string
	cwd    string
	sess   string
	screen string
	recent string
}

type gcMockNode struct {
	mu           sync.Mutex
	panes        []gcMockPane
	closedWS     []string
	prompted     []string
	startedArgs  [][]string
	startedCwds  []string
	readErr      error
	processInfo  map[string]PaneProcessInfo
	processErr   error
	processCalls int
	closeErr     error
	onClose      func(wsID string) (dropPane bool, err error)
	nextWS, next int
}

func (n *gcMockNode) conn() *herdrConn {
	return &herdrConn{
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
				res, herr := n.handle(req.Method, req.Params)
				env := map[string]any{"id": req.ID}
				if herr != nil {
					if he, ok := herr.(*HerdrError); ok {
						env["error"] = he
					} else {
						// Transport failure: close pipe without response.
						return
					}
				} else {
					env["result"] = res
				}
				b, _ := json.Marshal(env)
				_, _ = c2.Write(append(b, '\n'))
			}()
			return c1, nil
		},
	}
}

func (n *gcMockNode) handle(method string, params map[string]any) (any, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch method {
	case "agent.list":
		as := make([]map[string]any, 0, len(n.panes))
		for _, p := range n.panes {
			item := map[string]any{
				"name":              p.name,
				"pane_id":           p.paneID,
				"workspace_id":      p.wsID,
				"agent":             p.kind,
				"agent_status":      p.status,
				"cwd":               p.cwd,
				"interactive_ready": true,
			}
			if p.kind == "" {
				item["agent"] = nil
			}
			if p.sess != "" {
				item["agent_session"] = map[string]any{"kind": "id", "value": p.sess}
			}
			as = append(as, item)
		}
		return map[string]any{"agents": as}, nil
	case "agent.get":
		target, _ := params["target"].(string)
		for _, p := range n.panes {
			if p.paneID == target || (p.name != "" && p.name == target) {
				item := map[string]any{
					"name":              p.name,
					"pane_id":           p.paneID,
					"workspace_id":      p.wsID,
					"agent":             p.kind,
					"agent_status":      p.status,
					"cwd":               p.cwd,
					"interactive_ready": true,
				}
				if p.kind == "" {
					item["agent"] = nil
				}
				if p.sess != "" {
					item["agent_session"] = map[string]any{"kind": "id", "value": p.sess}
				}
				return map[string]any{"agent": item}, nil
			}
		}
		return nil, &HerdrError{Code: "agent_not_found", Message: "agent not found"}
	case "pane.list":
		ps := make([]map[string]any, 0, len(n.panes))
		for _, p := range n.panes {
			item := map[string]any{
				"pane_id":      p.paneID,
				"workspace_id": p.wsID,
				"agent_status": p.status,
				"cwd":          p.cwd,
			}
			if p.kind != "" {
				item["agent"] = p.kind
			}
			ps = append(ps, item)
		}
		return map[string]any{"panes": ps}, nil
	case "pane.read":
		if n.readErr != nil {
			return nil, n.readErr
		}
		pid, _ := params["pane_id"].(string)
		for _, p := range n.panes {
			if p.paneID == pid {
				screen := p.screen
				if params["source"] == "recent" && p.recent != "" {
					screen = p.recent
				}
				return map[string]any{"read": ReadResult{Text: screen, Revision: 1}}, nil
			}
		}
		return nil, &HerdrError{Code: "pane_not_found", Message: "pane not found"}
	case "pane.process_info":
		n.processCalls++
		if n.processErr != nil {
			return nil, n.processErr
		}
		pid, _ := params["pane_id"].(string)
		if info, ok := n.processInfo[pid]; ok {
			return map[string]any{"process_info": info}, nil
		}
		for _, p := range n.panes {
			if p.paneID == pid {
				return map[string]any{"process_info": PaneProcessInfo{ShellPID: testIdleShellPID()}}, nil
			}
		}
		return nil, &HerdrError{Code: "pane_not_found", Message: "pane not found"}
	case "workspace.close":
		wsID, _ := params["workspace_id"].(string)
		n.closedWS = append(n.closedWS, wsID)
		drop := true
		err := n.closeErr
		if n.onClose != nil {
			cb := n.onClose
			n.mu.Unlock()
			drop, err = cb(wsID)
			n.mu.Lock()
		}
		if drop && (err == nil || isTransportSimErr(err)) {
			kept := n.panes[:0]
			for _, p := range n.panes {
				if p.wsID != wsID {
					kept = append(kept, p)
				}
			}
			n.panes = kept
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "agent.prompt":
		target, _ := params["target"].(string)
		n.prompted = append(n.prompted, target)
		return map[string]any{"ok": true}, nil
	case "workspace.create":
		n.nextWS++
		n.next++
		wsID := fmt.Sprintf("ws-new-%d", n.nextWS)
		paneID := fmt.Sprintf("%s:p%d", wsID, n.next)
		cwd, _ := params["cwd"].(string)
		n.startedCwds = append(n.startedCwds, cwd)
		n.panes = append(n.panes, gcMockPane{paneID: paneID, wsID: wsID, cwd: cwd, status: "idle"})
		return map[string]any{
			"workspace": map[string]any{"workspace_id": wsID},
			"root_pane": map[string]any{"pane_id": paneID},
		}, nil
	case "agent.start":
		pid, _ := params["pane_id"].(string)
		name, _ := params["name"].(string)
		kind, _ := params["kind"].(string)
		var args []string
		if raw, ok := params["args"].([]any); ok {
			for _, v := range raw {
				if s, ok := v.(string); ok {
					args = append(args, s)
				}
			}
		}
		n.startedArgs = append(n.startedArgs, args)
		for i := range n.panes {
			if n.panes[i].paneID == pid {
				n.panes[i].name = name
				n.panes[i].kind = kind
				n.panes[i].status = "idle"
			}
		}
		return map[string]any{"ok": true}, nil
	default:
		return map[string]any{"ok": true}, nil
	}
}

func TestWorkerGCReadsCurrentMonitorFooter(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	old := now.Add(-3 * time.Hour)
	const pane = "w1:p1"
	node := &gcMockNode{panes: []gcMockPane{{
		name: "worker", paneID: pane, wsID: "w1", kind: "claude", status: "idle", sess: "session",
		screen: "❯ \n  2 shells, 1 monitor\n", recent: "❯ ",
	}}}
	_, sp := newWorkerGCTestEnv(t, node, nil)
	w := &Worker{
		Name: "worker", PaneID: pane, WorkspaceID: "w1", Kind: "claude", Status: workerStatusIdle,
		CreatedBy: routerName, CreatedAt: old, IdleSince: &old, Session: "session", Thread: mainThread,
	}
	sp.st.Workers[w.Name] = w
	live := map[string]liveAgent{w.Name: {Pane: pane, Status: "idle"}}
	answered := map[string]bool{"": true}
	ctx := context.Background()

	if got := sp.runWorkerGCSweep(ctx, live, answered, now); got != 0 || w.Ended || len(node.closedWS) != 0 {
		t.Fatalf("GC closed worker with a live monitor: closed=%v worker=%+v", node.closedWS, w)
	}
	node.mu.Lock()
	node.panes[0].screen = "● 1 shell, 1 monitor still running earlier.\n❯ \n  0 shells, 0 monitors\n"
	node.mu.Unlock()
	if got := sp.runWorkerGCSweep(ctx, live, answered, now); got != 1 || !w.Ended {
		t.Fatalf("GC did not hibernate after monitor completion: closed=%v worker=%+v", node.closedWS, w)
	}
}

func TestWorkerGCRechecksMonitorAfterPersisting(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	old := now.Add(-3 * time.Hour)
	const pane = "w1:p1"
	node := &gcMockNode{panes: []gcMockPane{{
		name: "worker", paneID: pane, wsID: "w1", kind: "claude", status: "idle", sess: "session", screen: "❯ ",
	}}}
	_, sp := newWorkerGCTestEnv(t, node, nil)
	w := &Worker{
		Name: "worker", PaneID: pane, WorkspaceID: "w1", Kind: "claude", Status: workerStatusIdle,
		CreatedBy: routerName, CreatedAt: old, IdleSince: &old, Session: "session", Thread: mainThread,
	}
	sp.st.Workers[w.Name] = w
	live := map[string]liveAgent{w.Name: {Pane: pane, Status: "idle"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sp.flushMu.Lock()
	gcDone := make(chan int, 1)
	go func() { gcDone <- sp.runWorkerGCSweep(ctx, live, map[string]bool{"": true}, now) }()
	for {
		sp.mu.Lock()
		persisting := w.Hibernating
		sp.mu.Unlock()
		if persisting || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	node.mu.Lock()
	node.panes[0].screen = "❯ \n  ⏵⏵ bypass permissions on · 2 shells, 1 monitor · ↓ to manage"
	node.mu.Unlock()
	sp.flushMu.Unlock()

	if got := <-gcDone; got != 0 || w.Hibernating || w.Ended || len(node.closedWS) != 0 || ctx.Err() != nil {
		t.Fatalf("activity during persistence must cancel GC: closed=%v worker=%+v context=%v", node.closedWS, w, ctx.Err())
	}
	state, err := loadState(sp.db, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	if persisted := state.Workers[w.Name]; persisted == nil || persisted.Hibernating || persisted.Ended {
		t.Fatalf("activity veto did not clear persisted hibernation: %+v", persisted)
	}
}

func isTransportSimErr(err error) bool {
	if err == nil {
		return false
	}
	var he *HerdrError
	return !errorsAsHerdr(err, &he)
}

func errorsAsHerdr(err error, target **HerdrError) bool {
	if he, ok := err.(*HerdrError); ok {
		*target = he
		return true
	}
	return false
}

func resetHistoryForTest(t *testing.T) {
	t.Helper()
	history.Lock()
	prevList, prevLoaded := history.list, history.loaded
	history.list, history.loaded = nil, false
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = prevList, prevLoaded
		history.Unlock()
	})
}

func newWorkerGCTestEnv(t *testing.T, localNode *gcMockNode, remotes map[string]*gcMockNode) (*Server, *Super) {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st := defaultState(dir)
	h := &Herdr{
		local:      &Machine{ID: "", Name: "hub", Home: dir, Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}, conn: localNode.conn()},
		remote:     map[string]*Machine{},
		names:      map[string]string{},
		named:      map[string]string{},
		runs:       map[string][2]string{},
		asks:       map[string]askCheck{},
		lastListOK: map[string]bool{"": true},
	}
	for id, rn := range remotes {
		h.remote[id] = &Machine{ID: id, Name: id, Home: dir, Online: true, Agents: []string{"claude", "codex", "agy"}, conn: rn.conn()}
		h.lastListOK[id] = true
	}
	srv := &Server{
		herdr: h,
		token: "test-tok",
		home:  dir,
		web:   fstest.MapFS{},
		auths: newAuth(db, "test-tok"),
	}
	sp := &Super{
		s:    srv,
		db:   db,
		dir:  dir,
		bin:  "collie",
		st:   st,
		subs: map[chan struct{}]bool{},
		workerRuntime: workerRuntime{
			lastScreen:  map[string]screenMark{},
			transcripts: map[string]*transcript{},
			noAgent:     map[string]time.Time{},
			gc: workerGCState{
				startedAt:        time.Now().Add(-10 * time.Minute),
				gracePeriod:      -1,
				activityCooldown: -1,
				interval:         -1,
			},
		},
		deliveryQueue: deliveryQueue{
			sayDedup: map[string]sayReceipt{},
		},
	}
	srv.sup = sp
	return srv, sp
}

// TestRemoteSameNamePaneIsolation verifies that leftover panes named "collie"
// or "collie-dream" on remote nodes never overwrite Hub routing or live maps.
func TestRemoteSameNamePaneIsolation(t *testing.T) {
	t.Parallel()
	local := &gcMockNode{panes: []gcMockPane{
		{name: routerName, paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "hub-router-sess"},
		{name: dreamName, paneID: "w2:p1", wsID: "w2", kind: "claude", status: "working", sess: "hub-dream-sess"},
	}}
	mac := &gcMockNode{panes: []gcMockPane{
		{name: routerName, paneID: "w9:p1", wsID: "w9", kind: "claude", status: "blocked", sess: "remote-router-sess"},
		{name: dreamName, paneID: "w9:p2", wsID: "w9", kind: "claude", status: "idle", sess: "remote-dream-sess"},
		{name: "remote-wk", paneID: "w9:p3", wsID: "w9", kind: "codex", status: "idle", sess: "remote-wk-sess"},
	}}
	srv, sp := newWorkerGCTestEnv(t, local, map[string]*gcMockNode{"mac": mac})
	ctx := context.Background()

	live, answered, ok := sp.liveAgentsWithStatus(ctx)
	if !ok || !answered[""] || !answered["mac"] {
		t.Fatalf("liveAgentsWithStatus ok=%v answered=%v", ok, answered)
	}
	if got := live[routerName]; got.Pane != "w1:p1" || got.Status != "idle" {
		t.Fatalf("router hijacked: got %+v, want Hub w1:p1 idle", got)
	}
	if got := live[dreamName]; got.Pane != "w2:p1" || got.Status != "working" {
		t.Fatalf("dream hijacked: got %+v, want Hub w2:p1 working", got)
	}
	if got := live["remote-wk"]; got.Pane != "w9:p3@mac" {
		t.Fatalf("remote worker broken: got %+v, want w9:p3@mac", got)
	}

	// Verify Fleet name index & Prompt routing stay pinned to Hub's local pane.
	srv.herdr.Remember("w9:p1@mac", routerName)
	srv.herdr.Remember("w9:p2@mac", dreamName)
	if p := srv.herdr.paneOfName(ctx, routerName); p != "w1:p1" {
		t.Fatalf("paneOfName(router) = %q, want w1:p1", p)
	}
	if p := srv.herdr.paneOfName(ctx, dreamName); p != "w2:p1" {
		t.Fatalf("paneOfName(dream) = %q, want w2:p1", p)
	}
	if err := srv.herdr.Prompt(ctx, routerName, "ping hub"); err != nil {
		t.Fatalf("Prompt(router): %v", err)
	}
	local.mu.Lock()
	localPrompts := append([]string(nil), local.prompted...)
	local.mu.Unlock()
	mac.mu.Lock()
	macPrompts := append([]string(nil), mac.prompted...)
	mac.mu.Unlock()
	if !slices.Equal(localPrompts, []string{"w1:p1"}) || len(macPrompts) != 0 {
		t.Fatalf("prompt routed wrong: local=%v mac=%v", localPrompts, macPrompts)
	}

	// Even when Hub has no local router/dream running, remote same-name panes must stay invisible.
	local.mu.Lock()
	local.panes = nil
	local.mu.Unlock()
	live2, _, ok := sp.liveAgentsWithStatus(ctx)
	if !ok {
		t.Fatal("liveAgentsWithStatus failed")
	}
	if _, exists := live2[routerName]; exists {
		t.Fatalf("remote collie leaked when hub router absent: %+v", live2[routerName])
	}
	if _, exists := live2[dreamName]; exists {
		t.Fatalf("remote dream leaked when hub dream absent: %+v", live2[dreamName])
	}
	if p := srv.herdr.paneOfName(ctx, routerName); p != "" {
		t.Fatalf("paneOfName(router) = %q when hub router absent, want empty", p)
	}

	// Spawn must reject both routerName and dreamName.
	for _, reserved := range []string{routerName, dreamName} {
		if _, _, err := sp.Spawn("claude", srv.home, "hi", mainThread, reserved, "", routerName, "", "", "", false, ""); err == nil {
			t.Fatalf("Spawn allowed reserved system name %q", reserved)
		}
	}
}

func TestWorkerGCIdleTimeoutScopeAndMaxPerCycle(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	mkTime := func(d time.Duration) *time.Time { ts := now.Add(-d); return &ts }

	workDir := t.TempDir()
	transcriptFile := filepath.Join(workDir, "keep-me-transcript.jsonl")
	if err := os.WriteFile(transcriptFile, []byte("{\"ok\":true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	local := &gcMockNode{panes: []gcMockPane{
		{name: "wk-old-1", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", cwd: workDir, sess: "s-old-1", screen: "> "},
		{name: "wk-old-2", paneID: "w2:p1", wsID: "w2", kind: "codex", status: "done", cwd: workDir, sess: "s-old-2", screen: "> "},
		{name: "wk-old-3", paneID: "w3:p1", wsID: "w3", kind: "agy", status: "idle", cwd: workDir, sess: "s-old-3", screen: "> "},
		{name: "wk-fresh", paneID: "w4:p1", wsID: "w4", kind: "claude", status: "idle", cwd: workDir, sess: "s-fresh", screen: "> "},
		{name: "wk-nosess", paneID: "w5:p1", wsID: "w5", kind: "claude", status: "idle", cwd: workDir, sess: "", screen: "> "},
		{name: "wk-manual", paneID: "w6:p1", wsID: "w6", kind: "claude", status: "idle", cwd: workDir, sess: "s-manual", screen: "> "},
		{name: "wk-adopted", paneID: "w7:p1", wsID: "w7", kind: "claude", status: "idle", cwd: workDir, sess: "s-adopted", screen: "> "},
		{name: "wk-keep", paneID: "w8:p1", wsID: "w8", kind: "claude", status: "idle", cwd: workDir, sess: "s-keep", screen: "> "},
	}}
	srv, sp := newWorkerGCTestEnv(t, local, nil)
	sp.st.Settings.WorkerMaxLivePerMachine = -1 // isolate idle timeout rule

	sp.st.Workers = map[string]*Worker{
		"wk-old-1":   {Name: "wk-old-1", Label: "老任务1", Kind: "claude", Model: "claude-opus-4-6", Effort: "high", Cwd: workDir, Thread: "github:org/r#1", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute), Status: "idle", IdleSince: mkTime(150 * time.Minute), Session: "s-old-1"},
		"wk-old-2":   {Name: "wk-old-2", Label: "老任务2", Kind: "codex", Cwd: workDir, Thread: mainThread, PaneID: "w2:p1", WorkspaceID: "w2", CreatedBy: "router", CreatedAt: now.Add(-170 * time.Minute), Status: "done", ReportAt: now.Add(-145 * time.Minute), LastReport: "finished", IdleSince: mkTime(140 * time.Minute), Session: "s-old-2"},
		"wk-old-3":   {Name: "wk-old-3", Label: "老任务3", Kind: "antigravity", Cwd: workDir, Thread: mainThread, PaneID: "w3:p1", WorkspaceID: "w3", CreatedBy: routerName, CreatedAt: now.Add(-160 * time.Minute), Status: "idle", IdleSince: mkTime(130 * time.Minute), Session: "s-old-3"},
		"wk-fresh":   {Name: "wk-fresh", Kind: "claude", Cwd: workDir, Thread: mainThread, PaneID: "w4:p1", WorkspaceID: "w4", CreatedBy: routerName, CreatedAt: now.Add(-80 * time.Minute), Status: "idle", IdleSince: mkTime(60 * time.Minute), Session: "s-fresh"},
		"wk-nosess":  {Name: "wk-nosess", Kind: "claude", Cwd: workDir, Thread: mainThread, PaneID: "w5:p1", WorkspaceID: "w5", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute), Status: "idle", IdleSince: mkTime(150 * time.Minute)},
		"wk-manual":  {Name: "wk-manual", Kind: "claude", Cwd: workDir, Thread: mainThread, PaneID: "w6:p1", WorkspaceID: "w6", CreatedBy: "you", CreatedAt: now.Add(-200 * time.Minute), Status: "idle", IdleSince: mkTime(180 * time.Minute), Session: "s-manual"},
		"wk-adopted": {Name: "wk-adopted", Kind: "claude", Cwd: workDir, Thread: mainThread, PaneID: "w7:p1", WorkspaceID: "w7", CreatedBy: "adopted", CreatedAt: now.Add(-200 * time.Minute), Status: "idle", IdleSince: mkTime(180 * time.Minute), Session: "s-adopted"},
		"wk-keep":    {Name: "wk-keep", Kind: "claude", Cwd: workDir, Thread: mainThread, PaneID: "w8:p1", WorkspaceID: "w8", CreatedBy: routerName, Keep: true, CreatedAt: now.Add(-200 * time.Minute), Status: "idle", IdleSince: mkTime(180 * time.Minute), Session: "s-keep"},
	}
	sp.st.Threads["github:org/r#1"] = &Thread{ID: "github:org/r#1", Subscribers: []string{"wk-old-1"}}

	ctx := context.Background()
	live, answered, ok := sp.liveAgentsWithStatus(ctx)
	if !ok {
		t.Fatal("liveAgentsWithStatus failed")
	}
	// Cycle 1: max 2 per cycle -> wk-old-1 and wk-old-2 hibernated.
	if got := sp.runWorkerGCSweep(ctx, live, answered, now); got != 2 {
		t.Fatalf("cycle 1 hibernated %d, want 2", got)
	}
	if !sp.st.Workers["wk-old-1"].Ended || !sp.st.Workers["wk-old-1"].EndedAt.Equal(now) || sp.st.Workers["wk-old-1"].Status != "idle" || sp.st.Workers["wk-old-1"].Hibernating || sp.st.Workers["wk-old-1"].PaneID != "" {
		t.Fatalf("wk-old-1 bad state (unreported must not become done, EndedAt recorded, pane cleared): %+v", sp.st.Workers["wk-old-1"])
	}
	if !sp.st.Workers["wk-old-2"].Ended || sp.st.Workers["wk-old-2"].Status != "done" || sp.st.Workers["wk-old-2"].PaneID != "" || sp.st.Workers["wk-old-3"].Ended {
		t.Fatalf("cycle 1 cap/reported status violated: old2=%+v old3.Ended=%v", sp.st.Workers["wk-old-2"], sp.st.Workers["wk-old-3"].Ended)
	}
	if len(sp.st.Threads["github:org/r#1"].Subscribers) != 0 {
		t.Fatalf("subscribers not cleaned: %v", sp.st.Threads["github:org/r#1"].Subscribers)
	}

	// Cycle 2: wk-old-3 hibernated, everyone else strictly untouched.
	live, answered, _ = sp.liveAgentsWithStatus(ctx)
	if got := sp.runWorkerGCSweep(ctx, live, answered, now.Add(3*time.Minute)); got != 1 {
		t.Fatalf("cycle 2 hibernated %d, want 1", got)
	}
	for _, keep := range []string{"wk-fresh", "wk-nosess", "wk-manual", "wk-adopted", "wk-keep"} {
		if sp.st.Workers[keep].Ended {
			t.Fatalf("worker %s must NOT be hibernated", keep)
		}
	}
	// Worktree directory & transcript file must remain completely untouched.
	if _, err := os.Stat(transcriptFile); err != nil {
		t.Fatalf("transcript/worktree touched: %v", err)
	}
	// Rich Ended archive preserved for wk-old-1.
	e := srv.findEndedByName("wk-old-1")
	if e == nil || e.Cwd != workDir || e.Kind != "claude" || e.Model != "claude-opus-4-6" ||
		e.Effort != "high" || e.Label != "老任务1" || e.Thread != "github:org/r#1" ||
		e.Session != "s-old-1" || e.Reason != "hibernated" || !slices.Equal(e.Subscribers, []string{"github:org/r#1"}) {
		t.Fatalf("rich Ended metadata mismatch: %+v", e)
	}
}

func TestWorkerGCStartupEmptyShellAndSoftCapLRU(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	mkTime := func(d time.Duration) *time.Time { ts := now.Add(-d); return &ts }

	// Part A: Startup empty-shell failure >= 30m (even without Session).
	local := &gcMockNode{panes: []gcMockPane{
		{name: "fault-old", paneID: "wf1:p1", wsID: "wf1", kind: "", status: "idle", screen: "$ "},
		{name: "fault-new", paneID: "wf2:p1", wsID: "wf2", kind: "", status: "idle", screen: "$ "},
	}}
	_, sp := newWorkerGCTestEnv(t, local, nil)
	sp.st.Workers["fault-old"] = &Worker{Name: "fault-old", Kind: "claude", PaneID: "wf1:p1", WorkspaceID: "wf1", CreatedBy: routerName, CreatedAt: now.Add(-40 * time.Minute), Status: "failed", Ended: true, StartupFailed: true, IdleSince: mkTime(35 * time.Minute)}
	sp.st.Workers["fault-new"] = &Worker{Name: "fault-new", Kind: "claude", PaneID: "wf2:p1", WorkspaceID: "wf2", CreatedBy: routerName, CreatedAt: now.Add(-20 * time.Minute), Status: "failed", Ended: true, StartupFailed: true, IdleSince: mkTime(15 * time.Minute)}

	ctx := context.Background()
	live, answered, _ := sp.liveAgentsWithStatus(ctx)
	if got := sp.runWorkerGCSweep(ctx, live, answered, now); got != 1 {
		t.Fatalf("fault sweep = %d, want 1", got)
	}
	if sp.st.Workers["fault-old"].WorkspaceID != "" || sp.st.Workers["fault-new"].WorkspaceID == "" {
		t.Fatalf("fault cleanup mismatch: old=%+v new=%+v", sp.st.Workers["fault-old"], sp.st.Workers["fault-new"])
	}

	// Part B: Per-machine soft cap (12) LRU hibernation for workers idle >= 45m.
	local2 := &gcMockNode{}
	mac := &gcMockNode{panes: []gcMockPane{
		{name: "mac-w1", paneID: "m1:p1", wsID: "m1", kind: "claude", status: "idle", sess: "ms1", screen: "> "},
	}}
	_, sp2 := newWorkerGCTestEnv(t, local2, map[string]*gcMockNode{"mac": mac})
	addLocal := func(name, status string, idleMin int, sess string) {
		ws := "ws-" + name
		pid := ws + ":p1"
		local2.panes = append(local2.panes, gcMockPane{name: name, paneID: pid, wsID: ws, kind: "claude", status: status, sess: sess, screen: "> "})
		w := &Worker{Name: name, Kind: "claude", PaneID: pid, WorkspaceID: ws, CreatedBy: routerName, CreatedAt: now.Add(-110 * time.Minute), Status: status, Session: sess}
		if idleMin > 0 {
			w.IdleSince = mkTime(time.Duration(idleMin) * time.Minute)
		}
		sp2.st.Workers[name] = w
	}
	// 14 live managed workers on Hub: 10 working, 1 idle 30m (<45m), 3 idle >= 45m -> excess = 2 -> hibernate oldest 2 (lru-1, lru-2).
	for i := 1; i <= 10; i++ {
		addLocal(fmt.Sprintf("work-%d", i), "working", 0, fmt.Sprintf("sw%d", i))
	}
	addLocal("idle-short", "idle", 30, "s-short")
	addLocal("lru-1", "idle", 80, "s-lru1")
	addLocal("lru-2", "idle", 65, "s-lru2")
	addLocal("lru-3", "idle", 50, "s-lru3")
	// 1 idle worker on remote mac (well under cap=12, idle 60m < 120m): must stay alive.
	sp2.st.Workers["mac-w1"] = &Worker{Name: "mac-w1", Kind: "claude", Machine: "mac", PaneID: "m1:p1@mac", WorkspaceID: "m1@mac", CreatedBy: routerName, CreatedAt: now.Add(-80 * time.Minute), Status: "idle", IdleSince: mkTime(60 * time.Minute), Session: "ms1"}

	live2, answered2, _ := sp2.liveAgentsWithStatus(ctx)
	if got := sp2.runWorkerGCSweep(ctx, live2, answered2, now); got != 2 {
		t.Fatalf("LRU sweep = %d, want 2", got)
	}
	if !sp2.st.Workers["lru-1"].Ended || !sp2.st.Workers["lru-2"].Ended {
		t.Fatalf("expected lru-1 & lru-2 hibernated, got lru1=%v lru2=%v", sp2.st.Workers["lru-1"].Ended, sp2.st.Workers["lru-2"].Ended)
	}
	for _, alive := range []string{"lru-3", "idle-short", "work-1", "mac-w1"} {
		if sp2.st.Workers[alive].Ended {
			t.Fatalf("worker %s should remain live", alive)
		}
	}
	// Setting WorkerIdleGCMinutes=-1 disables GC completely.
	sp2.st.Settings.WorkerIdleGCMinutes = -1
	sp2.st.Workers["lru-3"].IdleSince = mkTime(200 * time.Minute)
	live2, answered2, _ = sp2.liveAgentsWithStatus(ctx)
	if got := sp2.runWorkerGCSweep(ctx, live2, answered2, now); got != 0 {
		t.Fatalf("GC disabled (-1) still closed %d workers", got)
	}
}

func TestWorkerGCSafetyVetoes(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	oldIdle := now.Add(-150 * time.Minute)

	// 1) Screen background task / running / timer / dialog vetoes.
	for _, tc := range []struct {
		name   string
		screen string
	}{
		{"bg_task", "done\n1 background task\n> "},
		{"task_s", "done\n2 task(s)\n> "},
		{"shell_running", "done\n1 shell running\n> "},
		{"timer_running", "status: 1 timer running\n> "},
		{"esc_interrupt", "Working (12s • esc to interrupt)\n"},
		{"dialog", "Allow bash?\n❯ 1. Yes\n  2. No\nEnter to confirm"},
	} {
		t.Run("screen_"+tc.name, func(t *testing.T) {
			local := &gcMockNode{panes: []gcMockPane{
				{name: "wk", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s1", screen: tc.screen},
			}}
			_, sp := newWorkerGCTestEnv(t, local, nil)
			sp.st.Workers["wk"] = &Worker{Name: "wk", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute), Status: "idle", IdleSince: &oldIdle, Session: "s1"}
			live, answered, _ := sp.liveAgentsWithStatus(context.Background())
			if got := sp.runWorkerGCSweep(context.Background(), live, answered, now); got != 0 || sp.st.Workers["wk"].Ended {
				t.Fatalf("screen %q should veto hibernation", tc.name)
			}
		})
	}

	// 2) Queued trigger veto (direct target & subscribed thread).
	t.Run("queued_trigger", func(t *testing.T) {
		local := &gcMockNode{panes: []gcMockPane{
			{name: "wk-direct", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s1", screen: "> "},
			{name: "wk-sub", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "idle", sess: "s2", screen: "> "},
		}}
		_, sp := newWorkerGCTestEnv(t, local, nil)
		sp.st.Workers["wk-direct"] = &Worker{Name: "wk-direct", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute), Status: "idle", IdleSince: &oldIdle, Session: "s1"}
		sp.st.Workers["wk-sub"] = &Worker{Name: "wk-sub", Kind: "claude", Thread: "gh:1", PaneID: "w2:p1", WorkspaceID: "w2", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute), Status: "idle", IdleSince: &oldIdle, Session: "s2"}
		sp.st.Threads["gh:1"] = &Thread{ID: "gh:1", Subscribers: []string{"wk-sub"}}
		sp.st.Triggers = []*Trigger{
			{ID: "t1", Source: "router", Status: "queued", Targets: []string{"wk-direct"}},
			{ID: "t2", Source: "webhook:github", Thread: "gh:1", Status: "queued"},
		}
		live, answered, _ := sp.liveAgentsWithStatus(context.Background())
		if got := sp.runWorkerGCSweep(context.Background(), live, answered, now); got != 0 {
			t.Fatalf("queued trigger should veto, hibernated=%d", got)
		}
	})

	// 3) Split-pane (non-exclusive) workspace veto.
	t.Run("split_pane_workspace", func(t *testing.T) {
		local := &gcMockNode{panes: []gcMockPane{
			{name: "wk-split", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s1", screen: "> "},
			{name: "user-shell", paneID: "w1:p2", wsID: "w1", kind: "", status: "idle", screen: "$ "},
		}}
		_, sp := newWorkerGCTestEnv(t, local, nil)
		sp.st.Workers["wk-split"] = &Worker{Name: "wk-split", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute), Status: "idle", IdleSince: &oldIdle, Session: "s1"}
		live, answered, _ := sp.liveAgentsWithStatus(context.Background())
		if got := sp.runWorkerGCSweep(context.Background(), live, answered, now); got != 0 || len(local.closedWS) != 0 {
			t.Fatalf("split-pane workspace must not be closed: got=%d closed=%v", got, local.closedWS)
		}
	})

	// 4) Screen read failure veto.
	t.Run("screen_read_error", func(t *testing.T) {
		local := &gcMockNode{
			panes:   []gcMockPane{{name: "wk-err", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s1"}},
			readErr: &HerdrError{Code: "timeout", Message: "read timeout"},
		}
		_, sp := newWorkerGCTestEnv(t, local, nil)
		sp.st.Workers["wk-err"] = &Worker{Name: "wk-err", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute), Status: "idle", IdleSince: &oldIdle, Session: "s1"}
		live, answered, _ := sp.liveAgentsWithStatus(context.Background())
		if got := sp.runWorkerGCSweep(context.Background(), live, answered, now); got != 0 {
			t.Fatalf("screen read error must veto, got=%d", got)
		}
	})
}

func TestWorkerGCTwoPhaseHibernatingAndCrashReconcile(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	oldIdle := now.Add(-150 * time.Minute)

	// Subtest 1: Verify Hibernating=true is persisted to SQLite BEFORE workspace.close runs,
	// and an ambiguous transport failure reconciles quietly in tick() without a "gone"/exited alarm.
	local := &gcMockNode{panes: []gcMockPane{
		{name: "wk-2pc", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s-2pc", screen: "> "},
	}}
	srv, sp := newWorkerGCTestEnv(t, local, nil)
	sp.st.Workers["wk-2pc"] = &Worker{
		Name: "wk-2pc", Label: "两阶段验证", Kind: "claude", Cwd: srv.home, Thread: mainThread,
		PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute),
		Status: "idle", IdleSince: &oldIdle, Session: "s-2pc",
	}
	sawPersistedHibernating := false
	local.onClose = func(wsID string) (bool, error) {
		reloaded, err := loadState(sp.db, srv.home)
		if err == nil && reloaded.Workers["wk-2pc"] != nil && reloaded.Workers["wk-2pc"].Hibernating {
			sawPersistedHibernating = true
		}
		// Simulate pane actually closed, but RPC reply lost (transport EOF).
		return true, io.EOF
	}

	ctx := context.Background()
	live, answered, _ := sp.liveAgentsWithStatus(ctx)
	if got := sp.runWorkerGCSweep(ctx, live, answered, now); got != 0 {
		t.Fatalf("ambiguous transport error should defer finalization, got=%d", got)
	}
	if !sawPersistedHibernating {
		t.Fatal("Hibernating=true was NOT persisted to SQLite before workspace.close")
	}
	if !sp.st.Workers["wk-2pc"].Hibernating || sp.st.Workers["wk-2pc"].Ended {
		t.Fatalf("after transport error want Hibernating=true Ended=false, got %+v", sp.st.Workers["wk-2pc"])
	}

	// Next tick observes pane gone -> must reconcile quietly without "exited" trigger or "gone" status.
	sp.tick(ctx)
	w := sp.st.Workers["wk-2pc"]
	if !w.Ended || w.Hibernating || w.Status != "idle" || w.PaneID != "" {
		t.Fatalf("reconciled worker state = %+v, want Ended=true Hibernating=false Status=idle PaneID=\"\"", w)
	}
	for _, tr := range sp.st.Triggers {
		if strings.Contains(tr.Text, "exited") {
			t.Fatalf("false unexpected-exit trigger emitted: %+v", tr)
		}
	}
	if e := srv.findEndedByName("wk-2pc"); e == nil || e.Session != "s-2pc" || e.Label != "两阶段验证" {
		t.Fatalf("reconciled worker not archived cleanly: %+v", e)
	}
	if !sp.isPaneGCProtected("w1:p1", time.Now()) {
		t.Fatal("recentlyClosed protection window should be active right after finalization")
	}
	if sp.isPaneGCProtected("w1:p1", time.Now().Add(defaultWorkerGCRecentCloseWindow+time.Second)) {
		t.Fatal("recentlyClosed protection window should expire after TTL")
	}

	// Subtest 2: Structured HerdrError rejection rolls back Hibernating=false cleanly.
	local2 := &gcMockNode{
		panes:    []gcMockPane{{name: "wk-rej", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "idle", sess: "s-rej", screen: "> "}},
		closeErr: &HerdrError{Code: "busy", Message: "workspace busy"},
	}
	_, sp2 := newWorkerGCTestEnv(t, local2, nil)
	sp2.st.Workers["wk-rej"] = &Worker{Name: "wk-rej", Kind: "claude", PaneID: "w2:p1", WorkspaceID: "w2", CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute), Status: "idle", IdleSince: &oldIdle, Session: "s-rej"}
	live2, answered2, _ := sp2.liveAgentsWithStatus(ctx)
	if got := sp2.runWorkerGCSweep(ctx, live2, answered2, now); got != 0 {
		t.Fatalf("rejected close should return 0, got=%d", got)
	}
	if sp2.st.Workers["wk-rej"].Hibernating || sp2.st.Workers["wk-rej"].Ended {
		t.Fatalf("structured rejection must revert Hibernating=false, got %+v", sp2.st.Workers["wk-rej"])
	}
}

func TestEndedArchiveCap200AndLosslessResume(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	workDir := t.TempDir()

	local := &gcMockNode{panes: []gcMockPane{
		{name: "fix-auth", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", cwd: workDir, sess: "sess-auth-999", screen: "> "},
	}}
	srv, sp := newWorkerGCTestEnv(t, local, nil)

	// 1) Archive cap expanded from 40 to 200.
	for i := 1; i <= 225; i++ {
		srv.remember(&Ended{
			Kind: "claude", Cwd: workDir, Name: fmt.Sprintf("w-%03d", i),
			Session: fmt.Sprintf("sess-%03d", i), Ended: now.Add(time.Duration(i) * time.Second),
		})
	}
	history.Lock()
	count := len(history.list)
	history.Unlock()
	if count != 200 {
		t.Fatalf("archive cap = %d, want 200", count)
	}

	// 2) Dedupe preserves rich metadata if a sparse watchEndings event arrives later.
	srv.remember(&Ended{
		Kind: "claude", Machine: "mac", Cwd: workDir, Name: "meta-wk", Label: "保留标签",
		Model: "claude-opus-4-6", Effort: "high", Thread: "gh:9", CreatedBy: routerName,
		Subscribers: []string{"gh:9"}, Reason: "hibernated", Session: "sess-meta", Ended: now,
	})
	srv.remember(&Ended{
		Kind: "claude", Machine: "mac", Cwd: workDir, Name: "meta-wk",
		Session: "sess-meta", Ended: now.Add(time.Second),
	})
	merged := srv.findEndedByName("meta-wk")
	if merged == nil || merged.Label != "保留标签" || merged.Model != "claude-opus-4-6" ||
		merged.Effort != "high" || merged.Thread != "gh:9" || merged.Reason != "hibernated" {
		t.Fatalf("sparse remember clobbered rich metadata: %+v", merged)
	}

	// 3) End-to-end: hibernate -> spawn --resume restores dir, machine, kind, model, effort, label, thread & session.
	oldIdle := now.Add(-150 * time.Minute)
	sp.st.Workers["fix-auth"] = &Worker{
		Name: "fix-auth", Label: "修鉴权", Kind: "claude", Model: "claude-opus-4-6", Effort: "high",
		Cwd: workDir, Thread: "github:org/repo#12", PaneID: "w1:p1", WorkspaceID: "w1",
		CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute),
		Status: "idle", IdleSince: &oldIdle, Session: "sess-auth-999",
	}
	sp.st.Threads["github:org/repo#12"] = &Thread{ID: "github:org/repo#12", Subscribers: []string{"fix-auth"}}
	ctx := context.Background()
	live, answered, _ := sp.liveAgentsWithStatus(ctx)
	if got := sp.runWorkerGCSweep(ctx, live, answered, now); got != 1 {
		t.Fatalf("hibernate fix-auth got %d, want 1", got)
	}

	// Also prove resumeFrom works even if st.Workers entry were evicted, via Ended archive fallback.
	delete(sp.st.Workers, "fix-auth")
	resumed, err := sp.resumeFrom("fix-auth")
	if err != nil {
		t.Fatalf("resumeFrom archive fallback failed: %v", err)
	}
	if resumed.Kind != "claude" || resumed.Cwd != workDir || resumed.Model != "claude-opus-4-6" ||
		resumed.Effort != "high" || resumed.Label != "修鉴权" || resumed.Thread != "github:org/repo#12" ||
		resumed.Session != "sess-auth-999" {
		t.Fatalf("resumeFrom metadata mismatch: %+v", resumed)
	}

	// Drive POST /api/super/spawn with {"resume": "fix-auth"} (same endpoint `collie spawn --resume` uses).
	handler := srv.Routes()
	body, _ := json.Marshal(map[string]any{"resume": "fix-auth", "task": "继续补完单测"})
	req := httptest.NewRequest("POST", "/api/super/spawn", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-tok")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("spawn --resume status=%d body=%s", rec.Code, rec.Body.String())
	}
	if w := sp.st.Workers["fix-auth"]; w == nil || w.Ended || w.Session != "sess-auth-999" ||
		w.Cwd != workDir || w.Model != "claude-opus-4-6" || w.Effort != "high" || w.Label != "修鉴权" {
		t.Fatalf("resumed worker state mismatch: %+v", w)
	}
	if !slices.Contains(sp.st.Threads["github:org/repo#12"].Subscribers, "fix-auth") {
		t.Fatalf("thread subscription not restored: %v", sp.st.Threads["github:org/repo#12"].Subscribers)
	}
	local.mu.Lock()
	argsCopy := append([][]string(nil), local.startedArgs...)
	cwdsCopy := append([]string(nil), local.startedCwds...)
	local.mu.Unlock()
	if len(argsCopy) == 0 || !slices.Contains(argsCopy[0], "--resume") || !slices.Contains(argsCopy[0], "sess-auth-999") {
		t.Fatalf("agent.start missing --resume args: %v", argsCopy)
	}
	if len(cwdsCopy) == 0 || cwdsCopy[0] != workDir {
		t.Fatalf("agent.start wrong cwd: %v, want %s", cwdsCopy, workDir)
	}

	// 4) Cross-machine hibernate -> --resume preserves remote Machine and Cwd.
	mac := &gcMockNode{panes: []gcMockPane{
		{name: "mac-job", paneID: "m1:p1", wsID: "m1", kind: "codex", status: "idle", cwd: "/Users/dev/proj", sess: "sess-mac-77", screen: "> "},
	}}
	srvR, spR := newWorkerGCTestEnv(t, &gcMockNode{}, map[string]*gcMockNode{"mac": mac})
	spR.st.Workers["mac-job"] = &Worker{
		Name: "mac-job", Label: "Mac 联调", Kind: "codex", Machine: "mac", Cwd: "/Users/dev/proj",
		Model: "o3", Effort: "high", Thread: mainThread, PaneID: "m1:p1@mac", WorkspaceID: "m1@mac",
		CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute),
		Status: "idle", IdleSince: &oldIdle, Session: "sess-mac-77",
	}
	liveR, answeredR, _ := spR.liveAgentsWithStatus(ctx)
	if got := spR.runWorkerGCSweep(ctx, liveR, answeredR, now); got != 1 {
		t.Fatalf("remote hibernate got %d, want 1", got)
	}
	handlerR := srvR.Routes()
	bodyR, _ := json.Marshal(map[string]any{"resume": "mac-job", "task": "继续 Mac 联调"})
	reqR := httptest.NewRequest("POST", "/api/super/spawn", bytes.NewReader(bodyR))
	reqR.Header.Set("Authorization", "Bearer test-tok")
	reqR.Header.Set("Content-Type", "application/json")
	recR := httptest.NewRecorder()
	handlerR.ServeHTTP(recR, reqR)
	if recR.Code != 202 {
		t.Fatalf("remote spawn --resume status=%d body=%s", recR.Code, recR.Body.String())
	}
	if w := spR.st.Workers["mac-job"]; w == nil || w.Machine != "mac" || w.Cwd != "/Users/dev/proj" || w.Session != "sess-mac-77" || w.Label != "Mac 联调" {
		t.Fatalf("remote resumed worker mismatch: %+v", w)
	}
	mac.mu.Lock()
	macArgs := append([][]string(nil), mac.startedArgs...)
	macCwds := append([]string(nil), mac.startedCwds...)
	mac.mu.Unlock()
	if len(macArgs) == 0 || !slices.Contains(macArgs[0], "resume") || !slices.Contains(macArgs[0], "sess-mac-77") || len(macCwds) == 0 || macCwds[0] != "/Users/dev/proj" {
		t.Fatalf("remote agent.start mismatch: args=%v cwds=%v", macArgs, macCwds)
	}
}

// TestWorkerGCAsyncTickSurvivesPerTickCancel ensures maybeRunWorkerGC uses the
// long-lived parent context rather than tick()'s short-lived deferred-cancel ctx.
func TestWorkerGCAsyncTickSurvivesPerTickCancel(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now()
	oldIdle := now.Add(-150 * time.Minute)
	doneCh := make(chan struct{}, 1)
	local := &gcMockNode{
		panes: []gcMockPane{
			{name: "wk-async", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s-async", screen: "> "},
		},
		onClose: func(wsID string) (bool, error) {
			time.Sleep(30 * time.Millisecond)
			select {
			case doneCh <- struct{}{}:
			default:
			}
			return true, nil
		},
	}
	_, sp := newWorkerGCTestEnv(t, local, nil)
	sp.st.Workers["wk-async"] = &Worker{
		Name: "wk-async", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1",
		CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute),
		Status: "idle", IdleSince: &oldIdle, Session: "s-async",
	}

	parentCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sp.tick(parentCtx)

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("async GC goroutine did not close workspace after tick() returned")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		ended := sp.st.Workers["wk-async"].Ended && !sp.gc.running
		sp.mu.Unlock()
		if ended {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("async GC did not finalize worker in time")
}

func TestWorkerGCCreatedByNormalizationAndEmergencySweep(t *testing.T) {
	resetHistoryForTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	mkTime := func(d time.Duration) *time.Time { ts := now.Add(-d); return &ts }

	// 1) CreatedBy normalization covers "collie", "router", and case/whitespace
	// variants while strictly exempting manual, adopted, cli, legacy, system, and Keep.
	for _, tc := range []struct {
		name      string
		createdBy string
		keep      bool
		want      bool
	}{
		{"wk-collie", "collie", false, true},
		{"wk-collie-mixed", " Collie ", false, true},
		{"wk-router", "router", false, true},
		{"wk-router-upper", " ROUTER ", false, true},
		{"wk-keep", "collie", true, false},
		{routerName, "collie", false, false},
		{dreamName, "collie", false, false},
		{"wk-you", "you", false, false},
		{"wk-adopted", "adopted", false, false},
		{"wk-cli", "cli", false, false},
		{"wk-legacy-empty", "", false, false},
	} {
		w := &Worker{Name: tc.name, CreatedBy: tc.createdBy, Keep: tc.keep}
		if got := isManagedWorker(w); got != tc.want {
			t.Fatalf("isManagedWorker(%+v) = %v, want %v", w, got, tc.want)
		}
	}

	// 2) SpawnWithTopic normalizes empty/"router"/"Collie" to canonical routerName ("collie").
	spawnNode := &gcMockNode{}
	_, spSpawn := newWorkerGCTestEnv(t, spawnNode, nil)
	for i, rawBy := range []string{"", "router", " Collie "} {
		w, started, err := spSpawn.SpawnWithTopic("claude", spSpawn.dir, "task", mainThread, fmt.Sprintf("norm-%d", i), "", rawBy, "", "", "", false, "", "", "")
		if err != nil {
			t.Fatalf("SpawnWithTopic(by=%q): %v", rawBy, err)
		}
		if w.CreatedBy != routerName {
			t.Fatalf("SpawnWithTopic(by=%q) stored CreatedBy=%q, want %q", rawBy, w.CreatedBy, routerName)
		}
		if !isManagedWorker(w) {
			t.Fatalf("spawned worker %s must satisfy isManagedWorker", w.Name)
		}
		<-started
	}

	// 3) Emergency sweep skips 2m activity cooldown & max-2 cap, compresses idle
	// threshold to 2m/30s, targets only the pressured machine, and preserves every veto.
	local := &gcMockNode{panes: []gcMockPane{
		{name: "em-1", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "idle", sess: "s1", screen: "> "},
		{name: "em-2", paneID: "w2:p1", wsID: "w2", kind: "codex", status: "done", sess: "s2", screen: "> "},
		{name: "em-3", paneID: "w3:p1", wsID: "w3", kind: "claude", status: "idle", sess: "s3", screen: "> "},
		{name: "em-recent", paneID: "w4:p1", wsID: "w4", kind: "claude", status: "idle", sess: "s4", screen: "> "},
		{name: "em-busy", paneID: "w5:p1", wsID: "w5", kind: "claude", status: "working", sess: "s5", screen: "Working"},
		{name: "em-bg", paneID: "w6:p1", wsID: "w6", kind: "claude", status: "idle", sess: "s6", screen: "done\n1 background task\n> "},
		{name: "em-manual", paneID: "w7:p1", wsID: "w7", kind: "claude", status: "idle", sess: "s7", screen: "> "},
	}}
	remote := &gcMockNode{panes: []gcMockPane{
		{name: "rem-1", paneID: "r1:p1", wsID: "r1", kind: "claude", status: "idle", sess: "sr1", screen: "> "},
	}}
	_, sp := newWorkerGCTestEnv(t, local, map[string]*gcMockNode{"mac": remote})
	// Re-enable 2m activity cooldown and mark recent activity 10s ago on em-1 to prove emergency skips it.
	sp.gc.activityCooldown = defaultWorkerGCActivityCooldown
	sp.gc.activity = map[string]time.Time{"em-1": now.Add(-10 * time.Second)}
	// Wait: workerIdleLocked computes max(CreatedAt, ReportAt, gc.activity, IdleSince),
	// so keep gc.activity old enough for idleDur >= 2m on em-2 while verifying em-1 skips cooldown when IdleSince is 3m ago!
	sp.gc.activity = map[string]time.Time{"em-1": now.Add(-90 * time.Second)}
	sp.st.Workers = map[string]*Worker{
		// em-1 has activity 90s ago (within 2m cooldown!) -> wait: workerIdleLocked uses gc.activity as lastAct,
		// so under Critical 30s threshold em-1 has idleDur=90s >= 30s yet < 2m activity cooldown!
		"em-1":      {Name: "em-1", Kind: "claude", PaneID: "w1:p1", WorkspaceID: "w1", CreatedBy: "collie", CreatedAt: now.Add(-20 * time.Minute), Status: "idle", IdleSince: mkTime(3 * time.Minute), Session: "s1"},
		"em-2":      {Name: "em-2", Kind: "codex", PaneID: "w2:p1", WorkspaceID: "w2", CreatedBy: " Router ", CreatedAt: now.Add(-20 * time.Minute), Status: "done", IdleSince: mkTime(3 * time.Minute), Session: "s2"},
		"em-3":      {Name: "em-3", Kind: "claude", PaneID: "w3:p1", WorkspaceID: "w3", CreatedBy: "Collie", CreatedAt: now.Add(-20 * time.Minute), Status: "idle", IdleSince: mkTime(45 * time.Second), Session: "s3"},
		"em-recent": {Name: "em-recent", Kind: "claude", PaneID: "w4:p1", WorkspaceID: "w4", CreatedBy: "collie", CreatedAt: now.Add(-5 * time.Minute), Status: "idle", IdleSince: mkTime(10 * time.Second), Session: "s4"},
		"em-busy":   {Name: "em-busy", Kind: "claude", PaneID: "w5:p1", WorkspaceID: "w5", CreatedBy: "collie", CreatedAt: now.Add(-20 * time.Minute), Status: "working", Session: "s5"},
		"em-bg":     {Name: "em-bg", Kind: "claude", PaneID: "w6:p1", WorkspaceID: "w6", CreatedBy: "collie", CreatedAt: now.Add(-20 * time.Minute), Status: "idle", IdleSince: mkTime(5 * time.Minute), Session: "s6"},
		"em-manual": {Name: "em-manual", Kind: "claude", PaneID: "w7:p1", WorkspaceID: "w7", CreatedBy: "you", CreatedAt: now.Add(-20 * time.Minute), Status: "idle", IdleSince: mkTime(5 * time.Minute), Session: "s7"},
		"rem-1":     {Name: "rem-1", Kind: "claude", Machine: "mac", PaneID: "r1:p1@mac", WorkspaceID: "r1@mac", CreatedBy: "collie", CreatedAt: now.Add(-20 * time.Minute), Status: "idle", IdleSince: mkTime(10 * time.Minute), Session: "sr1"},
	}

	ctx := context.Background()
	live, answered, _ := sp.liveAgentsWithStatus(ctx)
	// Critical emergency sweep (30s threshold) on local ("") must hibernate ALL 3 eligible (em-1, em-2, em-3) in one pass!
	got := sp.runEmergencyWorkerGCSweep(ctx, live, answered, "", memCritIdleLimit, "test-emergency", now)
	if got != 3 {
		t.Fatalf("emergency sweep hibernated %d, want 3 (skipping max-2 cap and 2m cooldown)", got)
	}
	for _, ended := range []string{"em-1", "em-2", "em-3"} {
		if !sp.st.Workers[ended].Ended {
			t.Fatalf("expected %s hibernated in emergency sweep", ended)
		}
	}
	for _, keep := range []string{"em-recent", "em-busy", "em-bg", "em-manual", "rem-1"} {
		if sp.st.Workers[keep].Ended {
			t.Fatalf("worker %s must NOT be hibernated by local emergency sweep", keep)
		}
	}

	// 4) P1-4 regression: Critical 30s emergency sweep must NEVER kill a starting
	//    worker (within 2m spawn budget, no session yet) or empty startup shell,
	//    and must strictly respect WorkerIdleGCMinutes=-1 opt-out.
	local3 := &gcMockNode{panes: []gcMockPane{
		{name: "wk-starting", paneID: "ws1:p1", wsID: "ws1", kind: "", status: "idle", screen: "$ "},
		{name: "wk-idle-optout", paneID: "ws2:p1", wsID: "ws2", kind: "claude", status: "idle", sess: "s-optout", screen: "> "},
	}}
	_, sp3 := newWorkerGCTestEnv(t, local3, nil)
	startW := &Worker{Name: "wk-starting", Kind: "claude", PaneID: "ws1:p1", WorkspaceID: "ws1", CreatedBy: "collie", CreatedAt: now.Add(-45 * time.Second), Status: "starting"}
	idleW := &Worker{Name: "wk-idle-optout", Kind: "claude", PaneID: "ws2:p1", WorkspaceID: "ws2", CreatedBy: "collie", CreatedAt: now.Add(-10 * time.Minute), Status: "idle", IdleSince: mkTime(5 * time.Minute), Session: "s-optout"}
	sp3.st.Workers = map[string]*Worker{"wk-starting": startW, "wk-idle-optout": idleW}
	_, spCancel := context.WithCancel(context.Background())
	defer spCancel()
	sp3.registerWorkerSpawnLocked(sp3.workerRefLocked(startW), spCancel)

	live3, ans3, _ := sp3.liveAgentsWithStatus(ctx)
	// First: WorkerIdleGCMinutes=-1 disables emergency hibernation completely.
	sp3.st.Settings.WorkerIdleGCMinutes = -1
	if got := sp3.runEmergencyWorkerGCSweep(ctx, live3, ans3, "", memCritIdleLimit, "test-crit", now); got != 0 {
		t.Fatalf("WorkerIdleGCMinutes=-1 must disable emergency GC, got %d", got)
	}
	if sp3.st.Workers["wk-starting"].Ended || sp3.st.Workers["wk-idle-optout"].Ended {
		t.Fatal("WorkerIdleGCMinutes=-1 allowed emergency GC to hibernate workers")
	}

	// Second: with GC enabled, 30s emergency sweep hibernates idleW (resumable)
	// while leaving starting worker (45s old, no session) untouched!
	sp3.st.Settings.WorkerIdleGCMinutes = 0
	if got := sp3.runEmergencyWorkerGCSweep(ctx, live3, ans3, "", memCritIdleLimit, "test-crit", now); got != 1 {
		t.Fatalf("30s emergency sweep got %d, want 1 (only resumable idle worker)", got)
	}
	if sp3.st.Workers["wk-starting"].Ended || sp3.st.Workers["wk-starting"].WorkspaceID == "" {
		t.Fatalf("30s emergency sweep killed starting worker: %+v", sp3.st.Workers["wk-starting"])
	}
	if !sp3.st.Workers["wk-idle-optout"].Ended {
		t.Fatal("resumable idle worker should be hibernated when GC is enabled")
	}
}

func TestWorkerGCSelectPrebuiltVetoAndEndedSkip(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	oldIdle := now.Add(-3 * time.Hour)
	recentIdle := now.Add(-50 * time.Minute)

	sp := &Super{
		st: &State{
			Settings: Settings{WorkerIdleGCMinutes: 120, WorkerMaxLivePerMachine: 3},
			Workers:  map[string]*Worker{},
			Threads: map[string]*Thread{
				"gh:42": {ID: "gh:42", Subscribers: []string{"wk-sub-veto", "wk-self-from"}},
			},
			Triggers: []*Trigger{
				{ID: "t-direct", Source: "router", Status: "queued", Targets: []string{"wk-direct-veto"}},
				{ID: "t-sub", Source: "webhook:ci", Thread: "gh:42", From: "ci-bot", Status: "queued"},
				{ID: "t-self", Source: "webhook:ci", Thread: "gh:42", From: "wk-self-from", Status: "queued"},
				{ID: "t-chat", Source: "chat", Thread: "gh:42", From: "you", Status: "queued"},
				{ID: "t-done", Source: "router", Status: "delivered", Targets: []string{"wk-idle-pick"}},
			},
		},
	}
	sp.gc.gracePeriod = -1

	// Seed 200 historical ended workers (not startup empty shells) that must be skipped early.
	for i := 0; i < 200; i++ {
		name := fmt.Sprintf("wk-ended-%03d", i)
		sp.st.Workers[name] = &Worker{
			Name: name, Kind: "claude", PaneID: fmt.Sprintf("p-ended-%03d", i), WorkspaceID: fmt.Sprintf("ws-e-%03d", i),
			Session: fmt.Sprintf("sess-e-%03d", i), CreatedBy: routerName, CreatedAt: now.Add(-10 * time.Hour),
			Ended: true, Status: workerStatusGone,
		}
	}

	// Ended startup empty shell MUST NOT be skipped by the ended-worker fast path.
	sp.st.Workers["wk-ended-shell"] = &Worker{
		Name: "wk-ended-shell", Kind: "claude", PaneID: "p-shell", WorkspaceID: "ws-shell",
		CreatedBy: routerName, CreatedAt: now.Add(-2 * time.Hour), Ended: true, StartupFailed: true, Status: workerStatusFailed,
	}

	live := map[string]liveAgent{}
	addLiveIdle := func(name string, idleAt time.Time) {
		w := &Worker{
			Name: name, Kind: "claude", PaneID: "p-" + name, WorkspaceID: "ws-" + name, Session: "s-" + name,
			CreatedBy: routerName, CreatedAt: now.Add(-4 * time.Hour), Status: workerStatusIdle, IdleSince: &idleAt,
		}
		sp.st.Workers[name] = w
		live[name] = liveAgent{Name: name, Pane: w.PaneID, Workspace: w.WorkspaceID, Kind: w.Kind, Status: workerStatusIdle, Session: w.Session}
	}
	addLiveIdle("wk-direct-veto", oldIdle)
	addLiveIdle("wk-sub-veto", oldIdle)
	addLiveIdle("wk-self-from", oldIdle)
	addLiveIdle("wk-idle-pick", oldIdle.Add(time.Minute))
	addLiveIdle("wk-cooldown", oldIdle)
	addLiveIdle("wk-lru-victim", recentIdle)

	// Record recent activity cooldown on wk-cooldown (90s ago: blocked by 2m regular cooldown,
	// eligible under 30s emergency idleLimit, and still counts toward liveByM!).
	sp.gc.activity = map[string]time.Time{"wk-cooldown": now.Add(-90 * time.Second)}
	// Remove t-sub's veto on wk-self-from by using a dedicated thread where only t-self fires.
	sp.st.Threads["gh:self"] = &Thread{ID: "gh:self", Subscribers: []string{"wk-self-from"}}
	sp.st.Threads["gh:42"].Subscribers = []string{"wk-sub-veto"}
	sp.st.Triggers[2].Thread = "gh:self"

	sp.mu.Lock()
	// Regular selection caps at workerGCMaxPerCycle (2): tierFault ("wk-ended-shell") first, then oldest idle ("wk-self-from").
	cands := sp.selectWorkerGCCandidatesLocked(live, nil, now)
	// Emergency selection bypasses activity cooldown and cap, skips fault shell, and still honors queued trigger vetoes.
	emerg := sp.selectWorkerGCCandidatesWithOptsLocked(live, nil, now, workerGCOpts{
		emergency: true, idleLimit: 30 * time.Second, reason: "mem-pressure",
	})
	sp.mu.Unlock()

	if len(cands) != 2 || cands[0].name != "wk-ended-shell" || cands[0].rule != "fault" || cands[1].name != "wk-self-from" || cands[1].rule != "idle" {
		t.Fatalf("regular candidates = %+v, want [wk-ended-shell(fault), wk-self-from(idle)]", cands)
	}
	emergNames := make([]string, 0, len(emerg))
	for _, c := range emerg {
		emergNames = append(emergNames, c.name)
	}
	for _, forbidden := range []string{"wk-direct-veto", "wk-sub-veto", "wk-ended-shell"} {
		if slices.Contains(emergNames, forbidden) {
			t.Fatalf("emergency candidates unexpectedly included %q: %v", forbidden, emergNames)
		}
	}
	for _, want := range []string{"wk-self-from", "wk-idle-pick", "wk-cooldown", "wk-lru-victim"} {
		if !slices.Contains(emergNames, want) {
			t.Fatalf("emergency candidates missing %q: %v", want, emergNames)
		}
	}

	// Verify vetoed live workers still count toward liveByM for soft-cap LRU.
	sp.mu.Lock()
	delete(sp.st.Workers, "wk-ended-shell")
	delete(sp.st.Workers, "wk-self-from")
	delete(sp.st.Workers, "wk-idle-pick")
	// Remaining live managed workers on machine "": wk-direct-veto, wk-sub-veto, wk-cooldown, wk-lru-victim (4 > maxLive 3).
	lruCands := sp.selectWorkerGCCandidatesLocked(live, nil, now)
	// When only ended non-empty-shell workers remain, selection returns nil early.
	for _, n := range []string{"wk-direct-veto", "wk-sub-veto", "wk-cooldown", "wk-lru-victim"} {
		delete(sp.st.Workers, n)
	}
	emptyCands := sp.selectWorkerGCCandidatesLocked(live, nil, now)
	sp.mu.Unlock()

	if len(lruCands) != 1 || lruCands[0].name != "wk-lru-victim" || lruCands[0].rule != "lru" {
		t.Fatalf("soft-cap LRU candidates = %+v, want [wk-lru-victim(lru)]", lruCands)
	}
	if len(emptyCands) != 0 {
		t.Fatalf("ended-only workers should return empty candidates, got %+v", emptyCands)
	}
}
