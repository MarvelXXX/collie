package collie

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestLiveClassifierAcceptsSymlinkedPathsAndProtocolFlags verifies the live
// process probe recognizes common Node/Bun MCP/LSP launch forms that the
// symlink-free TOCTOU rejection and live-mode flag short-circuit used to miss
// (macOS /tmp symlink, Homebrew/nvm shims, generic entrypoints with flags).
func TestLiveClassifierAcceptsSymlinkedPathsAndProtocolFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	real := filepath.Join(t.TempDir(), "real")
	bundleDir := filepath.Join(real, "agentmemory", "dist")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(bundleDir, "standalone.mjs")
	if err := os.WriteFile(bundle, []byte("console.log(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkRoot := filepath.Join(t.TempDir(), "link-root")
	if err := os.Symlink(real, linkRoot); err != nil {
		t.Skipf("symlink creation unsupported: %v", err)
	}
	viaLink := filepath.Join(linkRoot, "agentmemory", "dist", "standalone.mjs")

	if !paneAgentMemorySidecarArgvWithMode([]string{"node", viaLink}, "", true) {
		t.Fatal("symlinked absolute agentmemory bundle must be recognized in live mode")
	}
	if !paneMCPServerArgvInCwd([]string{"node", viaLink}, "", true) {
		t.Fatal("symlinked bundle must be classified as an MCP server in live mode")
	}

	cli := filepath.Join(real, "cli.js")
	if err := os.WriteFile(cli, []byte("void 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !paneMCPServerArgvInCwd([]string{"node", cli, "--mcp"}, "", true) {
		t.Fatal("node generic entrypoint with --mcp must be recognized in live mode")
	}
	if !panePersistentHelperInCwd([]string{"node", cli, "--stdio"}, "", true) {
		t.Fatal("node generic entrypoint with --stdio must be recognized in live mode")
	}
	if !paneMCPServerArgvInCwd([]string{"bun", "x", "@modelcontextprotocol/server-memory"}, "", true) {
		t.Fatal("bun x @modelcontextprotocol package must be recognized in live mode")
	}

	// Relative scripts stay unverifiable after a possible process.chdir.
	if panePersistentHelperInCwd([]string{"node", "./cli.js", "--stdio"}, real, true) {
		t.Fatal("relative entrypoint must remain rejected in live mode")
	}

	// A canonical-looking path symlinked to an unrelated job must not be
	// recognized as the bundle: resolution follows the link to the target.
	job := filepath.Join(real, "jobs", "work.mjs")
	if err := os.MkdirAll(filepath.Dir(job), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job, []byte("setInterval(()=>{},1000)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	aliasDir := filepath.Join(real, "wrong", "agentmemory", "dist")
	if err := os.MkdirAll(aliasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(aliasDir, "standalone.mjs")
	if err := os.Symlink(job, alias); err != nil {
		t.Fatal(err)
	}
	if paneAgentMemorySidecarArgvWithMode([]string{"node", alias}, "", true) {
		t.Fatal("symlink alias resolving to an unrelated job must not match the bundle")
	}
}

// TestHibernationClosePendingAliveRecovers verifies a persisted ambiguous
// workspace.close while the pane is still alive is retried and, if the RPC keeps
// failing, rolled back instead of leaving a permanent prompt/topic fence.
func TestHibernationClosePendingAliveRecovers(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	t.Run("transport errors roll back after recovery window", func(t *testing.T) {
		local := &gcMockNode{panes: []gcMockPane{{
			name: "wk-rec", paneID: "w1:p1", wsID: "w1", kind: "claude",
			status: "done", sess: "s-rec", screen: "> ",
		}}}
		local.onClose = func(string) (bool, error) { return false, io.EOF }
		_, sp := newWorkerGCTestEnv(t, local, nil)
		sp.gc.closeRecoverWindow = time.Second
		sp.gc.closeRetryInterval = -1

		w := &Worker{
			Name: "wk-rec", Kind: "claude", Thread: mainThread, PaneID: "w1:p1", WorkspaceID: "w1",
			Status: workerStatusDone, OneShot: true, ReportAt: now.Add(-time.Minute), Session: "s-rec",
			Hibernating: true, HibernationClosePending: true,
			CreatedBy: routerName, CreatedAt: now.Add(-time.Hour),
		}
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		ref := sp.workerRefLocked(w)
		sp.mu.Unlock()

		sp.reconcileHibernatingWorker(ctx, gcReconcile{ref: ref, alive: true}, now)
		sp.mu.Lock()
		blocked := sp.isPaneCloseBlockedLocked(w, w.PaneID)
		sp.mu.Unlock()
		if !blocked || !w.Hibernating || w.Ended {
			t.Fatalf("first ambiguous attempt should keep the close fence: blocked=%v w=%+v", blocked, w)
		}
		if len(local.closedWS) != 1 {
			t.Fatalf("expected one retry close RPC, got %d", len(local.closedWS))
		}

		// Past the bounded window: roll back so input works again.
		sp.reconcileHibernatingWorker(ctx, gcReconcile{ref: ref, alive: true}, now.Add(2*time.Second))
		sp.mu.Lock()
		blocked = sp.isPaneCloseBlockedLocked(w, w.PaneID)
		pending := w.HibernationClosePending
		hibernating := w.Hibernating
		ended := w.Ended
		sp.mu.Unlock()
		if blocked || pending || hibernating || ended {
			t.Fatalf("recovery window must release the fence: blocked=%v pending=%v hibernating=%v ended=%v",
				blocked, pending, hibernating, ended)
		}
	})

	t.Run("successful retry finalizes hibernation", func(t *testing.T) {
		local := &gcMockNode{panes: []gcMockPane{{
			name: "wk-ok", paneID: "w1:p1", wsID: "w1", kind: "claude",
			status: "done", sess: "s-ok", screen: "> ",
		}}}
		_, sp := newWorkerGCTestEnv(t, local, nil)
		sp.gc.closeRetryInterval = -1

		w := &Worker{
			Name: "wk-ok", Kind: "claude", Thread: mainThread, PaneID: "w1:p1", WorkspaceID: "w1",
			Status: workerStatusDone, OneShot: true, ReportAt: now.Add(-time.Minute), Session: "s-ok",
			Hibernating: true, HibernationClosePending: true,
			CreatedBy: routerName, CreatedAt: now.Add(-time.Hour),
		}
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		ref := sp.workerRefLocked(w)
		sp.mu.Unlock()

		sp.reconcileHibernatingWorker(ctx, gcReconcile{ref: ref, alive: true}, now)
		sp.mu.Lock()
		ended, hibernating, pane := w.Ended, w.Hibernating, w.PaneID
		sp.mu.Unlock()
		if !ended || hibernating || pane != "" {
			t.Fatalf("successful retry must finalize: ended=%v hibernating=%v pane=%q", ended, hibernating, pane)
		}
		if len(local.closedWS) != 1 {
			t.Fatalf("expected one close RPC, got %d", len(local.closedWS))
		}
	})
}

// TestResolvePaneInputBindingIgnoresStaleNameCache verifies a pre-lookup stale
// h.names entry cannot reject a live agent.list resolution onto a new pane.
func TestResolvePaneInputBindingIgnoresStaleNameCache(t *testing.T) {
	local := &gcMockNode{panes: []gcMockPane{{
		name: "wk-move", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "done",
		sess: "s-move", screen: "> ",
	}}}
	srv, _ := newWorkerGCTestEnv(t, local, nil)
	srv.herdr.mu.Lock()
	srv.herdr.names["wk-move"] = "w1:p1"
	srv.herdr.mu.Unlock()

	b, err := srv.resolvePaneInputBinding(context.Background(), "wk-move")
	if err != nil {
		t.Fatalf("stale name cache must not reject fresh resolution: %v", err)
	}
	if b.paneID == "" {
		t.Fatalf("binding missing paneID: %+v", b)
	}
}

func TestStrictValidationAcceptsNullContent(t *testing.T) {
	cases := []struct {
		format string
		line   string
	}{
		{"codex", `{"type":"response_item","payload":{"type":"message","role":"assistant","content":null}}`},
		{"claude", `{"type":"assistant","message":{"role":"assistant","content":null}}`},
		{"agy", `{"type":"PLANNER_RESPONSE","content":null}`},
	}
	for _, tc := range cases {
		if !strictValidateJSONLine(tc.format, []byte(tc.line)) {
			t.Fatalf("%s: valid content:null line rejected: %s", tc.format, tc.line)
		}
	}
}

func TestCodexStrictUserTurnNotDoubleCounted(t *testing.T) {
	lines := []string{
		`{"type":"event_msg","timestamp":"2026-01-01T00:00:00Z","payload":{"type":"user_message","message":"hello"}}`,
		`{"type":"response_item","timestamp":"2026-01-01T00:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
	}

	tr := newTranscript(filepath.Join(t.TempDir(), "codex.jsonl"), "codex")
	tr.strict = true
	for _, line := range lines {
		if !tr.codexLine([]byte(line)) {
			t.Fatalf("codex line not consumed: %s", line)
		}
	}
	if tr.userCount != 1 {
		t.Fatalf("userCount=%d, want 1 (paired event_msg+response_item must count once)", tr.userCount)
	}
	if len(tr.msgs) != 1 || tr.msgs[0].Kind != "user" {
		t.Fatalf("msgs=%+v, want exactly one user message", tr.msgs)
	}

	// Non-strict mode keeps the response_item-only behavior.
	tr2 := newTranscript(filepath.Join(t.TempDir(), "codex2.jsonl"), "codex")
	for _, line := range lines {
		tr2.codexLine([]byte(line))
	}
	if tr2.userCount != 1 || len(tr2.msgs) != 1 {
		t.Fatalf("non-strict userCount=%d msgs=%d, want 1/1", tr2.userCount, len(tr2.msgs))
	}
}
