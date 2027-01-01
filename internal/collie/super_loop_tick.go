package collie

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"
)

// reconcileRouterHandoverAndDuplicates resolves duplicate local router panes,
// cleans up obsolete handover markers across Hub restarts, and keeps persisted
// canonical router state aligned with the active healthy router.
func (sp *Super) reconcileRouterHandoverAndDuplicates(ctx context.Context, live map[string]liveAgent, routerCandidates []liveAgent, localOK bool, now time.Time) {
	if sp == nil || !localOK || sp.WorkerRecoveryBlocked() {
		return
	}
	if len(routerCandidates) > 1 {
		winner, obsolete := sp.partitionRouterCandidates(routerCandidates)
		if winner.Pane != "" {
			live[routerName] = winner
			if sp.s != nil && sp.s.herdr != nil {
				sp.s.herdr.Remember(winner.Pane, routerName)
			}
		} else {
			delete(live, routerName)
		}
		for _, dup := range obsolete {
			if dup.Pane == "" || dup.Pane == winner.Pane {
				continue
			}
			sp.closeRouterPaneOnly(ctx, dup.Pane, winner.Pane)
			log.Printf("router dedup: retired obsolete duplicate router pane=%s session=%s (canonical pane=%s session=%s)", dup.Pane, dup.Session, winner.Pane, winner.Session)
		}
	}

	sp.mu.Lock()
	var hCopy *handover
	if sp.handover != nil {
		cp := *sp.handover
		hCopy = &cp
	}
	needPersistedHandover := hCopy == nil && (!sp.activeHandoverLoaded || sp.activeHandoverPresent)
	launching := sp.routerLaunching
	dreaming := sp.dream != nil
	fresh := sp.routerFresh
	var canonCopy *routerCanonicalState
	if c := sp.routerCanonicalLocked(); c != nil {
		cp := *c
		canonCopy = &cp
	}
	sp.mu.Unlock()

	// Pick up a persisted active_handover marker if present in SQLite (e.g. after Hub restart).
	if needPersistedHandover {
		if hm, ok := sp.maybeLoadActiveHandover(); ok {
			restored := hm.toHandover()
			if ra, alive := live[routerName]; alive && !restored.matchesPaneOrSession(ra.Pane, ra.Kind, ra.Session) && !sp.isEndedRouterSession(ra.Kind, ra.Session) {
				sp.retireSupersededHandover(ctx, restored, ra, now)
				return
			}
			sp.mu.Lock()
			if sp.handover == nil {
				sp.handover = restored
			}
			cp := *sp.handover
			hCopy = &cp
			sp.mu.Unlock()
		}
	}

	ra, alive := live[routerName]
	if hCopy != nil {
		if alive {
			if !hCopy.matchesPaneOrSession(ra.Pane, ra.Kind, ra.Session) &&
				((hCopy.pane != "" && ra.Pane != "" && ra.Pane != hCopy.pane) || (hCopy.session != "" && ra.Session != "" && ra.Session != hCopy.session)) &&
				!sp.isEndedRouterSession(ra.Kind, ra.Session) {
				sp.retireSupersededHandover(ctx, hCopy, ra, now)
			}
		} else if !launching && !dreaming {
			// The old router pane undergoing handover is already gone (e.g. closed
			// during a Hub restart): archive its session and clear the handover guard
			// so a fresh canonical router can launch cleanly without wedging.
			if hCopy.session != "" && sp.s != nil && !sp.isEndedRouterSession(hCopy.kind, hCopy.session) {
				endedAt := now
				if endedAt.IsZero() {
					endedAt = time.Now()
				}
				hAt := hCopy.at
				if hAt.IsZero() {
					hAt = endedAt
				}
				sp.s.remember(&Ended{
					Kind:    hCopy.kind,
					Cwd:     sp.routerDir(),
					Name:    routerName,
					Session: hCopy.session,
					Ended:   endedAt,
					Title:   "Collie · 交接前的会话（" + hAt.Format("01-02 15:04") + "）",
				})
			}
			if hCopy.pane != "" {
				sp.closeRouterPaneOnly(ctx, hCopy.pane, "")
			}
			sp.mu.Lock()
			if sp.handover != nil && sp.handover.matchesPaneOrSession(hCopy.pane, hCopy.kind, hCopy.session) {
				if len(sp.handover.unsettledTriggers) > 0 {
					sp.requeueTriggersForRouterLocked(sp.handover.unsettledTriggers)
				}
				sp.setRouterKVLocked(activeHandoverKVKey, "")
				sp.handover = nil
			}
			sp.routerUsage = ctxUsage{}
			sp.routerPrevUnflushed = nil
			sp.resetRouterBaselineLocked(true)
			sp.routerLaunchAt = time.Time{}
			sp.notifyPendingUpdateWakeLocked()
			sp.mu.Unlock()
			sp.flush()
			log.Printf("handover: cleared orphaned handover for gone pane=%s session=%s", hCopy.pane, hCopy.session)
		}
		return
	}

	if alive && !fresh && ra.Session != "" && sp.isEndedRouterSession(ra.Kind, ra.Session) && canonCopy != nil &&
		((canonCopy.Session != "" && canonCopy.Session != ra.Session) || (canonCopy.PaneID != "" && canonCopy.PaneID != ra.Pane)) {
		// An already-handed-over router pane superseded by a newer canonical router
		// reappeared alone (e.g. herdr restored an old pane after restart): retire it
		// so a fresh canonical session starts instead of resurrecting the old one.
		sp.closeRouterPaneOnly(ctx, ra.Pane, "")
		delete(live, routerName)
		log.Printf("router recovery: retired superseded ended router pane=%s session=%s (canonical pane=%s session=%s)", ra.Pane, ra.Session, canonCopy.PaneID, canonCopy.Session)
		return
	}

	if alive && !launching {
		sp.mu.Lock()
		if !sp.routerLaunching && !sp.handoverBusyLocked() {
			sp.observeCanonicalRouterLocked(ra, now)
		}
		sp.mu.Unlock()
	}
}

type tickFinishedWorker struct {
	worker        workerObservation
	blocked       bool
	settledStatus string
	errorOnly     bool
	syncStatus    bool
}

type tickWorkerAckCheck struct {
	worker workerObservation
	ack    pendingWorkerDelivery
	a      liveAgent
}

type tickNoAgentCheck struct {
	worker workerObservation
	a      liveAgent
	since  time.Time
}

type tickGoneArchive struct {
	ref  workerRef
	wk   Worker
	subs []string
}

type tickStaleWorkingCheck struct {
	worker   workerObservation
	a        liveAgent
	mark     workerStaleWorkingMark
	retryGen uint64
	sentAt   time.Time
	inFlight bool
	hasTimer bool
}

// tickPlan carries the immutable/owned work items computed under Super.mu during
// Phase 1 so subsequent phases execute herdr/file I/O strictly outside the lock.
type tickPlan struct {
	paused                   bool
	askPermissions           bool
	herdrRecovered           bool
	wakeRouterAfterHerdr     bool
	blockedRouterPane        string
	blockedRouterKind        string
	rememberPanes            []workerRef
	fin                      []tickFinishedWorker
	staleWorkingChecks       []tickStaleWorkingCheck
	goneArchives             []tickGoneArchive
	noAgentChecks            []tickNoAgentCheck
	trustWorkers             []workerObservation
	blockedAuthWorkers       []workerObservation
	blockedSurfaceWorkers    []workerObservation
	blockedQuotaErrorWorkers []workerObservation
	reconcile                []gcReconcile
	pendingAcks              []tickWorkerAckCheck
	startingChecks           []workerRef
	deliveries               map[string][]*Trigger
	workerDeliveries         map[string]workerRef
}

func (sp *Super) tick(parent context.Context) {
	recovered := sp.tickRouter(parent)
	sp.tickWorkers(parent, recovered)
}

func (sp *Super) tickRouter(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	live, candidates, localOK := sp.routerTickSnapshot(ctx)
	if !localOK {
		sp.mu.Lock()
		sp.herdrWasDown = true
		sp.mu.Unlock()
		return false
	}
	now := sp.now()
	sp.reconcileRouterHandoverAndDuplicates(ctx, live, candidates, localOK, now)
	router, alive := live[routerName]
	sp.syncRouterLiveDigest(router, alive)
	sp.recoverRouterDelivery(ctx, router, alive, localOK)
	sp.reconcileRouterPresence(ctx, live, localOK, now)

	plan := tickPlan{}
	sp.mu.Lock()
	plan.paused = sp.st.Settings.Paused
	plan.askPermissions = sp.st.Settings.AskPermissions
	herdrRecovered := sp.herdrWasDown
	if herdrRecovered {
		sp.herdrWasDown = false
		sp.routerLaunchAt = time.Time{}
		sp.bypassVerified = nil
		sp.bypassVerifiedPID = nil
		sp.bypassCheckedAt = nil
		log.Printf("super: local herdr reconnected")
	}
	if sp.s != nil && sp.s.herdr != nil {
		if epoch := sp.s.herdr.localReconnectEpoch(); epoch != sp.lastHerdrReconnectEpoch {
			sp.lastHerdrReconnectEpoch = epoch
			sp.bypassVerified = nil
			sp.bypassVerifiedPID = nil
			sp.bypassCheckedAt = nil
			log.Printf("super: local herdr reconnect epoch advanced (%d); re-verifying bypass flags", epoch)
		}
	}
	dueChecks := sp.fireDueTimersLocked(now)
	sp.routeQueuedTriggersLocked(&plan)
	sp.captureRouterPresenceLocked(live, localOK, herdrRecovered, now, &plan)
	sp.mu.Unlock()
	sp.startDueTimerChecks(parent, dueChecks)

	sp.processBlockedRouterPane(ctx, live, &plan, now)
	if plan.paused {
		return herdrRecovered
	}
	if plan.wakeRouterAfterHerdr && !sp.handingOver() && !sp.dreaming() && !sp.isHubUpdating() {
		sp.ensureRouter(ctx)
	}
	if !plan.askPermissions && !sp.handingOver() && !sp.dreaming() && !sp.isHubUpdating() && sp.reconcileLiveBypassFlags(ctx, live, localOK, now) {
		delete(live, routerName)
		sp.syncRouterLiveDigest(liveAgent{}, false)
	}
	routerStale := sp.detectRouterStaleWorking(ctx, live, now)
	if !sp.verifyRouterPendingAck(ctx, live, routerStale, now) {
		settleDeferred := false
		if a, ok := live[routerName]; ok && routerAtIdleBoundary(a.Status, routerStale) {
			settleDeferred = sp.routerSettledDeferred(ctx, a.Pane)
			if !settleDeferred && len(plan.deliveries[routerName]) > 0 && !sp.handingOver() && !sp.dreaming() && !sp.isHubUpdating() {
				sp.refreshRouterUsage(ctx, a, now)
			}
		}
		if !settleDeferred {
			sp.dispatchRouterTick(parent, ctx, live, plan.deliveries[routerName], routerStale, now)
		}
	}
	sp.finalizeRouterTick(ctx, live, &plan, routerStale, now)
	return herdrRecovered
}

// snapshotTickState plans worker reconciliation and routing under Super.mu.
// Worker observations are checked again at each I/O commit.
func (sp *Super) snapshotTickState(live, liveByPane map[string]liveAgent, answered map[string]bool, localOK bool, snapAt, now time.Time) tickPlan {
	sp.mu.Lock()
	defer sp.mu.Unlock()

	plan := tickPlan{paused: sp.st.Settings.Paused, askPermissions: sp.st.Settings.AskPermissions}
	sp.reconcileWorkersTickLocked(live, liveByPane, answered, snapAt, now, &plan)
	sp.routeQueuedTriggersLocked(&plan)
	return plan
}

func (sp *Super) tickWorkers(parent context.Context, herdrRecovered bool) {
	if parent.Err() != nil {
		return
	}
	defer sp.scanQueueTimeouts()
	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	// Reserve a slice for restoring starting workers before ordinary startup
	// checks see their pre-restart bindings.
	if sp.hasStartingRecoveryPending() {
		rctx, cancelRecovery := context.WithTimeout(parent, workerTickBudget)
		probeAt := time.Now()
		sp.recoverStartingWorkersBatch(rctx, workerTickProbeLimit)
		cancelRecovery()
		sp.recordWorkerProbe(probeAt)
	}
	snapAt := sp.now()
	liveGenBefore := sp.currentLiveDigestGen()
	listCtx, cancelList := context.WithTimeout(parent, workerTickListBudget)
	probeAt := time.Now()
	list, answered, err := sp.s.herdr.listAgents(listCtx, false, false)
	listTimedOut := probeExpired(listCtx)
	cancelList()
	sp.recordWorkerProbe(probeAt)
	if listTimedOut && parent.Err() == nil {
		sp.recordWorkerProbeYield()
	}
	if err != nil {
		return
	}
	// Discovery can return a partial fleet. Its timeout must still leave a
	// full slice for workers on machines that answered.
	ctx, cancel := context.WithTimeout(parent, workerTickBudget)
	defer cancel()
	deadline, _ := ctx.Deadline()
	live, byPane, _ := indexLiveAgents(list, nil)
	now := sp.now()
	sp.mu.Lock()
	plan := tickPlan{}
	sp.routeQueuedTriggersLocked(&plan)
	names := make([]string, 0, len(sp.st.Workers)+len(plan.deliveries))
	isRemote := make(map[string]bool, len(sp.st.Workers)+len(plan.deliveries))
	for name, w := range sp.st.Workers {
		if w == nil || w.Stopped || !answered[workerMachineID(w)] || sp.isQuarantinedWorkerLocked(w) {
			continue
		}
		a, alive := workerTickAgent(name, w.PaneID, live, byPane)
		canRestore := w.Ended && workerCanRestorePane(w) && alive
		if !w.Ended || w.Hibernating || canRestore || len(plan.deliveries[name]) != 0 {
			names = append(names, name)
			isRemote[name] = isRemoteWorkerTarget(w, firstNonEmpty(w.PaneID, a.Pane))
		}
	}
	for name := range plan.deliveries {
		if name != routerName && sp.st.Workers[name] == nil {
			a, _ := workerTickAgent(name, "", live, byPane)
			if !listTimedOut || a.Pane != "" {
				names = append(names, name)
				if a.Pane != "" {
					isRemote[name] = !isHubLocalPane(a.Pane)
				}
			}
		}
	}
	sp.mu.Unlock()

	slices.Sort(names)
	start := sort.Search(len(names), func(i int) bool { return names[i] > sp.workerTickCursor })
	yielded := false
	for i := range names {
		// Give each admitted worker a full probe budget so one following
		// several slow workers gets time to complete its probes.
		if i >= workerTickProbeLimit || probeExpired(ctx) || (i > 0 && time.Until(deadline) < workerProbeBudget) {
			if parent.Err() == nil {
				sp.recordWorkerProbeYield()
			}
			yielded = true
			break
		}
		name := names[(start+i)%len(names)]
		sp.workerTickCursor = name
		probeParent, probeBudget := ctx, workerProbeBudget
		if isRemote[name] {
			probeParent, probeBudget = parent, remoteWorkerProbeBudget
		}
		probeAt := time.Now()
		probeCtx, cancelProbe := context.WithTimeout(probeParent, probeBudget)
		sp.tickWorker(parent, probeCtx, name, live, byPane, answered, plan.deliveries[name], herdrRecovered, snapAt, now)
		cancelProbe()
		sp.recordWorkerProbe(probeAt)
	}
	if !listTimedOut && !yielded && parent.Err() == nil && ctx.Err() == nil {
		sp.recordTickWorkersLiveDigest(list, byPane, snapAt, liveGenBefore)
	}
	sp.mu.Lock()
	paused := sp.st.Settings.Paused
	sp.mu.Unlock()
	if !paused && parent.Err() == nil {
		sp.checkRoutines(parent, nil, false)
		sp.maybeRunWorkerGC(parent, live, answered, now)
		sp.maybeRunMemGuard(parent, live, answered, now)
	}
}

func (sp *Super) tickWorker(parent, ctx context.Context, name string, live, byPane map[string]liveAgent, answered map[string]bool, list []*Trigger, herdrRecovered bool, snapAt, now time.Time) {
	tickStart := time.Now()
	sp.mu.Lock()
	w := sp.st.Workers[name]
	var ref workerRef
	if w != nil {
		if !answered[workerMachineID(w)] || sp.isQuarantinedWorkerLocked(w) || sp.workerStopLocked(w) != nil {
			sp.mu.Unlock()
			return
		}
		ref = sp.workerRefLocked(w)
	}
	sp.mu.Unlock()

	a, alive := workerTickAgent(name, ref.paneID, live, byPane)
	if alive {
		a.Status = sp.s.herdr.screenStatus(ctx, a.Pane, a.Status, a.Kind)
		a = sp.resolveLiveSession(a, false)
		if probeExpired(ctx) {
			if !probeExpired(parent) {
				sp.logWorkerProbeExpired(ref, a.Pane, "screen_status", time.Since(tickStart), sp.now())
			}
			return
		}
		live[name], byPane[a.Pane] = a, a
	}

	sp.mu.Lock()
	w = sp.st.Workers[name]
	if probeExpired(ctx) || (ref.generation == 0 && w != nil) || (ref.generation != 0 && sp.workerForRefLocked(ref) == nil) {
		expired := probeExpired(ctx) && !probeExpired(parent)
		paneID := firstNonEmpty(a.Pane, ref.paneID)
		sp.mu.Unlock()
		if expired {
			sp.logWorkerProbeExpired(ref, paneID, "reconcile", time.Since(tickStart), sp.now())
		}
		return
	}
	plan := tickPlan{paused: sp.st.Settings.Paused, askPermissions: sp.st.Settings.AskPermissions, herdrRecovered: herdrRecovered}
	sp.reconcileWorkerTickLocked(w, live, byPane, answered, snapAt, now, &plan)
	if w != nil && w.Ended {
		// Only a pane accepted by reconciliation can restore an ended worker.
		delete(live, name)
	}
	// Starting workers with a pane also need the startup watchdog if herdr
	// still sees an empty shell or a CLI that has not become interactive.
	ref = sp.workerRefLocked(w)
	if !plan.paused && w != nil && w.Status == workerStatusStarting && !sp.isWorkerSlotWaitingLocked(w) && len(plan.startingChecks) == 0 && !w.CreatedAt.IsZero() {
		startAt := w.CreatedAt
		if acq := sp.workerSlotAcquiredAt[w.Name]; !acq.IsZero() && acq.After(startAt) {
			startAt = acq
		}
		if now.Sub(startAt) >= sp.startupSoftTimeout() {
			plan.startingChecks = append(plan.startingChecks, ref)
		}
	}
	sp.mu.Unlock()

	hasBlockedProbe := len(plan.blockedQuotaErrorWorkers) > 0 || len(plan.blockedAuthWorkers) > 0 || len(plan.trustWorkers) > 0
	sp.processBlockedWorkersAt(ctx, &plan, now, true)
	if hasBlockedProbe && probeExpired(ctx) {
		if !probeExpired(parent) {
			sp.logWorkerProbeExpired(ref, firstNonEmpty(a.Pane, ref.paneID), "blocked", time.Since(tickStart), sp.now())
		}
		return
	}
	sp.runWorkerTickIO(ctx, live, &plan, now)
	if probeExpired(ctx) {
		if !probeExpired(parent) {
			stage := "tick_io"
			if len(plan.fin) > 0 {
				stage = "settled"
			}
			sp.logWorkerProbeExpired(ref, firstNonEmpty(a.Pane, ref.paneID), stage, time.Since(tickStart), sp.now())
		}
		return
	}
	if plan.paused {
		return
	}
	a, alive = live[name]
	if !plan.askPermissions && !sp.handingOver() && !sp.dreaming() && !sp.isHubUpdating() && alive {
		sp.reconcileBypassFlags(ctx, parent, map[string]liveAgent{name: a}, false, now)
	}
	if len(list) != 0 && ctx.Err() == nil {
		sp.dispatchWorkerTick(parent, ctx, name, list, ref, a, alive)
	}
	sp.mu.Lock()
	w = sp.activeWorkerForRefLocked(ref)
	if w == nil || w.Status != workerStatusWorking || ctx.Err() != nil {
		sp.mu.Unlock()
		return
	}
	obs := sp.observeWorkerLocked(w)
	stall := time.Duration(sp.st.Settings.StallMinutes) * time.Minute
	sp.mu.Unlock()
	sp.watchWorkerAt(ctx, obs, a, stall, now, true)
	if probeExpired(ctx) && !probeExpired(parent) {
		sp.logWorkerProbeExpired(ref, firstNonEmpty(a.Pane, ref.paneID), "watchdog", time.Since(tickStart), sp.now())
	}
}

func workerTickAgent(name, paneID string, live, byPane map[string]liveAgent) (liveAgent, bool) {
	if a, ok := byPane[paneID]; ok && (a.Name == "" || herdrNameMatches(a.Name, name)) {
		return a, true
	}
	if a, ok := live[name]; ok {
		return a, true
	}
	if folded := herdrAgentName(name); folded != name {
		if a, ok := live[folded]; ok {
			return a, true
		}
	}
	return liveAgent{}, false
}

func (sp *Super) recordWorkerProbe(start time.Time) {
	if elapsed := time.Since(start); elapsed >= slowWorkerProbe {
		sp.tickStats.slowProbeNanos.Add(uint64(elapsed))
		if count := sp.tickStats.slowProbes.Add(1); count == 1 || count&(count-1) == 0 {
			log.Printf("super worker tick slow: elapsed=%s slow_probes=%d slow_probe_time=%s",
				elapsed.Round(time.Millisecond), count, time.Duration(sp.tickStats.slowProbeNanos.Load()).Round(time.Millisecond))
		}
	}
}

// A socket's deadline may wake its reader before the context timer fires.
func probeExpired(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ctx.Err() != nil || (ok && !time.Now().Before(deadline))
}

func (sp *Super) recordWorkerProbeYield() {
	if yields := sp.tickStats.probeYields.Add(1); yields == 1 || yields&(yields-1) == 0 {
		log.Printf("super worker tick budget: yields=%d slow_probes=%d slow_probe_time=%s priority_deliveries=%d",
			yields, sp.tickStats.slowProbes.Load(), time.Duration(sp.tickStats.slowProbeNanos.Load()).Round(time.Millisecond), sp.tickStats.priorityDeliveries.Load())
	}
}

func formatLinkedTimerWakeText(entryID, text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Sprintf("[for %s] still open: re-issue with reply --check --supersedes %s, or dismiss %s if done.", entryID, entryID, entryID)
	}
	return fmt.Sprintf("[for %s] %s — still open: re-issue with reply --check --supersedes %s, or dismiss %s if done.", entryID, text, entryID, entryID)
}

func (sp *Super) fireDueTimersLocked(now time.Time) []dueTimerCheck {
	if sp.workerRecoveryBlocked {
		return nil
	}
	var dueChecks []dueTimerCheck
	for _, t := range sp.st.Timers {
		if t != nil && t.Enabled && !t.NextRun.After(now) {
			at := now
			wakeText := t.Text
			if forID := normalizeEntryIDToken(t.For); forID != "" {
				live := sp.liveAnchorLocked(forID)
				if live == "" {
					end := at
					t.LastRun = &at
					t.Enabled = false
					t.Runs = prependTimerRun(t.Runs, TimerRun{
						FiredAt: at,
						EndedAt: &end,
						Status:  timerRunStatusSilent,
						Summary: "linked card closed",
					})
					sp.changedLocked()
					continue
				}
				if live != t.For {
					t.For = live
				}
				wakeText = formatLinkedTimerWakeText(live, t.Text)
			}
			t.LastRun = &at
			t.advance(now)
			if cmd := strings.TrimSpace(t.CheckCmd); cmd != "" {
				if sp.timerCheckInFlight == nil {
					sp.timerCheckInFlight = map[string]bool{}
				}
				if !sp.timerCheckInFlight[t.ID] {
					sp.timerCheckInFlight[t.ID] = true
					dueChecks = append(dueChecks, dueTimerCheck{
						timerID:  t.ID,
						thread:   t.Thread,
						target:   t.Target,
						topic:    t.Topic,
						text:     wakeText,
						checkCmd: cmd,
						firedAt:  at,
					})
				}
				sp.changedLocked()
				continue
			}
			trig := sp.ingestLocked("timer", t.Thread, t.ID, wakeText, "", t.Target, t.ID)
			if trig != nil {
				if tp := cleanTopic(t.Topic); tp != "" {
					trig.Topic = tp
				}
				t.FireCount++
				run := TimerRun{
					TriggerID: trig.ID,
					FiredAt:   at,
					Status:    timerRunStatusRunning,
				}
				if trig.Status == "ignored" {
					end := at
					run.EndedAt = &end
					run.Status = timerRunStatusSilent
				}
				t.Runs = prependTimerRun(t.Runs, run)
				sp.changedLocked()
			}
		}
	}
	return dueChecks
}

func (sp *Super) recordWorkerBlockedAtLocked(name string, now time.Time) {
	if sp.workerBlockedAt == nil {
		sp.workerBlockedAt = map[string]time.Time{}
	}
	if sp.workerBlockedAt[name].IsZero() {
		sp.workerBlockedAt[name] = now
	}
}

func (sp *Super) noteWorkerEnteredWorkingLocked(name string, now time.Time) {
	sp.initWorkerRetryMapsLocked()
	sp.workerTurnAt[name] = now
	delete(sp.workerPromptAt, name)
	delete(sp.workerPendingAck, name)
	delete(sp.workerWatchdog, name)
	delete(sp.lastScreen, name)
	delete(sp.workerBridgeIdleProbe, name)
	sp.markWorkerEnteredWorkingPostReportLocked(name)
}
