package collie

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// handleNoAgentTimeout cross-checks pane/screen/transcript liveness before
// transitioning a worker to failed when herdr reports agent=null past grace.
func (sp *Super) handleNoAgentTimeout(ctx context.Context, obs workerObservation, a liveAgent, since, now time.Time) {
	sp.mu.Lock()
	w := sp.observedWorkerLocked(obs)
	if w == nil || !sp.noAgent[obs.name].Equal(since) {
		sp.mu.Unlock()
		return
	}
	paneID := firstNonEmpty(a.Pane, w.PaneID)
	kind, sess, cwd := w.Kind, firstNonEmpty(w.Session, a.Session), w.Cwd
	sp.mu.Unlock()

	alive, why := false, ""
	if sp.s != nil {
		alive, why = sp.s.checkPaneLiveness(ctx, paneID, kind, sess, cwd, a.TerminalTitle, since)
	}
	sp.mu.Lock()
	w = sp.observedWorkerLocked(obs)
	if w == nil || probeExpired(ctx) || !sp.noAgent[obs.name].Equal(since) {
		sp.mu.Unlock()
		return
	}
	if alive {
		sp.noAgent[w.Name] = now
		if w.PaneID == "" && paneID != "" {
			sp.bindWorkerLocked(w, paneID, "", "")
		}
		sp.mu.Unlock()
		log.Printf("worker %s: herdr reports no agent in %s, but liveness cross-check passed (%s); keeping alive", obs.name, paneID, why)
		return
	}

	if !sp.endWorkerLocked(w, workerTransitionNoAgentTimeout, a.Pane, w.WorkspaceID, w.WorkspaceHistory, "", now) {
		sp.mu.Unlock()
		return
	}
	for _, t := range sp.st.Triggers {
		if t.Status == "queued" && len(t.Targets) == 1 && t.Targets[0] == w.Name {
			sp.ignoreWorkerTriggerLocked(t, timerRunStatusFailed, "目标任务无法继续运行："+w.Name, now)
		}
	}
	ref := sp.workerRefLocked(w)
	sp.changedLocked()
	sp.mu.Unlock()
	sp.workerDead(ctx, ref)
}

// workerDead tells the router that a worker's agent isn't running, with
// what its screen says (usually the error it died with).
func (sp *Super) workerDead(ctx context.Context, ref workerRef) {
	if ref.paneID == "" || sp.s == nil || sp.s.herdr == nil {
		return
	}
	if !sp.workerRefCurrent(ref) {
		return
	}
	tail := ""
	if res, err := sp.s.herdr.Read(ctx, ref.paneID, "recent_unwrapped", "text", 40); err == nil {
		var keep []string
		for _, l := range strings.Split(res.Text, "\n") {
			if l = strings.TrimRight(l, " "); strings.TrimSpace(l) != "" {
				keep = append(keep, l)
			}
		}
		if len(keep) > 12 {
			keep = keep[len(keep)-12:]
		}
		tail = strings.Join(keep, "\n")
	}
	why := deathReason(tail)
	if len([]rune(why)) > 160 {
		why = string([]rune(why)[:160]) + "…"
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w := sp.recordWorkerDeathLocked(ref, why)
	if w == nil {
		return
	}
	log.Printf("worker %s: no agent in its pane %s; marked failed", w.Name, w.PaneID)
	sp.ingestWorkerTriggerLocked(w, workerTriggerError, fmt.Sprintf(
		"worker %s failed: %s not running in pane (task undelivered).\nScreen:\n%s",
		w.Name, w.Kind, tail), "出错了："+orStr(why, w.Kind+" 未运行，任务未送达"))
	sp.changedLocked()
}

// deathReason picks the line that says why: "Error: …" or a structured CLI
// login/auth error over a stack frame like "throw new Error(".
func deathReason(screen string) string {
	var loose string
	for _, l := range strings.Split(screen, "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if m := matchCLIAuthBannerLine(t); m != "" {
			return m
		}
		cleaned := trimWorkerErrorLine(t)
		if cleaned != "" && workerQuotaRe.MatchString(cleaned) && workerSummaryLeadRe.MatchString(cleaned) {
			return cleaned
		}
		low := strings.ToLower(t)
		if strings.Contains(low, "error:") || strings.HasPrefix(low, "fatal") || strings.Contains(low, "panic:") ||
			strings.Contains(low, "command not found") || strings.Contains(low, "no such file") {
			return t
		}
		if loose == "" && strings.Contains(low, "error") {
			loose = t
		}
	}
	return loose
}

// readWorkerDetectionScreen reads the worker's live terminal detection screen.
func (sp *Super) readWorkerDetectionScreen(ctx context.Context, w *Worker) (string, bool) {
	if sp == nil || w == nil || w.PaneID == "" || sp.s == nil || sp.s.herdr == nil {
		return "", false
	}
	rr, err := sp.s.herdr.Read(ctx, w.PaneID, "detection", "text", 0)
	if err != nil {
		return "", false
	}
	return rr.Text, true
}

// workerSettled reads a turn's outcome and applies it only to the observed turn.
func (sp *Super) workerSettled(ctx context.Context, fin tickFinishedWorker) {
	obs := fin.worker
	blocked, settledStatus, errorOnly := fin.blocked, fin.settledStatus, fin.errorOnly
	fromWaiting := obs.status == workerStatusWaiting
	turnAt := obs.turnAt
	sp.mu.Lock()
	w := sp.observedWorkerLocked(obs)
	if w == nil {
		sp.mu.Unlock()
		return
	}
	snapshot := *cloneWorker(w)
	base := sp.workerBaseline[w.Name]
	retryGen := sp.workerRetryGen[w.Name]
	promptAt := sp.workerPromptAt[w.Name]
	checkedReportAt := w.ReportAt
	if rt, ok := sp.workerReportState[w.Name]; ok && !rt.reportAt.IsZero() {
		checkedReportAt = rt.reportAt
	}
	sp.mu.Unlock()
	if blocked && sp.answerWorkerTrust(ctx, obs) {
		return
	}
	detectScreen := ""
	hasDetectScreen := false
	hasBg := false
	if !blocked && !errorOnly {
		detectScreen, hasDetectScreen = sp.readWorkerDetectionScreen(ctx, &snapshot)
		if hasDetectScreen && screenHasQueuedFollowUp(detectScreen) {
			sp.mu.Lock()
			if w := sp.observedWorkerLocked(obs); w != nil && !probeExpired(ctx) &&
				(w.Status != workerStatusRetrying || sp.workerRetryGen[w.Name] == retryGen) &&
				w.Status != workerStatusWorking && w.Status != workerStatusError && w.Status != workerStatusBlocked {
				if sp.transitionWorkerLiveLocked(w, workerStatusWorking, workerTransitionLiveWorking, "", sp.now()) {
					sp.changedLocked()
				}
			}
			sp.mu.Unlock()
			return
		}
		hasBg = hasBackground(detectScreen)
	}
	outcome := sp.inspectWorkerTurnOutcome(ctx, &snapshot, base, checkedReportAt, turnAt, !blocked && !errorOnly && !hasBg)
	summary := outcome.summary
	foundNew := outcome.foundNew
	newTurnID := outcome.newTurnID
	newAssistantAt := outcome.newAssistantAt
	hasTranscript := outcome.hasTranscript
	txPostReportWorked := outcome.txPostReportWorked
	turnAct := outcome.activity
	if blocked {
		var screenText string
		var readRes ReadResult
		var readOK bool
		if snapshot.PaneID != "" && sp.s != nil && sp.s.herdr != nil {
			if res, err := sp.s.herdr.Read(ctx, snapshot.PaneID, "detection", "text", 0); err == nil {
				readRes = res
				readOK = true
				screenText = res.Text
				if matched, _ := sp.handleWorkerScreenAuthWall(obs, snapshot.PaneID, screenText, sp.now()); matched {
					return
				}
				if sp.handleWorkerQuotaDialog(ctx, obs, snapshot.PaneID, screenText, "turn") {
					return
				}
			}
		}
		if !foundNew && screenText != "" {
			// On a blocked dialog, the terminal screen itself holds the dialog text.
			summary = tailLines(screenText, 14)
		}
		choices := sp.choicesText(ctx, snapshot.PaneID)
		sp.mu.Lock()
		defer sp.mu.Unlock()
		w := sp.observedWorkerLocked(obs)
		if w == nil {
			return
		}
		delete(sp.workerBgCheckAt, w.Name)
		delete(sp.workerWaitingClearAt, w.Name)
		delete(sp.workerPendingAck, w.Name)
		sp.markWorkerPostReportWorkLocked(w.Name)
		now := sp.now()
		if readOK {
			sp.observeWorkerBlockedScreenLocked(w.Name, w.PaneID, readRes, now)
		}
		askNow := sp.st.Settings.AskPermissions
		surfaceNow := sp.markWorkerBlockedLocked(w.Name, now, askNow)
		note := "human sees card"
		if !askNow && !surfaceNow {
			note = fmt.Sprintf("bypass: silent for %ds before surfacing", int(sp.bypassBlockedGrace().Seconds()))
		}
		text := formatWorkerBlockedTriggerText(w.Name, note, sp.cliBin(), summary, choices, askNow, screenText)
		quote := workerScreenQuote("等你确认", summary+choices)
		if surfaceNow {
			sp.ingestWorkerEventLocked(w, workerTriggerBlocked, text, quote, w.Name+" 等你确认", "blocked")
		} else {
			sp.ingestWorkerTriggerLocked(w, workerTriggerBlocked, text, quote)
		}
		return
	}
	errInfo := sp.detectWorkerAPIError(ctx, &snapshot, summary)
	if errInfo.Message != "" && isQuotaExhaustedError(errInfo.Message) && hasDetectScreen {
		if qdlg, qok := detectQuotaExhaustedDialog(detectScreen, sp.workerAuthDetectOptions(&snapshot)); qok {
			sp.dismissQuotaExhaustedDialog(ctx, snapshot.PaneID, qdlg)
		}
	}
	if errInfo.Message == "" && !errorOnly && !hasBg {
		hasBg = sp.s.paneHasLocalWork(ctx, snapshot.PaneID, snapshot.Kind)
	}
	screenToolAfter := false
	if hasDetectScreen && !hasTranscript && !checkedReportAt.IsZero() {
		_, screenToolAfter, _ = inspectScreenPostReportTools(detectScreen)
	}
	now := sp.now()
	memPressured := sp.isMachineMemPressured(workerMachineID(&snapshot), now)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w = sp.observedWorkerLocked(obs)
	if w == nil || probeExpired(ctx) || (w.Status == workerStatusRetrying && sp.workerRetryGen[w.Name] != retryGen) {
		return
	}
	if fin.syncStatus {
		if !sp.transitionWorkerLiveLocked(w, settledStatus, workerTransitionLiveSync, "", now) {
			return
		}
		sp.changedLocked()
	}
	if fromWaiting {
		sp.initWorkerRetryMapsLocked()
		sp.workerBgCheckAt[w.Name] = now
	}
	_, hasPendingReport := sp.workerReportState[w.Name]
	if !errorOnly && (w.Status == workerStatusError || w.Status == workerStatusBlocked || (w.Status == workerStatusStarting && !hasPendingReport)) {
		return
	}
	// Error detection always runs first and is never swallowed by `collie report`.
	if errInfo.Message != "" {
		// Its agent stopped on a model API error (outage, rate limit, auth,
		// quota, region drift, invalid model...): the turn ended, the work did not.
		sp.handleWorkerAPIErrorLocked(w, errInfo, summary)
		return
	}
	if errorOnly {
		if sp.workerPromptAt[w.Name].Equal(promptAt) {
			delete(sp.workerPromptAt, w.Name)
		}
		return
	}
	probeForCurrentReport := checkedReportAt.IsZero() || !w.ReportAt.After(checkedReportAt)
	probeWorked := probeForCurrentReport && ((hasTranscript && txPostReportWorked) || (!hasTranscript && screenToolAfter))
	canRetireWhileWaiting := func() bool {
		if probeWorked || !sp.oneShotReportEligibleLocked(w) {
			return false
		}
		if rt, ok := sp.workerReportState[w.Name]; ok && rt.reportAt.Equal(w.ReportAt) {
			if rt.lifecycleWorked || (rt.screenWorked && !hasTranscript) {
				return false
			}
		}
		return true
	}
	advanceBaseline := func(alertEmpty bool) {
		sp.initWorkerRetryMapsLocked()
		curBase := sp.workerBaseline[w.Name]
		if newTurnID != "" {
			curBase.lastTurnID = newTurnID
		}
		if newAssistantAt > curBase.lastAssistantAt {
			curBase.lastAssistantAt = newAssistantAt
		}
		if newTurnID == "" && turnAct.latestTurnID != "" {
			curBase.lastTurnID = turnAct.latestTurnID
		}
		curBase.lastActivityAt = max(curBase.lastActivityAt, turnAct.latestAt, newAssistantAt)
		if turnAct.msgCount > curBase.msgCount {
			curBase.msgCount = turnAct.msgCount
		}
		if turnAct.userCount > curBase.userCount {
			curBase.userCount = turnAct.userCount
		}
		if turnAct.rawAssistantCount > curBase.rawAssistantCount {
			curBase.rawAssistantCount = turnAct.rawAssistantCount
		}
		curBase.emptyAlerted = alertEmpty || (curBase.emptyAlerted && !foundNew)
		sp.workerBaseline[w.Name] = curBase
	}
	if hasBg {
		delete(sp.workerWaitingClearAt, w.Name)
		suppressPostDoneBg := sp.shouldSuppressPostDoneBgNotificationLocked(w, checkedReportAt, hasTranscript, txPostReportWorked, foundNew, turnAct)
		if hasTranscript && (foundNew || turnAct.hasActivity || turnAct.hasBackground) {
			// Advance transcript baseline while suppressing into/during waiting
			// so a subsequent background-exit recheck never replays stale
			// "waiting for background" text from the suppressed turn.
			advanceBaseline(false)
		}
		if fromWaiting {
			// Waiting rechecks while background work persists must not re-arm
			// a fresh grace timer on every 5s tick: the initial grace arm when
			// waiting was entered already exists, and the periodic bg recheck
			// keeps observing. Re-arming here produced an arm -> grace failure
			// -> re-arm loop (~10s). The timer is re-armed once hasBg clears
			// through the no-background settle path below.
			// If new transcript assistant text arrived while still waiting and
			// was just absorbed into workerBaseline above, record post-report
			// work so the eventual background-clear settle never swallows that
			// reply. When !hasTranscript, foundNew is only the raw screen tail
			// fallback rather than newly written assistant output.
			if probeWorked || (hasTranscript && foundNew && !suppressPostDoneBg) {
				sp.markWorkerPostReportWorkLocked(w.Name)
				sp.cancelWorkerOneShotRetireLocked(w.Name)
			}
			return
		}
		if !sp.transitionWorkerSettledLocked(w, workerStatusWaiting, now) {
			if probeWorked {
				sp.markWorkerPostReportWorkLocked(w.Name)
				sp.cancelWorkerOneShotRetireLocked(w.Name)
			} else if canRetireWhileWaiting() {
				// Keep the one-off arm for a failed waiting transition from a
				// non-waiting status; steady-state waiting rechecks are handled
				// by the fromWaiting branch above.
				sp.scheduleWorkerOneShotRetireWithOptsLocked(w, w.ReportAt, false, memPressured)
			}
			return
		}
		if suppressPostDoneBg && !probeWorked {
			// A verified zero-tool post-done `<task-notification>` excursion
			// (waiting/done -> working -> waiting) must not leave behind a
			// bumped workerTurnAt or tentative working-entry lifecycleWorked
			// mark that would leak a duplicate wake once background clears or
			// permanently disable oneshot auto-retirement.
			if sp.workerTurnAt[w.Name].After(w.ReportAt) {
				sp.workerTurnAt[w.Name] = w.ReportAt
			}
			if rt, ok := sp.workerReportState[w.Name]; ok && rt.reportAt.Equal(w.ReportAt) && rt.lifecycleWorked && rt.lifecycleFromWorkingOnly {
				rt.lifecycleWorked = false
				rt.lifecycleFromWorkingOnly = false
				sp.workerReportState[w.Name] = rt
			}
		}
		sp.changedLocked()
		log.Printf("worker %s: turn ended with background work active; suppressing mid-turn wake", w.Name)
		if sp.s != nil {
			sp.s.onWorkerSettledQuota(w.Kind)
		}
		if probeWorked {
			sp.markWorkerPostReportWorkLocked(w.Name)
			sp.cancelWorkerOneShotRetireLocked(w.Name)
		} else if canRetireWhileWaiting() {
			sp.scheduleWorkerOneShotRetireWithOptsLocked(w, w.ReportAt, false, memPressured)
		}
		return
	}
	if fromWaiting {
		if confirmDelay := sp.waitingConfirmDelay(); confirmDelay > 0 {
			clearAt := sp.workerWaitingClearAt[w.Name]
			if clearAt.IsZero() {
				// Hold one silent confirmation beat (~4s) after background work
				// clears before settling out of waiting: if the worker resumes
				// `working` in the sub-second window after a background job exits,
				// reconcileWorkerWaitingLocked cancels this pending confirmation
				// and prevents a spurious "finished a turn" wake.
				sp.initWorkerRetryMapsLocked()
				sp.workerWaitingClearAt[w.Name] = now
				suppressPostDoneBgBeat1 := sp.shouldSuppressPostDoneBgNotificationLocked(w, checkedReportAt, hasTranscript, txPostReportWorked, foundNew, turnAct)
				if probeWorked || (hasTranscript && foundNew && !suppressPostDoneBgBeat1) {
					sp.markWorkerPostReportWorkLocked(w.Name)
					sp.cancelWorkerOneShotRetireLocked(w.Name)
				}
				return
			}
			if now.Sub(clearAt) < confirmDelay {
				return
			}
		}
	}
	if probeWorked {
		sp.markWorkerPostReportWorkLocked(w.Name)
	}
	prevStatus := w.Status
	fromWorking := prevStatus == "working"
	suppressPostDoneBg := sp.shouldSuppressPostDoneBgNotificationLocked(w, checkedReportAt, hasTranscript, txPostReportWorked, foundNew, turnAct)
	suppressSettled := suppressPostDoneBg || sp.shouldSuppressSettledByReportLocked(w, turnAt, checkedReportAt, now, hasTranscript, txPostReportWorked, screenToolAfter, foundNew, turnAct)
	curBase := sp.workerBaseline[w.Name]
	alertEmpty := !suppressSettled && !foundNew && !txPostReportWorked && !screenToolAfter &&
		shouldAlertEmptyTurn(turnAct, fromWorking, hasTranscript, w.ReportAt, turnAt, curBase)
	if suppressSettled {
		settledStatus = workerStatusDone
	} else if settledStatus == "" {
		settledStatus = workerStatusIdle
	}
	if !sp.transitionWorkerSettledLocked(w, settledStatus, now) {
		return
	}
	if suppressPostDoneBg && sp.workerTurnAt[w.Name].After(w.ReportAt) {
		sp.workerTurnAt[w.Name] = w.ReportAt
	}
	if foundNew || alertEmpty || turnAct.hasBackground || (suppressSettled && hasTranscript) {
		advanceBaseline(alertEmpty)
	}
	sp.changedLocked()
	// Unified oneshot warm-window rule: once settled to steady-state idle/done,
	// retain the warm keep-alive window (resetting the timer when post-report
	// commands ran so grace starts from steady-state idle, and skipping grace
	// immediately under mem_guard pressure). Never permanently leak a pane.
	if sp.oneShotReportEligibleLocked(w) {
		sp.scheduleWorkerOneShotRetireWithOptsLocked(w, w.ReportAt, !suppressSettled, memPressured)
	} else {
		sp.cancelWorkerOneShotRetireLocked(w.Name)
	}
	if suppressSettled {
		if suppressPostDoneBg {
			log.Printf("worker %s: post-done zero-tool background notification; suppressing duplicate finished-a-turn", w.Name)
		} else {
			log.Printf("worker %s: closing report already delivered for this turn; suppressing duplicate finished-a-turn", w.Name)
		}
	} else {
		if foundNew {
			if w.NoTurnEndWake {
				log.Printf("worker %s: turn settled without closing report; suppressing router wake (no_turn_end_wake)", w.Name)
			} else {
				sp.ingestWorkerTurnLocked(w, summary)
			}
		} else if txPostReportWorked || screenToolAfter {
			if w.NoTurnEndWake {
				log.Printf("worker %s: post-report turn settled without closing report; suppressing router wake (no_turn_end_wake)", w.Name)
			} else {
				fallback := summary
				if (fallback == "" || fallback == "(no new output captured for this turn)") && hasDetectScreen && strings.TrimSpace(detectScreen) != "" {
					fallback = tailLines(detectScreen, 14)
				}
				sp.ingestWorkerTurnLocked(w, fallback)
			}
		} else if alertEmpty {
			detail := formatWorkerEmptyTurnActivity(turnAct, hasTranscript)
			log.Printf("worker %s: abnormal empty-output settle (%s); alerting router", w.Name, detail)
			bin := sp.cliBin()
			body := fmt.Sprintf(
				"worker %s settled with empty output and no report (%s). Inspect via `%s show %s`.",
				w.Name, detail, bin, w.Name,
			)
			if turnAct.lastInterim != "" {
				body += "\nLast interim note: " + turnAct.lastInterim
			}
			sp.ingestWorkerTriggerLocked(w, workerTriggerError, body, "无输出或回报："+detail)
		} else if fromWaiting {
			// Background work cleared and remained idle past the confirmation
			// beat without a closing report or a newer transcript message (the
			// baseline absorbed the pre-waiting text): still notify Router so
			// genuine post-background stalls are never silently dropped.
			if w.NoTurnEndWake {
				log.Printf("worker %s: post-background turn settled without closing report; suppressing router wake (no_turn_end_wake)", w.Name)
			} else {
				sp.ingestWorkerTurnLocked(w, "background work finished; worker is now idle")
			}
		} else {
			log.Printf("worker %s: turn settled with no new output; suppressing router wake", w.Name)
		}
	}
	if sp.s != nil {
		sp.s.onWorkerSettledQuota(w.Kind)
	}
}

func (sp *Super) ingestWorkerTurnLocked(w *Worker, summary string) *Trigger {
	quote := strings.TrimSpace(summary)
	if quote == "" || quote == "(no output captured)" {
		quote = "完成了一轮"
	}
	return sp.ingestWorkerEventLocked(w, workerTriggerTurn,
		fmt.Sprintf("worker %s finished a turn. Last message:\n%s", w.Name, summary), quote, w.Name+" 完成了一轮", "done")
}

func (sp *Super) forgetWorkerTranscripts(name string) {
	if sp == nil || name == "" {
		return
	}
	prefix := name + "|"
	sp.transcriptsMu.Lock()
	for k := range sp.transcripts {
		if strings.HasPrefix(k, prefix) {
			delete(sp.transcripts, k)
		}
	}
	sp.transcriptsMu.Unlock()
}

// lockWorkerTranscript resolves paths before taking transcriptsMu. Transcript
// discovery can acquire Super.mu, which also guards cache invalidation at Stop.
// Callers unlock transcriptsMu after reading the transcript, including on a miss.
func (sp *Super) lockWorkerTranscript(w Worker, pane string, a agentDetail) *transcript {
	ck, kind, sessKind, value := sp.s.transcriptCacheKey(w.Name, pane, a)
	ck += fmt.Sprintf("|%d|%d", w.generation, w.stopEpoch)
	sp.transcriptsMu.Lock()
	if tr := sp.transcripts[ck]; tr != nil {
		return tr
	}
	sp.transcriptsMu.Unlock()

	path, format := sp.s.findTranscript(kind, sessKind, value, pane, deref(a.Cwd))
	sp.transcriptsMu.Lock()
	if path == "" {
		return nil
	}
	if tr := sp.transcripts[ck]; tr != nil {
		return tr
	}
	if sp.transcripts == nil {
		sp.transcripts = map[string]*transcript{}
	}
	tr := newTranscript(path, format)
	sp.transcripts[ck] = tr
	return tr
}

// selectAssistantAfterBaseline returns the latest non-interim assistant message
// from msgs that was produced strictly after base. Interim tool-lead commentary
// (Phase == "interim") is skipped so an interrupted mid-turn narration cannot
// masquerade as a completed turn. When base is inactive (zero), it falls back
// to returning the latest non-interim assistant message.
func selectAssistantAfterBaseline(msgs []*Message, base workerTurnBaseline) (text, turnID string, startedAt int64, ok bool) {
	text, turnID, startedAt, _, _, ok = selectAssistantAfterBaselineWithMeta(msgs, base)
	return text, turnID, startedAt, ok
}

func selectAssistantAfterBaselineWithMeta(msgs []*Message, base workerTurnBaseline) (text, turnID string, startedAt int64, background, isErr, ok bool) {
	sinceMs := int64(0)
	if !base.deliveredAt.IsZero() {
		sinceMs = base.deliveredAt.UnixMilli() - 1000
	}
	watermarkAt := max(base.lastActivityAt, base.lastAssistantAt)
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil || m.Kind != "assistant" || m.Phase == "interim" {
			continue
		}
		if !base.active() {
			return m.Text, m.TurnID, m.StartedAt, m.background, m.Error, true
		}
		// The tail can stay at a fixed length as new messages displace old
		// ones. Use timestamps when available and counts as a fallback.
		if base.msgCount > 0 && i < base.msgCount && (m.StartedAt == 0 || (watermarkAt == 0 && sinceMs == 0)) {
			continue
		}
		sameTurnFresh := false
		if base.lastTurnID != "" && m.TurnID == base.lastTurnID && !m.background {
			if m.StartedAt > 0 {
				afterDelivery := base.deliveredAt.IsZero() || m.StartedAt > base.deliveredAt.UnixMilli()
				sameTurnFresh = afterDelivery &&
					((watermarkAt > 0 && m.StartedAt > watermarkAt) || (watermarkAt == 0 && base.msgCount > 0 && i >= base.msgCount))
			} else if base.deliveredAt.IsZero() {
				sameTurnFresh = base.msgCount > 0 && i >= base.msgCount
			}
			if !sameTurnFresh {
				continue
			}
		}
		after := base.lastAssistantAt
		if m.background {
			after = watermarkAt
			if m.StartedAt == 0 && base.lastTurnID != "" && m.TurnID == base.lastTurnID {
				continue
			}
		}
		if m.StartedAt > 0 && m.StartedAt <= after {
			continue
		}
		if sameTurnFresh {
			return m.Text, m.TurnID, m.StartedAt, m.background, m.Error, true
		}
		if m.StartedAt > 0 && sinceMs > 0 {
			if m.StartedAt >= sinceMs {
				return m.Text, m.TurnID, m.StartedAt, m.background, m.Error, true
			}
			continue
		}
		if m.background && m.StartedAt > watermarkAt {
			return m.Text, m.TurnID, m.StartedAt, m.background, m.Error, true
		}
		if base.lastTurnID != "" && m.TurnID != "" && m.TurnID != base.lastTurnID {
			return m.Text, m.TurnID, m.StartedAt, m.background, m.Error, true
		}
		if base.msgCount > 0 && i >= base.msgCount {
			return m.Text, m.TurnID, m.StartedAt, m.background, m.Error, true
		}
		if sinceMs == 0 && base.lastTurnID == "" && base.msgCount == 0 && !base.resumed {
			return m.Text, m.TurnID, m.StartedAt, m.background, m.Error, true
		}
	}
	return "", "", 0, false, false, false
}

// selectTurnActivityAfterBaseline inspects transcript messages and raw
// assistant counters strictly after base to detect turns that did substantive
// work (thinking, tool calls, interactive asks, or empty/redacted assistant
// records) without producing any visible assistant text message.
func selectTurnActivityAfterBaseline(msgs []*Message, tr *transcript, base workerTurnBaseline) workerTurnActivity {
	act := workerTurnActivity{
		msgCount: len(msgs),
	}
	if tr != nil {
		act.userCount = tr.userCount
		act.rawAssistantCount = tr.rawAssistantCount
	}
	sinceMs := int64(0)
	if !base.deliveredAt.IsZero() {
		sinceMs = base.deliveredAt.UnixMilli() - 1000
	}
	watermarkAt := max(base.lastActivityAt, base.lastAssistantAt)
	afterBase := func(i int, m *Message) bool {
		if !base.active() {
			return true
		}
		if base.msgCount > 0 && i < base.msgCount && (m.StartedAt == 0 || (watermarkAt == 0 && sinceMs == 0)) {
			return false
		}
		if watermarkAt > 0 && m.StartedAt > 0 && m.StartedAt <= watermarkAt {
			return false
		}
		if !m.background && base.lastTurnID != "" && m.TurnID != "" && m.TurnID == base.lastTurnID {
			sameTurnFresh := (base.msgCount > 0 && i >= base.msgCount) ||
				(m.StartedAt > 0 && (sinceMs == 0 || m.StartedAt >= sinceMs) && (watermarkAt == 0 || m.StartedAt > watermarkAt))
			if !sameTurnFresh {
				return false
			}
		}
		if m.StartedAt > 0 && sinceMs > 0 && m.StartedAt < sinceMs {
			return false
		}
		if m.StartedAt == 0 {
			return (base.msgCount > 0 && i >= base.msgCount) ||
				(base.lastTurnID != "" && m.TurnID != "" && m.TurnID != base.lastTurnID) ||
				(sinceMs == 0 && base.lastTurnID == "" && base.msgCount == 0 && !base.resumed)
		}
		return true
	}
	for i, m := range msgs {
		if m == nil {
			continue
		}
		if m.background {
			if m.Kind != "tool" && m.Kind != "ask" {
				continue
			}
			if !afterBase(i, m) {
				continue
			}
			if m.Kind == "ask" || !isPostReportExemptTool(m) {
				act.bgNonExemptTools++
			}
			if m.StartedAt > act.latestAt {
				act.latestAt = m.StartedAt
			}
			continue
		}
		if m.Kind == "assistant" && m.Phase != "interim" {
			if afterBase(i, m) {
				act.hasForegroundAssistant = true
			}
			continue
		}
		isInterim := m.Kind == "assistant" && m.Phase == "interim"
		if m.Kind != "thought" && m.Kind != "tool" && m.Kind != "ask" && m.Kind != "user" && !isInterim {
			continue
		}
		if !afterBase(i, m) {
			continue
		}
		if m.TurnID != "" {
			act.latestTurnID = m.TurnID
		}
		if m.StartedAt > act.latestAt {
			act.latestAt = m.StartedAt
		}
		switch m.Kind {
		case "thought":
			act.thoughts++
			act.hasActivity = true
		case "tool":
			act.tools++
			act.hasActivity = true
			if nm := strings.TrimSpace(m.Name); nm != "" {
				act.lastTool = nm
			}
		case "ask":
			act.asks++
			act.hasActivity = true
		case "assistant":
			if m.Phase == "interim" {
				act.hasActivity = true
				if txt := oneLine(m.Text); txt != "" {
					act.lastInterim = clip(txt, 160)
				}
			}
		case "user":
			act.hasUserTurn = true
		}
	}
	if tr != nil {
		fresh := func(index int, at int64) bool {
			if index == 0 {
				return false
			}
			if !base.active() {
				return true
			}
			if at == 0 {
				return base.rawAssistantCount > 0 && index > base.rawAssistantCount
			}
			return at > watermarkAt && at >= sinceMs && index > base.rawAssistantCount
		}
		if act.rawAssistant = fresh(tr.lastForegroundRaw, tr.lastRawAssistantAt); act.rawAssistant {
			act.hasActivity = true
			act.latestAt = max(act.latestAt, tr.lastRawAssistantAt)
		}
		if act.hasBackground = fresh(tr.lastBackgroundRaw, tr.lastBackgroundAt); act.hasBackground {
			act.latestAt = max(act.latestAt, tr.lastBackgroundAt)
		}
	}
	return act
}
