package collie

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Worker lifecycle events run under Super.mu. Async callers resolve their
// reference or observation under the same lock before applying an event.
func (sp *Super) ownsWorkerLocked(w *Worker) bool {
	return w != nil && sp.st != nil && sp.st.Workers[w.Name] == w
}

func (sp *Super) workerAcceptsLiveEventLocked(w *Worker) bool {
	return sp.ownsWorkerLocked(w) && !w.Ended && !w.Stopped && !w.Hibernating &&
		w.Status != workerStatusGone && w.Status != workerStatusFailed
}

func (sp *Super) workerCanRetryLocked(w *Worker) bool {
	return sp.workerAcceptsLiveEventLocked(w) && w.Status == workerStatusRetrying &&
		!sp.st.Settings.Paused && !sp.isQuarantinedWorkerLocked(w)
}

func (sp *Super) installWorkerGenerationLocked(w *Worker) workerRef {
	w.ID = sp.st.nextID("w_")
	name := w.Name
	if prev := sp.st.Workers[name]; prev != nil && prev.Stopped && !sp.isQuarantinedWorkerLocked(prev) {
		sp.clearStoppedWorkerQueueLocked(name, sp.now())
	}
	sp.clearWorkerEndedRuntimeLocked(name)
	sp.cancelWorkerOneShotRetireLocked(name)
	sp.clearQuarantinedWorkerLocked(name)
	delete(sp.workerTurnAt, name)
	delete(sp.workerLastPrompts, name)
	delete(sp.gc.activity, name)
	delete(sp.gc.backoff, name)
	sp.st.Workers[name] = w
	return sp.workerRefLocked(w)
}

// cloneWorkerWithSession returns a detached copy of w with Session overridden
// when session is non-empty. Used for read-only live/transcript probes outside
// Super.mu while keeping Worker lifecycle writes inside worker_transitions.go.
func cloneWorkerWithSession(w *Worker, session string) Worker {
	cp := *cloneWorker(w)
	if s := strings.TrimSpace(session); s != "" {
		cp.Session = s
	}
	return cp
}

// invalidateWorkerReportLocked persistently revokes automatic release authority
// for reportAt on w (recording both the durable ReportInvalidatedAt watermark
// and the in-memory veto) after confirming w still owns that exact report.
func (sp *Super) invalidateWorkerReportLocked(w *Worker, reportAt time.Time) bool {
	if sp == nil || !sp.ownsWorkerLocked(w) || reportAt.IsZero() || !w.ReportAt.Equal(reportAt) {
		return false
	}
	sp.recordWorkerReportRetireVetoLocked(w, reportAt, true, false)
	if w.ReportInvalidatedAt.IsZero() || w.ReportInvalidatedAt.Before(reportAt) {
		w.ReportInvalidatedAt = reportAt
		return true
	}
	return false
}

// workerReportMatchesBinding reports whether reportAt is still valid for the
// worker's current session, pane, and workspace binding. Rebinding a non-empty
// session to a different non-empty session, or moving to another pane or
// workspace, revokes the prior report's automatic release authority.
func workerReportMatchesBinding(w *Worker, reportAt time.Time) bool {
	if w == nil || reportAt.IsZero() || !w.ReportAt.Equal(reportAt) {
		return false
	}
	if !w.ReportInvalidatedAt.IsZero() && !w.ReportInvalidatedAt.Before(reportAt) {
		return false
	}
	if rs := strings.TrimSpace(w.ReportSession); rs != "" && strings.TrimSpace(w.Session) != "" && rs != strings.TrimSpace(w.Session) {
		return false
	}
	if w.ReportPaneID != "" && w.PaneID != "" && w.ReportPaneID != w.PaneID {
		return false
	}
	if w.ReportWorkspaceID != "" && w.WorkspaceID != "" && w.ReportWorkspaceID != w.WorkspaceID {
		return false
	}
	return true
}

// bindWorkerLocked records a live binding. Empty values leave the corresponding
// binding in place. Closing transitions own clearing it.
func (sp *Super) bindWorkerLocked(w *Worker, pane, workspace, session string) {
	if !sp.workerAcceptsLiveEventLocked(w) {
		return
	}
	oldSess := strings.TrimSpace(w.Session)
	newSess := strings.TrimSpace(session)
	paneChanged := pane != "" && pane != w.PaneID
	workspaceChanged := workspace != "" && workspace != w.WorkspaceID
	sessionChanged := session != "" && session != w.Session
	nonEmptyPaneRebind := w.PaneID != "" && paneChanged
	nonEmptyWorkspaceRebind := w.WorkspaceID != "" && workspaceChanged
	nonEmptySessionRebind := oldSess != "" && newSess != "" && newSess != oldSess
	if paneChanged || workspaceChanged || sessionChanged {
		w.bindingAt = sp.now()
	}
	if nonEmptyPaneRebind || nonEmptyWorkspaceRebind || nonEmptySessionRebind {
		if !w.ReportAt.IsZero() {
			w.ReportInvalidatedAt = w.ReportAt
		}
		sp.cancelWorkerOneShotRetireLocked(w.Name)
	} else if oldSess == "" && newSess != "" && !w.ReportAt.IsZero() &&
		strings.TrimSpace(w.ReportSession) == "" &&
		(w.ReportInvalidatedAt.IsZero() || w.ReportInvalidatedAt.Before(w.ReportAt)) {
		// Legitimate first empty -> non-empty session fill on the same pane
		// and workspace: associate the existing report with this session so
		// any subsequent switch to a different session invalidates it.
		w.ReportSession = newSess
	}
	if paneChanged {
		w.PaneID = pane
		delete(sp.workerStaleWorking, w.Name)
		sp.clearWorkerBlockedLocked(w.Name)
	}
	if workspace != "" {
		w.WorkspaceID = workspace
		if !slices.Contains(w.WorkspaceHistory, workspace) {
			w.WorkspaceHistory = appendUniqueWorkspace(w.WorkspaceHistory, workspace)
		}
	}
	if sessionChanged {
		w.Session = session
	}
}

func (sp *Super) clearFailedWorkerBindingLocked(ref workerRef) bool {
	w := sp.workerForRefLocked(ref)
	if w == nil || w.Status != workerStatusFailed || w.Hibernating {
		return false
	}
	w.WorkspaceHistory = remove(w.WorkspaceHistory, w.WorkspaceID)
	w.PaneID, w.WorkspaceID = "", ""
	w.bindingAt = sp.now()
	return true
}

func (sp *Super) recordWorkerDeathLocked(ref workerRef, reason string) *Worker {
	w := sp.workerForRefLocked(ref)
	if w == nil || w.Stopped || w.Hibernating || (w.Ended && w.Status == workerStatusGone) {
		return nil
	}
	if reason != "" {
		w.LastError = clip(strings.TrimSpace(reason), 200)
	} else if strings.TrimSpace(w.LastError) == "" {
		w.LastError = clip(fmt.Sprintf("%s agent exited or failed to start in pane", orStr(strings.TrimSpace(w.Kind), "worker")), 200)
	}
	return w
}

func (sp *Super) setWorkerIdleSinceLocked(w *Worker, at *time.Time) {
	if sp.workerAcceptsLiveEventLocked(w) {
		w.IdleSince = at
	}
}

func (w *Worker) markEnded(at time.Time) {
	if !w.Ended || w.EndedAt.IsZero() {
		w.EndedAt = at
	}
	w.Ended = true
}

func workerCanRestorePane(w *Worker) bool {
	return w.Status == workerStatusGone && w.PaneID != ""
}

// transitionWorkerLiveLocked handles a live status or startup observation.
// On recovery, the pane is part of the transition from gone back to live.
func (sp *Super) transitionWorkerLiveLocked(w *Worker, status, reason, restoredPane string, now time.Time) bool {
	if _, ok := normalizeLiveWorkerStatus(status); !ok || !sp.ownsWorkerLocked(w) {
		return false
	}
	next := *w
	if reason == workerTransitionHerdrPaneRestored {
		if w.Stopped || w.Hibernating || !w.Ended || w.Status != workerStatusGone || restoredPane == "" {
			return false
		}
		next.Ended, next.EndedAt, next.PaneID = false, time.Time{}, restoredPane
	} else if !sp.workerAcceptsLiveEventLocked(w) {
		return false
	}
	next.IdleSince = nil
	if status == workerStatusIdle || status == workerStatusDone {
		next.IdleSince = &now
	}
	if status == workerStatusWorking && (w.Status == workerStatusError || w.Status == workerStatusRetrying) {
		next.LastError = ""
		if !sp.workerRetryInFlight[w.Name] && sp.workerRetrySentAt[w.Name].IsZero() {
			next.RetryCount = 0
		}
	}
	if !sp.commitWorkerTransitionLocked(w, next, status, reason) {
		return false
	}
	if reason == workerTransitionHerdrPaneRestored {
		if sp.workerSeenLive == nil {
			sp.workerSeenLive = map[string]bool{}
		}
		sp.workerSeenLive[w.Name] = true
		delete(sp.workerMissed, w.Name)
	}
	switch status {
	case workerStatusWorking:
		sp.noteWorkerEnteredWorkingLocked(w.Name, now)
	case workerStatusBlocked:
		delete(sp.workerPendingAck, w.Name)
		sp.markWorkerPostReportWorkLocked(w.Name)
		sp.recordWorkerBlockedAtLocked(w.Name, now)
	}
	return true
}

func (sp *Super) transitionWorkerSettledLocked(w *Worker, status string, now time.Time) bool {
	if !sp.workerAcceptsLiveEventLocked(w) {
		return false
	}
	switch status {
	case workerStatusIdle, workerStatusDone:
		switch w.Status {
		case workerStatusError, workerStatusBlocked:
			return false
		case workerStatusStarting:
			if _, reported := sp.workerReportState[w.Name]; !reported {
				return false
			}
		}
	case workerStatusWaiting:
		if w.Status != workerStatusWorking && w.Status != workerStatusRetrying && w.Status != workerStatusIdle && w.Status != workerStatusDone {
			return false
		}
	default:
		return false
	}
	next := *w
	next.RetryCount, next.LastError, next.IdleSince = 0, "", &now
	reason := workerTransitionTurnSettled
	if status == workerStatusWaiting {
		next.IdleSince = nil
		reason = workerTransitionSettledBackground
	}
	if !sp.commitWorkerTransitionLocked(w, next, status, reason) {
		return false
	}
	delete(sp.workerWatchdog, w.Name)
	delete(sp.workerBridgeIdleProbe, w.Name)
	if status == workerStatusWaiting {
		sp.markWorkerWaitingBgLocked(w.Name)
		delete(sp.lastScreen, w.Name)
		sp.initWorkerRetryMapsLocked()
		sp.workerBgCheckAt[w.Name] = now
	} else {
		// Preserve any confirmed post-report work veto across settlement so
		// clearing workerReportState for notification dedup never re-authorizes
		// the stale report for topic release, oneshot retirement, or GC.
		if rt, ok := sp.workerReportState[w.Name]; ok && !rt.reportAt.IsZero() && (rt.lifecycleWorked || rt.screenWorked) {
			sp.recordWorkerReportRetireVetoLocked(w, rt.reportAt, rt.lifecycleWorked, rt.screenWorked)
			if rt.lifecycleWorked && w.ReportAt.Equal(rt.reportAt) {
				sp.invalidateWorkerReportLocked(w, rt.reportAt)
			}
		}
		delete(sp.workerPendingAck, w.Name)
		delete(sp.workerReportState, w.Name)
	}
	return true
}

func (sp *Super) transitionWorkerPromptLocked(w *Worker, reason string, now time.Time) bool {
	if !sp.workerAcceptsLiveEventLocked(w) {
		return false
	}
	status := w.Status
	next := *w
	switch reason {
	case workerTransitionDialogAnswered:
		if status != workerStatusBlocked {
			return false
		}
		status = workerStatusIdle
	case workerTransitionManualSend, workerTransitionManualPrompt, workerTransitionPromptDelivered:
		if reason != workerTransitionManualSend || status == workerStatusError || status == workerStatusRetrying {
			next.LastError, next.RetryCount = "", 0
		}
		if status == workerStatusError || status == workerStatusRetrying ||
			(status == workerStatusWaiting && reason != workerTransitionManualSend) {
			status = workerStatusIdle
		}
	default:
		return false
	}
	if reason == workerTransitionPromptDelivered {
		next.IdleSince = nil
	}
	if status == "" {
		// Legacy rows acquire their first status on the next live observation.
		w.LastError, w.RetryCount = next.LastError, next.RetryCount
		w.IdleSince = next.IdleSince
	} else if !sp.commitWorkerTransitionLocked(w, next, status, reason) {
		return false
	}
	if reason == workerTransitionManualSend || reason == workerTransitionPromptDelivered {
		sp.recordWorkerActivityLocked(w.Name, now)
	}
	sp.cancelWorkerOneShotRetireLocked(w.Name)
	if reason == workerTransitionPromptDelivered || reason == workerTransitionManualPrompt {
		sp.initWorkerRetryMapsLocked()
		sp.markWorkerPostReportWorkLocked(w.Name)
		sp.workerPromptAt[w.Name], sp.workerTurnAt[w.Name] = now, now
	}
	if reason == workerTransitionPromptDelivered {
		delete(sp.workerWatchdog, w.Name)
		delete(sp.lastScreen, w.Name)
		delete(sp.workerBridgeIdleProbe, w.Name)
	}
	return true
}

// recordWorkerPromptDuringHibernationLocked records a confirmed interactive
// manual prompt delivered while w is still in rollbackable Phase 1 hibernation.
// It updates activity/prompt watermarks and durably invalidates any existing
// report so the pending hibernation aborts and subsequent reloads cannot revive
// the stale report's release authority.
func (sp *Super) recordWorkerPromptDuringHibernationLocked(w *Worker, now time.Time) bool {
	if !sp.ownsWorkerLocked(w) || w.Ended || w.Stopped {
		return false
	}
	sp.recordWorkerActivityLocked(w.Name, now)
	sp.cancelWorkerOneShotRetireLocked(w.Name)
	sp.initWorkerRetryMapsLocked()
	sp.workerPromptAt[w.Name], sp.workerTurnAt[w.Name] = now, now
	sp.markWorkerPostReportWorkLocked(w.Name)
	if !w.ReportAt.IsZero() {
		return sp.invalidateWorkerReportLocked(w, w.ReportAt)
	}
	return false
}

func (sp *Super) recordWorkerReportLocked(w *Worker, text string, now time.Time) bool {
	if !sp.ownsWorkerLocked(w) {
		return false
	}
	name := w.Name
	if !sp.workerAcceptsLiveEventLocked(w) {
		w.LastReport, w.ReportAt = text, now
		w.ReportSession = strings.TrimSpace(w.Session)
		w.ReportPaneID = w.PaneID
		w.ReportWorkspaceID = w.WorkspaceID
		w.ReportInvalidatedAt = time.Time{}
		delete(sp.workerReportRetireVetoes, name)
		if w.Hibernating {
			sp.recordWorkerActivityLocked(name, now)
		}
		return true
	}
	next := *w
	next.LastReport, next.ReportAt = text, now
	next.ReportSession = strings.TrimSpace(w.Session)
	next.ReportPaneID = w.PaneID
	next.ReportWorkspaceID = w.WorkspaceID
	next.ReportInvalidatedAt = time.Time{}
	next.LastError, next.RetryCount = "", 0
	if next.IdleSince != nil {
		next.IdleSince = &now
	}
	switch w.Status {
	case workerStatusError, workerStatusRetrying, workerStatusWaiting:
		next.IdleSince = &now
		if !sp.commitWorkerTransitionLocked(w, next, workerStatusDone, workerTransitionWorkerReport) {
			return false
		}
	default:
		w.LastReport, w.ReportAt = next.LastReport, next.ReportAt
		w.ReportSession, w.ReportPaneID = next.ReportSession, next.ReportPaneID
		w.ReportWorkspaceID, w.ReportInvalidatedAt = next.ReportWorkspaceID, next.ReportInvalidatedAt
		w.LastError, w.RetryCount = next.LastError, next.RetryCount
		w.IdleSince = next.IdleSince
	}
	delete(sp.workerPromptAt, name)
	delete(sp.workerPendingAck, name)
	delete(sp.workerWatchdog, name)
	delete(sp.lastScreen, name)
	delete(sp.workerReportRetireVetoes, name)
	sp.initWorkerRetryMapsLocked()
	sp.workerReportState[name] = workerReportTrack{reportAt: now, turnAt: sp.workerTurnAt[name], paneID: w.PaneID}
	return true
}

func (sp *Super) transitionWorkerAPIErrorLocked(w *Worker, message string, retry bool, wait time.Duration) bool {
	if !sp.workerAcceptsLiveEventLocked(w) {
		return false
	}
	if retry && (sp.st.Settings.Paused || sp.isQuarantinedWorkerLocked(w)) {
		return false
	}
	next := *w
	next.IdleSince, next.LastError = nil, message
	status, reason := workerStatusError, workerTransitionAPIErrorFailed
	if retry {
		next.RetryCount++
		status, reason = workerStatusRetrying, workerTransitionAPIErrorRetry
	}
	if !sp.commitWorkerTransitionLocked(w, next, status, reason) {
		return false
	}
	delete(sp.workerPendingAck, w.Name)
	delete(sp.workerPromptAt, w.Name)
	delete(sp.workerReportState, w.Name)
	if retry {
		sp.scheduleWorkerRetryLocked(w.Name, wait, message)
	}
	return true
}

func (sp *Super) recordWorkerRetrySentLocked(w *Worker, directHash string, now time.Time) {
	name := w.Name
	sp.workerRetrySentAt[name], sp.workerTurnAt[name] = now, now
	if mark, ok := sp.workerStaleWorking[name]; ok {
		mark.retriedAt = now
		if directHash != "" {
			mark.hash = directHash
		}
		sp.workerStaleWorking[name] = mark
	}
	sp.markWorkerPostReportWorkLocked(name)
	sp.recordWorkerActivityLocked(name, now)
}

// endWorkerLocked handles an exited pane, startup failure or terminal CLI
// error. Failed workers may keep their binding for later Stop or fault GC.
func (sp *Super) endWorkerLocked(w *Worker, reason, pane, workspace string, history []string, message string, now time.Time) bool {
	if !sp.workerAcceptsLiveEventLocked(w) {
		return false
	}
	next := *w
	next.markEnded(now)
	next.PaneID, next.WorkspaceID, next.WorkspaceHistory = pane, workspace, history
	status := workerStatusFailed
	switch reason {
	case workerTransitionPaneMissing:
		status, next.IdleSince = workerStatusGone, nil
	case workerTransitionSpawnFailed, workerTransitionStartupFailed, workerTransitionNoAgentTimeout,
		workerTransitionCLIAuthWall, workerTransitionHardQuota:
		next.StartupFailed = next.StartupFailed || reason == workerTransitionStartupFailed || next.Session == ""
		if reason != workerTransitionNoAgentTimeout || next.IdleSince == nil {
			next.IdleSince = &now
		}
		if reason != workerTransitionNoAgentTimeout {
			next.Note, next.LastError = message, clip(message, 200)
			if reason == workerTransitionCLIAuthWall || reason == workerTransitionHardQuota {
				next.LastError = message
			}
		}
		if reason == workerTransitionCLIAuthWall || reason == workerTransitionHardQuota {
			status = workerStatusError
		}
	default:
		return false
	}
	return sp.commitWorkerTransitionLocked(w, next, status, reason)
}

func isBlockedWorkerReport(text string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(text)), "BLOCKED:")
}

// isWorkerAborted reports whether a stopped worker was terminated before
// finishing normally. Newly stopped workers stamp Aborted at stop time; legacy
// stopped rows fall back to missing or BLOCKED completion reports.
func isWorkerAborted(w *Worker) bool {
	if w == nil || !w.Stopped {
		return false
	}
	if w.Aborted {
		return true
	}
	return w.ReportAt.IsZero() || isBlockedWorkerReport(w.LastReport)
}

// workerStopIsAbortedLocked determines at `collie stop` time whether stopping w
// interrupts unfinished work rather than retiring a normally completed worker.
func (sp *Super) workerStopIsAbortedLocked(w *Worker) bool {
	if w == nil {
		return false
	}
	if w.Stopped {
		return isWorkerAborted(w)
	}
	if w.ReportAt.IsZero() || isBlockedWorkerReport(w.LastReport) {
		return true
	}
	switch w.Status {
	case workerStatusStarting, workerStatusBlocked, workerStatusWaiting, workerStatusRetrying, workerStatusError, workerStatusFailed:
		return true
	}
	if sp != nil {
		if sp.workerTurnAt[w.Name].After(w.ReportAt) ||
			sp.workerPromptAt[w.Name].After(w.ReportAt) ||
			hasTriggerForWorkerAfterLocked(sp.st.Triggers, w.Name, w.ReportAt) {
			return true
		}
		if sp.workerReportRetireVetoedLocked(w, w.ReportAt, false) {
			return true
		}
	}
	return false
}

func (sp *Super) beginWorkerStopLocked(w *Worker, now time.Time) *workerStop {
	if !sp.ownsWorkerLocked(w) || sp.workerStopLocked(w) != nil {
		return nil
	}
	before := *cloneWorker(w)
	sp.cancelWorkerOneShotRetireLocked(w.Name)
	next := *w
	next.stopEpoch++
	next.Stopped = true
	next.Aborted = sp.workerStopIsAbortedLocked(w)
	next.markEnded(now)
	next.Hibernating, next.HibernationClosePending, next.StartupFailed, next.IdleSince = false, false, false, nil
	if !sp.commitWorkerTransitionLocked(w, next, workerStatusGone, workerTransitionStopRequested) {
		return nil
	}
	stop := &workerStop{ref: sp.workerRefLocked(w), before: before, done: make(chan struct{})}
	if sp.workerStops == nil {
		sp.workerStops = map[string]*workerStop{}
	}
	sp.workerStops[w.Name] = stop
	sp.broadcastSSELocked()
	return stop
}

// workerStopRollback keeps the current binding and any reports received
// during close.
func workerStopRollback(w *Worker, before Worker) Worker {
	next := *w
	next.Stopped, next.Aborted, next.Ended, next.EndedAt = before.Stopped, before.Aborted, before.Ended, before.EndedAt
	next.Hibernating, next.HibernationClosePending, next.StartupFailed, next.IdleSince = before.Hibernating, before.HibernationClosePending, before.StartupFailed, before.IdleSince
	return next
}

func (sp *Super) rollbackWorkerStopLocked(w *Worker, stop *workerStop, pane, workspace string, failed []string, now time.Time) bool {
	if stop == nil || !sp.ownsWorkerLocked(w) || sp.workerStopLocked(w) != stop || !w.Stopped || w.Status != workerStatusGone {
		return false
	}
	next := workerStopRollback(w, stop.before)
	if w.PaneID != stop.ref.paneID || w.WorkspaceID != stop.ref.workspaceID || w.Session != stop.ref.session {
		next.Hibernating = false
		next.HibernationClosePending = false
	}
	status := firstNonEmpty(stop.before.Status, workerStatusUnknown)
	if !now.IsZero() {
		next.PaneID, next.WorkspaceID, next.WorkspaceHistory = pane, workspace, slices.Clone(failed)
		if !next.Ended && (status == workerStatusIdle || status == workerStatusDone) && next.IdleSince == nil {
			next.IdleSince = &now
		}
	}
	return sp.commitWorkerTransitionLocked(w, next, status, workerTransitionStopRollback)
}

func restoreWorkerBeforeStopForFlush(w *Worker, stop *workerStop) {
	next := workerStopRollback(w, stop.before)
	(*Super)(nil).commitWorkerTransitionLocked(w, next, firstNonEmpty(stop.before.Status, workerStatusUnknown), workerTransitionStopRollback)
}

func (sp *Super) finishWorkerStopAttemptLocked(stop *workerStop, code int, result map[string]any) {
	if sp.workerStops[stop.ref.name] == stop {
		delete(sp.workerStops, stop.ref.name)
	}
	stop.code, stop.result = code, result
	close(stop.done)
}

func (sp *Super) completeWorkerStopLocked(stop *workerStop, session string, failed []string, now time.Time) bool {
	w := sp.workerForRefLocked(stop.ref)
	if w == nil || sp.workerStopLocked(w) != stop || !w.Stopped {
		return false
	}
	next := *w
	next.Session = session
	next.PaneID, next.WorkspaceID, next.WorkspaceHistory = "", "", slices.Clone(failed)
	// If a normal completion report landed during the stop drain before
	// workspace close finished, clear the provisional Aborted flag.
	if next.Aborted && !next.ReportAt.IsZero() && next.ReportAt.After(stop.before.ReportAt) && !isBlockedWorkerReport(next.LastReport) {
		next.Aborted = false
	}
	if !sp.commitWorkerTransitionLocked(w, next, workerStatusGone, workerTransitionStopCompleted) {
		return false
	}
	sp.clearStoppedWorkerQueueLocked(w.Name, now)
	sp.forgetWorkerTranscripts(w.Name)
	return true
}

func (sp *Super) beginWorkerHibernationLocked(w *Worker, liveSession string, fault bool) bool {
	if !sp.ownsWorkerLocked(w) || w.Hibernating || w.Stopped {
		return false
	}
	next := *w
	next.Hibernating = true
	next.HibernationClosePending = false
	if !canFinishWorkerHibernation(&next, fault) {
		return false
	}
	if !fault && next.Session == "" {
		next.Session = liveSession
	}
	if !fault && next.Session == "" {
		return false
	}
	return sp.commitWorkerTransitionLocked(w, next, w.Status, workerTransitionGCStarted)
}

type workerHibernationAbortOpts struct {
	revert             bool
	restoreSession     bool
	prevSession        string
	invalidateReportAt time.Time
}

func (sp *Super) abortWorkerHibernationLocked(ref workerRef, revert bool, now time.Time) bool {
	return sp.abortWorkerHibernationWithOptsLocked(ref, workerHibernationAbortOpts{revert: revert}, now)
}

func (sp *Super) abortWorkerHibernationWithSessionLocked(ref workerRef, revert, restoreSession bool, prevSession string, now time.Time) bool {
	return sp.abortWorkerHibernationWithOptsLocked(ref, workerHibernationAbortOpts{
		revert:         revert,
		restoreSession: restoreSession,
		prevSession:    prevSession,
	}, now)
}

func (sp *Super) abortWorkerHibernationWithOptsLocked(ref workerRef, opts workerHibernationAbortOpts, now time.Time) bool {
	w := sp.workerForRefLocked(ref)
	if w == nil || w.Stopped {
		return false
	}
	if opts.revert && !w.Hibernating {
		return false
	}
	changed := opts.revert && w.Hibernating
	if changed {
		next := *w
		next.Hibernating = false
		next.HibernationClosePending = false
		if opts.restoreSession && next.Session == ref.session {
			next.Session = opts.prevSession
			if opts.prevSession == "" && next.ReportSession == ref.session {
				next.ReportSession = ""
			}
		}
		if !opts.invalidateReportAt.IsZero() && next.ReportAt.Equal(opts.invalidateReportAt) {
			if next.ReportInvalidatedAt.IsZero() || next.ReportInvalidatedAt.Before(opts.invalidateReportAt) {
				next.ReportInvalidatedAt = opts.invalidateReportAt
			}
			sp.recordWorkerReportRetireVetoLocked(w, opts.invalidateReportAt, true, false)
		}
		if next.Ended {
			next.markEnded(now)
		}
		if !sp.commitWorkerTransitionLocked(w, next, w.Status, workerTransitionGCAborted) {
			return false
		}
		for _, p := range []string{ref.paneID, w.PaneID} {
			if p != "" && sp.gc.closingPending[p] == w {
				delete(sp.gc.closingPending, p)
			}
		}
		sp.clearCloseRecoveryLocked(w.Name)
	} else if !opts.invalidateReportAt.IsZero() && w.ReportAt.Equal(opts.invalidateReportAt) {
		if sp.invalidateWorkerReportLocked(w, opts.invalidateReportAt) {
			changed = true
		}
	}
	if sp.gc.backoff == nil {
		sp.gc.backoff = map[string]time.Time{}
	}
	sp.gc.backoff[w.Name] = now.Add(defaultWorkerGCFailBackoff)
	return changed
}

func canFinishWorkerHibernation(w *Worker, fault bool) bool {
	if w == nil || w.Stopped {
		return false
	}
	if fault {
		return isStartupEmptyShell(w)
	}
	return w.Hibernating && !w.Ended && w.PaneID != "" && w.WorkspaceID != "" &&
		(w.Status == workerStatusIdle || w.Status == workerStatusDone ||
			(w.Status == workerStatusWaiting && !w.ReportAt.IsZero()))
}

func (sp *Super) completeWorkerHibernationLocked(ref workerRef, fault bool, lastActive, now time.Time) bool {
	w := sp.workerForRefLocked(ref)
	if !canFinishWorkerHibernation(w, fault) {
		return false
	}
	next := *w
	next.Machine = workerMachineID(w)
	next.markEnded(now)
	next.Hibernating, next.HibernationClosePending, next.PendingTermText, next.StartupFailed = false, false, false, false
	if !lastActive.IsZero() {
		next.IdleSince = &lastActive
	}
	next.PaneID, next.WorkspaceID = "", ""
	status, reason := workerStatusIdle, workerTransitionGCHibernated
	if fault {
		status, reason = workerStatusFailed, workerTransitionGCReapFault
	} else if !w.ReportAt.IsZero() {
		status = workerStatusDone
	}
	if !sp.commitWorkerTransitionLocked(w, next, status, reason) {
		return false
	}
	if ref.paneID != "" {
		if sp.gc.closingPending[ref.paneID] == w {
			delete(sp.gc.closingPending, ref.paneID)
		}
		delete(sp.gc.pendingTermText, ref.paneID)
	}
	sp.clearCloseRecoveryLocked(w.Name)
	sp.recordRecentlyClosedPaneLocked(ref.paneID, now)
	for _, th := range sp.st.Threads {
		if th != nil {
			th.Subscribers = remove(th.Subscribers, w.Name)
		}
	}
	sp.forgetWorkerTranscripts(w.Name)
	return true
}
