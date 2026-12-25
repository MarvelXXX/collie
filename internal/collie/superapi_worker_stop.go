package collie

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Worker stop orchestration: post-report graceful drain, guarded stop with
// rollback on workspace.close failure, and superseded same-topic error cleanup.

// stopDrainTimings configures superStop's post-report graceful drain behavior.
// When a worker has just called `collie report`, its agent CLI still needs a
// short window to finish streaming and flushing its closing assistant reply;
// sending Esc + workspace.close immediately truncates that reply mid-sentence
// (e.g. Antigravity writes status:"CANCELED" with an unclosed Markdown line).
type stopDrainTimings struct {
	freshWindow time.Duration
	maxWait     time.Duration
	poll        time.Duration
	idleSettle  time.Duration
	escSettle   time.Duration
}

var (
	defaultStopDrainTimings = stopDrainTimings{
		freshWindow: 90 * time.Second,
		maxWait:     30 * time.Second,
		poll:        350 * time.Millisecond,
		idleSettle:  1500 * time.Millisecond,
		escSettle:   700 * time.Millisecond,
	}
	stopDrainTimingsMu       sync.RWMutex
	stopDrainTimingsOverride = map[*Super]stopDrainTimings{}
)

func stopTimingsFor(sp *Super) stopDrainTimings {
	if sp != nil {
		stopDrainTimingsMu.RLock()
		cfg, ok := stopDrainTimingsOverride[sp]
		stopDrainTimingsMu.RUnlock()
		if ok {
			return cfg
		}
	}
	return defaultStopDrainTimings
}

// workerStop owns a single stop attempt, including its optional drain. Callers
// that join the attempt read the result after done closes.
type workerStop struct {
	ref         workerRef
	before      Worker
	done        chan struct{}
	cancelDrain context.CancelFunc
	code        int
	result      map[string]any
}

func (stop *workerStop) wait(ctx context.Context, force bool) (int, map[string]any) {
	if force && stop.cancelDrain != nil {
		stop.cancelDrain()
	}
	select {
	case <-stop.done:
		return stop.code, stop.result
	case <-ctx.Done():
		return http.StatusGatewayTimeout, map[string]any{"error": ctx.Err().Error()}
	}
}

func (sp *Super) workerStopLocked(w *Worker) *workerStop {
	if w == nil {
		return nil
	}
	stop := sp.workerStops[w.Name]
	if stop != nil && w.generation == stop.ref.generation && w.stopEpoch == stop.ref.stopEpoch {
		return stop
	}
	return nil
}

func hasTriggerForWorkerAfterLocked(triggers []*Trigger, workerName string, after time.Time) bool {
	if workerName == "" || after.IsZero() {
		return false
	}
	for _, t := range triggers {
		if t == nil || !t.At.After(after) || t.Status == "ignored" {
			continue
		}
		if contains(t.Targets, workerName) {
			return true
		}
	}
	return false
}

// probePaneStopState queries the pane's live status on its machine so
// superStop can tell whether a recently-reported worker is still streaming its
// final turn vs already idle/done or gone.
func (s *Server) probePaneStopState(ctx context.Context, paneID string) (alive, working, blocked, known bool) {
	if s == nil || s.herdr == nil || paneID == "" {
		return false, false, false, false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	panes, err := s.herdr.PanesOnMachine(probeCtx, machineOf(paneID))
	if err == nil {
		for _, p := range panes {
			if p.ID != paneID {
				continue
			}
			st := strings.ToLower(strings.TrimSpace(p.AgentStatus))
			if deref(p.Agent) == "" && !isActiveAgentStatus(st) {
				return false, false, false, true
			}
			if st == "working" {
				return true, true, false, true
			}
			if st == "blocked" {
				return true, false, true, true
			}
			if rr, rerr := s.herdr.Read(probeCtx, paneID, "detection", "text", 0); rerr == nil {
				if screenAsks(rr.Text) {
					return true, false, true, true
				}
				if screenLooksActivelyWorking(rr.Text) {
					return true, true, false, true
				}
			} else if isHerdrNotFoundErr(rerr) {
				return false, false, false, true
			}
			return true, false, false, true
		}
		return false, false, false, true
	}
	if rr, rerr := s.herdr.Read(probeCtx, paneID, "detection", "text", 0); rerr == nil {
		if screenAsks(rr.Text) {
			return true, false, true, true
		}
		if screenLooksActivelyWorking(rr.Text) {
			return true, true, false, true
		}
		return true, false, false, true
	} else if isHerdrNotFoundErr(rerr) {
		return false, false, false, true
	}
	return false, false, false, false
}

// waitForPostReportDrain gives a worker that just invoked `collie report` a
// bounded grace window to finish streaming and flushing its final assistant
// turn before superStop interrupts or closes its workspace. It returns true
// when the pane still needs an Esc interrupt (timeout, blocked dialog, or
// canceled context) and false once the turn has settled cleanly.
func (s *Server) waitForPostReportDrain(ctx context.Context, wk *Worker, cfg stopDrainTimings) bool {
	needInterrupt, _ := s.waitForPostReportDrainResult(ctx, wk, cfg)
	return needInterrupt
}

// waitForPostReportDrainResult behaves like waitForPostReportDrain and also
// reports persistVeto=true when the drain observed an explicit blocked dialog
// or timed out while the pane was still actively working.
func (s *Server) waitForPostReportDrainResult(ctx context.Context, wk *Worker, cfg stopDrainTimings) (needInterrupt, persistVeto bool) {
	if s.herdr == nil || wk.PaneID == "" || cfg.maxWait <= 0 {
		return true, false
	}
	deadline := time.Now().Add(cfg.maxWait)
	canonKind := kinds[wk.Kind]
	if canonKind == "" {
		canonKind = canonicalSessionKind(wk.Kind)
	}
	localPane, machine := split(wk.PaneID)
	var idleSince time.Time
	var sawWorking, sawBlocked bool

	resolveAgyPath := func() string {
		if machine != "" || canonKind != "agy" {
			return ""
		}
		brain := filepath.Join(s.agyCLIHome(), "brain")
		if wk.Session != "" {
			if p := s.agyTranscriptByID(brain, wk.Session); p != "" {
				return p
			}
		}
		if p := claimedTranscriptForPane(localPane); p != "" {
			if wk.Session == "" {
				wk.Session = agySessionIDFromPath(p)
			}
			return p
		}
		if p, _ := s.findTranscript("agy", "", "", localPane, wk.Cwd); p != "" {
			if wk.Session == "" {
				wk.Session = agySessionIDFromPath(p)
			}
			return p
		}
		return ""
	}

	for {
		if ctx.Err() != nil {
			return true, sawBlocked
		}
		alive, working, blocked, known := s.probePaneStopState(ctx, wk.PaneID)
		if known && !alive {
			return false, sawBlocked
		}
		if blocked {
			sawBlocked = true
			return true, true
		}
		agySettled, agyPending := false, false
		if canonKind == "agy" && machine == "" {
			if p := resolveAgyPath(); p != "" {
				agySettled, agyPending = agyPostReportReplyState(p, wk.ReportAt)
			}
		}
		if agySettled {
			return false, false
		}
		if known && !working {
			if !agyPending {
				if sawWorking || time.Since(wk.ReportAt) >= cfg.idleSettle {
					return false, false
				}
			}
			if idleSince.IsZero() {
				idleSince = time.Now()
			} else if time.Since(idleSince) >= cfg.idleSettle {
				return false, false
			}
		} else {
			if working {
				sawWorking = true
			}
			idleSince = time.Time{}
			if !known && !agyPending {
				return true, sawBlocked
			}
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return true, sawBlocked || sawWorking
		}
		wait := cfg.poll
		if wait <= 0 {
			wait = 10 * time.Millisecond
		}
		if rem < wait {
			wait = rem
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return true, sawBlocked
		case <-timer.C:
		}
	}
}

// stopWorkerGuard is an optional atomic precondition evaluated under sp.mu
// immediately before a stop is applied. It lets a caller that decided to stop a
// worker outside the lock (e.g. superseded-error cleanup) re-check the worker's
// identity and state so a concurrent revive, replacement, or state change does
// not get killed by a stale decision (TOCTOU).
type stopWorkerGuard func(wk *Worker) bool

func (s *Server) stopWorker(ctx context.Context, workerName string, force bool) (int, map[string]any) {
	return s.stopWorkerGuarded(ctx, workerName, force, nil)
}

func (s *Server) stopWorkerGuarded(ctx context.Context, workerName string, force bool, guard stopWorkerGuard) (code int, result map[string]any) {
	if ctx == nil {
		ctx = context.Background()
	}
	sp := s.sup
	cfg := stopTimingsFor(sp)
	// Bound the whole attempt, including graceful drain and historical
	// workspace cleanup, since concurrent Stop and startup can wait on it.
	ctx, cancel := context.WithTimeout(ctx, max(cfg.maxWait, 0)+60*time.Second)
	defer cancel()
	now := time.Now()
	sp.mu.Lock()
	wk := sp.st.Workers[workerName]
	if wk == nil {
		sp.mu.Unlock()
		return 404, map[string]any{"error": "unknown worker"}
	}
	if guard != nil && !guard(wk) {
		sp.mu.Unlock()
		return 409, map[string]any{"error": "worker state changed before stop", "skipped": true}
	}
	if existing := sp.workerStopLocked(wk); existing != nil {
		sp.mu.Unlock()
		return existing.wait(ctx, force)
	}
	stop := sp.beginWorkerStopLocked(wk, now)
	if stop == nil {
		sp.mu.Unlock()
		return http.StatusConflict, map[string]any{"error": "worker close already in progress or state changed"}
	}
	wkCopy := stop.before
	ref := stop.ref
	prevStopped, prevEnded, prevStatus := wkCopy.Stopped, wkCopy.Ended, wkCopy.Status
	subs := sp.workerSubscribersLocked(wk.Name)
	shouldDrain := !force &&
		wkCopy.PaneID != "" &&
		!prevStopped &&
		!prevEnded &&
		prevStatus != "failed" &&
		prevStatus != "gone" &&
		!wkCopy.ReportAt.IsZero() &&
		now.Sub(wkCopy.ReportAt) <= cfg.freshWindow &&
		now.Sub(wkCopy.ReportAt) >= -5*time.Second &&
		!hasTriggerForWorkerAfterLocked(sp.st.Triggers, wk.Name, wkCopy.ReportAt)
	// Fence asynchronous results immediately. Retain runtime state and queued
	// work until the operation knows whether the active workspace closed.
	var drainCtx context.Context
	if shouldDrain {
		drainCtx, stop.cancelDrain = context.WithCancel(ctx)
	}
	sp.mu.Unlock()
	defer func() {
		if stop.cancelDrain != nil {
			stop.cancelDrain()
		}
		sp.mu.Lock()
		if sp.workerStops[workerName] == stop {
			// An early exit may have discarded a stale close result after a
			// rebind. Release the same generation's provisional stop flags.
			if rebound := sp.st.Workers[workerName]; rebound != nil && rebound.generation == ref.generation &&
				rebound.stopEpoch == ref.stopEpoch && rebound.Status == workerStatusGone &&
				rebound.Stopped && code == http.StatusOK && result["superseded"] == true {
				sp.rollbackWorkerStopLocked(rebound, stop, "", "", nil, time.Time{})
				sp.changedLocked()
			}
		}
		sp.finishWorkerStopAttemptLocked(stop, code, result)
		sp.mu.Unlock()
	}()

	if wkCopy.Session == "" && wkCopy.PaneID != "" && !prevStopped {
		// herdr does not always know (Antigravity, or Codex without hook): ask the pane's machine.
		local, m := split(wkCopy.PaneID)
		sess := s.titlesFor(m, ctx)[local].Session
		txKind := s.resolveTranscriptKind(wkCopy.Kind)
		if sess == "" && m == "" && txKind == "claude" {
			if p, _ := s.findTranscript("claude", "", "", local, wkCopy.Cwd); p != "" {
				sess = claudeSessionID(p)
			}
		} else if sess == "" && m == "" && txKind == "codex" {
			if p, _ := s.findTranscript("codex", "", "", local, wkCopy.Cwd); p != "" {
				sess = codexSessionID(p)
			}
		} else if sess == "" && m == "" && txKind == "agy" {
			if p, _ := s.findTranscript("agy", "", "", local, wkCopy.Cwd); p != "" {
				sess = agySessionIDFromPath(p)
			}
		} else if sess == "" && m == "" && wkCopy.Kind != "" {
			if meta, ok := readACPPaneMeta(s.bridgeTranscriptDir(canonicalSessionKind(wkCopy.Kind)), local); ok && meta.SessionID != "" {
				sess = meta.SessionID
			}
		}
		wkCopy.Session = sess
	}
	needInterrupt := wkCopy.PaneID != "" && !prevEnded && prevStatus != "failed" && prevStatus != "gone" && prevStatus != "error"
	if drainCtx != nil && needInterrupt {
		needInterrupt = s.waitForPostReportDrain(drainCtx, &wkCopy, cfg)
	}
	// Re-check worker generation under sp.mu BEFORE any destructive RPC so a
	// fast stop -> same-name respawn never has its new generation interrupted or killed.
	if !sp.workerRefCurrent(ref) {
		return 200, map[string]any{"ok": true, "superseded": true}
	}
	stopCtx := ctx
	var stopCancel context.CancelFunc
	if stopCtx.Err() != nil {
		stopCtx, stopCancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
	}
	if needInterrupt && s.herdr != nil {
		// Esc stops the turn it is on, the way you would before closing it:
		// Codex's turn lives in a shared daemon and would carry on without
		// its window.
		s.herdr.Call(stopCtx, "pane.send_keys", map[string]any{"pane_id": wkCopy.PaneID, "keys": []string{"esc"}}, nil)
		if cfg.escSettle > 0 {
			time.Sleep(cfg.escSettle)
		}
		if !sp.workerRefCurrent(ref) {
			return 200, map[string]any{"ok": true, "superseded": true}
		}
	}
	if kinds[wkCopy.Kind] == "codex" && wkCopy.Session != "" {
		// Its turn runs in Codex's shared daemon and outlives the terminal.
		if err := s.stopCodexTurn(stopCtx, wkCopy.Machine, wkCopy.Session); err != nil {
			log.Printf("stop %s: interrupt its codex turn: %v", wkCopy.Name, err)
		}
	}
	activeWorkspace := wkCopy.WorkspaceID
	closeWS := appendUniqueWorkspace(wkCopy.WorkspaceHistory, activeWorkspace)
	knownWS := make(map[string]bool, len(closeWS))
	for _, wsID := range closeWS {
		knownWS[wsID] = true
	}
	closedPanes := appendUniqueWorkspace(nil, wkCopy.PaneID)
	wsToPane := map[string]string{}
	if activeWorkspace != "" && wkCopy.PaneID != "" {
		wsToPane[activeWorkspace] = wkCopy.PaneID
	}
	if s.herdr != nil {
		wsOwner := map[string]string{}
		if agents, _, err := s.herdr.AgentsWithStatus(stopCtx); err == nil {
			for _, a := range agents {
				if a.WorkspaceID != "" && a.Name != nil && *a.Name != "" {
					wsOwner[a.WorkspaceID] = *a.Name
				}
				// Only match targets captured in this generation's PaneID or
				// WorkspaceHistory/WorkspaceID — never pull in an unknown
				// workspace solely by Name, which could belong to a newer
				// same-name generation spawned after this stop started.
				if (wkCopy.PaneID != "" && a.PaneID == wkCopy.PaneID) || (a.WorkspaceID != "" && knownWS[a.WorkspaceID]) {
					if a.PaneID == wkCopy.PaneID && a.WorkspaceID != "" {
						activeWorkspace = a.WorkspaceID
					}
					closeWS = appendUniqueWorkspace(closeWS, a.WorkspaceID)
					if a.WorkspaceID != "" {
						knownWS[a.WorkspaceID] = true
					}
					closedPanes = appendUniqueWorkspace(closedPanes, a.PaneID)
					if a.WorkspaceID != "" && a.PaneID != "" && wsToPane[a.WorkspaceID] == "" {
						wsToPane[a.WorkspaceID] = a.PaneID
					}
				}
			}
		}
		for _, cand := range parseNameTakenCandidates(wkCopy.Note, wkCopy.Machine) {
			if cand.WorkspaceID == "" {
				continue
			}
			if owner := wsOwner[cand.WorkspaceID]; owner != "" && owner != wkCopy.Name {
				continue
			}
			closeWS = appendUniqueWorkspace(closeWS, cand.WorkspaceID)
			closedPanes = appendUniqueWorkspace(closedPanes, cand.PaneID)
			if cand.PaneID != "" && wsToPane[cand.WorkspaceID] == "" {
				wsToPane[cand.WorkspaceID] = cand.PaneID
			}
		}
		if (len(closeWS) == 0 || prevStatus == "starting" || wkCopy.WorkspaceID == "") && !isHubSystemName(wkCopy.Name) {
			if !sp.workerRefCurrent(ref) {
				return 200, map[string]any{"ok": true, "superseded": true}
			}
			wkMachine := workerMachineID(&wkCopy)
			if wss, err := s.herdr.Workspaces(stopCtx); err == nil {
				otherActiveWS := map[string]bool{}
				otherActivePane := map[string]bool{}
				sp.mu.Lock()
				if sp.workerForRefLocked(ref) == nil {
					sp.mu.Unlock()
					return 200, map[string]any{"ok": true, "superseded": true}
				}
				for _, ow := range sp.st.Workers {
					if ow == nil || ow.Name == wkCopy.Name || ow.Ended || ow.Stopped {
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

				var machinePanes []Pane
				if ps, perr := s.herdr.PanesOnMachine(stopCtx, wkMachine); perr == nil {
					machinePanes = ps
				}
				for _, ws := range wss {
					if ws.ID == "" || ws.Label != wkCopy.Name || machineOf(ws.ID) != wkMachine {
						continue
					}
					if otherActiveWS[ws.ID] {
						continue
					}
					if owner := wsOwner[ws.ID]; owner != "" && owner != wkCopy.Name {
						continue
					}
					ownedByOtherPane := false
					var wsPanes []string
					for _, p := range machinePanes {
						if p.WorkspaceID != ws.ID {
							continue
						}
						if otherActivePane[p.ID] {
							ownedByOtherPane = true
							break
						}
						wsPanes = append(wsPanes, p.ID)
					}
					if ownedByOtherPane {
						continue
					}
					closeWS = appendUniqueWorkspace(closeWS, ws.ID)
					for _, pid := range wsPanes {
						if pid == wkCopy.PaneID {
							activeWorkspace = ws.ID
						}
						closedPanes = appendUniqueWorkspace(closedPanes, pid)
						if wsToPane[ws.ID] == "" {
							wsToPane[ws.ID] = pid
						}
					}
				}
			}
		}
	}
	var failedCloseWS []string
	var failedCloseErrs []string
	var firstCloseErr error
	var closedWS []string
	if s.herdr != nil {
		for _, wsID := range closeWS {
			if !sp.workerRefCurrent(ref) {
				return 200, map[string]any{"ok": true, "superseded": true}
			}
			if err := s.herdr.Call(stopCtx, "workspace.close", map[string]any{"workspace_id": wsID}, nil); err != nil && !isHerdrNotFoundErr(err) {
				log.Printf("stop %s: workspace.close %s: %v", wkCopy.Name, wsID, err)
				failedCloseWS = append(failedCloseWS, wsID)
				failedCloseErrs = append(failedCloseErrs, fmt.Sprintf("%s: %v", wsID, err))
				if firstCloseErr == nil {
					firstCloseErr = err
				}
			} else {
				closedWS = append(closedWS, wsID)
			}
		}
	}
	closeAt := time.Now()
	sp.mu.Lock()
	cur := sp.workerForRefLocked(ref)
	if cur == nil {
		sp.mu.Unlock()
		return 200, map[string]any{"ok": true, "superseded": true}
	}
	if len(failedCloseWS) > 0 {
		code = http.StatusBadGateway
		var he *HerdrError
		if errors.As(firstCloseErr, &he) {
			code = http.StatusConflict
		}
		result = map[string]any{
			"error":             fmt.Sprintf("close workspace failed (%s)", strings.Join(failedCloseErrs, "; ")),
			"failed_workspaces": failedCloseWS,
		}
		activeClosed := activeWorkspace != "" && slices.Contains(closedWS, activeWorkspace)
		if !activeClosed {
			paneID, workspaceID := cur.PaneID, cur.WorkspaceID
			if workspaceID == "" {
				for _, wsID := range failedCloseWS {
					if paneID != "" && paneID == wsToPane[wsID] {
						workspaceID = wsID
						break
					}
				}
				if paneID == "" {
					workspaceID = failedCloseWS[0]
					paneID = wsToPane[workspaceID]
				}
			}
			sp.rollbackWorkerStopLocked(cur, stop, paneID, workspaceID, failedCloseWS, closeAt)
			delete(sp.workerStops, workerName)
			sp.changedLocked()
			sp.mu.Unlock()
			return code, result
		}
		// The active pane has already closed. Keep only the outstanding
		// workspace IDs so a later stop can retry cleanup.
	}
	if len(failedCloseWS) == 0 {
		for _, pid := range closedPanes {
			sp.recordRecentlyClosedPaneLocked(pid, closeAt)
		}
	} else {
		for _, wsID := range closedWS {
			sp.recordRecentlyClosedPaneLocked(wsToPane[wsID], closeAt)
		}
	}
	if !sp.completeWorkerStopLocked(stop, wkCopy.Session, failedCloseWS, closeAt) {
		sp.mu.Unlock()
		return 200, map[string]any{"ok": true, "superseded": true}
	}
	archiveReason := "stopped"
	if isWorkerAborted(cur) {
		archiveReason = "aborted"
	}
	if !(prevStopped && prevEnded && prevStatus == "gone") {
		sp.addEntryLocked("event", cur.Thread, cur.Name+" 已停止", cur.Name, "info")
	} else {
		sp.changedLocked()
	}
	delete(sp.workerStops, workerName)
	sp.mu.Unlock()
	if s.herdr != nil {
		s.herdr.forgetWorkerName(wkCopy.Name, wkCopy.PaneID)
	}
	if wkCopy.Session != "" && !prevStopped {
		sp.archiveWorkerSession(&wkCopy, subs, archiveReason, closeAt)
	}
	if len(failedCloseWS) > 0 {
		return code, result
	}
	return 200, map[string]any{"ok": true}
}

func (sp *Super) clearStoppedWorkerQueueLocked(name string, now time.Time) {
	for _, th := range sp.st.Threads {
		if th != nil {
			th.Subscribers = remove(th.Subscribers, name)
		}
	}
	for _, t := range sp.st.Triggers {
		if t != nil && t.Status == "queued" && contains(t.Targets, name) && !sp.isQuarantinedTriggerLocked(t) {
			sp.discardWorkerTriggerTargetLocked(t, name, timerRunStatusSkipped, "目标任务已停止："+name, now)
		}
	}
}

func (sp *Super) discardWorkerTriggerTargetLocked(t *Trigger, target, status, reason string, now time.Time) {
	t.Targets = remove(t.Targets, target)
	if len(t.Targets) == 0 {
		sp.ignoreWorkerTriggerLocked(t, status, reason, now)
	} else {
		sp.changedLocked()
	}
}

// supersededErrorStopGuard builds the atomic precondition used right before
// stopping an error worker captured in an earlier superseded-cleanup snapshot.
// It runs under sp.mu and rejects a worker that was revived (Ended/Stopped
// cleared, status changed), replaced or rebound, moved to
// another topic, or whose fresh relay worker has itself gone away.
func supersededErrorStopGuard(sp *Super, target, replacement workerRef, topicKey string) stopWorkerGuard {
	return func(wk *Worker) bool {
		if sp.workerForRefLocked(target) != wk {
			return false
		}
		if wk.Ended || wk.Stopped || wk.Status != "error" {
			return false
		}
		if normalizeTopicKey(wk.Topic) != topicKey {
			return false
		}
		return sp.activeWorkerForRefLocked(replacement) != nil
	}
}

// cleanupSupersededErrorWorkers deterministically stops lingering terminal
// "error" workers on the same normalized topic when the router spawns a fresh
// relay worker to carry on that topic, preventing stale error panes from
// hanging around if the router omitted an explicit `collie stop`.
func (s *Server) cleanupSupersededErrorWorkers(ctx context.Context, replacement workerRef) []string {
	if s == nil || s.sup == nil {
		return nil
	}
	sp := s.sup
	sp.mu.Lock()
	cur := sp.activeWorkerForRefLocked(replacement)
	if cur == nil {
		sp.mu.Unlock()
		return nil
	}
	if cur.CreatedBy != "" && !isRouterCreatedBy(cur.CreatedBy) {
		sp.mu.Unlock()
		return nil
	}
	topicKey := normalizeTopicKey(cur.Topic)
	if topicKey == "" {
		sp.mu.Unlock()
		return nil
	}
	newName := cur.Name
	newCreated := cur.CreatedAt
	newPane := cur.PaneID
	newWS := cur.WorkspaceID
	var targets []workerRef
	for _, w := range sp.st.Workers {
		if w == nil || w == cur || w.Name == newName || w.Name == routerName {
			continue
		}
		if w.Ended || w.Stopped || w.Status != "error" {
			continue
		}
		if normalizeTopicKey(w.Topic) != topicKey {
			continue
		}
		if !newCreated.IsZero() && !w.CreatedAt.IsZero() && w.CreatedAt.After(newCreated) {
			continue
		}
		if (newPane != "" && w.PaneID != "" && w.PaneID == newPane) ||
			(newWS != "" && w.WorkspaceID != "" && w.WorkspaceID == newWS) {
			continue
		}
		targets = append(targets, sp.workerRefLocked(w))
	}
	sp.mu.Unlock()
	if len(targets) == 0 {
		return nil
	}
	slices.SortFunc(targets, func(a, b workerRef) int { return strings.Compare(a.name, b.name) })
	var stopped []string
	for _, tgt := range targets {
		// Re-check the snapshot atomically under sp.mu right before stopping: if
		// the worker was revived, replaced, or the fresh relay worker went away
		// while we were scanning, leave it alone instead of killing live work.
		guard := supersededErrorStopGuard(sp, tgt, replacement, topicKey)
		stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		code, res := s.stopWorkerGuarded(stopCtx, tgt.name, true, guard)
		cancel()
		if code == 200 {
			stopped = append(stopped, tgt.name)
			log.Printf("spawn %s: auto-stopped superseded same-topic error worker %s (topic=%q)", newName, tgt.name, topicKey)
			continue
		}
		if skipped, _ := res["skipped"].(bool); skipped {
			log.Printf("spawn %s: skipped superseded error worker %s (state changed since snapshot)", newName, tgt.name)
			continue
		}
		log.Printf("spawn %s: auto-stop superseded error worker %s failed (status=%d): %v", newName, tgt.name, code, res["error"])
	}
	return stopped
}
