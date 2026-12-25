package collie

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

type raceTestMockNode struct {
	mu       sync.Mutex
	panes    []gcMockPane
	closedWS []string
	sentKeys []string
	onCall   func(method string, params map[string]any) (any, error, bool)
}

func (n *raceTestMockNode) conn() *herdrConn {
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

func (n *raceTestMockNode) handle(method string, params map[string]any) (any, error) {
	n.mu.Lock()
	cb := n.onCall
	n.mu.Unlock()
	if cb != nil {
		if res, err, handled := cb(method, params); handled {
			return res, err
		}
	}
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
	case "pane.get":
		pid, _ := params["pane_id"].(string)
		for _, p := range n.panes {
			if p.paneID == pid {
				return map[string]any{"pane": map[string]any{
					"pane_id":      p.paneID,
					"workspace_id": p.wsID,
					"agent_status": p.status,
					"cwd":          p.cwd,
				}}, nil
			}
		}
		return nil, &HerdrError{Code: "pane_not_found", Message: "pane not found"}
	case "pane.read":
		pid, _ := params["pane_id"].(string)
		for _, p := range n.panes {
			if p.paneID == pid {
				return map[string]any{"read": map[string]any{"text": p.screen, "revision": 1}}, nil
			}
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
	case "pane.send_keys":
		pid, _ := params["pane_id"].(string)
		n.sentKeys = append(n.sentKeys, pid)
		return map[string]any{"ok": true}, nil
	case "workspace.close":
		wsID, _ := params["workspace_id"].(string)
		n.closedWS = append(n.closedWS, wsID)
		kept := n.panes[:0]
		for _, p := range n.panes {
			if p.wsID != wsID {
				kept = append(kept, p)
			}
		}
		n.panes = kept
		return map[string]any{"ok": true}, nil
	default:
		return map[string]any{"ok": true}, nil
	}
}

func newRaceTestEnv(t *testing.T, node *raceTestMockNode) (*Server, *Super) {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st := defaultState(dir)
	h := &Herdr{
		local:      &Machine{ID: "", Name: "hub", Home: dir, Local: true, Online: true, Agents: []string{"claude", "codex"}, conn: node.conn()},
		remote:     map[string]*Machine{},
		names:      map[string]string{},
		named:      map[string]string{},
		runs:       map[string][2]string{},
		asks:       map[string]askCheck{},
		lastListOK: map[string]bool{"": true},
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
			lastScreen:            map[string]screenMark{},
			workerWatchdog:        map[string]workerWatchdogState{},
			workerStaleWorking:    map[string]workerStaleWorkingMark{},
			transcripts:           map[string]*transcript{},
			noAgent:               map[string]time.Time{},
			workerReadyAt:         map[string]time.Time{},
			workerSeenLive:        map[string]bool{},
			workerMissed:          map[string]int{},
			workerRetryGen:        map[string]uint64{},
			workerRetryTimers:     map[string]*time.Timer{},
			workerRetryInFlight:   map[string]bool{},
			workerRetrySentAt:     map[string]time.Time{},
			workerTurnAt:          map[string]time.Time{},
			workerPromptAt:        map[string]time.Time{},
			workerBlockedActivity: map[string]workerBlockedActivity{},
			workerBaseline:        map[string]workerTurnBaseline{},
			workerPendingAck:      map[string]pendingWorkerDelivery{},
			workerReportState:     map[string]workerReportTrack{},
			gc: workerGCState{
				startedAt:        time.Now().Add(-10 * time.Minute),
				interval:         -1,
				gracePeriod:      -1,
				activityCooldown: -1,
			},
		},
		deliveryQueue: deliveryQueue{
			routerWakeCh: make(chan struct{}, 1),
			sayDedup:     map[string]sayReceipt{},
		},
	}
	srv.sup = sp
	h.onChange = sp.markChanged
	stopDrainTimingsMu.Lock()
	stopDrainTimingsOverride[sp] = stopDrainTimings{
		freshWindow: 90 * time.Second,
		maxWait:     50 * time.Millisecond,
		poll:        5 * time.Millisecond,
		idleSettle:  10 * time.Millisecond,
		escSettle:   0,
	}
	stopDrainTimingsMu.Unlock()
	t.Cleanup(func() {
		stopDrainTimingsMu.Lock()
		delete(stopDrainTimingsOverride, sp)
		stopDrainTimingsMu.Unlock()
	})
	return srv, sp
}

// TestHerdrOnChangeMarkChangedRaceFreeWithSubscribeAndFlush verifies that binding
// Herdr.onChange to Super.markChanged is race-free under concurrent remote node
// attach/detach, local herdr online/offline flips, SSE subscribe/unsubscribe,
// and SQLite flush.
func TestHerdrOnChangeMarkChangedRaceFreeWithSubscribeAndFlush(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := defaultState(dir)

	var localUp atomic.Bool
	localUp.Store(true)
	h := newHerdr(filepath.Join(dir, "herdr.sock"), "devbox", dir)
	h.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		if !localUp.Load() {
			return nil, errors.New("offline")
		}
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			line, err := bufio.NewReader(c2).ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(line, &req)
			b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"agents": []any{}}})
			_, _ = c2.Write(append(b, '\n'))
		}()
		return c1, nil
	}

	srv := &Server{herdr: h, token: "t", home: dir, web: fstest.MapFS{}, auths: newAuth(db, "t")}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}}
	srv.sup = sp
	srv.herdr.onChange = sp.markChanged

	// Verify attach delivers an SSE wakeup to active subscribers.
	watchCh, unsubWatch := sp.subscribe()
	defer unsubWatch()
	offlineConn := &herdrConn{dial: func(context.Context) (net.Conn, error) { return nil, errors.New("offline") }}
	probeMachine := &Machine{ID: "probe-node", Name: "probe", Online: true, conn: offlineConn}
	h.attach(probeMachine)
	select {
	case <-watchCh:
	case <-time.After(time.Second):
		t.Fatal("expected subscriber wakeup on herdr.attach")
	}
	h.detach("probe-node", probeMachine)

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for i := 0; i < 80; i++ {
			ch, unsub := sp.subscribe()
			select {
			case <-ch:
			default:
			}
			unsub()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 80; i++ {
			m := &Machine{ID: fmt.Sprintf("node-%d", i%3), Name: "worker-box", Online: true, conn: offlineConn}
			h.attach(m)
			h.detach(m.ID, m)
		}
	}()
	go func() {
		defer wg.Done()
		ctx := context.Background()
		for i := 0; i < 40; i++ {
			localUp.Store(i%2 == 0)
			_, _, _ = h.AgentsWithStatus(ctx)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			sp.markChanged()
			sp.flush()
		}
	}()
	wg.Wait()
}

// TestSuperStateWithLiveEntryAndWorkerMarshalRaceFree mirrors
// TestClapEntryRaceFreeWithSuperStateMarshal and exercises concurrent in-place
// mutations of Entry (Pick, Pick.By, SilentAck, ClientMsgID, ApprovalAction,
// Ref, Re, Options, SwitchOptions, Files) and Worker (WorkspaceHistory, IdleSince)
// against concurrent superStateWithLive + json.Marshal / writeJSONETag.
func TestSuperStateWithLiveEntryAndWorkerMarshalRaceFree(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := loadState(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	idleOrig := now.Add(-5 * time.Minute)
	idleVal := idleOrig
	e1 := &Entry{
		ID:             "e1",
		Role:           "collie",
		Thread:         mainThread,
		Text:           "choose deployment strategy",
		At:             now,
		Ref:            "ref-0",
		Re:             &Quote{Entry: "e0", Who: "user", Text: "initial quote"},
		Options:        []string{"Proceed", "Hold"},
		SwitchOptions:  []RouterSwitchOption{{Label: "Claude", Kind: "claude", Model: "sonnet"}},
		Pick:           &DecisionPick{State: PickStateSuperseded, Text: "Proceed", At: now, By: "e2"},
		Files:          []string{"/tmp/report-0.md"},
		ApprovalAction: "external",
		ClientMsgID:    "cid-0",
		SilentAck:      false,
	}
	e2 := &Entry{
		ID:          "e2",
		Role:        "user",
		Thread:      mainThread,
		Text:        "user message",
		At:          now.Add(time.Second),
		ClientMsgID: "cid-u0",
		SilentAck:   false,
	}
	st.Entries = append(st.Entries, e1, e2)
	run := [2]string{"sonnet", "high"}
	wk := &Worker{
		Name:             "wk-snap",
		Kind:             "claude",
		Thread:           mainThread,
		PaneID:           "w1:p1",
		WorkspaceID:      "w1",
		WorkspaceHistory: []string{"w0", "w1"},
		CreatedBy:        routerName,
		CreatedAt:        now,
		Run:              &run,
		Status:           "idle",
		IdleSince:        &idleVal,
	}
	st.Workers[wk.Name] = wk

	herdr := newHerdr(filepath.Join(dir, "missing-herdr.sock"), "devbox", dir)
	herdr.local.conn.dial = func(context.Context) (net.Conn, error) { return nil, errors.New("offline") }
	srv := &Server{herdr: herdr, token: "t", home: dir, web: fstest.MapFS{}, auths: newAuth(db, "t")}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}}
	sp.routerErr = &RouterErrorView{Code: "network", Detail: "initial"}
	srv.sup = sp

	// Deterministic deep-copy isolation check: mutating live state must not mutate
	// a previously captured superView snapshot.
	snap := srv.superStateWithLive(map[string]liveAgent{})
	if len(snap.Entries) != 2 || snap.Entries[0].Pick == nil || len(snap.Workers) != 1 {
		t.Fatalf("unexpected initial snapshot: entries=%d workers=%d", len(snap.Entries), len(snap.Workers))
	}
	sp.mu.Lock()
	e1.Pick.By = "e999"
	e1.Re.Text = "mutated-quote"
	e1.Options[0] = "Mutated"
	e1.SwitchOptions[0].Model = "mutated-model"
	e1.Files[0] = "/tmp/mutated.md"
	e1.SilentAck = true
	e1.ClientMsgID = "cid-mutated"
	e1.ApprovalAction = "mutated-scope"
	e1.Ref = "ref-mutated"
	wk.WorkspaceHistory[0] = "w-mutated"
	*wk.IdleSince = now.Add(time.Hour)
	sp.mu.Unlock()

	if snap.Entries[0].Pick.By != "e2" || snap.Entries[0].Re.Text != "initial quote" ||
		snap.Entries[0].Options[0] != "Proceed" || snap.Entries[0].SwitchOptions[0].Model != "sonnet" ||
		snap.Entries[0].Files[0] != "/tmp/report-0.md" || snap.Entries[0].SilentAck ||
		snap.Entries[0].ClientMsgID != "cid-0" || snap.Entries[0].ApprovalAction != "external" ||
		snap.Entries[0].Ref != "ref-0" {
		t.Fatalf("superStateWithLive entry aliased mutable state: %+v", snap.Entries[0])
	}
	if snap.Workers[0].WorkspaceHistory[0] != "w0" || !snap.Workers[0].IdleSince.Equal(idleOrig) {
		t.Fatalf("superStateWithLive worker aliased mutable state: %+v", snap.Workers[0])
	}

	// Concurrent -race stress: in-place mutations under sp.mu vs superStateWithLive + json.Marshal / writeJSONETag.
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 120; i++ {
			sp.mu.Lock()
			if i%2 == 0 {
				e1.Pick = &DecisionPick{State: PickStateSuperseded, Text: fmt.Sprintf("opt-%d", i), At: now.Add(time.Duration(i) * time.Second), By: fmt.Sprintf("e%d", i+10)}
			} else {
				e1.Pick.By = fmt.Sprintf("e%d", i+20)
				e1.Pick.Text = fmt.Sprintf("retargeted-%d", i)
			}
			e1.SilentAck = i%2 == 0
			e1.ClientMsgID = fmt.Sprintf("cid-%d", i)
			e1.ApprovalAction = fmt.Sprintf("approval-%d", i%4)
			e1.Ref = fmt.Sprintf("ref-%d", i)
			e1.Re.Text = fmt.Sprintf("quote-%d", i)
			e1.Options[0] = fmt.Sprintf("Opt-%d", i)
			e1.SwitchOptions[0].Model = fmt.Sprintf("model-%d", i)
			e1.Files[0] = fmt.Sprintf("/tmp/file-%d.md", i)
			e2.SilentAck = i%3 == 0
			e2.ClientMsgID = fmt.Sprintf("cid-u-%d", i)
			wk.WorkspaceHistory[0] = fmt.Sprintf("ws-%d", i)
			*wk.IdleSince = idleOrig.Add(time.Duration(i) * time.Second)
			sp.changedLocked()
			sp.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 120; i++ {
			v := srv.superStateWithLive(map[string]liveAgent{})
			if _, err := json.Marshal(v); err != nil {
				t.Errorf("marshal superStateWithLive: %v", err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 120; i++ {
			req := httptest.NewRequest(http.MethodGet, "/api/super", nil)
			rec := httptest.NewRecorder()
			writeJSONETag(rec, req, srv.superStateWithLive(map[string]liveAgent{}))
			if rec.Code != http.StatusOK {
				t.Errorf("writeJSONETag status = %d", rec.Code)
			}
		}
	}()
	wg.Wait()
}

// TestWorkerGCHibernationGenerationGuardProtectsRespawnedWorker deterministically
// reproduces slow GC I/O overlapping stop + same-name respawn across hibernate,
// finalize, abort, and reconcile, verifying W1 is never touched.
func TestWorkerGCHibernationGenerationGuardProtectsRespawnedWorker(t *testing.T) {
	resetHistoryForTest(t)

	t.Run("finalize_skips_respawned_w1_after_blocked_close", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		oldIdle := now.Add(-150 * time.Minute)
		closeEntered := make(chan struct{})
		releaseClose := make(chan struct{})

		node := &raceTestMockNode{
			panes: []gcMockPane{
				{name: "wk-gen", paneID: "w0:p1", wsID: "w0", kind: "claude", status: "idle", sess: "sess-w0", screen: "> "},
			},
		}
		node.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "workspace.close" {
				close(closeEntered)
				<-releaseClose
			}
			return nil, nil, false
		}
		_, sp := newRaceTestEnv(t, node)
		w0 := &Worker{
			Name: "wk-gen", Kind: "claude", Thread: "topic:1",
			PaneID: "w0:p1", WorkspaceID: "w0", Session: "sess-w0",
			CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute),
			Status: "idle", IdleSince: &oldIdle,
		}
		sp.mu.Lock()
		sp.st.Workers["wk-gen"] = w0
		sp.st.Threads["topic:1"] = &Thread{ID: "topic:1", Subscribers: []string{"wk-gen"}}
		sp.mu.Unlock()

		ctx := context.Background()
		live, answered, ok := sp.liveAgentsWithStatus(ctx)
		if !ok {
			t.Fatal("liveAgentsWithStatus failed")
		}
		doneCh := make(chan int, 1)
		go func() {
			doneCh <- sp.runWorkerGCSweep(ctx, live, answered, now)
		}()

		select {
		case <-closeEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for W0 GC to enter workspace.close")
		}

		// While W0 GC is blocked in workspace.close, stop W0 and spawn same-name W1
		// with active pane, workspace, thread subscription, retry timer, and transcript cache.
		w1 := &Worker{
			Name: "wk-gen", Kind: "claude", Thread: "topic:1",
			PaneID: "w1:p1", WorkspaceID: "w1", Session: "sess-w1",
			CreatedBy: routerName, CreatedAt: now.Add(time.Second),
			Status: "working",
		}
		w1Timer := time.NewTimer(time.Hour)
		defer w1Timer.Stop()
		sp.mu.Lock()
		w0.Stopped = true
		w0.Ended = true
		w0.Hibernating = false
		sp.st.Workers["wk-gen"] = w1
		sp.st.Threads["topic:1"].Subscribers = []string{"wk-gen"}
		sp.workerRetryGen["wk-gen"] = 7
		sp.workerRetryTimers["wk-gen"] = w1Timer
		sp.workerRetryInFlight["wk-gen"] = true
		sp.mu.Unlock()
		sp.transcriptsMu.Lock()
		sp.transcripts["wk-gen|w1:p1"] = &transcript{}
		sp.transcriptsMu.Unlock()

		close(releaseClose)
		closedCount := <-doneCh
		if closedCount != 0 {
			t.Fatalf("superseded W0 GC should return closed=0, got %d", closedCount)
		}

		sp.mu.Lock()
		cur := sp.st.Workers["wk-gen"]
		subs := slices.Clone(sp.st.Threads["topic:1"].Subscribers)
		retryGen := sp.workerRetryGen["wk-gen"]
		retryTimer := sp.workerRetryTimers["wk-gen"]
		retryInFlight := sp.workerRetryInFlight["wk-gen"]
		closingCur := sp.gc.closing["wk-gen"]
		closingPaneCur := sp.gc.closingPane["w0:p1"]
		backoffCur := sp.gc.backoff["wk-gen"]
		sp.mu.Unlock()

		if cur != w1 || cur.Ended || cur.Hibernating || cur.Status != "working" || cur.PaneID != "w1:p1" || cur.WorkspaceID != "w1" {
			t.Fatalf("W1 corrupted by stale W0 GC finalize: %+v", cur)
		}
		if !slices.Contains(subs, "wk-gen") {
			t.Fatalf("W1 thread subscription removed by stale W0 GC: %v", subs)
		}
		if retryGen != 7 || retryTimer != w1Timer || !retryInFlight {
			t.Fatalf("W1 retry state cancelled by stale W0 GC: gen=%d timer=%v inFlight=%v", retryGen, retryTimer != nil, retryInFlight)
		}
		if closingCur != nil || closingPaneCur != nil || !backoffCur.IsZero() {
			t.Fatalf("stale GC bookkeeping leaked: closing=%v closingPane=%v backoff=%v", closingCur, closingPaneCur, backoffCur)
		}
		sp.transcriptsMu.Lock()
		_, hasW1Transcript := sp.transcripts["wk-gen|w1:p1"]
		sp.transcriptsMu.Unlock()
		if !hasW1Transcript {
			t.Fatal("W1 cached transcript was wiped by stale W0 GC")
		}
	})

	t.Run("abort_skips_respawned_w1_and_does_not_set_backoff", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		oldIdle := now.Add(-150 * time.Minute)
		closeEntered := make(chan struct{})
		releaseClose := make(chan struct{})

		node := &raceTestMockNode{
			panes: []gcMockPane{
				{name: "wk-abort", paneID: "w0:p1", wsID: "w0", kind: "claude", status: "idle", sess: "sess-a0", screen: "> "},
			},
		}
		node.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "workspace.close" {
				close(closeEntered)
				<-releaseClose
				return nil, &HerdrError{Code: "busy", Message: "workspace busy"}, true
			}
			return nil, nil, false
		}
		_, sp := newRaceTestEnv(t, node)
		w0 := &Worker{
			Name: "wk-abort", Kind: "claude", Thread: mainThread,
			PaneID: "w0:p1", WorkspaceID: "w0", Session: "sess-a0",
			CreatedBy: routerName, CreatedAt: now.Add(-180 * time.Minute),
			Status: "idle", IdleSince: &oldIdle,
		}
		sp.mu.Lock()
		sp.st.Workers["wk-abort"] = w0
		sp.mu.Unlock()

		ctx := context.Background()
		live, answered, _ := sp.liveAgentsWithStatus(ctx)
		doneCh := make(chan int, 1)
		go func() {
			doneCh <- sp.runWorkerGCSweep(ctx, live, answered, now)
		}()

		<-closeEntered
		w1 := &Worker{
			Name: "wk-abort", Kind: "claude", Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "w1", Session: "sess-a1",
			CreatedBy: routerName, CreatedAt: now.Add(time.Second),
			Status: "idle", Hibernating: true,
		}
		sp.mu.Lock()
		sp.st.Workers["wk-abort"] = w1
		sp.mu.Unlock()

		close(releaseClose)
		<-doneCh

		sp.mu.Lock()
		cur := sp.st.Workers["wk-abort"]
		backoff := sp.gc.backoff["wk-abort"]
		closing := sp.gc.closing["wk-abort"]
		sp.mu.Unlock()
		if cur != w1 || !cur.Hibernating || !backoff.IsZero() || closing != nil {
			t.Fatalf("stale W0 abort mutated W1 or backoff: cur=%+v backoff=%v closing=%v", cur, backoff, closing)
		}
	})

	t.Run("reconcile_skips_respawned_w1_after_blocked_pane_list", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		listEntered := make(chan struct{})
		releaseList := make(chan struct{})
		node := &raceTestMockNode{}
		node.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "pane.list" {
				close(listEntered)
				<-releaseList
				return map[string]any{"panes": []any{}}, nil, true
			}
			return nil, nil, false
		}
		_, sp := newRaceTestEnv(t, node)
		w0 := &Worker{
			Name: "wk-rec", Kind: "claude", Thread: "topic:rec",
			PaneID: "w0:p1", WorkspaceID: "w0",
			CreatedBy: routerName, CreatedAt: now.Add(-60 * time.Minute),
			Status: "failed", StartupFailed: true, Hibernating: true,
		}
		sp.mu.Lock()
		sp.st.Workers["wk-rec"] = w0
		sp.st.Threads["topic:rec"] = &Thread{ID: "topic:rec", Subscribers: []string{"wk-rec"}}
		sp.mu.Unlock()

		doneCh := make(chan struct{})
		go func() {
			sp.reconcileHibernatingWorker(context.Background(), gcReconcile{
				ref: sp.testWorkerObservation(w0).workerRef, alive: false,
			}, now)
			close(doneCh)
		}()

		select {
		case <-listEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for reconcile pane.list")
		}

		w1 := &Worker{
			Name: "wk-rec", Kind: "claude", Thread: "topic:rec",
			PaneID: "w1:p1", WorkspaceID: "w1", Session: "sess-rec-w1",
			CreatedBy: routerName, CreatedAt: now.Add(time.Second),
			Status: "working",
		}
		sp.mu.Lock()
		sp.st.Workers["wk-rec"] = w1
		sp.mu.Unlock()

		close(releaseList)
		<-doneCh

		sp.mu.Lock()
		cur := sp.st.Workers["wk-rec"]
		subs := slices.Clone(sp.st.Threads["topic:rec"].Subscribers)
		sp.mu.Unlock()
		if cur != w1 || cur.Ended || cur.PaneID != "w1:p1" || cur.WorkspaceID != "w1" || !slices.Contains(subs, "wk-rec") {
			t.Fatalf("stale reconcile corrupted respawned W1: cur=%+v subs=%v", cur, subs)
		}
	})
}

// TestStopWorkerAndErrorFailGenerationGuardsAndCapturedTargetsOnly verifies:
//  1. stopWorker only closes workspaces captured in WorkspaceHistory/WorkspaceID/PaneID,
//     never sweeping an unknown workspace solely by matching Name.
//  2. stopWorker re-checks generation before destructive RPCs and ForgetName so fast
//     stop -> same-name respawn protects W1's workspace, pane, and herdr name mapping.
//  3. failWorkerCLIAuthWall and failWorkerHardQuota re-check generation before
//     destructive RPCs and ForgetName.
func TestStopWorkerAndErrorFailGenerationGuardsAndCapturedTargetsOnly(t *testing.T) {
	resetHistoryForTest(t)

	t.Run("stop_skips_unknown_workspace_with_same_name", func(t *testing.T) {
		node := &raceTestMockNode{
			panes: []gcMockPane{
				{name: "wk-same", paneID: "w0:p1", wsID: "w0", kind: "claude", status: "idle", cwd: "/tmp/a"},
				{name: "wk-same", paneID: "w-unknown:p1", wsID: "w-unknown", kind: "claude", status: "working", cwd: "/tmp/b"},
			},
		}
		srv, sp := newRaceTestEnv(t, node)
		now := time.Now().UTC().Truncate(time.Second)
		sp.mu.Lock()
		sp.st.Workers["wk-same"] = &Worker{
			Name: "wk-same", Kind: "claude", Thread: mainThread,
			PaneID: "w0:p1", WorkspaceID: "w0", WorkspaceHistory: []string{"w-hist", "w0"},
			CreatedBy: routerName, CreatedAt: now.Add(-5 * time.Minute),
			Status: "idle",
		}
		sp.mu.Unlock()

		code, _ := srv.stopWorker(context.Background(), "wk-same", true)
		if code != http.StatusOK {
			t.Fatalf("stopWorker code = %d, want 200", code)
		}

		node.mu.Lock()
		closed := slices.Clone(node.closedWS)
		node.mu.Unlock()
		if !slices.Contains(closed, "w-hist") || !slices.Contains(closed, "w0") {
			t.Fatalf("expected captured workspaces to close, got closed=%v", closed)
		}
		if slices.Contains(closed, "w-unknown") {
			t.Fatalf("stopWorker must never close unknown same-name workspace: closed=%v", closed)
		}
	})

	t.Run("stop_superseded_before_workspace_close_protects_w1_and_herdr_name", func(t *testing.T) {
		agentsEntered := make(chan struct{})
		releaseAgents := make(chan struct{})
		var hitOnce sync.Once

		node := &raceTestMockNode{
			panes: []gcMockPane{
				{name: "wk-fast", paneID: "w0:p1", wsID: "w0", kind: "claude", status: "idle", cwd: "/tmp/a"},
			},
		}
		node.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "agent.list" {
				hitOnce.Do(func() {
					close(agentsEntered)
					<-releaseAgents
				})
			}
			return nil, nil, false
		}
		srv, sp := newRaceTestEnv(t, node)
		now := time.Now().UTC().Truncate(time.Second)
		w0 := &Worker{
			Name: "wk-fast", Kind: "claude", Thread: mainThread,
			PaneID: "w0:p1", WorkspaceID: "w0",
			CreatedBy: routerName, CreatedAt: now.Add(-5 * time.Minute),
			Status: "idle",
		}
		sp.mu.Lock()
		sp.st.Workers["wk-fast"] = w0
		sp.mu.Unlock()
		srv.herdr.Remember("w0:p1", "wk-fast")

		doneCh := make(chan map[string]any, 1)
		go func() {
			_, res := srv.stopWorker(context.Background(), "wk-fast", true)
			doneCh <- res
		}()

		select {
		case <-agentsEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for stopWorker AgentsWithStatus")
		}

		// Spawn same-name W1 while W0's stop is blocked before workspace.close.
		w1 := &Worker{
			Name: "wk-fast", Kind: "claude", Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "w1",
			CreatedBy: routerName, CreatedAt: now.Add(time.Second),
			Status: "working",
		}
		node.mu.Lock()
		node.panes = append(node.panes, gcMockPane{name: "wk-fast", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", cwd: "/tmp/b"})
		node.mu.Unlock()
		sp.mu.Lock()
		sp.st.Workers["wk-fast"] = w1
		sp.mu.Unlock()
		srv.herdr.Remember("w1:p1", "wk-fast")

		close(releaseAgents)
		res := <-doneCh
		if superseded, _ := res["superseded"].(bool); !superseded {
			t.Fatalf("expected superseded=true response, got %v", res)
		}

		node.mu.Lock()
		closed := slices.Clone(node.closedWS)
		node.mu.Unlock()
		if len(closed) != 0 {
			t.Fatalf("superseded stop must not close any workspace after respawn, got closed=%v", closed)
		}
		if got := srv.herdr.Name("w1:p1"); got != "wk-fast" {
			t.Fatalf("superseded stop wiped W1 herdr name mapping: got %q, want wk-fast", got)
		}
		sp.mu.Lock()
		cur := sp.st.Workers["wk-fast"]
		sp.mu.Unlock()
		if cur != w1 || cur.Stopped || cur.Ended || cur.WorkspaceID != "w1" || cur.PaneID != "w1:p1" {
			t.Fatalf("superseded stop corrupted W1: %+v", cur)
		}
	})

	t.Run("stop_superseded_during_workspace_close_skips_forget_name", func(t *testing.T) {
		closeEntered := make(chan struct{})
		releaseClose := make(chan struct{})

		node := &raceTestMockNode{
			panes: []gcMockPane{
				{name: "wk-mid", paneID: "w0:p1", wsID: "w0", kind: "claude", status: "idle", cwd: "/tmp/a"},
			},
		}
		node.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "workspace.close" {
				close(closeEntered)
				<-releaseClose
			}
			return nil, nil, false
		}
		srv, sp := newRaceTestEnv(t, node)
		now := time.Now().UTC().Truncate(time.Second)
		sp.mu.Lock()
		sp.st.Workers["wk-mid"] = &Worker{
			Name: "wk-mid", Kind: "claude", Thread: mainThread,
			PaneID: "w0:p1", WorkspaceID: "w0",
			CreatedBy: routerName, CreatedAt: now.Add(-5 * time.Minute),
			Status: "idle",
		}
		sp.mu.Unlock()
		srv.herdr.Remember("w0:p1", "wk-mid")

		doneCh := make(chan struct{})
		go func() {
			_, _ = srv.stopWorker(context.Background(), "wk-mid", true)
			close(doneCh)
		}()

		<-closeEntered
		w1 := &Worker{
			Name: "wk-mid", Kind: "claude", Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "w1",
			CreatedBy: routerName, CreatedAt: now.Add(time.Second),
			Status: "working",
		}
		sp.mu.Lock()
		sp.st.Workers["wk-mid"] = w1
		sp.mu.Unlock()
		srv.herdr.Remember("w1:p1", "wk-mid")

		close(releaseClose)
		<-doneCh

		if got := srv.herdr.Name("w1:p1"); got != "wk-mid" {
			t.Fatalf("ForgetName must be skipped once superseded by W1, got %q", got)
		}
		sp.mu.Lock()
		cur := sp.st.Workers["wk-mid"]
		sp.mu.Unlock()
		if cur != w1 || cur.Stopped || cur.Ended || cur.PaneID != "w1:p1" || cur.WorkspaceID != "w1" {
			t.Fatalf("W1 corrupted after W0 close: %+v", cur)
		}
	})

	t.Run("failWorkerCLIAuthWall_generation_guard", func(t *testing.T) {
		getEntered := make(chan struct{})
		releaseGet := make(chan struct{})
		node := &raceTestMockNode{
			panes: []gcMockPane{
				{name: "wk-auth", paneID: "w0:p1", wsID: "w0", kind: "claude", status: "blocked"},
			},
		}
		node.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "pane.get" {
				close(getEntered)
				<-releaseGet
			}
			return nil, nil, false
		}
		srv, sp := newRaceTestEnv(t, node)
		now := time.Now().UTC().Truncate(time.Second)
		w0 := &Worker{
			Name: "wk-auth", Kind: "claude", Thread: mainThread,
			PaneID: "w0:p1", WorkspaceID: "", // force pane.get before workspace.close
			CreatedBy: routerName, CreatedAt: now.Add(-2 * time.Minute),
			Status: "blocked",
		}
		sp.mu.Lock()
		sp.st.Workers["wk-auth"] = w0
		sp.mu.Unlock()
		srv.herdr.Remember("w0:p1", "wk-auth")

		doneCh := make(chan struct{})
		go func() {
			sp.failWorkerCLIAuthWall(sp.testWorkerObservation(w0), cliAuthWall{Rule: "login_prompt", Reason: "please sign in"})
			close(doneCh)
		}()

		select {
		case <-getEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for failWorkerCLIAuthWall pane.get")
		}

		w1 := &Worker{
			Name: "wk-auth", Kind: "claude", Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "w1",
			CreatedBy: routerName, CreatedAt: now.Add(time.Second),
			Status: "working",
		}
		sp.mu.Lock()
		sp.st.Workers["wk-auth"] = w1
		sp.mu.Unlock()
		srv.herdr.Remember("w1:p1", "wk-auth")

		close(releaseGet)
		<-doneCh

		node.mu.Lock()
		closed := slices.Clone(node.closedWS)
		node.mu.Unlock()
		if len(closed) != 0 {
			t.Fatalf("superseded failWorkerCLIAuthWall must not close workspace, got %v", closed)
		}
		if got := srv.herdr.Name("w1:p1"); got != "wk-auth" {
			t.Fatalf("superseded failWorkerCLIAuthWall wiped W1 herdr name: got %q", got)
		}
	})

	t.Run("failWorkerHardQuota_generation_guard", func(t *testing.T) {
		escEntered := make(chan struct{})
		releaseEsc := make(chan struct{})
		node := &raceTestMockNode{
			panes: []gcMockPane{
				{name: "wk-quota", paneID: "w0:p1", wsID: "w0", kind: "codex", status: "working"},
			},
		}
		node.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "pane.send_keys" {
				close(escEntered)
				<-releaseEsc
			}
			return nil, nil, false
		}
		srv, sp := newRaceTestEnv(t, node)
		now := time.Now().UTC().Truncate(time.Second)
		w0 := &Worker{
			Name: "wk-quota", Kind: "codex", Thread: mainThread,
			PaneID: "w0:p1", WorkspaceID: "w0",
			CreatedBy: routerName, CreatedAt: now.Add(-2 * time.Minute),
			Status: "working",
		}
		sp.mu.Lock()
		sp.st.Workers["wk-quota"] = w0
		sp.mu.Unlock()
		srv.herdr.Remember("w0:p1", "wk-quota")

		doneCh := make(chan struct{})
		go func() {
			sp.failWorkerHardQuota(sp.testWorkerObservation(w0), "429 insufficient_quota")
			close(doneCh)
		}()

		select {
		case <-escEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for failWorkerHardQuota pane.send_keys")
		}

		w1 := &Worker{
			Name: "wk-quota", Kind: "codex", Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "w1",
			CreatedBy: routerName, CreatedAt: now.Add(time.Second),
			Status: "working",
		}
		sp.mu.Lock()
		sp.st.Workers["wk-quota"] = w1
		sp.mu.Unlock()
		srv.herdr.Remember("w1:p1", "wk-quota")

		close(releaseEsc)
		<-doneCh

		node.mu.Lock()
		closed := slices.Clone(node.closedWS)
		node.mu.Unlock()
		if len(closed) != 0 {
			t.Fatalf("superseded failWorkerHardQuota must not close workspace, got %v", closed)
		}
		if got := srv.herdr.Name("w1:p1"); got != "wk-quota" {
			t.Fatalf("superseded failWorkerHardQuota wiped W1 herdr name: got %q", got)
		}
	})
}
