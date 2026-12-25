package collie

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

// Property-based state machine tests for the Worker lifecycle and generation
// guards across super_workers.go, super_worker_runtime.go, worker_gc.go,
// super_watchdog.go, superapi_worker_stop.go, and super_loop.go.

type wlPropPane struct {
	name   string
	paneID string
	wsID   string
	kind   string
	status string
	cwd    string
	sess   string
	screen string
}

type wlPropMockNode struct {
	mu          sync.Mutex
	machineID   string
	panes       []wlPropPane
	closedWS    []string
	nextWS      int
	nextPane    int
	nextSess    int
	onClose     func(wsID string) (dropPane bool, err error)
	onRead      func(paneID string) (override string, hasOverride bool, err error)
	onAgentDone func(name, paneID, wsID string)
}

func (n *wlPropMockNode) conn() *herdrConn {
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

func (n *wlPropMockNode) handle(method string, params map[string]any) (any, error) {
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
	case "workspace.list":
		seen := map[string]bool{}
		wss := make([]map[string]any, 0, len(n.panes))
		for _, p := range n.panes {
			if p.wsID == "" || seen[p.wsID] {
				continue
			}
			seen[p.wsID] = true
			wss = append(wss, map[string]any{
				"workspace_id": p.wsID,
				"label":        p.name,
			})
		}
		return map[string]any{"workspaces": wss}, nil
	case "pane.get":
		pid, _ := params["pane_id"].(string)
		for _, p := range n.panes {
			if p.paneID == pid {
				return map[string]any{
					"pane": map[string]any{
						"pane_id":      p.paneID,
						"workspace_id": p.wsID,
						"agent_status": p.status,
						"cwd":          p.cwd,
					},
				}, nil
			}
		}
		return nil, &HerdrError{Code: "pane_not_found", Message: "pane not found"}
	case "pane.read":
		pid, _ := params["pane_id"].(string)
		cb := n.onRead
		var found bool
		var screen string
		for _, p := range n.panes {
			if p.paneID == pid {
				found = true
				screen = p.screen
				break
			}
		}
		if cb != nil {
			n.mu.Unlock()
			ov, hasOv, err := cb(pid)
			n.mu.Lock()
			if err != nil {
				return nil, err
			}
			if hasOv {
				return map[string]any{"read": map[string]any{"text": ov, "revision": 1}}, nil
			}
		}
		if found {
			return map[string]any{"read": map[string]any{"text": screen, "revision": 1}}, nil
		}
		return nil, &HerdrError{Code: "pane_not_found", Message: "pane not found"}
	case "pane.process_info":
		pid, _ := params["pane_id"].(string)
		for _, p := range n.panes {
			if p.paneID == pid {
				return map[string]any{"process_info": PaneProcessInfo{ShellPID: testIdleShellPID()}}, nil
			}
		}
		return nil, &HerdrError{Code: "pane_not_found", Message: "pane not found"}
	case "workspace.create":
		n.nextWS++
		n.nextPane++
		wsID := fmt.Sprintf("ws-%d", n.nextWS)
		paneID := fmt.Sprintf("%s:p%d", wsID, n.nextPane)
		cwd, _ := params["cwd"].(string)
		label, _ := params["label"].(string)
		n.panes = append(n.panes, wlPropPane{
			name:   label,
			paneID: paneID,
			wsID:   wsID,
			cwd:    cwd,
			status: "idle",
			screen: "❯ \n  ? for shortcuts\n",
		})
		return map[string]any{
			"workspace": map[string]any{"workspace_id": wsID},
			"root_pane": map[string]any{"pane_id": paneID},
		}, nil
	case "agent.start":
		pid, _ := params["pane_id"].(string)
		name, _ := params["name"].(string)
		kind, _ := params["kind"].(string)
		n.nextSess++
		sess := fmt.Sprintf("sess-%s-%d", name, n.nextSess)
		// Preserve resumed session id if passed via --resume <id>.
		if rawArgs, ok := params["args"].([]any); ok {
			for i := 0; i+1 < len(rawArgs); i++ {
				if s, _ := rawArgs[i].(string); s == "--resume" {
					if v, _ := rawArgs[i+1].(string); v != "" {
						sess = v
					}
				}
			}
		}
		var wsID string
		for i := range n.panes {
			if n.panes[i].paneID == pid {
				n.panes[i].name = name
				n.panes[i].kind = kind
				n.panes[i].status = "idle"
				n.panes[i].sess = sess
				n.panes[i].screen = "❯ \n  ? for shortcuts\n"
				wsID = n.panes[i].wsID
				break
			}
		}
		if cb := n.onAgentDone; cb != nil {
			n.mu.Unlock()
			cb(name, pid, wsID)
			n.mu.Lock()
		}
		return map[string]any{"ok": true}, nil
	case "workspace.close":
		wsID, _ := params["workspace_id"].(string)
		cb := n.onClose
		drop := true
		var err error
		if cb != nil {
			n.mu.Unlock()
			drop, err = cb(wsID)
			n.mu.Lock()
		}
		n.closedWS = append(n.closedWS, wsID)
		if drop && err == nil {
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
	case "agent.prompt", "agent.rename", "pane.send_keys", "pane.send_text":
		return map[string]any{"ok": true}, nil
	default:
		return map[string]any{"ok": true}, nil
	}
}

func (n *wlPropMockNode) hasWS(qualifiedWS string) bool {
	local, _ := split(qualifiedWS)
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range n.panes {
		if p.wsID == local || p.wsID == qualifiedWS {
			return true
		}
	}
	return false
}

func (n *wlPropMockNode) setPaneStatus(qualifiedPane, status, screen string) bool {
	local, _ := split(qualifiedPane)
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range n.panes {
		if n.panes[i].paneID == local || n.panes[i].paneID == qualifiedPane {
			n.panes[i].status = status
			if screen != "" {
				n.panes[i].screen = screen
			}
			return true
		}
	}
	return false
}

func (n *wlPropMockNode) dropPane(qualifiedPane string) bool {
	local, _ := split(qualifiedPane)
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range n.panes {
		if n.panes[i].paneID == local || n.panes[i].paneID == qualifiedPane {
			n.panes = append(n.panes[:i], n.panes[i+1:]...)
			return true
		}
	}
	return false
}

func (n *wlPropMockNode) closeCount(qualifiedWS string) int {
	local, _ := split(qualifiedWS)
	n.mu.Lock()
	defer n.mu.Unlock()
	cnt := 0
	for _, w := range n.closedWS {
		if w == local || w == qualifiedWS {
			cnt++
		}
	}
	return cnt
}

type wlPropClock struct {
	mu  sync.Mutex
	cur time.Time
}

func newWLPropClock() *wlPropClock {
	// Start slightly ahead of real time.Now() because SpawnWithTopic stamps
	// Worker.CreatedAt with time.Now().
	return &wlPropClock{cur: time.Now().Add(2 * time.Minute)}
}

func (c *wlPropClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *wlPropClock) advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Ensure simulated clock never lags real wall clock.
	if floor := time.Now().Add(time.Second); c.cur.Before(floor) {
		c.cur = floor
	}
	c.cur = c.cur.Add(d)
	return c.cur
}

func newWLPropEnv(t *testing.T) (*Server, *Super, *wlPropMockNode, *wlPropMockNode, *wlPropClock, string) {
	t.Helper()
	resetHistoryForTest(t)
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st := defaultState(dir)
	st.Settings.WorkerIdleGCMinutes = 30
	st.Settings.WorkerMaxLivePerMachine = 4
	st.Settings.StallMinutes = 10
	disableRoutinesForTest(&st.Settings)

	localNode := &wlPropMockNode{
		panes: []wlPropPane{
			{
				name:   routerName,
				paneID: "ws-router:p1",
				wsID:   "ws-router",
				kind:   "claude",
				status: "idle",
				cwd:    dir,
				sess:   "router-sess-1",
				screen: "❯ \n  ? for shortcuts\n",
			},
		},
	}
	remoteNode := &wlPropMockNode{machineID: "box"}

	h := &Herdr{
		local:      &Machine{ID: "", Name: "hub", Home: dir, Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}, conn: localNode.conn()},
		remote:     map[string]*Machine{"box": {ID: "box", Name: "box", Home: dir, Local: false, Online: true, Agents: []string{"claude", "codex", "agy"}, conn: remoteNode.conn()}},
		names:      map[string]string{},
		named:      map[string]string{},
		runs:       map[string][2]string{},
		asks:       map[string]askCheck{},
		lastListOK: map[string]bool{"": true, "box": true},
	}
	srv := &Server{
		herdr: h,
		token: "test-tok",
		home:  dir,
		web:   fstest.MapFS{},
		auths: newAuth(db, "test-tok"),
	}
	clk := newWLPropClock()
	sp := &Super{
		s:     srv,
		db:    db,
		dir:   dir,
		bin:   "collie",
		st:    st,
		subs:  map[chan struct{}]bool{},
		nowFn: clk.now,
		workerRuntime: workerRuntime{
			lastScreen:               map[string]screenMark{},
			transcripts:              map[string]*transcript{},
			noAgent:                  map[string]time.Time{},
			workerStartupSoftTimeout: 20 * time.Second,
			workerStartupHardTimeout: 60 * time.Second,
			authWallConfirmDelay:     -1,
			workerFlushGrace:         -1,
			workerAckEmptyGrace:      -1,
			gc: workerGCState{
				startedAt:        clk.now().Add(-10 * time.Minute),
				gracePeriod:      -1,
				activityCooldown: -1,
				interval:         -1,
				recentCloseTTL:   5 * time.Second,
			},
		},
		deliveryQueue: deliveryQueue{
			sayDedup:               map[string]sayReceipt{},
			routerDebounceDisabled: true,
		},
	}
	srv.sup = sp

	stopDrainTimingsMu.Lock()
	stopDrainTimingsOverride[sp] = stopDrainTimings{
		freshWindow: 90 * time.Second,
		maxWait:     15 * time.Millisecond,
		poll:        2 * time.Millisecond,
		idleSettle:  3 * time.Millisecond,
		escSettle:   0,
	}
	stopDrainTimingsMu.Unlock()
	t.Cleanup(func() {
		stopDrainTimingsMu.Lock()
		delete(stopDrainTimingsOverride, sp)
		stopDrainTimingsMu.Unlock()
	})
	return srv, sp, localNode, remoteNode, clk, dir
}

// wlPropGenRecord shadows one Worker generation (*Worker pointer + immutable
// CreatedAt) so invariants can detect cross-generation corruption or illegal
// terminal-state regressions across arbitrary operation sequences.
type wlPropGenRecord struct {
	name             string
	genID            int
	ptr              *Worker
	createdAt        time.Time
	everStopped      bool
	stoppedEndedAt   time.Time
	everFailed       bool
	everHibernated   bool
	everReplaced     bool
	paneAtActive     string
	wsAtActive       string
	lastKnownSession string
}

func wlPropAssertInvariants(
	t *testing.T,
	seed int64,
	step int,
	opDesc string,
	sp *Super,
	remoteNode *wlPropMockNode,
	gens []*wlPropGenRecord,
	activeByName map[string]*wlPropGenRecord,
) {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()

	// 1. GC closing maps must never leak entries after synchronous sweeps.
	if len(sp.gc.closing) != 0 {
		t.Fatalf("seed=%d step=%d (%s): orphan sp.gc.closing entries: %+v", seed, step, opDesc, sp.gc.closing)
	}
	if len(sp.gc.closingPane) != 0 {
		t.Fatalf("seed=%d step=%d (%s): orphan sp.gc.closingPane entries: %+v", seed, step, opDesc, sp.gc.closingPane)
	}

	// 2. Check every historical and current generation for terminal irreversibility
	//    and cross-generation isolation.
	for _, rec := range gens {
		w := rec.ptr
		if !w.CreatedAt.Equal(rec.createdAt) {
			t.Fatalf("seed=%d step=%d (%s): generation %s#%d CreatedAt mutated (%v -> %v)",
				seed, step, opDesc, rec.name, rec.genID, rec.createdAt, w.CreatedAt)
		}
		// Terminal Stopped irreversibility: once stopped (without rollback), it
		// must NEVER flip back to unstopped/unended or mutate away from "gone".
		if rec.everStopped {
			if !w.Stopped || !w.Ended || w.Status != "gone" || w.Hibernating {
				t.Fatalf("seed=%d step=%d (%s): terminal Stopped generation %s#%d illegally regressed: stopped=%v ended=%v status=%q hib=%v",
					seed, step, opDesc, rec.name, rec.genID, w.Stopped, w.Ended, w.Status, w.Hibernating)
			}
			if !rec.stoppedEndedAt.IsZero() && !w.EndedAt.Equal(rec.stoppedEndedAt) {
				t.Fatalf("seed=%d step=%d (%s): terminal Stopped generation %s#%d EndedAt changed (%v -> %v)",
					seed, step, opDesc, rec.name, rec.genID, rec.stoppedEndedAt, w.EndedAt)
			}
		}
		// Terminal Failed irreversibility: a failed generation must NEVER jump
		// back to Ended=false.
		if rec.everFailed {
			if !w.Ended {
				t.Fatalf("seed=%d step=%d (%s): terminal Failed generation %s#%d illegally jumped back to Ended=false (status=%q)",
					seed, step, opDesc, rec.name, rec.genID, w.Status)
			}
		}
		// Terminal Hibernated irreversibility: once finalized as hibernated
		// (Ended=true, PaneID=""), it must NEVER resurrect in-place (a resume
		// always creates a brand-new *Worker generation).
		if rec.everHibernated {
			if !w.Ended || w.Hibernating || w.PaneID != "" || w.WorkspaceID != "" {
				t.Fatalf("seed=%d step=%d (%s): terminal Hibernated generation %s#%d regressed: ended=%v hib=%v pane=%q ws=%q",
					seed, step, opDesc, rec.name, rec.genID, w.Ended, w.Hibernating, w.PaneID, w.WorkspaceID)
			}
		}
		// Replaced generation must NEVER reclaim the slot in sp.st.Workers.
		if rec.everReplaced {
			if sp.st.Workers[rec.name] == w {
				t.Fatalf("seed=%d step=%d (%s): superseded generation %s#%d reclaimed sp.st.Workers[%q]",
					seed, step, opDesc, rec.name, rec.genID, rec.name)
			}
		}
	}

	// 3. Check current map slot invariants and orphan residue checks.
	for name, rec := range activeByName {
		cur := sp.st.Workers[name]
		if cur != rec.ptr {
			t.Fatalf("seed=%d step=%d (%s): active slot %q pointer mismatch (want gen #%d)", seed, step, opDesc, name, rec.genID)
		}
		if errs := sp.checkWorkerStatusInvariantsLocked(cur); len(errs) > 0 {
			t.Fatalf("seed=%d step=%d (%s): %s#%d violated FSM invariants: %v", seed, step, opDesc, name, rec.genID, errs)
		}
		if cur.Stopped {
			// A completed stop must leave no pane/ws pointers, no thread
			// subscriptions, no queued single-target triggers, no spawn handle,
			// and no live retry timer.
			if cur.PaneID != "" || cur.WorkspaceID != "" {
				t.Fatalf("seed=%d step=%d (%s): stopped worker %s retains pane=%q ws=%q",
					seed, step, opDesc, name, cur.PaneID, cur.WorkspaceID)
			}
			for tid, th := range sp.st.Threads {
				if th != nil && slices.Contains(th.Subscribers, name) {
					t.Fatalf("seed=%d step=%d (%s): stopped worker %s still subscribed to thread %s",
						seed, step, opDesc, name, tid)
				}
			}
			for _, tr := range sp.st.Triggers {
				if tr != nil && tr.Status == "queued" && slices.Contains(tr.Targets, name) {
					t.Fatalf("seed=%d step=%d (%s): stopped worker %s still targeted by queued trigger %s",
						seed, step, opDesc, name, tr.ID)
				}
			}
			if _, spawning := sp.workerSpawnCancels[name]; spawning {
				t.Fatalf("seed=%d step=%d (%s): stopped worker %s still has active spawn cancel handle", seed, step, opDesc, name)
			}
			if sp.workerRetryTimers[name] != nil {
				t.Fatalf("seed=%d step=%d (%s): stopped worker %s still has active retry timer", seed, step, opDesc, name)
			}
		} else if cur.Ended && !cur.Hibernating && cur.PaneID == "" {
			// Hibernated (or cleaned-up startup-failed) worker: no thread
			// subscription and no live retry timer or spawn handle.
			if cur.WorkspaceID != "" {
				t.Fatalf("seed=%d step=%d (%s): ended/hibernated worker %s has empty PaneID but orphan WorkspaceID=%q",
					seed, step, opDesc, name, cur.WorkspaceID)
			}
			if cur.Status != "failed" {
				for tid, th := range sp.st.Threads {
					if th != nil && slices.Contains(th.Subscribers, name) {
						t.Fatalf("seed=%d step=%d (%s): hibernated worker %s still subscribed to thread %s",
							seed, step, opDesc, name, tid)
					}
				}
			}
			if _, spawning := sp.workerSpawnCancels[name]; spawning {
				t.Fatalf("seed=%d step=%d (%s): ended worker %s still has spawn cancel handle", seed, step, opDesc, name)
			}
			if sp.workerRetryTimers[name] != nil {
				t.Fatalf("seed=%d step=%d (%s): ended worker %s still has retry timer", seed, step, opDesc, name)
			}
		} else if !cur.Ended && !cur.Stopped && cur.WorkspaceID != "" && cur.Status != "starting" {
			// An active running generation whose workspace we didn't drop must
			// still match its generation guard.
			if _, ok := sp.workerMatchesGenerationLocked(name, rec.ptr, rec.createdAt); !ok {
				t.Fatalf("seed=%d step=%d (%s): active worker %s#%d failed workerMatchesGenerationLocked",
					seed, step, opDesc, name, rec.genID)
			}
			if rec.wsAtActive != "" && cur.WorkspaceID != rec.wsAtActive {
				t.Fatalf("seed=%d step=%d (%s): active worker %s#%d workspace changed unexpectedly (%q -> %q)",
					seed, step, opDesc, name, rec.genID, rec.wsAtActive, cur.WorkspaceID)
			}
		}
		_ = remoteNode
	}
}

// TestWorkerLifecyclePropertyStateMachine exercises the real worker lifecycle
// state machine across multiple deterministic random seeds, interleaving
// Spawn / Report / Stop (incl. close-failure rollback) / Hibernate / GC /
// Watchdog / Respawn and verifying generation safety, terminal-state
// irreversibility, and freedom from orphan state residue after every step.
func TestWorkerLifecyclePropertyStateMachine(t *testing.T) {
	seeds := []int64{101, 202, 303, 404, 505, 606, 707, 808}
	workerPool := []string{"alpha", "beta", "gamma"}

	for _, seed := range seeds {
		seed := seed
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			srv, sp, _, remoteNode, clk, dir := newWLPropEnv(t)
			rng := rand.New(rand.NewSource(seed))
			ctx := context.Background()

			var gens []*wlPropGenRecord
			activeByName := map[string]*wlPropGenRecord{}
			genSeq := 0

			spawnOrRespawn := func(name string, preferResume bool) string {
				var resumeSess string
				var prevRec *wlPropGenRecord
				if rec, ok := activeByName[name]; ok {
					prevRec = rec
					sp.mu.Lock()
					ended := rec.ptr.Ended
					hib := rec.ptr.Hibernating
					sp.mu.Unlock()
					if !ended || hib {
						// Active or mid-hibernation worker: Spawn MUST reject!
						if _, _, err := sp.SpawnWithTopic("claude", dir, "dup spawn", mainThread, name, "", routerName, "box", "", "", true, "", "", ""); err == nil {
							t.Fatalf("seed=%d: Spawn accepted duplicate active worker %q", seed, name)
						}
						if hib {
							if _, err := sp.resumeFrom(name); err == nil {
								t.Fatalf("seed=%d: resumeFrom accepted hibernating worker %q", seed, name)
							}
						}
						return "spawn-reject-active:" + name
					}
					if preferResume {
						if rf, err := sp.resumeFrom(name); err == nil && rf != nil {
							resumeSess = rf.Session
						}
					}
				}
				countBriefs := func() int {
					sp.mu.Lock()
					defer sp.mu.Unlock()
					n := 0
					for _, tr := range sp.st.Triggers {
						if tr != nil && tr.Source == "system" && tr.From == routerName && tr.Ref == name {
							n++
						}
					}
					return n
				}
				preBriefs := countBriefs()
				w, started, err := sp.SpawnWithTopic("claude", dir, fmt.Sprintf("task-%d", rng.Intn(1000)), mainThread, name, "lbl-"+name, routerName, "box", "", "", rng.Intn(2) == 0, resumeSess, "", "topic-"+name)
				if err != nil {
					t.Fatalf("seed=%d: SpawnWithTopic(%s, resume=%q) unexpected error: %v", seed, name, resumeSess, err)
				}
				select {
				case serr := <-started:
					if serr != nil {
						t.Fatalf("seed=%d: SpawnWithTopic(%s) async start error: %v", seed, name, serr)
					}
				case <-time.After(3 * time.Second):
					t.Fatalf("seed=%d: SpawnWithTopic(%s) timed out", seed, name)
				}
				// Brief must be queued atomically before <-started returns.
				if countBriefs() <= preBriefs {
					t.Fatalf("seed=%d: SpawnWithTopic(%s) returned started without queuing initial brief", seed, name)
				}
				// Ensure clock stays >= new generation's CreatedAt.
				clk.advance(time.Second)

				if prevRec != nil {
					prevRec.everReplaced = true
				}
				genSeq++
				sp.mu.Lock()
				pane := w.PaneID
				ws := w.WorkspaceID
				sess := w.Session
				if sess == "" {
					// Pull session assigned by mock node on next snapshot or directly.
					remoteNode.mu.Lock()
					for _, p := range remoteNode.panes {
						if "box:"+p.paneID == pane || p.paneID == pane {
							sess = p.sess
							break
						}
					}
					remoteNode.mu.Unlock()
					if sess != "" {
						w.Session = sess
					}
				}
				sp.mu.Unlock()
				rec := &wlPropGenRecord{
					name:             name,
					genID:            genSeq,
					ptr:              w,
					createdAt:        w.CreatedAt,
					paneAtActive:     pane,
					wsAtActive:       ws,
					lastKnownSession: sess,
				}
				gens = append(gens, rec)
				activeByName[name] = rec
				if resumeSess != "" {
					return fmt.Sprintf("respawn-resume:%s#%d", name, genSeq)
				}
				return fmt.Sprintf("spawn:%s#%d", name, genSeq)
			}

			// Seed initial workers so early steps have rich state.
			for _, nm := range workerPool[:2] {
				op := spawnOrRespawn(nm, false)
				wlPropAssertInvariants(t, seed, 0, op, sp, remoteNode, gens, activeByName)
			}

			for step := 1; step <= 85; step++ {
				name := workerPool[rng.Intn(len(workerPool))]
				opChoice := rng.Intn(100)
				var opDesc string

				switch {
				case opChoice < 18: // Spawn or Respawn
					opDesc = spawnOrRespawn(name, rng.Intn(2) == 0)

				case opChoice < 34: // Herdr status transition + Tick reconciliation
					rec := activeByName[name]
					if rec != nil {
						sp.mu.Lock()
						pane := rec.ptr.PaneID
						sp.mu.Unlock()
						if pane != "" {
							statuses := []struct {
								st  string
								scr string
							}{
								{"working", "⠋ Working on step… (5s · esc to interrupt)\n"},
								{"idle", "❯ \n  ? for shortcuts\n"},
								{"done", "✻ Worked for 4s\n❯ \n  ? for shortcuts\n"},
								{"blocked", "Do you want to proceed?\n❯ 1. Yes\n  2. No\nEnter to confirm · Esc to cancel\n"},
							}
							pick := statuses[rng.Intn(len(statuses))]
							remoteNode.setPaneStatus(pane, pick.st, pick.scr)
						}
					}
					clk.advance(time.Duration(3+rng.Intn(15)) * time.Second)
					sp.tick(ctx)
					// Check if any worker became failed or gone during tick.
					sp.mu.Lock()
					for _, rec := range activeByName {
						if rec.ptr.Ended && rec.ptr.Status == "failed" {
							rec.everFailed = true
						}
					}
					sp.mu.Unlock()
					opDesc = "herdr-transition+tick:" + name

				case opChoice < 48: // Report
					if rec := activeByName[name]; rec != nil {
						if err := sp.Report(name, fmt.Sprintf("progress step=%d", step)); err != nil {
							t.Fatalf("seed=%d step=%d: Report(%s) failed: %v", seed, step, name, err)
						}
						opDesc = "report:" + name
					} else {
						if err := sp.Report(name, "unknown"); err == nil {
							t.Fatalf("seed=%d step=%d: Report(%s) succeeded for unknown worker", seed, step, name)
						}
						opDesc = "report-unknown:" + name
					}

				case opChoice < 64: // Stop (including occasional workspace.close failure rollback)
					rec := activeByName[name]
					if rec == nil {
						code, _ := srv.stopWorker(ctx, name, true)
						if code != 404 {
							t.Fatalf("seed=%d step=%d: stopWorker unknown %s returned %d, want 404", seed, step, name, code)
						}
						opDesc = "stop-unknown:" + name
					} else {
						failClose := rng.Intn(5) == 0
						sp.mu.Lock()
						wasStopped := rec.ptr.Stopped
						wasEnded := rec.ptr.Ended
						wasStatus := rec.ptr.Status
						hasWS := rec.ptr.WorkspaceID != ""
						sp.mu.Unlock()
						if failClose && hasWS && !wasStopped && !wasEnded {
							remoteNode.mu.Lock()
							remoteNode.onClose = func(wsID string) (bool, error) {
								return false, &HerdrError{Code: "busy", Message: "simulated close failure"}
							}
							remoteNode.mu.Unlock()
						}
						code, _ := srv.stopWorker(ctx, name, rng.Intn(2) == 0)
						remoteNode.mu.Lock()
						remoteNode.onClose = nil
						remoteNode.mu.Unlock()
						if failClose && hasWS && !wasStopped && !wasEnded {
							if code == 200 {
								t.Fatalf("seed=%d step=%d: stopWorker(%s) returned 200 despite workspace.close failure", seed, step, name)
							}
							// Verify rollback restored pre-stop non-stopped state.
							sp.mu.Lock()
							if rec.ptr.Stopped != wasStopped || rec.ptr.Ended != wasEnded || rec.ptr.Status != wasStatus {
								t.Fatalf("seed=%d step=%d: stopWorker(%s) failed rollback: got stopped=%v ended=%v status=%q, want %v/%v/%q",
									seed, step, name, rec.ptr.Stopped, rec.ptr.Ended, rec.ptr.Status, wasStopped, wasEnded, wasStatus)
							}
							sp.mu.Unlock()
							opDesc = "stop-rollback:" + name
						} else {
							if code != 200 {
								t.Fatalf("seed=%d step=%d: stopWorker(%s) returned %d, want 200", seed, step, name, code)
							}
							sp.mu.Lock()
							rec.everStopped = true
							if rec.stoppedEndedAt.IsZero() {
								rec.stoppedEndedAt = rec.ptr.EndedAt
							}
							sp.mu.Unlock()
							opDesc = "stop:" + name
						}
					}

				case opChoice < 80: // Hibernate / GC sweep (normal or emergency)
					// Advance clock far enough to trigger idle GC on idle workers.
					clk.advance(time.Duration(35+rng.Intn(30)) * time.Minute)
					live, answered, ok := sp.liveAgentsWithStatus(ctx)
					if !ok {
						t.Fatalf("seed=%d step=%d: liveAgentsWithStatus failed", seed, step)
					}
					if rng.Intn(2) == 0 {
						sp.runWorkerGCSweep(ctx, live, answered, clk.now())
						opDesc = "gc-sweep"
					} else {
						sp.runEmergencyWorkerGCSweep(ctx, live, answered, "box", 2*time.Minute, "memory pressure", clk.now())
						opDesc = "gc-emergency-sweep"
					}
					sp.mu.Lock()
					for _, rec := range activeByName {
						if rec.ptr.Ended && !rec.ptr.Stopped && rec.ptr.PaneID == "" && !rec.ptr.Hibernating && rec.ptr.Status != "failed" {
							rec.everHibernated = true
						}
					}
					sp.mu.Unlock()

				case opChoice < 92: // Watchdog + stale-generation probe
					clk.advance(time.Duration(2+rng.Intn(12)) * time.Minute)
					live, _, ok := sp.liveAgentsWithStatus(ctx)
					if !ok {
						t.Fatalf("seed=%d step=%d: liveAgentsWithStatus failed", seed, step)
					}
					sp.watchdogAt(ctx, live, true, false, clk.now())
					// Also try stale-generation finalize/abort on an old replaced generation:
					// must be a strict no-op and never affect the live generation.
					for _, old := range gens {
						if old.everReplaced {
							ref := sp.testWorkerObservation(old.ptr).workerRef
							if finalized := sp.finalizeHibernatedWorker(ref, "stale-gc", false, clk.now()); finalized {
								t.Fatalf("seed=%d step=%d: stale finalizeHibernatedWorker succeeded for replaced gen %s#%d",
									seed, step, old.name, old.genID)
							}
							sp.abortWorkerHibernation(ref, true, clk.now())
							sp.reconcileHibernatingWorker(ctx, gcReconcile{ref: ref, alive: false}, clk.now())
							sp.failStartingWorker(ref, "stale startup timeout", "", true, clk.now())
							break
						}
					}
					opDesc = "watchdog+stale-gen-probes"

				default: // Pane disappear + 3 ticks (gone) or reconcile stopped cleanup
					rec := activeByName[name]
					if rec != nil {
						sp.mu.Lock()
						pane := rec.ptr.PaneID
						active := !rec.ptr.Ended && !rec.ptr.Stopped
						sp.mu.Unlock()
						if active && pane != "" {
							remoteNode.dropPane(pane)
							for k := 0; k < workerMissThreshold; k++ {
								clk.advance(workerStartGrace + 5*time.Second)
								sp.tick(ctx)
							}
							opDesc = "pane-drop+gone:" + name
						} else {
							clk.advance(10 * time.Second)
							sp.tick(ctx)
							// Verify tick cleaned all stopped runtime side-tables.
							sp.mu.Lock()
							if rec.ptr.Stopped {
								for mapName, present := range map[string]bool{
									"noAgent":               !sp.noAgent[name].IsZero(),
									"workerBgCheckAt":       !sp.workerBgCheckAt[name].IsZero(),
									"workerReadyAt":         !sp.workerReadyAt[name].IsZero(),
									"workerSeenLive":        sp.workerSeenLive[name],
									"workerMissed":          sp.workerMissed[name] != 0,
									"workerWatchdog":        sp.workerWatchdog[name] != (workerWatchdogState{}),
									"workerStartupWarned":   !sp.workerStartupWarned[name].IsZero(),
									"lastScreen":            sp.lastScreen[name] != (screenMark{}),
									"workerReportState":     sp.workerReportState[name] != (workerReportTrack{}),
									"workerStaleWorking":    sp.workerStaleWorking[name] != (workerStaleWorkingMark{}),
									"workerBlockedAt":       !sp.workerBlockedAt[name].IsZero(),
									"workerBlockedSurfaced": sp.workerBlockedSurfaced[name],
								} {
									if present {
										sp.mu.Unlock()
										t.Fatalf("seed=%d step=%d: stopped worker %s still has orphan entry in %s after tick",
											seed, step, name, mapName)
									}
								}
							}
							sp.mu.Unlock()
							opDesc = "tick-cleanup-verify:" + name
						}
					} else {
						clk.advance(5 * time.Second)
						sp.tick(ctx)
						opDesc = "tick-idle"
					}
				}

				wlPropAssertInvariants(t, seed, step, opDesc, sp, remoteNode, gens, activeByName)
			}
		})
	}
}

// TestWorkerLifecyclePropertyCrossGenConcurrentRace validates under -race that
// concurrent GC hibernation, Stop, Respawn, Tick, and Report on the same
// worker name NEVER cross-generation kill or corrupt the newer generation.
func TestWorkerLifecyclePropertyCrossGenConcurrentRace(t *testing.T) {
	t.Run("hibernate_paused_in_close_vs_stop_and_same_name_respawn", func(t *testing.T) {
		for _, seed := range []int64{11, 22, 33, 44} {
			srv, sp, _, remoteNode, clk, dir := newWLPropEnv(t)
			ctx := context.Background()

			// Spawn Generation 1.
			w1, st1, err := sp.SpawnWithTopic("claude", dir, fmt.Sprintf("gen1-%d", seed), mainThread, "worker-x", "", routerName, "box", "", "", true, "", "", "")
			if err != nil {
				t.Fatalf("seed=%d spawn G1: %v", seed, err)
			}
			if err := <-st1; err != nil {
				t.Fatalf("seed=%d start G1: %v", seed, err)
			}
			clk.advance(5 * time.Second)
			sp.tick(ctx) // learn session + mark idle + deliver initial brief

			sp.mu.Lock()
			g1WS := w1.WorkspaceID
			g1Pane := w1.PaneID
			g1Created := w1.CreatedAt
			if w1.Session == "" {
				w1.Session = "sess-g1"
			}
			idleAt := clk.now()
			w1.IdleSince = &idleAt
			w1.Status = "idle"
			sp.mu.Unlock()
			// Advance simulated clock past WorkerIdleGCMinutes (30m) so
			// workerIdleLocked exceeds idleLimit relative to CreatedAt & activity.
			clk.advance(45 * time.Minute)

			// Pause hibernateWorker inside workspace.close (after Phase 1 set Hibernating=true).
			closeEntered := make(chan struct{}, 1)
			closeRelease := make(chan struct{})
			var closeHits atomic.Int32
			remoteNode.mu.Lock()
			remoteNode.onClose = func(wsID string) (bool, error) {
				localG1, _ := split(g1WS)
				if wsID == localG1 && closeHits.Add(1) == 1 {
					closeEntered <- struct{}{}
					<-closeRelease
				}
				return true, nil
			}
			remoteNode.mu.Unlock()

			gcDone := make(chan int, 1)
			go func() {
				live, answered, _ := sp.liveAgentsWithStatus(ctx)
				gcDone <- sp.runWorkerGCSweep(ctx, live, answered, clk.now())
			}()

			select {
			case <-closeEntered:
			case <-time.After(3 * time.Second):
				t.Fatalf("seed=%d: hibernateWorker never entered workspace.close", seed)
			}

			// While G1's GC close is in-flight, force-stop G1 and respawn G2 with the EXACT same name!
			code, _ := srv.stopWorker(ctx, "worker-x", true)
			if code != 200 {
				t.Fatalf("seed=%d: stopWorker G1 returned %d", seed, code)
			}
			w2, st2, err := sp.SpawnWithTopic("claude", dir, fmt.Sprintf("gen2-%d", seed), mainThread, "worker-x", "", routerName, "box", "", "", true, "", "", "")
			if err != nil {
				t.Fatalf("seed=%d: respawn G2: %v", seed, err)
			}
			if err := <-st2; err != nil {
				t.Fatalf("seed=%d: start G2: %v", seed, err)
			}

			// Release G1's paused workspace.close so finalizeHibernatedWorker runs concurrently.
			close(closeRelease)
			select {
			case closedCount := <-gcDone:
				if closedCount != 0 {
					t.Fatalf("seed=%d: stale G1 hibernateWorker reported closed=%d after G2 respawn, want 0", seed, closedCount)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("seed=%d: gcDone timed out", seed)
			}

			// Verify G2 is completely intact and its workspace was NEVER closed.
			sp.mu.Lock()
			cur := sp.st.Workers["worker-x"]
			g2WS := w2.WorkspaceID
			g2Pane := w2.PaneID
			g2Ended := w2.Ended
			g2Stopped := w2.Stopped
			g2Hib := w2.Hibernating
			closingLeft := len(sp.gc.closing) + len(sp.gc.closingPane)
			sp.mu.Unlock()

			if cur != w2 {
				t.Fatalf("seed=%d: sp.st.Workers[worker-x] != G2", seed)
			}
			if g2Ended || g2Stopped || g2Hib {
				t.Fatalf("seed=%d: cross-gen kill! G2 corrupted: ended=%v stopped=%v hib=%v", seed, g2Ended, g2Stopped, g2Hib)
			}
			if g2WS == "" || g2WS == g1WS || g2Pane == g1Pane {
				t.Fatalf("seed=%d: G2 pane/ws invalid: pane=%q ws=%q (g1=%q/%q)", seed, g2Pane, g2WS, g1Pane, g1WS)
			}
			if !remoteNode.hasWS(g2WS) || remoteNode.closeCount(g2WS) != 0 {
				t.Fatalf("seed=%d: G2 workspace %q was erroneously closed by G1 GC!", seed, g2WS)
			}
			if closingLeft != 0 {
				t.Fatalf("seed=%d: orphan gc.closing/closingPane entries left behind: %d", seed, closingLeft)
			}
			if !w1.Stopped || !w1.Ended || !w1.CreatedAt.Equal(g1Created) {
				t.Fatalf("seed=%d: G1 terminal state corrupted: stopped=%v ended=%v", seed, w1.Stopped, w1.Ended)
			}
		}
	})

	t.Run("stop_paused_in_close_vs_same_name_respawn", func(t *testing.T) {
		for _, seed := range []int64{55, 66, 77} {
			srv, sp, _, remoteNode, _, dir := newWLPropEnv(t)
			ctx := context.Background()

			w1, st1, err := sp.SpawnWithTopic("claude", dir, fmt.Sprintf("stop-g1-%d", seed), mainThread, "worker-y", "", routerName, "box", "", "", true, "", "", "")
			if err != nil {
				t.Fatalf("seed=%d spawn G1: %v", seed, err)
			}
			if err := <-st1; err != nil {
				t.Fatalf("seed=%d start G1: %v", seed, err)
			}
			sp.mu.Lock()
			g1WS := w1.WorkspaceID
			sp.mu.Unlock()

			closeEntered := make(chan struct{}, 1)
			closeRelease := make(chan struct{})
			var hit atomic.Int32
			remoteNode.mu.Lock()
			remoteNode.onClose = func(wsID string) (bool, error) {
				localG1, _ := split(g1WS)
				if wsID == localG1 && hit.Add(1) == 1 {
					closeEntered <- struct{}{}
					<-closeRelease
				}
				return true, nil
			}
			remoteNode.mu.Unlock()

			type stopRes struct {
				code int
				body map[string]any
			}
			stopDone := make(chan stopRes, 1)
			go func() {
				c, b := srv.stopWorker(ctx, "worker-y", true)
				stopDone <- stopRes{c, b}
			}()

			select {
			case <-closeEntered:
			case <-time.After(3 * time.Second):
				t.Fatalf("seed=%d: stopWorker G1 never reached workspace.close", seed)
			}

			// Because stopWorker already marked G1 Ended=true before RPC, a fast
			// same-name respawn can succeed immediately!
			w2, st2, err := sp.SpawnWithTopic("claude", dir, fmt.Sprintf("stop-g2-%d", seed), mainThread, "worker-y", "", routerName, "box", "", "", true, "", "", "")
			if err != nil {
				t.Fatalf("seed=%d: respawn G2 while G1 stop in-flight failed: %v", seed, err)
			}
			if err := <-st2; err != nil {
				t.Fatalf("seed=%d: start G2 failed: %v", seed, err)
			}

			close(closeRelease)
			res := <-stopDone
			if res.code != 200 {
				t.Fatalf("seed=%d: G1 stopWorker returned %d (%v)", seed, res.code, res.body)
			}
			if sup, _ := res.body["superseded"].(bool); !sup {
				t.Fatalf("seed=%d: G1 stopWorker should report superseded=true, got %+v", seed, res.body)
			}

			sp.mu.Lock()
			cur := sp.st.Workers["worker-y"]
			g2WS := w2.WorkspaceID
			g2Ended, g2Stopped := w2.Ended, w2.Stopped
			sp.mu.Unlock()

			if cur != w2 || g2Ended || g2Stopped {
				t.Fatalf("seed=%d: G1 stop corrupted G2: cur==w2:%v ended=%v stopped=%v", seed, cur == w2, g2Ended, g2Stopped)
			}
			if !remoteNode.hasWS(g2WS) || remoteNode.closeCount(g2WS) != 0 {
				t.Fatalf("seed=%d: G1 stop closed G2 workspace %q!", seed, g2WS)
			}
		}
	})

	t.Run("parallel_worker_lifecycle_storm_race_free", func(t *testing.T) {
		srv, sp, _, remoteNode, clk, dir := newWLPropEnv(t)
		ctx := context.Background()

		// Pre-spawn two workers.
		for _, nm := range []string{"storm-a", "storm-b"} {
			_, st, err := sp.SpawnWithTopic("claude", dir, "init "+nm, mainThread, nm, "", routerName, "box", "", "", false, "", "", "")
			if err != nil {
				t.Fatalf("spawn %s: %v", nm, err)
			}
			if err := <-st; err != nil {
				t.Fatalf("start %s: %v", nm, err)
			}
		}

		var wg sync.WaitGroup
		// Goroutine 1: periodic ticks and GC sweeps.
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(9001))
			for i := 0; i < 20; i++ {
				clk.advance(time.Duration(5+rng.Intn(40)) * time.Second)
				sp.tick(ctx)
				if i%4 == 0 {
					live, ans, ok := sp.liveAgentsWithStatus(ctx)
					if ok {
						sp.runWorkerGCSweep(ctx, live, ans, clk.now())
					}
				}
			}
		}()

		// Goroutine 2: reports & watchdog checks.
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(9002))
			names := []string{"storm-a", "storm-b"}
			for i := 0; i < 25; i++ {
				nm := names[rng.Intn(len(names))]
				_ = sp.Report(nm, fmt.Sprintf("storm-report-%d", i))
				if i%5 == 0 {
					live, _, ok := sp.liveAgentsWithStatus(ctx)
					if ok {
						sp.watchdogAt(ctx, live, true, false, clk.now())
					}
				}
			}
		}()

		// Goroutine 3: stop & respawn cycles on the same names.
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(9003))
			names := []string{"storm-a", "storm-b"}
			for i := 0; i < 12; i++ {
				nm := names[rng.Intn(len(names))]
				if rng.Intn(2) == 0 {
					srv.stopWorker(ctx, nm, true)
				} else {
					if _, st, err := sp.SpawnWithTopic("claude", dir, fmt.Sprintf("respawn-%d", i), mainThread, nm, "", routerName, "box", "", "", false, "", "", ""); err == nil {
						select {
						case <-st:
						case <-time.After(2 * time.Second):
						}
					}
				}
			}
		}()

		wg.Wait()

		// Final quiescence check: no orphan closing maps, no invalid pointers.
		sp.mu.Lock()
		if len(sp.gc.closing) != 0 || len(sp.gc.closingPane) != 0 {
			sp.mu.Unlock()
			t.Fatalf("orphan gc.closing/closingPane after storm: %+v / %+v", sp.gc.closing, sp.gc.closingPane)
		}
		sp.mu.Unlock()
		_ = remoteNode
	})
}

// TestWorkerLifecyclePropertyRegressions locks in positive regression assertions
// for concrete counterexamples uncovered while fuzzing/property-testing the
// worker lifecycle state machine.
func TestWorkerLifecyclePropertyRegressions(t *testing.T) {
	t.Run("regression_watchdogAt_rechecks_generation_and_stopped_after_read", func(t *testing.T) {
		srv, sp, _, remoteNode, clk, dir := newWLPropEnv(t)
		ctx := context.Background()

		w1, st1, err := sp.SpawnWithTopic("claude", dir, "wd-g1", mainThread, "wk-wd", "", routerName, "box", "", "", false, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := <-st1; err != nil {
			t.Fatal(err)
		}
		sp.mu.Lock()
		w1.Status = "working"
		g1Pane := w1.PaneID
		// Seed lastScreen so the next unchanged read past stall threshold would fire.
		stuckScreen := "working silently without change\n"
		sp.lastScreen["wk-wd"] = screenMark{hash: progressHash(stuckScreen), since: clk.now().Add(-20 * time.Minute)}
		sp.mu.Unlock()
		remoteNode.setPaneStatus(g1Pane, "working", stuckScreen)

		readEntered := make(chan struct{}, 1)
		readRelease := make(chan struct{})
		var hits atomic.Int32
		remoteNode.mu.Lock()
		remoteNode.onRead = func(paneID string) (string, bool, error) {
			if hits.Add(1) == 1 {
				readEntered <- struct{}{}
				<-readRelease
			}
			return stuckScreen, true, nil
		}
		remoteNode.mu.Unlock()

		live := map[string]liveAgent{
			"wk-wd": {Name: "wk-wd", Pane: g1Pane, Kind: "claude", Status: "working"},
		}
		wdDone := make(chan struct{})
		go func() {
			defer close(wdDone)
			sp.watchdogAt(ctx, live, true, false, clk.now())
		}()

		select {
		case <-readEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("watchdogAt did not enter pane.read")
		}

		// Stop G1 while watchdogAt is blocked in pane.read, then tick so side-tables clear.
		code, _ := srv.stopWorker(ctx, "wk-wd", true)
		if code != 200 {
			t.Fatalf("stopWorker failed: %d", code)
		}
		sp.tick(ctx)
		close(readRelease)
		<-wdDone

		sp.mu.Lock()
		orphanScreen, hasOrphanScreen := sp.lastScreen["wk-wd"]
		orphanWD, hasOrphanWD := sp.workerWatchdog["wk-wd"]
		var wdTriggers int
		for _, tr := range sp.st.Triggers {
			if tr != nil && tr.From == "watchdog" && tr.Ref == "wk-wd" {
				wdTriggers++
			}
		}
		sp.mu.Unlock()
		if hasOrphanScreen || hasOrphanWD || wdTriggers > 0 {
			t.Fatalf("watchdogAt wrote stale state after stop: lastScreen=%+v(%v) workerWatchdog=%+v(%v) wdTriggers=%d",
				orphanScreen, hasOrphanScreen, orphanWD, hasOrphanWD, wdTriggers)
		}

		// Respawn generation 2 while another watchdogAt read of G2's pane races with
		// a stop+respawn to G3: G2's stale read must not clobber G3's fresh state.
		w2, st2, err := sp.SpawnWithTopic("claude", dir, "wd-g2", mainThread, "wk-wd", "", routerName, "box", "", "", false, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := <-st2; err != nil {
			t.Fatal(err)
		}
		sp.mu.Lock()
		w2.Status = "working"
		g2Pane := w2.PaneID
		sp.lastScreen["wk-wd"] = screenMark{hash: progressHash("g2-stuck"), since: clk.now().Add(-20 * time.Minute)}
		sp.mu.Unlock()
		remoteNode.setPaneStatus(g2Pane, "working", "g2-stuck")

		read2Entered := make(chan struct{}, 1)
		read2Release := make(chan struct{})
		localG2Pane, _ := split(g2Pane)
		remoteNode.mu.Lock()
		remoteNode.onRead = func(paneID string) (string, bool, error) {
			if paneID == g2Pane || paneID == localG2Pane {
				select {
				case read2Entered <- struct{}{}:
				default:
				}
				<-read2Release
				return "g2-stuck", true, nil
			}
			return "g3-fresh", true, nil
		}
		remoteNode.mu.Unlock()

		live2 := map[string]liveAgent{
			"wk-wd": {Name: "wk-wd", Pane: g2Pane, Kind: "claude", Status: "working"},
		}
		wd2Done := make(chan struct{})
		go func() {
			defer close(wd2Done)
			sp.watchdogAt(ctx, live2, true, false, clk.now())
		}()
		select {
		case <-read2Entered:
		case <-time.After(3 * time.Second):
			t.Fatal("second watchdogAt did not enter pane.read")
		}
		if code, _ := srv.stopWorker(ctx, "wk-wd", true); code != 200 {
			t.Fatalf("stopWorker G2 failed: %d", code)
		}
		clk.advance(2 * time.Second)
		w3, st3, err := sp.SpawnWithTopic("claude", dir, "wd-g3", mainThread, "wk-wd", "", routerName, "box", "", "", false, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := <-st3; err != nil {
			t.Fatal(err)
		}
		sp.mu.Lock()
		w3.Status = "working"
		sp.mu.Unlock()

		close(read2Release)
		<-wd2Done

		sp.mu.Lock()
		_, hasG2Screen := sp.lastScreen["wk-wd"]
		_, hasG2WD := sp.workerWatchdog["wk-wd"]
		sp.mu.Unlock()
		if hasG2Screen || hasG2WD {
			t.Fatalf("stale G2 watchdogAt polluted G3 state: hasScreen=%v hasWD=%v", hasG2Screen, hasG2WD)
		}
	})

	t.Run("regression_stopWorker_clears_transient_side_tables_immediately", func(t *testing.T) {
		// Previously a known-bug witness (superapi_worker_stop.go:309-318) before
		// clearWorkerEndedRuntimeLocked was wired into stopWorker. Now asserted as
		// a positive regression guard: transient runtime side-tables must be
		// cleared immediately on stop without waiting for tick(), while
		// workerTurnAt is intentionally retained for `collie show` last-active
		// reporting until respawn.
		srv, sp, _, _, clk, dir := newWLPropEnv(t)
		ctx := context.Background()

		w, st, err := sp.SpawnWithTopic("claude", dir, "orphan-check", mainThread, "wk-orphan", "", routerName, "box", "", "", false, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := <-st; err != nil {
			t.Fatal(err)
		}
		now := clk.now()
		sp.mu.Lock()
		sp.initWorkerRetryMapsLocked()
		sp.workerPendingAck[w.Name] = pendingWorkerDelivery{deliveredAt: now, prompt: "hi", paneID: w.PaneID}
		sp.workerPromptAt[w.Name] = now
		sp.workerTurnAt[w.Name] = now
		sp.workerWatchdog = map[string]workerWatchdogState{w.Name: {alerts: 1, lastAlertAt: now}}
		sp.lastScreen[w.Name] = screenMark{hash: "abc", since: now}
		sp.mu.Unlock()

		code, _ := srv.stopWorker(ctx, w.Name, true)
		if code != 200 {
			t.Fatalf("stopWorker returned %d", code)
		}
		sp.mu.Lock()
		_, hasAck := sp.workerPendingAck[w.Name]
		_, hasPromptAt := sp.workerPromptAt[w.Name]
		_, hasTurnAt := sp.workerTurnAt[w.Name]
		_, hasWD := sp.workerWatchdog[w.Name]
		_, hasLS := sp.lastScreen[w.Name]
		sp.mu.Unlock()
		if hasAck || hasPromptAt || hasWD || hasLS {
			t.Fatalf("stopWorker left transient runtime side-table entries behind (pendingAck=%v promptAt=%v watchdog=%v lastScreen=%v)",
				hasAck, hasPromptAt, hasWD, hasLS)
		}
		if !hasTurnAt {
			t.Fatalf("stopWorker unexpectedly cleared workerTurnAt (retained for collie show last-active until respawn)")
		}
	})

	t.Run("regression_spawn_queues_brief_before_started_signal_no_stop_race", func(t *testing.T) {
		// Previously a known-bug witness (super_workers.go:679-682): tell(nil) ran
		// before sp.Ingest(workerBrief), allowing an immediate stopWorker (or
		// stop+respawn) to leave an orphan queued brief or inject G1's brief into G2.
		for attempt := 0; attempt < 50; attempt++ {
			srv, sp, _, _, clk, dir := newWLPropEnv(t)
			ctx := context.Background()
			name := fmt.Sprintf("wk-race-%d", attempt)
			_, started, err := sp.SpawnWithTopic("claude", dir, fmt.Sprintf("gen1-task-%d", attempt), mainThread, name, "", routerName, "box", "", "", false, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := <-started; err != nil {
				t.Fatal(err)
			}
			// Immediately stop without yielding: brief must already be queued and
			// synchronously cleared by stopWorker.
			code, _ := srv.stopWorker(ctx, name, true)
			if code != 200 {
				t.Fatalf("stopWorker returned %d", code)
			}
			time.Sleep(2 * time.Millisecond)
			sp.mu.Lock()
			for _, tr := range sp.st.Triggers {
				if tr != nil && tr.Status == "queued" && slices.Contains(tr.Targets, name) {
					sp.mu.Unlock()
					t.Fatalf("attempt=%d: orphan queued brief trigger %s targeting already-stopped worker %s", attempt, tr.ID, name)
				}
			}
			sp.mu.Unlock()

			// Rapidly respawn G2 on the same name and ensure G1's brief never leaks into G2.
			if attempt < 10 {
				clk.advance(time.Second)
				_, st2, err := sp.SpawnWithTopic("claude", dir, fmt.Sprintf("gen2-task-%d", attempt), mainThread, name, "", routerName, "box", "", "", false, "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				if err := <-st2; err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Millisecond)
				sp.mu.Lock()
				var queued []string
				for _, tr := range sp.st.Triggers {
					if tr != nil && tr.Status == "queued" && slices.Contains(tr.Targets, name) {
						queued = append(queued, tr.Text)
					}
				}
				sp.mu.Unlock()
				if len(queued) != 1 || !strings.Contains(queued[0], fmt.Sprintf("gen2-task-%d", attempt)) {
					t.Fatalf("attempt=%d: expected exactly 1 G2 brief queued, got %d: %v", attempt, len(queued), queued)
				}
			}
		}
	})
}
