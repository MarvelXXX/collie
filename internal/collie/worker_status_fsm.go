package collie

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
)

// Canonical Worker.Status values.
const (
	workerStatusStarting = "starting"
	workerStatusIdle     = "idle"
	workerStatusWorking  = "working"
	workerStatusDone     = "done"
	workerStatusBlocked  = "blocked"
	workerStatusWaiting  = "waiting"
	workerStatusRetrying = "retrying"
	workerStatusError    = "error"
	workerStatusUnknown  = "unknown"
	workerStatusGone     = "gone"
	workerStatusFailed   = "failed"
)

// Structured transition reasons for commitWorkerTransitionLocked.
const (
	workerTransitionSpawnFailed          = "spawn_failed"
	workerTransitionSpawnReady           = "spawn_ready"
	workerTransitionSpawnBlocked         = "spawn_blocked"
	workerTransitionStartupRecoverReady  = "startup_recover_ready"
	workerTransitionStartupRecoverWork   = "startup_recover_working"
	workerTransitionStartupRecoverBlock  = "startup_recover_blocked"
	workerTransitionStartupFailed        = "startup_failed"
	workerTransitionStartupWatchdogReady = "startup_watchdog_ready"
	workerTransitionStartupWatchdogWork  = "startup_watchdog_working"
	workerTransitionStartupWatchdogBlock = "startup_watchdog_blocked"
	workerTransitionLiveSync             = "live_sync"
	workerTransitionLiveWorking          = "live_working"
	workerTransitionLiveBlocked          = "live_blocked"
	workerTransitionResumedJitter        = "resumed_startup_jitter"
	workerTransitionStaleWorkingActive   = "stale_working_confirmed"
	workerTransitionHerdrPaneRestored    = "herdr_pane_restored"
	workerTransitionPaneMissing          = "pane_missing"
	workerTransitionNoAgentTimeout       = "no_agent_timeout"
	workerTransitionSettledBackground    = "settled_background_work"
	workerTransitionTurnSettled          = "turn_settled"
	workerTransitionDialogAnswered       = "dialog_answered"
	workerTransitionPromptDelivered      = "prompt_delivered"
	workerTransitionManualSend           = "manual_send"
	workerTransitionManualPrompt         = "manual_prompt"
	workerTransitionWorkerReport         = "worker_report"
	workerTransitionAPIErrorRetry        = "api_error_retry"
	workerTransitionAPIErrorFailed       = "api_error_failed"
	workerTransitionCLIAuthWall          = "cli_auth_wall"
	workerTransitionHardQuota            = "hard_quota_exhausted"
	workerTransitionStopRequested        = "stop_requested"
	workerTransitionStopCompleted        = "stop_completed"
	workerTransitionStopRollback         = "stop_rollback"
	workerTransitionGCStarted            = "gc_started"
	workerTransitionGCAborted            = "gc_aborted"
	workerTransitionGCHibernated         = "gc_hibernated"
	workerTransitionGCReapFault          = "gc_reap_fault"
)

// workerStatusTransitions defines the allowed directed edges for normal
// Worker.Status transitions. Recovery and cleanup edges have event-specific
// guards in isAllowedWorkerStatusTransition and the corresponding primitives.
var workerStatusTransitions = map[string]map[string]bool{
	workerStatusStarting: {
		workerStatusStarting: true,
		workerStatusIdle:     true,
		workerStatusWorking:  true,
		workerStatusDone:     true,
		workerStatusBlocked:  true,
		workerStatusUnknown:  true,
		workerStatusError:    true,
		workerStatusGone:     true,
		workerStatusFailed:   true,
	},
	workerStatusIdle: {
		workerStatusIdle:     true,
		workerStatusWorking:  true,
		workerStatusDone:     true,
		workerStatusBlocked:  true,
		workerStatusWaiting:  true,
		workerStatusRetrying: true,
		workerStatusError:    true,
		workerStatusUnknown:  true,
		workerStatusGone:     true,
		workerStatusFailed:   true,
	},
	workerStatusWorking: {
		workerStatusWorking:  true,
		workerStatusIdle:     true,
		workerStatusDone:     true,
		workerStatusBlocked:  true,
		workerStatusWaiting:  true,
		workerStatusRetrying: true,
		workerStatusError:    true,
		workerStatusUnknown:  true,
		workerStatusGone:     true,
		workerStatusFailed:   true,
	},
	workerStatusDone: {
		workerStatusDone:     true,
		workerStatusIdle:     true,
		workerStatusWorking:  true,
		workerStatusBlocked:  true,
		workerStatusWaiting:  true,
		workerStatusRetrying: true,
		workerStatusError:    true,
		workerStatusUnknown:  true,
		workerStatusGone:     true,
		workerStatusFailed:   true,
	},
	workerStatusBlocked: {
		workerStatusBlocked:  true,
		workerStatusIdle:     true,
		workerStatusWorking:  true,
		workerStatusDone:     true,
		workerStatusRetrying: true,
		workerStatusError:    true,
		workerStatusUnknown:  true,
		workerStatusGone:     true,
		workerStatusFailed:   true,
	},
	workerStatusWaiting: {
		workerStatusWaiting:  true,
		workerStatusIdle:     true,
		workerStatusWorking:  true,
		workerStatusDone:     true,
		workerStatusBlocked:  true,
		workerStatusRetrying: true,
		workerStatusError:    true,
		workerStatusGone:     true,
		workerStatusFailed:   true,
	},
	workerStatusRetrying: {
		workerStatusRetrying: true,
		workerStatusIdle:     true,
		workerStatusWorking:  true,
		workerStatusDone:     true,
		workerStatusBlocked:  true,
		workerStatusWaiting:  true,
		workerStatusError:    true,
		workerStatusGone:     true,
		workerStatusFailed:   true,
	},
	workerStatusError: {
		workerStatusError:   true,
		workerStatusIdle:    true,
		workerStatusWorking: true,
		workerStatusDone:    true,
		workerStatusBlocked: true,
		workerStatusGone:    true,
		workerStatusFailed:  true,
	},
	workerStatusUnknown: {
		workerStatusUnknown:  true,
		workerStatusIdle:     true,
		workerStatusWorking:  true,
		workerStatusDone:     true,
		workerStatusBlocked:  true,
		workerStatusRetrying: true,
		workerStatusError:    true,
		workerStatusGone:     true,
		workerStatusFailed:   true,
	},
	workerStatusGone: {
		workerStatusGone: true,
	},
	workerStatusFailed: {
		workerStatusFailed: true,
		workerStatusGone:   true,
	},
}

// isValidWorkerStatus reports whether s is one of the canonical Worker.Status values.
func isValidWorkerStatus(s string) bool {
	_, ok := workerStatusTransitions[s]
	return ok
}

// normalizeLiveWorkerStatus validates a raw live herdr agent status for syncing
// into Worker.Status. Terminal, starting, empty, or unrecognized strings are
// rejected so a transient herdr glitch never corrupts Worker.Status.
func normalizeLiveWorkerStatus(s string) (string, bool) {
	switch s {
	case workerStatusIdle, workerStatusWorking, workerStatusDone, workerStatusBlocked, workerStatusUnknown:
		return s, true
	default:
		return "", false
	}
}

// isAllowedWorkerStatusTransition reports whether transitioning a worker from
// status `from` to `to` under `reason` is permitted by the lifecycle FSM.
func isAllowedWorkerStatusTransition(from, to, reason string) bool {
	if !isValidWorkerStatus(to) {
		return false
	}
	// Legacy or synthetic fixtures with an empty initial status may enter any
	// canonical status, while "" is never accepted as a target.
	if from == "" {
		return true
	}
	if !isValidWorkerStatus(from) {
		return false
	}
	switch reason {
	case workerTransitionStopRequested, workerTransitionStopCompleted:
		return to == workerStatusGone && (reason == workerTransitionStopRequested || from == workerStatusGone)
	case workerTransitionStopRollback:
		return from == workerStatusGone
	case workerTransitionHerdrPaneRestored:
		_, ok := normalizeLiveWorkerStatus(to)
		return from == workerStatusGone && ok
	case workerTransitionGCStarted, workerTransitionGCAborted:
		return from == to
	case workerTransitionGCHibernated:
		return (from == workerStatusIdle || from == workerStatusDone || (from == workerStatusWaiting && to == workerStatusDone)) &&
			(to == workerStatusIdle || to == workerStatusDone)
	case workerTransitionGCReapFault:
		return to == workerStatusFailed && workerStatusTransitions[from][to]
	}
	if from == workerStatusGone {
		return false
	}
	if from == workerStatusFailed {
		return false
	}
	return workerStatusTransitions[from][to]
}

var (
	workerStatusViolationHookMu sync.Mutex
	workerStatusViolationHook   func(msg string)
)

func setWorkerStatusViolationHookForTest(fn func(msg string)) func() {
	workerStatusViolationHookMu.Lock()
	prev := workerStatusViolationHook
	workerStatusViolationHook = fn
	workerStatusViolationHookMu.Unlock()
	return func() {
		workerStatusViolationHookMu.Lock()
		workerStatusViolationHook = prev
		workerStatusViolationHookMu.Unlock()
	}
}

func reportWorkerStatusViolation(msg string) {
	workerStatusViolationHookMu.Lock()
	hook := workerStatusViolationHook
	workerStatusViolationHookMu.Unlock()
	if hook != nil {
		hook(msg)
		return
	}
	if testing.Testing() {
		panic("worker status FSM violation: " + msg)
	}
	log.Printf("worker status FSM violation: %s", msg)
}

// clearWorkerEndedRuntimeLocked removes all transient in-memory runtime entries
// associated with a worker name when the worker enters an ended state (or when a
// fresh generation replaces an old entry). Caller must hold sp.mu.
func (sp *Super) clearWorkerEndedRuntimeLocked(name string) {
	if sp == nil || name == "" {
		return
	}
	sp.cancelWorkerRetryLocked(name)
	sp.cancelWorkerSpawnLocked(name)
	sp.clearWorkerBlockedLocked(name)
	delete(sp.noAgent, name)
	delete(sp.workerReadyAt, name)
	delete(sp.workerSeenLive, name)
	delete(sp.workerMissed, name)
	delete(sp.workerBgCheckAt, name)
	delete(sp.workerPromptAt, name)
	delete(sp.workerBaseline, name)
	delete(sp.workerPendingAck, name)
	delete(sp.workerWatchdog, name)
	delete(sp.workerStartupWarned, name)
	delete(sp.lastScreen, name)
	delete(sp.workerReportState, name)
	delete(sp.workerReportRetireVetoes, name)
	delete(sp.workerStaleWorking, name)
	delete(sp.workerBridgeIdleProbe, name)
	delete(sp.authWallPending, name)
}

// commitWorkerTransitionLocked validates the proposed lifecycle fields before
// publishing them and reconciling runtime maps under Super.mu. Domain
// transitions prepare the proposal without touching the live Worker or timers.
func (sp *Super) commitWorkerTransitionLocked(w *Worker, candidate Worker, next, reason string) bool {
	prev := w.Status
	if !isAllowedWorkerStatusTransition(prev, next, reason) {
		reportWorkerStatusViolation(fmt.Sprintf(
			"worker=%q disallowed transition %q -> %q (reason=%q ended=%v stopped=%v)",
			w.Name, prev, next, reason, w.Ended, w.Stopped,
		))
		return false
	}
	candidate.Status = next
	if errs := workerFieldViolations(&candidate, reason); len(errs) > 0 {
		reportWorkerStatusViolation(fmt.Sprintf(
			"worker=%q invariant failure for %q -> %q (reason=%q): %s",
			w.Name, prev, next, reason, strings.Join(errs, "; "),
		))
		return false
	}
	if sp != nil && (candidate.PaneID != w.PaneID || candidate.WorkspaceID != w.WorkspaceID || candidate.Session != w.Session) {
		w.bindingAt = sp.now()
	}
	w.Status = candidate.Status
	w.Ended, w.EndedAt, w.Stopped, w.Aborted = candidate.Ended, candidate.EndedAt, candidate.Stopped, candidate.Aborted
	w.Hibernating, w.HibernationClosePending, w.PendingTermText = candidate.Hibernating, candidate.HibernationClosePending, candidate.PendingTermText
	w.StartupFailed, w.IdleSince = candidate.StartupFailed, candidate.IdleSince
	w.PaneID, w.WorkspaceID, w.WorkspaceHistory = candidate.PaneID, candidate.WorkspaceID, candidate.WorkspaceHistory
	if w.Machine != candidate.Machine {
		w.Machine = candidate.Machine
	}
	w.Session, w.stopEpoch = candidate.Session, candidate.stopEpoch
	w.LastError, w.Note, w.RetryCount = candidate.LastError, candidate.Note, candidate.RetryCount
	w.LastReport, w.ReportAt = candidate.LastReport, candidate.ReportAt
	w.ReportSession, w.ReportPaneID = candidate.ReportSession, candidate.ReportPaneID
	w.ReportWorkspaceID, w.ReportInvalidatedAt = candidate.ReportWorkspaceID, candidate.ReportInvalidatedAt
	if sp == nil || reason == workerTransitionStopRequested || reason == workerTransitionStopRollback {
		return true
	}
	if w.Ended && !w.Hibernating {
		sp.clearWorkerEndedRuntimeLocked(w.Name)
		return true
	}
	name := w.Name
	if next != workerStatusRetrying && (prev == workerStatusRetrying ||
		sp.workerRetryTimers[name] != nil || sp.workerRetryInFlight[name] || !sp.workerRetrySentAt[name].IsZero()) {
		sp.cancelWorkerRetryLocked(name)
	}
	if next != workerStatusBlocked {
		sp.clearWorkerBlockedLocked(name)
	}
	if next != workerStatusWaiting {
		delete(sp.workerBgCheckAt, name)
	}
	if next != workerStatusStarting {
		delete(sp.workerStartupWarned, name)
		switch reason {
		case workerTransitionSpawnReady, workerTransitionSpawnBlocked:
			sp.clearWorkerSpawnLocked(name, w.generation)
		default:
			if sp.isWorkerSpawningLocked(w) {
				sp.cancelWorkerSpawnLocked(name)
			}
		}
	}
	if next != workerStatusError && next != workerStatusRetrying {
		delete(sp.workerStaleWorking, name)
	}
	return true
}

func workerFieldViolations(w *Worker, reason string) []string {
	if w == nil {
		return []string{"nil worker"}
	}
	var errs []string
	isRollback := reason == workerTransitionStopRollback

	if !isValidWorkerStatus(w.Status) {
		return []string{fmt.Sprintf("invalid status %q", w.Status)}
	}

	if w.Aborted && !w.Stopped {
		errs = append(errs, "Aborted=true requires Stopped=true")
	}
	if w.Stopped {
		if !w.Ended {
			errs = append(errs, "Stopped=true requires Ended=true")
		}
		if w.Status != workerStatusGone {
			errs = append(errs, fmt.Sprintf("Stopped=true requires Status=%q, got %q", workerStatusGone, w.Status))
		}
		if w.Hibernating {
			errs = append(errs, "Stopped=true requires Hibernating=false")
		}
	}
	if w.HibernationClosePending && !w.Hibernating {
		errs = append(errs, "HibernationClosePending=true requires Hibernating=true")
	}
	if w.Hibernating && !isStartupEmptyShell(w) && !canFinishWorkerHibernation(w, false) {
		errs = append(errs, "Hibernating=true requires a bound idle worker or a startup fault")
	}

	if w.Ended {
		if !isRollback && reason != workerTransitionGCStarted && w.EndedAt.IsZero() {
			errs = append(errs, fmt.Sprintf("Ended=true requires non-zero EndedAt (status=%q)", w.Status))
		}
		if w.Hibernating && !isStartupEmptyShell(w) {
			errs = append(errs, fmt.Sprintf("only startup faults can be ended during GC (status=%q)", w.Status))
		}
		switch w.Status {
		case workerStatusGone, workerStatusFailed, workerStatusError:
			// Valid terminal statuses.
		case workerStatusIdle, workerStatusDone:
			if w.PaneID != "" || w.WorkspaceID != "" {
				errs = append(errs, fmt.Sprintf("hibernated Ended worker (%q) must clear PaneID/WorkspaceID (pane=%q ws=%q)", w.Status, w.PaneID, w.WorkspaceID))
			}
		default:
			errs = append(errs, fmt.Sprintf("non-terminal status %q cannot have Ended=true", w.Status))
		}
	} else {
		if !w.EndedAt.IsZero() {
			errs = append(errs, fmt.Sprintf("Ended=false must have zero EndedAt (got %v, status=%q)", w.EndedAt, w.Status))
		}
		if w.Status == workerStatusGone || w.Status == workerStatusFailed {
			errs = append(errs, fmt.Sprintf("terminal status %q requires Ended=true", w.Status))
		}
	}

	switch reason {
	case workerTransitionStopCompleted, workerTransitionGCHibernated, workerTransitionGCReapFault:
		if w.PaneID != "" || w.WorkspaceID != "" {
			errs = append(errs, fmt.Sprintf("reason=%q requires cleared PaneID/WorkspaceID (pane=%q ws=%q)", reason, w.PaneID, w.WorkspaceID))
		}
	case workerTransitionHerdrPaneRestored:
		if w.Stopped || w.Ended {
			errs = append(errs, fmt.Sprintf("reason=%q requires !Stopped && !Ended (stopped=%v ended=%v)", reason, w.Stopped, w.Ended))
		}
	}

	switch w.Status {
	case workerStatusStarting, workerStatusWorking, workerStatusBlocked, workerStatusWaiting, workerStatusRetrying:
		if w.IdleSince != nil {
			errs = append(errs, fmt.Sprintf("status=%q must have IdleSince==nil", w.Status))
		}
	case workerStatusError:
		if !w.Ended && w.IdleSince != nil {
			errs = append(errs, "live status=\"error\" must have IdleSince==nil")
		}
	case workerStatusGone:
		if w.IdleSince != nil {
			errs = append(errs, "status=\"gone\" must have IdleSince==nil")
		}
	}

	return errs
}

// checkWorkerStatusInvariantsLocked checks the worker and its runtime maps in
// every phase, including while Stop holds the runtime of the prior status.
func (sp *Super) checkWorkerStatusInvariantsLocked(w *Worker) []string {
	reason := ""
	if w != nil && w.Hibernating {
		reason = workerTransitionGCStarted
	}
	errs := workerFieldViolations(w, reason)
	if w == nil || w.Name == "" {
		return errs
	}
	status, ended := w.Status, w.Ended && !w.Hibernating
	if stop := sp.workerStopLocked(w); stop != nil {
		status, ended = stop.before.Status, stop.before.Ended
	} else if w.Stopped && (w.PaneID != "" || w.WorkspaceID != "") {
		errs = append(errs, "committed stop must clear PaneID/WorkspaceID")
	}
	name := w.Name
	if status != workerStatusRetrying {
		if sp.workerRetryTimers[name] != nil || sp.workerRetryInFlight[name] || !sp.workerRetrySentAt[name].IsZero() {
			errs = append(errs, fmt.Sprintf("status=%q must not retain retry timer/in-flight/sentAt state", w.Status))
		}
	}
	if status != workerStatusBlocked {
		if !sp.workerBlockedAt[name].IsZero() || sp.workerBlockedSurfaced[name] {
			errs = append(errs, fmt.Sprintf("status=%q must clear workerBlockedAt/workerBlockedSurfaced", w.Status))
		}
	}
	if status != workerStatusWaiting {
		if !sp.workerBgCheckAt[name].IsZero() {
			errs = append(errs, fmt.Sprintf("status=%q must clear workerBgCheckAt", w.Status))
		}
	}
	if status != workerStatusStarting {
		if !sp.workerStartupWarned[name].IsZero() {
			errs = append(errs, fmt.Sprintf("status=%q must clear workerStartupWarned", w.Status))
		}
		if sp.isWorkerSpawningLocked(w) {
			errs = append(errs, fmt.Sprintf("status=%q must clear workerSpawnCancels for active generation", w.Status))
		}
	}
	if status != workerStatusError && status != workerStatusRetrying {
		if _, ok := sp.workerStaleWorking[name]; ok {
			errs = append(errs, fmt.Sprintf("status=%q must clear workerStaleWorking", w.Status))
		}
	}
	if ended {
		if _, ok := sp.workerPendingAck[name]; ok {
			errs = append(errs, fmt.Sprintf("Ended=true (%q) must clear workerPendingAck", w.Status))
		}
		if !sp.workerPromptAt[name].IsZero() {
			errs = append(errs, fmt.Sprintf("Ended=true (%q) must clear workerPromptAt", w.Status))
		}
		if _, ok := sp.workerWatchdog[name]; ok {
			errs = append(errs, fmt.Sprintf("Ended=true (%q) must clear workerWatchdog", w.Status))
		}
		if _, ok := sp.lastScreen[name]; ok {
			errs = append(errs, fmt.Sprintf("Ended=true (%q) must clear lastScreen", w.Status))
		}
		if _, ok := sp.workerReportState[name]; ok {
			errs = append(errs, fmt.Sprintf("Ended=true (%q) must clear workerReportState", w.Status))
		}
		if !sp.noAgent[name].IsZero() {
			errs = append(errs, fmt.Sprintf("Ended=true (%q) must clear noAgent", w.Status))
		}
		if _, ok := sp.authWallPending[name]; ok {
			errs = append(errs, fmt.Sprintf("Ended=true (%q) must clear authWallPending", w.Status))
		}
	}
	return errs
}
