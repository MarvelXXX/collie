package collie

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testRemoteHardQuotaScreen = "API Error: 429 You exceeded your current quota\nRetrying... attempt 2/10"
	testRemoteAuthWallScreen  = "Select login method:\n\n > 1. Claude account with subscription\n   2. Anthropic Console account\n\nEnter to confirm"
)

type remoteTestLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *remoteTestLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *remoteTestLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func attachRemoteProbeMock(srv *Server, machine string, node *raceTestMockNode, transport http.RoundTripper) {
	srv.herdr.remote[machine] = &Machine{
		ID: machine, Name: machine, Online: true, conn: node.conn(), client: &http.Client{Transport: transport},
	}
}

func newRemoteProbeWorker(name, machine, ws, pane, sess, status string) *Worker {
	return &Worker{
		Name: name, Machine: machine, PaneID: pane + "@" + machine, WorkspaceID: ws + "@" + machine,
		Kind: "claude", Session: sess, Thread: mainThread, Status: status, CreatedAt: time.Now().Add(-time.Minute),
	}
}

func okJSONTransport() http.RoundTripper {
	return roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
}

func TestRemoteProbeBudgetAndParentCancel(t *testing.T) {
	t.Parallel()

	t.Run("constants-and-classification", func(t *testing.T) {
		if workerProbeBudget != 2*time.Second || remoteWorkerProbeBudget != 6*time.Second {
			t.Fatalf("budgets: local=%s remote=%s", workerProbeBudget, remoteWorkerProbeBudget)
		}
		if workerProbeExpiredLogInterval != 30*time.Second {
			t.Fatalf("throttle interval = %s, want 30s", workerProbeExpiredLogInterval)
		}
		if !isRemoteWorkerTarget(&Worker{Machine: "node-r"}, "w1:p1@node-r") || !isRemoteWorkerTarget(nil, "w1:p1@node-r") {
			t.Fatal("expected machine or @ suffix pane to be classified as remote")
		}
		if isRemoteWorkerTarget(&Worker{PaneID: "w1:p1"}, "w1:p1") {
			t.Fatal("hub-local worker must be classified as local")
		}
	})

	t.Run("local-caps-at-2s-and-remote-survives-past-4s-tick", func(t *testing.T) {
		var localCalls atomic.Int32
		local := &raceTestMockNode{
			panes: []gcMockPane{{name: "a-local", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "s-loc", screen: testRemoteHardQuotaScreen}},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				if method == "pane.read" && params["source"] == "detection" {
					if localCalls.Add(1) == 1 {
						time.Sleep(2800 * time.Millisecond)
						return map[string]any{"read": map[string]any{"text": testRemoteHardQuotaScreen}}, nil, true
					}
					time.Sleep(1100 * time.Millisecond)
					return map[string]any{"read": map[string]any{"text": "Working\n"}}, nil, true
				}
				return nil, nil, false
			},
		}
		srv, sp := newRaceTestEnv(t, local)
		remote := &raceTestMockNode{
			panes: []gcMockPane{{name: "b-remote", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "working", sess: "s-rem", screen: testRemoteHardQuotaScreen}},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				if method == "pane.read" && params["source"] == "detection" {
					time.Sleep(3200 * time.Millisecond)
					return map[string]any{"read": map[string]any{"text": testRemoteHardQuotaScreen}}, nil, true
				}
				return nil, nil, false
			},
		}
		sp.mu.Lock()
		sp.st.Workers["a-local"] = &Worker{
			Name: "a-local", PaneID: "w1:p1", WorkspaceID: "w1", Kind: "claude",
			Session: "s-loc", Thread: mainThread, Status: workerStatusWorking, CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers["b-remote"] = newRemoteProbeWorker("b-remote", "node-r", "w2", "w2:p1", "s-rem", workerStatusWorking)
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, okJSONTransport())

		start := time.Now()
		sp.tickWorkers(t.Context(), false)
		if elapsed := time.Since(start); elapsed > 4000*time.Millisecond {
			t.Fatalf("local probe exceeded 2s budget without cutting off: %s", elapsed)
		}
		sp.mu.Lock()
		_, localPending := sp.authWallPending["a-local"]
		sp.workerTickCursor = ""
		sp.mu.Unlock()
		if localPending {
			t.Fatal("timed-out local probe unexpectedly recorded authWallPending")
		}
		sp.tickWorkers(t.Context(), false)
		sp.mu.Lock()
		_, remotePending := sp.authWallPending["b-remote"]
		sp.mu.Unlock()
		if !remotePending {
			t.Fatal("remote probe (3.2s after 1.1s sibling) failed to complete under 6s budget")
		}
	})

	t.Run("parent-deadline-cancels-remote-probe", func(t *testing.T) {
		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		var lastCalls atomic.Int32
		remote := &raceTestMockNode{
			panes: []gcMockPane{{name: "remote-cancel", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "done", sess: "sess-cancel", screen: "Done\n> "}},
		}
		sp.mu.Lock()
		sp.st.Workers["remote-cancel"] = newRemoteProbeWorker("remote-cancel", "node-r", "w1", "w1:p1", "sess-cancel", workerStatusWorking)
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/last") {
				lastCalls.Add(1)
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}))

		parentCtx, cancel := context.WithTimeout(t.Context(), 180*time.Millisecond)
		defer cancel()
		start := time.Now()
		sp.tickWorkers(parentCtx, false)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("remote probe ignored parent deadline: took %s", elapsed)
		}
		if lastCalls.Load() != 1 {
			t.Fatalf("/last calls = %d, want 1", lastCalls.Load())
		}
		sp.mu.Lock()
		st, ended := sp.st.Workers["remote-cancel"].Status, sp.st.Workers["remote-cancel"].Ended
		sp.mu.Unlock()
		if st != workerStatusWorking || ended {
			t.Fatalf("worker changed state on cancelled parent: status=%q ended=%v", st, ended)
		}
	})

	t.Run("folded-remote-name-gets-6s-budget", func(t *testing.T) {
		t.Parallel()
		longTracked := "remote-folded-tracked-worker-name-for-budget-check"
		longUntracked := "remote-folded-queued-worker-name-for-budget-check"
		foldedTracked := herdrAgentName(longTracked)
		foldedUntracked := herdrAgentName(longUntracked)
		if foldedTracked == longTracked || foldedUntracked == longUntracked {
			t.Fatalf("expected names to be folded: tracked=%q untracked=%q", foldedTracked, foldedUntracked)
		}
		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		var untrackedReadOK atomic.Bool
		remote := &raceTestMockNode{
			panes: []gcMockPane{
				{name: foldedTracked, paneID: "w3:p1", wsID: "w3", kind: "claude", status: "working", sess: "s-ft", screen: testRemoteHardQuotaScreen},
				{name: foldedUntracked, paneID: "w4:p1", wsID: "w4", kind: "claude", status: "idle", sess: "s-fu", screen: "Allow edit?\n> 1. Yes\n  2. No\nEnter to confirm"},
			},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				if method == "pane.read" && params["source"] == "detection" {
					time.Sleep(2500 * time.Millisecond)
					if params["pane_id"] == "w4:p1" {
						untrackedReadOK.Store(true)
						return map[string]any{"read": map[string]any{"text": "Allow edit?\n> 1. Yes\n  2. No\nEnter to confirm"}}, nil, true
					}
					return map[string]any{"read": map[string]any{"text": testRemoteHardQuotaScreen}}, nil, true
				}
				return nil, nil, false
			},
		}
		sp.mu.Lock()
		sp.st.Workers[longTracked] = &Worker{
			Name: longTracked, Kind: "claude", Thread: mainThread,
			Status: workerStatusWorking, CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, okJSONTransport())

		sp.tickWorkers(t.Context(), false)
		sp.mu.Lock()
		_, trackedPending := sp.authWallPending[longTracked]
		sp.mu.Unlock()
		if !trackedPending {
			t.Fatal("folded tracked remote worker did not complete 2.5s probe under 6s remote budget")
		}

		// Reset cursor and test the untracked plan.deliveries branch in its own tick
		// so the 4s local slice deadline cannot yield it after the first remote probe.
		sp.mu.Lock()
		delete(sp.st.Workers, longTracked)
		sp.workerTickCursor = ""
		sp.st.Triggers = append(sp.st.Triggers, &Trigger{
			ID: "trig-folded-untracked", Source: "router", Thread: mainThread, From: routerName,
			Text: "ping", At: time.Now(), Status: "queued", Targets: []string{longUntracked},
		})
		sp.mu.Unlock()
		sp.tickWorkers(t.Context(), false)
		if !untrackedReadOK.Load() {
			t.Fatal("folded untracked remote delivery did not reach 2.5s probe under 6s remote budget")
		}
	})
}

func TestRemoteSlowSettleOneShotDoneAutoHibernate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	local := &raceTestMockNode{}
	srv, sp := newRaceTestEnv(t, local)
	t.Cleanup(sp.cancelAllWorkerOneShotRetires)
	sp.st.Settings.AskPermissions = true
	sp.workerOneShotGrace = 30 * time.Millisecond
	sp.workerFlushGrace = 10 * time.Millisecond

	// Combined remote latency (~2.7s) exceeds the old 2s budget but stays well inside 6s.
	remote := &raceTestMockNode{
		panes: []gcMockPane{{name: "remote-done", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "done", sess: "sess-done", screen: "> \n"}},
		onCall: func(method string, _ map[string]any) (any, error, bool) {
			if method == "pane.read" {
				time.Sleep(1100 * time.Millisecond)
				return map[string]any{"read": map[string]any{"text": "> \n"}}, nil, true
			}
			return nil, nil, false
		},
	}
	now := time.Now()
	attachRemoteProbeMock(srv, "node-r", remote, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/last") {
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(1400 * time.Millisecond):
			}
			body := fmt.Sprintf(`{"text":"done","turn_id":"turn-done","started_at":%d,"has_transcript":true}`, now.UnixMilli())
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}))
	w := newRemoteProbeWorker("remote-done", "node-r", "w2", "w2:p1", "sess-done", workerStatusWorking)
	w.OneShot = true
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	if err := sp.reportWorkerWithOpts(w.Name, "", "all checks passed", true); err != nil {
		t.Fatalf("reportWorkerWithOpts: %v", err)
	}
	sp.tickWorkers(ctx, false)
	waitUntil(t, 4*time.Second, "remote oneshot auto-hibernated", func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		cur := sp.st.Workers[w.Name]
		return cur != nil && cur.Ended && !cur.Hibernating
	})
	sp.mu.Lock()
	got := cloneWorker(sp.st.Workers[w.Name])
	sp.mu.Unlock()
	if got.Status != workerStatusDone || got.Stopped || got.Session != "sess-done" {
		t.Fatalf("unexpected hibernated state: %+v", got)
	}
	remote.mu.Lock()
	closed := append([]string(nil), remote.closedWS...)
	remote.mu.Unlock()
	if len(closed) != 1 || closed[0] != "w2" {
		t.Fatalf("closed remote workspaces = %v, want [w2]", closed)
	}
}

func TestRemoteSlowFirstReadUsesSampleCompletionTime(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name         string
		status       string
		screen       string
		clearScreen  string
		run          func(sp *Super)
		expectKilled bool
	}{
		{
			name: "working", status: workerStatusWorking, screen: testRemoteHardQuotaScreen, clearScreen: "Working\n",
			run: func(sp *Super) { sp.tickWorkers(t.Context(), false) }, expectKilled: true,
		},
		{
			name: "starting", status: workerStatusStarting, screen: testRemoteHardQuotaScreen,
			run: func(sp *Super) { sp.tickWorkers(t.Context(), false) }, expectKilled: true,
		},
		{
			name: "recovery", status: workerStatusStarting, screen: testRemoteHardQuotaScreen,
			run: func(sp *Super) { sp.recoverStartingWorkersBatch(t.Context(), 16) }, expectKilled: true,
		},
		{
			name: "blocked", status: workerStatusBlocked, screen: testRemoteAuthWallScreen,
			run: func(sp *Super) { sp.tickWorkers(t.Context(), false) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			now := t0
			curScreen := tc.screen
			var slowFirst atomic.Bool
			slowFirst.Store(true)
			local := &raceTestMockNode{}
			srv, sp := newRaceTestEnv(t, local)
			sp.nowFn = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			sp.workerStartupSoftTimeout = 10 * time.Second
			remote := &raceTestMockNode{
				panes: []gcMockPane{{name: "wk-r", paneID: "w1:p1", wsID: "w1", kind: "claude", status: tc.status, sess: "s1", screen: tc.screen}},
				onCall: func(method string, params map[string]any) (any, error, bool) {
					if method == "pane.read" && params["source"] == "detection" {
						if slowFirst.CompareAndSwap(true, false) {
							mu.Lock()
							now = now.Add(4 * time.Second)
							mu.Unlock()
						}
						mu.Lock()
						txt := curScreen
						mu.Unlock()
						return map[string]any{"read": map[string]any{"text": txt}}, nil, true
					}
					return nil, nil, false
				},
			}
			w := newRemoteProbeWorker("wk-r", "node-r", "w1", "w1:p1", "s1", tc.status)
			w.CreatedAt = t0.Add(-15 * time.Second)
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			sp.mu.Unlock()
			attachRemoteProbeMock(srv, "node-r", remote, okJSONTransport())

			tc.run(sp)
			sp.mu.Lock()
			pend, ok := sp.authWallPending["wk-r"]
			sp.mu.Unlock()
			if !ok || !pend.firstAt.Equal(t0.Add(4*time.Second)) {
				t.Fatalf("%s firstAt = %v (ok=%v), want post-read %v", tc.name, pend.firstAt, ok, t0.Add(4*time.Second))
			}

			// +1s after read completion (5s after batch start): must NOT confirm yet.
			mu.Lock()
			now = t0.Add(5 * time.Second)
			mu.Unlock()
			tc.run(sp)
			sp.mu.Lock()
			endedMid := sp.st.Workers["wk-r"].Ended
			sp.mu.Unlock()
			if endedMid {
				t.Fatalf("%s confirmed prematurely from stale pre-read timestamp", tc.name)
			}

			if tc.clearScreen != "" {
				mu.Lock()
				curScreen = tc.clearScreen
				mu.Unlock()
				tc.run(sp)
				sp.mu.Lock()
				_, stillPending := sp.authWallPending["wk-r"]
				endedClear := sp.st.Workers["wk-r"].Ended
				sp.mu.Unlock()
				if stillPending || endedClear {
					t.Fatalf("%s transient 429 did not clear cleanly: pending=%v ended=%v", tc.name, stillPending, endedClear)
				}
				// Re-arm and verify persistent 429 confirms once >= 2.5s elapses.
				mu.Lock()
				curScreen = tc.screen
				now = t0.Add(6 * time.Second)
				mu.Unlock()
				tc.run(sp)
				mu.Lock()
				now = t0.Add(9 * time.Second)
				mu.Unlock()
				tc.run(sp)
			} else if tc.expectKilled {
				mu.Lock()
				now = t0.Add(7 * time.Second)
				mu.Unlock()
				tc.run(sp)
			}
			if tc.expectKilled {
				sp.mu.Lock()
				endedFinal := sp.st.Workers["wk-r"].Ended
				sp.mu.Unlock()
				if !endedFinal {
					t.Fatalf("%s did not confirm persistent error past 2.5s", tc.name)
				}
			}
		})
	}

	t.Run("synthetic-explicit-timestamps-ignore-advancing-clock", func(t *testing.T) {
		t.Parallel()

		t.Run("watchWorkerAt", func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			now := t0
			local := &raceTestMockNode{
				panes: []gcMockPane{{name: "wk-syn", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "s1", screen: testRemoteHardQuotaScreen}},
				onCall: func(method string, params map[string]any) (any, error, bool) {
					if method == "pane.read" && params["source"] == "detection" {
						mu.Lock()
						now = now.Add(5 * time.Second)
						mu.Unlock()
						return map[string]any{"read": map[string]any{"text": testRemoteHardQuotaScreen}}, nil, true
					}
					return nil, nil, false
				},
			}
			_, sp := newRaceTestEnv(t, local)
			sp.nowFn = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			sp.mu.Lock()
			sp.st.Workers["wk-syn"] = &Worker{
				Name: "wk-syn", PaneID: "w1:p1", WorkspaceID: "w1", Kind: "claude",
				Session: "s1", Thread: mainThread, Status: workerStatusWorking, CreatedAt: t0.Add(-time.Minute),
			}
			sp.mu.Unlock()
			live := map[string]liveAgent{"wk-syn": {Name: "wk-syn", Pane: "w1:p1", Kind: "claude", Status: "working"}}
			sp.watchdogAt(t.Context(), live, true, false, t0)
			sp.mu.Lock()
			pend, ok := sp.authWallPending["wk-syn"]
			sp.mu.Unlock()
			if !ok || !pend.firstAt.Equal(t0) {
				t.Fatalf("watchWorkerAt synthetic firstAt = %v (ok=%v), want exact %v", pend.firstAt, ok, t0)
			}
		})

		t.Run("processBlockedWorkersAt", func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			now := t0
			local := &raceTestMockNode{
				panes: []gcMockPane{{name: "wk-syn-blk", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "blocked", sess: "s1", screen: testRemoteAuthWallScreen}},
				onCall: func(method string, params map[string]any) (any, error, bool) {
					if method == "pane.read" && params["source"] == "detection" {
						mu.Lock()
						now = now.Add(5 * time.Second)
						mu.Unlock()
						return map[string]any{"read": map[string]any{"text": testRemoteAuthWallScreen}}, nil, true
					}
					return nil, nil, false
				},
			}
			_, sp := newRaceTestEnv(t, local)
			sp.nowFn = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			sp.mu.Lock()
			w := &Worker{
				Name: "wk-syn-blk", PaneID: "w1:p1", WorkspaceID: "w1", Kind: "claude",
				Session: "s1", Thread: mainThread, Status: workerStatusBlocked, CreatedAt: t0.Add(-time.Minute),
			}
			sp.st.Workers[w.Name] = w
			obs := sp.observeWorkerLocked(w)
			sp.mu.Unlock()
			plan := tickPlan{blockedAuthWorkers: []workerObservation{obs}}
			sp.processBlockedWorkers(t.Context(), &plan, t0)
			sp.mu.Lock()
			pend, ok := sp.authWallPending[w.Name]
			sp.mu.Unlock()
			if !ok || !pend.firstAt.Equal(t0) {
				t.Fatalf("processBlockedWorkersAt synthetic firstAt = %v (ok=%v), want exact %v", pend.firstAt, ok, t0)
			}
		})

		t.Run("checkStartingWorkerAt", func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			now := t0
			local := &raceTestMockNode{
				panes: []gcMockPane{{name: "wk-syn-start", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "starting", sess: "s1", screen: testRemoteHardQuotaScreen}},
				onCall: func(method string, params map[string]any) (any, error, bool) {
					if method == "pane.read" && params["source"] == "detection" {
						mu.Lock()
						now = now.Add(5 * time.Second)
						mu.Unlock()
						return map[string]any{"read": map[string]any{"text": testRemoteHardQuotaScreen}}, nil, true
					}
					return nil, nil, false
				},
			}
			_, sp := newRaceTestEnv(t, local)
			sp.nowFn = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			sp.workerStartupSoftTimeout = 10 * time.Second
			sp.mu.Lock()
			w := &Worker{
				Name: "wk-syn-start", PaneID: "w1:p1", WorkspaceID: "w1", Kind: "claude",
				Session: "s1", Thread: mainThread, Status: workerStatusStarting, CreatedAt: t0.Add(-15 * time.Second),
			}
			sp.st.Workers[w.Name] = w
			ref := sp.workerRefLocked(w)
			sp.mu.Unlock()
			live := map[string]liveAgent{w.Name: {Name: w.Name, Pane: "w1:p1", Kind: "claude", Status: "starting"}}
			sp.checkStartingWorker(t.Context(), ref, live, t0)
			sp.mu.Lock()
			pend, ok := sp.authWallPending[w.Name]
			sp.mu.Unlock()
			if !ok || !pend.firstAt.Equal(t0) {
				t.Fatalf("checkStartingWorkerAt synthetic firstAt = %v (ok=%v), want exact %v", pend.firstAt, ok, t0)
			}
		})
	})
}

func TestWorkerProbeExpiredLogRateLimitAndCleanup(t *testing.T) {
	// Not parallel: captures global log output briefly for the emit checks.
	var buf remoteTestLogBuffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	mkSuper := func() *Super {
		return &Super{st: &State{Workers: map[string]*Worker{}}}
	}
	addActive := func(sp *Super, name, pane string) workerRef {
		w := &Worker{Name: name, PaneID: pane, WorkspaceID: "w1", Status: workerStatusWorking, CreatedAt: t0.Add(-time.Minute)}
		sp.mu.Lock()
		sp.st.Workers[name] = w
		ref := sp.workerRefLocked(w)
		sp.mu.Unlock()
		return ref
	}

	sp1, sp2 := mkSuper(), mkSuper()
	ref1 := addActive(sp1, "wk-r", "w1:p1@node-r")
	refKeep := addActive(sp1, "wk-keep", "w2:p1@node-r")
	ref2 := addActive(sp2, "wk-r", "w1:p1@node-r")

	var nilSuper *Super
	nilSuper.logWorkerProbeExpired(ref1, "w1:p1", "settled", time.Second, t0)
	sp1.logWorkerProbeExpired(workerRef{}, "w1:p1", "settled", time.Second, t0)
	sp1.logWorkerProbeExpired(workerRef{name: "wk-untracked"}, "w9:p1@node-r", "screen_status", time.Second, t0)
	sp1.mu.Lock()
	_, untrackedStored := sp1.workerProbeExpiredAt["wk-untracked"]
	sp1.mu.Unlock()
	if untrackedStored || strings.Contains(buf.String(), "wk-untracked") {
		t.Fatalf("untracked target wrote throttle entry or logged: stored=%v output=%q", untrackedStored, buf.String())
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sp1.logWorkerProbeExpired(ref1, "w1:p1@node-r", "settled", 6100*time.Millisecond, t0)
		}()
	}
	wg.Wait()
	if cnt := strings.Count(buf.String(), "wk-r: settled probe expired"); cnt != 1 {
		t.Fatalf("concurrent emit count = %d, want 1; output=%q", cnt, buf.String())
	}

	sp1.logWorkerProbeExpired(ref1, "w1:p1@node-r", "settled", 6200*time.Millisecond, t0.Add(29*time.Second))
	if cnt := strings.Count(buf.String(), "wk-r: settled probe expired"); cnt != 1 {
		t.Fatalf("entry should stay rate-limited before 30s: count=%d", cnt)
	}

	sp1.logWorkerProbeExpired(ref1, "w1:p1@node-r", "watchdog", 6200*time.Millisecond, t0.Add(5*time.Second))
	if cnt := strings.Count(buf.String(), "wk-r: watchdog probe expired"); cnt != 1 {
		t.Fatalf("separate stage should not share throttle window: count=%d", cnt)
	}

	sp2.logWorkerProbeExpired(ref2, "w1:p1@node-r", "settled", 6200*time.Millisecond, t0.Add(5*time.Second))
	if cnt := strings.Count(buf.String(), "wk-r: settled probe expired"); cnt != 2 {
		t.Fatalf("separate Super instance should not share throttle state: count=%d", cnt)
	}

	sp1.logWorkerProbeExpired(ref1, "w1:p1@node-r", "settled", 6200*time.Millisecond, t0.Add(30*time.Second))
	if cnt := strings.Count(buf.String(), "wk-r: settled probe expired"); cnt != 3 {
		t.Fatalf("entry should be allowed again at 30s: count=%d", cnt)
	}

	sp1.logWorkerProbeExpired(refKeep, "w2:p1@node-r", "watchdog", 6200*time.Millisecond, t0.Add(30*time.Second))
	sp1.mu.Lock()
	sp1.clearWorkerEndedRuntimeLocked("wk-r")
	_, cleared := sp1.workerProbeExpiredAt["wk-r"]
	_, kept := sp1.workerProbeExpiredAt["wk-keep"]
	sp1.mu.Unlock()
	if cleared {
		t.Fatal("clearWorkerEndedRuntimeLocked did not remove wk-r throttle entries")
	}
	if !kept {
		t.Fatal("clearWorkerEndedRuntimeLocked removed unrelated wk-keep throttle entries")
	}

	sp1.logWorkerProbeExpired(ref1, "w1:p1@node-r", "settled", 6200*time.Millisecond, t0.Add(31*time.Second))
	if cnt := strings.Count(buf.String(), "wk-r: settled probe expired"); cnt != 4 {
		t.Fatalf("cleared worker should log immediately after cleanup: count=%d", cnt)
	}

	// Stopped/ended worker and stale generation must not re-populate cleared entries.
	spStop := mkSuper()
	refStop := addActive(spStop, "wk-stop", "w3:p1@node-r")
	spStop.mu.Lock()
	spStop.st.Workers["wk-stop"].Stopped = true
	spStop.st.Workers["wk-stop"].Ended = true
	spStop.clearWorkerEndedRuntimeLocked("wk-stop")
	spStop.mu.Unlock()
	spStop.logWorkerProbeExpired(refStop, "w3:p1@node-r", "watchdog", time.Second, t0.Add(32*time.Second))
	spStop.mu.Lock()
	_, stopStored := spStop.workerProbeExpiredAt["wk-stop"]
	spStop.mu.Unlock()
	if stopStored {
		t.Fatal("stopped worker re-populated workerProbeExpiredAt")
	}

	spGen := mkSuper()
	oldRef := addActive(spGen, "wk-gen", "w4:p1@node-r")
	spGen.mu.Lock()
	spGen.clearWorkerEndedRuntimeLocked("wk-gen")
	delete(spGen.st.Workers, "wk-gen")
	spGen.mu.Unlock()
	newRef := addActive(spGen, "wk-gen", "w5:p1@node-r")
	spGen.logWorkerProbeExpired(oldRef, "w4:p1@node-r", "watchdog", time.Second, t0.Add(33*time.Second))
	spGen.mu.Lock()
	_, staleStored := spGen.workerProbeExpiredAt["wk-gen"]
	spGen.mu.Unlock()
	if staleStored || strings.Contains(buf.String(), "wk-gen: watchdog probe expired") {
		t.Fatalf("stale generation populated throttle or logged: stored=%v output=%q", staleStored, buf.String())
	}
	spGen.logWorkerProbeExpired(newRef, "w5:p1@node-r", "watchdog", time.Second, t0.Add(34*time.Second))
	if cnt := strings.Count(buf.String(), "wk-gen: watchdog probe expired"); cnt != 1 {
		t.Fatalf("new generation first log count = %d, want 1; output=%q", cnt, buf.String())
	}

	// Active stop request (before final Stopped/Ended flags) must also skip backfill.
	spStopping := mkSuper()
	refStopping := addActive(spStopping, "wk-stopping", "w6:p1@node-r")
	spStopping.mu.Lock()
	spStopping.workerStops = map[string]*workerStop{"wk-stopping": {ref: refStopping}}
	spStopping.mu.Unlock()
	spStopping.logWorkerProbeExpired(refStopping, "w6:p1@node-r", "watchdog", time.Second, t0.Add(35*time.Second))
	spStopping.mu.Lock()
	_, stoppingStored := spStopping.workerProbeExpiredAt["wk-stopping"]
	spStopping.mu.Unlock()
	if stoppingStored {
		t.Fatal("worker with in-flight stop populated workerProbeExpiredAt")
	}
}

type toggleDeadlineCtx struct {
	context.Context
	expired atomic.Bool
}

func (c *toggleDeadlineCtx) Deadline() (time.Time, bool) {
	if c.expired.Load() {
		return time.Now().Add(-time.Millisecond), true
	}
	return time.Now().Add(time.Minute), true
}

func (c *toggleDeadlineCtx) Err() error { return c.Context.Err() }

type countdownDeadlineCtx struct {
	context.Context
	triggerAt atomic.Int32
	calls     atomic.Int32
	onExpire  func()
}

func (c *countdownDeadlineCtx) Deadline() (time.Time, bool) {
	n := c.calls.Add(1)
	if trig := c.triggerAt.Load(); trig > 0 && n >= trig {
		if n == trig && c.onExpire != nil {
			c.onExpire()
		}
		return time.Now().Add(-time.Millisecond), true
	}
	return time.Now().Add(time.Minute), true
}

func (c *countdownDeadlineCtx) Err() error { return c.Context.Err() }

func countWorkerTriggers(sp *Super, name, kind string) int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	n := 0
	for _, tr := range sp.st.Triggers {
		if tr != nil && tr.From == name && tr.Meta[triggerMetaKind] == kind {
			n++
		}
	}
	return n
}

func countEndedArchives(s *Server, name string) int {
	history.Lock()
	defer history.Unlock()
	s.loadHistory()
	n := 0
	for _, x := range history.list {
		if x != nil && x.Name == name && x.Session != "" {
			n++
		}
	}
	return n
}

func TestWorkerProbeExpiredControlFlowAndParentCancel(t *testing.T) {
	// Not parallel: captures global log output briefly for the emit checks.
	var buf remoteTestLogBuffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	t0 := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)

	t.Run("parent-cancel-during-watchdog-skips-log-and-throttle", func(t *testing.T) {
		parentCtx, parentCancel := context.WithCancel(t.Context())
		defer parentCancel()
		var cancelOnRead atomic.Bool
		cancelOnRead.Store(true)
		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		sp.nowFn = func() time.Time { return t0 }
		remote := &raceTestMockNode{
			panes: []gcMockPane{{name: "wk-wd-cancel", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "s1", screen: "Working\n"}},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				if method == "pane.read" && params["source"] == "detection" {
					if cancelOnRead.CompareAndSwap(true, false) {
						parentCancel()
						return nil, context.Canceled, true
					}
					return nil, context.DeadlineExceeded, true
				}
				return nil, nil, false
			},
		}
		w := newRemoteProbeWorker("wk-wd-cancel", "node-r", "w1", "w1:p1", "s1", workerStatusWorking)
		w.CreatedAt = t0.Add(-time.Minute)
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, okJSONTransport())

		live := map[string]liveAgent{w.Name: {Name: w.Name, Pane: w.PaneID, Kind: "claude", Status: "working", Session: "s1"}}
		byPane := map[string]liveAgent{w.PaneID: live[w.Name]}
		answered := map[string]bool{"node-r": true}

		sp.tickWorker(parentCtx, parentCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
		if strings.Contains(buf.String(), "wk-wd-cancel: watchdog probe expired") {
			t.Fatalf("unexpected watchdog probe-expired log on parent cancel: %q", buf.String())
		}
		sp.mu.Lock()
		_, throttled := sp.workerProbeExpiredAt[w.Name]
		sp.mu.Unlock()
		if throttled {
			t.Fatal("parent cancellation unexpectedly consumed the 30s throttle window")
		}

		wdCtx := &toggleDeadlineCtx{Context: t.Context()}
		remote.mu.Lock()
		remote.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "pane.read" && params["source"] == "detection" {
				wdCtx.expired.Store(true)
				return nil, context.DeadlineExceeded, true
			}
			return nil, nil, false
		}
		remote.mu.Unlock()
		sp.tickWorker(t.Context(), wdCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
		if cnt := strings.Count(buf.String(), "wk-wd-cancel: watchdog probe expired"); cnt != 1 {
			t.Fatalf("watchdog probe-expired log count = %d, want 1; output=%q", cnt, buf.String())
		}
	})

	t.Run("parent-cancel-during-blocked-and-tick-io-skips-log-and-throttle", func(t *testing.T) {
		// Blocked stage: cancel parent during pane.read, then verify subsequent probe expiry logs.
		blkParent, blkCancel := context.WithCancel(t.Context())
		defer blkCancel()
		var cancelBlk atomic.Bool
		cancelBlk.Store(true)
		blkCtx1 := &toggleDeadlineCtx{Context: blkParent}
		blkCtx2 := &toggleDeadlineCtx{Context: t.Context()}
		var curBlkCtx atomic.Pointer[toggleDeadlineCtx]
		curBlkCtx.Store(blkCtx1)
		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		sp.nowFn = func() time.Time { return t0 }
		remote := &raceTestMockNode{
			panes: []gcMockPane{
				{name: "wk-blk-cancel", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "blocked", sess: "s1", screen: "Allow?\n"},
				{name: "wk-io-cancel", paneID: "w2:p1", wsID: "w2", kind: "claude", status: "done", sess: "s2", screen: "> \n"},
			},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				if method == "pane.read" && params["source"] == "detection" {
					if params["pane_id"] == "w2:p1" {
						return map[string]any{"read": map[string]any{"text": "> \n"}}, nil, true
					}
					curBlkCtx.Load().expired.Store(true)
					if cancelBlk.CompareAndSwap(true, false) {
						blkCancel()
						return nil, context.Canceled, true
					}
					return nil, context.DeadlineExceeded, true
				}
				return nil, nil, false
			},
		}
		wb := newRemoteProbeWorker("wk-blk-cancel", "node-r", "w1", "w1:p1", "s1", workerStatusBlocked)
		wb.CreatedAt = t0.Add(-time.Minute)
		ws := newRemoteProbeWorker("wk-io-cancel", "node-r", "w2", "w2:p1", "s2", workerStatusWorking)
		ws.CreatedAt = t0.Add(-time.Minute)
		sp.mu.Lock()
		sp.st.Workers[wb.Name] = wb
		sp.st.Workers[ws.Name] = ws
		sp.mu.Unlock()
		var cancelIO atomic.Bool
		cancelIO.Store(true)
		ioParent, ioCancel := context.WithCancel(t.Context())
		defer ioCancel()
		ioCtx1 := &toggleDeadlineCtx{Context: ioParent}
		ioCtx2 := &toggleDeadlineCtx{Context: t.Context()}
		var curIOCtx atomic.Pointer[toggleDeadlineCtx]
		curIOCtx.Store(ioCtx1)
		attachRemoteProbeMock(srv, "node-r", remote, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/last") {
				curIOCtx.Load().expired.Store(true)
				if cancelIO.CompareAndSwap(true, false) {
					ioCancel()
					return nil, context.Canceled
				}
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}))

		blkLive := map[string]liveAgent{wb.Name: {Name: wb.Name, Pane: wb.PaneID, Kind: "claude", Status: "blocked", Session: "s1"}}
		blkByPane := map[string]liveAgent{wb.PaneID: blkLive[wb.Name]}
		answered := map[string]bool{"node-r": true}
		sp.tickWorker(blkParent, blkCtx1, wb.Name, blkLive, blkByPane, answered, nil, false, t0, t0)
		if strings.Contains(buf.String(), "wk-blk-cancel: blocked probe expired") {
			t.Fatalf("unexpected blocked log on parent cancel: %q", buf.String())
		}
		sp.mu.Lock()
		_, blkThrottled := sp.workerProbeExpiredAt[wb.Name]
		sp.mu.Unlock()
		if blkThrottled {
			t.Fatal("blocked parent cancel consumed throttle window")
		}
		curBlkCtx.Store(blkCtx2)
		sp.tickWorker(t.Context(), blkCtx2, wb.Name, blkLive, blkByPane, answered, nil, false, t0, t0)
		if cnt := strings.Count(buf.String(), "wk-blk-cancel: blocked probe expired"); cnt != 1 {
			t.Fatalf("blocked probe-expired log count after parent cancel = %d, want 1; output=%q", cnt, buf.String())
		}

		ioLive := map[string]liveAgent{ws.Name: {Name: ws.Name, Pane: ws.PaneID, Kind: "claude", Status: "done", Session: "s2"}}
		ioByPane := map[string]liveAgent{ws.PaneID: ioLive[ws.Name]}
		sp.tickWorker(ioParent, ioCtx1, ws.Name, ioLive, ioByPane, answered, nil, false, t0, t0)
		if strings.Contains(buf.String(), "wk-io-cancel: settled probe expired") {
			t.Fatalf("unexpected settled log on parent cancel: %q", buf.String())
		}
		sp.mu.Lock()
		_, ioThrottled := sp.workerProbeExpiredAt[ws.Name]
		sp.mu.Unlock()
		if ioThrottled {
			t.Fatal("settled parent cancel consumed throttle window")
		}
		curIOCtx.Store(ioCtx2)
		sp.tickWorker(t.Context(), ioCtx2, ws.Name, ioLive, ioByPane, answered, nil, false, t0, t0)
		if cnt := strings.Count(buf.String(), "wk-io-cancel: settled probe expired"); cnt != 1 {
			t.Fatalf("settled probe-expired log count after parent cancel = %d, want 1; output=%q", cnt, buf.String())
		}
	})

	t.Run("blocked-expiry-logs-blocked-and-returns-before-tick-io", func(t *testing.T) {
		var processInfoCalls atomic.Int32
		var paneReadCalls atomic.Int32
		probeCtx := &toggleDeadlineCtx{Context: t.Context()}
		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		sp.nowFn = func() time.Time { return t0 }
		sp.st.Settings.AskPermissions = false
		remote := &raceTestMockNode{
			panes: []gcMockPane{{name: "wk-blk-exp", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "blocked", sess: "s1", screen: "Allow?\n"}},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				if method == "pane.process_info" {
					processInfoCalls.Add(1)
					return map[string]any{"pid": 123, "argv": []string{"claude"}}, nil, true
				}
				if method == "pane.read" && params["source"] == "detection" {
					paneReadCalls.Add(1)
					probeCtx.expired.Store(true)
					return nil, context.DeadlineExceeded, true
				}
				return nil, nil, false
			},
		}
		w := newRemoteProbeWorker("wk-blk-exp", "node-r", "w1", "w1:p1", "s1", workerStatusBlocked)
		w.CreatedAt = t0.Add(-time.Minute)
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.workerPendingAck[w.Name] = pendingWorkerDelivery{deliveredAt: t0.Add(-time.Minute), paneID: w.PaneID, prompt: "ping"}
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, okJSONTransport())

		live := map[string]liveAgent{w.Name: {Name: w.Name, Pane: w.PaneID, Kind: "claude", Status: "blocked", Session: "s1"}}
		byPane := map[string]liveAgent{w.PaneID: live[w.Name]}
		answered := map[string]bool{"node-r": true}

		sp.tickWorker(t.Context(), probeCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
		if cnt := strings.Count(buf.String(), "wk-blk-exp: blocked probe expired"); cnt != 1 {
			t.Fatalf("blocked probe-expired log count = %d, want 1; output=%q", cnt, buf.String())
		}
		if processInfoCalls.Load() != 0 || paneReadCalls.Load() != 1 {
			t.Fatalf("tickWorker continued after blocked expiry: processInfo=%d paneRead=%d", processInfoCalls.Load(), paneReadCalls.Load())
		}
	})

	t.Run("tick-io-expiry-with-nil-ctx-err-returns-immediately", func(t *testing.T) {
		var processInfoCalls atomic.Int32
		var paneReadCalls atomic.Int32
		probeCtx := &toggleDeadlineCtx{Context: t.Context()}
		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		sp.nowFn = func() time.Time { return t0 }
		sp.st.Settings.AskPermissions = false
		remote := &raceTestMockNode{
			panes: []gcMockPane{{name: "wk-io-exp", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "done", sess: "s1", screen: "> \n"}},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				if method == "pane.process_info" {
					processInfoCalls.Add(1)
					return map[string]any{"pid": 123, "argv": []string{"claude"}}, nil, true
				}
				if method == "pane.read" && params["source"] == "detection" {
					if paneReadCalls.Add(1) == 1 {
						return map[string]any{"read": map[string]any{"text": "> \n"}}, nil, true
					}
					probeCtx.expired.Store(true)
					return map[string]any{"read": map[string]any{"text": "> \n"}}, nil, true
				}
				return nil, nil, false
			},
		}
		w := newRemoteProbeWorker("wk-io-exp", "node-r", "w1", "w1:p1", "s1", workerStatusWorking)
		w.CreatedAt = t0.Add(-time.Minute)
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/last") {
				probeCtx.expired.Store(true)
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}))

		live := map[string]liveAgent{w.Name: {Name: w.Name, Pane: w.PaneID, Kind: "claude", Status: "done", Session: "s1"}}
		byPane := map[string]liveAgent{w.PaneID: live[w.Name]}
		answered := map[string]bool{"node-r": true}

		sp.tickWorker(t.Context(), probeCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
		if !probeCtx.expired.Load() {
			t.Fatal("expected runWorkerTickIO path to expire probeCtx")
		}
		if cnt := strings.Count(buf.String(), "wk-io-exp: settled probe expired"); cnt != 1 {
			t.Fatalf("settled probe-expired log count = %d, want 1; output=%q", cnt, buf.String())
		}
		if processInfoCalls.Load() != 0 {
			t.Fatalf("tickWorker fell through after runWorkerTickIO expiry: processInfo=%d", processInfoCalls.Load())
		}
	})

	t.Run("parent-short-deadline-with-nil-err-skips-log-and-throttle", func(t *testing.T) {
		parentCtx := &toggleDeadlineCtx{Context: t.Context()}
		probeCtx := &toggleDeadlineCtx{Context: parentCtx}
		var expireBoth atomic.Bool
		expireBoth.Store(true)
		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		sp.nowFn = func() time.Time { return t0 }
		remote := &raceTestMockNode{
			panes: []gcMockPane{{name: "wk-par-dl", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "s1", screen: "Working\n"}},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				if method == "pane.read" && params["source"] == "detection" {
					if expireBoth.CompareAndSwap(true, false) {
						parentCtx.expired.Store(true)
					}
					probeCtx.expired.Store(true)
					return nil, context.DeadlineExceeded, true
				}
				return nil, nil, false
			},
		}
		w := newRemoteProbeWorker("wk-par-dl", "node-r", "w1", "w1:p1", "s1", workerStatusWorking)
		w.CreatedAt = t0.Add(-time.Minute)
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, okJSONTransport())

		live := map[string]liveAgent{w.Name: {Name: w.Name, Pane: w.PaneID, Kind: "claude", Status: "working", Session: "s1"}}
		byPane := map[string]liveAgent{w.PaneID: live[w.Name]}
		answered := map[string]bool{"node-r": true}

		sp.tickWorker(parentCtx, probeCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
		if strings.Contains(buf.String(), "wk-par-dl: watchdog probe expired") {
			t.Fatalf("parent deadline with nil Err emitted spurious probe-expired log: %q", buf.String())
		}
		sp.mu.Lock()
		_, throttled := sp.workerProbeExpiredAt[w.Name]
		sp.mu.Unlock()
		if throttled {
			t.Fatal("parent deadline with nil Err consumed 30s throttle window")
		}

		// Live parent with expired child probe must still log once.
		probeCtx2 := &toggleDeadlineCtx{Context: t.Context()}
		probeCtx = probeCtx2
		remote.mu.Lock()
		remote.onCall = func(method string, params map[string]any) (any, error, bool) {
			if method == "pane.read" && params["source"] == "detection" {
				probeCtx2.expired.Store(true)
				return nil, context.DeadlineExceeded, true
			}
			return nil, nil, false
		}
		remote.mu.Unlock()
		sp.tickWorker(t.Context(), probeCtx2, w.Name, live, byPane, answered, nil, false, t0, t0)
		if cnt := strings.Count(buf.String(), "wk-par-dl: watchdog probe expired"); cnt != 1 {
			t.Fatalf("watchdog log count after live parent retry = %d, want 1; output=%q", cnt, buf.String())
		}
	})

	t.Run("first-blocked-saveNames-expiry-and-cancel-keep-router-trigger", func(t *testing.T) {
		for _, mode := range []string{"budget-expired", "parent-canceled"} {
			t.Run(mode, func(t *testing.T) {
				longName := "remote-first-blocked-" + mode + "-worker-name"
				folded := herdrAgentName(longName)
				if folded == longName {
					t.Fatalf("expected folded name for %q", longName)
				}
				var readCalls atomic.Int32
				var lastCalls atomic.Int32
				var processInfoCalls atomic.Int32
				var saveFired atomic.Bool

				parentCtx, parentCancel := context.WithCancel(t.Context())
				defer parentCancel()
				probeCtx := &toggleDeadlineCtx{Context: parentCtx}

				local := &raceTestMockNode{}
				srv, sp := newRaceTestEnv(t, local)
				sp.nowFn = func() time.Time { return t0 }
				sp.st.Settings.AskPermissions = true
				srv.herdr.LoadNames(map[string]string{}, func(map[string]string) {
					if saveFired.CompareAndSwap(true, false) {
						if mode == "budget-expired" {
							probeCtx.expired.Store(true)
						} else {
							parentCancel()
						}
					}
				})
				saveFired.Store(true)

				remote := &raceTestMockNode{
					panes: []gcMockPane{{name: folded, paneID: "w1:p1", wsID: "w1", kind: "claude", status: "blocked", sess: "s1", screen: "Allow?\n"}},
					onCall: func(method string, params map[string]any) (any, error, bool) {
						switch method {
						case "pane.read":
							readCalls.Add(1)
							return map[string]any{"read": map[string]any{"text": "Allow?\n"}}, nil, true
						case "pane.process_info":
							processInfoCalls.Add(1)
							return map[string]any{"pid": 123, "argv": []string{"claude"}}, nil, true
						}
						return nil, nil, false
					},
				}
				w := newRemoteProbeWorker(longName, "node-r", "w1", "w1:p1", "s1", workerStatusWorking)
				w.CreatedAt = t0.Add(-time.Minute)
				sp.mu.Lock()
				sp.st.Workers[w.Name] = w
				sp.mu.Unlock()
				attachRemoteProbeMock(srv, "node-r", remote, roundTripFunc(func(req *http.Request) (*http.Response, error) {
					if strings.HasSuffix(req.URL.Path, "/last") {
						lastCalls.Add(1)
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				}))

				live := map[string]liveAgent{folded: {Name: folded, Pane: w.PaneID, Kind: "claude", Status: "blocked", Session: "s1"}}
				byPane := map[string]liveAgent{w.PaneID: live[folded]}
				answered := map[string]bool{"node-r": true}

				sp.tickWorker(parentCtx, probeCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
				if saveFired.Load() {
					t.Fatal("expected Remember/saveNames callback to fire on folded first-blocked transition")
				}
				sp.mu.Lock()
				gotStatus := sp.st.Workers[w.Name].Status
				sp.mu.Unlock()
				if gotStatus != workerStatusBlocked {
					t.Fatalf("status = %q, want blocked", gotStatus)
				}
				if got := countWorkerTriggers(sp, w.Name, workerTriggerBlocked); got != 1 {
					t.Fatalf("round 1 blocked triggers = %d, want 1", got)
				}
				if lastCalls.Load() == 0 {
					t.Fatalf("first-blocked transition did not enter runWorkerTickIO/workerSettled: read=%d last=%d", readCalls.Load(), lastCalls.Load())
				}
				if processInfoCalls.Load() != 0 {
					t.Fatalf("tickWorker continued after runWorkerTickIO expiry: processInfo=%d", processInfoCalls.Load())
				}
				// Note: when probeCtx is already expired (or parent is canceled)
				// before workerSettled runs, herdrConn.callOnce rejects pane.read
				// locally via SetDeadline/cancellation (readCalls == 0), while
				// pre-existing workerSettled still commits the blocked notification.
				if gotLog := strings.Count(buf.String(), longName+": blocked probe expired"); gotLog != 0 {
					t.Fatalf("blocked probe-expired logs = %d, want 0; output=%q", gotLog, buf.String())
				}
				wantSettledLog := 0
				if mode == "budget-expired" {
					wantSettledLog = 1
				}
				if gotLog := strings.Count(buf.String(), longName+": settled probe expired"); gotLog != wantSettledLog {
					t.Fatalf("settled probe-expired logs = %d, want %d; output=%q", gotLog, wantSettledLog, buf.String())
				}

				// Follow-up normal ticks must keep exactly 1 Router blocked trigger.
				for round := 2; round <= 3; round++ {
					sp.tickWorker(t.Context(), t.Context(), w.Name, live, byPane, answered, nil, false, t0.Add(time.Duration(round)*time.Second), t0.Add(time.Duration(round)*time.Second))
					if got := countWorkerTriggers(sp, w.Name, workerTriggerBlocked); got != 1 {
						t.Fatalf("round %d blocked triggers = %d, want 1", round, got)
					}
				}
			})
		}
	})

	t.Run("first-blocked-quota-screen-expiry-preserves-screen-first", func(t *testing.T) {
		longName := "remote-first-blocked-quota-screen-worker-name"
		folded := herdrAgentName(longName)
		if folded == longName {
			t.Fatalf("expected folded name for %q", longName)
		}
		var readCalls atomic.Int32
		var processInfoCalls atomic.Int32
		probeCtx := &toggleDeadlineCtx{Context: t.Context()}

		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		sp.nowFn = func() time.Time { return t0 }
		sp.st.Settings.AskPermissions = true

		remote := &raceTestMockNode{
			panes: []gcMockPane{{name: folded, paneID: "w1:p1", wsID: "w1", kind: "agy", status: "blocked", sess: "s1", screen: agyQuotaLimitMenuScreen}},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				switch method {
				case "pane.read":
					// Expire after workerSettled receives the screen so the
					// quota screen-first check runs and tickWorker stops right
					// after runWorkerTickIO without emitting a "blocked" log.
					if readCalls.Add(1) == 1 {
						probeCtx.expired.Store(true)
					}
					return map[string]any{"read": map[string]any{"text": agyQuotaLimitMenuScreen}}, nil, true
				case "pane.process_info":
					processInfoCalls.Add(1)
					return map[string]any{"pid": 123, "argv": []string{"agy"}}, nil, true
				}
				return nil, nil, false
			},
		}
		w := newRemoteProbeWorker(longName, "node-r", "w1", "w1:p1", "s1", workerStatusWorking)
		w.Kind = "agy"
		w.CreatedAt = t0.Add(-time.Minute)
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, okJSONTransport())

		live := map[string]liveAgent{folded: {Name: folded, Pane: w.PaneID, Kind: "agy", Status: "blocked", Session: "s1"}}
		byPane := map[string]liveAgent{w.PaneID: live[folded]}
		answered := map[string]bool{"node-r": true}

		sp.tickWorker(t.Context(), probeCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
		if readCalls.Load() == 0 {
			t.Fatal("first-blocked quota transition skipped workerSettled screen inspection")
		}
		if processInfoCalls.Load() != 0 {
			t.Fatalf("tickWorker continued after runWorkerTickIO expiry: processInfo=%d", processInfoCalls.Load())
		}
		sp.mu.Lock()
		gotStatus := sp.st.Workers[w.Name].Status
		sp.mu.Unlock()
		if gotStatus != workerStatusError {
			t.Fatalf("status = %q, want error", gotStatus)
		}
		if got := countWorkerTriggers(sp, w.Name, workerTriggerBlocked); got != 0 {
			t.Fatalf("quota dialog leaked %d blocked triggers, want 0", got)
		}
		if gotLog := strings.Count(buf.String(), longName+": blocked probe expired"); gotLog != 0 {
			t.Fatalf("blocked probe-expired logs = %d, want 0; output=%q", gotLog, buf.String())
		}
		if gotLog := strings.Count(buf.String(), longName+": settled probe expired"); gotLog != 1 {
			t.Fatalf("settled probe-expired logs = %d, want 1; output=%q", gotLog, buf.String())
		}
	})

	t.Run("working-to-done-saveNames-expiry-skips-blocked-log-and-enters-tick-io", func(t *testing.T) {
		longName := "remote-working-to-done-save-names-worker-name"
		folded := herdrAgentName(longName)
		if folded == longName {
			t.Fatalf("expected folded name for %q", longName)
		}
		var readCalls atomic.Int32
		var lastCalls atomic.Int32
		var processInfoCalls atomic.Int32
		var saveFired atomic.Bool
		probeCtx := &toggleDeadlineCtx{Context: t.Context()}

		local := &raceTestMockNode{}
		srv, sp := newRaceTestEnv(t, local)
		sp.nowFn = func() time.Time { return t0 }
		sp.st.Settings.AskPermissions = true
		srv.herdr.LoadNames(map[string]string{}, func(map[string]string) {
			if saveFired.CompareAndSwap(true, false) {
				probeCtx.expired.Store(true)
			}
		})
		saveFired.Store(true)

		remote := &raceTestMockNode{
			panes: []gcMockPane{{name: folded, paneID: "w1:p1", wsID: "w1", kind: "claude", status: "done", sess: "s1", screen: "> \n"}},
			onCall: func(method string, params map[string]any) (any, error, bool) {
				switch method {
				case "pane.read":
					readCalls.Add(1)
					return map[string]any{"read": map[string]any{"text": "> \n"}}, nil, true
				case "pane.process_info":
					processInfoCalls.Add(1)
					return map[string]any{"pid": 123, "argv": []string{"claude"}}, nil, true
				}
				return nil, nil, false
			},
		}
		w := newRemoteProbeWorker(longName, "node-r", "w1", "w1:p1", "s1", workerStatusWorking)
		w.CreatedAt = t0.Add(-time.Minute)
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()
		attachRemoteProbeMock(srv, "node-r", remote, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/last") {
				lastCalls.Add(1)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}))

		live := map[string]liveAgent{folded: {Name: folded, Pane: w.PaneID, Kind: "claude", Status: "done", Session: "s1"}}
		byPane := map[string]liveAgent{w.PaneID: live[folded]}
		answered := map[string]bool{"node-r": true}

		sp.tickWorker(t.Context(), probeCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
		if saveFired.Load() {
			t.Fatal("expected Remember/saveNames callback to fire on folded working->done transition")
		}
		if readCalls.Load() == 0 && lastCalls.Load() == 0 {
			t.Fatal("working->done transition did not enter runWorkerTickIO")
		}
		if processInfoCalls.Load() != 0 {
			t.Fatalf("tickWorker continued after runWorkerTickIO expiry: processInfo=%d", processInfoCalls.Load())
		}
		sp.mu.Lock()
		gotStatus := sp.st.Workers[w.Name].Status
		sp.mu.Unlock()
		if gotStatus != workerStatusWorking {
			t.Fatalf("status = %q, want working (expired ctx must not settle)", gotStatus)
		}
		if gotLog := strings.Count(buf.String(), longName+": blocked probe expired"); gotLog != 0 {
			t.Fatalf("blocked probe-expired logs = %d, want 0; output=%q", gotLog, buf.String())
		}
		if gotLog := strings.Count(buf.String(), longName+": settled probe expired"); gotLog != 1 {
			t.Fatalf("settled probe-expired logs = %d, want 1; output=%q", gotLog, buf.String())
		}
	})

	t.Run("gone-transition-expiry-and-cancel-archive-once", func(t *testing.T) {
		for _, mode := range []string{"probe-expired", "parent-canceled"} {
			t.Run(mode, func(t *testing.T) {
				name := "wk-gone-" + mode
				sess := "sess-gone-" + mode
				parentCtx, parentCancel := context.WithCancel(t.Context())
				defer parentCancel()
				probeCtx := &countdownDeadlineCtx{Context: parentCtx}
				probeCtx.triggerAt.Store(2)
				if mode == "parent-canceled" {
					probeCtx.onExpire = parentCancel
				}

				local := &raceTestMockNode{}
				srv, sp := newRaceTestEnv(t, local)
				sp.nowFn = func() time.Time { return t0 }
				w := newRemoteProbeWorker(name, "node-r", "w1", "w1:p1", sess, workerStatusWorking)
				w.CreatedAt = t0.Add(-time.Minute)
				sp.mu.Lock()
				sp.st.Workers[w.Name] = w
				sp.workerMissed[w.Name] = workerMissThreshold - 1
				sp.mu.Unlock()
				remote := &raceTestMockNode{}
				attachRemoteProbeMock(srv, "node-r", remote, okJSONTransport())

				live := map[string]liveAgent{}
				byPane := map[string]liveAgent{}
				answered := map[string]bool{"node-r": true}

				sp.tickWorker(parentCtx, probeCtx, w.Name, live, byPane, answered, nil, false, t0, t0)
				if got := countEndedArchives(srv, name); got != 1 {
					t.Fatalf("round 1 archive count = %d, want 1", got)
				}
				if end := srv.findEndedByName(name); end == nil || end.Session != sess {
					t.Fatalf("findEndedByName(%q) = %+v, want session %q", name, end, sess)
				}
				sp.mu.Lock()
				_, throttled := sp.workerProbeExpiredAt[name]
				sp.mu.Unlock()
				if throttled {
					t.Fatal("ended gone worker should not backfill workerProbeExpiredAt")
				}
				if gotLog := strings.Count(buf.String(), name+": blocked probe expired"); gotLog != 0 {
					t.Fatalf("gone transition logged blocked probe expired %d times, want 0; output=%q", gotLog, buf.String())
				}

				// Follow-up normal tick must not duplicate the archive.
				sp.tickWorker(t.Context(), t.Context(), w.Name, live, byPane, answered, nil, false, t0.Add(2*time.Second), t0.Add(2*time.Second))
				if got := countEndedArchives(srv, name); got != 1 {
					t.Fatalf("round 2 archive count = %d, want 1", got)
				}
			})
		}
	})
}
