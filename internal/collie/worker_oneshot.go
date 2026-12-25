package collie

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"
)

const (
	// defaultWorkerOneShotGrace is the brief post-report grace window before an
	// opted-in oneshot worker (--oneshot or report --done) auto-hibernates
	// losslessly. A follow-up `collie send` during this window cancels auto-close.
	defaultWorkerOneShotGrace = 6 * time.Second
)

func (sp *Super) workerOneShotGraceLocked() time.Duration {
	if sp != nil && sp.workerOneShotGrace > 0 {
		return sp.workerOneShotGrace
	}
	return defaultWorkerOneShotGrace
}

func (sp *Super) cancelWorkerOneShotRetireLocked(name string) {
	if sp == nil || name == "" {
		return
	}
	if sp.workerOneShotGen == nil {
		return
	}
	sp.workerOneShotGen[name]++
	if t := sp.workerOneShotTimers[name]; t != nil {
		delete(sp.workerOneShotTimers, name)
		if t.Stop() {
			sp.workerOneShotWG.Done()
		}
	}
	if cancel := sp.workerOneShotCancels[name]; cancel != nil {
		cancel()
		delete(sp.workerOneShotCancels, name)
	}
	delete(sp.workerOneShotReportAt, name)
	delete(sp.workerOneShotRef, name)
}

func (sp *Super) cancelAllWorkerOneShotRetires() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	names := make([]string, 0, len(sp.workerOneShotTimers)+len(sp.workerOneShotCancels))
	for name := range sp.workerOneShotTimers {
		names = append(names, name)
	}
	for name := range sp.workerOneShotCancels {
		names = append(names, name)
	}
	for _, name := range names {
		sp.cancelWorkerOneShotRetireLocked(name)
	}
	sp.mu.Unlock()
	sp.workerOneShotWG.Wait()
}

// scheduleWorkerOneShotRetireLocked arms (or resets) a short post-report grace
// timer that losslessly hibernates an opted-in oneshot worker once its closing
// turn settles. BLOCKED reports and non-opted-in workers never call this.
func (sp *Super) scheduleWorkerOneShotRetireLocked(w *Worker, reportAt time.Time) {
	if sp == nil || w == nil || w.Name == "" || isHubSystemName(w.Name) ||
		w.Ended || w.Stopped || w.Hibernating || w.Keep ||
		w.PaneID == "" || w.WorkspaceID == "" ||
		sp.workerStopLocked(w) != nil || sp.isWorkerSpawningLocked(w) {
		return
	}
	if sp.workerOneShotGen == nil {
		sp.workerOneShotGen = map[string]uint64{}
		sp.workerOneShotTimers = map[string]*time.Timer{}
		sp.workerOneShotCancels = map[string]context.CancelFunc{}
	}
	if sp.workerOneShotReportAt == nil {
		sp.workerOneShotReportAt = map[string]time.Time{}
	}
	if sp.workerOneShotRef == nil {
		sp.workerOneShotRef = map[string]workerRef{}
	}
	name := w.Name
	ref := sp.workerRefLocked(w)
	// Idempotent re-entry for the same worker generation/binding and report:
	// frequent waiting rechecks must not postpone or reset an armed grace timer.
	if (sp.workerOneShotTimers[name] != nil || sp.workerOneShotCancels[name] != nil) &&
		sp.workerOneShotRef[name] == ref && sp.workerOneShotReportAt[name].Equal(reportAt) {
		return
	}
	sp.cancelWorkerOneShotRetireLocked(name)
	sp.workerOneShotGen[name]++
	gen := sp.workerOneShotGen[name]
	sp.workerOneShotReportAt[name] = reportAt
	sp.workerOneShotRef[name] = ref
	grace := sp.workerOneShotGraceLocked()
	sp.workerOneShotWG.Add(1)
	sp.workerOneShotTimers[name] = time.AfterFunc(grace, func() {
		defer sp.workerOneShotWG.Done()
		sp.runWorkerOneShotRetire(ref, gen, reportAt)
	})
}

func (sp *Super) verifyOneShotRetireLocked(ref workerRef, gen uint64, reportAt time.Time, allowOwnClosing, ignoreScreenWorked bool) (*Worker, bool) {
	if sp == nil || sp.st == nil || ref.name == "" {
		return nil, false
	}
	if sp.workerOneShotGen[ref.name] != gen {
		return nil, false
	}
	w := sp.activeWorkerForRefLocked(ref)
	if w == nil || w.Keep || w.PaneID == "" || w.WorkspaceID == "" || sp.isWorkerSpawningLocked(w) {
		return nil, false
	}
	if !allowOwnClosing && sp.gc.closing[ref.name] != nil {
		return nil, false
	}
	if !workerReportMatchesBinding(w, reportAt) || isBlockedWorkerReport(w.LastReport) {
		return nil, false
	}
	// `waiting` is allowed: it means the settlement probe observed background
	// activity, which can be a false positive (e.g. a resident agent MCP/relay
	// sidecar). The retire run re-validates with waitForPostReportDrain, the
	// live pane status, workerGCQuiet (footer + process tree) and, for local
	// panes, the structured transcript before hibernating.
	switch w.Status {
	case workerStatusStarting, workerStatusBlocked, workerStatusError, workerStatusRetrying:
		return nil, false
	}
	if w.Status == workerStatusWaiting {
		// Ordinary waiting workers are reusable session pools and must not be
		// retired through the oneshot path. Only spawn --oneshot workers or a
		// non-oneshot worker that explicitly submitted `report --done` may pass.
		if !w.OneShot {
			rt, ok := sp.workerReportState[ref.name]
			if !ok || !rt.reportAt.Equal(reportAt) || !rt.oneShotDone {
				return nil, false
			}
		}
	}
	if sp.workerTurnAt[ref.name].After(reportAt) ||
		sp.workerPromptAt[ref.name].After(reportAt) ||
		sp.gc.activity[ref.name].After(reportAt) ||
		hasTriggerForWorkerAfterLocked(sp.st.Triggers, ref.name, reportAt) ||
		sp.workerHasQueuedTriggerLocked(ref.name) {
		return nil, false
	}
	if sp.workerReportRetireVetoedLocked(w, reportAt, ignoreScreenWorked) {
		return nil, false
	}
	return w, true
}

func (sp *Super) resolveWorkerSessionForRetire(ctx context.Context, wk *Worker) string {
	sess, _, _ := sp.resolveWorkerSessionForRetireCheck(ctx, wk)
	return sess
}

func (sp *Super) resolveWorkerSessionForRetireCheck(ctx context.Context, wk *Worker) (session string, liveWorked, sessionConflict bool) {
	if wk == nil {
		return "", false, false
	}
	if s := strings.TrimSpace(wk.Session); s != "" {
		return s, false, false
	}
	if sp == nil || sp.s == nil || wk.PaneID == "" {
		return "", false, false
	}
	if sp.s.herdr != nil {
		machine := firstNonEmpty(wk.Machine, machineOf(wk.PaneID))
		if agents, err := sp.s.herdr.AgentsOnMachine(ctx, machine); err == nil {
			for _, a := range agents {
				if a.PaneID != wk.PaneID {
					continue
				}
				sessVal := ""
				if a.Session != nil {
					sessVal = sessionID(a.Session.Kind, a.Session.Value)
				}
				la := liveAgent{
					Pane:      a.PaneID,
					Name:      deref(a.Name),
					Workspace: a.WorkspaceID,
					Kind:      deref(a.Agent),
					Status:    a.AgentStatus,
					Session:   sessVal,
				}
				if !workerMatchesLivePane(wk, la, time.Time{}) || !sp.s.workerKindMatchesLive(wk.Kind, la.Kind) {
					continue
				}
				if la.Status == workerStatusWorking || la.Status == workerStatusBlocked {
					liveWorked = true
				}
				if s := strings.TrimSpace(la.Session); s != "" {
					if session == "" {
						session = s
					} else if session != s {
						sessionConflict = true
					}
				}
			}
			if liveWorked || sessionConflict || session != "" {
				return session, liveWorked, sessionConflict
			}
		}
	}
	local, m := split(wk.PaneID)
	sess := strings.TrimSpace(sp.s.titlesFor(m, ctx)[local].Session)
	if sess != "" || m != "" {
		return sess, liveWorked, sessionConflict
	}
	txKind := sp.s.resolveTranscriptKind(wk.Kind)
	switch txKind {
	case "claude":
		if p, _ := sp.s.findTranscript("claude", "", "", local, wk.Cwd); p != "" {
			sess = claudeSessionID(p)
		}
	case "codex":
		if p, _ := sp.s.findTranscript("codex", "", "", local, wk.Cwd); p != "" {
			sess = codexSessionID(p)
		}
	case "agy":
		if p, _ := sp.s.findTranscript("agy", "", "", local, wk.Cwd); p != "" {
			sess = agySessionIDFromPath(p)
		}
	default:
		if wk.Kind != "" {
			if meta, ok := readACPPaneMeta(sp.s.bridgeTranscriptDir(canonicalSessionKind(wk.Kind)), local); ok && meta.SessionID != "" {
				sess = meta.SessionID
			}
		}
	}
	return strings.TrimSpace(sess), liveWorked, sessionConflict
}

func (sp *Super) runWorkerOneShotRetire(ref workerRef, gen uint64, reportAt time.Time) {
	name := ref.name
	sp.mu.Lock()
	if sp.workerOneShotGen[name] != gen {
		sp.mu.Unlock()
		return
	}
	delete(sp.workerOneShotTimers, name)
	// For hub-local panes, defer rt.screenWorked veto until we check the local
	// structured transcript outside sp.mu so slow closing replies are never
	// falsely vetoed when the transcript confirms zero post-report tool work.
	localPane := isHubLocalPane(ref.paneID)
	w, ok := sp.verifyOneShotRetireLocked(ref, gen, reportAt, false, localPane)
	if !ok || sp.s == nil || sp.s.herdr == nil {
		sp.mu.Unlock()
		return
	}
	base := sp.workerBaseline[name]
	turnAt := sp.workerTurnAt[name]
	if sp.gc.closing == nil {
		sp.gc.closing, sp.gc.closingPane = map[string]*Worker{}, map[string]*Worker{}
	}
	sp.gc.closing[name], sp.gc.closingPane[w.PaneID] = w, w
	cfg := stopTimingsFor(sp)
	ctx, cancel := context.WithTimeout(context.Background(), max(cfg.maxWait, 0)+workerGCCloseTimeout)
	if sp.workerOneShotCancels == nil {
		sp.workerOneShotCancels = map[string]context.CancelFunc{}
	}
	sp.workerOneShotCancels[name] = cancel
	wkCopy := *cloneWorker(w)
	sp.mu.Unlock()

	defer func() {
		cancel()
		sp.mu.Lock()
		if sp.workerOneShotGen[name] == gen {
			delete(sp.workerOneShotCancels, name)
			delete(sp.workerOneShotReportAt, name)
			delete(sp.workerOneShotRef, name)
		}
		if cur := sp.gc.closing[name]; cur != nil && cur.generation == ref.generation {
			delete(sp.gc.closing, name)
		}
		if cur := sp.gc.closingPane[wkCopy.PaneID]; cur != nil && cur.generation == ref.generation {
			delete(sp.gc.closingPane, wkCopy.PaneID)
		}
		sp.mu.Unlock()
	}()

	// Let the worker finish flushing its closing assistant reply cleanly.
	// If drain times out, hits a blocked dialog, or gets canceled (e.g. via send),
	// leave the worker alive rather than interrupting active work.
	if needInterrupt, persistVeto := sp.s.waitForPostReportDrainResult(ctx, &wkCopy, cfg); ctx.Err() != nil || needInterrupt {
		if persistVeto {
			sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
		}
		return
	}

	attemptSession := strings.TrimSpace(wkCopy.Session)
	liveChk := sp.verifyLivePaneForHibernationCheck(ctx, &wkCopy, attemptSession, false)
	if liveChk.err != nil || !liveChk.ok {
		if liveChk.sessionConflict || liveChk.liveWorked {
			sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
		}
		return
	}
	if attemptSession == "" && liveChk.observedSession != "" {
		attemptSession = liveChk.observedSession
	}
	cand := workerGCCandidate{
		workerRef: ref,
		kind:      wkCopy.Kind,
	}
	screen, quiet := sp.workerGCQuietScreen(ctx, cand)
	if !quiet {
		if screen != "" {
			wkProbe := cloneWorkerWithSession(&wkCopy, attemptSession)
			if worked, sessConf := sp.confirmScreenPostReportWork(ctx, &wkProbe, base, reportAt, turnAt, screen); worked || sessConf {
				sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
			}
		}
		return
	}

	sess := strings.TrimSpace(wkCopy.Session)
	if sess == "" {
		var liveWorked, sessConf bool
		sess, liveWorked, sessConf = sp.resolveWorkerSessionForRetireCheck(ctx, &wkCopy)
		if liveWorked || sessConf {
			sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
			return
		}
		if sess == "" {
			log.Printf("worker oneshot: skipping auto-hibernate for %s (no resumable session id yet)", name)
			return
		}
		if attemptSession != "" && sess != attemptSession {
			// Observed two distinct non-empty sessions (A -> B) for the same
			// report during provisional first fill: reject and invalidate.
			sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
			return
		}
		attemptSession = sess
	}

	// Always verify hub-local panes against the structured local transcript for
	// the current report — even when no in-memory tracker exists (e.g. waiting
	// worker restored after a Hub restart) — and check screen post-report tool
	// headers when confirmed that no structured transcript exists.
	wkProbe := cloneWorkerWithSession(&wkCopy, attemptSession)
	ev := sp.checkPostReportEvidence(ctx, &wkProbe, base, reportAt, turnAt, screen)
	if !ev.clear {
		if ev.confirmedWork || ev.sessionConflict {
			sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
		}
		return
	}
	var prevTx *postReportTxSnapshot
	if ev.hasReliableTx {
		snap := ev.txSnap
		prevTx = &snap
	}
	txConfirmedIdle := ev.txConfirmedIdle

	// Phase 1: re-verify and persist Hibernating=true BEFORE closing workspace.
	// Keep `waiting` status intact across DB flush so any post-flush veto or
	// late report rolls back cleanly without losing waiting state or overwriting
	// newer updates.
	now := sp.now()
	sp.mu.Lock()
	w, ok = sp.verifyOneShotRetireLocked(ref, gen, reportAt, true, txConfirmedIdle)
	if !ok || ctx.Err() != nil {
		sp.mu.Unlock()
		return
	}
	if w.Session == "" && sp.sessionOwnedByOtherWorkerLocked(workerMachineID(w), w.Kind, attemptSession, w.Name) {
		sp.mu.Unlock()
		return
	}
	if w.Status == workerStatusWorking {
		if !sp.transitionWorkerSettledLocked(w, workerStatusDone, now) {
			sp.mu.Unlock()
			return
		}
	}
	origSession := w.Session
	if !sp.beginWorkerHibernationLocked(w, attemptSession, false) {
		sp.mu.Unlock()
		return
	}
	ref = sp.workerRefLocked(w)
	wkCopy = cloneWorkerWithSession(w, "")
	provisionalSession := origSession == "" && wkCopy.Session != ""
	sp.changedLocked()
	hasDB := sp.db != nil
	sp.mu.Unlock()
	preCloseAbort := func(sessionConflict, confirmedWork bool) workerHibernationAbortOpts {
		opts := workerHibernationAbortOpts{
			revert:         true,
			restoreSession: provisionalSession,
			prevSession:    origSession,
		}
		if (sessionConflict || confirmedWork) && !reportAt.IsZero() {
			opts.invalidateReportAt = reportAt
		}
		return opts
	}
	if hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("worker oneshot: aborting hibernate for %s (phase 1 persist failed): %v", name, err)
			sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), sp.now())
			return
		}
	}

	// Re-check live pane, single-pane workspace, identity/session, footer/proc
	// quietness, post-report transcript/screen evidence, and in-memory state
	// after DB flush in case node state, transcripts, or reports changed while
	// persistence was in flight.
	if ctx.Err() != nil {
		sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), sp.now())
		return
	}
	if liveChk := sp.verifyLivePaneForHibernationCheck(ctx, &wkCopy, wkCopy.Session, false); liveChk.err != nil || !liveChk.ok {
		sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(liveChk.sessionConflict, liveChk.liveWorked), sp.now())
		return
	}
	screen, quiet = sp.workerGCQuietScreen(ctx, cand)
	if !quiet {
		worked, sessConf := sp.confirmScreenPostReportWork(ctx, &wkCopy, base, reportAt, turnAt, screen)
		sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(sessConf, worked), sp.now())
		return
	}
	ev = sp.checkPostReportEvidenceWithPrev(ctx, &wkCopy, base, reportAt, turnAt, screen, prevTx)
	txConfirmedIdle = ev.txConfirmedIdle
	if !ev.clear {
		sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(ev.sessionConflict, ev.confirmedWork), sp.now())
		return
	}
	sp.mu.Lock()
	cur := sp.workerForRefLocked(ref)
	stillReady := cur != nil && cur.Hibernating && !cur.Stopped && !cur.Ended && !cur.Keep &&
		sp.workerOneShotGen[name] == gen &&
		workerReportMatchesBinding(cur, reportAt) && !isBlockedWorkerReport(cur.LastReport) &&
		!sp.workerTurnAt[name].After(reportAt) &&
		!sp.workerPromptAt[name].After(reportAt) &&
		!sp.gc.activity[name].After(reportAt) &&
		!hasTriggerForWorkerAfterLocked(sp.st.Triggers, name, reportAt) &&
		!sp.workerHasQueuedTriggerLocked(name) &&
		!sp.workerReportRetireVetoedLocked(cur, reportAt, txConfirmedIdle) &&
		ctx.Err() == nil
	if stillReady {
		stillReady = sp.enterIrreversibleCloseLocked(wkCopy.PaneID)
	}
	if stillReady {
		cur.HibernationClosePending = true
		sp.changedLocked()
	}
	sp.mu.Unlock()
	if !stillReady {
		sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), sp.now())
		return
	}
	defer sp.leaveIrreversibleClose(wkCopy.PaneID)
	if hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("worker oneshot: aborting hibernate for %s (close-pending persist failed): %v", name, err)
			sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), sp.now())
			return
		}
	}

	// Phase 2: close herdr workspace (lossless; preserves Session & transcript).
	if closeErr := sp.s.herdr.Call(ctx, "workspace.close", map[string]any{"workspace_id": wkCopy.WorkspaceID}, nil); closeErr != nil && !isHerdrNotFoundErr(closeErr) {
		var he *HerdrError
		if errors.As(closeErr, &he) {
			sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), sp.now())
		} else {
			sp.markClosePending(ref, wkCopy.PaneID)
			sp.abortWorkerHibernation(ref, false, sp.now())
		}
		return
	}
	sp.finalizeHibernatedWorker(ref, "oneshot 自动休眠", false, sp.now())
}
