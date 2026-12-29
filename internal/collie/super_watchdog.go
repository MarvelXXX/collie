package collie

import (
	"context"
	"crypto/sha1"
	"fmt"
	"log"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// ---------------------------------------------------------------- watchdog

type queueTarget struct {
	trigger *Trigger
	target  string
}

type queueTimeoutCounts struct {
	Worker   map[string]int `json:"worker"`
	MainChat int            `json:"main_chat"`
}

const defaultQueueStallNotifyThreshold = 3 * time.Minute

func queueTimeoutThreshold() time.Duration {
	seconds := envInt("COLLIE_QUEUE_TIMEOUT_SEC", 45)
	if seconds <= 0 || int64(seconds) > math.MaxInt64/int64(time.Second) {
		return 45 * time.Second
	}
	return time.Duration(seconds) * time.Second
}

func (sp *Super) queueStallNotifyThresholdLocked() time.Duration {
	if sp != nil && sp.queueStallThreshold > 0 {
		return sp.queueStallThreshold
	}
	seconds := envInt("COLLIE_QUEUE_STALL_NOTIFY_SEC", int(defaultQueueStallNotifyThreshold/time.Second))
	if seconds <= 0 || int64(seconds) > math.MaxInt64/int64(time.Second) {
		return defaultQueueStallNotifyThreshold
	}
	return time.Duration(seconds) * time.Second
}

func queueStallNotifyKey(triggerID, target string) string {
	return triggerID + "\x00" + target
}

func (sp *Super) scanQueueTimeouts() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.queueTimeoutsLocked(true)
}

// Count only outstanding targets. A scan also remembers which waits have
// already been logged and injects a one-time lightweight `queue_stalled` notice
// to the Router when a queued worker message waits past the stall threshold
// (default 3m). Reading the queue never schedules work or writes state.
func (sp *Super) queueTimeoutsLocked(scan bool) queueTimeoutCounts {
	now, threshold := sp.now(), queueTimeoutThreshold()
	stallThreshold := sp.queueStallNotifyThresholdLocked()
	stats := queueTimeoutCounts{Worker: make(map[string]int)}
	due := make(map[queueTarget]bool)
	activeQueued := make(map[string]bool)
	type stalledNotice struct {
		trigger *Trigger
		worker  *Worker
		waited  time.Duration
	}
	var stalled []stalledNotice
	for _, t := range sp.st.Triggers {
		if t == nil || t.Status != "queued" || sp.isQuarantinedTriggerLocked(t) {
			continue
		}
		if sp.st.Settings.Paused || t.At.IsZero() {
			continue
		}
		waited := now.Sub(t.At)
		if scan && t.ID != "" {
			for _, target := range t.Targets {
				if target != "" && target != routerName {
					activeQueued[queueStallNotifyKey(t.ID, target)] = true
				}
			}
		}
		if waited < threshold {
			continue
		}
		if routerTriggerPriority(t) == routerTriggerPrioHumanMain &&
			(len(t.Targets) == 0 || slices.Contains(t.Targets, routerName)) &&
			!sp.isChatDeleteHeldLocked(t, now) && !sp.routerDelivering[t.ID] && !sp.isRouterTriggerHandledLocked(t.ID) {
			due[queueTarget{t, routerName}] = true
			stats.MainChat++
		}
		for _, target := range t.Targets {
			key := queueTarget{t, target}
			w := sp.st.Workers[target]
			if target == "" || target == routerName || due[key] || sp.workerQueueDelivering[key] > 0 ||
				(w != nil && (w.Stopped || (w.Ended && !workerCanRestorePane(w)) || sp.workerStopLocked(w) != nil || sp.isQuarantinedWorkerLocked(w))) {
				continue
			}
			due[key] = true
			stats.Worker[target]++
			if scan && stallThreshold > 0 && waited >= stallThreshold && t.ID != "" &&
				w != nil && !w.Ended && !w.Hibernating && !sp.isWorkerSlotWaitingLocked(w) {
				nkey := queueStallNotifyKey(t.ID, target)
				if !sp.queueStalledNotified[nkey] {
					stalled = append(stalled, stalledNotice{trigger: t, worker: w, waited: waited})
				}
			}
		}
	}
	if scan && !sp.st.Settings.Paused {
		for key := range due {
			if !sp.queueTimedOut[key] {
				log.Printf("queue timeout: target=%q trigger=%q waited_sec=%d", key.target, key.trigger.ID, now.Sub(key.trigger.At)/time.Second)
			}
		}
		sp.queueTimedOut = due
		for k := range sp.queueStalledNotified {
			if !activeQueued[k] {
				delete(sp.queueStalledNotified, k)
			}
		}
		if len(stalled) > 0 {
			if sp.queueStalledNotified == nil {
				sp.queueStalledNotified = map[string]bool{}
			}
			bin := sp.cliBin()
			for _, st := range stalled {
				nkey := queueStallNotifyKey(st.trigger.ID, st.worker.Name)
				if sp.queueStalledNotified[nkey] {
					continue
				}
				sp.queueStalledNotified[nkey] = true
				summary := fmt.Sprintf("queued message %s for worker %s waited %s (%s).", st.trigger.ID, st.worker.Name, st.waited.Round(time.Second), orStr(st.worker.Status, workerStatusUnknown))
				preview := clip(oneLine(st.trigger.Text), 120)
				text := fmt.Sprintf("queue_stalled: %s Preview: %q. Use `%s send --interrupt %s ...` to steer immediately, `%s queue cancel %s` to drop, or wait.",
					summary, preview, bin, st.worker.Name, bin, st.trigger.ID)
				meta := workerTriggerMeta(st.worker, workerTriggerQueueStalled, summary)
				meta["queued_trigger_id"] = st.trigger.ID
				sp.ingestLocked("system", orStr(st.worker.Thread, st.trigger.Thread), "watchdog", text, "", "", st.worker.Name, meta)
			}
		}
	}
	return stats
}

// workerWatchdogThreshold returns the stall threshold for a worker's Nth
// reminder within the same continuous working turn, backing off exponentially
// (for the default 12m base: 12m → 30m → 60m, capped at 60m).
func workerWatchdogThreshold(base time.Duration, alerts int) time.Duration {
	if base <= 0 {
		return 0
	}
	switch {
	case alerts <= 0:
		return base
	case alerts == 1:
		return base * 5 / 2
	default:
		return base * 5
	}
}

// workerWatchdogActiveThreshold returns the deadlock safety threshold when a
// working worker has live execution activity (an active background shell,
// monitor, or local child process), eliminating 12m/30m false alarms during
// legitimate long-running commands while still surfacing deadlocks after 5×
// base (60m for the default 12m setting).
func workerWatchdogActiveThreshold(base time.Duration, alerts int) time.Duration {
	if base <= 0 {
		return 0
	}
	th := workerWatchdogThreshold(base, alerts)
	if floor := base * 5; floor > th {
		return floor
	}
	return th
}

func (sp *Super) workerHasLocalProcessWork(ctx context.Context, paneID, kind string) bool {
	if sp != nil && sp.watchdogLocalWorkFn != nil {
		return sp.watchdogLocalWorkFn(ctx, paneID, kind)
	}
	if sp == nil || sp.s == nil {
		return false
	}
	return sp.s.paneHasLocalWork(ctx, paneID, kind)
}

// workerTranscriptHasActiveTool reports whether parsed transcript messages for
// the latest turn show an in-flight tool call without a subsequent terminal error.
func workerTranscriptHasActiveTool(msgs []*Message) bool {
	if len(msgs) == 0 {
		return false
	}
	turnStart := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil && (msgs[i].Kind == "user" || msgs[i].Kind == "retry") {
			turnStart = i + 1
			break
		}
	}
	hasRunningTool := false
	for _, m := range msgs[turnStart:] {
		if m == nil {
			continue
		}
		switch m.Kind {
		case "tool":
			switch strings.ToLower(strings.TrimSpace(m.Status)) {
			case "running", "in_progress", "pending":
				hasRunningTool = true
			}
		case "assistant":
			if m.Error {
				hasRunningTool = false
			}
		}
	}
	return hasRunningTool
}

// screenHasActiveACPTool checks an ACP bridge pane screen for an in-flight
// `● <tool>` indicator when no local transcript file is available.
func screenHasActiveACPTool(screen string) bool {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	start := 0
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "> ") {
			start = i + 1
			break
		}
	}
	openTools := 0
	for _, raw := range lines[start:] {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if t == "❯" || strings.HasPrefix(t, "⚠ Error:") {
			return false
		}
		switch {
		case strings.HasPrefix(t, "● "):
			openTools++
		case strings.HasPrefix(t, "✓ "), strings.HasPrefix(t, "✗ "):
			if openTools > 0 {
				openTools--
			}
		}
	}
	return openTools > 0
}

// workerHasActiveACPTool reports whether an ACP/bridge worker is currently
// executing an in-flight tool call (e.g. a long-running remote/sandboxed tool
// whose process does not appear under the local PTY shell).
func (sp *Super) workerHasActiveACPTool(w *Worker, sess, paneID, screen string) bool {
	if sp == nil || sp.s == nil || w == nil {
		return false
	}
	if !isBridgeOrACPWorkerKind(sp.s, w.Kind) {
		return false
	}
	if workerMachineID(w) == "" && isHubLocalPane(paneID) {
		txKind := sp.s.resolveTranscriptKind(w.Kind)
		localPane, _ := split(paneID)
		var txPath, txFormat string
		if sess != "" {
			txPath, txFormat = sp.s.findTranscript(txKind, "id", sess, localPane, w.Cwd)
		}
		if txPath == "" && localPane != "" {
			txPath, txFormat = sp.s.findTranscript(txKind, "", "", localPane, w.Cwd)
		}
		if txPath != "" {
			tr := newTranscript(txPath, txFormat)
			tr.openTail()
			if msgs := tr.view(); len(msgs) > 0 {
				return workerTranscriptHasActiveTool(msgs)
			}
		}
	}
	return screenHasActiveACPTool(screen)
}

// watchdog is the external control loop: it restarts the router when work is
// waiting and flags workers that look stuck (screen unchanged while working).
func (sp *Super) watchdog(ctx context.Context, live map[string]liveAgent, routerAlive, routerStale bool) {
	sp.watchdogAt(ctx, live, routerAlive, routerStale, sp.now())
}

func (sp *Super) watchdogAt(ctx context.Context, live map[string]liveAgent, routerAlive, routerStale bool, now time.Time) {
	sp.mu.Lock()
	stall := time.Duration(sp.st.Settings.StallMinutes) * time.Minute
	var watch []workerObservation
	for _, w := range sp.st.Workers {
		if w != nil && !w.Ended && !w.Stopped && w.Status == workerStatusWorking && !sp.isQuarantinedWorkerLocked(w) {
			watch = append(watch, sp.observeWorkerLocked(w))
		}
	}
	sp.mu.Unlock()
	for _, obs := range watch {
		sp.watchWorker(ctx, obs, live[obs.name], stall, now)
	}
	sp.watchStartingWorkersAt(ctx, live, now)
	sp.watchRouter(ctx, live, stall, routerStale, now)
}

const workerWatchdogRescanInterval = 15 * time.Second

func (sp *Super) watchWorker(ctx context.Context, obs workerObservation, a liveAgent, stall time.Duration, now time.Time) {
	sp.watchWorkerAt(ctx, obs, a, stall, now, false)
}

// readSampleTime keeps explicit synthetic timestamps exact unless an injected
// clock moved forward during the read; live callers always sample sp.now()
// immediately after the read completes so slow remote reads are not backdated.
func (sp *Super) readSampleTime(now, nowBefore time.Time, useLiveClock bool) time.Time {
	if useLiveClock {
		return sp.now()
	}
	if sp != nil && sp.nowFn != nil {
		if after := sp.now(); after.After(nowBefore) {
			return after
		}
	}
	return now
}

func (sp *Super) watchWorkerAt(ctx context.Context, obs workerObservation, a liveAgent, stall time.Duration, now time.Time, useLiveClock bool) {
	if a.Pane == "" || (obs.paneID != "" && a.Pane != "" && obs.paneID != a.Pane) {
		return
	}
	readStart := time.Now()
	nowBefore := sp.now()
	res, err := sp.s.herdr.Read(ctx, a.Pane, "detection", "text", 0)
	if err != nil {
		if probeExpired(ctx) {
			sp.logWorkerProbeExpired(obs.name, a.Pane, "watchdog", time.Since(readStart), sp.now())
		}
		return
	}
	now = sp.readSampleTime(now, nowBefore, useLiveClock)
	h, workingHint := progressHashWithHint(res.Text)
	sp.mu.Lock()
	w := sp.observedWorkerLocked(obs)
	if w == nil {
		sp.mu.Unlock()
		return
	}
	snapshot := *cloneWorker(w)
	prevMark := sp.lastScreen[obs.name]
	_, hasPendingWall := sp.authWallPending[obs.name]
	skipRegexScan := h != "" &&
		prevMark.hash == h &&
		!hasPendingWall &&
		!prevMark.scanAt.IsZero() &&
		prevMark.paneID == a.Pane &&
		prevMark.title == a.TerminalTitle &&
		prevMark.workingHint == workingHint &&
		!now.Before(prevMark.scanAt) &&
		now.Sub(prevMark.scanAt) < workerWatchdogRescanInterval
	sp.mu.Unlock()
	if !skipRegexScan {
		sp.watchdogRegexScans.Add(1)
		lines := strings.Split(strings.ReplaceAll(res.Text, "\r\n", "\n"), "\n")
		boundary := analyzeCollieInputBoundary(lines, sp.workerAuthDetectOptions(&snapshot))
		start := workerRetryStart(lines, boundary)
		if wall, ok := detectCLIAuthWallWithBoundary(lines, boundary, start); ok {
			if sp.confirmWorkerAuthWall(obs, a.Pane, wall, now) {
				sp.failWorkerCLIAuthWall(obs, wall)
			}
			return
		}
		tail := workerActiveDiagnosticTail(workerScreenLines(lines, boundary, start))
		if msg, ok := workerHardQuotaLine(tail); ok {
			// Hard quota exhaustion cannot be fixed by the CLI's built-in retries;
			// abort early so the Router can switch to a backup engine.
			if sp.confirmWorkerAuthWall(obs, a.Pane, cliAuthWall{Rule: workerHardQuotaRule, Reason: msg}, now) {
				sp.failWorkerHardQuota(obs, msg)
			}
			return
		}
		if errInfo, ok := sp.detectWorkerStaleAPIErrorWithLines(ctx, &snapshot, res.Text, a.TerminalTitle, tail); ok {
			if sp.confirmWorkerAuthWall(obs, a.Pane, cliAuthWall{Rule: workerStaleAPIErrorRule, Reason: errInfo.Message}, now) {
				sp.mu.Lock()
				if w := sp.observedWorkerLocked(obs); w != nil {
					sp.handleWorkerStaleWorkingErrorLocked(w, a.Pane, errInfo, h, now)
				}
				sp.mu.Unlock()
			}
			return
		}
	}
	txMod, hasTxMod := sp.s.workerTranscriptModTime(snapshot.Kind, firstNonEmpty(snapshot.Session, a.Session), a.Pane, workerMachineID(&snapshot), snapshot.Cwd)
	sp.mu.Lock()
	w = sp.observedWorkerLocked(obs)
	if w == nil {
		sp.mu.Unlock()
		return
	}
	if !skipRegexScan {
		delete(sp.authWallPending, obs.name)
	}
	sp.observeWorkerPostReportScreenLocked(obs.name, a.Pane, res, now)
	if sp.lastScreen == nil {
		sp.lastScreen = map[string]screenMark{}
	}
	if sp.workerWatchdog == nil {
		sp.workerWatchdog = map[string]workerWatchdogState{}
	}
	turnAt := sp.workerTurnAt[obs.name]
	ws := sp.workerWatchdog[obs.name]
	if (!turnAt.IsZero() && !ws.turnAt.Equal(turnAt)) || (!w.ReportAt.IsZero() && !ws.lastAlertAt.IsZero() && w.ReportAt.After(ws.lastAlertAt)) {
		ws = workerWatchdogState{turnAt: turnAt}
	} else if ws.turnAt.IsZero() && !turnAt.IsZero() {
		ws.turnAt = turnAt
	}
	m := sp.lastScreen[obs.name]
	if m.hash != h {
		sp.lastScreen[obs.name] = screenMark{
			hash:        h,
			since:       now,
			txMod:       txMod,
			scanAt:      now,
			paneID:      a.Pane,
			title:       a.TerminalTitle,
			workingHint: workingHint,
		}
		sp.workerWatchdog[obs.name] = ws
		sp.mu.Unlock()
		sp.maybeSelfHealBridgeStaleWorking(ctx, obs, &snapshot, a, res.Text, h, now)
		return
	}
	if !skipRegexScan {
		m.scanAt = now
		m.paneID = a.Pane
		m.title = a.TerminalTitle
		m.workingHint = workingHint
		sp.lastScreen[obs.name] = m
	}
	if hasTxMod && !txMod.IsZero() {
		if !m.txMod.IsZero() && txMod.After(m.txMod) {
			// Active transcript/output stream progress resets the stall clock
			// even when the bottom terminal viewport looks unchanged.
			m.since = now
			m.txMod = txMod
			m.flag = false
			sp.lastScreen[obs.name] = m
			sp.workerWatchdog[obs.name] = ws
			delete(sp.workerBridgeIdleProbe, obs.name)
			sp.mu.Unlock()
			return
		}
		if m.txMod.IsZero() {
			m.txMod = txMod
			sp.lastScreen[obs.name] = m
		}
	}
	baseThreshold := workerWatchdogThreshold(stall, ws.alerts)
	if baseThreshold <= 0 || now.Sub(m.since) < baseThreshold || (!ws.lastAlertAt.IsZero() && now.Sub(ws.lastAlertAt) < baseThreshold) {
		sp.workerWatchdog[obs.name] = ws
		sp.mu.Unlock()
		sp.maybeSelfHealBridgeStaleWorking(ctx, obs, &snapshot, a, res.Text, h, now)
		return
	}
	if isBridgeOrACPWorkerKind(sp.s, firstNonEmpty(a.Kind, snapshot.Kind)) && workerMachineID(&snapshot) == "" && isHubLocalPane(a.Pane) {
		sp.workerWatchdog[obs.name] = ws
		sp.mu.Unlock()
		if sp.maybeSelfHealBridgeStaleWorking(ctx, obs, &snapshot, a, res.Text, h, now) {
			return
		}
		sp.mu.Lock()
		w = sp.observedWorkerLocked(obs)
		if w == nil {
			sp.mu.Unlock()
			return
		}
		turnAt = sp.workerTurnAt[obs.name]
		ws = sp.workerWatchdog[obs.name]
		if (!turnAt.IsZero() && !ws.turnAt.Equal(turnAt)) || (!w.ReportAt.IsZero() && !ws.lastAlertAt.IsZero() && w.ReportAt.After(ws.lastAlertAt)) {
			ws = workerWatchdogState{turnAt: turnAt}
		} else if ws.turnAt.IsZero() && !turnAt.IsZero() {
			ws.turnAt = turnAt
		}
		m = sp.lastScreen[obs.name]
		if m.hash != h {
			sp.workerWatchdog[obs.name] = ws
			sp.mu.Unlock()
			return
		}
	}
	activeReason := ""
	if hasBackground(res.Text) {
		activeReason = "active background shell/monitor"
	} else {
		isLocal := workerMachineID(&snapshot) == ""
		isBridgeACP := isBridgeOrACPWorkerKind(sp.s, firstNonEmpty(a.Kind, snapshot.Kind))
		if isLocal || isBridgeACP {
			acpSess := firstNonEmpty(snapshot.Session, a.Session)
			acpSnap := snapshot
			acpSnap.Kind = firstNonEmpty(a.Kind, snapshot.Kind)
			sp.mu.Unlock()
			hasChild := false
			if isLocal {
				hasChild = sp.workerHasLocalProcessWork(ctx, a.Pane, snapshot.Kind)
			}
			hasACPTool := false
			if !hasChild && isBridgeACP {
				hasACPTool = sp.workerHasActiveACPTool(&acpSnap, acpSess, a.Pane, res.Text)
			}
			sp.mu.Lock()
			w = sp.observedWorkerLocked(obs)
			if w == nil {
				sp.mu.Unlock()
				return
			}
			turnAt = sp.workerTurnAt[obs.name]
			ws = sp.workerWatchdog[obs.name]
			if (!turnAt.IsZero() && !ws.turnAt.Equal(turnAt)) || (!w.ReportAt.IsZero() && !ws.lastAlertAt.IsZero() && w.ReportAt.After(ws.lastAlertAt)) {
				ws = workerWatchdogState{turnAt: turnAt}
			} else if ws.turnAt.IsZero() && !turnAt.IsZero() {
				ws.turnAt = turnAt
			}
			m = sp.lastScreen[obs.name]
			if m.hash != h {
				sp.workerWatchdog[obs.name] = ws
				sp.mu.Unlock()
				return
			}
			if hasChild {
				activeReason = "active child process"
			} else if hasACPTool {
				activeReason = "active ACP tool call"
			}
		}
	}
	threshold := baseThreshold
	if activeReason != "" {
		threshold = workerWatchdogActiveThreshold(stall, ws.alerts)
	}
	var fireMins int
	if threshold > 0 && now.Sub(m.since) >= threshold && (ws.lastAlertAt.IsZero() || now.Sub(ws.lastAlertAt) >= threshold) {
		ws.alerts++
		ws.lastAlertAt = now
		sp.workerWatchdog[obs.name] = ws
		m.flag = true
		sp.lastScreen[obs.name] = m
		fireMins = int(now.Sub(m.since).Minutes())
		if minTh := int(threshold.Minutes()); fireMins < minTh {
			fireMins = minTh
		}
	} else {
		sp.workerWatchdog[obs.name] = ws
	}
	if fireMins > 0 {
		summary := fmt.Sprintf("worker %s no progress for %dm ('working').", w.Name, fireMins)
		if activeReason != "" {
			summary = fmt.Sprintf("worker %s no output progress for %dm ('working', %s — verify not deadlocked).", w.Name, fireMins, activeReason)
		}
		text := fmt.Sprintf("watchdog: %s Check `%s show %s`.", summary, sp.cliBin(), w.Name)
		sp.ingestLocked("system", w.Thread, "watchdog", text, "", "", w.Name, workerTriggerMeta(w, workerTriggerWatchdog, summary))
	}
	sp.mu.Unlock()
}

func (sp *Super) hasStartingRecoveryPending() bool {
	if sp == nil {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.startingRecoveryPending
}

// recoverStartingWorkers reconciles DB-loaded workers stuck in "starting"
// across a Hub restart. For each non-ended, non-stopped starting worker whose
// machine answered, it locates the surviving herdr pane by PaneID, WorkspaceID,
// or workspace label (ws.Label == w.Name && machineOf(ws.ID) == w.Machine):
//   - Found: re-binds PaneID/WorkspaceID, calls agent.rename + herdr.Remember,
//     reads detection screen, and handles auth wall (fail), blocked/screenAsks
//     (workerSettled blocked=true), or adopts its live status.
//   - Not found: converges to failed/StartupFailed=true and notifies the Router.
func (sp *Super) recoverStartingWorkers(ctx context.Context) {
	sp.recoverStartingWorkersBatch(ctx, 0)
}

func (sp *Super) recoverStartingWorkersBatch(ctx context.Context, limit int) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || sp.st == nil {
		return
	}
	sp.mu.Lock()
	var candidates []workerRef
	claimedPane := map[string]string{}
	claimedWS := map[string]string{}
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || sp.isQuarantinedWorkerLocked(w) {
			continue
		}
		if w.PaneID != "" {
			claimedPane[w.PaneID] = w.Name
		}
		if w.WorkspaceID != "" {
			claimedWS[w.WorkspaceID] = w.Name
		}
		if w.Status == "starting" && !sp.isWorkerSpawningLocked(w) {
			candidates = append(candidates, sp.workerRefLocked(w))
		}
	}
	if len(candidates) == 0 {
		sp.startingRecoveryPending = false
		sp.mu.Unlock()
		return
	}
	sp.mu.Unlock()

	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Share the discovery snapshot across the batch but reserve time for the
	// per-worker checks even if a remote machine does not answer.
	listCtx, cancelList := context.WithTimeout(qctx, workerRecoveryListBudget)
	agents, answered, agentsErr := sp.s.herdr.listAgents(listCtx, false, false)
	cancelList()
	if agentsErr != nil {
		sp.mu.Lock()
		sp.startingRecoveryPending = true
		sp.mu.Unlock()
		return
	}
	listCtx, cancelList = context.WithTimeout(qctx, workerRecoveryListBudget)
	var wss []Workspace
	workspacesAnswered, wsErr := sp.s.herdr.listTickResources(listCtx, "workspace.list", &struct {
		Workspaces *[]Workspace `json:"workspaces"`
	}{&wss})
	cancelList()
	listCtx, cancelList = context.WithTimeout(qctx, workerRecoveryListBudget)
	var panes []Pane
	panesAnswered, paneErr := sp.s.herdr.listTickResources(listCtx, "pane.list", &struct {
		Panes *[]Pane `json:"panes"`
	}{&panes})
	cancelList()
	if wsErr != nil && paneErr != nil {
		sp.mu.Lock()
		sp.startingRecoveryPending = true
		sp.mu.Unlock()
		return
	}

	agentByPane := make(map[string]Agent, len(agents))
	agentByNameMachine := make(map[string]Agent, len(agents))
	agentsByWS := make(map[string][]Agent, len(agents))
	for _, a := range agents {
		if a.PaneID != "" {
			agentByPane[a.PaneID] = a
		}
		if a.WorkspaceID != "" {
			agentsByWS[a.WorkspaceID] = append(agentsByWS[a.WorkspaceID], a)
		}
		if a.Name != nil && *a.Name != "" {
			agentByNameMachine[*a.Name+"\x00"+machineOf(a.PaneID)] = a
		}
	}
	paneByID := make(map[string]Pane, len(panes))
	panesByWS := make(map[string][]Pane, len(panes))
	for _, p := range panes {
		if p.ID != "" {
			paneByID[p.ID] = p
		}
		if p.WorkspaceID != "" {
			panesByWS[p.WorkspaceID] = append(panesByWS[p.WorkspaceID], p)
		}
	}

	now := sp.now()
	unanswered := false
	anyChanged := false
	deadline, _ := qctx.Deadline()
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].name < candidates[j].name })
	start := sort.Search(len(candidates), func(i int) bool { return candidates[i].name > sp.startingRecoveryCursor })
	for i := range candidates {
		if limit > 0 && (i >= limit || (i > 0 && time.Until(deadline) < workerProbeBudget)) {
			unanswered = true
			sp.recordWorkerProbeYield()
			break
		}
		if probeExpired(qctx) {
			unanswered = true
			if limit > 0 && qctx.Err() == context.DeadlineExceeded {
				sp.recordWorkerProbeYield()
			}
			break
		}
		ref := candidates[(start+i)%len(candidates)]
		sp.startingRecoveryCursor = ref.name
		wName, wPane, wWS := ref.name, ref.paneID, ref.workspaceID
		wMachine := firstNonEmpty(ref.machine, machineOf(wPane))

		if !answered[wMachine] {
			unanswered = true
			continue
		}

		var foundPane, foundWS string
		var foundAgent *Agent
		var foundPaneObj *Pane

		// 1. Direct PaneID lookup.
		if wPane != "" {
			if ag, ok := agentByPane[wPane]; ok {
				cp := ag
				foundAgent = &cp
				foundPane = wPane
				foundWS = firstNonEmpty(ag.WorkspaceID, wWS)
			}
			if p, ok := paneByID[wPane]; ok {
				cp := p
				foundPaneObj = &cp
				foundPane = wPane
				foundWS = firstNonEmpty(foundWS, p.WorkspaceID, wWS)
			}
		}

		// 2. Direct WorkspaceID lookup.
		if foundPane == "" && wWS != "" {
			for _, p := range panesByWS[wWS] {
				if owner := claimedPane[p.ID]; owner != "" && owner != wName {
					continue
				}
				cp := p
				foundPaneObj = &cp
				foundPane = p.ID
				foundWS = wWS
				if ag, ok := agentByPane[p.ID]; ok {
					acp := ag
					foundAgent = &acp
				}
				break
			}
		}

		// 3. Fallback workspace lookup by label + machine (never stealing another active worker's ws).
		var emptyMatchedWS string
		if foundPane == "" && !isHubSystemName(wName) {
			for _, ws := range wss {
				if ws.ID == "" || ws.Label != wName || machineOf(ws.ID) != wMachine {
					continue
				}
				if owner := claimedWS[ws.ID]; owner != "" && owner != wName {
					continue
				}
				ownedByOther := false
				for _, ag := range agentsByWS[ws.ID] {
					if ag.Name != nil && *ag.Name != "" && !herdrNameMatches(*ag.Name, wName) {
						ownedByOther = true
						break
					}
					if owner := claimedPane[ag.PaneID]; owner != "" && owner != wName {
						ownedByOther = true
						break
					}
				}
				if ownedByOther {
					continue
				}
				for _, p := range panesByWS[ws.ID] {
					if owner := claimedPane[p.ID]; owner != "" && owner != wName {
						ownedByOther = true
						break
					}
				}
				if ownedByOther {
					continue
				}
				if ps := panesByWS[ws.ID]; len(ps) > 0 {
					cp := ps[0]
					foundPaneObj = &cp
					foundPane = cp.ID
					foundWS = ws.ID
					if ag, ok := agentByPane[cp.ID]; ok {
						acp := ag
						foundAgent = &acp
					}
					break
				}
				if as := agentsByWS[ws.ID]; len(as) > 0 {
					acp := as[0]
					foundAgent = &acp
					foundPane = acp.PaneID
					foundWS = ws.ID
					break
				}
				if emptyMatchedWS == "" {
					emptyMatchedWS = ws.ID
				}
			}
		}

		// 4. Fallback live agent lookup by name + machine (matching both
		// canonical 64-char names and folded 32-char Herdr aliases).
		if foundPane == "" {
			ag, ok := agentByNameMachine[wName+"\x00"+wMachine]
			if !ok {
				if folded := herdrAgentName(wName); folded != wName {
					ag, ok = agentByNameMachine[folded+"\x00"+wMachine]
				}
			}
			if ok && ag.PaneID != "" {
				if (claimedPane[ag.PaneID] == "" || claimedPane[ag.PaneID] == wName) &&
					(ag.WorkspaceID == "" || claimedWS[ag.WorkspaceID] == "" || claimedWS[ag.WorkspaceID] == wName) {
					acp := ag
					foundAgent = &acp
					foundPane = ag.PaneID
					foundWS = firstNonEmpty(ag.WorkspaceID, wWS)
					if p, ok := paneByID[foundPane]; ok {
						cp := p
						foundPaneObj = &cp
					}
				}
			}
		}

		if foundPane == "" {
			if !panesAnswered[wMachine] || !workspacesAnswered[wMachine] {
				unanswered = true
				continue
			}
			if emptyMatchedWS != "" && sp.workerRefCurrent(ref) {
				closeCtx, closeCancel := context.WithTimeout(qctx, 5*time.Second)
				_ = sp.s.herdr.Call(closeCtx, "workspace.close", map[string]any{"workspace_id": emptyMatchedWS}, nil)
				closeCancel()
			}
			if probeExpired(qctx) {
				unanswered = true
				break
			}
			sp.failStartingWorker(ref, "worker pane was lost across hub restart during startup", "", false, now)
			anyChanged = true
			continue
		}

		claimedPane[foundPane] = wName
		if foundWS != "" {
			claimedWS[foundWS] = wName
		}

		sp.mu.Lock()
		w := sp.startingWorkerLocked(ref)
		if w == nil || sp.isWorkerSpawningLocked(w) {
			sp.mu.Unlock()
			continue
		}
		session := ""
		if foundAgent != nil && foundAgent.Session != nil && w.Session == "" {
			if sid := sessionID(foundAgent.Session.Kind, foundAgent.Session.Value); sid != "" &&
				!sp.sessionOwnedByOtherWorkerLocked(wMachine, w.Kind, sid, wName) {
				session = sid
			}
		}
		sp.bindWorkerLocked(w, foundPane, foundWS, session)
		obs := sp.observeWorkerLocked(w)
		sp.changedLocked()
		sp.mu.Unlock()
		anyChanged = true

		if !sp.workerObservationCurrent(obs) {
			continue
		}
		_ = sp.s.herdr.Call(qctx, "agent.rename", map[string]any{"target": foundPane, "name": herdrAgentName(wName)}, nil)
		sp.rememberActiveWorkerPane(obs.workerRef)

		rr, rerr := sp.s.herdr.Read(qctx, foundPane, "detection", "text", 0)
		if probeExpired(qctx) {
			unanswered = true
			if limit > 0 && qctx.Err() == context.DeadlineExceeded {
				sp.recordWorkerProbeYield()
			}
			break
		}
		if rerr == nil {
			sampleAt := sp.now()
			if matched, confirmed := sp.handleWorkerScreenAuthWall(obs, foundPane, rr.Text, sampleAt); matched {
				if !confirmed {
					unanswered = true
				}
				continue
			}
			if sp.handleWorkerQuotaDialog(qctx, obs, foundPane, rr.Text, "init") {
				continue
			}
			if matched, confirmed := sp.handleWorkerScreenStartupQuota(obs, foundPane, rr.Text, sampleAt); matched {
				if !confirmed {
					unanswered = true
				}
				continue
			}
		}

		liveKind, liveStatus := "", ""
		if foundAgent != nil {
			liveKind = deref(foundAgent.Agent)
			liveStatus = foundAgent.AgentStatus
		}
		if foundPaneObj != nil {
			if liveKind == "" {
				liveKind = deref(foundPaneObj.Agent)
			}
			if liveStatus == "" {
				liveStatus = foundPaneObj.AgentStatus
			}
		}
		if rerr == nil && isClaudeAgentKind(liveKind) && (liveStatus == "idle" || liveStatus == "done") && hasClaudeBackgroundShell(rr.Text) {
			liveStatus = "working"
		}

		if liveStatus == "blocked" || (rerr == nil && screenAsks(rr.Text)) {
			sp.mu.Lock()
			if w := sp.observedWorkerLocked(obs); sp.transitionWorkerLiveLocked(w, workerStatusBlocked, workerTransitionStartupRecoverBlock, "", now) {
				fin := tickFinishedWorker{worker: sp.observeWorkerLocked(w), blocked: true}
				sp.changedLocked()
				sp.mu.Unlock()
				sp.workerSettled(qctx, fin)
			} else {
				sp.mu.Unlock()
			}
			continue
		}

		sp.mu.Lock()
		if w := sp.observedWorkerLocked(obs); w != nil {
			if sp.workerSeenLive == nil {
				sp.workerSeenLive = map[string]bool{}
			}
			sp.workerSeenLive[wName] = true
			delete(sp.workerMissed, wName)
			if liveKind != "" {
				switch liveStatus {
				case workerStatusWorking:
					sp.transitionWorkerLiveLocked(w, workerStatusWorking, workerTransitionStartupRecoverWork, "", now)
				case workerStatusIdle, workerStatusDone:
					if sp.transitionWorkerLiveLocked(w, liveStatus, workerTransitionStartupRecoverReady, "", now) {
						if sp.workerReadyAt == nil {
							sp.workerReadyAt = map[string]time.Time{}
						}
						sp.workerReadyAt[wName] = now
					}
				}
			}
			sp.changedLocked()
		}
		sp.mu.Unlock()
	}

	sp.mu.Lock()
	sp.startingRecoveryPending = unanswered
	hasDB := sp.db != nil
	sp.mu.Unlock()
	if anyChanged && hasDB {
		sp.flush()
	}
}

func (sp *Super) startingWorkerLocked(ref workerRef) *Worker {
	w := sp.activeWorkerForRefLocked(ref)
	if w == nil || w.Status != workerStatusStarting {
		return nil
	}
	return w
}

func (sp *Super) failStartingWorker(ref workerRef, reason, screenTail string, closeWS bool, now time.Time) {
	sp.mu.Lock()
	w := sp.startingWorkerLocked(ref)
	if w == nil {
		sp.mu.Unlock()
		return
	}
	name, paneID, wsID, kind := w.Name, w.PaneID, w.WorkspaceID, w.Kind
	errMsg := strings.TrimSpace(reason)
	if why := deathReason(screenTail); why != "" {
		errMsg = why
	}
	if !sp.endWorkerLocked(w, workerTransitionStartupFailed, paneID, wsID, w.WorkspaceHistory, errMsg, now) {
		sp.mu.Unlock()
		return
	}
	for _, tr := range sp.st.Triggers {
		if tr != nil && tr.Status == "queued" && len(tr.Targets) == 1 && tr.Targets[0] == name {
			sp.ignoreWorkerTriggerLocked(tr, timerRunStatusFailed, "目标任务启动失败："+name, now)
		}
	}
	trigBody := fmt.Sprintf("worker %s failed to start (%s): %s", name, kind, reason)
	if tail := strings.TrimSpace(screenTail); tail != "" {
		trigBody = fmt.Sprintf("worker %s failed to start (%s): %s\nScreen:\n%s", name, kind, reason, tail)
	}
	sp.ingestWorkerTriggerLocked(w, workerTriggerStartFailure, trigBody, "启动失败："+errMsg)
	sp.changedLocked()
	sp.mu.Unlock()

	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	if !sp.workerRefCurrent(ref) {
		return
	}
	if closeWS && wsID != "" {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		cerr := sp.s.herdr.Call(closeCtx, "workspace.close", map[string]any{"workspace_id": wsID}, nil)
		closeCancel()
		if cerr == nil || isHerdrNotFoundErr(cerr) {
			sp.forgetWorkerPaneName(ref)
			sp.mu.Lock()
			if sp.clearFailedWorkerBindingLocked(ref) {
				sp.changedLocked()
			}
			sp.mu.Unlock()
		}
	} else if !closeWS && paneID == "" {
		sp.forgetWorkerPaneName(ref)
	}
}

func (sp *Super) watchStartingWorkersAt(ctx context.Context, live map[string]liveAgent, now time.Time) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || sp.st == nil {
		return
	}
	sp.mu.Lock()
	var starting []workerRef
	for _, w := range sp.st.Workers {
		if w != nil && !w.Ended && !w.Stopped && w.Status == "starting" && !sp.isWorkerSlotWaitingLocked(w) && !sp.isQuarantinedWorkerLocked(w) {
			starting = append(starting, sp.workerRefLocked(w))
		}
	}
	sp.mu.Unlock()
	for _, ref := range starting {
		sp.checkStartingWorker(ctx, ref, live, now)
	}
}

// checkStartingWorker enforces soft (default 75s) and hard (default 3m) startup
// watchdog thresholds for workers stuck in "starting":
//   - Past soft threshold with no live pane → fail + notify Router.
//   - Past soft threshold with live pane → read detection screen:
//   - auth wall → failWorkerCLIAuthWall
//   - screenAsks / blocked dialog → escalate to "blocked" + workerSettled(..., blocked=true) (never blindly press keys)
//   - past hard threshold (3m) with no active agent → fail + close workspace + notify Router
//   - otherwise → emit a deduplicated startup watchdog warning with screen tail.
func (sp *Super) checkStartingWorker(ctx context.Context, ref workerRef, live map[string]liveAgent, now time.Time) {
	sp.checkStartingWorkerAt(ctx, ref, live, now, false)
}

func (sp *Super) checkStartingWorkerAt(ctx context.Context, ref workerRef, live map[string]liveAgent, now time.Time, useLiveClock bool) {
	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	sp.mu.Lock()
	w := sp.startingWorkerLocked(ref)
	if w == nil || sp.isWorkerSlotWaitingLocked(w) {
		sp.mu.Unlock()
		return
	}
	soft := sp.startupSoftTimeout()
	hard := sp.startupHardTimeout()
	if hard < soft {
		hard = soft
	}
	createdAt := w.CreatedAt
	if acq := sp.workerSlotAcquiredAt[w.Name]; !acq.IsZero() && acq.After(createdAt) {
		createdAt = acq
	}
	if createdAt.IsZero() || now.Sub(createdAt) < soft {
		sp.mu.Unlock()
		return
	}
	name := w.Name
	paneID := w.PaneID
	wsID := w.WorkspaceID
	wMachine := workerMachineID(w)
	spawning := sp.isWorkerSpawningLocked(w)
	bin := sp.cliBin()
	otherActiveWS := map[string]bool{}
	otherActivePane := map[string]bool{}
	for _, ow := range sp.st.Workers {
		if ow == nil || ow.Name == name || ow.Ended || ow.Stopped {
			continue
		}
		if ow.WorkspaceID != "" {
			otherActiveWS[ow.WorkspaceID] = true
		}
		if ow.PaneID != "" {
			otherActivePane[ow.PaneID] = true
		}
	}
	sp.mu.Unlock()

	var liveAg liveAgent
	var hasLiveAgent, paneExists, herdrReachable bool
	if live != nil {
		if a, ok := live[name]; ok && a.Pane != "" && (paneID == "" || a.Pane == paneID) {
			paneID = a.Pane
			liveAg = a
			hasLiveAgent = a.Kind != ""
			paneExists = true
			herdrReachable = true
		}
	}
	if !paneExists || wsID == "" {
		if panes, perr := sp.s.herdr.PanesOnMachine(ctx, wMachine); perr == nil {
			herdrReachable = true
			for _, p := range panes {
				if (paneID != "" && p.ID == paneID) || (paneID == "" && wsID != "" && p.WorkspaceID == wsID && !otherActivePane[p.ID]) {
					paneID = p.ID
					if p.WorkspaceID != "" {
						wsID = p.WorkspaceID
					}
					paneExists = true
					if !hasLiveAgent && deref(p.Agent) != "" {
						hasLiveAgent = true
						liveAg = liveAgent{Name: name, Pane: p.ID, Status: p.AgentStatus, Kind: deref(p.Agent), TerminalTitle: deref(p.Title)}
					}
					break
				}
			}
			if !paneExists && !isHubSystemName(name) {
				if wss, werr := sp.s.herdr.workspacesOnMachine(ctx, wMachine); werr == nil {
					for _, ws := range wss {
						if ws.ID == "" || ws.Label != name || machineOf(ws.ID) != wMachine || otherActiveWS[ws.ID] {
							continue
						}
						for _, p := range panes {
							if p.WorkspaceID == ws.ID && !otherActivePane[p.ID] {
								paneID = p.ID
								wsID = ws.ID
								paneExists = true
								if deref(p.Agent) != "" {
									hasLiveAgent = true
									liveAg = liveAgent{Name: name, Pane: p.ID, Status: p.AgentStatus, Kind: deref(p.Agent), TerminalTitle: deref(p.Title)}
								}
								break
							}
						}
						if paneExists {
							break
						}
					}
				}
			}
		}
	}

	var rr ReadResult
	var haveScreen bool
	sampleAt := now
	if paneID != "" && (paneExists || !herdrReachable) {
		var rerr error
		nowBefore := sp.now()
		rr, rerr = sp.s.herdr.Read(ctx, paneID, "detection", "text", 0)
		if rerr == nil {
			haveScreen = true
			paneExists = true
			herdrReachable = true
			sampleAt = sp.readSampleTime(now, nowBefore, useLiveClock)
		} else if isHerdrNotFoundErr(rerr) {
			paneExists = false
			herdrReachable = true
		}
	}
	if !herdrReachable || probeExpired(ctx) {
		return
	}

	if !paneExists {
		sp.failStartingWorker(ref, fmt.Sprintf("no live pane found after %s in starting state", now.Sub(createdAt).Round(time.Second)), "", false, now)
		return
	}

	sp.mu.Lock()
	w = sp.startingWorkerLocked(ref)
	if w == nil {
		sp.mu.Unlock()
		return
	}
	if (w.PaneID == "" && paneID != "") || (w.WorkspaceID == "" && wsID != "") {
		sp.bindWorkerLocked(w, firstNonEmpty(w.PaneID, paneID), firstNonEmpty(w.WorkspaceID, wsID), "")
		sp.changedLocked()
	}
	obs := sp.observeWorkerLocked(w)
	sp.mu.Unlock()
	sp.rememberActiveWorkerPane(obs.workerRef)

	if haveScreen {
		if matched, _ := sp.handleWorkerScreenAuthWall(obs, paneID, rr.Text, sampleAt); matched {
			return
		}
		if sp.handleWorkerQuotaDialog(ctx, obs, paneID, rr.Text, "init") {
			return
		}
		if matched, _ := sp.handleWorkerScreenStartupQuota(obs, paneID, rr.Text, sampleAt); matched {
			return
		}
	}

	if liveAg.Status == "blocked" || (haveScreen && screenAsks(rr.Text)) {
		sp.mu.Lock()
		w := sp.observedWorkerLocked(obs)
		if w == nil {
			sp.mu.Unlock()
			return
		}
		sp.bindWorkerLocked(w, paneID, wsID, "")
		if !sp.transitionWorkerLiveLocked(w, workerStatusBlocked, workerTransitionStartupWatchdogBlock, "", now) {
			sp.mu.Unlock()
			return
		}
		fin := tickFinishedWorker{worker: sp.observeWorkerLocked(w), blocked: true}
		sp.changedLocked()
		sp.mu.Unlock()
		sp.workerSettled(ctx, fin)
		return
	}

	if now.Sub(createdAt) >= hard {
		activeWorking := hasLiveAgent && (liveAg.Status == "working" || (haveScreen && screenLooksActivelyWorking(rr.Text)))
		readyIdle := hasLiveAgent && (liveAg.Status == "idle" || liveAg.Status == "done")
		if !activeWorking && !readyIdle {
			tail := ""
			if haveScreen {
				tail = tailLines(rr.Text, 12)
			}
			sp.failStartingWorker(obs.workerRef, fmt.Sprintf("startup timed out after %s with no active agent", now.Sub(createdAt).Round(time.Second)), tail, true, now)
			return
		}
		if !spawning {
			sp.mu.Lock()
			if w := sp.observedWorkerLocked(obs); w != nil {
				if activeWorking {
					sp.transitionWorkerLiveLocked(w, workerStatusWorking, workerTransitionStartupWatchdogWork, "", now)
				} else {
					sp.transitionWorkerLiveLocked(w, liveAg.Status, workerTransitionStartupWatchdogReady, "", now)
				}
				sp.changedLocked()
			}
			sp.mu.Unlock()
		}
		return
	}

	sp.mu.Lock()
	w = sp.observedWorkerLocked(obs)
	if w == nil {
		sp.mu.Unlock()
		return
	}
	if sp.workerStartupWarned != nil && !sp.workerStartupWarned[name].IsZero() {
		sp.mu.Unlock()
		return
	}
	if sp.workerStartupWarned == nil {
		sp.workerStartupWarned = map[string]time.Time{}
	}
	sp.workerStartupWarned[name] = now
	defer sp.mu.Unlock()

	tail := ""
	if haveScreen {
		tail = tailLines(rr.Text, 12)
	}
	secs := int(now.Sub(createdAt).Seconds())
	summary := fmt.Sprintf("worker %s stuck in 'starting' for %ds.", name, secs)
	msg := fmt.Sprintf("watchdog: %s Check `%s show %s`.", summary, bin, name)
	if tail != "" {
		msg += "\nLast lines on its screen:\n" + tail
	}
	sp.ingestLocked("system", w.Thread, "watchdog", msg, "", "", name, workerTriggerMeta(w, workerTriggerWatchdog, summary))
}

const (
	routerLocalWorkRecheckPeriod = 30 * time.Second
)

type routerTranscriptStamp struct {
	path    string
	primary fileStamp
	full    fileStamp
	db      fileStamp
	wal     fileStamp
}

func (a routerTranscriptStamp) valid() bool {
	return a.primary.exists() || a.full.exists() || a.db.exists() || a.wal.exists()
}

func (a routerTranscriptStamp) equal(b routerTranscriptStamp) bool {
	return a.path == b.path &&
		a.primary.equal(b.primary) &&
		a.full.equal(b.full) &&
		a.db.equal(b.db) &&
		a.wal.equal(b.wal)
}

func (sp *Super) resetRouterWatchdogLocked() {
	delete(sp.lastScreen, routerName)
	sp.routerScreenSamples = 0
	sp.routerTxStamp = routerTranscriptStamp{}
	sp.routerTxBound = false
	sp.routerLocalWork = false
	sp.routerLocalWorkAt = time.Time{}
}

// routerBoundTranscriptStamp inspects the local router's explicitly bound
// transcript source (by session ID, pane claim, or ACP pane metadata — never
// guessing an unrelated session). For agy it also tracks conversations/<id>.db
// and .db-wal so WAL commits advance the progress clock cleanly.
func (sp *Super) routerBoundTranscriptStamp(a liveAgent, turnSession string) (routerTranscriptStamp, bool) {
	if sp == nil || sp.s == nil || a.Pane == "" || !isHubLocalPane(a.Pane) {
		return routerTranscriptStamp{}, false
	}
	localPane, _ := split(a.Pane)
	kind := normalizeRouterLiveKind(a.Kind)
	canon := sp.s.resolveTranscriptKind(kind)
	sess := firstNonEmpty(strings.TrimSpace(a.Session), strings.TrimSpace(turnSession))
	var path string
	if sess != "" {
		path, _ = sp.s.findTranscriptByExplicitID(canon, sess)
		if path == "" && canon != "" && canon != "claude" && canon != "codex" && canon != "agy" {
			path, _ = sp.s.findTranscript(canon, "id", sess, localPane, sp.routerDir())
		}
	}
	if path == "" && localPane != "" {
		path = claimedTranscriptForPane(localPane)
		if path == "" && canon != "" && canon != "claude" && canon != "codex" && canon != "agy" {
			path, _ = sp.s.findTranscript(canon, "id", "", localPane, sp.routerDir())
		}
	}
	if path != "" {
		st := routerTranscriptStamp{
			path:    path,
			primary: statFileStamp(path),
			full:    fileStamp{size: -1},
			db:      fileStamp{size: -1},
			wal:     fileStamp{size: -1},
		}
		switch {
		case strings.HasSuffix(path, "transcript.jsonl"):
			st.full = statFileStamp(strings.TrimSuffix(path, "transcript.jsonl") + "transcript_full.jsonl")
		case strings.HasSuffix(path, "transcript_full.jsonl"):
			st.full = statFileStamp(strings.TrimSuffix(path, "transcript_full.jsonl") + "transcript.jsonl")
		}
		if canon == "agy" {
			if db := agyConversationDBPath(path); db != "" {
				st.db = statFileStamp(db)
				st.wal = statFileStamp(db + "-wal")
			}
		}
		return st, st.valid()
	}
	if canon == "agy" && sess != "" && !strings.ContainsAny(sess, "/*?[") {
		db := filepath.Join(sp.s.agyCLIHome(), "conversations", sess+".db")
		st := routerTranscriptStamp{
			path:    db,
			primary: fileStamp{size: -1},
			full:    fileStamp{size: -1},
			db:      statFileStamp(db),
			wal:     statFileStamp(db + "-wal"),
		}
		if st.valid() {
			return st, true
		}
	}
	return routerTranscriptStamp{}, false
}

// watchRouter catches Collie itself hanging mid-turn (a stream that never
// ends, a tool that never returns). When a bound transcript source exists,
// real disk writes to that transcript (incl. agy .db/.db-wal) advance the
// progress clock so terminal reconnect logs, spinners, or follow-up echoes
// cannot whitewash silence; without a bound transcript it falls back to screen
// hash. Once silent >= 2m it lazily probes paneHasLocalWork to distinguish
// local child commands from upstream silence.
func (sp *Super) watchRouter(ctx context.Context, live map[string]liveAgent, stall time.Duration, routerStale bool, now time.Time) {
	a, ok := live[routerName]
	sp.mu.Lock()
	if attempt := sp.routerNudgeInFlight; attempt != nil {
		if ok && a.Pane == attempt.Pane && (a.Session == "" || attempt.Session == "" || a.Session == attempt.Session) {
			// Escape can briefly report the pane as idle before the resume prompt.
			sp.mu.Unlock()
			return
		}
		sp.routerNudgeInFlight = nil
		sp.resetRouterWatchdogLocked()
	}
	if !ok || a.Pane == "" || a.Status != "working" || routerStale {
		sp.resetRouterWatchdogLocked()
		if !ok || (a.Status != "working" && a.Status != "blocked") {
			delete(sp.authWallPending, routerName)
		}
		if ok && (routerStale || ((a.Status == "done" || a.Status == "idle") && sp.routerAskedAt.IsZero())) {
			sp.routerNudged = false
		}
		sp.mu.Unlock()
		return
	}
	turnSession := sp.routerTurnSession
	if turnSession == "" && sp.routerCanonical != nil && sp.routerCanonical.PaneID == a.Pane {
		turnSession = sp.routerCanonical.Session
	}
	sp.mu.Unlock()
	res, err := sp.s.herdr.Read(ctx, a.Pane, "detection", "text", 0)
	if err != nil {
		return
	}
	// Catch an OAuth browser-wait screen ("Signing in... Your browser should
	// open automatically") without stalling for StallMinutes or pressing Esc
	// into an infinite Select-login-method loop, after a short re-scan confirms
	// the sign-in screen is persistent rather than transient command output.
	if wall, ok := detectCLIAuthWallEx(res.Text, sp.routerScreenOptions(ctx, a.Pane, res.Text)); ok {
		if sp.confirmAuthWall(routerName, a.Pane, wall, now) {
			sp.handleRouterAuthWall(ctx, a.Pane, a.Kind, wall)
		}
		return
	}
	sp.clearAuthWallPending(routerName)
	h := progressHash(res.Text)
	txStamp, hasTx := sp.routerBoundTranscriptStamp(a, turnSession)
	sp.mu.Lock()
	if sp.lastScreen == nil {
		sp.lastScreen = map[string]screenMark{}
	}
	m := sp.lastScreen[routerName]
	sp.routerScreenSamples++
	if m.since.IsZero() {
		sp.lastScreen[routerName] = screenMark{hash: h, since: now}
		sp.routerTxBound = hasTx
		sp.routerTxStamp = txStamp
		sp.routerLocalWork = false
		sp.routerLocalWorkAt = time.Time{}
		sp.mu.Unlock()
		return
	}
	progressed := false
	if hasTx {
		if !sp.routerTxBound || !txStamp.equal(sp.routerTxStamp) {
			progressed = true
		}
		sp.routerTxBound = true
		sp.routerTxStamp = txStamp
	} else {
		if sp.routerTxBound {
			sp.routerTxBound = false
			sp.routerTxStamp = routerTranscriptStamp{}
		}
		if m.hash != h {
			progressed = true
		}
	}
	if progressed {
		sp.lastScreen[routerName] = screenMark{hash: h, since: now}
		sp.routerLocalWork = false
		sp.routerLocalWorkAt = time.Time{}
		sp.mu.Unlock()
		return
	}
	if hasTx && m.hash != h {
		m.hash = h
		sp.lastScreen[routerName] = m
	}
	if stall > 0 && now.Sub(m.since) >= routerUpstreamSlowCap &&
		(sp.routerLocalWorkAt.IsZero() || (sp.routerLocalWork && now.Sub(sp.routerLocalWorkAt) >= routerLocalWorkRecheckPeriod)) {
		probeSince := m.since
		sp.mu.Unlock()
		hasLocal := sp.workerHasLocalProcessWork(ctx, a.Pane, a.Kind)
		sp.mu.Lock()
		cur, exists := sp.lastScreen[routerName]
		if !exists || !cur.since.Equal(probeSince) {
			sp.mu.Unlock()
			return
		}
		sp.routerLocalWork = hasLocal
		sp.routerLocalWorkAt = now
		m = cur
	}
	if stall <= 0 || m.flag || sp.routerNudgeInFlight != nil || sp.hubUpdating || now.Sub(m.since) < stall {
		sp.mu.Unlock()
		return
	}
	m.flag = true
	sp.lastScreen[routerName] = m
	mins := int(now.Sub(m.since).Minutes())
	if sp.routerNudged {
		e := sp.addEntryLocked("event", mainThread, fmt.Sprintf("Collie 又卡住了（%d 分钟没有动静，自动打断过一次没好）；可以在终端里看看它，或在 自动化 → 设置 里给 Collie 换一个 agent", mins), routerName, "error")
		sp.pinEntryChannelLocked(e, sp.resolveTriggersIMChannelLocked(sp.routerTurnTriggers))
		sp.mu.Unlock()
		return
	}
	sp.routerNudgeInFlight = &a
	sp.hubDeliveries++
	sp.mu.Unlock()
	go sp.nudgeStalledRouter(&a, mins)
}

func (sp *Super) nudgeStalledRouter(attempt *liveAgent, mins int) {
	_ = sp.runRouterNudge(context.Background(), attempt, mins, false, true)
}

func (sp *Super) runRouterNudge(parent context.Context, attempt *liveAgent, mins int, manual, sendEsc bool) error {
	defer sp.finishHubDelivery()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	nudgePrompt := ""
	var err error
	if sendEsc {
		err = sp.s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": attempt.Pane, "keys": []string{"esc"}}, nil)
		if err == nil {
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				err = ctx.Err()
			}
		}
	}
	if err == nil {
		sp.mu.Lock()
		current := sp.routerNudgeInFlight == attempt
		sp.mu.Unlock()
		if !current {
			return nil
		}
		if manual {
			nudgePrompt = fmt.Sprintf("%s: interrupted by human after %dm without progress. Resume your pending events.", routerRetryMark, mins)
		} else {
			nudgePrompt = fmt.Sprintf("%s: screen unchanged for %dm; interrupted. Resume your pending events.", routerRetryMark, mins)
		}
		err = sp.s.herdr.Prompt(ctx, attempt.Pane, nudgePrompt)
		if err != nil && isAgentBlockedWorkingErr(err) {
			if rr, rerr := sp.s.herdr.Read(ctx, attempt.Pane, "detection", "text", 0); rerr == nil && screenLooksIdle(rr.Text) {
				log.Printf("router nudge: herdr reported working on idle screen %s; falling back to direct dispatch", attempt.Pane)
				err = sp.s.herdr.PromptPaneDirect(ctx, attempt.Pane, nudgePrompt)
			}
		}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.routerNudgeInFlight != attempt {
		return err
	}
	sp.routerNudgeInFlight = nil
	if err != nil {
		log.Printf("router nudge: %v", err)
		if !manual {
			e := sp.addEntryLocked("event", mainThread, fmt.Sprintf("Collie 卡住了 %d 分钟没有动静，自动续跑未成功；可以在终端里看看它，或在 自动化 → 设置 里给 Collie 换一个 agent", mins), routerName, "error")
			sp.pinEntryChannelLocked(e, sp.resolveTriggersIMChannelLocked(sp.routerTurnTriggers))
		}
		sp.changedLocked()
		return err
	}
	sp.recordRouterPromptLocked(nudgePrompt)
	now := sp.now()
	sp.routerNudged = true
	if sp.lastScreen == nil {
		sp.lastScreen = map[string]screenMark{}
	}
	m := sp.lastScreen[routerName]
	m.flag = false
	m.since = now
	sp.lastScreen[routerName] = m
	sp.routerScreenSamples = 1
	sp.routerLocalWork = false
	sp.routerLocalWorkAt = time.Time{}
	// Refresh routerAskedAt to grant a 4s settle grace window while herdr
	// transitions from the brief post-Escape idle back to working.
	sp.routerAskedAt = now
	if len(sp.routerTurnTriggers) > 0 {
		sp.saveActiveTurnCheckpointLocked()
	}
	if manual {
		sp.addSilentEntryLocked("event", mainThread, "已按你的要求打断并让它继续处理待办事件", "", "info")
	} else {
		sp.addSilentEntryLocked("event", mainThread, fmt.Sprintf("Collie 卡住了 %d 分钟没有动静，已自动打断让它继续", mins), "", "info")
	}
	sp.changedLocked()
	return nil
}

// routerNudgeGraceActiveLocked reports whether the router just received a
// watchdog resume prompt and is still inside the 4s settle grace window before
// herdr flips from idle back to working. Caller holds sp.mu.
func (sp *Super) routerNudgeGraceActiveLocked() bool {
	return sp.routerNudged && !sp.routerAskedAt.IsZero() && time.Since(sp.routerAskedAt) < 4*time.Second
}

// progressHash fingerprints a pane's screen for the watchdog, leaving out what
// moves on its own while an agent waits: the spinner line ("✻ Thinking… (3m
// 21s · esc to interrupt)", "Working (12s • esc to interrupt)") and numbers.
func progressHash(screen string) string {
	h, _ := progressHashWithHint(screen)
	return h
}

func progressHashWithHint(screen string) (string, bool) {
	var b strings.Builder
	hasInterruptHint := false
	for _, l := range strings.Split(screen, "\n") {
		low := strings.ToLower(l)
		if strings.Contains(low, "esc to interrupt") || strings.Contains(low, "esc to cancel") {
			hasInterruptHint = true
			continue
		}
		b.WriteString(strings.Map(func(r rune) rune {
			if unicode.IsDigit(r) {
				return -1
			}
			return r
		}, l))
		b.WriteByte('\n')
	}
	return fmt.Sprintf("%x", sha1.Sum([]byte(b.String()))), hasInterruptHint
}
