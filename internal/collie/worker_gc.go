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
	workerGCMaxPerCycle              = 2
	workerGCCloseTimeout             = 30 * time.Second
)

// workerGCState holds in-memory scheduling and anti-thrash guards for lossless
// managed-worker hibernation GC. All fields are protected by Super.mu.
type workerGCState struct {
	startedAt, lastSweep time.Time
	running              bool
	closing              map[string]*Worker   // worker name -> worker generation being closed
	closingPane          map[string]*Worker   // paneID -> worker generation being closed
	activity             map[string]time.Time // worker name -> last interaction
	backoff              map[string]time.Time // worker name -> retry-after
	recentlyClosed       map[string]time.Time // paneID -> closedAt

	// Test overrides (0 = default, <0 = 0).
	interval, gracePeriod, activityCooldown, recentCloseTTL time.Duration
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
}

type workerGCOpts struct {
	emergency     bool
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

// isOneShotGCIdleEligibleLocked reports whether w is eligible for the shorter
// unified defaultWorkerOneShotGrace (120s) idle window — or immediate lossless
// reclamation under mem_guard emergency pressure. It shares the exact same
// oneShotReportEligibleLocked predicate as worker_oneshot.go (excluding workers
// resumed via `collie send` into a newer turn) and vetoes un-settled post-report
// work tracked in workerReportState.
func (sp *Super) isOneShotGCIdleEligibleLocked(w *Worker) bool {
	if !sp.oneShotReportEligibleLocked(w) {
		return false
	}
	if rt, ok := sp.workerReportState[w.Name]; ok && rt.reportAt.Equal(w.ReportAt) {
		if rt.lifecycleWorked || rt.screenWorked {
			return false
		}
	}
	return true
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
	if screenHasQueuedFollowUp(screen) || hasBackground(screen) || screenAsks(screen) {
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

func (sp *Super) workerVetoedWithOptsLocked(name string, now time.Time, emergency bool) bool {
	if sp.workerTimingVetoedLocked(name, now, emergency) {
		return true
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
	var tierFault, tierIdle, tierLRU []workerGCCandidate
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
		effectiveIdleLimit := idleLimit
		oneShotRule := false
		if sp.isOneShotGCIdleEligibleLocked(w) {
			if opts.emergency {
				// Under mem_guard memory pressure, reported oneshot workers skip
				// their warm keep-alive grace window and hibernate immediately.
				effectiveIdleLimit = 0
				oneShotRule = true
			} else if grace := sp.workerOneShotGraceLocked(); grace < effectiveIdleLimit {
				effectiveIdleLimit = grace
				oneShotRule = true
			}
		}
		cand := workerGCCandidate{
			workerRef:   sp.workerRefLocked(w),
			kind:        w.Kind,
			liveSession: sess, emergency: opts.emergency, idleLimit: effectiveIdleLimit, lastAct: lastAct,
		}
		if idleDur >= effectiveIdleLimit {
			if oneShotRule {
				cand.rule = "oneshot_idle"
				cand.reason = "一次性任务已完成"
			} else {
				cand.rule = "idle"
				cand.reason = "长时间闲置"
			}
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
	out := append(append(tierFault, tierIdle...), tierLRU...)
	if !opts.emergency && len(out) > workerGCMaxPerCycle {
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
	cands := sp.selectWorkerGCCandidatesLocked(live, answered, now)
	if len(cands) == 0 {
		sp.mu.Unlock()
		return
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
	cands := sp.selectWorkerGCCandidatesLocked(live, answered, now)
	sp.mu.Unlock()
	closed := 0
	for _, cand := range cands {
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
	if w.Ended || (w.Status != "idle" && w.Status != "done") {
		return nil, false
	}
	idleDur, _, hasIdle := sp.workerIdleLocked(w, now)
	if !hasIdle {
		return nil, false
	}
	switch cand.rule {
	case "oneshot_idle":
		if !sp.isOneShotGCIdleEligibleLocked(w) {
			return nil, false
		}
		if !cand.emergency {
			effectiveLimit := min(idleLimit, sp.workerOneShotGraceLocked())
			if idleDur < effectiveLimit {
				return nil, false
			}
		}
	case "idle":
		if idleDur < idleLimit {
			return nil, false
		}
	case "lru":
		if idleDur < defaultWorkerGCCapIdle {
			return nil, false
		}
	}
	return w, true
}

func (sp *Super) abortWorkerHibernation(ref workerRef, revert bool, now time.Time) {
	sp.mu.Lock()
	changed := sp.abortWorkerHibernationLocked(ref, revert, now)
	if changed {
		sp.changedLocked()
	}
	hasDB := sp.db != nil
	sp.mu.Unlock()
	if changed && hasDB {
		sp.flush()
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
	w, ok := sp.reverifyCandidateLocked(cand, now)
	if !ok {
		sp.mu.Unlock()
		return false
	}
	if sp.gc.closing == nil {
		sp.gc.closing, sp.gc.closingPane = map[string]*Worker{}, map[string]*Worker{}
	}
	sp.gc.closing[cand.name], sp.gc.closingPane[cand.paneID] = w, w
	ref := sp.workerRefLocked(w)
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
	panes, err := sp.s.herdr.PanesOnMachine(ctx, firstNonEmpty(cand.machine, machineOf(cand.paneID)))
	if err != nil {
		sp.abortWorkerHibernation(ref, false, now)
		return false
	}
	wsCount := 0
	var target *Pane
	for i := range panes {
		if panes[i].WorkspaceID == cand.workspaceID {
			wsCount++
			if panes[i].ID == cand.paneID {
				target = &panes[i]
			}
		}
	}
	if cand.fault && target == nil {
		return sp.finalizeHibernatedWorker(ref, cand.reason, true, now)
	}
	if wsCount != 1 || target == nil || target.AgentStatus == "working" || target.AgentStatus == "waiting" ||
		(!cand.fault && target.AgentStatus != "idle" && target.AgentStatus != "done") {
		return false
	}
	if !sp.workerGCQuiet(ctx, cand) {
		return false
	}

	// Phase 1: re-verify & persist Hibernating=true BEFORE closing workspace.
	sp.mu.Lock()
	w, ok = sp.reverifyCandidateLocked(cand, now)
	if !ok || sp.gc.activity[w.Name].After(cand.lastAct) || !sp.beginWorkerHibernationLocked(w, cand.liveSession, cand.fault) {
		sp.mu.Unlock()
		return false
	}
	ref = sp.workerRefLocked(w)
	sp.changedLocked()
	hasDB := sp.db != nil
	sp.mu.Unlock()
	if hasDB {
		sp.flush()
	}

	// The pane can change while the DB write is in flight. Refresh the
	// activity checks before close, while the GC reservation is still held.
	if !sp.workerGCQuiet(ctx, cand) {
		sp.abortWorkerHibernation(ref, true, now)
		return false
	}
	sp.mu.Lock()
	cur := sp.workerForRefLocked(ref)
	stillClosing := cur != nil && cur.Hibernating && !cur.Stopped && (cand.fault || !cur.Ended) &&
		!sp.gc.activity[cand.name].After(cand.lastAct) && !sp.workerVetoedWithOptsLocked(cand.name, now, cand.emergency)
	sp.mu.Unlock()
	if !stillClosing {
		sp.abortWorkerHibernation(ref, true, now)
		return false
	}

	// Phase 2: close herdr workspace (never deletes worktree or transcript).
	if closeErr := sp.s.herdr.Call(ctx, "workspace.close", map[string]any{"workspace_id": cand.workspaceID}, nil); closeErr != nil && !isHerdrNotFoundErr(closeErr) {
		var he *HerdrError
		sp.abortWorkerHibernation(ref, errors.As(closeErr, &he), now)
		return false
	}
	return sp.finalizeHibernatedWorker(ref, cand.reason, cand.fault, now)
}

func (sp *Super) workerGCQuiet(ctx context.Context, cand workerGCCandidate) bool {
	rr, err := sp.s.herdr.Read(ctx, cand.paneID, "detection", "text", 0)
	if err != nil {
		log.Printf("worker gc: screen read failed for %s (%s): %v", cand.name, cand.paneID, err)
		return false
	}
	if screenHasActiveWork(rr.Text) {
		log.Printf("worker gc: keeping %s awake (active terminal footer)", cand.name)
		return false
	}
	if firstNonEmpty(cand.machine, machineOf(cand.paneID)) == "" {
		switch sp.s.probeLocalPaneWork(ctx, cand.paneID, cand.kind) {
		case localPaneWorkActive:
			log.Printf("worker gc: keeping %s awake (active child process)", cand.name)
			return false
		case localPaneWorkUncertain:
			log.Printf("worker gc: keeping %s awake (local process probe uncertain)", cand.name)
			return false
		}
	}
	return ctx.Err() == nil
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
	var resumeOld *Worker
	var resumeTask, resumeThread string
	if !fault && !sp.workerSendResumeClosed && sp.canAutoResumeWorkerLocked(w) && !sp.workerSendResuming[w.Name] {
		if pending, firstTask, firstThread := sp.pendingQueuedSendTriggersLocked(w.Name); pending > 0 {
			if sp.workerSendResuming == nil {
				sp.workerSendResuming = map[string]bool{}
			}
			sp.workerSendResuming[w.Name] = true
			resumeOld = cloneWorker(w)
			resumeTask, resumeThread = firstTask, firstThread
			sp.workerSendResumeWG.Add(1)
		}
	}
	if !fault && resumeOld == nil && w.ReportAt.IsZero() && w.Status == workerStatusIdle {
		sp.notifyUnreportedWorkerHibernatedLocked(w, reason, lastAct, now)
	}
	// Keep auto-hibernation silent in the main chat timeline (#t27395): mark state dirty
	// and wake SSE so sidebar/drawer reflect the ended resumable worker without chatter.
	sp.changedLocked()
	hasDB := sp.db != nil
	sp.mu.Unlock()

	archived := !fault && resumeOld == nil && strings.TrimSpace(wkCopy.Session) != ""
	if archived {
		sp.archiveWorkerSession(&wkCopy, subs, "hibernated", now)
	}
	log.Printf("worker gc: hibernated %s (reason=%q, archived=%v, fault=%v, pending_resume=%v)", name, reason, archived, fault, resumeOld != nil)
	if hasDB {
		sp.flush()
	}
	if resumeOld != nil {
		go sp.resumeHibernatedWorkerForPendingTriggers(resumeOld, resumeTask, resumeThread, subs, now)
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
	sp.abortWorkerHibernation(r.ref, true, now)
}
