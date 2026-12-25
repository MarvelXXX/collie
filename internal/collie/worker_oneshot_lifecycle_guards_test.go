package collie

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lihuanyu0w0/collie/internal/nodetest"
)

func lgModes() []string { return []string{"topic", "retire", "gc"} }

func lgSetupWorker(t *testing.T) (*Server, *Super, *gcMockNode, *Worker) {
	t.Helper()
	node := &gcMockNode{
		panes: []gcMockPane{{
			name: "wk", paneID: "ws1:p1", wsID: "ws1", kind: "claude",
			status: "done", sess: "sess-wk", screen: "❯ ",
		}},
		processInfo: map[string]PaneProcessInfo{"ws1:p1": {ShellPID: testIdleShellPID()}},
	}
	srv, sp := newWorkerGCTestEnv(t, node, nil)
	reportAt := time.Now().Add(-20 * time.Minute).Truncate(time.Millisecond)
	w := &Worker{
		Name: "wk", Thread: mainThread, Topic: "Sample", Kind: "claude", Cwd: sp.dir,
		CreatedBy: routerName, CreatedAt: time.Now().Add(-time.Hour),
		PaneID: "ws1:p1", WorkspaceID: "ws1", Session: "sess-wk",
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
	return srv, sp, node, w
}

func lgRunMode(t *testing.T, mode string, srv *Server, sp *Super, node *gcMockNode, w *Worker) int {
	t.Helper()
	switch mode {
	case "topic":
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Sample","release_done_oneshots":true}`))
		srv.superTopicClose(rec, req)
		return rec.Code
	case "retire":
		sp.mu.Lock()
		if sp.workerOneShotGen == nil {
			sp.workerOneShotGen = map[string]uint64{}
		}
		sp.workerOneShotGen[w.Name]++
		gen := sp.workerOneShotGen[w.Name]
		ref := sp.workerRefLocked(w)
		reportAt := w.ReportAt
		sp.mu.Unlock()
		sp.runWorkerOneShotRetire(ref, gen, reportAt)
		return 0
	case "gc":
		sp.mu.Lock()
		live := map[string]liveAgent{}
		for _, p := range node.panes {
			live[p.name] = liveAgent{Pane: p.paneID, Name: p.name, Workspace: p.wsID, Kind: p.kind, Status: p.status, Session: p.sess}
		}
		sp.gc.gracePeriod = -1
		sp.gc.activityCooldown = -1
		sp.mu.Unlock()
		sp.runWorkerGCSweep(t.Context(), live, map[string]bool{"": true}, time.Now())
		return 0
	default:
		t.Fatalf("unknown mode %q", mode)
		return 0
	}
}

func lgReload(t *testing.T, db *sql.DB, dir string, node *gcMockNode) (*Server, *Super, *Worker) {
	t.Helper()
	st, err := loadState(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv, sp := newWorkerGCTestEnv(t, node, nil)
	sp.st = st
	sp.db = db
	sp.dir = dir
	srv.home = dir
	return srv, sp, st.Workers["wk"]
}

func lgDBWorker(t *testing.T, db *sql.DB, name string) *Worker {
	t.Helper()
	var raw string
	if err := db.QueryRow(`SELECT data FROM workers WHERE name=?`, name).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var w Worker
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		t.Fatal(err)
	}
	return &w
}

func lgHookPhase1(sp *Super, fn func() error) *atomic.Bool {
	done := new(atomic.Bool)
	sp.flushSaveFn = func(db *sql.DB, st *State, del []string, cache *flushCache) (map[string]string, error) {
		delta, err := saveStateCachedWithSearchDelta(db, st, del, cache)
		if err != nil || st.Workers["wk"] == nil || !st.Workers["wk"].Hibernating || done.Load() {
			return delta, err
		}
		if err := fn(); err != nil {
			return nil, err
		}
		done.Store(true)
		return delta, nil
	}
	return done
}

func lgPrompt(srv *Server, target string) (int, string) {
	req := httptest.NewRequest(http.MethodPost, "/api/agents/"+target+"/prompt", strings.NewReader(`{"text":"follow up"}`))
	req.SetPathValue("target", target)
	rec := httptest.NewRecorder()
	srv.promptAgent(rec, req)
	var out struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Error
}

func lgSendText(srv *Server, paneID, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/panes/"+paneID+"/text", strings.NewReader(body))
	req.SetPathValue("id", paneID)
	rec := httptest.NewRecorder()
	srv.sendText(rec, req)
	return rec.Code
}

func lgSendKeys(srv *Server, paneID, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/panes/"+paneID+"/keys", strings.NewReader(body))
	req.SetPathValue("id", paneID)
	rec := httptest.NewRecorder()
	srv.sendKeys(rec, req)
	return rec.Code
}

func lgHookRPC(srv *Server, node *gcMockNode, fn func(method string, params map[string]any) (any, *HerdrError, bool)) {
	srv.herdr.local.conn = &herdrConn{dial: func(_ context.Context) (net.Conn, error) {
		c, peer := net.Pipe()
		go func() {
			defer peer.Close()
			var r struct {
				ID, Method string
				Params     map[string]any
			}
			if err := json.NewDecoder(bufio.NewReader(peer)).Decode(&r); err != nil {
				return
			}
			var val any
			var errOut any
			handled := false
			if fn != nil {
				var herr *HerdrError
				val, herr, handled = fn(r.Method, r.Params)
				if herr != nil {
					errOut = herr
				}
			}
			if !handled {
				var err error
				val, err = node.handle(r.Method, r.Params)
				if err != nil {
					errOut = err
				}
			}
			env := map[string]any{"id": r.ID}
			if errOut != nil {
				env["error"] = errOut
			} else {
				env["result"] = val
			}
			_ = json.NewEncoder(peer).Encode(env)
		}()
		return c, nil
	}}
}

func lgAgentDetail(p gcMockPane) map[string]any {
	return map[string]any{
		"agent": map[string]any{
			"name":          p.name,
			"pane_id":       p.paneID,
			"workspace_id":  p.wsID,
			"agent":         p.kind,
			"agent_status":  p.status,
			"agent_session": map[string]string{"kind": "id", "value": p.sess},
		},
	}
}

func TestPaneInputPendingCloseNameBindingAndTerminalSync(t *testing.T) {
	t.Run("pending_close_eof_cancel_and_restart_reject_all_inputs", func(t *testing.T) {
		for _, mode := range lgModes() {
			for _, sc := range []string{"eof", "restart", "cancel", "busy-control"} {
				if sc == "cancel" && mode != "topic" {
					continue
				}
				t.Run(mode+"/"+sc, func(t *testing.T) {
					srv, sp, node, w := lgSetupWorker(t)
					release, done := make(chan struct{}), make(chan error, 1)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					srv.herdr.local.conn = &herdrConn{dial: func(_ context.Context) (net.Conn, error) {
						c, peer := net.Pipe()
						go func() {
							defer peer.Close()
							var r struct {
								ID, Method string
								Params     map[string]any
							}
							if err := json.NewDecoder(bufio.NewReader(peer)).Decode(&r); err != nil {
								return
							}
							if r.Method == "workspace.close" && sc != "busy-control" {
								if sc == "cancel" {
									cancel()
								} else {
									_ = peer.Close()
								}
								<-release
								_, err := node.handle(r.Method, r.Params)
								done <- err
								return
							}
							if r.Method == "workspace.close" && sc == "busy-control" {
								node.mu.Lock()
								node.closeErr = &HerdrError{Code: "busy", Message: "refused"}
								node.mu.Unlock()
							}
							val, herr := node.handle(r.Method, r.Params)
							env := map[string]any{"id": r.ID}
							if herr != nil {
								env["error"] = herr
							} else {
								env["result"] = val
							}
							_ = json.NewEncoder(peer).Encode(env)
						}()
						return c, nil
					}}
					closeCode := 0
					if sc == "cancel" {
						rec := httptest.NewRecorder()
						req := httptest.NewRequestWithContext(ctx, http.MethodPost, topicClosePath, strings.NewReader(`{"topic":"Sample","release_done_oneshots":true}`))
						srv.superTopicClose(rec, req)
						closeCode = rec.Code
					} else {
						closeCode = lgRunMode(t, mode, srv, sp, node, w)
					}
					if sc == "busy-control" {
						if code, _ := lgPrompt(srv, w.PaneID); code != http.StatusOK || len(node.prompted) != 1 {
							t.Fatalf("explicit refusal must allow retry: code=%d prompted=%v", code, node.prompted)
						}
						return
					}
					if sc == "restart" {
						srv2, _, _ := lgReload(t, sp.db, sp.dir, node)
						srv2.herdr.local.conn = srv.herdr.local.conn
						srv = srv2
					}
					pCode, pErr := lgPrompt(srv, w.PaneID)
					tCode := lgSendText(srv, w.PaneID, `{"text":"new","enter":true}`)
					kCode := lgSendKeys(srv, w.PaneID, `{"keys":["enter"]}`)
					close(release)
					select {
					case err := <-done:
						if err != nil {
							t.Fatal(err)
						}
					case <-time.After(2 * time.Second):
						t.Fatal("delayed close did not execute")
					}
					if mode == "topic" && closeCode != http.StatusBadGateway {
						t.Fatalf("expected 502 on ambiguous close, got %d", closeCode)
					}
					if pCode != http.StatusConflict || pErr != "worker workspace is closing" ||
						tCode != http.StatusConflict || kCode != http.StatusConflict || len(node.prompted) != 0 {
						t.Fatalf("pending close must reject all inputs: prompt=%d(%q) text=%d keys=%d sent=%v", pCode, pErr, tCode, kCode, node.prompted)
					}
				})
			}
		}
	})

	t.Run("name_binding_pins_alias_and_rejects_ambiguous_or_unknown", func(t *testing.T) {
		for _, mode := range lgModes() {
			t.Run(mode+"/stale_alias_phase2_rejected", func(t *testing.T) {
				srv, sp, node, w := lgSetupWorker(t)
				srv.herdr.Remember(w.PaneID, "old-alias")
				srv.herdr.Remember(w.PaneID, w.Name)
				pCode := 0
				node.onClose = func(_ string) (bool, error) {
					pCode, _ = lgPrompt(srv, "old-alias")
					return true, nil
				}
				_ = lgRunMode(t, mode, srv, sp, node, w)
				if pCode != http.StatusNotFound || len(node.prompted) != 0 || len(node.closedWS) != 1 {
					t.Fatalf("stale alias on named pane must return 404 without sending: prompt=%d sent=%v closes=%v", pCode, node.prompted, node.closedWS)
				}
			})
			t.Run(mode+"/stale_alias_inflight_coordinated", func(t *testing.T) {
				srv, sp, node, w := lgSetupWorker(t)
				srv.herdr.Remember(w.PaneID, "old-alias")
				srv.herdr.Remember(w.PaneID, w.Name)
				if code, _ := lgPrompt(srv, "old-alias"); code != http.StatusNotFound || len(node.prompted) != 0 {
					t.Fatalf("stale alias on named pane must return 404 without sending: code=%d sent=%v", code, node.prompted)
				}
				srv.herdr.mu.Lock()
				srv.herdr.names["direct-stale"] = w.PaneID
				srv.herdr.mu.Unlock()
				if code, _ := lgPrompt(srv, "direct-stale"); code != http.StatusNotFound || len(node.prompted) != 0 {
					t.Fatalf("direct stale cache alias on named pane must return 404: code=%d sent=%v", code, node.prompted)
				}
				// Legacy unnamed pane (no live name, no h.named entry) still
				// falls back to worker.PaneID and coordinates in-flight input.
				node.mu.Lock()
				node.panes[0].name = ""
				node.mu.Unlock()
				srv.herdr.ForgetPane(w.PaneID)
				start, release, ackCh := make(chan struct{}), make(chan struct{}), make(chan int, 1)
				lgHookRPC(srv, node, func(m string, p map[string]any) (any, *HerdrError, bool) {
					if m == "agent.prompt" {
						close(start)
						<-release
						if p["target"] != w.PaneID {
							return nil, &HerdrError{Code: "wrong_target"}, true
						}
					}
					return nil, nil, false
				})
				lgHookPhase1(sp, func() error {
					go func() {
						c, _ := lgPrompt(srv, w.Name)
						ackCh <- c
					}()
					<-start
					return nil
				})
				closeCode := 0
				if mode == "gc" {
					sp.mu.Lock()
					live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Name: w.Name, Workspace: w.WorkspaceID, Kind: w.Kind, Status: "done", Session: node.panes[0].sess}}
					sp.gc.gracePeriod = -1
					sp.gc.activityCooldown = -1
					sp.mu.Unlock()
					sp.runWorkerGCSweep(t.Context(), live, map[string]bool{"": true}, time.Now())
				} else {
					closeCode = lgRunMode(t, mode, srv, sp, node, w)
				}
				close(release)
				select {
				case ack := <-ackCh:
					if ack != http.StatusOK || closeCode == http.StatusOK || len(node.closedWS) != 0 {
						t.Fatalf("in-flight legacy unnamed prompt diverged: ack=%d close=%d closed=%v", ack, closeCode, node.closedWS)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("in-flight legacy unnamed prompt did not start or finish")
				}
				row := lgDBWorker(t, sp.db, w.Name)
				if !row.ReportInvalidatedAt.Equal(row.ReportAt) {
					t.Fatalf("expected persisted invalidation, got %+v", row)
				}
			})
		}

		srv, _, node, w := lgSetupWorker(t)
		srv.herdr.Remember("ws9:p9", w.Name)
		if code, _ := lgPrompt(srv, w.Name); code != http.StatusConflict || len(node.prompted) != 0 {
			t.Fatalf("mismatched worker vs cached name must return 409: code=%d", code)
		}
		node.panes = append(node.panes,
			gcMockPane{name: "dup", paneID: "ws2:p1", wsID: "ws2", kind: "claude", status: "done"},
			gcMockPane{name: "dup", paneID: "ws3:p1", wsID: "ws3", kind: "claude", status: "done"},
		)
		if code, _ := lgPrompt(srv, "dup"); code != http.StatusConflict {
			t.Fatalf("duplicate live names must return 409, got %d", code)
		}
		if code, _ := lgPrompt(srv, "missing-agent"); code != http.StatusNotFound {
			t.Fatalf("unknown name must return 404, got %d", code)
		}
		for _, sc := range []string{"stale-cache-renamed-pane", "stale-worker-renamed-pane", "stale-worker-manual-pane", "stale-cache-vanished-pane", "legacy-unnamed-pane"} {
			t.Run("absent_target/"+sc, func(t *testing.T) {
				s, sp, n, wk := lgSetupWorker(t)
				switch sc {
				case "stale-cache-renamed-pane":
					s.herdr.Remember(wk.PaneID, "other")
				case "stale-worker-renamed-pane":
					sp.mu.Lock()
					cp := *wk
					cp.Name = "other"
					sp.st.Workers["other"] = &cp
					sp.mu.Unlock()
				case "stale-worker-manual-pane":
					n.panes[0].name = "manual-a"
					sp.mu.Lock()
					delete(sp.st.Workers, wk.Name)
					cp := *wk
					cp.Name = "other"
					sp.st.Workers["other"] = &cp
					sp.mu.Unlock()
				case "stale-cache-vanished-pane":
					s.herdr.mu.Lock()
					s.herdr.names["other"] = wk.PaneID
					s.herdr.mu.Unlock()
					n.panes = nil
				case "legacy-unnamed-pane":
					n.panes[0].name = ""
					s.herdr.Remember(wk.PaneID, "other")
				}
				code, _ := lgPrompt(s, "other")
				if sc == "legacy-unnamed-pane" {
					if code != http.StatusOK || len(n.prompted) != 1 {
						t.Fatalf("legacy unnamed pane must succeed: code=%d prompted=%v", code, n.prompted)
					}
					return
				}
				if code != http.StatusNotFound || len(n.prompted) != 0 {
					t.Fatalf("absent target %s must return 404 without sending: code=%d prompted=%v", sc, code, n.prompted)
				}
				if sc == "stale-cache-renamed-pane" {
					if code2, _ := lgPrompt(s, "other"); code2 != http.StatusNotFound || len(n.prompted) != 0 {
						t.Fatalf("repeat call must stay 404 without sending: code=%d prompted=%v", code2, n.prompted)
					}
				}
			})
		}
	})

	t.Run("terminal_text_and_keys_coordinate_and_persist", func(t *testing.T) {
		for _, mode := range lgModes() {
			t.Run(mode+"/split_text_then_enter_phase1", func(t *testing.T) {
				srv, sp, node, w := lgSetupWorker(t)
				var textRPC, enterRPC atomic.Int32
				lgHookRPC(srv, node, func(m string, p map[string]any) (any, *HerdrError, bool) {
					if p["pane_id"] == w.PaneID && m == "pane.send_text" {
						textRPC.Add(1)
						return map[string]bool{"ok": true}, nil, true
					}
					if p["pane_id"] == w.PaneID && m == "pane.send_keys" {
						enterRPC.Add(1)
						return map[string]bool{"ok": true}, nil, true
					}
					return nil, nil, false
				})
				tc, kc := 0, 0
				lgHookPhase1(sp, func() error {
					tc = lgSendText(srv, w.PaneID, `{"text":"new task"}`)
					kc = lgSendKeys(srv, w.PaneID, `{"keys":["enter"]}`)
					return nil
				})
				_ = lgRunMode(t, mode, srv, sp, node, w)
				if tc != 200 || kc != 200 || textRPC.Load() != 1 || enterRPC.Load() != 1 || len(node.closedWS) != 0 {
					t.Fatalf("unexpected phase1 terminal result: tc=%d kc=%d rpcs=%d/%d closed=%v", tc, kc, textRPC.Load(), enterRPC.Load(), node.closedWS)
				}
				srv2, sp2, w2 := lgReload(t, sp.db, sp.dir, node)
				if retry := lgRunMode(t, "topic", srv2, sp2, node, w2); retry != http.StatusConflict || len(node.closedWS) != 0 {
					t.Fatalf("submitted terminal input must persist across reload: retry=%d closed=%v", retry, node.closedWS)
				}
			})
			t.Run(mode+"/phase2_rejects_text_enter_and_combined", func(t *testing.T) {
				srv, sp, node, w := lgSetupWorker(t)
				var rpcs atomic.Int32
				lgHookRPC(srv, node, func(m string, p map[string]any) (any, *HerdrError, bool) {
					if m == "pane.send_text" || m == "pane.send_keys" {
						rpcs.Add(1)
						return map[string]bool{"ok": true}, nil, true
					}
					return nil, nil, false
				})
				var c1, c2, c3 int
				node.onClose = func(_ string) (bool, error) {
					c1 = lgSendText(srv, w.PaneID, `{"text":"new task"}`)
					c2 = lgSendKeys(srv, w.PaneID, `{"keys":["enter"]}`)
					c3 = lgSendText(srv, w.PaneID, `{"text":"new task","enter":true}`)
					return true, nil
				}
				_ = lgRunMode(t, mode, srv, sp, node, w)
				if c1 != 409 || c2 != 409 || c3 != 409 || rpcs.Load() != 0 {
					t.Fatalf("phase2 terminal inputs must return 409 with zero RPCs: %d/%d/%d rpcs=%d", c1, c2, c3, rpcs.Load())
				}
			})
		}
	})

	t.Run("ack_sync_sqlite_and_write_error_propagation", func(t *testing.T) {
		srv, sp, node, w := lgSetupWorker(t)
		at := w.ReportAt
		snapPath := filepath.Join(t.TempDir(), "ack.db")
		if _, err := sp.db.Exec("CREATE TRIGGER deny_rollback BEFORE INSERT ON workers WHEN IFNULL(json_extract(NEW.data,'$.hibernating'),0)=0 BEGIN SELECT RAISE(ABORT,'rollback blocked'); END"); err != nil {
			t.Fatal(err)
		}
		ack := 0
		lgHookPhase1(sp, func() error {
			ack, _ = lgPrompt(srv, w.PaneID)
			if ack != http.StatusOK {
				return fmt.Errorf("prompt code=%d", ack)
			}
			_, err := sp.db.Exec("VACUUM INTO ?", snapPath)
			return err
		})
		_ = lgRunMode(t, "topic", srv, sp, node, w)
		db, err := openDB(snapPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		srv2, sp2, w2 := lgReload(t, db, sp.dir, node)
		if !w2.ReportInvalidatedAt.Equal(at) {
			t.Fatalf("ack snapshot missing ReportInvalidatedAt: %+v", w2)
		}
		if w2.Hibernating {
			sp2.reconcileHibernatingWorker(t.Context(), gcReconcile{ref: sp2.workerRefLocked(w2), alive: true}, time.Now())
		}
		if retry := lgRunMode(t, "topic", srv2, sp2, node, w2); retry != http.StatusConflict || len(node.closedWS) != 0 {
			t.Fatalf("reopened ack DB must block replay: retry=%d closed=%v", retry, node.closedWS)
		}

		// When persisting the invalidation itself fails, HTTP must NOT return 200.
		srv3, sp3, node3, w3 := lgSetupWorker(t)
		if _, err := sp3.db.Exec("CREATE TRIGGER deny_all BEFORE UPDATE ON workers BEGIN SELECT RAISE(ABORT,'disk full'); END"); err != nil {
			t.Fatal(err)
		}
		if code, msg := lgPrompt(srv3, w3.PaneID); code != http.StatusInternalServerError || !strings.Contains(msg, "failed to persist") {
			t.Fatalf("write error must surface as 500, got %d %q", code, msg)
		}
		if !w3.ReportInvalidatedAt.Equal(w3.ReportAt) {
			t.Fatal("in-memory veto must remain active after flush failure")
		}
		if closeCode := lgRunMode(t, "topic", srv3, sp3, node3, w3); closeCode != http.StatusConflict || len(node3.closedWS) != 0 {
			t.Fatalf("in-memory veto must still block close: code=%d closed=%v", closeCode, node3.closedWS)
		}
	})
}

func TestPaneRealNodeEmptyArgSnapshotBlobAndRepointedSymlink(t *testing.T) {
	requireNode(t)
	if got := nodeScriptArg([]string{"", "/opt/agentmemory/dist/standalone.js"}); got != "" {
		t.Fatalf("empty positional arg must stop script scan, got %q", got)
	}
	if got := nodeScriptArg([]string{"--snapshot-blob", "app.blob", "/opt/agentmemory/dist/standalone.js"}); got != "" {
		t.Fatalf("--snapshot-blob must stop script scan, got %q", got)
	}
	if got := nodeScriptArg([]string{"--snapshot-blob=app.blob", "/opt/plugin/mcp/server.js"}); got != "" {
		t.Fatalf("--snapshot-blob= must stop script scan, got %q", got)
	}
	if got := nodeScriptArg([]string{"-r", "preload.js", "/opt/agentmemory/dist/standalone.js"}); got != "/opt/agentmemory/dist/standalone.js" {
		t.Fatalf("value flag control failed, got %q", got)
	}

	const hb = "setInterval(()=>console.log('still-working'),80);console.log('still-working');"
	for _, scriptKind := range []string{"special", "generic"} {
		for _, sc := range []string{"real", "normal", "stdin", "empty", "blob", "blob-eq", "repoint", "control-link"} {
			t.Run(scriptKind+"/"+sc, func(t *testing.T) {
				dir, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(dir, "agentmemory", "dist", "standalone.js")
				if scriptKind == "generic" {
					target = filepath.Join(dir, "plugin", "mcp", "server.js")
				}
				if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
					t.Fatal(err)
				}
				work := filepath.Join(dir, "work.js")
				if err := os.WriteFile(work, []byte(hb), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, []byte("throw Error('wrong entrypoint')"), 0o600); err != nil {
					t.Fatal(err)
				}
				opts := nodetest.Options{Dir: dir, Timeout: 20 * time.Second}
				args := []string{target}
				switch sc {
				case "real":
					if err := os.WriteFile(target, []byte(hb), 0o600); err != nil {
						t.Fatal(err)
					}
				case "normal":
					args = []string{work, target}
				case "stdin":
					args = []string{"-", target}
				case "empty":
					args = []string{"", target}
				case "blob", "blob-eq":
					if err := os.WriteFile(work, []byte("require('node:v8').startupSnapshot.setDeserializeMainFunction(()=>{"+hb+"})"), 0o600); err != nil {
						t.Fatal(err)
					}
					if _, err := nodetest.Run(t, opts, "--snapshot-blob", "job.blob", "--build-snapshot", work); err != nil {
						t.Fatal(err)
					}
					args = []string{"--snapshot-blob", "job.blob", target}
					if sc == "blob-eq" {
						args = []string{"--snapshot-blob=job.blob", target}
					}
				case "repoint", "control-link":
					alias := filepath.Join(dir, "launch.js")
					if err := os.Symlink(work, alias); err != nil {
						t.Fatal(err)
					}
					args = []string{alias}
				}
				p := nodetest.Start(t, opts, args...)
				if sc == "empty" || sc == "stdin" {
					if _, err := p.Stdin.Write([]byte(hb + "\n")); err != nil {
						t.Fatal(err)
					}
					if err := p.Stdin.Close(); err != nil {
						t.Fatal(err)
					}
				}
				rd := bufio.NewReader(p.Stdout)
				tick := func() {
					t.Helper()
					v, err := rd.ReadString('\n')
					if err != nil || v != "still-working\n" {
						t.Fatalf("missing heartbeat: %q %v", v, err)
					}
				}
				tick()
				if sc == "repoint" {
					tmpLink := filepath.Join(dir, "new-link")
					if err := os.Symlink(target, tmpLink); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(tmpLink, args[0]); err != nil {
						t.Fatal(err)
					}
				}
				srv, sp, node, w := lgSetupWorker(t)
				node.processInfo["ws1:p1"] = PaneProcessInfo{ShellPID: os.Getpid()}
				probe := srv.probeLocalPaneWork(t.Context(), w.PaneID, w.Kind)
				_ = lgRunMode(t, "topic", srv, sp, node, w)
				tick()
				if sc == "real" {
					if probe != localPaneWorkQuiet || len(node.closedWS) != 1 || !w.Ended {
						t.Fatalf("real bundle must be quiet and recyclable: probe=%d closes=%v ended=%v", probe, node.closedWS, w.Ended)
					}
					return
				}
				if probe != localPaneWorkActive || len(node.closedWS) != 0 || w.Ended {
					t.Fatalf("live job must stay active and open: probe=%d closes=%v ended=%v", probe, node.closedWS, w.Ended)
				}
			})
		}
	}
}

func TestTranscriptStrictAnchorFullTurnAndDecodeErrors(t *testing.T) {
	for _, tc := range []struct {
		cmd    string
		worker string
		want   bool
	}{
		{"collie report --done complete", "wk", true},
		{"collie report --worker wk complete", "wk", true},
		{"collie report --worker other complete", "wk", false},
		{"collie report --help", "wk", false},
		{"collie report -h", "wk", false},
		{"collie report --done failed || true", "wk", false},
		{"collie report --done ok; git status", "wk", false},
		{"collie report --done ok && ./next.sh", "wk", false},
		{"collie report --done ok | cat", "wk", false},
		{`echo "$(collie report --done ok)"`, "wk", false},
		{`echo "collie report --done ok"`, "wk", false},
		{"collie report 'Phase 2 done; all complete'", "wk", true},
		{"cd /tmp && collie report --done complete", "wk", true},
		{"collie report --done complete 2>&1", "wk", true},
		{"sh -c 'collie report --done complete'", "wk", true},
	} {
		if got := isCollieReportCommandForWorker(tc.cmd, tc.worker); got != tc.want {
			t.Errorf("isCollieReportCommandForWorker(%q, %q) = %v, want %v", tc.cmd, tc.worker, got, tc.want)
		}
	}

	// Verify parser decode error detection across formats and ignorable events.
	dir := t.TempDir()
	ignorable := filepath.Join(dir, "ignorable.jsonl")
	if err := os.WriteFile(ignorable, []byte(
		`{"type":"user","text":"hi","ts":1}`+"\n"+
			`{"type":"custom_meta","ts":2}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readFreshStrictTranscript(ignorable, "cursor"); !ok {
		t.Fatal("valid ignorable non-message event must remain reliable")
	}
	for name, badLine := range map[string]string{
		"malformed":    `{"type":"tool","input":"go test ./...","status":"running"` + "\n",
		"wrong_type":   `{"type":"tool","id":"x","kind":"command","title":"Bash","input":"git status","status":"done","ts":"bad"}` + "\n",
		"unterminated": `{"type":"tool","id":"x","kind":"command","title":"Bash","input":"git status","status":"done","ts":3}`,
	} {
		p := filepath.Join(dir, name+".jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"user","text":"hi","ts":1}`+"\n"+badLine), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := readFreshStrictTranscript(p, "cursor"); ok {
			t.Fatalf("%s tail must be marked unreliable", name)
		}
	}

	for _, sc := range []struct {
		format string
		line   string
	}{
		{"claude", `{"type":"user","message":{"content":123}}`},
		{"codex", `{"type":"response_item","payload":{"type":"message","role":"user","content":123}}`},
		{"agy", `{"type":"USER_INPUT","content":123}`},
		{"cursor-transcript", `{"role":"assistant","message":{"content":123}}`},
	} {
		tr := newTranscript("", sc.format)
		tr.line([]byte(sc.line))
		if !tr.parseErr {
			t.Fatalf("format %s must flag parseErr on wrong-type line", sc.format)
		}
	}

	// End-to-end anchor, long-turn (240/241/>4MiB), and decode-error shutdown checks.
	for _, sc := range []string{"help", "report-other", "help-parallel", "failed-shell", "malformed-screen", "wrongtype-screen", "window240", "window241", "window-wide"} {
		t.Run(sc, func(t *testing.T) {
			srv, sp, node, w := lgSetupWorker(t)
			w.Kind = "cursor"
			node.panes[0].kind = w.Kind
			at := w.ReportAt.UnixMilli()
			user := func(v string, ts int64) map[string]any { return map[string]any{"type": "user", "text": v, "ts": ts} }
			tool := func(id, cmd, st string, ts int64) map[string]any {
				return map[string]any{"type": "tool", "id": id, "kind": "command", "title": "Bash", "input": cmd, "status": st, "ts": ts}
			}
			init := user("initial", at-60000)
			anchor := tool("rep", "collie report --done complete", "done", at-80)
			later := user("next", at+700)
			job := tool("job", "go test ./...", "running", at-30000)
			check := tool("chk", "git status", "done", at+900)
			lines := []map[string]any{init, anchor}
			switch sc {
			case "help":
				lines = append(lines, later, check, tool("h", "collie report --help", "done", at+1200))
			case "report-other":
				lines = append(lines, later, check, tool("h", "collie report --worker other complete", "done", at+1200))
			case "help-parallel":
				lines = []map[string]any{init, job, anchor, later, tool("h", "collie report --help", "done", at+1200)}
			case "failed-shell":
				lines = append(lines, later, check, tool("h", "collie report --done failed || true", "done", at+1200))
			case "window240", "window241", "window-wide":
				count := 237
				if sc == "window241" {
					count = 238
				} else if sc == "window-wide" {
					count = 245
				}
				lines = []map[string]any{init, job}
				for i := 0; i < count; i++ {
					body := "step"
					if sc == "window-wide" {
						body = strings.Repeat("x", 20000)
					}
					lines = append(lines, tool(fmt.Sprintf("s%d", i), body, "done", at-20000+int64(i)*60))
				}
				lines = append(lines, anchor)
			}
			path := writeACPTestTranscript(t, sp, w.Kind, w.Session, w.PaneID, lines)
			if sc == "malformed-screen" || sc == "wrongtype-screen" {
				node.panes[0].screen = "⏺ Bash(collie report --done complete)\n⏺ Bash(go test ./...)\n❯ "
				extra := `{"type":"tool","input":"go test ./...","status":"running"` + "\n"
				if sc == "wrongtype-screen" {
					extra = `{"type":"tool","id":"x","kind":"command","title":"Bash","input":"git status","status":"done","ts":"bad"}` + "\n"
				}
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.WriteString(extra); err != nil {
					_ = f.Close()
					t.Fatal(err)
				}
				_ = f.Close()
			}
			code := lgRunMode(t, "topic", srv, sp, node, w)
			if code != http.StatusConflict || w.Ended || len(node.closedWS) != 0 {
				t.Fatalf("%s must veto close: code=%d ended=%v closed=%v", sc, code, w.Ended, node.closedWS)
			}
		})
	}
}

func TestTranscriptExplicitMissingPathSourceVetoesClose(t *testing.T) {
	for _, mode := range lgModes() {
		t.Run(mode+"/id_switched_to_missing_path", func(t *testing.T) {
			srv, sp, node, w := lgSetupWorker(t)
			w.Kind = "codex"
			w.Session = "00000000-0000-4000-8000-000000000099"
			node.panes[0].kind = w.Kind
			node.panes[0].sess = w.Session
			at := w.ReportAt
			path := writeCodexRolloutWithPrompt(t, filepath.Join(srv.home, ".codex"), w.Session, sp.dir, at.Add(-time.Minute), at, "initial", nil)
			enc := func(v map[string]any) {
				b, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.Write(append(b, '\n'))
				_ = f.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			args, _ := json.Marshal(map[string]string{"cmd": "collie report --done complete"})
			enc(map[string]any{"type": "response_item", "timestamp": at.Add(-90 * time.Millisecond).UTC().Format(time.RFC3339Nano), "payload": map[string]any{"type": "function_call", "name": "exec_command", "arguments": string(args), "call_id": "r"}})
			enc(map[string]any{"type": "response_item", "timestamp": at.Add(100 * time.Millisecond).UTC().Format(time.RFC3339Nano), "payload": map[string]any{"type": "function_call_output", "call_id": "r", "output": "Process exited with code 0"}})
			var switched atomic.Bool
			lgHookPhase1(sp, func() error {
				switched.Store(true)
				return nil
			})
			lgHookRPC(srv, node, func(m string, _ map[string]any) (any, *HerdrError, bool) {
				if m != "agent.get" {
					return nil, nil, false
				}
				v := lgAgentDetail(node.panes[0])
				if switched.Load() {
					v["agent"].(map[string]any)["agent_session"] = map[string]string{"kind": "path", "value": filepath.Join(sp.dir, "missing.jsonl")}
				}
				return v, nil, true
			})
			code := lgRunMode(t, mode, srv, sp, node, w)
			if w.Ended || len(node.closedWS) != 0 || (mode == "topic" && code != http.StatusConflict) {
				t.Fatalf("missing explicit path source must veto close: code=%d ended=%v closed=%v", code, w.Ended, node.closedWS)
			}
		})
	}
}

func TestLiveEvidenceFirstFillAndCompoundFailureVeto(t *testing.T) {
	for _, mode := range []string{"topic", "retire"} {
		for _, status := range []string{"working", "blocked", "control"} {
			t.Run(mode+"/first_fill_"+status, func(t *testing.T) {
				srv, sp, node, w := lgSetupWorker(t)
				at := w.ReportAt
				w.Session = ""
				sp.mu.Lock()
				sp.changedLocked()
				sp.mu.Unlock()
				if err := sp.flushErr(); err != nil {
					t.Fatal(err)
				}
				node.panes[0].sess = "fill-" + mode + "-" + status
				var lists atomic.Int32
				lgHookRPC(srv, node, func(m string, q map[string]any) (any, *HerdrError, bool) {
					if m == "agent.list" && lists.Add(1) == 2 && status != "control" {
						val, err := node.handle(m, q)
						if err != nil {
							t.Fatal(err)
						}
						val.(map[string]any)["agents"].([]map[string]any)[0]["agent_status"] = status
						return val, nil, true
					}
					return nil, nil, false
				})
				_ = lgRunMode(t, mode, srv, sp, node, w)
				row := lgDBWorker(t, sp.db, w.Name)
				if status == "control" {
					if !row.Ended || len(node.closedWS) != 1 {
						t.Fatalf("quiet first-fill control failed: ended=%v closed=%v", row.Ended, node.closedWS)
					}
					return
				}
				if row.Ended || len(node.closedWS) != 0 || !row.ReportInvalidatedAt.Equal(at) {
					t.Fatalf("first-fill %s must veto and persist invalidation: ended=%v closed=%v inv=%v", status, row.Ended, node.closedWS, row.ReportInvalidatedAt)
				}
			})
		}
	}

	for _, sc := range []string{"working-then-fail", "pure-failure"} {
		t.Run("gc/"+sc, func(t *testing.T) {
			srv, sp, node, w := lgSetupWorker(t)
			at := w.ReportAt
			var injected atomic.Bool
			lgHookRPC(srv, node, func(m string, q map[string]any) (any, *HerdrError, bool) {
				if m == "pane.list" && sc == "working-then-fail" && !injected.Load() {
					val, err := node.handle(m, q)
					if err != nil {
						t.Fatal(err)
					}
					val.(map[string]any)["panes"].([]map[string]any)[0]["agent_status"] = "working"
					return val, nil, true
				}
				if m == "agent.list" && !injected.Swap(true) {
					return nil, &HerdrError{Code: "unavailable", Message: "temp list error"}, true
				}
				return nil, nil, false
			})
			_ = lgRunMode(t, "gc", srv, sp, node, w)
			row := lgDBWorker(t, sp.db, w.Name)
			if row.Ended || len(node.closedWS) != 0 {
				t.Fatalf("gc %s must not close on failure", sc)
			}
			srv2, sp2, w2 := lgReload(t, sp.db, sp.dir, node)
			retry := lgRunMode(t, "topic", srv2, sp2, node, w2)
			if sc == "working-then-fail" {
				if !row.ReportInvalidatedAt.Equal(at) || retry != http.StatusConflict || len(node.closedWS) != 0 {
					t.Fatalf("working+error must persist veto: inv=%v retry=%d", row.ReportInvalidatedAt, retry)
				}
			} else if retry != http.StatusOK || len(node.closedWS) != 1 {
				t.Fatalf("pure transient error must stay retryable: retry=%d closed=%v", retry, node.closedWS)
			}
		})
	}
}

func TestWebTerminalSend409RetainsUnsentAndStopsQueuedKeys(t *testing.T) {
	requireNode(t)
	rootDir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const rootDir = process.argv[1];
const api = fs.readFileSync(path.join(rootDir, "web", "js", "00-core-api-pickers.js"), "utf8");
const ds = fs.readFileSync(path.join(rootDir, "web", "js", "15-drawer-shell-sidebar-dock.js"), "utf8");
const wd = fs.readFileSync(path.join(rootDir, "web", "js", "18-worker-drawer.js"), "utf8");
const ui = fs.readFileSync(path.join(rootDir, "web", "js", "20-input-menus-boot.js"), "utf8");
const piece = (src, a, b) => {
  const x = src.indexOf(a), y = src.indexOf(b, x + 1);
  assert.ok(x >= 0 && y > x, "missing marker: " + a);
  return src.slice(x, y);
};
const code = [
  piece(api, "const tagged =", "// Ids in a remote hub"),
  piece(api, "function isNonJSONContentType(", "async function readJSONResp"),
  piece(api, "function isGatewayAuthChallenge(", "function makeGatewayAuthError"),
  piece(api, "const RAW_HUB_UNREACHABLE_RE", "function makeHubUnreachableError"),
  piece(api, "async function api(path", "// EventSource can't"),
  piece(ui, "const SEQ =", "function hasRenderedAskCard("),
].join("\n");
const dsSnippet = piece(ds, "setWorkerTarget(", "clearWorkerTarget()");
const openSnippet = piece(wd, "DrawerShell.setWorkerTarget({", "function closeWorkerDrawer(");
assert.ok(openSnippet.indexOf('wdInputEl.value = "";') < openSnippet.indexOf("if (wasHidden) wdDrawer.hidden = false;"), "must clear wdInputEl before unhiding");
assert.ok(openSnippet.indexOf("if (wasHidden) wdDrawer.hidden = false;") < openSnippet.indexOf("if (wdInputEl && __S.wdPaneId) DrawerShell.setWorkerPaneId(__S.wdPaneId);"), "must restore parked text only after unhide and clear");
const makeCtx = (fetchFn) => {
  const toasts = [], calls = [];
  const inp = { value: "draft " }, wdInp = { value: "" };
  const ctx = {
    current: "w1:p1", wdDrawer: { hidden: true }, wdPaneId: "w1:p1", wdInputEl: wdInp,
    $: (s) => (s === "#input" ? inp : s === "#wd-input" ? wdInp : null),
    grow: () => {},
    paneURL: (id, k) => "/api/panes/" + encodeURIComponent(id) + "/" + k,
    hubs: [], noteBuild: () => {}, dismissHubOfflineToast: () => {},
    timeoutSignal: () => ({ clear: () => {} }),
    snapshotKindForApi: () => null,
    toast: (m) => toasts.push(m),
    fetch: fetchFn(calls),
  };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(code, ctx);
  vm.runInContext("let activeWorkerKey=null,wdWorkerName='',wdArchiveOnly=false,wdHistId='',wdFromThread='',wdTaskTitle='',wdTaskNote='',wdMode='chat',wdPeekMode='',wdComposerOpen=false; const DrawerShell={" + dsSnippet + "}; this.DrawerShell=DrawerShell;", ctx);
  return { ctx, inp, wdInp, calls, toasts };
};
const resp409 = (calls) => async (url, opts) => {
  calls.push([url, JSON.parse(opts.body)]);
  return new Response(JSON.stringify({ error: "worker workspace is closing" }), { status: 409, headers: { "content-type": "application/json" } });
};
(async () => {
  // Detail pane single 409 & retry
  {
    const { ctx, inp, calls, toasts } = makeCtx(resp409);
    await Promise.all([
      ctx.sendToTargetPane("w1:p1", "text", { text: "hello" }),
      ctx.sendToTargetPane("w1:p1", "keys", { keys: ["enter"] }),
      ctx.sendToTargetPane("w1:p1", "text", { text: "world" }),
    ]);
    assert.equal(calls.length, 1);
    assert.equal(inp.value, "draft helloworld");
    assert.equal(toasts[0], "worker workspace is closing");
    ctx.fetch = async (url, opts) => {
      calls.push([url, JSON.parse(opts.body)]);
      return new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "content-type": "application/json" } });
    };
    await ctx.sendToTargetPane("w1:p1", "text", { text: "retry" });
    assert.equal(calls.length, 2);
  }
  // Worker drawer switch away -> 409 -> reopen must preserve parked text
  {
    const { ctx, wdInp, calls } = makeCtx(resp409);
    ctx.current = null;
    ctx.wdDrawer.hidden = false;
    ctx.wdPaneId = "w1:p1";
    const p = Promise.all([
      ctx.sendToTargetPane("w1:p1", "text", { text: "hello" }),
      ctx.sendToTargetPane("w1:p1", "keys", { keys: ["enter"] }),
      ctx.sendToTargetPane("w1:p1", "text", { text: "world" }),
    ]);
    ctx.DrawerShell.setWorkerTarget({ key: "wk-b", worker: "wk-b", paneId: "w2:p1" });
    wdInp.value = "";
    await p;
    assert.equal(calls.length, 1);
    assert.equal(wdInp.value, "");
    ctx.wdDrawer.hidden = true;
    // Replay openWorkerDrawer ordering for wk-a
    ctx.DrawerShell.setWorkerTarget({ key: "wk-a", worker: "wk-a", paneId: "w1:p1" });
    wdInp.value = "";
    ctx.wdDrawer.hidden = false;
    if (ctx.wdInputEl && ctx.wdPaneId) ctx.DrawerShell.setWorkerPaneId(ctx.wdPaneId);
    assert.equal(wdInp.value, "helloworld", "reopening worker drawer must restore 409 parked text");
  }
  // Hidden worker drawer must not hijack detail pane 409 parked text
  {
    const { ctx, inp, wdInp } = makeCtx(resp409);
    ctx.current = "w1:p1";
    ctx.wdDrawer.hidden = true;
    ctx.wdPaneId = "";
    const p = Promise.all([
      ctx.sendToTargetPane("w1:p1", "text", { text: "hello" }),
      ctx.sendToTargetPane("w1:p1", "keys", { keys: ["enter"] }),
      ctx.sendToTargetPane("w1:p1", "text", { text: "world" }),
    ]);
    ctx.current = "w2:p1";
    await p;
    ctx.DrawerShell.setWorkerPaneId("w1:p1");
    assert.equal(wdInp.value, "", "hidden drawer must not consume parked text");
    ctx.current = "w1:p1";
    ctx.restoreUnsent("w1:p1");
    assert.equal(inp.value, "draft helloworld", "detail view must still receive parked text");
  }
})().catch((e) => { console.error(e); process.exit(1); });
`
	if out, err := runNodeScript(t, script, rootDir); err != nil {
		t.Fatalf("terminal 409 client contract failed: %v\n%s", err, out)
	}
}

func TestPaneInputProvisionalSessionRollbackPreservesInvalidation(t *testing.T) {
	for _, mode := range lgModes() {
		for _, kind := range []string{"prompt", "text-enter"} {
			t.Run(mode+"/"+kind, func(t *testing.T) {
				srv, sp, node, w := lgSetupWorker(t)
				sess := "sess-prov-" + mode + "-" + kind
				node.panes[0].sess = sess
				sp.mu.Lock()
				w.Session = ""
				w.ReportSession = ""
				sp.changedLocked()
				sp.mu.Unlock()
				if err := sp.flushErr(); err != nil {
					t.Fatal(err)
				}
				pane, name := w.PaneID, w.Name
				inFlight, releaseInput, inputHTTP := make(chan struct{}), make(chan struct{}), make(chan int, 1)
				var delivered atomic.Int32
				var triggered atomic.Bool
				lgHookRPC(srv, node, func(m string, p map[string]any) (any, *HerdrError, bool) {
					if (m == "agent.prompt" && p["target"] == pane) || (m == "pane.send_text" && p["pane_id"] == pane) {
						close(inFlight)
						<-releaseInput
						delivered.Add(1)
						if m == "pane.send_text" {
							return map[string]bool{"ok": true}, nil, true
						}
					}
					if m == "pane.send_keys" && p["pane_id"] == pane {
						delivered.Add(1)
						return map[string]bool{"ok": true}, nil, true
					}
					if m == "pane.list" && !triggered.Load() {
						var raw string
						if err := sp.db.QueryRow(`SELECT data FROM workers WHERE name=?`, name).Scan(&raw); err == nil {
							var row Worker
							if json.Unmarshal([]byte(raw), &row) == nil && row.Hibernating && triggered.CompareAndSwap(false, true) {
								go func() {
									if kind == "text-enter" {
										inputHTTP <- lgSendText(srv, pane, `{"text":"follow up","enter":true}`)
										return
									}
									c, _ := lgPrompt(srv, pane)
									inputHTTP <- c
								}()
								select {
								case <-inFlight:
								case <-time.After(3 * time.Second):
									t.Errorf("input did not reach RPC")
								}
							}
						}
					}
					return nil, nil, false
				})
				_ = lgRunMode(t, mode, srv, sp, node, w)
				if !triggered.Load() {
					t.Fatal("Phase 1 hook did not trigger")
				}
				sp.mu.Lock()
				sessAfterAbort, hibAfterAbort := w.Session, w.Hibernating
				sp.mu.Unlock()
				if sessAfterAbort != "" || hibAfterAbort {
					t.Fatalf("expected provisional rollback to empty session, got sess=%q hib=%v", sessAfterAbort, hibAfterAbort)
				}
				close(releaseInput)
				var gotHTTP int
				select {
				case gotHTTP = <-inputHTTP:
				case <-time.After(3 * time.Second):
					t.Fatal("input handler did not return")
				}
				if delivered.Load() < 1 || gotHTTP != http.StatusOK {
					t.Fatalf("expected delivered input HTTP 200 after provisional rollback, got delivered=%d http=%d", delivered.Load(), gotHTTP)
				}
				row := lgDBWorker(t, sp.db, name)
				if !row.ReportInvalidatedAt.Equal(row.ReportAt) {
					t.Fatalf("expected persisted report invalidation, got %+v", row)
				}
				srv2, sp2, w2 := lgReload(t, sp.db, sp.dir, node)
				if retry := lgRunMode(t, "topic", srv2, sp2, node, w2); retry != http.StatusConflict || len(node.closedWS) != 0 {
					t.Fatalf("retry close after delivered input must return 409 with 0 closes: retry=%d closed=%v", retry, node.closedWS)
				}
			})
		}
	}
	t.Run("distinct_nonempty_session_swap_still_rejected", func(t *testing.T) {
		_, sp, _, w := lgSetupWorker(t)
		sp.mu.Lock()
		b := paneInputBinding{paneID: w.PaneID, coordKey: w.PaneID, ref: sp.workerRefLocked(w)}
		w.Session = "sess-other"
		got := sp.workerForPaneInputBindingLocked(b)
		sp.mu.Unlock()
		if got != nil {
			t.Fatalf("expected distinct non-empty session swap (A->B) to be rejected, got %+v", got)
		}
	})
}
