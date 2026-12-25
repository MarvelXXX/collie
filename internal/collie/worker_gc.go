package collie

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	defaultWorkerGCInterval         = 2 * time.Minute
	defaultWorkerGCGracePeriod      = 2 * time.Minute
	defaultWorkerGCActivityCooldown = 2 * time.Minute
	defaultWorkerGCFaultIdle        = 30 * time.Minute
	defaultWorkerGCIdle             = 120 * time.Minute
	// Relaxed anti-thrash backstop; mem_guard.go physical RAM watermarks
	// (Warning: 2m, Critical: 30s) serve as the primary memory controller.
	defaultWorkerGCCapIdle           = 45 * time.Minute
	defaultWorkerGCMaxLivePerMachine = 12
	defaultWorkerGCFailBackoff       = 10 * time.Minute
	defaultWorkerGCRecentCloseWindow = 15 * time.Second
	// defaultWorkerOneShotWaitingGC is the age after which a oneshot that has
	// already submitted a successful (non-BLOCKED) report but remains stuck in
	// `waiting` is eligible for the periodic GC safety net. The oneshot retire
	// path normally hibernates within seconds; this only catches stranded
	// workers (e.g. an unrecognized resident helper) and still passes the live
	// status, footer/process-tree quiet and transcript gates before closing.
	defaultWorkerOneShotWaitingGC = 15 * time.Minute
	workerGCMaxPerCycle           = 2
	workerGCCloseTimeout          = 30 * time.Second
	// Ambiguous workspace.close recovery. When HibernationClosePending is
	// persisted and the pane is still alive (crash before the RPC, or a
	// transport error with unknown outcome), reconcile retries the idempotent
	// close for a bounded window and then rolls hibernation back so the
	// prompt/topic fences cannot wedge the worker forever, including across
	// hub restarts.
	defaultClosePendingRetryInterval = 2 * time.Second
	defaultClosePendingRecoverWindow = 30 * time.Second
)

// gcRuleOneShotWaiting marks GC candidates reclaimed through the
// reported-done oneshot-waiting safety net rather than the idle/LRU tiers.
const gcRuleOneShotWaiting = "oneshot-waiting"

// workerGCState holds in-memory scheduling and anti-thrash guards for lossless
// managed-worker hibernation GC. All fields are protected by Super.mu.
type workerGCState struct {
	startedAt, lastSweep time.Time
	running              bool
	closing              map[string]*Worker   // worker name -> worker generation being closed
	closingPane          map[string]*Worker   // paneID -> worker generation being closed
	closingPending       map[string]*Worker   // paneID -> worker with ambiguous workspace.close outcome
	closeRecoverSince    map[string]time.Time // worker name -> first live observation of that ambiguity
	closeRetryAt         map[string]time.Time // worker name -> earliest next close retry
	pendingTermText      map[string]bool      // paneID -> non-whitespace terminal text awaiting submit key
	prompting            map[string]int       // paneID -> in-flight interactive input count
	closingRPC           map[string]bool      // paneID -> irreversible Phase 2 workspace.close in flight
	activity             map[string]time.Time // worker name -> last interaction
	backoff              map[string]time.Time // worker name -> retry-after
	recentlyClosed       map[string]time.Time // paneID -> closedAt

	// Test overrides (0 = default, <0 = 0).
	interval, gracePeriod, activityCooldown, recentCloseTTL, closeRetryInterval, closeRecoverWindow time.Duration
}

type gcReconcile struct {
	ref   workerRef
	alive bool
}

type workerGCCandidate struct {
	workerRef
	kind, liveSession, rule, reason string
	fault, emergency                bool
	idleLimit                       time.Duration
	lastAct                         time.Time
	reportAt                        time.Time
}

type workerGCOpts struct {
	emergency     bool
	uncapped      bool
	filterMachine bool
	machine       string
	idleLimit     time.Duration
	reason        string
}

var gcActiveFooterRe = regexp.MustCompile(
	`(?i)(\b[1-9]\d*\s+(background\s+(task|shell|job|agent|subagent|timer)s?\b|task\(s\)|timer\(s\)|(tasks?|jobs?|shells?|agents?|subagents?|timers?|monitors?)\s+running\b|running\b|active\s+timers?\b)` +
		`|\besc\s+to\s+(interrupt|cancel)\b|\bbackground\s+(task|shell|job|timer)s?\s+running\b|\btimer\s+(running|active|pending)\b|\bwaiting\s+for\s+(timer|background|subagent))`,
)

func gcDur(v, def time.Duration) time.Duration {
	if v < 0 {
		return 0
	}
	if v > 0 {
		return v
	}
	return def
}

func gcInt(v, def int) int {
	if v < 0 {
		return 0
	}
	if v > 0 {
		return v
	}
	return def
}

// normalizeWorkerCreatedBy canonicalizes Router/Collie creator aliases
// ("collie", "router", case/whitespace variants) to routerName ("collie"),
// while preserving distinct non-router values ("you", "adopted", "cli", "") so
// manual, adopted, and legacy workers remain exempt from managed-worker GC.
func normalizeWorkerCreatedBy(by string) string {
	trimmed := strings.TrimSpace(by)
	if trimmed == "" {
		return ""
	}
	switch strings.ToLower(trimmed) {
	case routerName, "router":
		return routerName
	default:
		return trimmed
	}
}

func isRouterCreatedBy(by string) bool {
	return normalizeWorkerCreatedBy(by) == routerName
}

// isManagedWorker reports whether w was spawned by Collie/Router and is eligible
// for lossless hibernation GC. Manual, adopted, system, legacy, and Keep workers are exempt.
func isManagedWorker(w *Worker) bool {
	return w != nil && !isHubSystemName(w.Name) && !w.Keep && isRouterCreatedBy(w.CreatedBy)
}

func workerMachineID(w *Worker) string {
	if w == nil {
		return ""
	}
	if w.Machine != "" {
		return w.Machine
	}
	return machineOf(w.PaneID)
}

func isStartupEmptyShell(w *Worker) bool {
	return w != nil && !w.Stopped && strings.TrimSpace(w.Session) == "" && w.PaneID != "" && w.WorkspaceID != "" &&
		(w.StartupFailed || w.Status == "failed" || (!w.Ended && w.Status == "starting"))
}

func isHerdrNotFoundErr(err error) bool {
	var he *HerdrError
	return errors.As(err, &he) && strings.Contains(strings.ToLower(he.Code), "not_found")
}

func screenHasActiveWork(screen string) bool {
	if hasBackground(screen) || screenAsks(screen) {
		return true
	}
	lines := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	for i, seen := len(lines)-1, 0; i >= 0 && seen < 5; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			seen++
			if gcActiveFooterRe.MatchString(l) {
				return true
			}
		}
	}
	return false
}

func (sp *Super) recordWorkerActivityLocked(name string, now time.Time) {
	if name == "" {
		return
	}
	if sp.gc.activity == nil {
		sp.gc.activity = map[string]time.Time{}
	}
	sp.gc.activity[name] = now
}

func (sp *Super) touchPaneActivity(paneOrName string) {
	if sp == nil || paneOrName == "" {
		return
	}
	now := time.Now()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w := sp.st.Workers[paneOrName]; w != nil && !w.Ended {
		sp.recordWorkerActivityLocked(w.Name, now)
		sp.setWorkerIdleSinceLocked(w, nil)
		return
	}
	for _, w := range sp.st.Workers {
		if w != nil && !w.Ended && w.PaneID == paneOrName {
			sp.recordWorkerActivityLocked(w.Name, now)
			sp.setWorkerIdleSinceLocked(w, nil)
			return
		}
	}
}

func (sp *Super) isWorkerGCClosingLocked(w *Worker) bool {
	return w != nil && w.Name != "" && sp.gc.closing[w.Name] == w
}

// paneInputBinding pins the resolved delivery target (machine, paneID, worker)
// before reservation, RPC delivery, and post-delivery activity/veto updates.
type paneInputBinding struct {
	target     string
	machine    string
	paneID     string
	coordKey   string
	ref        workerRef
	fromCached bool
}

var (
	errWorkerWorkspaceClosing = errors.New("worker workspace is closing")
	errAmbiguousPaneTarget    = errors.New("ambiguous agent target")
	errTargetBindingChanged   = errors.New("agent target binding changed")
)

func (sp *Super) workerForPaneInputBindingLocked(b paneInputBinding) *Worker {
	if sp == nil || sp.st == nil {
		return nil
	}
	if b.ref.name != "" && b.ref.generation != 0 {
		w := sp.workerForGenerationLocked(b.ref)
		if w == nil || w.Ended || w.Stopped || w.stopEpoch != b.ref.stopEpoch {
			return nil
		}
		if w.PaneID != b.ref.paneID || w.WorkspaceID != b.ref.workspaceID || w.Machine != b.ref.machine {
			return nil
		}
		// Permit legal empty -> non-empty first session fill and its symmetric
		// non-empty -> empty provisional Phase 1 rollback on the exact same
		// worker generation, pane, workspace, machine, and stop epoch; still
		// reject any distinct non-empty session swap (A -> B).
		if b.ref.session != "" && w.Session != "" && w.Session != b.ref.session {
			return nil
		}
		return w
	}
	if b.paneID == "" {
		return nil
	}
	var found *Worker
	for _, w := range sp.st.Workers {
		if w != nil && !w.Ended && !w.Stopped && w.PaneID == b.paneID {
			if found != nil && found != w {
				return nil
			}
			found = w
		}
	}
	return found
}

func (sp *Super) activeWorkerForPaneUniqueLocked(paneID string) (*Worker, bool) {
	if sp == nil || sp.st == nil || paneID == "" {
		return nil, true
	}
	var found *Worker
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.PaneID != paneID {
			continue
		}
		if found != nil && found != w {
			return nil, false
		}
		found = w
	}
	return found, true
}

func (sp *Super) isPaneCloseBlockedLocked(w *Worker, paneID string) bool {
	if paneID != "" {
		if sp.gc.closingRPC[paneID] {
			return true
		}
		if pending := sp.gc.closingPending[paneID]; pending != nil && sp.ownsWorkerLocked(pending) && pending.Hibernating && !pending.Ended && !pending.Stopped {
			return true
		}
	}
	if w != nil && w.Hibernating && !w.Ended && !w.Stopped {
		// In this process, Phase 1 hibernation is rollbackable only while the
		// active shutdown owner holds gc.closing[w.Name] and has not entered
		// Phase 2. Any other Hibernating=true row (e.g. after Hub restart or
		// ambiguous close error) may already have an in-flight workspace.close.
		if sp.gc.closing[w.Name] != w {
			return true
		}
		if w.PaneID != "" && sp.gc.closingRPC[w.PaneID] {
			return true
		}
		if w.PaneID != "" {
			if pending := sp.gc.closingPending[w.PaneID]; pending != nil && sp.ownsWorkerLocked(pending) && pending.Hibernating && !pending.Ended && !pending.Stopped {
				return true
			}
		}
	}
	return false
}

func (sp *Super) markClosePending(ref workerRef, paneID string) {
	if sp == nil || paneID == "" {
		return
	}
	sp.mu.Lock()
	if w := sp.workerForRefLocked(ref); w != nil && w.Hibernating && !w.Ended && !w.Stopped {
		if sp.gc.closingPending == nil {
			sp.gc.closingPending = map[string]*Worker{}
		}
		sp.gc.closingPending[paneID] = w
	}
	sp.mu.Unlock()
}

func livePaneUnnamed(agents []Agent, canonPane string) bool {
	found := false
	for _, a := range agents {
		if a.PaneID == "" {
			continue
		}
		ca, _, ok := canonicalPaneTarget(a.PaneID)
		if !ok || ca != canonPane {
			continue
		}
		if strings.TrimSpace(deref(a.Name)) != "" {
			return false
		}
		found = true
	}
	return found
}

// resolvePaneInputBinding resolves target once into a pinned (machine, paneID,
// worker) binding before reserving close exclusion or issuing Herdr RPCs.
func (s *Server) resolvePaneInputBinding(ctx context.Context, target string) (paneInputBinding, error) {
	if target == "" {
		return paneInputBinding{}, &HerdrError{Code: "agent_not_found", Message: "empty target"}
	}
	b := paneInputBinding{target: target}
	if strings.Contains(target, ":") {
		canonPane, mac, ok := canonicalPaneTarget(target)
		if !ok {
			return paneInputBinding{}, &HerdrError{Code: "invalid_target", Message: "invalid pane target"}
		}
		b.paneID = canonPane
		b.machine = mac
	} else {
		var workerPane string
		if s.sup != nil {
			s.sup.mu.Lock()
			if s.sup.st != nil {
				if w := s.sup.st.Workers[target]; w != nil && !w.Ended && !w.Stopped && w.PaneID != "" {
					workerPane = w.PaneID
					if m := workerMachineID(w); m != "" && machineOf(workerPane) == "" {
						workerPane = join(workerPane, m)
					}
				}
			}
			s.sup.mu.Unlock()
		}
		cachedPane := s.herdr.cachedPaneOfName(target)
		if workerPane != "" && cachedPane != "" {
			cw, _, okW := canonicalPaneTarget(workerPane)
			cc, _, okC := canonicalPaneTarget(cachedPane)
			if !okW || !okC || cw != cc {
				return paneInputBinding{}, errAmbiguousPaneTarget
			}
		}
		resolved, agents, err := s.herdr.resolveUniquePaneByName(ctx, target)
		if err != nil {
			var he *HerdrError
			if errors.As(err, &he) && he.Code == "agent_not_found" {
				// No live agent currently claims target. Fall back to the local
				// binding hint only when live agent.list still reports that exact
				// pane with an omitted/empty name (legacy node). Never misdeliver
				// to a vanished pane or one claimed by another named live agent.
				hint := firstNonEmpty(cachedPane, workerPane)
				if hint != "" {
					if ch, mac, ok := canonicalPaneTarget(hint); ok && livePaneUnnamed(agents, ch) {
						b.paneID = ch
						b.machine = mac
						// resolveUniquePaneByName refreshed h.names and dropped
						// any unadvertised alias; keep fromCached false so
						// beginPaneInput doesn't self-reject the hint it just used.
						b.fromCached = false
						b.coordKey = b.paneID
						goto bindWorker
					}
				}
			}
			return paneInputBinding{}, err
		}
		canonResolved, mac, ok := canonicalPaneTarget(resolved)
		if !ok {
			return paneInputBinding{}, &HerdrError{Code: "invalid_target", Message: "invalid pane target"}
		}
		if workerPane != "" {
			if cw, _, ok := canonicalPaneTarget(workerPane); !ok || cw != canonResolved {
				return paneInputBinding{}, errTargetBindingChanged
			}
		}
		// The name index (h.names) is a stale-by-nature cache refreshed by the
		// live agent.list above: an agent that restarted/moved onto a new pane
		// can still be cached under its old pane ID. The fresh resolution is
		// authoritative; comparing it to the pre-lookup cache here falsely
		// rejects valid prompts. beginPaneInput re-checks the cache after the
		// close exclusion is reserved, which covers a change during lookup.
		b.paneID = canonResolved
		b.machine = mac
		b.fromCached = cachedPane != ""
	}
	b.coordKey = b.paneID
bindWorker:
	if s.sup != nil {
		s.sup.mu.Lock()
		w, unique := s.sup.activeWorkerForPaneUniqueLocked(b.paneID)
		if !unique {
			s.sup.mu.Unlock()
			return paneInputBinding{}, errAmbiguousPaneTarget
		}
		if w != nil {
			b.ref = s.sup.workerRefLocked(w)
		}
		s.sup.mu.Unlock()
	}
	return b, nil
}

// beginPaneInput resolves target, coordinates exclusion against irreversible or
// ambiguous workspace.close operations on the same pinned pane binding, and
// increments prompting[coordKey] until endPanePrompt is called.
func (s *Server) beginPaneInput(ctx context.Context, target string) (paneInputBinding, error) {
	b, err := s.resolvePaneInputBinding(ctx, target)
	if err != nil {
		return paneInputBinding{}, err
	}
	if s.sup == nil {
		return b, nil
	}
	s.sup.mu.Lock()
	w, unique := s.sup.activeWorkerForPaneUniqueLocked(b.paneID)
	if !unique {
		s.sup.mu.Unlock()
		return paneInputBinding{}, errAmbiguousPaneTarget
	}
	if w != nil {
		b.ref = s.sup.workerRefLocked(w)
	} else {
		b.ref = workerRef{}
	}
	if s.sup.isPaneCloseBlockedLocked(w, b.paneID) {
		s.sup.mu.Unlock()
		return paneInputBinding{}, errWorkerWorkspaceClosing
	}
	if s.sup.gc.prompting == nil {
		s.sup.gc.prompting = map[string]int{}
	}
	s.sup.gc.prompting[b.coordKey]++
	s.sup.mu.Unlock()
	if !strings.Contains(target, ":") && b.fromCached {
		if cur := s.herdr.cachedPaneOfName(target); cur != b.paneID {
			s.sup.endPanePrompt(b.coordKey)
			return paneInputBinding{}, errTargetBindingChanged
		}
	}
	return b, nil
}

// notePaneInputDelivered records confirmed interactive input against the pinned
// binding. When submitted is true (agent prompt, text with Enter/newline, or
// Enter completing buffered terminal text), report invalidation is flushed
// synchronously to SQLite before returning so crashes/reloads cannot replay
// the invalidated report.
func (sp *Super) notePaneInputDelivered(b paneInputBinding, submitted, hasText bool) error {
	if sp == nil || b.paneID == "" {
		return nil
	}
	now := time.Now()
	sp.mu.Lock()
	if b.coordKey != "" {
		if hasText && !submitted {
			if sp.gc.pendingTermText == nil {
				sp.gc.pendingTermText = map[string]bool{}
			}
			sp.gc.pendingTermText[b.coordKey] = true
		} else if submitted {
			delete(sp.gc.pendingTermText, b.coordKey)
		}
	}
	w := sp.workerForPaneInputBindingLocked(b)
	if w == nil || w.Ended || w.Stopped {
		sp.mu.Unlock()
		if submitted && b.ref.name != "" && b.ref.generation != 0 {
			return errTargetBindingChanged
		}
		return nil
	}
	sp.recordWorkerActivityLocked(w.Name, now)
	sp.setWorkerIdleSinceLocked(w, nil)
	if !submitted {
		pendingChanged := false
		if hasText && !w.PendingTermText {
			w.PendingTermText = true
			pendingChanged = true
			sp.changedLocked()
		}
		var wkSnap *Worker
		if sp.db != nil && pendingChanged {
			wkSnap = cloneWorker(w)
		}
		sp.mu.Unlock()
		if wkSnap != nil {
			if err := sp.flushWorkerInvalidation(wkSnap); err != nil {
				log.Printf("pane input: persist pending term text failed for %s: %v", wkSnap.Name, err)
			}
		}
		return nil
	}
	pendingCleared := false
	if w.PendingTermText {
		w.PendingTermText = false
		pendingCleared = true
	}
	before, retries, lastError, invBefore := w.Status, w.RetryCount, w.LastError, w.ReportInvalidatedAt
	changed := false
	if w.Hibernating {
		changed = sp.recordWorkerPromptDuringHibernationLocked(w, now) || !w.ReportInvalidatedAt.Equal(invBefore)
	} else {
		changed = sp.transitionWorkerPromptLocked(w, workerTransitionManualPrompt, now) &&
			(w.Status != before || w.RetryCount != retries || w.LastError != lastError || !w.ReportInvalidatedAt.Equal(invBefore))
	}
	changed = changed || pendingCleared
	if changed {
		sp.changedLocked()
	}
	invPersisted := !w.ReportAt.IsZero() && w.ReportInvalidatedAt.Equal(w.ReportAt)
	needFlush := sp.db != nil && (changed || (sp.dirty && invPersisted))
	var wkSnap *Worker
	if needFlush {
		wkSnap = cloneWorker(w)
	}
	sp.mu.Unlock()
	if needFlush {
		if err := sp.flushWorkerInvalidation(wkSnap); err != nil {
			log.Printf("pane input: persist report invalidation failed for %s: %v", wkSnap.Name, err)
			return err
		}
	}
	return nil
}

func (sp *Super) flushWorkerInvalidation(wkSnap *Worker) error {
	if sp == nil || sp.db == nil {
		return nil
	}
	if sp.flushMu.TryLock() {
		defer sp.flushMu.Unlock()
		return sp.flushLocked(false, nil, nil)
	}
	if sp.flushInSaveFn.Load() {
		// Re-entrant call while a test flushSaveFn hook holds flushMu after
		// committing Phase 1; persist the updated worker row directly without
		// deadlocking on flushMu, leaving sp.dirty true for the next flush.
		return saveWorkerRowDirect(sp.db, wkSnap)
	}
	return sp.flushErr()
}

func (sp *Super) hasPendingTermText(b paneInputBinding) bool {
	if sp == nil || b.coordKey == "" {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.gc.pendingTermText[b.coordKey] {
		return true
	}
	if w := sp.workerForPaneInputBindingLocked(b); w != nil && w.PendingTermText {
		return true
	}
	return false
}

func (sp *Super) clearPendingTermText(b paneInputBinding) {
	if sp == nil || b.coordKey == "" {
		return
	}
	sp.mu.Lock()
	delete(sp.gc.pendingTermText, b.coordKey)
	var wkSnap *Worker
	if w := sp.workerForPaneInputBindingLocked(b); w != nil && w.PendingTermText {
		w.PendingTermText = false
		sp.changedLocked()
		if sp.db != nil {
			wkSnap = cloneWorker(w)
		}
	}
	sp.mu.Unlock()
	if wkSnap != nil {
		if err := sp.flushWorkerInvalidation(wkSnap); err != nil {
			log.Printf("pane input: clear pending term text failed for %s: %v", wkSnap.Name, err)
		}
	}
}

func (sp *Super) endPanePrompt(coordKey string) {
	if sp == nil || coordKey == "" {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if n := sp.gc.prompting[coordKey]; n <= 1 {
		delete(sp.gc.prompting, coordKey)
	} else {
		sp.gc.prompting[coordKey] = n - 1
	}
}

func (sp *Super) enterIrreversibleCloseLocked(paneID string) bool {
	if sp == nil || paneID == "" {
		return true
	}
	if sp.gc.prompting[paneID] > 0 || sp.gc.closingRPC[paneID] || sp.gc.closingPending[paneID] != nil {
		return false
	}
	if sp.gc.closingRPC == nil {
		sp.gc.closingRPC = map[string]bool{}
	}
	sp.gc.closingRPC[paneID] = true
	return true
}

func (sp *Super) leaveIrreversibleClose(paneID string) {
	if sp == nil || paneID == "" {
		return
	}
	sp.mu.Lock()
	delete(sp.gc.closingRPC, paneID)
	sp.mu.Unlock()
}

func (sp *Super) recordRecentlyClosedPaneLocked(paneID string, now time.Time) {
	if paneID == "" {
		return
	}
	ttl := gcDur(sp.gc.recentCloseTTL, defaultWorkerGCRecentCloseWindow)
	if sp.gc.recentlyClosed == nil {
		sp.gc.recentlyClosed = map[string]time.Time{}
	}
	maps.DeleteFunc(sp.gc.recentlyClosed, func(_ string, at time.Time) bool { return now.Sub(at) > ttl })
	sp.gc.recentlyClosed[paneID] = now
}

func (sp *Super) isRecentlyClosedPaneLocked(paneID string, now time.Time) bool {
	at, ok := sp.gc.recentlyClosed[paneID]
	if !ok || paneID == "" {
		return false
	}
	if now.Sub(at) > gcDur(sp.gc.recentCloseTTL, defaultWorkerGCRecentCloseWindow) {
		delete(sp.gc.recentlyClosed, paneID)
		return false
	}
	return true
}

func (sp *Super) isPaneGCProtected(paneID string, now time.Time) bool {
	if sp == nil || paneID == "" {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, stop := range sp.workerStops {
		if stop.ref.paneID == paneID && sp.workerForRefLocked(stop.ref) != nil {
			return true
		}
	}
	return sp.gc.closingPane[paneID] != nil || sp.isRecentlyClosedPaneLocked(paneID, now)
}

func (sp *Super) workerSubscribersLocked(name string) []string {
	var subs []string
	for _, id := range slices.Sorted(maps.Keys(sp.st.Threads)) {
		if th := sp.st.Threads[id]; th != nil && slices.Contains(th.Subscribers, name) {
			subs = append(subs, id)
		}
	}
	return subs
}

func (sp *Super) workerTimingVetoedLocked(name string, now time.Time, emergency bool) bool {
	if until := sp.gc.backoff[name]; !until.IsZero() && now.Before(until) {
		return true
	}
	if !emergency {
		if cd := gcDur(sp.gc.activityCooldown, defaultWorkerGCActivityCooldown); cd > 0 && !sp.gc.activity[name].IsZero() && now.Sub(sp.gc.activity[name]) < cd {
			return true
		}
	}
	return false
}

func (sp *Super) queuedTriggerVetoSetLocked() map[string]bool {
	var vetoed map[string]bool
	add := func(name string) {
		if name == "" {
			return
		}
		if vetoed == nil {
			vetoed = map[string]bool{}
		}
		vetoed[name] = true
	}
	for _, t := range sp.st.Triggers {
		if t == nil || t.Status != "queued" {
			continue
		}
		if len(t.Targets) > 0 {
			for _, target := range t.Targets {
				add(target)
			}
			continue
		}
		if t.Source != "worker" && t.Source != "chat" {
			if th := sp.st.Threads[t.Thread]; th != nil {
				for _, sub := range th.Subscribers {
					if sub != t.From {
						add(sub)
					}
				}
			}
		}
	}
	return vetoed
}

func (sp *Super) workerHasQueuedTriggerLocked(name string) bool {
	if sp == nil || sp.st == nil || name == "" {
		return false
	}
	for _, t := range sp.st.Triggers {
		if t == nil || t.Status != "queued" {
			continue
		}
		if slices.Contains(t.Targets, name) {
			return true
		}
		if len(t.Targets) == 0 && t.Source != "worker" && t.Source != "chat" {
			if th := sp.st.Threads[t.Thread]; th != nil && slices.Contains(th.Subscribers, name) && t.From != name {
				return true
			}
		}
	}
	return false
}

func (sp *Super) workerVetoedWithOptsLocked(name string, now time.Time, emergency bool) bool {
	if sp.workerTimingVetoedLocked(name, now, emergency) {
		return true
	}
	return sp.workerHasQueuedTriggerLocked(name)
}

// oneShotWaitingReportCurrentLocked verifies that reportAt is still the
// worker's active non-BLOCKED completion report bound to its current session/
// pane/workspace with no subsequent turn, prompt, interaction, trigger, or
// confirmed post-report work.
func (sp *Super) oneShotWaitingReportCurrentLocked(w *Worker, reportAt time.Time, ignoreScreenWorked bool) bool {
	if sp == nil || w == nil || !workerReportMatchesBinding(w, reportAt) || isBlockedWorkerReport(w.LastReport) {
		return false
	}
	name := w.Name
	if sp.workerTurnAt[name].After(reportAt) ||
		sp.workerPromptAt[name].After(reportAt) ||
		sp.gc.activity[name].After(reportAt) ||
		hasTriggerForWorkerAfterLocked(sp.st.Triggers, name, reportAt) {
		return false
	}
	if sp.workerReportRetireVetoedLocked(w, reportAt, ignoreScreenWorked) {
		return false
	}
	return true
}

func (sp *Super) workerIdleLocked(w *Worker, now time.Time) (time.Duration, time.Time, bool) {
	lastAct := w.CreatedAt
	for _, ts := range []time.Time{w.ReportAt, sp.gc.activity[w.Name]} {
		if ts.After(lastAct) {
			lastAct = ts
		}
	}
	if w.IdleSince == nil {
		return 0, lastAct, false
	}
	if w.IdleSince.After(lastAct) {
		lastAct = *w.IdleSince
	}
	return max(0, now.Sub(lastAct)), lastAct, true
}

func (sp *Super) gcReadyLocked(now time.Time) (time.Duration, bool) {
	idleMin := gcInt(sp.st.Settings.WorkerIdleGCMinutes, int(defaultWorkerGCIdle/time.Minute))
	if idleMin <= 0 || sp.st.Settings.Paused || sp.handover != nil || sp.dream != nil || sp.isHubUpdatingLocked() {
		return 0, false
	}
	if grace := gcDur(sp.gc.gracePeriod, defaultWorkerGCGracePeriod); grace > 0 && !sp.gc.startedAt.IsZero() && now.Sub(sp.gc.startedAt) < grace {
		return 0, false
	}
	return time.Duration(idleMin) * time.Minute, true
}

func (sp *Super) memGuardWindowReadyLocked() bool {
	return !sp.st.Settings.Paused && sp.handover == nil && sp.dream == nil && !sp.isHubUpdatingLocked()
}

func (sp *Super) emergencyGCReadyLocked() bool {
	if sp.st.Settings.WorkerIdleGCMinutes < 0 {
		return false
	}
	return sp.memGuardWindowReadyLocked()
}

func cmpCandLRU(a, b workerGCCandidate) int {
	if !a.lastAct.Equal(b.lastAct) {
		return a.lastAct.Compare(b.lastAct)
	}
	if !a.createdAt.Equal(b.createdAt) {
		return a.createdAt.Compare(b.createdAt)
	}
	return strings.Compare(a.name, b.name)
}

func (sp *Super) selectWorkerGCCandidatesLocked(live map[string]liveAgent, answered map[string]bool, now time.Time) []workerGCCandidate {
	return sp.selectWorkerGCCandidatesWithOptsLocked(live, answered, now, workerGCOpts{})
}

func (sp *Super) selectWorkerGCCandidatesWithOptsLocked(live map[string]liveAgent, answered map[string]bool, now time.Time, opts workerGCOpts) []workerGCCandidate {
	var idleLimit time.Duration
	if opts.emergency {
		if !sp.emergencyGCReadyLocked() {
			return nil
		}
		idleLimit = opts.idleLimit
		if idleLimit <= 0 {
			idleLimit = 2 * time.Minute
		}
	} else {
		var ok bool
		idleLimit, ok = sp.gcReadyLocked(now)
		if !ok {
			return nil
		}
	}
	faultLimit := defaultWorkerGCFaultIdle
	maxLive := 0
	if !opts.emergency {
		maxLive = gcInt(sp.st.Settings.WorkerMaxLivePerMachine, defaultWorkerGCMaxLivePerMachine)
	}
	liveByM, pickedByM := map[string]int{}, map[string]int{}
	var tierFault, tierIdle, tierLRU, tierOneShotWaiting []workerGCCandidate
	lruPool := map[string][]workerGCCandidate{}

	var eligible []*Worker
	for _, w := range sp.st.Workers {
		if w == nil || (w.Ended && !isStartupEmptyShell(w)) {
			continue
		}
		if !isManagedWorker(w) || w.Hibernating || sp.gc.closing[w.Name] != nil || sp.isQuarantinedWorkerLocked(w) {
			continue
		}
		m := workerMachineID(w)
		if opts.filterMachine && m != opts.machine {
			continue
		}
		if answered != nil && !answered[m] {
			continue
		}
		eligible = append(eligible, w)
	}
	if len(eligible) == 0 {
		return nil
	}
	slices.SortFunc(eligible, func(a, b *Worker) int { return strings.Compare(a.Name, b.Name) })
	queuedVeto := sp.queuedTriggerVetoSetLocked()

	for _, w := range eligible {
		m := workerMachineID(w)
		if !w.Ended {
			liveByM[m]++
		}
		if queuedVeto[w.Name] || sp.workerTimingVetoedLocked(w.Name, now, opts.emergency) {
			continue
		}
		if sp.isWorkerSpawningLocked(w) {
			continue
		}
		a, hasLive := live[w.Name]
		if isStartupEmptyShell(w) {
			// Emergency hibernation only reaps safely resumable idle/done workers
			// so starting/unsettled workers still within spawn budget are never killed.
			if opts.emergency {
				continue
			}
			if hasLive && (a.Status == "working" || strings.TrimSpace(a.Session) != "") {
				continue
			}
			ref := w.CreatedAt
			if w.IdleSince != nil && !w.IdleSince.IsZero() {
				ref = *w.IdleSince
			}
			if now.Sub(ref) >= faultLimit {
				tierFault = append(tierFault, workerGCCandidate{
					workerRef: sp.workerRefLocked(w),
					kind:      w.Kind,
					rule:      "fault", reason: "未能正常启动", fault: true, emergency: opts.emergency, idleLimit: faultLimit,
					lastAct: ref,
				})
				if !w.Ended {
					pickedByM[m]++
				}
			}
			continue
		}
		// Safety net for reported-done oneshot workers stranded in `waiting`
		// (e.g. a resident MCP/relay helper misclassified as background work).
		// Only spawn --oneshot workers with a current non-BLOCKED report,
		// matching live pane/session identity, and no post-report work are
		// eligible; ordinary waiting workers remain reusable session pools and
		// are never reclaimed here.
		if w.Status == workerStatusWaiting && w.OneShot && !w.ReportAt.IsZero() &&
			!isBlockedWorkerReport(w.LastReport) && hasLive &&
			w.PaneID != "" && w.WorkspaceID != "" &&
			workerMatchesLivePane(w, a, time.Time{}) &&
			sp.s.workerKindMatchesLive(w.Kind, a.Kind) &&
			(a.Status == "idle" || a.Status == "done") {
			if !sp.oneShotWaitingReportCurrentLocked(w, w.ReportAt, isHubLocalPane(w.PaneID)) {
				continue
			}
			sess := strings.TrimSpace(w.Session)
			if sess == "" {
				if candSess := strings.TrimSpace(a.Session); candSess != "" && !sp.sessionOwnedByOtherWorkerLocked(m, w.Kind, candSess, w.Name) {
					sess = candSess
				}
			}
			lastAct := w.ReportAt
			if act := sp.gc.activity[w.Name]; act.After(lastAct) {
				lastAct = act
			}
			if sess != "" && now.Sub(lastAct) >= defaultWorkerOneShotWaitingGC {
				tierOneShotWaiting = append(tierOneShotWaiting, workerGCCandidate{
					workerRef:   sp.workerRefLocked(w),
					kind:        w.Kind,
					liveSession: sess,
					reportAt:    w.ReportAt,
					rule:        gcRuleOneShotWaiting,
					reason:      "已完成回报的 oneshot 长期等待，安全回收",
					emergency:   opts.emergency,
					lastAct:     lastAct,
				})
				pickedByM[m]++
			}
			continue
		}
		if w.Ended || !hasLive || w.PaneID == "" || w.WorkspaceID == "" || a.Pane != w.PaneID ||
			(w.Status != "idle" && w.Status != "done") || (a.Status != "idle" && a.Status != "done") {
			continue
		}
		sess := strings.TrimSpace(w.Session)
		if sess == "" {
			sess = strings.TrimSpace(a.Session)
		}
		idleDur, lastAct, hasIdle := sp.workerIdleLocked(w, now)
		if sess == "" || !hasIdle {
			continue
		}
		cand := workerGCCandidate{
			workerRef:   sp.workerRefLocked(w),
			kind:        w.Kind,
			liveSession: sess, emergency: opts.emergency, idleLimit: idleLimit, lastAct: lastAct,
		}
		if idleDur >= idleLimit {
			cand.rule = "idle"
			cand.reason = "长时间闲置"
			if opts.reason != "" {
				cand.reason = opts.reason
			}
			tierIdle = append(tierIdle, cand)
			pickedByM[m]++
		} else if maxLive > 0 && idleDur >= defaultWorkerGCCapIdle {
			cand.rule = "lru"
			lruPool[m] = append(lruPool[m], cand)
		}
	}
	slices.SortFunc(tierFault, cmpCandLRU)
	slices.SortFunc(tierIdle, cmpCandLRU)
	slices.SortFunc(tierOneShotWaiting, cmpCandLRU)
	if maxLive > 0 {
		for _, m := range slices.Sorted(maps.Keys(liveByM)) {
			excess := liveByM[m] - maxLive - pickedByM[m]
			if excess <= 0 || len(lruPool[m]) == 0 {
				continue
			}
			slices.SortFunc(lruPool[m], cmpCandLRU)
			for i := 0; i < min(len(lruPool[m]), excess); i++ {
				c := lruPool[m][i]
				c.reason = "为释放本机内存"
				tierLRU = append(tierLRU, c)
			}
		}
	}
	out := slices.Concat(tierFault, tierOneShotWaiting, tierIdle, tierLRU)
	if !opts.emergency && !opts.uncapped && len(out) > workerGCMaxPerCycle {
		out = out[:workerGCMaxPerCycle]
	}
	return out
}

func (sp *Super) maybeRunWorkerGC(parent context.Context, live map[string]liveAgent, answered map[string]bool, now time.Time) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return
	}
	sp.mu.Lock()
	if sp.gc.running || (!sp.gc.lastSweep.IsZero() && now.Sub(sp.gc.lastSweep) < gcDur(sp.gc.interval, defaultWorkerGCInterval)) {
		sp.mu.Unlock()
		return
	}
	sp.gc.lastSweep = now
	cands := sp.selectWorkerGCCandidatesWithOptsLocked(live, answered, now, workerGCOpts{uncapped: true})
	if len(cands) == 0 {
		sp.mu.Unlock()
		return
	}
	sp.gc.running = true
	sp.mu.Unlock()
	go func() {
		defer func() { sp.mu.Lock(); sp.gc.running = false; sp.mu.Unlock() }()
		closed := 0
		for _, cand := range cands {
			if closed >= workerGCMaxPerCycle {
				break
			}
			cctx, cancel := context.WithTimeout(parent, workerGCCloseTimeout)
			if sp.hibernateWorker(cctx, cand, time.Now()) {
				closed++
			}
			cancel()
		}
	}()
}

// maybeRunEmergencyWorkerGC triggers an immediate lossless hibernation pass for
// one pressured machine, skipping the 2m sweep/activity cooldown and per-cycle
// cap of 2 while keeping every safety veto intact (managed only, idle/done,
// resumable session, no queued triggers, no background work, 1-pane ws).
func (sp *Super) maybeRunEmergencyWorkerGC(parent context.Context, live map[string]liveAgent, answered map[string]bool, machine string, idleLimit time.Duration, reason string, now time.Time) int {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return 0
	}
	opts := workerGCOpts{
		emergency:     true,
		filterMachine: true,
		machine:       machine,
		idleLimit:     idleLimit,
		reason:        reason,
	}
	sp.mu.Lock()
	if sp.gc.running {
		sp.mu.Unlock()
		return 0
	}
	cands := sp.selectWorkerGCCandidatesWithOptsLocked(live, answered, now, opts)
	if len(cands) == 0 {
		sp.mu.Unlock()
		return 0
	}
	sp.gc.running = true
	sp.mu.Unlock()
	go func() {
		defer func() { sp.mu.Lock(); sp.gc.running = false; sp.mu.Unlock() }()
		for _, cand := range cands {
			cctx, cancel := context.WithTimeout(parent, workerGCCloseTimeout)
			sp.hibernateWorker(cctx, cand, time.Now())
			cancel()
		}
	}()
	return len(cands)
}

// runWorkerGCSweep executes one GC sweep synchronously (used by tests).
func (sp *Super) runWorkerGCSweep(ctx context.Context, live map[string]liveAgent, answered map[string]bool, now time.Time) int {
	sp.mu.Lock()
	cands := sp.selectWorkerGCCandidatesWithOptsLocked(live, answered, now, workerGCOpts{uncapped: true})
	sp.mu.Unlock()
	closed := 0
	for _, cand := range cands {
		if closed >= workerGCMaxPerCycle {
			break
		}
		if sp.hibernateWorker(ctx, cand, now) {
			closed++
		}
	}
	return closed
}

// runEmergencyWorkerGCSweep executes one emergency lossless GC sweep
// synchronously for a single pressured machine (used by tests & direct callers).
func (sp *Super) runEmergencyWorkerGCSweep(ctx context.Context, live map[string]liveAgent, answered map[string]bool, machine string, idleLimit time.Duration, reason string, now time.Time) int {
	opts := workerGCOpts{
		emergency:     true,
		filterMachine: true,
		machine:       machine,
		idleLimit:     idleLimit,
		reason:        reason,
	}
	sp.mu.Lock()
	cands := sp.selectWorkerGCCandidatesWithOptsLocked(live, answered, now, opts)
	sp.mu.Unlock()
	closed := 0
	for _, cand := range cands {
		if sp.hibernateWorker(ctx, cand, now) {
			closed++
		}
	}
	return closed
}

func (sp *Super) reverifyCandidateLocked(cand workerGCCandidate, now time.Time) (*Worker, bool) {
	return sp.reverifyCandidateWithOptsLocked(cand, now, false)
}

func (sp *Super) reverifyCandidateWithOptsLocked(cand workerGCCandidate, now time.Time, ignoreScreenWorked bool) (*Worker, bool) {
	var idleLimit time.Duration
	if cand.emergency {
		if !sp.emergencyGCReadyLocked() {
			return nil, false
		}
		idleLimit = cand.idleLimit
		if idleLimit <= 0 {
			idleLimit = 2 * time.Minute
		}
	} else {
		var ok bool
		idleLimit, ok = sp.gcReadyLocked(now)
		if !ok {
			return nil, false
		}
	}
	w := sp.workerForRefLocked(cand.workerRef)
	if w == nil || !isManagedWorker(w) || w.Hibernating || w.Stopped || sp.isWorkerSpawningLocked(w) || w.PaneID == "" || w.WorkspaceID == "" || sp.workerVetoedWithOptsLocked(w.Name, now, cand.emergency) {
		return nil, false
	}
	if cand.fault {
		if cand.emergency {
			return nil, false
		}
		return w, isStartupEmptyShell(w)
	}
	if cand.rule == gcRuleOneShotWaiting {
		if w.Ended || w.Status != workerStatusWaiting || !w.OneShot {
			return nil, false
		}
		reportAt := cand.reportAt
		if reportAt.IsZero() {
			reportAt = w.ReportAt
		}
		if !sp.oneShotWaitingReportCurrentLocked(w, reportAt, ignoreScreenWorked) {
			return nil, false
		}
		lastAct := w.ReportAt
		if act := sp.gc.activity[w.Name]; act.After(lastAct) {
			lastAct = act
		}
		if now.Sub(lastAct) < defaultWorkerOneShotWaitingGC {
			return nil, false
		}
		return w, true
	}
	if w.Ended || (w.Status != "idle" && w.Status != "done") {
		return nil, false
	}
	idleDur, _, hasIdle := sp.workerIdleLocked(w, now)
	if !hasIdle || (cand.rule == "idle" && idleDur < idleLimit) || (cand.rule == "lru" && idleDur < defaultWorkerGCCapIdle) {
		return nil, false
	}
	return w, true
}

func (sp *Super) abortWorkerHibernation(ref workerRef, revert bool, now time.Time) {
	sp.abortWorkerHibernationWithOpts(ref, workerHibernationAbortOpts{revert: revert}, now)
}

func (sp *Super) abortWorkerHibernationWithSession(ref workerRef, revert, restoreSession bool, prevSession string, now time.Time) {
	sp.abortWorkerHibernationWithOpts(ref, workerHibernationAbortOpts{
		revert:         revert,
		restoreSession: restoreSession,
		prevSession:    prevSession,
	}, now)
}

func (sp *Super) abortWorkerHibernationWithOpts(ref workerRef, opts workerHibernationAbortOpts, now time.Time) {
	sp.mu.Lock()
	changed := sp.abortWorkerHibernationWithOptsLocked(ref, opts, now)
	if changed {
		sp.changedLocked()
	}
	hasDB := sp.db != nil
	sp.mu.Unlock()
	if changed && hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("worker hibernation: rollback flush failed for %s: %v", ref.name, err)
		}
	}
}

// persistConfirmedPostReportWorkVeto re-verifies generation, binding, and exact
// reportAt under sp.mu and durably invalidates the report in SQLite so retries
// and reloads cannot revive its automatic release authority.
func (sp *Super) persistConfirmedPostReportWorkVeto(ref workerRef, reportAt time.Time) {
	if sp == nil || reportAt.IsZero() {
		return
	}
	sp.mu.Lock()
	w := sp.workerForRefLocked(ref)
	changed := false
	if w != nil && w.ReportAt.Equal(reportAt) {
		changed = sp.invalidateWorkerReportLocked(w, reportAt)
		if changed {
			sp.changedLocked()
		}
	}
	hasDB := sp.db != nil
	sp.mu.Unlock()
	if changed && hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("worker report veto: persist failed for %s: %v", ref.name, err)
		}
	}
}

func (sp *Super) hibernateWorker(ctx context.Context, cand workerGCCandidate, now time.Time) bool {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || cand.name == "" || cand.generation == 0 {
		return false
	}
	sp.mu.Lock()
	if sp.gc.closing[cand.name] != nil {
		sp.mu.Unlock()
		return false
	}
	w, ok := sp.reverifyCandidateWithOptsLocked(cand, now, isHubLocalPane(cand.paneID))
	if !ok {
		sp.mu.Unlock()
		return false
	}
	if sp.gc.closing == nil {
		sp.gc.closing, sp.gc.closingPane = map[string]*Worker{}, map[string]*Worker{}
	}
	sp.gc.closing[cand.name], sp.gc.closingPane[cand.paneID] = w, w
	ref := sp.workerRefLocked(w)
	wkCopy := *cloneWorker(w)
	base := sp.workerBaseline[w.Name]
	turnAt := sp.workerTurnAt[w.Name]
	reportAt := cand.reportAt
	if reportAt.IsZero() {
		reportAt = w.ReportAt
	}
	sp.mu.Unlock()
	defer func() {
		sp.mu.Lock()
		if cur := sp.gc.closing[cand.name]; cur != nil && cur.generation == cand.generation {
			delete(sp.gc.closing, cand.name)
		}
		if cur := sp.gc.closingPane[cand.paneID]; cur != nil && cur.generation == cand.generation {
			delete(sp.gc.closingPane, cand.paneID)
		}
		sp.mu.Unlock()
	}()
	liveChk := sp.verifyLivePaneForHibernationCheck(ctx, &wkCopy, cand.liveSession, cand.fault)
	if liveChk.err != nil {
		if (liveChk.sessionConflict || liveChk.liveWorked) && cand.rule == gcRuleOneShotWaiting {
			sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
		}
		sp.abortWorkerHibernation(ref, false, now)
		return false
	}
	if cand.fault && liveChk.paneGone {
		return sp.finalizeHibernatedWorker(ref, cand.reason, true, now)
	}
	if !liveChk.ok {
		if (liveChk.sessionConflict || liveChk.liveWorked) && cand.rule == gcRuleOneShotWaiting {
			sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
		}
		return false
	}
	screen, quiet := sp.workerGCQuietScreen(ctx, cand)
	if !quiet {
		if cand.rule == gcRuleOneShotWaiting && screen != "" {
			wkProbe := cloneWorkerWithSession(&wkCopy, cand.liveSession)
			if worked, sessConf := sp.confirmScreenPostReportWork(ctx, &wkProbe, base, reportAt, turnAt, screen); worked || sessConf {
				sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
			}
		}
		return false
	}
	txConfirmedIdle := false
	var prevTx *postReportTxSnapshot
	if cand.rule == gcRuleOneShotWaiting {
		wkProbe := cloneWorkerWithSession(&wkCopy, cand.liveSession)
		ev := sp.checkPostReportEvidence(ctx, &wkProbe, base, reportAt, turnAt, screen)
		txConfirmedIdle = ev.txConfirmedIdle
		if ev.hasReliableTx {
			snap := ev.txSnap
			prevTx = &snap
		}
		if !ev.clear {
			if ev.confirmedWork || ev.sessionConflict {
				sp.persistConfirmedPostReportWorkVeto(ref, reportAt)
			}
			log.Printf("worker gc: keeping %s awake (post-report work evidence)", cand.name)
			return false
		}
	}

	// Phase 1: re-verify & persist Hibernating=true BEFORE closing workspace.
	// Keep `waiting` intact across the DB flush so any post-flush veto or late
	// update rolls back cleanly without losing waiting state.
	sp.mu.Lock()
	w, ok = sp.reverifyCandidateWithOptsLocked(cand, now, txConfirmedIdle)
	if !ok || sp.gc.activity[w.Name].After(cand.lastAct) {
		sp.mu.Unlock()
		return false
	}
	if !cand.fault && w.Session == "" && cand.liveSession != "" &&
		sp.sessionOwnedByOtherWorkerLocked(workerMachineID(w), w.Kind, cand.liveSession, w.Name) {
		sp.mu.Unlock()
		return false
	}
	origSession := w.Session
	if !sp.beginWorkerHibernationLocked(w, cand.liveSession, cand.fault) {
		sp.mu.Unlock()
		return false
	}
	ref = sp.workerRefLocked(w)
	wkCopy = cloneWorkerWithSession(w, "")
	provisionalSession := !cand.fault && origSession == "" && wkCopy.Session != ""
	sp.changedLocked()
	hasDB := sp.db != nil
	sp.mu.Unlock()
	preCloseAbort := func(sessionConflict, confirmedWork bool) workerHibernationAbortOpts {
		opts := workerHibernationAbortOpts{
			revert:         true,
			restoreSession: provisionalSession,
			prevSession:    origSession,
		}
		if (sessionConflict || confirmedWork) && !cand.fault && !reportAt.IsZero() {
			opts.invalidateReportAt = reportAt
		}
		return opts
	}
	if hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("worker gc: aborting hibernate for %s (phase 1 persist failed): %v", cand.name, err)
			sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), now)
			return false
		}
	}

	// The pane, transcript, or Hub state can change while the DB write is in
	// flight. Refresh live pane, single-pane workspace, identity/session,
	// footer/process quietness, post-report transcript/screen evidence, and
	// in-memory state before closing while the GC reservation is held.
	liveChk = sp.verifyLivePaneForHibernationCheck(ctx, &wkCopy, wkCopy.Session, cand.fault)
	if cand.fault && liveChk.paneGone {
		return sp.finalizeHibernatedWorker(ref, cand.reason, true, now)
	}
	if liveChk.err != nil || !liveChk.ok {
		sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(liveChk.sessionConflict, liveChk.liveWorked), now)
		return false
	}
	screen, quiet = sp.workerGCQuietScreen(ctx, cand)
	if !quiet {
		worked, sessConf := false, false
		if cand.rule == gcRuleOneShotWaiting && screen != "" {
			worked, sessConf = sp.confirmScreenPostReportWork(ctx, &wkCopy, base, reportAt, turnAt, screen)
		}
		sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(sessConf, worked), now)
		return false
	}
	if cand.rule == gcRuleOneShotWaiting {
		ev := sp.checkPostReportEvidenceWithPrev(ctx, &wkCopy, base, reportAt, turnAt, screen, prevTx)
		txConfirmedIdle = ev.txConfirmedIdle
		if !ev.clear {
			log.Printf("worker gc: aborting hibernate for %s (post-flush post-report work evidence)", cand.name)
			sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(ev.sessionConflict, ev.confirmedWork), now)
			return false
		}
	}
	sp.mu.Lock()
	cur := sp.workerForRefLocked(ref)
	stillClosing := cur != nil && cur.Hibernating && !cur.Stopped && (cand.fault || !cur.Ended) &&
		!sp.gc.activity[cand.name].After(cand.lastAct) && !sp.workerVetoedWithOptsLocked(cand.name, now, cand.emergency) &&
		ctx.Err() == nil
	if stillClosing && cand.rule == gcRuleOneShotWaiting {
		stillClosing = cur.OneShot && !cur.Keep && cur.Status == workerStatusWaiting &&
			sp.oneShotWaitingReportCurrentLocked(cur, reportAt, txConfirmedIdle)
	}
	enteredClose := false
	if stillClosing {
		enteredClose = sp.enterIrreversibleCloseLocked(wkCopy.PaneID)
		stillClosing = enteredClose
	}
	if stillClosing {
		cur.HibernationClosePending = true
		sp.changedLocked()
	}
	sp.mu.Unlock()
	if !stillClosing {
		sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), now)
		return false
	}
	defer sp.leaveIrreversibleClose(wkCopy.PaneID)
	if hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("worker gc: aborting hibernate for %s (close-pending persist failed): %v", cand.name, err)
			sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), now)
			return false
		}
	}

	// Phase 2: close herdr workspace (never deletes worktree or transcript).
	if closeErr := sp.s.herdr.Call(ctx, "workspace.close", map[string]any{"workspace_id": cand.workspaceID}, nil); closeErr != nil && !isHerdrNotFoundErr(closeErr) {
		var he *HerdrError
		if errors.As(closeErr, &he) {
			sp.abortWorkerHibernationWithOpts(ref, preCloseAbort(false, false), now)
		} else {
			sp.markClosePending(ref, wkCopy.PaneID)
			sp.abortWorkerHibernation(ref, false, now)
		}
		return false
	}
	return sp.finalizeHibernatedWorker(ref, cand.reason, cand.fault, now)
}

func (sp *Super) workerGCQuiet(ctx context.Context, cand workerGCCandidate) bool {
	_, quiet := sp.workerGCQuietScreen(ctx, cand)
	return quiet
}

func (sp *Super) workerGCQuietScreen(ctx context.Context, cand workerGCCandidate) (string, bool) {
	rr, err := sp.s.herdr.Read(ctx, cand.paneID, "detection", "text", 0)
	if err != nil {
		log.Printf("worker gc: screen read failed for %s (%s): %v", cand.name, cand.paneID, err)
		return "", false
	}
	if screenHasActiveWork(rr.Text) {
		log.Printf("worker gc: keeping %s awake (active terminal footer)", cand.name)
		return rr.Text, false
	}
	if firstNonEmpty(cand.machine, machineOf(cand.paneID)) == "" {
		switch sp.s.probeLocalPaneWork(ctx, cand.paneID, cand.kind) {
		case localPaneWorkActive:
			log.Printf("worker gc: keeping %s awake (active child process)", cand.name)
			return rr.Text, false
		case localPaneWorkUncertain:
			log.Printf("worker gc: keeping %s awake (local process probe uncertain)", cand.name)
			return rr.Text, false
		}
	}
	if ctx.Err() != nil {
		return rr.Text, false
	}
	return rr.Text, true
}

type postReportCheckResult struct {
	clear           bool
	txConfirmedIdle bool
	hasReliableTx   bool
	txSnap          postReportTxSnapshot
	confirmedWork   bool
	sessionConflict bool
	detailErr       bool
	liveConflict    bool
	screenActive    bool
}

// confirmScreenPostReportWork checks whether a non-quiet screen also contains
// confirmed post-report tool work (or live session/work conflicts) that must
// durably invalidate reportAt even when shutdown already stops on an active
// footer or local child process.
func (sp *Super) confirmScreenPostReportWork(
	ctx context.Context,
	wk *Worker,
	base workerTurnBaseline,
	reportAt, turnAt time.Time,
	screen string,
) (confirmedWork, sessionConflict bool) {
	if sp == nil || wk == nil || reportAt.IsZero() || strings.TrimSpace(screen) == "" {
		return false, false
	}
	if _, hasTool, _ := inspectScreenPostReportToolsForWorker(screen, wk.Name); !hasTool {
		return false, false
	}
	if !isHubLocalPane(wk.PaneID) {
		return true, false
	}
	ev := sp.checkPostReportEvidence(ctx, wk, base, reportAt, turnAt, screen)
	return ev.confirmedWork, ev.sessionConflict
}

// checkPostReportEvidence inspects the latest live agent detail + fresh local
// structured transcript (when hub-local) and freshly read terminal screens for
// any non-report tool activity, active footer, detail error, or identity/
// session conflict after reportAt. It aggregates all available signals without
// early return so confirmed work or session conflicts are always surfaced for
// durable invalidation alongside transient errors. Must be called outside sp.mu.
func (sp *Super) checkPostReportEvidence(
	ctx context.Context,
	wk *Worker,
	base workerTurnBaseline,
	reportAt, turnAt time.Time,
	screen string,
) postReportCheckResult {
	return sp.checkPostReportEvidenceWithPrev(ctx, wk, base, reportAt, turnAt, screen, nil)
}

func (sp *Super) checkPostReportEvidenceWithPrev(
	ctx context.Context,
	wk *Worker,
	base workerTurnBaseline,
	reportAt, turnAt time.Time,
	screen string,
	prevTx *postReportTxSnapshot,
) postReportCheckResult {
	if sp == nil || sp.s == nil || wk == nil || reportAt.IsZero() {
		return postReportCheckResult{}
	}
	var res postReportCheckResult
	txIdle := false
	hasReliableTx := false
	if isHubLocalPane(wk.PaneID) {
		outcome := sp.inspectWorkerTurnOutcomeStrictWithPrev(ctx, wk, base, reportAt, turnAt, prevTx)
		if outcome.agentGetErr != nil || outcome.agentDetailInvalid || outcome.transcriptUnreliable {
			res.detailErr = true
		}
		if outcome.liveConflict {
			res.liveConflict = true
		}
		if outcome.sessionConflict {
			res.sessionConflict = true
		}
		if outcome.liveWorked {
			res.confirmedWork = true
		}
		if outcome.txPostReportWorked {
			res.confirmedWork = true
		}
		if outcome.hasTranscript && !outcome.transcriptUnreliable {
			hasReliableTx = true
			res.hasReliableTx = true
			res.txSnap = outcome.txSnap
			if !outcome.txPostReportWorked {
				txIdle = true
			}
		} else {
			if outcome.screenReadErr != nil {
				res.detailErr = true
			}
		}
		if outcome.hasScreenRead {
			if screenHasActiveWork(outcome.screenText) {
				res.screenActive = true
			}
			if !hasReliableTx && strings.TrimSpace(outcome.screenText) != "" {
				if _, hasToolAfter, _ := inspectScreenPostReportToolsForWorker(outcome.screenText, wk.Name); hasToolAfter {
					res.confirmedWork = true
				}
			}
		}
	}
	if !hasReliableTx && strings.TrimSpace(screen) != "" {
		if _, hasToolAfter, _ := inspectScreenPostReportToolsForWorker(screen, wk.Name); hasToolAfter {
			res.confirmedWork = true
		}
	}
	res.clear = !res.detailErr && !res.liveConflict && !res.sessionConflict && !res.confirmedWork && !res.screenActive
	res.txConfirmedIdle = res.clear && txIdle
	return res
}

type livePaneCheck struct {
	ok              bool
	paneGone        bool
	sessionConflict bool
	liveWorked      bool
	observedSession string
	err             error
}

// verifyLivePaneForHibernation queries the worker's machine for live pane and
// agent state, requiring a single-pane workspace containing wk.PaneID, an
// explicitly idle/done live status (unless fault==true), a confirmed agent
// record on that pane with a matching engine kind, and identity/session
// consistency via workerMatchesLivePane. Returns (ok, paneGone, err).
func (sp *Super) verifyLivePaneForHibernation(ctx context.Context, wk *Worker, expectedSession string, fault bool) (ok bool, paneGone bool, err error) {
	chk := sp.verifyLivePaneForHibernationCheck(ctx, wk, expectedSession, fault)
	return chk.ok, chk.paneGone, chk.err
}

func (sp *Super) verifyLivePaneForHibernationDetail(ctx context.Context, wk *Worker, expectedSession string, fault bool) (ok bool, paneGone bool, sessionConflict bool, err error) {
	chk := sp.verifyLivePaneForHibernationCheck(ctx, wk, expectedSession, fault)
	return chk.ok, chk.paneGone, chk.sessionConflict, chk.err
}

func (sp *Super) verifyLivePaneForHibernationCheck(ctx context.Context, wk *Worker, expectedSession string, fault bool) livePaneCheck {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || wk == nil || wk.PaneID == "" || wk.WorkspaceID == "" {
		return livePaneCheck{}
	}
	machine := firstNonEmpty(wk.Machine, machineOf(wk.PaneID))
	panes, err := sp.s.herdr.PanesOnMachine(ctx, machine)
	if err != nil {
		return livePaneCheck{err: err}
	}
	wsCount := 0
	var target *Pane
	for i := range panes {
		if panes[i].WorkspaceID == wk.WorkspaceID {
			wsCount++
			if panes[i].ID == wk.PaneID {
				target = &panes[i]
			}
		}
	}
	var res livePaneCheck
	if target != nil && (target.AgentStatus == "working" || target.AgentStatus == "blocked") {
		res.liveWorked = true
	}
	if fault && target == nil {
		return livePaneCheck{paneGone: true}
	}
	if wsCount != 1 || target == nil {
		return res
	}
	paneStatusOK := true
	if target.AgentStatus == "working" || target.AgentStatus == "blocked" {
		paneStatusOK = false
	} else if target.AgentStatus == "waiting" {
		paneStatusOK = false
	} else if !fault && target.AgentStatus != "idle" && target.AgentStatus != "done" {
		paneStatusOK = false
	}
	paneKind := deref(target.Agent)
	paneKindOK := true
	if !fault && wk.Kind != "" && paneKind != "" && !sp.s.workerKindMatchesLive(wk.Kind, paneKind) {
		paneKindOK = false
	}
	if !paneStatusOK && !res.liveWorked {
		return res
	}
	if !paneKindOK && !res.liveWorked {
		return res
	}
	agents, err := sp.s.herdr.AgentsOnMachine(ctx, machine)
	if err != nil {
		res.err = err
		return res
	}
	wkCheck := cloneWorkerWithSession(wk, expectedSession)
	var matched liveAgent
	matchedCount := 0
	for _, a := range agents {
		if a.PaneID != wk.PaneID {
			continue
		}
		matchedCount++
		la := liveAgent{
			Pane:      a.PaneID,
			Name:      deref(a.Name),
			Workspace: a.WorkspaceID,
			Kind:      deref(a.Agent),
			Status:    a.AgentStatus,
		}
		if a.Session != nil {
			la.Session = sessionID(a.Session.Kind, a.Session.Value)
		}
		if (la.Status == "working" || la.Status == "blocked") &&
			(la.Workspace == "" || wkCheck.WorkspaceID == "" || la.Workspace == wkCheck.WorkspaceID) &&
			(la.Name == "" || wkCheck.Name == "" || la.Name == wkCheck.Name) &&
			(la.Kind == "" || wkCheck.Kind == "" || sp.s.workerKindMatchesLive(wkCheck.Kind, la.Kind)) &&
			(strings.TrimSpace(la.Session) == "" || strings.TrimSpace(wkCheck.Session) == "" || strings.TrimSpace(la.Session) == strings.TrimSpace(wkCheck.Session)) {
			res.liveWorked = true
		}
		matched = la
	}
	if matchedCount == 0 {
		if fault && paneStatusOK {
			res.ok = true
			return res
		}
		// Resumable hibernation requires confirming the target agent in agent.list.
		return res
	}
	if matchedCount > 1 {
		// Unresolvable duplicate pane ownership conflict.
		return res
	}
	res.observedSession = strings.TrimSpace(matched.Session)
	if fault {
		if !paneStatusOK || matched.Status == "working" || matched.Status == "waiting" || matched.Status == "blocked" || res.observedSession != "" {
			return res
		}
		res.ok = true
		return res
	}
	if strings.TrimSpace(wkCheck.Session) != "" && res.observedSession != "" &&
		strings.TrimSpace(wkCheck.Session) != res.observedSession {
		res.sessionConflict = true
		return res
	}
	if !paneStatusOK || !paneKindOK {
		return res
	}
	if !workerMatchesLivePane(&wkCheck, matched, time.Time{}) {
		return res
	}
	if paneKind != "" && matched.Kind != "" && !sp.s.workerKindMatchesLive(paneKind, matched.Kind) {
		return res
	}
	liveKind := firstNonEmpty(matched.Kind, paneKind)
	if wkCheck.Kind != "" && (liveKind == "" || !sp.s.workerKindMatchesLive(wkCheck.Kind, liveKind)) {
		return res
	}
	if matched.Status != "" && matched.Status != "idle" && matched.Status != "done" {
		return res
	}
	res.ok = true
	return res
}

func (sp *Super) hasActiveWorkerWithSession(kind, session, machine string) bool {
	session = strings.TrimSpace(session)
	if sp == nil || session == "" {
		return false
	}
	canon := kinds[kind]
	if canon == "" {
		canon = kind
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return false
	}
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || strings.TrimSpace(w.Session) != session {
			continue
		}
		wkCanon := kinds[w.Kind]
		if wkCanon == "" {
			wkCanon = w.Kind
		}
		if wkCanon == canon && workerMachineID(w) == machine {
			return true
		}
	}
	return false
}

func (sp *Super) archiveWorkerSession(wk *Worker, subs []string, reason string, now time.Time) {
	if sp == nil || sp.s == nil || wk == nil || strings.TrimSpace(wk.Session) == "" {
		return
	}
	kind := kinds[wk.Kind]
	if kind == "" {
		kind = wk.Kind
	}
	model, effort := wk.Model, wk.Effort
	if model == "" && effort == "" && wk.Run != nil {
		model, effort = wk.Run[0], wk.Run[1]
	}
	title := wk.Label
	if title == "" {
		title = clip(firstLine(wk.Task), 80)
	}
	machine := workerMachineID(wk)
	sp.s.remember(&Ended{
		Kind: kind, Machine: machine, Cwd: wk.Cwd, Title: title,
		Name: wk.Name, Label: wk.Label, Model: model, Effort: effort,
		Thread: wk.Thread, CreatedBy: wk.CreatedBy, Subscribers: subs,
		Reason: reason, Session: wk.Session, Ended: now,
	})
	if sp.hasActiveWorkerWithSession(wk.Kind, wk.Session, machine) {
		return
	}
	if machine == "" {
		sp.s.excludeSession(kind, wk.Session)
		if txKind := sp.s.resolveTranscriptKind(wk.Kind); txKind != "" && txKind != kind {
			sp.s.excludeSession(txKind, wk.Session)
		}
	} else if key := sessionExcludeKey(kind, wk.Session); key != "" {
		go sp.s.syncRemotePaneContext(context.Background(), machine, nodePaneContext{
			ExcludeSessions: []string{key},
		})
	}
}

func (sp *Super) workerLastActiveLocked(w *Worker) time.Time {
	if w == nil {
		return time.Time{}
	}
	lastAct := w.CreatedAt
	for _, ts := range []time.Time{
		w.ReportAt,
		sp.gc.activity[w.Name],
		sp.workerTurnAt[w.Name],
		sp.workerPromptAt[w.Name],
		sp.lastScreen[w.Name].since,
	} {
		if ts.After(lastAct) {
			lastAct = ts
		}
	}
	if w.IdleSince != nil && w.IdleSince.After(lastAct) {
		lastAct = *w.IdleSince
	}
	return lastAct
}

func (sp *Super) finalizeHibernatedWorker(ref workerRef, reason string, fault bool, now time.Time) bool {
	sp.mu.Lock()
	w := sp.workerForRefLocked(ref)
	if !canFinishWorkerHibernation(w, fault) {
		sp.mu.Unlock()
		return false
	}
	name := ref.name
	wkCopy, subs := *cloneWorker(w), sp.workerSubscribersLocked(name)
	lastAct := sp.workerLastActiveLocked(w)
	sp.mu.Unlock()

	if !fault && sp.s != nil && sp.isLocalMachine(wkCopy.Machine) && (wkCopy.Session != "" || wkCopy.PaneID != "") {
		if mtime, ok := sp.s.workerTranscriptModTime(wkCopy.Kind, wkCopy.Session, wkCopy.PaneID, "", wkCopy.Cwd); ok && mtime.After(lastAct) {
			lastAct = mtime
		}
	}

	sp.mu.Lock()
	w = sp.workerForRefLocked(ref)
	if !canFinishWorkerHibernation(w, fault) {
		sp.mu.Unlock()
		return false
	}
	if latest := sp.workerLastActiveLocked(w); latest.After(lastAct) {
		lastAct = latest
	}
	if !sp.completeWorkerHibernationLocked(ref, fault, lastAct, now) {
		sp.mu.Unlock()
		return false
	}
	if !fault && w.ReportAt.IsZero() && w.Status == workerStatusIdle {
		sp.notifyUnreportedWorkerHibernatedLocked(w, reason, lastAct, now)
	}
	// Keep auto-hibernation silent in the main chat timeline (#t27395): mark state dirty
	// and wake SSE so sidebar/drawer reflect the ended resumable worker without chatter.
	sp.changedLocked()
	hasDB := sp.db != nil
	sp.mu.Unlock()

	archived := !fault && strings.TrimSpace(wkCopy.Session) != ""
	if archived {
		sp.archiveWorkerSession(&wkCopy, subs, "hibernated", now)
	}
	log.Printf("worker gc: hibernated %s (reason=%q, archived=%v, fault=%v)", name, reason, archived, fault)
	if hasDB {
		if err := sp.flushErr(); err != nil {
			log.Printf("worker gc: final hibernation flush failed for %s: %v", name, err)
		}
	}
	return true
}

func (sp *Super) notifyUnreportedWorkerHibernatedLocked(w *Worker, reason string, lastAct, now time.Time) {
	if sp == nil || w == nil {
		return
	}
	reasonText := orStr(strings.TrimSpace(reason), "idle memory reclamation")
	lastActiveText := "unknown"
	if !lastAct.IsZero() {
		lastActiveText = fmt.Sprintf("%s (%s)", lastAct.Format("01-02 15:04"), formatShowAgo(now.Sub(lastAct)))
	}
	bin := sp.cliBin()
	body := fmt.Sprintf(
		"worker %s was hibernated to free memory without ever reporting (reason: %s; last active: %s). "+
			"Inspect via `%s show %s`, continue via `%s spawn --resume %s \"...\"`, or retire via `%s stop %s`.",
		w.Name, reasonText, lastActiveText, bin, w.Name, bin, w.Name, bin, w.Name,
	)
	summary := fmt.Sprintf("未回报即休眠（%s，最后活跃 %s）", reasonText, lastActiveText)
	sp.ingestWorkerTriggerLocked(w, workerTriggerHibernated, body, summary)
}

func (sp *Super) reconcileHibernatingWorker(ctx context.Context, r gcReconcile, now time.Time) {
	sp.mu.Lock()
	w := sp.workerForRefLocked(r.ref)
	if w == nil || !w.Hibernating || w.Stopped || sp.isWorkerGCClosingLocked(w) {
		sp.mu.Unlock()
		return
	}
	fault, paneID, machine := isStartupEmptyShell(w), w.PaneID, workerMachineID(w)
	closePending := w.HibernationClosePending || (paneID != "" && sp.gc.closingPending[paneID] == w)
	alive := r.alive
	sp.mu.Unlock()

	if !alive && fault && paneID != "" && sp.s != nil && sp.s.herdr != nil {
		if panes, err := sp.s.herdr.PanesOnMachine(ctx, machine); err == nil {
			for _, p := range panes {
				if p.ID == paneID {
					alive = true
					break
				}
			}
		}
	}
	if probeExpired(ctx) {
		return
	}
	if !alive {
		sp.finalizeHibernatedWorker(r.ref, "", fault, now)
		return
	}
	if closePending {
		// workspace.close was already submitted with an ambiguous outcome.
		// The pane is still alive, so recover: re-verify quietness and retry
		// the idempotent close within a bounded window, then roll hibernation
		// back instead of fencing prompt/topic operations forever.
		sp.recoverClosePendingHibernation(ctx, r.ref, paneID, now)
		return
	}
	sp.abortWorkerHibernation(r.ref, true, now)
}

// recoverClosePendingHibernation resolves an ambiguous or crash-interrupted
// workspace.close. It never re-closes a pane that shows new work: in that case
// hibernation is rolled back and the worker becomes usable again. A definite
// HerdrError also rolls back. Transport errors (or a still-busy pane) retry
// after a short interval until the recovery window elapses, at which point the
// fence is released via rollback so a persisted close-pending row cannot wedge
// the worker across hub restarts.
func (sp *Super) recoverClosePendingHibernation(ctx context.Context, ref workerRef, paneID string, now time.Time) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		sp.abortWorkerHibernation(ref, true, now)
		return
	}
	sp.mu.Lock()
	w := sp.workerForRefLocked(ref)
	if w == nil || !w.Hibernating || w.Stopped || w.Ended {
		sp.mu.Unlock()
		return
	}
	name := w.Name
	wsID := w.WorkspaceID
	kind := w.Kind
	// An in-process owner (oneshot/topic release/GC phase 2) already holds the
	// irreversible-close RPC for this pane; wait for its outcome instead of
	// issuing a concurrent workspace.close.
	if paneID != "" && sp.gc.closingRPC[paneID] {
		sp.mu.Unlock()
		return
	}
	if sp.gc.closeRetryAt == nil {
		sp.gc.closeRetryAt = map[string]time.Time{}
	}
	if until := sp.gc.closeRetryAt[name]; !until.IsZero() && now.Before(until) {
		sp.mu.Unlock()
		return
	}
	if sp.gc.closeRecoverSince == nil {
		sp.gc.closeRecoverSince = map[string]time.Time{}
	}
	since, ok := sp.gc.closeRecoverSince[name]
	if !ok || since.IsZero() {
		since = now
		sp.gc.closeRecoverSince[name] = now
	}
	window := gcDur(sp.gc.closeRecoverWindow, defaultClosePendingRecoverWindow)
	if now.Sub(since) >= window {
		sp.clearCloseRecoveryLocked(name)
		sp.mu.Unlock()
		log.Printf("worker gc: close-pending recovery window elapsed for %s, rolling hibernation back", name)
		sp.abortWorkerHibernation(ref, true, now)
		return
	}
	if wsID == "" {
		sp.clearCloseRecoveryLocked(name)
		sp.mu.Unlock()
		sp.abortWorkerHibernation(ref, true, now)
		return
	}
	// Repopulate the in-memory pane fence after a hub restart: the persisted
	// flag alone keeps the 409 fence via the Hibernating fallback, but keep
	// the pane-indexed map consistent for this generation.
	if paneID != "" {
		if sp.gc.closingPending == nil {
			sp.gc.closingPending = map[string]*Worker{}
		}
		if cur := sp.gc.closingPending[paneID]; cur == nil {
			sp.gc.closingPending[paneID] = w
		}
	}
	sp.mu.Unlock()

	// Re-verify the pane is still quiet before retrying the destructive RPC.
	cand := workerGCCandidate{workerRef: ref, kind: kind}
	screen, quiet := sp.workerGCQuietScreen(ctx, cand)
	if !quiet {
		if screen != "" {
			log.Printf("worker gc: close-pending retry saw active work for %s, rolling back", name)
		}
		sp.abortWorkerHibernation(ref, true, now)
		return
	}
	if probeExpired(ctx) {
		return
	}
	if paneID != "" {
		sp.mu.Lock()
		if sp.gc.closingRPC[paneID] {
			sp.mu.Unlock()
			return
		}
		if sp.gc.closingRPC == nil {
			sp.gc.closingRPC = map[string]bool{}
		}
		sp.gc.closingRPC[paneID] = true
		sp.mu.Unlock()
		defer func() {
			sp.mu.Lock()
			delete(sp.gc.closingRPC, paneID)
			sp.mu.Unlock()
		}()
	}
	closeErr := sp.s.herdr.Call(ctx, "workspace.close", map[string]any{"workspace_id": wsID}, nil)
	if closeErr != nil && !isHerdrNotFoundErr(closeErr) {
		var he *HerdrError
		if errors.As(closeErr, &he) {
			log.Printf("worker gc: close-pending retry rejected for %s: %v, rolling back", name, closeErr)
			sp.abortWorkerHibernation(ref, true, now)
			return
		}
		// Ambiguous transport outcome: keep the fence and retry with backoff.
		sp.mu.Lock()
		if w2 := sp.workerForRefLocked(ref); w2 != nil && w2.Hibernating && !w2.Stopped && !w2.Ended {
			if paneID != "" && sp.gc.closingPending != nil && sp.gc.closingPending[paneID] == nil {
				sp.gc.closingPending[paneID] = w2
			}
			if sp.gc.closeRetryAt == nil {
				sp.gc.closeRetryAt = map[string]time.Time{}
			}
			interval := gcDur(sp.gc.closeRetryInterval, defaultClosePendingRetryInterval)
			sp.gc.closeRetryAt[name] = now.Add(interval)
		}
		sp.mu.Unlock()
		return
	}
	sp.clearCloseRecovery(ref.name)
	sp.finalizeHibernatedWorker(ref, "oneshot 自动休眠", false, now)
}

// clearCloseRecovery removes retry/deadline bookkeeping for one worker.
func (sp *Super) clearCloseRecovery(name string) {
	if sp == nil || name == "" {
		return
	}
	sp.mu.Lock()
	sp.clearCloseRecoveryLocked(name)
	sp.mu.Unlock()
}

func (sp *Super) clearCloseRecoveryLocked(name string) {
	if sp.gc.closeRecoverSince != nil {
		delete(sp.gc.closeRecoverSince, name)
	}
	if sp.gc.closeRetryAt != nil {
		delete(sp.gc.closeRetryAt, name)
	}
}
