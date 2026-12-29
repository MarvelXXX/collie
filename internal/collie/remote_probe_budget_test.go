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
	"weak"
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
		if workerProbeExpiredLogInterval != 30*time.Second || workerProbeExpiredLogMaxKeys != 512 {
			t.Fatalf("throttle: interval=%s maxKeys=%d", workerProbeExpiredLogInterval, workerProbeExpiredLogMaxKeys)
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
		if elapsed := time.Since(start); elapsed > 2650*time.Millisecond {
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

	t.Run("synthetic-watchdogAt-preserves-explicit-timestamp", func(t *testing.T) {
		t.Parallel()
		local := &raceTestMockNode{
			panes: []gcMockPane{{name: "wk-syn", paneID: "w1:p1", wsID: "w1", kind: "claude", status: "working", sess: "s1", screen: testRemoteHardQuotaScreen}},
		}
		_, sp := newRaceTestEnv(t, local)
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
			t.Fatalf("synthetic firstAt = %v (ok=%v), want exact %v", pend.firstAt, ok, t0)
		}
	})
}

func TestWorkerProbeExpiredLogRateLimitAndSweep(t *testing.T) {
	// Not parallel: captures global log output briefly for the emit check.
	var tr workerProbeExpiredTracker
	sp1, sp2 := &Super{}, &Super{}
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	var allowed atomic.Int32
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if tr.allow(workerProbeExpiredKey{sp: weak.Make(sp1), name: "wk-r", stage: "settled"}, t0) {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 1 {
		t.Fatalf("concurrent allow count = %d, want 1", allowed.Load())
	}
	if tr.allow(workerProbeExpiredKey{sp: weak.Make(sp1), name: "wk-r", stage: "settled"}, t0.Add(29*time.Second)) {
		t.Fatal("entry should stay rate-limited before 30s")
	}
	if !tr.allow(workerProbeExpiredKey{sp: weak.Make(sp2), name: "wk-r", stage: "settled"}, t0.Add(5*time.Second)) {
		t.Fatal("separate Super instance should not share throttle state")
	}
	if !tr.allow(workerProbeExpiredKey{sp: weak.Make(sp1), name: "wk-r", stage: "settled"}, t0.Add(30*time.Second)) {
		t.Fatal("entry should be allowed again at 30s")
	}

	var sweep workerProbeExpiredTracker
	for i := 0; i < workerProbeExpiredLogMaxKeys; i++ {
		sweep.allow(workerProbeExpiredKey{sp: weak.Make(sp1), name: fmt.Sprintf("old-%d", i), stage: "watchdog"}, t0)
	}
	sweep.allow(workerProbeExpiredKey{sp: weak.Make(sp1), name: "fresh", stage: "watchdog"}, t0.Add(workerProbeExpiredLogInterval+time.Second))
	sweep.mu.Lock()
	gotLen := len(sweep.last)
	sweep.mu.Unlock()
	if gotLen != 1 {
		t.Fatalf("post-sweep map len = %d, want 1", gotLen)
	}

	var buf remoteTestLogBuffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	sp1.logWorkerProbeExpired("wk-log", "w1:p1@node-r", "settled", 6100*time.Millisecond, t0)
	sp1.logWorkerProbeExpired("wk-log", "w1:p1@node-r", "settled", 6200*time.Millisecond, t0.Add(10*time.Second))
	if cnt := strings.Count(buf.String(), "wk-log: settled probe expired"); cnt != 1 {
		t.Fatalf("log count = %d, want 1; output=%q", cnt, buf.String())
	}
}
