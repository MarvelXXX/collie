package collie

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
)

// isTimerTriggerSettledLocked reports whether every timer run attached to t
// has already reached a terminal state (e.g. replied via collie reply without
// an explicit --re, dispatched, silent, skipped, or failed).
func (sp *Super) isTimerTriggerSettledLocked(t *Trigger) bool {
	ids := timerIDsForTrigger(t)
	if len(ids) == 0 {
		return false
	}
	found := false
	for _, id := range ids {
		tm := sp.findTimerLocked(id)
		if tm == nil {
			continue
		}
		for i := range tm.Runs {
			if tm.Runs[i].TriggerID != t.ID {
				continue
			}
			found = true
			if tm.Runs[i].Status == timerRunStatusRunning {
				return false
			}
		}
	}
	return found
}

// routerSettled runs once after the router finishes a turn that we prompted.
// If it went quiet without a `collie reply` and its screen shows an error
// (bad credentials, region block, quota…), surface that in the chat instead of
// leaving the human staring at silence.
func (sp *Super) routerSettled(ctx context.Context, pane string) {
	_ = sp.routerSettledDeferred(ctx, pane)
}

// routerSettledDeferred behaves like routerSettled and reports true when a
// transient pane.read error left remaining unsettled items waiting for retry,
// telling the caller's tick not to overwrite them with a new turn delivery.
func (sp *Super) routerSettledDeferred(ctx context.Context, pane string) bool {
	sp.mu.Lock()
	asked := sp.routerAskedAt
	// Escape from the watchdog can briefly make an interrupted turn look idle.
	if asked.IsZero() || time.Since(asked) < 4*time.Second || len(sp.routerPendingAck) > 0 || sp.routerInterruptedDelivery != nil || sp.routerNudgeInFlight != nil || sp.handoverBusyLocked() || sp.hubUpdating {
		sp.mu.Unlock()
		return false
	}
	sp.hubDeliveries++
	defer sp.finishHubDelivery()
	barrierAcquired := false
	defer func() {
		if !barrierAcquired {
			return
		}
		barrierAcquired = false
		sp.mu.Lock()
		if sp.routerOverlappedClosings > 0 {
			sp.routerOverlappedClosings--
		}
		sp.notifyPendingUpdateWakeLocked()
		sp.mu.Unlock()
	}()
	defer sp.flush()
	defer sp.stopChannelTyping()
	wasChat := sp.routerAskedChat
	turnTriggers := append([]string(nil), sp.routerTurnTriggers...)
	deliverAfter := cloneDeliverAfter(sp.routerTurnDeliverAfter)
	restoredTurn := sp.routerRestoredTurn
	routerDir := sp.routerDir()
	effKind := sp.effectiveRouterSettingsLocked().RouterKind
	turnSession := sp.routerTurnSession
	preUserCnt := sp.routerTurnPreUserCnt
	answeredChat, unansweredChat := sp.classifyChatTriggersLocked(turnTriggers, asked, deliverAfter)
	answeredIDs := triggerIDSlice(answeredChat)
	unansweredIDs := triggerIDSlice(unansweredChat)
	hadAnyReply := sp.hasCollieReplySinceLocked(asked)
	hasUnsettledNonChat := false
	var settledNonChatIDs []string
	for _, id := range turnTriggers {
		t := sp.st.trigger(id)
		if t == nil || t.Source == "chat" {
			continue
		}
		if sp.isRouterTriggerHandledLocked(id) || sp.isTimerTriggerSettledLocked(t) {
			settledNonChatIDs = append(settledNonChatIDs, id)
			continue
		}
		hasUnsettledNonChat = true
	}
	sp.routerAskedAt = time.Time{}
	sp.routerAskedChat = false
	sp.routerRestoredTurn = nil
	if (hadAnyReply || len(settledNonChatIDs) > 0) && len(unansweredIDs) == 0 && !hasUnsettledNonChat {
		now := sp.now()
		sp.markRouterTriggersHandledLocked(turnTriggers, now)
		sp.settleRunningTimerTriggersLocked(turnTriggers, timerRunStatusSilent, "", now)
		sp.routerRetries = 0
		sp.cancelRouterRetryLocked()
		sp.routerErr = nil // a real reply means the router recovered
		sp.routerModelColdRestartIDs = nil
		sp.routerIdleSince = now
		sp.routerTurnTriggers = nil
		sp.routerTurnDeliverAfter = nil
		sp.routerTurnPane = ""
		sp.routerTurnSession = ""
		sp.routerTurnPreUserCnt = 0
		sp.clearBlockedTriggersLocked()
		sp.clearActiveTurnCheckpointLocked()
		guard := sp.takeInstructionsGuardLocked()
		sp.notifyPendingUpdateWakeLocked()
		sp.mu.Unlock()
		sp.enforceInstructionsGuard(guard)
		return false
	}
	handledPartial := slices.Clone(settledNonChatIDs)
	if hadAnyReply {
		handledPartial = append(handledPartial, answeredIDs...)
	}
	settledSet := make(map[string]bool, len(handledPartial))
	for _, id := range handledPartial {
		settledSet[id] = true
	}
	remainingIDs := make([]string, 0, len(turnTriggers))
	for _, id := range turnTriggers {
		if !settledSet[id] && !sp.isRouterTriggerHandledLocked(id) {
			remainingIDs = append(remainingIDs, id)
		}
	}
	if len(handledPartial) > 0 {
		sp.markRouterTriggersHandledLocked(handledPartial, sp.now())
		sp.routerTurnTriggers = append([]string(nil), remainingIDs...)
		// Leave the checkpoint intact until the remaining messages have an
		// outcome. Screen reads and retry backoff can cross a Hub restart.
	}
	// Acquire the refcounted single-writer barrier before unlocking for
	// pane.read so a concurrent RequestHandover cannot swallow unsettled
	// triggers while this turn is being settled.
	if sp.routerOverlappedClosings == 0 {
		sp.routerOverlappedClosings++
		barrierAcquired = true
	}
	sp.mu.Unlock()

	rr, err := sp.s.herdr.Read(ctx, pane, "recent_unwrapped", "text", 60)
	if err != nil {
		if isHerdrNotFoundErr(err) || restoredTurn != nil {
			reason := "interrupted"
			if restoredTurn != nil {
				reason = "restart"
			}
			var guard *instructionsGuardSnapshot
			sp.mu.Lock()
			if sp.routerAskedAt.IsZero() {
				now := sp.now()
				if len(unansweredIDs) > 0 {
					sp.markMissedChatTriggersLocked(unansweredIDs, asked, deliverAfter, reason, now)
				}
				sp.settleRunningTimerTriggersLocked(turnTriggers, timerRunStatusFailed, "", now)
				sp.routerTurnTriggers = nil
				sp.routerTurnDeliverAfter = nil
				guard = sp.takeInstructionsGuardLocked()
				sp.clearActiveTurnCheckpointLocked()
				sp.notifyPendingUpdateWakeLocked()
			}
			sp.mu.Unlock()
			sp.enforceInstructionsGuard(guard)
		} else if len(remainingIDs) > 0 {
			// Restore routerAskedAt on transient pane.read failures so the next
			// healthy settlement retries remaining non-chat/chat items and a
			// concurrent RequestHandover defers them instead of marking handled.
			restored := false
			sp.mu.Lock()
			if sp.routerAskedAt.IsZero() {
				sp.routerAskedAt = asked
				sp.routerAskedChat = wasChat
				restored = true
			}
			sp.mu.Unlock()
			return restored
		}
		return false
	}
	var (
		wall       cliAuthWall
		hasWall    bool
		msg        string
		refusalErr string
	)
	turnClean, txRefusal, txAPIErr := sp.inspectRouterLocalTranscriptTurn(effKind, turnSession, pane, routerDir, preUserCnt, turnTriggers, asked)
	if txRefusal != "" {
		refusalErr = txRefusal
	} else if !turnClean {
		wall, hasWall, msg = sp.inspectRouterScreen(ctx, pane, rr.Text)
		if !hasWall && txAPIErr != "" {
			if msg == "" {
				if w, ok := detectCLIAuthWallEx(txAPIErr, cliAuthDetectOptions{}); ok {
					wall, hasWall = w, true
				} else {
					msg = txAPIErr
				}
			} else if !isQuotaExhaustedError(msg) && isQuotaExhaustedError(txAPIErr) {
				msg = txAPIErr
			}
		}
		if !hasWall && msg != "" {
			if isWorkerContentBlockedError(msg) {
				refusalErr = sanitizeContentBlockReason(msg)
				if refusalErr == "" {
					refusalErr = clip(oneLine(msg), 200)
				}
			} else if isGenericStreamCutError(msg) && normalizeRouterLiveKind(effKind) == "claude" && isHubLocalPane(pane) && sp.s != nil {
				txPath, _ := sp.s.findTranscript("claude", "id", turnSession, pane, routerDir)
				if txPath == "" && turnSession != "" {
					txPath, _ = sp.s.findTranscript("claude", "", "", pane, routerDir)
				}
				if tailBlock := readClaudeTailContentBlockError(txPath); tailBlock != "" {
					refusalErr = tailBlock
				}
			}
		}
	}
	if refusalErr != "" {
		sp.verifyInstructionsGuard(true)
		refusalTriggers := turnTriggers
		if hadAnyReply && len(unansweredIDs) > 0 {
			refusalTriggers = unansweredIDs
		}
		sp.handleRouterRefusal(ctx, pane, refusalErr, refusalTriggers, asked, deliverAfter)
		return false
	}
	if hasWall {
		sp.verifyInstructionsGuard(true)
		sp.mu.Lock()
		curKind := sp.effectiveRouterSettingsLocked().RouterKind
		sp.mu.Unlock()
		sp.handleRouterAuthWall(ctx, pane, curKind, wall)
		return false
	}
	if msg != "" {
		// Deterministic quota / usage-limit / credit exhaustion never recovers
		// from short backoff retries: skip all 3 retries immediately and either
		// auto-switch to the configured fallback or present one-click switch
		// options synced across Web UI and Feishu.
		quotaMismatch := false
		if exhausted, reset := classifyRouterQuotaError(msg); exhausted {
			sp.mu.Lock()
			curKind, curModel := sp.activeRouterTargetLocked()
			sp.mu.Unlock()
			if sp.confirmRouterQuotaErrorMatchesActivePool(curKind, curModel, msg) {
				sp.verifyInstructionsGuard(true)
				sp.handleRouterQuotaExhausted(ctx, pane, msg, reset)
				return false
			}
			quotaMismatch = true
			log.Printf("router quota error mismatch with active pool (%s/%s), downgrading to backoff retry: %s", curKind, curModel, msg)
		}
		class := classifyRouterTurnError(msg)
		if quotaMismatch && class == routerErrPermanent {
			class = routerErrServerTransient
		}
		errCode := classifyRouterErrorCode(msg)
		// Zero-LLM automatic cold-switch/restart safety nets for deterministic
		// single-session failures that recover in a fresh CLI process:
		//   - context_length_exceeded (native CLI auto-compact disabled)
		//   - unknown model / model not found (in-process model catalog loss)
		// Each uses an independent 2m anti-loop cooldown so persistent errors
		// degrade cleanly to the permanent error notice instead of restarting
		// forever.
		if class == routerErrPermanent {
			coldTriggers := turnTriggers
			if hadAnyReply || len(settledNonChatIDs) > 0 {
				coldTriggers = remainingIDs
			}
			if routerContextErrRe.MatchString(msg) {
				if sp.tryAutoColdRestart(
					ctx, pane, msg, coldTriggers,
					routerUnflushedReasonContextOverflow,
					routerContextOverflowCooldown,
					"Collie · 上下文超限冷切前的会话",
					"Collie 当前会话上下文超出模型限制，已自动零整理冷切至新会话并继续处理刚才的消息",
					barrierAcquired,
				) {
					return false
				}
			} else if routerModelNotFoundErrRe.MatchString(msg) && (errCode == "unknown" || errCode == "launch_failed") {
				if sp.tryAutoColdRestart(
					ctx, pane, msg, coldTriggers,
					routerUnflushedReasonModelRestart,
					routerModelNotFoundCooldown,
					"Collie · 模型目录异常冷重启前的会话",
					"Collie 当前进程模型目录异常，正在尝试冷重启至新会话并继续处理刚才的消息",
					barrierAcquired,
				) {
					return false
				}
			}
		}
		sp.mu.Lock()
		if class != routerErrPermanent {
			waits := sp.routerRetryScheduleForLocked(class, errCode)
			if n := sp.routerRetries; n < len(waits) {
				sp.routerRetries++
				wait := waits[n]
				needsRebuild := class == routerErrServerTransient && errCode == "network" && sp.routerRetries >= 2
				if needsRebuild {
					sp.routerNeedsNetRebuild = true
					sp.routerTurnPane = firstNonEmpty(sp.routerTurnPane, pane)
					sp.routerTurnSession = firstNonEmpty(sp.routerTurnSession, strings.TrimSpace(turnSession))
				}
				log.Printf("router %s error (%d/%d, rebuild=%v), retrying silently in %s: %s", class.logLabel(), sp.routerRetries, len(waits), needsRebuild, wait, msg)
				retryChat := len(unansweredIDs) > 0 || (wasChat && len(turnTriggers) == 0)
				sp.scheduleRouterRetryLocked(wait, retryChat)
				guard := sp.peekInstructionsGuardLocked()
				sp.mu.Unlock()
				sp.enforceInstructionsGuard(guard)
				return false
			}
		}
		attempts := sp.routerRetries
		if class == routerErrPermanent {
			attempts = 0
		}
		failClass := classifyEngineFailureKind(msg)
		if class != routerErrPermanent && (failClass == engineFailRateLimit || failClass == engineFailOverloaded || failClass == engineFailStreamCut) {
			fallbackTriggers := turnTriggers
			if hadAnyReply && len(unansweredIDs) > 0 {
				fallbackTriggers = unansweredIDs
			}
			sp.mu.Unlock()
			if sp.tryAutoFailureFallback(ctx, pane, failClass, msg, fallbackTriggers, attempts) {
				return false
			}
			sp.mu.Lock()
		}
		sp.routerRetries = 0
		sp.cancelRouterRetryLocked()
		log.Printf("router %s error surfaced (retries=%d): %s", class.logLabel(), attempts, msg)
		classifiedErr := classifyRouterError(sp.effectiveRouterSettingsLocked().RouterKind, msg, attempts)
		isRegion := class == routerErrRegionTransient || isRegionRestrictedError(msg)
		isNetErr := classifiedErr != nil && classifiedErr.Code == "network"
		if isNetErr {
			sp.routerNeedsNetRebuild = true
		}
		if len(sp.routerTurnTriggers) > 0 {
			sp.recordBlockedTriggersLocked(sp.routerTurnTriggers)
		}
		if (classifiedErr == nil || classifiedErr.Code != "auth") && len(unansweredIDs) > 0 {
			missReason := "error"
			if isRegion {
				missReason = "region"
			}
			sp.markMissedChatTriggersLocked(unansweredIDs, asked, deliverAfter, missReason, sp.now())
		}
		failedTimerIDs := make([]string, 0, len(turnTriggers)+len(sp.routerTurnTriggers))
		failedTimerIDs = append(failedTimerIDs, turnTriggers...)
		failedTimerIDs = append(failedTimerIDs, sp.routerTurnTriggers...)
		sp.settleRunningTimerTriggersLocked(failedTimerIDs, timerRunStatusFailed, firstLine(msg), sp.now())
		sp.routerTurnTriggers = nil
		sp.routerTurnDeliverAfter = nil
		sp.routerTurnPane = ""
		sp.routerTurnSession = ""
		sp.routerTurnPreUserCnt = 0
		guard := sp.takeInstructionsGuardLocked()
		sp.clearActiveTurnCheckpointLocked()
		text := formatRouterErrorNotice(msg, class, attempts)
		if errEntry := sp.recordRouterErrorNoticeLocked(text, classifiedErr); errEntry != nil {
			sp.pinEntryChannelLocked(errEntry, sp.resolveTriggersIMChannelLocked(turnTriggers, unansweredIDs))
		}
		sp.mu.Unlock()
		sp.enforceInstructionsGuard(guard)
		return false
	}
	restoredDropped := false
	if restoredTurn != nil && len(unansweredIDs) > 0 {
		snap := sp.readRouterTranscriptSnap(sp.s, effKind, turnSession, pane, routerDir)
		consumed := false
		if snap.hasTranscript {
			for _, u := range snap.recentUsers {
				if userMsgMatchesAnyTrigger(u.text, unansweredIDs) {
					consumed = true
					break
				}
			}
		}
		if !consumed {
			restoredDropped = true
		}
	}
	sp.mu.Lock()
	now := sp.now()
	sp.routerRetries = 0 // a quiet turn, no error: it is working again
	sp.cancelRouterRetryLocked()
	sp.routerErr = nil
	sp.routerModelColdRestartIDs = nil
	sp.routerNeedsNetRebuild = false
	sp.routerIdleSince = now
	sp.clearBlockedTriggersLocked()
	var guard *instructionsGuardSnapshot
	if sp.routerAskedAt.IsZero() {
		guard = sp.takeInstructionsGuardLocked()
		sp.routerTurnTriggers = nil
		sp.routerTurnDeliverAfter = nil
		sp.routerTurnPane = ""
		sp.routerTurnSession = ""
		sp.routerTurnPreUserCnt = 0
		sp.clearActiveTurnCheckpointLocked()
		if restoredDropped {
			sp.markMissedChatTriggersLocked(unansweredIDs, asked, deliverAfter, "restart", now)
			sp.settleRunningTimerTriggersLocked(turnTriggers, timerRunStatusFailed, "", now)
		} else {
			sp.markRouterTriggersHandledLocked(turnTriggers, now)
			sp.settleRunningTimerTriggersLocked(turnTriggers, timerRunStatusSilent, "", now)
			checkIDs := unansweredIDs
			if len(checkIDs) == 0 && len(turnTriggers) > 0 {
				checkIDs = turnTriggers
			}
			ackEntries := sp.markSilentAckTriggersLocked(checkIDs, asked, deliverAfter)
			if len(ackEntries) > 0 {
				for _, eid := range ackEntries {
					sp.clearMissedEntryLocked(eid)
				}
			}
			if len(ackEntries) > 0 || (wasChat && len(turnTriggers) == 0 && !sp.hasCollieReplySinceLocked(asked)) {
				sp.routerSilentAckSeq++
				sp.routerSilentAck = &routerSilentAckState{
					Seq:     sp.routerSilentAckSeq,
					Entries: ackEntries,
					At:      now,
				}
				sp.changedLocked()
			}
		}
	}
	sp.notifyPendingUpdateWakeLocked()
	sp.mu.Unlock()
	sp.enforceInstructionsGuard(guard)
	return false
}

type routerErrorClass int

const (
	routerErrServerTransient routerErrorClass = iota // upstream 5xx / 429 burst / overload / network / timeout
	routerErrQuickTransient                          // local executor state glitch / canceled / aborted / interrupted
	routerErrRegionTransient                         // region-restricted 400 (proxy node drift): 1 short silent retry, then fallback card
	routerErrPermanent                               // deterministic auth / model / bad-request / not-installed
)

func (c routerErrorClass) logLabel() string {
	switch c {
	case routerErrQuickTransient:
		return "transient-cancel"
	case routerErrRegionTransient:
		return "transient-region"
	case routerErrPermanent:
		return "permanent"
	default:
		return "transient-api"
	}
}

var (
	// routerPermanentErrRe matches deterministic non-transient failures (auth,
	// invalid model, invalid request, context limit, region restriction, missing
	// CLI binary) that cannot self-heal via blind backoff retries.
	routerPermanentErrRe = regexp.MustCompile(`(?i)(` +
		`api error:\s*(?:400|401|403|404|422)\b|` +
		`unexpected status\s*(?:400|401|403|404|422)\b|` +
		`(?:http(?:\s+error)?\s+|status(?:\s+code)?[\s:=]+)(?:400|401|403|404|422)\b|` +
		`\b(?:401\s+unauthorized|403\s+forbidden)\b|` +
		hardBudgetOr402Pattern + `|` +
		`invalid api key|no api key|missing api key|api key is invalid|credentials or api key are invalid|` +
		`(?:please\s+)?(?:run|type|use)\s+/login\b|login\s+(?:reached\s+its\s+time\s+limit|timed?\s*out|expired|failed|required)\b|run ['"]?(?:claude\s+auth\s+login|codex\s+login|(?:cursor-)?agent\s+login)['"]?|cursor login|` +
		`not logged in|not signed in|not authenticated|authentication (?:required|failed|timed?\s*out)|` +
		`\bunauthori[sz]ed\b|\bunauthenticated\b|\bpermission[_\s]+denied\b|` +
		`token(?:\s+has)?\s+expired|auth_unavailable|\breauth\b|` +
		`invalid model|unsupported model|` + modelNotFoundErrPattern + `|no models?\s+(?:available|configured)|` + modelConfigErrPattern + `|` +
		`invalid_request_error|failed_precondition|` +
		`context[_\s]+length[_\s]+exceeded|maximum\s+context\s+length|prompt\s+is\s+too\s+long|input\s+is\s+too\s+long|too\s+many\s+tokens|request\s+too\s+large|` +
		`region\s+is\s+not\s+supported|unsupported\s+region|not\s+available\s+in\s+your\s+(?:country|region)|country,\s*region,\s*or\s*territory\s+not\s+supported|` +
		`executable\s+file\s+not\s+found|command\s+not\s+found|failed\s+to\s+initialize\s+session\s+services|` +
		`登录(?:超时|已?过期|已?失效|态已?(?:失效|过期)|状态已?(?:失效|过期))|未登录|请重新登录|凭[据证]失效|鉴权失败|认证失败|账号被禁用|账号异常|触发风控|内容审核|登录二维码已过期|模型不可用|不支持的模型|上下文超限` +
		`)`)

	// routerServerBackoffErrRe matches upstream rate-limit, overload, 5xx,
	// and network/timeout failures that should use standard slow backoff rather
	// than fast local-cancel retries. Status codes require HTTP/API/reason context
	// so step indices (e.g. "at index 503") are never mistaken for HTTP 503.
	routerServerBackoffErrRe = regexp.MustCompile(`(?i)(` +
		`api error:\s*(?:429|500|502|503|504|529)\b|` +
		`unexpected status\s*(?:429|500|502|503|504|529)\b|` +
		`(?:http(?:\s+error)?\s+|status(?:\s+code)?[\s:=]+)(?:429|500|502|503|504|529)\b|` +
		`\b(?:429\s+too\s+many\s+requests|500\s+internal\s+server\s+error|502\s+bad\s+gateway|503\s+service\s+unavailable|504\s+gateway\s+timeout|529\s+overloaded)\b|` +
		`rate.?limit(?:ed|_error|\s+exceeded|\s+reached)?\b|too\s+many\s+requests|retry-after|` +
		`overloaded(?:_error)?\b|service[\s_-]+unavailable|\btemporarily\s+unavailable\b|bad[\s_-]+gateway|gateway[\s_-]+timeout|internal\s+server\s+error|` +
		networkTransportErrPattern + `|\btimed?\s*out\b|` +
		`upstream\s+stream\s+error|stream\s+error|server\s+error\s+mid-response|the\s+response\s+above\s+may\s+be\s+incomplete|api\s+error:\s*server\s+error\b|` + workerStreamCutPattern + `|` + workerOverloadedPattern + `|` +
		`请求频率过高|触发限流|频率限制` +
		`)`)

	// routerQuickTransientErrRe matches local cancellation / executor state
	// glitches (not upstream rate-limit or outage) that usually self-heal
	// within a few seconds.
	routerQuickTransientErrRe = regexp.MustCompile(`(?i)(` +
		`cortex_step_status_cancell?ed|step_status_cancell?ed|` +
		`expected\s+pending(?:\s+\w+){0,3}\s+step|` +
		`agent\s+executor\s+error|executor\s+error|` +
		`invalid\s+step\s+state|unexpected\s+step\s+status|step\s+already\s+completed|step\s+not\s+pending|` +
		`(?:context|operation|request|turn|step|stream|execution|task)\s+cancell?ed|` +
		`(?:code|status)\s*[:=]\s*cancell?ed|\bstatus\s+[a-z0-9_]*cancell?ed\b|\bcancell?ed\b|` +
		`(?:request|operation|stream|turn|execution)\s+aborted|\berr_aborted\b|\babort\s*error\b|` +
		`(?:turn|execution|step)\s+interrupted|` +
		`操作被取消|请求已取消|执行被中断|已取消` +
		`)`)

	routerModelErrRe         = regexp.MustCompile(`(?i)(invalid model|unsupported model|` + modelNotFoundErrPattern + `|no models?\s+(?:available|configured)|` + modelConfigErrPattern + `|模型不可用|不支持的模型)`)
	routerModelNotFoundErrRe = regexp.MustCompile(`(?i)` + modelNotFoundErrPattern)
	routerContextErrRe       = regexp.MustCompile(`(?i)(context[_\s]+length[_\s]+exceeded|maximum\s+context\s+length|prompt\s+is\s+too\s+long|input\s+is\s+too\s+long|too\s+many\s+tokens|request\s+too\s+large|上下文超限)`)
	routerRegionErrRe        = workerRegionRestrictedRe
)

// classifyRouterTurnError distinguishes region-restricted 400 drift (1 short
// silent retry), deterministic non-transient failures, upstream
// rate-limit/outage/network backoff errors, and local transient
// cancellation/executor glitches.
func classifyRouterTurnError(msg string) routerErrorClass {
	s := strings.TrimSpace(msg)
	if s == "" {
		return routerErrServerTransient
	}
	if isRegionRestrictedError(s) {
		return routerErrRegionTransient
	}
	if isWorkerContentBlockedError(s) {
		return routerErrPermanent
	}
	if routerPermanentErrRe.MatchString(s) || isCLIAuthNotSignedIn(s) {
		return routerErrPermanent
	}
	if routerServerBackoffErrRe.MatchString(s) {
		return routerErrServerTransient
	}
	if routerQuickTransientErrRe.MatchString(s) {
		return routerErrQuickTransient
	}
	return routerErrServerTransient
}

const (
	routerContextOverflowCooldown = 2 * time.Minute
	routerModelNotFoundCooldown   = 2 * time.Minute
)

// tryAutoColdSwitchOnContextOverflow rescues a router session that hit a
// deterministic context-length overflow (e.g. a single massive turn crossing
// the model window after native CLI auto-compaction is disabled) by archiving
// the overflowed session as Unflushed (0 LLM flush), re-queueing the turn's
// triggers, and overlapping old-close + fresh cold-start. Returns false (letting
// routerSettled surface the permanent notice) when within the 2m anti-loop
// cooldown or while paused/updating/handing-over/dreaming.
func (sp *Super) tryAutoColdSwitchOnContextOverflow(ctx context.Context, pane, rawErr string, turnTriggers []string) bool {
	return sp.tryAutoColdRestart(
		ctx, pane, rawErr, turnTriggers,
		routerUnflushedReasonContextOverflow,
		routerContextOverflowCooldown,
		"Collie · 上下文超限冷切前的会话",
		"Collie 当前会话上下文超出模型限制，已自动零整理冷切至新会话并继续处理刚才的消息",
		false,
	)
}

// tryAutoColdRestartOnModelNotFound rescues a router session whose CLI process
// lost its in-memory model catalog (e.g. "unknown model key ...: model not
// found") by cold-restarting into a fresh CLI process via the same overlapped
// restart path. Its independent 2m anti-loop cooldown ensures a genuinely
// invalid model degrades immediately to the permanent error notice on the
// restarted process instead of looping.
func (sp *Super) tryAutoColdRestartOnModelNotFound(ctx context.Context, pane, rawErr string, turnTriggers []string) bool {
	return sp.tryAutoColdRestart(
		ctx, pane, rawErr, turnTriggers,
		routerUnflushedReasonModelRestart,
		routerModelNotFoundCooldown,
		"Collie · 模型目录异常冷重启前的会话",
		"Collie 当前进程模型目录异常，正在尝试冷重启至新会话并继续处理刚才的消息",
		false,
	)
}

func (sp *Super) tryAutoColdRestart(ctx context.Context, pane, rawErr string, turnTriggers []string, reason string, cooldown time.Duration, archiveTitlePrefix, notice string, callerHoldsBarrier bool) bool {
	if sp == nil || sp.st == nil {
		return false
	}
	now := sp.now()
	if now.IsZero() {
		now = time.Now()
	}
	sp.mu.Lock()
	if sp.st.Settings.Paused || sp.isHubUpdatingLocked() || sp.handoverBusyLocked() || sp.dream != nil || sp.routerLaunching || (!callerHoldsBarrier && sp.routerOverlappedClosings > 0) {
		sp.mu.Unlock()
		return false
	}
	// Deduplicate replay-chain IDs strictly from the current turn (excluding
	// historical blocked IDs so a past permanent failure never blocks a new turn).
	turnIDs := make([]string, 0, len(turnTriggers)+len(sp.routerTurnTriggers))
	seenTurn := make(map[string]bool, len(turnTriggers)+len(sp.routerTurnTriggers))
	for _, id := range append(slices.Clone(turnTriggers), sp.routerTurnTriggers...) {
		if id != "" && !seenTurn[id] {
			seenTurn[id] = true
			turnIDs = append(turnIDs, id)
		}
	}
	requeueIDs := slices.Clone(sp.routerBlockedTriggersLocked())
	seen := make(map[string]bool, len(requeueIDs)+len(turnIDs))
	for _, id := range requeueIDs {
		seen[id] = true
	}
	for _, id := range turnIDs {
		if !seen[id] {
			seen[id] = true
			requeueIDs = append(requeueIDs, id)
		}
	}
	if reason == routerUnflushedReasonModelRestart {
		curKind, curModel := sp.activeRouterTargetLocked()
		targetKey := routerTargetKey(curKind, curModel)
		sameTarget := sp.routerModelColdRestartKey == targetKey
		if sameTarget && !sp.routerLastModelColdRestartAt.IsZero() && now.Sub(sp.routerLastModelColdRestartAt) < cooldown {
			sp.mu.Unlock()
			return false
		}
		if sameTarget && len(sp.routerModelColdRestartIDs) > 0 {
			for _, id := range turnIDs {
				if sp.routerModelColdRestartIDs[id] {
					sp.mu.Unlock()
					return false
				}
			}
		}
		sp.routerLastModelColdRestartAt = now
		sp.routerModelColdRestartKey = targetKey
		if len(requeueIDs) > 0 {
			replayed := make(map[string]bool, len(requeueIDs))
			for _, id := range requeueIDs {
				replayed[id] = true
			}
			sp.routerModelColdRestartIDs = replayed
		} else {
			sp.routerModelColdRestartIDs = nil
		}
	} else {
		if !sp.routerLastContextColdSwitchAt.IsZero() && now.Sub(sp.routerLastContextColdSwitchAt) < cooldown {
			sp.mu.Unlock()
			return false
		}
		sp.routerLastContextColdSwitchAt = now
	}
	// Hold the refcounted single-writer barrier across archival and flush until
	// restartRouterOverlapped takes over so a concurrent RequestHandover cannot
	// mark unsettled triggers handled.
	if !callerHoldsBarrier {
		sp.routerOverlappedClosings++
	}
	sp.routerRetries = 0
	sp.cancelRouterRetryLocked()
	guard := sp.takeInstructionsGuardLocked()
	sp.mu.Unlock()
	if !callerHoldsBarrier {
		defer func() {
			sp.mu.Lock()
			if sp.routerOverlappedClosings > 0 {
				sp.routerOverlappedClosings--
			}
			sp.notifyPendingUpdateWakeLocked()
			sp.mu.Unlock()
		}()
	}
	sp.enforceInstructionsGuard(guard)

	log.Printf("router %s auto cold-restart: pane=%s requeue=%d rawErr=%q", reason, pane, len(requeueIDs), clip(oneLine(rawErr), 200))

	histRef := sp.archiveRouterSessionBeforeSwitchWithReason(
		ctx,
		reason,
		archiveTitlePrefix+"（"+now.Format("01-02 15:04")+"）",
	)

	sp.mu.Lock()
	sp.routerErr = nil
	sp.routerNeedsNetRebuild = false
	sp.requeueTriggersForRouterLocked(requeueIDs)
	sp.clearBlockedTriggersLocked()
	sp.clearActiveTurnCheckpointLocked()
	sp.routerTurnTriggers = nil
	sp.routerTurnDeliverAfter = nil
	sp.routerTurnPane = ""
	sp.routerTurnSession = ""
	sp.routerTurnPreUserCnt = 0
	sp.addSilentEntryLocked("event", mainThread, notice, histRef, "info")
	sp.notifyPendingUpdateWakeLocked()
	sp.mu.Unlock()
	sp.flush()

	if err := sp.restartRouterOverlapped(ctx, pane, true); err != nil {
		log.Printf("router %s cold-restart: %v", reason, err)
	}
	return true
}

// formatRouterErrorNotice builds a single concise, human-readable main-chat
// notice without leaking raw CLI internals, stack traces, or truncated error dumps.
func formatRouterErrorNotice(rawMsg string, class routerErrorClass, retries int) string {
	code := classifyRouterErrorCode(rawMsg)
	if class == routerErrRegionTransient || code == "region" || routerRegionErrRe.MatchString(rawMsg) {
		if retries > 0 {
			return fmt.Sprintf("当前网络出口落在了该引擎不支持的地区（常见为代理节点波动），自动重试 %d 次后仍未恢复；可点击下方「重试」或「切换其他引擎」（排队消息不会丢）", retries)
		}
		return "当前网络出口落在了该引擎不支持的地区（常见为代理节点波动）；可切换代理后点「重试」，或「切换其他引擎」（排队消息不会丢）"
	}
	if class == routerErrPermanent {
		switch {
		case code == "not_installed":
			return "Collie 当前配置的引擎未安装或不可用，请在 自动化 → 设置 里更换引擎"
		case routerModelErrRe.MatchString(rawMsg):
			return "Collie 当前配置的模型不可用，请在 自动化 → 设置 里更换模型或引擎"
		case routerContextErrRe.MatchString(rawMsg):
			return "Collie 当前会话上下文超出模型限制，可以发起交接或重启会话后再试"
		case code == "auth":
			return "Collie 当前引擎登录态或鉴权失效，请重新登录后再试，或在 自动化 → 设置 里更换引擎"
		case code == "refusal":
			return "Collie 当前回合触发了上游安全分类器拦截，未能发出回复；请切换模型/引擎或开干净新会话后重试"
		default:
			return "Collie 当前请求被模型服务拒绝，请稍后再试，或在 自动化 → 设置 里切换模型或引擎"
		}
	}
	if retries <= 0 {
		retries = 1
	}
	if class == routerErrQuickTransient {
		return fmt.Sprintf("Collie 刚才连续遇到执行中断，自动重试 %d 次后仍未恢复；可以再发一次消息，或在 自动化 → 设置 里换一个引擎", retries)
	}
	switch code {
	case "rate":
		return fmt.Sprintf("Collie 触发了模型频率限制，自动重试 %d 次后仍未恢复；可以稍后再试，或在 自动化 → 设置 里换一个引擎", retries)
	case "overloaded":
		return fmt.Sprintf("Collie 当前模型服务过载（529），自动重试 %d 次后仍未恢复；可以稍后再试，或在 自动化 → 设置 里换一个引擎", retries)
	case "stream_cut":
		return fmt.Sprintf("Collie 当前回合响应流中途中断（EOF/streamCut），自动重试 %d 次后仍未恢复；可以再发一次消息，或在 自动化 → 设置 里换一个引擎", retries)
	case "network":
		return fmt.Sprintf("Collie 连接模型服务超时或网络异常，自动重试 %d 次后仍未恢复；请检查网络或代理后再试", retries)
	default:
		return fmt.Sprintf("Collie 刚才遇到模型服务异常，自动重试 %d 次后仍未恢复；可以稍后再试，或在 自动化 → 设置 里换一个引擎", retries)
	}
}
