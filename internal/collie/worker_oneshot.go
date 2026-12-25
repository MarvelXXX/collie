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
		reportAt.IsZero() ||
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
	if w.ReportAt.IsZero() || !w.ReportAt.Equal(reportAt) || isBlockedWorkerReport(w.LastReport) {
		return nil, false
	}
	// `waiting` is allowed for opted-in oneshots: it means settlement observed
	// background activity, which can clear or be a false positive. The retire run
	// re-validates with waitForPostReportDrain, live pane status, workerGCQuiet
	// (footer + tri-state local process probe), and local transcript before closing.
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
		hasTriggerForWorkerAfterLocked(sp.st.Triggers, ref.name, reportAt) {
		return nil, false
	}
	if rt, ok := sp.workerReportState[ref.name]; ok && rt.reportAt.Equal(reportAt) {
		if rt.lifecycleWorked {
			return nil, false
		}
		if rt.screenWorked && !ignoreScreenWorked {
			return nil, false
		}
	}
	return w, true
}

func (sp *Super) resolveWorkerSessionForRetire(ctx context.Context, wk *Worker) string {
	if wk == nil {
		return ""
	}
	if s := strings.TrimSpace(wk.Session); s != "" {
		return s
	}
	if sp == nil || sp.s == nil || wk.PaneID == "" {
		return ""
	}
	if sp.s.herdr != nil {
		if agents, _, err := sp.s.herdr.AgentsWithStatus(ctx); err == nil {
			for _, a := range agents {
				if a.PaneID == wk.PaneID && a.Session != nil {
					if s := strings.TrimSpace(sessionID(a.Session.Kind, a.Session.Value)); s != "" {
						return s
					}
				}
			}
		}
	}
	local, m := split(wk.PaneID)
	sess := strings.TrimSpace(sp.s.titlesFor(m, ctx)[local].Session)
	if sess != "" || m != "" {
		return sess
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
	return strings.TrimSpace(sess)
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
		delete(sp.workerOneShotReportAt, name)
		delete(sp.workerOneShotRef, name)
		sp.mu.Unlock()
		return
	}
	rt, hasReportTrack := sp.workerReportState[name]
	hasMatchingReportTrack := hasReportTrack && rt.reportAt.Equal(reportAt)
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
	if needInterrupt := sp.s.waitForPostReportDrain(ctx, &wkCopy, cfg); ctx.Err() != nil || needInterrupt {
		return
	}

	panes, err := sp.s.herdr.PanesOnMachine(ctx, firstNonEmpty(wkCopy.Machine, machineOf(wkCopy.PaneID)))
	if err != nil {
		return
	}
	wsCount := 0
	var target *Pane
	for i := range panes {
		if panes[i].WorkspaceID == wkCopy.WorkspaceID {
			wsCount++
			if panes[i].ID == wkCopy.PaneID {
				target = &panes[i]
			}
		}
	}
	if wsCount != 1 || target == nil || target.AgentStatus == "working" || target.AgentStatus == "waiting" || target.AgentStatus == "blocked" {
		return
	}
	cand := workerGCCandidate{
		workerRef: ref,
		kind:      wkCopy.Kind,
	}
	if !sp.workerGCQuiet(ctx, cand) {
		return
	}

	// When a hub-local worker still has an active post-report tracker (e.g.
	// reported while already idle/done before workerSettled cleared it), verify
	// against the structured local transcript: confirmed no post-report tool
	// work overrides screenWorked, while real post-report tool work aborts.
	txConfirmedIdle := false
	if localPane && hasMatchingReportTrack {
		outcome := sp.inspectWorkerTurnOutcome(ctx, &wkCopy, base, reportAt, turnAt, false)
		if outcome.hasTranscript {
			if outcome.txPostReportWorked {
				return
			}
			txConfirmedIdle = true
		}
	}

	sess := sp.resolveWorkerSessionForRetire(ctx, &wkCopy)
	if sess == "" {
		log.Printf("worker oneshot: skipping auto-hibernate for %s (no resumable session id yet)", name)
		return
	}

	// Phase 1: re-verify and persist Hibernating=true BEFORE closing workspace.
	now := sp.now()
	sp.mu.Lock()
	w, ok = sp.verifyOneShotRetireLocked(ref, gen, reportAt, true, txConfirmedIdle)
	if !ok || ctx.Err() != nil {
		sp.mu.Unlock()
		return
	}
	if w.Status == workerStatusWorking {
		if !sp.transitionWorkerSettledLocked(w, workerStatusDone, now) {
			sp.mu.Unlock()
			return
		}
	}
	if !sp.beginWorkerHibernationLocked(w, sess, false) {
		sp.mu.Unlock()
		return
	}
	ref = sp.workerRefLocked(w)
	sp.changedLocked()
	hasDB := sp.db != nil
	sp.mu.Unlock()
	if hasDB {
		sp.flush()
	}

	// Re-check after DB flush in case `collie send` raced with Phase 1.
	if ctx.Err() != nil || !sp.workerGCQuiet(ctx, cand) {
		sp.abortWorkerHibernation(ref, true, sp.now())
		return
	}
	sp.mu.Lock()
	cur := sp.workerForRefLocked(ref)
	stillReady := cur != nil && cur.Hibernating && !cur.Stopped && !cur.Ended && !cur.Keep &&
		sp.workerOneShotGen[name] == gen &&
		cur.ReportAt.Equal(reportAt) && !isBlockedWorkerReport(cur.LastReport) &&
		!sp.workerTurnAt[name].After(reportAt) &&
		!sp.workerPromptAt[name].After(reportAt) &&
		!sp.gc.activity[name].After(reportAt) &&
		!hasTriggerForWorkerAfterLocked(sp.st.Triggers, name, reportAt)
	sp.mu.Unlock()
	if !stillReady {
		sp.abortWorkerHibernation(ref, true, sp.now())
		return
	}

	// Phase 2: close herdr workspace (lossless; preserves Session & transcript).
	if closeErr := sp.s.herdr.Call(ctx, "workspace.close", map[string]any{"workspace_id": wkCopy.WorkspaceID}, nil); closeErr != nil && !isHerdrNotFoundErr(closeErr) {
		var he *HerdrError
		sp.abortWorkerHibernation(ref, errors.As(closeErr, &he), sp.now())
		return
	}
	sp.finalizeHibernatedWorker(ref, "oneshot 自动休眠", false, sp.now())
}
