package collie

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgyQueuedFollowUpScreenClassifier(t *testing.T) {
	t.Parallel()

	const divider = "───────────────────────────────────────────────────────────────────────────────────────────────────────────────────────"

	sevenStepQueued := strings.Join([]string{
		"⣟ 2/7 steps · DOM snapshot reconciliation requires tracking previous lane orders... 1m 10s",
		"  ⎿  ✓ Measure baseline performance metrics",
		"     ✓ Optimize backend CPU and payload",
		"     ● Optimize frontend rendering and FLIP",
		"     ● Implement UX improvements",
		"     ○ Run full unit and E2E tests",
		"     ○ Measure post-fix performance comparison",
		"     ○ Commit and update plugin",
		"▸ Follow-up (ref #t101):... (alt+m to send immediately)",
		divider,
		">",
		divider,
		"  Press up to edit queued messages                                                                   Gemini Neon · high",
	}, "\n")

	tenStepQueued := strings.Join([]string{
		"⣟ 3/10 steps · Generating patch for scheduler and worker pool... 45s",
		"  ⎿  ✓ Step 1",
		"     ✓ Step 2",
		"     ✓ Step 3",
		"     ● Step 4",
		"     ○ Step 5",
		"     ○ Step 6",
		"     ○ Step 7",
		"     ○ Step 8",
		"     ○ Step 9",
		"     ○ Step 10",
		"▸ Follow-up (ref #t102): verify edge cases... (alt+m to send immediately)",
		divider,
		">",
		divider,
		"  Press up to edit queued messages                                                                   Gemini Neon · high",
	}, "\n")

	stackedFollowUpsLongSteps := strings.Join([]string{
		"⣟ 4/10 steps · Running checks... 20s",
		"  ⎿  ✓ Step 1",
		"     ✓ Step 2",
		"     ✓ Step 3",
		"     ● Step 4",
		"     ○ Step 5",
		"     ○ Step 6",
		"     ○ Step 7",
		"     ○ Step 8",
		"     ○ Step 9",
		"     ○ Step 10",
		"▸ Follow-up (ref #t103): second note... (alt+m to send immediately)",
		"▸ Follow-up (ref #t104): third note...",
		divider,
		">",
		divider,
		"  Gemini Neon · high",
	}, "\n")

	cases := []struct {
		name           string
		screen         string
		wantWorking    bool
		wantIdle       bool
		wantActiveWork bool
		wantAsks       bool
	}{
		{
			name:           "7-step live agy screen with queued follow-up",
			screen:         sevenStepQueued,
			wantWorking:    true,
			wantIdle:       false,
			wantActiveWork: true,
		},
		{
			name:           "10-step agy screen pushes braille spinner past 12-line window",
			screen:         tenStepQueued,
			wantWorking:    true,
			wantIdle:       false,
			wantActiveWork: true,
		},
		{
			name:           "stacked follow-ups above prompt without queued footer text",
			screen:         stackedFollowUpsLongSteps,
			wantWorking:    true,
			wantIdle:       false,
			wantActiveWork: true,
		},
		{
			name: "queued footer below real prompt without spinner or follow-up row",
			screen: strings.Join([]string{
				divider,
				">",
				divider,
				"  Press up to edit queued messages                                       Gemini Neon · high",
			}, "\n"),
			wantWorking:    true,
			wantIdle:       false,
			wantActiveWork: true,
		},
		{
			name: "bare prompt directly below queued follow-up row without footer",
			screen: strings.Join([]string{
				"▸ Follow-up (ref #t105): double check metrics (alt+m to send immediately)",
				">",
			}, "\n"),
			wantWorking:    true,
			wantIdle:       false,
			wantActiveWork: true,
		},
		{
			name: "batch Follow-ups (N) prefix above prompt without queued footer",
			screen: strings.Join([]string{
				"▸ Follow-ups (2): verify edge cases and metrics... (alt+m to send immediately)",
				divider,
				">",
				divider,
				"  Gemini Neon · high",
			}, "\n"),
			wantWorking:    true,
			wantIdle:       false,
			wantActiveWork: true,
		},
		{
			name: "manually queued user message without Follow-up prefix",
			screen: strings.Join([]string{
				"▸ please also run integration tests before finishing (alt+m to send immediately)",
				divider,
				">",
				divider,
				"  Gemini Neon · high",
			}, "\n"),
			wantWorking:    true,
			wantIdle:       false,
			wantActiveWork: true,
		},
		{
			name: "router queued message without Follow-up prefix",
			screen: strings.Join([]string{
				"▸ [collie] Worker finished: check summary (alt+m to send immediately)",
				">",
			}, "\n"),
			wantWorking:    true,
			wantIdle:       false,
			wantActiveWork: true,
		},
		{
			name:           "promptless prose mentioning queued footer is ignored",
			screen:         "Notes:\nPress up to edit queued messages\n",
			wantWorking:    false,
			wantIdle:       false,
			wantActiveWork: false,
		},
		{
			name:           "markdown blockquote followed by queued footer prose is ignored",
			screen:         "> Summary:\nPress up to edit queued messages\n",
			wantWorking:    false,
			wantIdle:       false,
			wantActiveWork: false,
		},
		{
			name: "empty queued body without message text above prompt is ignored",
			screen: strings.Join([]string{
				"▸ (alt+m to send immediately)",
				">",
			}, "\n"),
			wantWorking:    false,
			wantIdle:       true,
			wantActiveWork: false,
		},
		{
			name: "assistant prose above idle prompt quoting queued footer is idle",
			screen: strings.Join([]string{
				"Footer showed: Press up to edit queued messages",
				divider,
				">",
				divider,
				"? for shortcuts                                                          Gemini Neon · high",
			}, "\n"),
			wantWorking:    false,
			wantIdle:       true,
			wantActiveWork: false,
		},
		{
			name: "assistant prose directly above idle prompt quoting follow-up banner is idle",
			screen: strings.Join([]string{
				"▸ Follow-up (ref #t106): quoted in summary (alt+m to send immediately)",
				divider,
				">",
				divider,
				"? for shortcuts                                                          Gemini Neon · high",
			}, "\n"),
			wantWorking:    false,
			wantIdle:       true,
			wantActiveWork: false,
		},
		{
			name: "assistant prose directly above idle prompt quoting manually queued banner is idle",
			screen: strings.Join([]string{
				"▸ please also run integration tests (alt+m to send immediately)",
				divider,
				">",
				divider,
				"? for shortcuts                                                          Gemini Neon · high",
			}, "\n"),
			wantWorking:    false,
			wantIdle:       true,
			wantActiveWork: false,
		},
		{
			name: "prose above bare prompt mentioning queued footer does not match below-prompt rule",
			screen: strings.Join([]string{
				"Press up to edit queued messages",
				">",
			}, "\n"),
			wantWorking:    false,
			wantIdle:       true,
			wantActiveWork: false,
		},
		{
			name: "approval dialog wins over queued cue (asks and working remain mutually exclusive)",
			screen: strings.Join([]string{
				"Do you want to proceed?",
				"❯ 1. Yes",
				"  2. No",
				"Enter to confirm · Esc to cancel",
				"Press up to edit queued messages",
			}, "\n"),
			wantWorking:    false,
			wantIdle:       false,
			wantActiveWork: true,
			wantAsks:       true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := scPropClassify(tc.screen)
			scPropAssertHardInvariants(t, tc.name, tc.screen, r)
			if r.working != tc.wantWorking {
				t.Fatalf("screenLooksActivelyWorking() = %v, want %v (full=%+v)\nscreen:\n%s", r.working, tc.wantWorking, r, tc.screen)
			}
			if r.idle != tc.wantIdle {
				t.Fatalf("screenLooksIdle() = %v, want %v (full=%+v)\nscreen:\n%s", r.idle, tc.wantIdle, r, tc.screen)
			}
			if r.activeWork != tc.wantActiveWork {
				t.Fatalf("screenHasActiveWork() = %v, want %v (full=%+v)\nscreen:\n%s", r.activeWork, tc.wantActiveWork, r, tc.screen)
			}
			if r.asks != tc.wantAsks {
				t.Fatalf("screenAsks() = %v, want %v (full=%+v)\nscreen:\n%s", r.asks, tc.wantAsks, r, tc.screen)
			}
		})
	}
}

func newCountingScreenHerdr(screen *atomic.Value, readCalls *atomic.Int32) *Herdr {
	conn := &herdrConn{
		dial: func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			go func() {
				defer c2.Close()
				line, err := bufio.NewReader(c2).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     string `json:"id"`
					Method string `json:"method"`
				}
				_ = json.Unmarshal(line, &req)
				env := map[string]any{"id": req.ID}
				if req.Method == "pane.read" {
					readCalls.Add(1)
					txt, _ := screen.Load().(string)
					env["result"] = map[string]any{"read": map[string]any{"text": txt, "revision": 1}}
				} else {
					env["result"] = map[string]any{}
				}
				b, _ := json.Marshal(env)
				_, _ = c2.Write(append(b, '\n'))
			}()
			return c1, nil
		},
	}
	return &Herdr{local: &Machine{conn: conn}}
}

func TestResolveScreenStatusAgyQueuedWorking(t *testing.T) {
	ctx := context.Background()

	const divider = "────────────────────────────────────────────────────────────────────────"
	queuedScreen := strings.Join([]string{
		"⣟ 3/10 steps · Reconciling state... 1m 10s",
		"  ⎿  ✓ Step 1",
		"     ✓ Step 2",
		"     ✓ Step 3",
		"     ● Step 4",
		"     ○ Step 5",
		"     ○ Step 6",
		"     ○ Step 7",
		"     ○ Step 8",
		"     ○ Step 9",
		"     ○ Step 10",
		"▸ Follow-ups (2): check edge cases (alt+m to send immediately)",
		divider,
		">",
		divider,
		"  Press up to edit queued messages                         Gemini Neon · high",
	}, "\n")
	idleScreen := strings.Join([]string{
		"All steps completed.",
		divider,
		">",
		divider,
		"? for shortcuts                                            Gemini Neon · high",
	}, "\n")
	dialogScreen := strings.Join([]string{
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No",
		"Enter to confirm · Esc to cancel",
		"Press up to edit queued messages",
	}, "\n")

	t.Run("agy aliases override done and idle to working and reuse 3s probe cache", func(t *testing.T) {
		var screen atomic.Value
		var readCalls atomic.Int32
		screen.Store(queuedScreen)
		h := newCountingScreenHerdr(&screen, &readCalls)

		for _, kind := range []string{"agy", "antigravity"} {
			for _, st := range []string{"done", "idle"} {
				if got := h.screenStatus(ctx, "w1:p1", st, kind); got != "working" {
					t.Fatalf("screenStatus(%q, %q) = %q, want %q", st, kind, got, "working")
				}
				if got := h.cachedScreenStatus("w1:p1", st, kind); got != "working" {
					t.Fatalf("cachedScreenStatus(%q, %q) = %q, want %q", st, kind, got, "working")
				}
			}
		}
		if got := readCalls.Load(); got != 1 {
			t.Fatalf("expected 3s probeScreenStatus cache to issue exactly 1 pane.read RPC, got %d", got)
		}

		// Non-agy engines must NOT be overridden by the agy active-working rule.
		for _, kind := range []string{"claude", "codex"} {
			for _, st := range []string{"done", "idle"} {
				if got := h.screenStatus(ctx, "w1:p1", st, kind); got != st {
					t.Fatalf("screenStatus(%q, %q) = %q, want unchanged %q", st, kind, got, st)
				}
			}
		}
		if got := readCalls.Load(); got != 1 {
			t.Fatalf("non-agy checks should also reuse cached probe with 0 extra RPCs, got %d", got)
		}
	})

	t.Run("agy idle screen stays done or idle and dialog screen promotes to blocked", func(t *testing.T) {
		var screen atomic.Value
		var readCalls atomic.Int32
		h := newCountingScreenHerdr(&screen, &readCalls)

		screen.Store(idleScreen)
		for _, st := range []string{"done", "idle"} {
			if got := h.screenStatus(ctx, "w1:p2", st, "agy"); got != st {
				t.Fatalf("idle screen: screenStatus(%q, agy) = %q, want %q", st, got, st)
			}
		}

		h.invalidateScreenProbe("w1:p2")
		screen.Store(dialogScreen)
		if got := h.screenStatus(ctx, "w1:p2", "done", "agy"); got != "blocked" {
			t.Fatalf("dialog screen: screenStatus(done, agy) = %q, want %q", got, "blocked")
		}
	})

	t.Run("agy router with queued message stays working and does not settle", func(t *testing.T) {
		_, sp, mock, _ := newRouterAckTestEnv(t, "agy", "done", queuedScreen, false)
		sp.st.Settings.RouterKind = "antigravity"
		askedAt := time.Now().Add(-10 * time.Second)
		sp.mu.Lock()
		sp.routerAskedAt = askedAt
		sp.mu.Unlock()

		sp.tickRouter(ctx)

		sp.mu.Lock()
		gotAskedAt := sp.routerAskedAt
		sp.mu.Unlock()
		if !gotAskedAt.Equal(askedAt) {
			t.Fatalf("agy router must not run routerSettled while resolveScreenStatus promotes pane to working: routerAskedAt=%v want %v", gotAskedAt, askedAt)
		}
		if got := sp.s.herdr.cachedScreenStatus(mock.pane.paneID, "done", "agy"); got != "working" {
			t.Fatalf("cachedScreenStatus(router) = %q, want %q", got, "working")
		}
	})
}

func TestAgyQueuedFollowUpWorkerSettledGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const divider = "────────────────────────────────────────────────────────────────────────"
	tenStepQueued := strings.Join([]string{
		"⣟ 3/10 steps · Refactoring render loop... 1m 10s",
		"  ⎿  ✓ Step 1",
		"     ✓ Step 2",
		"     ✓ Step 3",
		"     ● Step 4",
		"     ○ Step 5",
		"     ○ Step 6",
		"     ○ Step 7",
		"     ○ Step 8",
		"     ○ Step 9",
		"     ○ Step 10",
		"▸ Follow-ups (2): also verify unread sync... (alt+m to send immediately)",
		divider,
		">",
		divider,
		"  Press up to edit queued messages                         Gemini Neon · high",
	}, "\n")
	settledIdle := strings.Join([]string{
		"All steps and follow-up verified.",
		divider,
		">",
		divider,
		"? for shortcuts                                            Gemini Neon · high",
	}, "\n")

	_, sp, mock := newWorkerErrTestEnv(t, []workerErrMockPane{
		{name: "agy-queued", paneID: "w1:p1", wsID: "w1", kind: "antigravity", status: "working", cwd: "/tmp/proj", screen: "Working..."},
	})
	sp.workerFlushGrace = -1
	sp.workerBgRecheckInterval = 20 * time.Millisecond
	sp.workerWaitingConfirmDelay = 20 * time.Millisecond

	sid := "20000000-0000-4000-8000-000000000001"
	t0 := time.Date(2026, 12, 31, 3, 5, 38, 0, time.UTC)
	logPath := writeAgySwarmTranscript(t, sp.s.home, sid, []string{
		`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-31T02:57:00Z","content":"<USER_REQUEST>polish UI and perf</USER_REQUEST>"}`,
		`{"step_index":10,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-31T03:05:32Z","tool_calls":[{"name":"edit_file","args":{"path":"app.js"}}]}`,
	})

	sp.st.Workers["agy-queued"] = &Worker{
		Name: "agy-queued", Kind: "antigravity", Cwd: "/tmp/proj", Task: "polish UI and perf",
		Thread: mainThread, PaneID: "w1:p1", WorkspaceID: "w1", Session: sid,
		CreatedBy: routerName, CreatedAt: t0.Add(-8 * time.Minute), Status: workerStatusWorking,
	}
	sp.mu.Lock()
	sp.initWorkerRetryMapsLocked()
	sp.workerTurnAt["agy-queued"] = t0
	sp.workerPromptAt["agy-queued"] = t0
	sp.workerPendingAck["agy-queued"] = pendingWorkerDelivery{deliveredAt: t0}
	sp.workerBaseline["agy-queued"] = workerTurnBaseline{deliveredAt: t0}
	sp.mu.Unlock()

	// Herdr falsely flips to "done" while agy is actively working with a queued message.
	// resolveScreenStatus overrides a.Status to "working" before reconcileWorkerStatusChangeLocked,
	// preserving workerPromptAt / workerPendingAck and keeping w.Status == working.
	mock.setPane("agy-queued", "done", tenStepQueued)
	sp.tick(ctx)

	sp.mu.Lock()
	w := sp.st.Workers["agy-queued"]
	if w.Status != workerStatusWorking || w.IdleSince != nil || len(sp.st.Triggers) != 0 {
		sp.mu.Unlock()
		t.Fatalf("worker prematurely settled during active queued follow-up: status=%q idleSince=%v triggers=%+v", w.Status, w.IdleSince, sp.st.Triggers)
	}
	if sp.workerPromptAt["agy-queued"].IsZero() {
		sp.mu.Unlock()
		t.Fatal("resolveScreenStatus should keep a.Status=working so workerPromptAt is preserved")
	}
	if _, hasAck := sp.workerPendingAck["agy-queued"]; !hasAck {
		sp.mu.Unlock()
		t.Fatal("resolveScreenStatus should keep a.Status=working so workerPendingAck is preserved")
	}
	sp.mu.Unlock()

	// Defense-in-depth: direct workerSettled calls with an active screen recover
	// waiting, retrying, idle, and starting workers back to working.
	recoverCases := []struct {
		name  string
		setup func() tickFinishedWorker
		check func(t *testing.T)
	}{
		{
			name: "waiting recovers to working and clears workerWaitingClearAt",
			setup: func() tickFinishedWorker {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				if !sp.transitionWorkerSettledLocked(w, workerStatusWaiting, t0.Add(time.Minute)) {
					t.Fatal("failed to transition to waiting")
				}
				sp.workerWaitingClearAt["agy-queued"] = t0.Add(time.Minute)
				return tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: workerStatusDone}
			},
			check: func(t *testing.T) {
				if !sp.workerWaitingClearAt["agy-queued"].IsZero() {
					t.Fatal("expected workerWaitingClearAt to be cleared by transitionWorkerLiveLocked")
				}
			},
		},
		{
			name: "retrying recovers to working and clears retry error",
			setup: func() tickFinishedWorker {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				w.Status = workerStatusRetrying
				w.LastError = "transient 503"
				w.RetryCount = 1
				sp.workerRetryGen["agy-queued"] = 3
				return tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: workerStatusDone}
			},
			check: func(t *testing.T) {
				if w.LastError != "" || w.RetryCount != 0 {
					t.Fatalf("expected LastError/RetryCount cleared on working recovery, got err=%q retry=%d", w.LastError, w.RetryCount)
				}
			},
		},
		{
			name: "idle recovers to working and clears IdleSince",
			setup: func() tickFinishedWorker {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				idleAt := t0.Add(2 * time.Minute)
				w.Status = workerStatusIdle
				w.IdleSince = &idleAt
				return tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: workerStatusIdle}
			},
			check: func(t *testing.T) {
				if w.IdleSince != nil {
					t.Fatalf("expected IdleSince=nil after idle->working recovery, got %v", w.IdleSince)
				}
			},
		},
		{
			name: "starting recovers to working",
			setup: func() tickFinishedWorker {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				w.Status = workerStatusStarting
				w.IdleSince = nil
				return tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: workerStatusDone}
			},
			check: func(t *testing.T) {},
		},
	}

	for _, tc := range recoverCases {
		t.Run(tc.name, func(t *testing.T) {
			fin := tc.setup()
			sp.workerSettled(ctx, fin)
			sp.mu.Lock()
			defer sp.mu.Unlock()
			if w.Status != workerStatusWorking || w.IdleSince != nil {
				t.Fatalf("expected workerStatusWorking with IdleSince=nil, got status=%q idleSince=%v", w.Status, w.IdleSince)
			}
			tc.check(t)
		})
	}

	// Negative defense-in-depth guards: error and blocked are not overwritten by workerSettled.
	for _, sticky := range []string{workerStatusError, workerStatusBlocked} {
		sp.mu.Lock()
		w.Status = sticky
		fin := tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: workerStatusDone}
		sp.mu.Unlock()
		sp.workerSettled(ctx, fin)
		sp.mu.Lock()
		if w.Status != sticky {
			sp.mu.Unlock()
			t.Fatalf("expected sticky status %q to remain unchanged, got %q", sticky, w.Status)
		}
		sp.mu.Unlock()
	}

	// Restore working, finish the turn with an idle screen, invalidate the 3s probe cache, and settle cleanly.
	sp.mu.Lock()
	w.Status = workerStatusWorking
	sp.mu.Unlock()
	if err := sp.Report("agy-queued", "All steps and follow-up verified."); err != nil {
		t.Fatalf("Report: %v", err)
	}
	writeJSONLLines(t, logPath, []string{
		`{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-12-31T02:57:00Z","content":"<USER_REQUEST>polish UI and perf</USER_REQUEST>"}`,
		`{"step_index":10,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-31T03:05:32Z","tool_calls":[{"name":"edit_file","args":{"path":"app.js"}}]}`,
		`{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-31T03:15:00Z","content":"All steps and follow-up verified."}`,
	})
	sp.s.herdr.invalidateScreenProbe("w1:p1")
	mock.setPane("agy-queued", "done", settledIdle)
	sp.tick(ctx)

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w.Status != workerStatusDone {
		t.Fatalf("expected worker to settle to done once screen is idle, got %q", w.Status)
	}
}

func TestAgyQueuedFollowUpWorkerGCQuietGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const divider = "────────────────────────────────────────────────────────────────────────"
	queuedScreen := strings.Join([]string{
		"⣟ 2/7 steps · Working... 1m 10s",
		"  ⎿  ✓ Step 1",
		"     ✓ Step 2",
		"     ● Step 3",
		"     ○ Step 4",
		"     ○ Step 5",
		"     ○ Step 6",
		"     ○ Step 7",
		"▸ Follow-ups (2): check edge case (alt+m to send immediately)",
		divider,
		">",
		divider,
		"  Press up to edit queued messages                         Gemini Neon · high",
	}, "\n")
	idleScreen := strings.Join([]string{
		"Done.",
		divider,
		">",
		divider,
		"? for shortcuts                                            Gemini Neon · high",
	}, "\n")

	_, sp, mock := newWorkerErrTestEnv(t, []workerErrMockPane{
		{name: "agy-gc", paneID: "m1/w1:p1", wsID: "w1", kind: "antigravity", status: "done", cwd: "/tmp/proj", screen: queuedScreen},
	})
	cand := workerGCCandidate{
		workerRef: workerRef{name: "agy-gc", paneID: "m1/w1:p1", workspaceID: "w1", machine: "m1"},
		kind:      "antigravity",
	}

	if sp.workerGCQuiet(ctx, cand) {
		t.Fatal("workerGCQuiet must return false (veto hibernation) on active queued follow-up screen")
	}

	mock.setPane("agy-gc", "done", idleScreen)
	if !sp.workerGCQuiet(ctx, cand) {
		t.Fatal("workerGCQuiet must return true once screen settles to idle")
	}
}

func TestIdleProseWithBulletAndEscToCancelAllowsSettleAndGC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const divider = "────────────────────────────────────────────────────────────────────────"

	cases := []struct {
		name   string
		kind   string
		prompt string
		footer string
	}{
		{
			name:   "antigravity idle prompt with bullet duration and esc to cancel prose",
			kind:   "antigravity",
			prompt: ">",
			footer: "? for shortcuts                                            Gemini Neon · high",
		},
		{
			name:   "claude idle prompt with bullet duration and esc to cancel prose",
			kind:   "claude",
			prompt: "❯",
			footer: "? for shortcuts",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			idleWithProse := strings.Join([]string{
				"PR summary:",
				"* Unit tests passed (12s)",
				`Fixed dialog detection for "esc to cancel" footers.`,
				"All checks green.",
				divider,
				tc.prompt,
				divider,
				tc.footer,
			}, "\n")

			// Sanity check: the broader screenLooksActivelyWorking() DOES match this prose,
			// while the narrow prompt-anchored screenHasQueuedFollowUp() must NOT.
			if !screenLooksActivelyWorking(idleWithProse) {
				t.Fatalf("expected broad screenLooksActivelyWorking() to match prose fixture")
			}
			if screenHasQueuedFollowUp(idleWithProse) {
				t.Fatalf("screenHasQueuedFollowUp() must be false for idle prose screen:\n%s", idleWithProse)
			}
			if screenHasActiveWork(idleWithProse) {
				t.Fatalf("screenHasActiveWork() must be false for idle prose screen:\n%s", idleWithProse)
			}

			// 1. resolveScreenStatus must leave done/idle unchanged.
			var screen atomic.Value
			var readCalls atomic.Int32
			screen.Store(idleWithProse)
			h := newCountingScreenHerdr(&screen, &readCalls)
			for _, st := range []string{"done", "idle"} {
				if got := h.screenStatus(ctx, "w1:p1", st, tc.kind); got != st {
					t.Fatalf("resolveScreenStatus(%q, %q) = %q, want unchanged %q", st, tc.kind, got, st)
				}
				if got := h.cachedScreenStatus("w1:p1", st, tc.kind); got != st {
					t.Fatalf("cachedScreenStatus(%q, %q) = %q, want unchanged %q", st, tc.kind, got, st)
				}
			}

			// 2. workerSettled must allow clean settlement to done (even after collie report).
			_, sp, mock := newWorkerErrTestEnv(t, []workerErrMockPane{
				{name: "wk-prose", paneID: "w1:p1", wsID: "w1", kind: tc.kind, status: "working", cwd: "/tmp/proj", screen: "Working..."},
			})
			sp.workerFlushGrace = -1
			t0 := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
			sp.st.Workers["wk-prose"] = &Worker{
				Name: "wk-prose", Kind: tc.kind, Cwd: "/tmp/proj", Task: "summarize PR",
				Thread: mainThread, PaneID: "w1:p1", WorkspaceID: "w1",
				CreatedBy: routerName, CreatedAt: t0.Add(-5 * time.Minute), Status: workerStatusWorking,
			}
			sp.mu.Lock()
			sp.initWorkerRetryMapsLocked()
			sp.workerTurnAt["wk-prose"] = t0
			sp.workerBaseline["wk-prose"] = workerTurnBaseline{deliveredAt: t0}
			sp.mu.Unlock()

			if err := sp.Report("wk-prose", "PR summary ready."); err != nil {
				t.Fatalf("Report: %v", err)
			}
			mock.setPane("wk-prose", "done", idleWithProse)
			sp.tick(ctx)

			sp.mu.Lock()
			gotStatus := sp.st.Workers["wk-prose"].Status
			sp.mu.Unlock()
			if gotStatus != workerStatusDone {
				t.Fatalf("workerSettled blocked on idle prose screen: status=%q, want %q", gotStatus, workerStatusDone)
			}

			// 3. workerGCQuiet must return true (allow hibernation).
			cand := workerGCCandidate{
				workerRef: workerRef{name: "wk-prose", paneID: "w1:p1", workspaceID: "w1", machine: "m1"},
				kind:      tc.kind,
			}
			if !sp.workerGCQuiet(ctx, cand) {
				t.Fatalf("workerGCQuiet must return true (allow hibernation) on idle prose screen")
			}
		})
	}
}
