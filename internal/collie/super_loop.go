package collie

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------- run loop

func (sp *Super) Run(ctx context.Context) {
	sp.liveLoopRunning.Store(true)
	defer sp.liveLoopRunning.Store(false)
	// A new build may change the router's instructions: the next session
	// (a handover, a dream, a restart) reads them fresh.
	if err := sp.writeRouterFiles(); err != nil {
		log.Printf("router files: %v", err)
	}
	recoverCtx, cancelRecovery := context.WithTimeout(ctx, 3*time.Second)
	sp.recoverActiveDream(recoverCtx)
	cancelRecovery()
	sp.mu.Lock()
	sp.startingRecoveryPending = true
	sp.resumeRouterRetryLocked()
	sp.mu.Unlock()
	if sp.integrations != nil {
		sp.integrations.Start(ctx)
	}
	if sp.peers != nil {
		sp.peers.Start(ctx)
	}
	if sp.plugins != nil {
		sp.plugins.StartWarmup(ctx)
	}
	tick := time.NewTicker(1500 * time.Millisecond)
	defer tick.Stop()
	save := time.NewTicker(2 * time.Second)
	defer save.Stop()
	walTick := time.NewTicker(walPassiveInterval)
	defer walTick.Stop()
	latestCh, unsubLatest := subscribeLatestTag()
	defer unsubLatest()
	autoUpdWakeCh := sp.ensureAutoUpdateWakeCh()
	autoInterval := autoUpdateCheckInterval
	if autoInterval <= 0 {
		autoInterval = time.Minute
	}
	autoUpdTick := time.NewTicker(autoInterval)
	defer autoUpdTick.Stop()
	if sp.s != nil && !sp.s.node {
		ensureLatestLoop()
	}
	// Only one worker pass can be in flight. The Router and flush do not join
	// it until shutdown. Periodic ticks pick up any work it had to yield.
	var workerDone, notifyDone <-chan struct{}
	var herdrRecovered bool
	runTick := func(startWorkers bool) {
		runTickSafely("router", func() { herdrRecovered = sp.tickRouter(ctx) || herdrRecovered })
		if startWorkers && workerDone == nil && ctx.Err() == nil {
			done := make(chan struct{})
			workerDone = done
			go func(recovered bool) {
				defer close(done)
				runTickSafely("workers", func() { sp.tickWorkers(ctx, recovered) })
			}(herdrRecovered)
			herdrRecovered = false
		}
	}
	runTick(true)
	for {
		select {
		case <-ctx.Done():
			if workerDone != nil {
				<-workerDone
			}
			if notifyDone != nil {
				<-notifyDone
			}
			sp.cancelPendingUpdate(false, false)
			sp.stopRouterDebounceTimer()
			sp.cancelAllWorkerRetries()
			sp.cancelAllWorkerOneShotRetires()
			sp.stopWorkerSendResumes()
			sp.cancelAllWorkerSpawns()
			sp.waitTimerChecks()
			sp.cancelRouterRetry()
			// Abort a running index backfill so shutdown never waits on it and a
			// half-built index is never marked complete.
			sp.stopSearchBackfill()
			if sp.feishuOnboard != nil {
				sp.feishuOnboard.Close()
			}
			if sp.integrations != nil {
				sp.integrations.Stop(3 * time.Second)
			}
			if sp.peers != nil {
				sp.peers.Stop(3 * time.Second)
			}
			if sp.plugins != nil {
				sp.plugins.Stop(2 * time.Second)
			}
			sp.flush()
			snapWaitCtx, snapWaitCancel := context.WithTimeout(context.Background(), 10*time.Second)
			sp.waitMemorySnapshots(snapWaitCtx)
			snapWaitCancel()
			sp.waitDBMaintenance()
			sp.closeReadDB()
			if sp.db != nil {
				_, _ = walCheckpoint(sp.db, "TRUNCATE")
			}
			return
		case <-save.C:
			sp.flush()
			if notifyDone == nil {
				done := make(chan struct{})
				notifyDone = done
				go func() {
					defer close(done)
					runTickSafely("notifications", sp.sendNotifications)
				}()
			}
		case <-workerDone:
			workerDone = nil
		case <-notifyDone:
			notifyDone = nil
		case <-walTick.C:
			now := sp.now()
			if !sp.maybeRunScheduledDBMaintenance(now) {
				sp.startWALCheckpointAsync(now)
			}
		case tag := <-latestCh:
			if sp.s != nil && !sp.s.node {
				sp.s.maybeAutoUpdate(ctx, tag)
			}
		case <-autoUpdWakeCh:
			if sp.s != nil && !sp.s.node {
				sp.s.maybeAutoUpdate(ctx, latestVersion(false))
			}
		case <-autoUpdTick.C:
			if sp.s != nil && !sp.s.node {
				sp.s.maybeAutoUpdate(ctx, latestVersion(false))
			}
			if sp.plugins != nil && sp.plugins.hasDeferredSafeAutoUpdate() && !sp.hasActiveWorkers() {
				sp.plugins.WakeAutoUpdate()
			}
		case <-sp.routerWakeCh:
			runTick(false)
		case <-tick.C:
			runTick(true)
		}
	}
}

func runTickSafely(phase string, run func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("super %s tick panic: %v", phase, r)
		}
	}()
	run()
}

const (
	workerStartGrace              = 8 * time.Second
	workerMissThreshold           = 3
	workerTickBudget              = 4 * time.Second
	workerTickListBudget          = 2 * time.Second
	workerRecoveryListBudget      = 750 * time.Millisecond
	workerSendProbeBudget         = 750 * time.Millisecond
	workerProbeBudget             = 2 * time.Second
	remoteWorkerProbeBudget       = 6 * time.Second
	workerProbeExpiredLogInterval = 30 * time.Second
	workerTickProbeLimit          = 16
	slowWorkerProbe               = 500 * time.Millisecond
)

func isRemoteWorkerTarget(w *Worker, paneID string) bool {
	return workerMachineID(w) != "" || (paneID != "" && !isHubLocalPane(paneID))
}

func (sp *Super) logWorkerProbeExpired(ref workerRef, paneID, stage string, elapsed time.Duration, now time.Time) {
	if sp == nil || ref.name == "" {
		return
	}
	sp.mu.Lock()
	w := sp.activeWorkerForRefLocked(ref)
	if w == nil || sp.workerStopLocked(w) != nil {
		sp.mu.Unlock()
		return
	}
	if sp.workerProbeExpiredAt == nil {
		sp.workerProbeExpiredAt = map[string]map[string]time.Time{}
	}
	stages := sp.workerProbeExpiredAt[ref.name]
	if stages == nil {
		stages = map[string]time.Time{}
		sp.workerProbeExpiredAt[ref.name] = stages
	}
	if last := stages[stage]; !last.IsZero() && !now.Before(last) && now.Sub(last) < workerProbeExpiredLogInterval {
		sp.mu.Unlock()
		return
	}
	stages[stage] = now
	sp.mu.Unlock()
	log.Printf("worker %s: %s probe expired after %s (pane=%s)", ref.name, stage, elapsed.Round(time.Millisecond), paneID)
}

type superTickStats struct {
	priorityDeliveries atomic.Uint64
	probeYields        atomic.Uint64
	slowProbes         atomic.Uint64
	slowProbeNanos     atomic.Uint64
}

type liveAgent struct {
	Name          string
	Pane          string
	Workspace     string
	Status        string
	Ready         bool
	Kind          string
	Session       string
	TerminalTitle string
	LaunchPending bool
	cwd           string
}

var uuidRe = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// sessionID is what an agent's conversation is resumed by. herdr gives some
// (Codex) as the path of their log, whose name ends in the id.
func sessionID(kind, value string) string {
	if kind != "path" {
		return value
	}
	ids := uuidRe.FindAllString(filepath.Base(value), -1)
	if len(ids) == 0 {
		return ""
	}
	return ids[len(ids)-1]
}

func (sp *Super) liveAgents(ctx context.Context) (map[string]liveAgent, bool) {
	live, _, ok := sp.liveAgentsWithStatus(ctx)
	return live, ok
}

func (sp *Super) liveAgentsWithStatus(ctx context.Context) (map[string]liveAgent, map[string]bool, bool) {
	live, _, answered, ok := sp.liveSnapshot(ctx)
	return live, answered, ok
}

func (sp *Super) liveSnapshot(ctx context.Context) (map[string]liveAgent, map[string]liveAgent, map[string]bool, bool) {
	live, byPane, _, answered, ok := sp.liveSnapshotWithRouters(ctx)
	return live, byPane, answered, ok
}

func (sp *Super) liveSnapshotWithRouters(ctx context.Context) (map[string]liveAgent, map[string]liveAgent, []liveAgent, map[string]bool, bool) {
	if sp.s == nil || sp.s.herdr == nil {
		return nil, nil, nil, nil, false
	}
	list, answered, err := sp.s.herdr.AgentsWithStatus(ctx)
	if err != nil {
		return nil, nil, nil, answered, false
	}
	m, byPane, routerCandidates := sp.liveAgentsFromList(ctx, list)
	return m, byPane, routerCandidates, answered, true
}

func (sp *Super) liveAgentsFromList(_ context.Context, list []Agent) (map[string]liveAgent, map[string]liveAgent, []liveAgent) {
	sp.s.recordLiveHerdrSessions(list)
	live, byPane, candidates := indexLiveAgents(list, func(a liveAgent) liveAgent { return sp.resolveLiveSession(a, true) })
	sp.selectLiveRouter(live, candidates)
	sp.recordLiveDigest(live, byPane)
	return live, byPane, candidates
}

func computeAllLiveDigest(live, byPane map[string]liveAgent) [16]byte {
	h := sha256.New()
	writeAgent := func(prefix, key string, a liveAgent) {
		h.Write([]byte(prefix))
		h.Write([]byte(key))
		h.Write([]byte{0})
		h.Write([]byte(a.Name))
		h.Write([]byte{0})
		h.Write([]byte(a.Pane))
		h.Write([]byte{0})
		h.Write([]byte(a.Workspace))
		h.Write([]byte{0})
		h.Write([]byte(a.Status))
		h.Write([]byte{0})
		h.Write([]byte(a.Kind))
		h.Write([]byte{0})
		h.Write([]byte(a.Session))
		h.Write([]byte{0})
		if a.Ready {
			h.Write([]byte{'1'})
		} else {
			h.Write([]byte{'0'})
		}
		if a.LaunchPending {
			h.Write([]byte{'1'})
		} else {
			h.Write([]byte{'0'})
		}
		h.Write([]byte{0})
		h.Write([]byte(a.TerminalTitle))
		h.Write([]byte{'\n'})
	}
	if len(live) > 0 {
		keys := make([]string, 0, len(live))
		for k := range live {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			writeAgent("L:", k, live[k])
		}
	}
	if len(byPane) > 0 {
		keys := make([]string, 0, len(byPane))
		for k := range byPane {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			writeAgent("P:", k, byPane[k])
		}
	}
	var out [16]byte
	copy(out[:], h.Sum(nil)[:16])
	return out
}

func (sp *Super) currentLiveDigestGen() uint64 {
	if sp == nil {
		return 0
	}
	sp.liveMu.Lock()
	gen := sp.liveDigestGen
	sp.liveMu.Unlock()
	return gen
}

func (sp *Super) recordLiveDigest(live, byPane map[string]liveAgent) [16]byte {
	return sp.recordLiveDigestAt(live, byPane, sp.now(), 0, false)
}

func (sp *Super) recordLiveDigestAt(live, byPane map[string]liveAgent, at time.Time, expectedGen uint64, checkGen bool) [16]byte {
	digest := computeAllLiveDigest(live, byPane)
	if sp == nil {
		return digest
	}
	lr, alive := live[routerName]
	sp.liveMu.Lock()
	if checkGen && sp.liveDigestGen != expectedGen {
		sp.liveMu.Unlock()
		return digest
	}
	sp.lastLiveDigest = digest
	sp.lastRouterAlive = alive
	sp.lastRouterStatus = lr.Status
	sp.lastRouterPane = lr.Pane
	sp.lastRouterSession = lr.Session
	sp.lastRouterKind = lr.Kind
	sp.lastLiveAt = at
	sp.hasLastLive = true
	sp.liveDigestGen++
	sp.liveMu.Unlock()
	return digest
}

// syncRouterLiveDigest keeps router live status aligned between tickRouter and
// the full fleet digest so router status transitions invalidate stale 304
// caches immediately even without an SSE subscriber.
func (sp *Super) syncRouterLiveDigest(router liveAgent, alive bool) {
	if sp == nil {
		return
	}
	sp.liveMu.Lock()
	defer sp.liveMu.Unlock()
	changed := sp.lastRouterAlive != alive || sp.lastRouterStatus != router.Status ||
		(alive && (sp.lastRouterPane != router.Pane || sp.lastRouterSession != router.Session || sp.lastRouterKind != router.Kind))
	if changed {
		sp.lastRouterAlive = alive
		sp.lastRouterStatus = router.Status
		sp.lastRouterPane = router.Pane
		sp.lastRouterSession = router.Session
		sp.lastRouterKind = router.Kind
		sp.hasLastLive = false
		sp.liveDigestGen++
	}
}

func (sp *Super) recordTickWorkersLiveDigest(list []Agent, probedByPane map[string]liveAgent, snapAt time.Time, expectedGen uint64) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return
	}
	h := sp.s.herdr
	live, byPane, candidates := indexLiveAgents(list, func(a liveAgent) liveAgent {
		if p, ok := probedByPane[a.Pane]; ok && p.Pane == a.Pane {
			if p.Status != "" {
				a.Status = p.Status
			}
			if p.Session != "" {
				a.Session = p.Session
			}
		}
		a.Status = h.cachedScreenStatus(a.Pane, a.Status, a.Kind)
		return sp.resolveLiveSession(a, false)
	})
	for pane, a := range byPane {
		if a.Name == "" {
			if st := h.cachedScreenStatus(a.Pane, a.Status, a.Kind); st != a.Status {
				a.Status = st
				byPane[pane] = a
			}
		}
	}
	sp.selectLiveRouter(live, candidates)
	sp.recordLiveDigestAt(live, byPane, snapAt, expectedGen, true)
}

func (sp *Super) freshLiveDigest(now time.Time, maxAge time.Duration) ([16]byte, bool) {
	digest, _, _, ok := sp.freshLiveDigestWithRouter(now, maxAge)
	return digest, ok
}

func (sp *Super) freshLiveDigestWithRouter(now time.Time, maxAge time.Duration) ([16]byte, bool, string, bool) {
	if sp == nil {
		return [16]byte{}, false, "", false
	}
	sp.liveMu.Lock()
	defer sp.liveMu.Unlock()
	if !sp.hasLastLive {
		return [16]byte{}, false, "", false
	}
	if maxAge > 0 && (now.Sub(sp.lastLiveAt) >= maxAge || now.Before(sp.lastLiveAt)) {
		return [16]byte{}, false, "", false
	}
	return sp.lastLiveDigest, sp.lastRouterAlive, sp.lastRouterStatus, true
}

func indexLiveAgents(list []Agent, resolve func(liveAgent) liveAgent) (map[string]liveAgent, map[string]liveAgent, []liveAgent) {
	live := make(map[string]liveAgent, len(list))
	byPane := make(map[string]liveAgent, len(list))
	var candidates []liveAgent
	for _, a := range list {
		la := liveAgent{
			Name:          deref(a.Name),
			Pane:          a.PaneID,
			Workspace:     a.WorkspaceID,
			Status:        a.AgentStatus,
			Ready:         a.Ready,
			Kind:          deref(a.Agent),
			TerminalTitle: a.TerminalTitle,
			LaunchPending: a.LaunchPending,
			cwd:           deref(a.Cwd),
		}
		// Router and Dream are strictly Hub-local system sessions.
		if isHubSystemName(la.Name) && !isHubLocalPane(la.Pane) {
			continue
		}
		if a.Session != nil {
			la.Session = sessionID(a.Session.Kind, a.Session.Value)
		}
		if resolve != nil && la.Name != "" {
			la = resolve(la)
		}
		if la.Pane != "" {
			byPane[la.Pane] = la
		}
		if la.Name == routerName {
			candidates = append(candidates, la)
		} else if la.Name != "" {
			live[la.Name] = la
		}
	}
	return live, byPane, candidates
}

func (sp *Super) resolveLiveSession(a liveAgent, waitForTitles bool) liveAgent {
	if a.Session != "" || a.Pane == "" || a.Kind == "" || a.Name == "" {
		return a
	}
	local, machine := split(a.Pane)
	if machine != "" {
		a.Session = sp.s.machineTitles(machine, waitForTitles)[local].Session
		return a
	}
	if waitForTitles && a.Kind != "claude" {
		a.Session = sp.s.machineTitles("", true)[local].Session
		if a.Session != "" || a.Kind == "agy" || a.Kind == "antigravity" {
			return a
		}
	}
	switch a.Kind {
	case "claude":
		if path, _ := sp.s.findTranscript(a.Kind, "", "", local, a.cwd); path != "" {
			a.Session = claudeSessionID(path)
		}
	case "codex":
		if !waitForTitles {
			a.Session, _ = sp.s.codexSessionFromAgentTitle(Agent{PaneID: local, TerminalTitle: a.TerminalTitle, Cwd: &a.cwd})
		}
		if a.Session == "" {
			if path, _ := sp.s.findTranscript(a.Kind, "", "", local, a.cwd); path != "" {
				a.Session = codexSessionID(path)
			}
		}
	case "agy", "antigravity":
		if path, _ := sp.s.findTranscript("agy", "", "", local, a.cwd); path != "" {
			a.Session = filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
		}
	default:
		if meta, ok := readACPPaneMeta(sp.s.bridgeTranscriptDir(a.Kind), local); ok {
			a.Session = meta.SessionID
		}
	}
	return a
}

func (sp *Super) selectLiveRouter(live map[string]liveAgent, candidates []liveAgent) {
	if len(candidates) == 1 {
		live[routerName] = candidates[0]
	} else if len(candidates) > 1 {
		winner, _ := sp.partitionRouterCandidates(candidates)
		if winner.Pane != "" {
			live[routerName] = winner
			sp.s.herdr.Remember(winner.Pane, routerName)
		}
	}
}

func (sp *Super) routerTickSnapshot(ctx context.Context) (map[string]liveAgent, []liveAgent, bool) {
	if sp.s == nil || sp.s.herdr == nil {
		return nil, nil, false
	}
	list, _, err := sp.s.herdr.listAgents(ctx, true, false)
	if err != nil {
		return nil, nil, false
	}
	sp.s.recordLiveSessionIDs(list, false)
	all, _, candidates := indexLiveAgents(list, nil)
	live := make(map[string]liveAgent, 2)
	for i, a := range candidates {
		a.Status = sp.s.herdr.screenStatus(ctx, a.Pane, a.Status, a.Kind)
		candidates[i] = sp.resolveLiveSession(a, false)
	}
	if a, ok := all[dreamName]; ok {
		a.Status = sp.s.herdr.screenStatus(ctx, a.Pane, a.Status, a.Kind)
		live[dreamName] = sp.resolveLiveSession(a, false)
	}
	sp.selectLiveRouter(live, candidates)
	return live, candidates, ctx.Err() == nil
}

// partitionRouterCandidates selects the canonical router winner among multiple
// local router panes, demoting already-handed-over and stale handover panes so
// duplicate router panes never hijack routing. Must be called WITHOUT sp.mu.
func (sp *Super) partitionRouterCandidates(candidates []liveAgent) (winner liveAgent, obsolete []liveAgent) {
	if len(candidates) == 0 {
		return liveAgent{}, nil
	}
	ended := make([]bool, len(candidates))
	for i, c := range candidates {
		if c.Session != "" && sp.isEndedRouterSession(c.Kind, c.Session) {
			ended[i] = true
		}
	}

	sp.mu.Lock()
	var hCopy *handover
	if sp.handover != nil {
		cp := *sp.handover
		hCopy = &cp
	}
	needPersistedHandover := hCopy == nil && (!sp.activeHandoverLoaded || sp.activeHandoverPresent)
	var canonCopy *routerCanonicalState
	if c := sp.routerCanonicalLocked(); c != nil {
		cp := *c
		canonCopy = &cp
	}
	verified := make(map[string]bool, len(sp.bypassVerified))
	for k, v := range sp.bypassVerified {
		verified[k] = v
	}
	sp.mu.Unlock()

	if needPersistedHandover {
		if hm, ok := sp.maybeLoadActiveHandover(); ok {
			hCopy = hm.toHandover()
		}
	}

	bestIdx := -1
	bestScore := -1
	for i, c := range candidates {
		if ended[i] {
			continue
		}
		score := 1000
		if hCopy == nil || !hCopy.matchesPaneOrSession(c.Pane, c.Kind, c.Session) {
			score += 500
		}
		if canonCopy != nil {
			if canonCopy.PaneID != "" && c.Pane == canonCopy.PaneID {
				score += 200
			}
			if canonCopy.Session != "" && c.Session != "" && c.Session == canonCopy.Session {
				score += 150
			}
		}
		if verified[c.Pane] {
			score += 80
		}
		if c.Ready {
			score += 20
		}
		if c.Status != "" && c.Status != "unknown" {
			score += 10
		}
		score += i
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}

	if bestIdx >= 0 {
		winner = candidates[bestIdx]
	}
	for i, c := range candidates {
		if i == bestIdx {
			continue
		}
		obsolete = append(obsolete, c)
	}
	return winner, obsolete
}

// reconcileRouterHandoverAndDuplicates resolves duplicate local router panes,
// cleans up obsolete handover markers across Hub restarts, and keeps persisted
// canonical router state aligned with the active healthy router.
func (sp *Super) reconcileRouterHandoverAndDuplicates(ctx context.Context, live map[string]liveAgent, routerCandidates []liveAgent, localOK bool, now time.Time) {
	if sp == nil || !localOK || sp.WorkerRecoveryBlocked() {
		return
	}
	if len(routerCandidates) > 1 {
		winner, obsolete := sp.partitionRouterCandidates(routerCandidates)
		if winner.Pane != "" {
			live[routerName] = winner
			if sp.s != nil && sp.s.herdr != nil {
				sp.s.herdr.Remember(winner.Pane, routerName)
			}
		} else {
			delete(live, routerName)
		}
		for _, dup := range obsolete {
			if dup.Pane == "" || dup.Pane == winner.Pane {
				continue
			}
			sp.closeRouterPaneOnly(ctx, dup.Pane, winner.Pane)
			log.Printf("router dedup: retired obsolete duplicate router pane=%s session=%s (canonical pane=%s session=%s)", dup.Pane, dup.Session, winner.Pane, winner.Session)
		}
	}

	sp.mu.Lock()
	var hCopy *handover
	if sp.handover != nil {
		cp := *sp.handover
		hCopy = &cp
	}
	needPersistedHandover := hCopy == nil && (!sp.activeHandoverLoaded || sp.activeHandoverPresent)
	launching := sp.routerLaunching
	dreaming := sp.dream != nil
	fresh := sp.routerFresh
	var canonCopy *routerCanonicalState
	if c := sp.routerCanonicalLocked(); c != nil {
		cp := *c
		canonCopy = &cp
	}
	sp.mu.Unlock()

	// Pick up a persisted active_handover marker if present in SQLite (e.g. after Hub restart).
	if needPersistedHandover {
		if hm, ok := sp.maybeLoadActiveHandover(); ok {
			restored := hm.toHandover()
			if ra, alive := live[routerName]; alive && !restored.matchesPaneOrSession(ra.Pane, ra.Kind, ra.Session) && !sp.isEndedRouterSession(ra.Kind, ra.Session) {
				sp.retireSupersededHandover(ctx, restored, ra, now)
				return
			}
			sp.mu.Lock()
			if sp.handover == nil {
				sp.handover = restored
			}
			cp := *sp.handover
			hCopy = &cp
			sp.mu.Unlock()
		}
	}

	ra, alive := live[routerName]
	if hCopy != nil {
		if alive {
			if !hCopy.matchesPaneOrSession(ra.Pane, ra.Kind, ra.Session) &&
				((hCopy.pane != "" && ra.Pane != "" && ra.Pane != hCopy.pane) || (hCopy.session != "" && ra.Session != "" && ra.Session != hCopy.session)) &&
				!sp.isEndedRouterSession(ra.Kind, ra.Session) {
				sp.retireSupersededHandover(ctx, hCopy, ra, now)
			}
		} else if !launching && !dreaming {
			// The old router pane undergoing handover is already gone (e.g. closed
			// during a Hub restart): archive its session and clear the handover guard
			// so a fresh canonical router can launch cleanly without wedging.
			if hCopy.session != "" && sp.s != nil && !sp.isEndedRouterSession(hCopy.kind, hCopy.session) {
				endedAt := now
				if endedAt.IsZero() {
					endedAt = time.Now()
				}
				hAt := hCopy.at
				if hAt.IsZero() {
					hAt = endedAt
				}
				sp.s.remember(&Ended{
					Kind:    hCopy.kind,
					Cwd:     sp.routerDir(),
					Name:    routerName,
					Session: hCopy.session,
					Ended:   endedAt,
					Title:   "Collie · 交接前的会话（" + hAt.Format("01-02 15:04") + "）",
				})
			}
			if hCopy.pane != "" {
				sp.closeRouterPaneOnly(ctx, hCopy.pane, "")
			}
			sp.mu.Lock()
			if sp.handover != nil && sp.handover.matchesPaneOrSession(hCopy.pane, hCopy.kind, hCopy.session) {
				sp.setRouterKVLocked(activeHandoverKVKey, "")
				sp.handover = nil
			}
			sp.routerUsage = ctxUsage{}
			sp.routerPrevUnflushed = nil
			sp.resetRouterBaselineLocked(true)
			sp.routerLaunchAt = time.Time{}
			sp.notifyPendingUpdateWakeLocked()
			sp.mu.Unlock()
			sp.flush()
			log.Printf("handover: cleared orphaned handover for gone pane=%s session=%s", hCopy.pane, hCopy.session)
		}
		return
	}

	if alive && !fresh && ra.Session != "" && sp.isEndedRouterSession(ra.Kind, ra.Session) && canonCopy != nil &&
		((canonCopy.Session != "" && canonCopy.Session != ra.Session) || (canonCopy.PaneID != "" && canonCopy.PaneID != ra.Pane)) {
		// An already-handed-over router pane superseded by a newer canonical router
		// reappeared alone (e.g. herdr restored an old pane after restart): retire it
		// so a fresh canonical session starts instead of resurrecting the old one.
		sp.closeRouterPaneOnly(ctx, ra.Pane, "")
		delete(live, routerName)
		log.Printf("router recovery: retired superseded ended router pane=%s session=%s (canonical pane=%s session=%s)", ra.Pane, ra.Session, canonCopy.PaneID, canonCopy.Session)
		return
	}

	if alive && !launching {
		sp.mu.Lock()
		if !sp.routerLaunching && !sp.handoverBusyLocked() {
			sp.observeCanonicalRouterLocked(ra, now)
		}
		sp.mu.Unlock()
	}
}

type tickFinishedWorker struct {
	worker        workerObservation
	blocked       bool
	settledStatus string
	errorOnly     bool
	syncStatus    bool
}

type tickWorkerAckCheck struct {
	worker workerObservation
	ack    pendingWorkerDelivery
	a      liveAgent
}

type tickNoAgentCheck struct {
	worker workerObservation
	a      liveAgent
	since  time.Time
}

type tickGoneArchive struct {
	ref  workerRef
	wk   Worker
	subs []string
}

type tickStaleWorkingCheck struct {
	worker   workerObservation
	a        liveAgent
	mark     workerStaleWorkingMark
	retryGen uint64
	sentAt   time.Time
	inFlight bool
	hasTimer bool
}

// tickPlan carries the immutable/owned work items computed under Super.mu during
// Phase 1 so subsequent phases execute herdr/file I/O strictly outside the lock.
type tickPlan struct {
	paused                   bool
	askPermissions           bool
	herdrRecovered           bool
	wakeRouterAfterHerdr     bool
	blockedRouterPane        string
	blockedRouterKind        string
	rememberPanes            []workerRef
	fin                      []tickFinishedWorker
	staleWorkingChecks       []tickStaleWorkingCheck
	goneArchives             []tickGoneArchive
	noAgentChecks            []tickNoAgentCheck
	trustWorkers             []workerObservation
	blockedAuthWorkers       []workerObservation
	blockedSurfaceWorkers    []workerObservation
	blockedQuotaErrorWorkers []workerObservation
	reconcile                []gcReconcile
	pendingAcks              []tickWorkerAckCheck
	startingChecks           []workerRef
	deliveries               map[string][]*Trigger
	workerDeliveries         map[string]workerRef
}

func (sp *Super) tick(parent context.Context) {
	recovered := sp.tickRouter(parent)
	sp.tickWorkers(parent, recovered)
}

func (sp *Super) tickRouter(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	live, candidates, localOK := sp.routerTickSnapshot(ctx)
	if !localOK {
		sp.mu.Lock()
		sp.herdrWasDown = true
		sp.mu.Unlock()
		return false
	}
	now := sp.now()
	sp.reconcileRouterHandoverAndDuplicates(ctx, live, candidates, localOK, now)
	router, alive := live[routerName]
	sp.syncRouterLiveDigest(router, alive)
	sp.recoverRouterDelivery(ctx, router, alive, localOK)
	sp.reconcileRouterPresence(ctx, live, localOK, now)

	plan := tickPlan{}
	sp.mu.Lock()
	plan.paused = sp.st.Settings.Paused
	plan.askPermissions = sp.st.Settings.AskPermissions
	herdrRecovered := sp.herdrWasDown
	if herdrRecovered {
		sp.herdrWasDown = false
		sp.routerLaunchAt = time.Time{}
		sp.bypassVerified = nil
		sp.bypassVerifiedPID = nil
		sp.bypassCheckedAt = nil
		log.Printf("super: local herdr reconnected")
	}
	if sp.s != nil && sp.s.herdr != nil {
		if epoch := sp.s.herdr.localReconnectEpoch(); epoch != sp.lastHerdrReconnectEpoch {
			sp.lastHerdrReconnectEpoch = epoch
			sp.bypassVerified = nil
			sp.bypassVerifiedPID = nil
			sp.bypassCheckedAt = nil
			log.Printf("super: local herdr reconnect epoch advanced (%d); re-verifying bypass flags", epoch)
		}
	}
	dueChecks := sp.fireDueTimersLocked(now)
	sp.routeQueuedTriggersLocked(&plan)
	sp.captureRouterPresenceLocked(live, localOK, herdrRecovered, now, &plan)
	sp.mu.Unlock()
	sp.startDueTimerChecks(parent, dueChecks)

	sp.processBlockedRouterPane(ctx, live, &plan, now)
	if plan.paused {
		return herdrRecovered
	}
	if plan.wakeRouterAfterHerdr && !sp.handingOver() && !sp.dreaming() && !sp.isHubUpdating() {
		sp.ensureRouter(ctx)
	}
	if !plan.askPermissions && !sp.handingOver() && !sp.dreaming() && !sp.isHubUpdating() && sp.reconcileLiveBypassFlags(ctx, live, localOK, now) {
		delete(live, routerName)
		sp.syncRouterLiveDigest(liveAgent{}, false)
	}
	routerStale := sp.detectRouterStaleWorking(ctx, live, now)
	if !sp.verifyRouterPendingAck(ctx, live, routerStale, now) {
		if a, ok := live[routerName]; ok && routerAtIdleBoundary(a.Status, routerStale) {
			sp.routerSettled(ctx, a.Pane)
			if len(plan.deliveries[routerName]) > 0 && !sp.handingOver() && !sp.dreaming() && !sp.isHubUpdating() {
				sp.refreshRouterUsage(ctx, a, now)
			}
		}
		sp.dispatchRouterTick(parent, ctx, live, plan.deliveries[routerName], routerStale, now)
	}
	sp.finalizeRouterTick(ctx, live, &plan, routerStale, now)
	return herdrRecovered
}

// snapshotTickState plans worker reconciliation and routing under Super.mu.
// Worker observations are checked again at each I/O commit.
func (sp *Super) snapshotTickState(live, liveByPane map[string]liveAgent, answered map[string]bool, localOK bool, snapAt, now time.Time) tickPlan {
	sp.mu.Lock()
	defer sp.mu.Unlock()

	plan := tickPlan{paused: sp.st.Settings.Paused, askPermissions: sp.st.Settings.AskPermissions}
	sp.reconcileWorkersTickLocked(live, liveByPane, answered, snapAt, now, &plan)
	sp.routeQueuedTriggersLocked(&plan)
	return plan
}

func (sp *Super) tickWorkers(parent context.Context, herdrRecovered bool) {
	if parent.Err() != nil {
		return
	}
	defer sp.scanQueueTimeouts()
	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	// Reserve a slice for restoring starting workers before ordinary startup
	// checks see their pre-restart bindings.
	if sp.hasStartingRecoveryPending() {
		rctx, cancelRecovery := context.WithTimeout(parent, workerTickBudget)
		probeAt := time.Now()
		sp.recoverStartingWorkersBatch(rctx, workerTickProbeLimit)
		cancelRecovery()
		sp.recordWorkerProbe(probeAt)
	}
	snapAt := sp.now()
	liveGenBefore := sp.currentLiveDigestGen()
	listCtx, cancelList := context.WithTimeout(parent, workerTickListBudget)
	probeAt := time.Now()
	list, answered, err := sp.s.herdr.listAgents(listCtx, false, false)
	listTimedOut := probeExpired(listCtx)
	cancelList()
	sp.recordWorkerProbe(probeAt)
	if listTimedOut && parent.Err() == nil {
		sp.recordWorkerProbeYield()
	}
	if err != nil {
		return
	}
	// Discovery can return a partial fleet. Its timeout must still leave a
	// full slice for workers on machines that answered.
	ctx, cancel := context.WithTimeout(parent, workerTickBudget)
	defer cancel()
	deadline, _ := ctx.Deadline()
	live, byPane, _ := indexLiveAgents(list, nil)
	now := sp.now()
	sp.mu.Lock()
	plan := tickPlan{}
	sp.routeQueuedTriggersLocked(&plan)
	names := make([]string, 0, len(sp.st.Workers)+len(plan.deliveries))
	isRemote := make(map[string]bool, len(sp.st.Workers)+len(plan.deliveries))
	for name, w := range sp.st.Workers {
		if w == nil || w.Stopped || !answered[workerMachineID(w)] || sp.isQuarantinedWorkerLocked(w) {
			continue
		}
		a, alive := workerTickAgent(name, w.PaneID, live, byPane)
		canRestore := w.Ended && workerCanRestorePane(w) && alive
		if !w.Ended || w.Hibernating || canRestore || len(plan.deliveries[name]) != 0 {
			names = append(names, name)
			isRemote[name] = isRemoteWorkerTarget(w, firstNonEmpty(w.PaneID, a.Pane))
		}
	}
	for name := range plan.deliveries {
		if name != routerName && sp.st.Workers[name] == nil {
			a, _ := workerTickAgent(name, "", live, byPane)
			if !listTimedOut || a.Pane != "" {
				names = append(names, name)
				if a.Pane != "" {
					isRemote[name] = !isHubLocalPane(a.Pane)
				}
			}
		}
	}
	sp.mu.Unlock()

	slices.Sort(names)
	start := sort.Search(len(names), func(i int) bool { return names[i] > sp.workerTickCursor })
	yielded := false
	for i := range names {
		// Give each admitted worker a full probe budget so one following
		// several slow workers gets time to complete its probes.
		if i >= workerTickProbeLimit || probeExpired(ctx) || (i > 0 && time.Until(deadline) < workerProbeBudget) {
			if parent.Err() == nil {
				sp.recordWorkerProbeYield()
			}
			yielded = true
			break
		}
		name := names[(start+i)%len(names)]
		sp.workerTickCursor = name
		probeParent, probeBudget := ctx, workerProbeBudget
		if isRemote[name] {
			probeParent, probeBudget = parent, remoteWorkerProbeBudget
		}
		probeAt := time.Now()
		probeCtx, cancelProbe := context.WithTimeout(probeParent, probeBudget)
		sp.tickWorker(parent, probeCtx, name, live, byPane, answered, plan.deliveries[name], herdrRecovered, snapAt, now)
		cancelProbe()
		sp.recordWorkerProbe(probeAt)
	}
	if !listTimedOut && !yielded && parent.Err() == nil && ctx.Err() == nil {
		sp.recordTickWorkersLiveDigest(list, byPane, snapAt, liveGenBefore)
	}
	sp.mu.Lock()
	paused := sp.st.Settings.Paused
	sp.mu.Unlock()
	if !paused && parent.Err() == nil {
		sp.checkRoutines(parent, nil, false)
		sp.maybeRunWorkerGC(parent, live, answered, now)
		sp.maybeRunMemGuard(parent, live, answered, now)
	}
}

func (sp *Super) tickWorker(parent, ctx context.Context, name string, live, byPane map[string]liveAgent, answered map[string]bool, list []*Trigger, herdrRecovered bool, snapAt, now time.Time) {
	tickStart := time.Now()
	sp.mu.Lock()
	w := sp.st.Workers[name]
	var ref workerRef
	if w != nil {
		if !answered[workerMachineID(w)] || sp.isQuarantinedWorkerLocked(w) || sp.workerStopLocked(w) != nil {
			sp.mu.Unlock()
			return
		}
		ref = sp.workerRefLocked(w)
	}
	sp.mu.Unlock()

	a, alive := workerTickAgent(name, ref.paneID, live, byPane)
	if alive {
		a.Status = sp.s.herdr.screenStatus(ctx, a.Pane, a.Status, a.Kind)
		a = sp.resolveLiveSession(a, false)
		if probeExpired(ctx) {
			if !probeExpired(parent) {
				sp.logWorkerProbeExpired(ref, a.Pane, "screen_status", time.Since(tickStart), sp.now())
			}
			return
		}
		live[name], byPane[a.Pane] = a, a
	}

	sp.mu.Lock()
	w = sp.st.Workers[name]
	if probeExpired(ctx) || (ref.generation == 0 && w != nil) || (ref.generation != 0 && sp.workerForRefLocked(ref) == nil) {
		expired := probeExpired(ctx) && !probeExpired(parent)
		paneID := firstNonEmpty(a.Pane, ref.paneID)
		sp.mu.Unlock()
		if expired {
			sp.logWorkerProbeExpired(ref, paneID, "reconcile", time.Since(tickStart), sp.now())
		}
		return
	}
	plan := tickPlan{paused: sp.st.Settings.Paused, askPermissions: sp.st.Settings.AskPermissions, herdrRecovered: herdrRecovered}
	sp.reconcileWorkerTickLocked(w, live, byPane, answered, snapAt, now, &plan)
	if w != nil && w.Ended {
		// Only a pane accepted by reconciliation can restore an ended worker.
		delete(live, name)
	}
	// Starting workers with a pane also need the startup watchdog if herdr
	// still sees an empty shell or a CLI that has not become interactive.
	ref = sp.workerRefLocked(w)
	if !plan.paused && w != nil && w.Status == workerStatusStarting && !sp.isWorkerSlotWaitingLocked(w) && len(plan.startingChecks) == 0 && !w.CreatedAt.IsZero() {
		startAt := w.CreatedAt
		if acq := sp.workerSlotAcquiredAt[w.Name]; !acq.IsZero() && acq.After(startAt) {
			startAt = acq
		}
		if now.Sub(startAt) >= sp.startupSoftTimeout() {
			plan.startingChecks = append(plan.startingChecks, ref)
		}
	}
	sp.mu.Unlock()

	sp.processBlockedWorkersAt(ctx, &plan, now, true)
	if probeExpired(ctx) {
		sp.finishExpiredTickLocalWork(&plan, now)
		if !probeExpired(parent) {
			sp.logWorkerProbeExpired(ref, firstNonEmpty(a.Pane, ref.paneID), "blocked", time.Since(tickStart), sp.now())
		}
		return
	}
	sp.runWorkerTickIO(ctx, live, &plan, now)
	if probeExpired(ctx) {
		if !probeExpired(parent) {
			stage := "tick_io"
			if len(plan.fin) > 0 {
				stage = "settled"
			}
			sp.logWorkerProbeExpired(ref, firstNonEmpty(a.Pane, ref.paneID), stage, time.Since(tickStart), sp.now())
		}
		return
	}
	if plan.paused {
		return
	}
	a, alive = live[name]
	if !plan.askPermissions && !sp.handingOver() && !sp.dreaming() && !sp.isHubUpdating() && alive {
		sp.reconcileBypassFlags(ctx, parent, map[string]liveAgent{name: a}, false, now)
	}
	if len(list) != 0 && ctx.Err() == nil {
		sp.dispatchWorkerTick(parent, ctx, name, list, ref, a, alive)
	}
	sp.mu.Lock()
	w = sp.activeWorkerForRefLocked(ref)
	if w == nil || w.Status != workerStatusWorking || ctx.Err() != nil {
		sp.mu.Unlock()
		return
	}
	obs := sp.observeWorkerLocked(w)
	stall := time.Duration(sp.st.Settings.StallMinutes) * time.Minute
	sp.mu.Unlock()
	sp.watchWorkerAt(ctx, obs, a, stall, now, true)
	if probeExpired(ctx) && !probeExpired(parent) {
		sp.logWorkerProbeExpired(ref, firstNonEmpty(a.Pane, ref.paneID), "watchdog", time.Since(tickStart), sp.now())
	}
}

func workerTickAgent(name, paneID string, live, byPane map[string]liveAgent) (liveAgent, bool) {
	if a, ok := byPane[paneID]; ok && (a.Name == "" || herdrNameMatches(a.Name, name)) {
		return a, true
	}
	if a, ok := live[name]; ok {
		return a, true
	}
	if folded := herdrAgentName(name); folded != name {
		if a, ok := live[folded]; ok {
			return a, true
		}
	}
	return liveAgent{}, false
}

func (sp *Super) recordWorkerProbe(start time.Time) {
	if elapsed := time.Since(start); elapsed >= slowWorkerProbe {
		sp.tickStats.slowProbeNanos.Add(uint64(elapsed))
		if count := sp.tickStats.slowProbes.Add(1); count == 1 || count&(count-1) == 0 {
			log.Printf("super worker tick slow: elapsed=%s slow_probes=%d slow_probe_time=%s",
				elapsed.Round(time.Millisecond), count, time.Duration(sp.tickStats.slowProbeNanos.Load()).Round(time.Millisecond))
		}
	}
}

// A socket's deadline may wake its reader before the context timer fires.
func probeExpired(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ctx.Err() != nil || (ok && !time.Now().Before(deadline))
}

func (sp *Super) recordWorkerProbeYield() {
	if yields := sp.tickStats.probeYields.Add(1); yields == 1 || yields&(yields-1) == 0 {
		log.Printf("super worker tick budget: yields=%d slow_probes=%d slow_probe_time=%s priority_deliveries=%d",
			yields, sp.tickStats.slowProbes.Load(), time.Duration(sp.tickStats.slowProbeNanos.Load()).Round(time.Millisecond), sp.tickStats.priorityDeliveries.Load())
	}
}

func formatLinkedTimerWakeText(entryID, text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Sprintf("[for %s] still open: re-issue with reply --check --supersedes %s, or dismiss %s if done.", entryID, entryID, entryID)
	}
	return fmt.Sprintf("[for %s] %s — still open: re-issue with reply --check --supersedes %s, or dismiss %s if done.", entryID, text, entryID, entryID)
}

func (sp *Super) fireDueTimersLocked(now time.Time) []dueTimerCheck {
	if sp.workerRecoveryBlocked {
		return nil
	}
	var dueChecks []dueTimerCheck
	for _, t := range sp.st.Timers {
		if t != nil && t.Enabled && !t.NextRun.After(now) {
			at := now
			wakeText := t.Text
			if forID := normalizeEntryIDToken(t.For); forID != "" {
				live := sp.liveAnchorLocked(forID)
				if live == "" {
					end := at
					t.LastRun = &at
					t.Enabled = false
					t.Runs = prependTimerRun(t.Runs, TimerRun{
						FiredAt: at,
						EndedAt: &end,
						Status:  timerRunStatusSilent,
						Summary: "linked card closed",
					})
					sp.changedLocked()
					continue
				}
				if live != t.For {
					t.For = live
				}
				wakeText = formatLinkedTimerWakeText(live, t.Text)
			}
			t.LastRun = &at
			t.advance(now)
			if cmd := strings.TrimSpace(t.CheckCmd); cmd != "" {
				if sp.timerCheckInFlight == nil {
					sp.timerCheckInFlight = map[string]bool{}
				}
				if !sp.timerCheckInFlight[t.ID] {
					sp.timerCheckInFlight[t.ID] = true
					dueChecks = append(dueChecks, dueTimerCheck{
						timerID:  t.ID,
						thread:   t.Thread,
						target:   t.Target,
						topic:    t.Topic,
						text:     wakeText,
						checkCmd: cmd,
						firedAt:  at,
					})
				}
				sp.changedLocked()
				continue
			}
			trig := sp.ingestLocked("timer", t.Thread, t.ID, wakeText, "", t.Target, t.ID)
			if trig != nil {
				if tp := cleanTopic(t.Topic); tp != "" {
					trig.Topic = tp
				}
				t.FireCount++
				run := TimerRun{
					TriggerID: trig.ID,
					FiredAt:   at,
					Status:    timerRunStatusRunning,
				}
				if trig.Status == "ignored" {
					end := at
					run.EndedAt = &end
					run.Status = timerRunStatusSilent
				}
				t.Runs = prependTimerRun(t.Runs, run)
				sp.changedLocked()
			}
		}
	}
	return dueChecks
}

func (sp *Super) recordWorkerBlockedAtLocked(name string, now time.Time) {
	if sp.workerBlockedAt == nil {
		sp.workerBlockedAt = map[string]time.Time{}
	}
	if sp.workerBlockedAt[name].IsZero() {
		sp.workerBlockedAt[name] = now
	}
}

func (sp *Super) noteWorkerEnteredWorkingLocked(name string, now time.Time) {
	sp.initWorkerRetryMapsLocked()
	sp.workerTurnAt[name] = now
	delete(sp.workerPromptAt, name)
	delete(sp.workerPendingAck, name)
	delete(sp.workerWatchdog, name)
	delete(sp.lastScreen, name)
	delete(sp.workerBridgeIdleProbe, name)
	sp.markWorkerPostReportWorkLocked(name)
}

func (sp *Super) reconcileWorkersTickLocked(live, liveByPane map[string]liveAgent, answered map[string]bool, snapAt, now time.Time, plan *tickPlan) {
	for _, w := range sp.st.Workers {
		sp.reconcileWorkerTickLocked(w, live, liveByPane, answered, snapAt, now, plan)
	}
}

func workerPaneMatches(w *Worker, a liveAgent, machine string, restoring bool) bool {
	if a.Pane == w.PaneID {
		return a.Pane != ""
	}
	if a.Pane == "" || machineOf(a.Pane) != machine {
		return false
	}
	if w.WorkspaceID != "" && w.WorkspaceID == a.Workspace {
		return true
	}
	if w.Session != "" && w.Session == a.Session {
		return true
	}
	// A restored local CLI can appear in a new workspace before reporting
	// a session. Keep this recovery path scoped to the same engine.
	return restoring && machine == "" && (w.Session == "" || a.Session == "") &&
		a.Kind != "" && canonicalSessionKind(a.Kind) == canonicalSessionKind(w.Kind)
}

func (sp *Super) reconcileWorkerTickLocked(w *Worker, live, liveByPane map[string]liveAgent, answered map[string]bool, snapAt, now time.Time, plan *tickPlan) {
	if w == nil || sp.isQuarantinedWorkerLocked(w) || sp.workerStopLocked(w) != nil {
		return
	}
	readyAt := sp.workerReadyAt[w.Name]
	if (!snapAt.IsZero() && (snapAt.Before(w.CreatedAt) || snapAt.Before(w.bindingAt))) || snapAt.Before(readyAt) {
		delete(live, w.Name)
		return
	}
	wMachine := w.Machine
	if wMachine == "" && w.PaneID != "" {
		wMachine = machineOf(w.PaneID)
	}
	if !answered[wMachine] {
		// That machine's herdr is restarting or unreachable right now:
		// leave worker state and queued triggers intact until it answers again.
		return
	}
	if w.Hibernating {
		if !sp.isWorkerGCClosingLocked(w) {
			a, alive := liveByPane[w.PaneID]
			if !alive {
				a, alive = live[w.Name]
			}
			if !alive {
				if folded := herdrAgentName(w.Name); folded != w.Name {
					a, alive = live[folded]
				}
			}
			alive = alive && a.Pane == w.PaneID
			plan.reconcile = append(plan.reconcile, gcReconcile{ref: sp.workerRefLocked(w), alive: alive})
		}
		return
	}
	if w.Stopped {
		sp.clearWorkerEndedRuntimeLocked(w.Name)
		return
	}
	if w.Ended {
		// herdr restored its pane (a herdr restart or update): it's back.
		a, alive := workerTickAgent(w.Name, w.PaneID, live, liveByPane)
		if alive && workerCanRestorePane(w) &&
			!sp.isRecentlyClosedPaneLocked(a.Pane, now) && workerPaneMatches(w, a, wMachine, true) {
			restoredStatus, okStatus := normalizeLiveWorkerStatus(a.Status)
			if !okStatus {
				restoredStatus = workerStatusUnknown
			}
			if !sp.transitionWorkerLiveLocked(w, restoredStatus, workerTransitionHerdrPaneRestored, a.Pane, now) {
				return
			}
			if live != nil {
				live[w.Name] = a
			}
			if a.Name != w.Name {
				plan.rememberPanes = append(plan.rememberPanes, sp.workerRefLocked(w))
			}
			if restoredStatus == workerStatusBlocked {
				sp.planBlockedWorkerLocked(w, plan, now)
			}
			const restored = "回来了（herdr 恢复了它的窗格）"
			sp.ingestWorkerEventLocked(w, workerTriggerRestored,
				fmt.Sprintf("worker %s is back: herdr restored its pane (status %s).", w.Name, restoredStatus), restored, w.Name+" "+restored, "info")
			sp.changedLocked()
		}
		return
	}
	a, alive := live[w.Name]
	if !alive {
		if folded := herdrAgentName(w.Name); folded != w.Name {
			if fa, ok := live[folded]; ok {
				a, alive = fa, true
				if live != nil {
					live[w.Name] = fa
				}
			}
		}
	}
	rememberPane := alive && a.Name != w.Name
	if w.PaneID != "" {
		if pa, ok := liveByPane[w.PaneID]; ok && (pa.Name == "" || herdrNameMatches(pa.Name, w.Name)) {
			a, alive = pa, true
			if live != nil {
				live[w.Name] = pa
			}
			rememberPane = pa.Name != w.Name
		} else if alive && !workerPaneMatches(w, a, wMachine, plan.herdrRecovered) {
			delete(live, w.Name)
			alive = false
			rememberPane = false
		}
	}
	if !alive {
		sp.reconcileMissingWorkerLocked(w, snapAt, now, plan)
		return
	}
	defer func() {
		if rememberPane && w.PaneID != "" {
			plan.rememberPanes = append(plan.rememberPanes, sp.workerRefLocked(w))
		}
	}()
	if w.Status == "starting" {
		if sp.isWorkerSpawningLocked(w) {
			return
		}
		if a.Kind == "" || a.Status == "" || a.Status == "unknown" || a.Status == "starting" {
			return
		}
	}
	if sp.bypassRelaunching[w.Name] && a.Pane != w.PaneID {
		return
	}
	if sp.workerSeenLive == nil {
		sp.workerSeenLive = map[string]bool{}
	}
	sp.workerSeenLive[w.Name] = true
	delete(sp.workerMissed, w.Name)
	// No agent in the pane for a while: cross-check liveness outside the
	// lock before marking failed, so a transient herdr detector drop never
	// kills or misreports a still-running worker.
	if a.Kind == "" {
		since, seen := sp.noAgent[w.Name]
		if !seen {
			sp.noAgent[w.Name], since = now, now
		}
		if now.Sub(since) > 30*time.Second && now.Sub(w.CreatedAt) > 45*time.Second {
			plan.noAgentChecks = append(plan.noAgentChecks, tickNoAgentCheck{worker: sp.observeWorkerLocked(w), a: a, since: since})
		}
		return
	}
	delete(sp.noAgent, w.Name)
	if a.Status != "working" {
		delete(sp.workerStaleWorking, w.Name)
		delete(sp.workerBridgeIdleProbe, w.Name)
	}
	session := ""
	if a.Session != "" && a.Session != w.Session && !sp.sessionOwnedByOtherWorkerLocked(wMachine, w.Kind, a.Session, w.Name) {
		session = a.Session
	}
	if session != "" || (a.Pane != "" && a.Pane != w.PaneID) || (a.Workspace != "" && a.Workspace != w.WorkspaceID) {
		sp.bindWorkerLocked(w, a.Pane, a.Workspace, session)
		sp.changedLocked()
	}
	prev := w.Status
	if a.Status == "blocked" && now.Sub(sp.lastAnswer[a.Pane]) < 2*time.Second {
		return // give a just-answered dialog a moment to clear (or show the next one)
	}
	if prev == "error" || prev == "retrying" {
		sp.reconcileWorkerErrorOrRetryingLocked(w, a, prev, now, plan)
		return
	}
	if prev == "waiting" {
		sp.reconcileWorkerWaitingLocked(w, a, now, plan)
		return
	}
	if a.Status != prev {
		if prev == workerStatusDone && a.Status == workerStatusIdle {
			if _, hasAck := sp.workerPendingAck[w.Name]; !hasAck && sp.workerPromptAt[w.Name].IsZero() {
				// Keep sticky "done" across idle-prompt polls after a closing
				// `collie report` until a new prompt or turn begins.
				sp.reconcileWorkerSteadyStateLocked(w, a, now, plan)
				return
			}
		}
		sp.reconcileWorkerStatusChangeLocked(w, a, prev, now, plan)
		return
	}
	sp.reconcileWorkerSteadyStateLocked(w, a, now, plan)
}

func (sp *Super) reconcileMissingWorkerLocked(w *Worker, snapAt, now time.Time, plan *tickPlan) {
	if sp.bypassRelaunching[w.Name] || (w.Status == workerStatusRetrying && sp.workerRetryTimers[w.Name] != nil) {
		return
	}
	if w.Status == "starting" {
		if !w.CreatedAt.IsZero() && !snapAt.Before(w.CreatedAt) && now.Sub(w.CreatedAt) >= sp.startupSoftTimeout() {
			plan.startingChecks = append(plan.startingChecks, sp.workerRefLocked(w))
		}
		return
	}
	if w.Status == "failed" {
		return
	}
	readyAt := sp.workerReadyAt[w.Name]
	// Causality guard: if this live snapshot started before the worker
	// was created or before startAgent completed, the snapshot cannot
	// prove the pane is gone.
	if (!w.CreatedAt.IsZero() && snapAt.Before(w.CreatedAt)) ||
		(!readyAt.IsZero() && snapAt.Before(readyAt)) {
		return
	}
	// Startup grace: before we have seen a new worker alive at least
	// once, allow a brief window for herdr/remote nodes to surface it.
	if !sp.workerSeenLive[w.Name] {
		ref := readyAt
		if ref.IsZero() {
			ref = w.CreatedAt
		}
		if !ref.IsZero() && now.Sub(ref) < workerStartGrace {
			return
		}
	}
	// Consecutive-miss debounce (3 ticks ≈ 4.5s) absorbs single-frame
	// herdr/tunnel glitches without falsely emitting exited -> is back.
	if sp.workerMissed == nil {
		sp.workerMissed = map[string]int{}
	}
	sp.workerMissed[w.Name]++
	if sp.workerMissed[w.Name] < workerMissThreshold {
		return
	}
	if !sp.endWorkerLocked(w, workerTransitionPaneMissing, w.PaneID, w.WorkspaceID, w.WorkspaceHistory, "", now) {
		return
	}
	if strings.TrimSpace(w.Session) != "" {
		plan.goneArchives = append(plan.goneArchives, tickGoneArchive{ref: sp.workerRefLocked(w), wk: *cloneWorker(w), subs: sp.workerSubscribersLocked(w.Name)})
	}
	sp.ingestWorkerEventLocked(w, workerTriggerExited,
		fmt.Sprintf("worker %s exited (its herdr pane is gone).", w.Name), "已退出", w.Name+" 已退出", "info")
}

func (sp *Super) reconcileWorkerErrorOrRetryingLocked(w *Worker, a liveAgent, prev string, now time.Time, plan *tickPlan) {
	staleMark, hasStale := sp.workerStaleWorking[w.Name]
	validStale := hasStale && (staleMark.paneID == "" || a.Pane == "" || staleMark.paneID == a.Pane)
	if hasStale && !validStale {
		delete(sp.workerStaleWorking, w.Name)
	}
	switch a.Status {
	case "working":
		if validStale {
			plan.staleWorkingChecks = append(plan.staleWorkingChecks, tickStaleWorkingCheck{
				worker:   sp.observeWorkerLocked(w),
				a:        a,
				mark:     staleMark,
				retryGen: sp.workerRetryGen[w.Name],
				sentAt:   sp.workerRetrySentAt[w.Name],
				inFlight: sp.workerRetryInFlight[w.Name],
				hasTimer: sp.workerRetryTimers[w.Name] != nil,
			})
			return
		}
		sp.resumeWorkerFromLiveLocked(w, workerStatusWorking, now, plan)
	case "blocked":
		if prev == workerStatusError && isQuotaExhaustedError(w.LastError) {
			// Keep a quota-exhausted worker in "error" instead of letting a
			// lingering quota popup drag it back into "blocked" + 28s grace.
			plan.blockedQuotaErrorWorkers = append(plan.blockedQuotaErrorWorkers, sp.observeWorkerLocked(w))
			return
		}
		sp.resumeWorkerFromLiveLocked(w, workerStatusBlocked, now, plan)
	default:
		// Keep "error" or "retrying" sticky while herdr reports "idle"/"done"/"unknown"
		// so an errored worker is never mislabeled as "done".
		if prev == "retrying" {
			sentAt := sp.workerRetrySentAt[w.Name]
			if !sentAt.IsZero() && now.Sub(sentAt) >= sp.fastSettleDelay() && (a.Status == "idle" || a.Status == "done") {
				// Always route through workerSettled so API error detection and
				// post-report work verification are never bypassed by `collie report`.
				plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: a.Status})
			} else if sentAt.IsZero() && !sp.workerRetryInFlight[w.Name] && sp.workerRetryTimers[w.Name] == nil && !plan.paused {
				// Orphaned "retrying" restored across a hub restart: resume backoff or fail cleanly.
				cls := classifyWorkerAPIError(w.LastError)
				waits := sp.workerRetryWaitsFor(cls)
				if !cls.ContentBlocked && w.RetryCount > 0 && w.RetryCount <= len(waits) {
					sp.scheduleWorkerRetryLocked(w.Name, waits[w.RetryCount-1], w.LastError)
				} else {
					sp.failWorkerAPIErrorLocked(w, w.LastError, "", w.RetryCount)
				}
			}
		}
	}
}

func (sp *Super) reconcileWorkerWaitingLocked(w *Worker, a liveAgent, now time.Time, plan *tickPlan) {
	switch a.Status {
	case workerStatusWorking, workerStatusBlocked:
		sp.resumeWorkerFromLiveLocked(w, a.Status, now, plan)
	case "idle", "done":
		if clearAt := sp.workerWaitingClearAt[w.Name]; !clearAt.IsZero() {
			if now.Sub(clearAt) >= sp.waitingConfirmDelay() {
				plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: a.Status})
			}
			return
		}
		if lastCheck := sp.workerBgCheckAt[w.Name]; lastCheck.IsZero() || now.Sub(lastCheck) >= sp.bgRecheckInterval() {
			// Background task/timer may have finished without starting a new turn.
			// Re-check the footer via workerSettled so genuine completion is never missed.
			plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: a.Status})
		}
	}
}

func (sp *Super) resumeWorkerFromLiveLocked(w *Worker, status string, now time.Time, plan *tickPlan) {
	reason := workerTransitionLiveWorking
	if status == workerStatusBlocked {
		reason = workerTransitionLiveBlocked
	}
	if sp.transitionWorkerLiveLocked(w, status, reason, "", now) {
		sp.changedLocked()
		if status == workerStatusBlocked {
			plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), blocked: true})
		}
	}
}

const queuedSendErrorGrace = 15 * time.Second

func (sp *Super) hasFreshQueuedTriggerForWorkerLocked(name string, now time.Time) bool {
	if sp == nil || sp.st == nil || name == "" {
		return false
	}
	for _, t := range sp.st.Triggers {
		if t != nil && t.Status == "queued" && !sp.isQuarantinedTriggerLocked(t) && contains(t.Targets, name) {
			if t.At.IsZero() || now.Sub(t.At) < queuedSendErrorGrace {
				return true
			}
		}
	}
	return false
}

// workerPendingReportReadyLocked reports whether workerReportState holds a
// closing report for the CURRENT turn that has not been superseded by a newer
// delivered prompt or active turn, and no queued send is pending.
func (sp *Super) workerPendingReportReadyLocked(name string) bool {
	rt, ok := sp.workerReportState[name]
	if !ok || rt.reportAt.IsZero() {
		return false
	}
	if sp.workerTurnAt[name].After(rt.reportAt) || sp.workerPromptAt[name].After(rt.reportAt) {
		return false
	}
	return !sp.hasQueuedTriggerForWorkerLocked(name)
}

func (sp *Super) reconcileWorkerStatusChangeLocked(w *Worker, a liveAgent, prev string, now time.Time, plan *tickPlan) {
	nextStatus, ok := normalizeLiveWorkerStatus(a.Status)
	if !ok {
		return
	}
	if nextStatus == prev {
		return
	}
	pendingReportReady := sp.workerPendingReportReadyLocked(w.Name)
	if (prev == workerStatusWorking || ((prev == workerStatusStarting || prev == workerStatusIdle) && pendingReportReady)) &&
		(nextStatus == workerStatusDone || nextStatus == workerStatusIdle) {
		delete(sp.workerPromptAt, w.Name)
		delete(sp.workerPendingAck, w.Name)
		if base, hasBase := sp.workerBaseline[w.Name]; hasBase && base.resumed && base.deliveredAt.IsZero() {
			// Startup/reconnect jitter during `spawn --resume` before the new
			// brief has even been delivered must never settle and emit a prior
			// turn's final message.
			if sp.transitionWorkerLiveLocked(w, nextStatus, workerTransitionResumedJitter, "", now) {
				sp.changedLocked()
			}
			return
		}
		// Always defer settlement to workerSettled so model API error detection
		// always runs (never swallowed by `collie report`) and Hub can verify
		// whether `collie report` genuinely closed the turn or was followed by more work.
		plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: nextStatus})
		return
	}
	errorOnly := false
	if nextStatus == workerStatusDone && !sp.hasFreshQueuedTriggerForWorkerLocked(w.Name, now) {
		base, hasBase := sp.workerBaseline[w.Name]
		errorOnly = !(hasBase && base.resumed && base.deliveredAt.IsZero())
	}
	if errorOnly {
		// Keep the transition pending until the error scan completes. A worker
		// that times out here still has a status change to check next tick.
		plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: nextStatus, errorOnly: true, syncStatus: true})
		return
	}
	if !sp.transitionWorkerLiveLocked(w, nextStatus, workerTransitionLiveSync, "", now) {
		return
	}
	if nextStatus == workerStatusBlocked {
		plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), blocked: true})
	}
	sp.changedLocked()
}

func (sp *Super) reconcileWorkerSteadyStateLocked(w *Worker, a liveAgent, now time.Time, plan *tickPlan) {
	if a.Status != "blocked" {
		sp.clearWorkerBlockedLocked(w.Name)
	}
	if (a.Status == "idle" || a.Status == "done") && w.IdleSince == nil {
		sp.setWorkerIdleSinceLocked(w, &now)
		sp.dirty = true
	} else if (a.Status == "working" || a.Status == "blocked" || a.Status == "starting") && w.IdleSince != nil {
		sp.setWorkerIdleSinceLocked(w, nil)
		sp.dirty = true
	}
	if a.Status == "blocked" {
		sp.planBlockedWorkerLocked(w, plan, now)
	}
	if a.Status == "idle" || a.Status == "done" {
		if sp.workerPendingReportReadyLocked(w.Name) {
			rt := sp.workerReportState[w.Name]
			if a.Status == workerStatusDone || now.Sub(rt.reportAt) >= sp.fastSettleDelay() {
				base, hasBase := sp.workerBaseline[w.Name]
				if !(hasBase && base.resumed && base.deliveredAt.IsZero()) {
					delete(sp.workerPromptAt, w.Name)
					delete(sp.workerPendingAck, w.Name)
					plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: a.Status})
				}
			}
		} else if asked := sp.workerPromptAt[w.Name]; !asked.IsZero() && now.Sub(asked) >= sp.fastSettleDelay() && !sp.hasFreshQueuedTriggerForWorkerLocked(w.Name, now) {
			plan.fin = append(plan.fin, tickFinishedWorker{worker: sp.observeWorkerLocked(w), settledStatus: a.Status, errorOnly: true})
		}
		if ack, ok := sp.workerPendingAck[w.Name]; ok && !plan.paused && sp.agentReadyForAckLocked(w.Name, a) {
			if sp.workerReportedSinceLocked(w, ack.deliveredAt, now) {
				delete(sp.workerPendingAck, w.Name)
			} else if now.Sub(ack.deliveredAt) >= sp.ackDelay() {
				plan.pendingAcks = append(plan.pendingAcks, tickWorkerAckCheck{worker: sp.observeWorkerLocked(w), ack: ack, a: a})
			}
		}
	}
}

func (sp *Super) planBlockedWorkerLocked(w *Worker, plan *tickPlan, now time.Time) {
	obs := sp.observeWorkerLocked(w)
	plan.blockedAuthWorkers = append(plan.blockedAuthWorkers, obs)
	sp.recordWorkerBlockedAtLocked(w.Name, now)
	if !plan.askPermissions {
		plan.trustWorkers = append(plan.trustWorkers, obs)
	}
	// Defer surfacing ("等你确认") to Phase 2 after handleWorkerScreenAuthWall
	// and handleWorkerQuotaDialog inspect the screen, even when AskPermissions
	// is enabled, so quota/auth popups never leak a transient blocked card.
	plan.blockedSurfaceWorkers = append(plan.blockedSurfaceWorkers, obs)
}

func (sp *Super) routeQueuedTriggersLocked(plan *tickPlan) {
	// Route queued triggers to sessions: subscribed workers first (fast path), router otherwise.
	if plan.deliveries == nil {
		plan.deliveries = make(map[string][]*Trigger)
	}
	plan.workerDeliveries = make(map[string]workerRef)
	now := sp.now()
	for _, t := range sp.st.Triggers {
		if t == nil || t.Status != "queued" {
			continue
		}
		if sp.isQuarantinedTriggerLocked(t) {
			continue
		}
		if sp.isChatDeleteHeldLocked(t, now) {
			continue
		}
		if len(t.Targets) == 0 {
			if t.Source != "worker" && t.Source != "chat" {
				if th := sp.st.Threads[t.Thread]; th != nil {
					for _, sub := range th.Subscribers {
						if w := sp.st.Workers[sub]; w != nil && !w.Ended && !w.Stopped && !sp.isQuarantinedWorkerLocked(w) && sub != t.From {
							t.Targets = append(t.Targets, sub)
						}
					}
				}
			}
			if len(t.Targets) == 0 {
				t.Targets = []string{routerName}
			}
		}
		for _, target := range t.Targets {
			if target != routerName {
				w := sp.st.Workers[target]
				if sp.isQuarantinedWorkerLocked(w) || sp.workerStopLocked(w) != nil {
					continue
				}
				if w != nil {
					switch {
					case w.Stopped:
						sp.discardWorkerTriggerTargetLocked(t, target, timerRunStatusSkipped, "目标任务已停止："+target, now)
						continue
					case w.Hibernating || sp.workerSendResuming[target] || sp.isWorkerSpawningLocked(w):
						continue
					case w.Ended && !workerCanRestorePane(w):
						// A completed hibernation requires an explicit resume.
						sp.discardWorkerTriggerTargetLocked(t, target, timerRunStatusFailed, "目标任务无法运行："+target, now)
						continue
					}
				}
				if !workerBriefMatches(t, w) {
					t.Status = "ignored"
					sp.changedLocked()
					break
				}
				if _, ok := plan.workerDeliveries[target]; !ok {
					plan.workerDeliveries[target] = sp.workerRefLocked(w)
				}
			}
			plan.deliveries[target] = append(plan.deliveries[target], t)
		}
	}
}

func (sp *Super) captureRouterPresenceLocked(live map[string]liveAgent, localOK, herdrRecovered bool, now time.Time, plan *tickPlan) {
	ra, routerAlive := live[routerName]
	if routerAlive {
		sp.routerWasAlive = true
		if ra.Status == "blocked" {
			plan.blockedRouterPane = ra.Pane
			plan.blockedRouterKind = ra.Kind
		}
		if ra.Status == "working" && !sp.routerStaleWorking {
			sp.routerIdleSince = time.Time{}
		} else if (ra.Status == "idle" || ra.Status == "done") && sp.routerAskedAt.IsZero() && len(sp.routerPendingAck) == 0 && !sp.routerLaunching && !sp.routerRetrying && !sp.handoverBusyLocked() && sp.dream == nil && sp.routerNudgeInFlight == nil {
			if sp.routerIdleSince.IsZero() {
				sp.routerIdleSince = now
			}
		}
	} else {
		sp.routerIdleSince = time.Time{}
		if localOK && herdrRecovered && sp.routerWasAlive && !sp.workerRecoveryBlocked {
			plan.wakeRouterAfterHerdr = true
		}
	}
	if !sp.routerDebounceDueAt.IsZero() && !now.Before(sp.routerDebounceDueAt) {
		sp.routerDebounceDueAt = time.Time{}
	}
}

func (sp *Super) processBlockedRouterPane(ctx context.Context, live map[string]liveAgent, plan *tickPlan, now time.Time) {
	// Detect CLI sign-in before offering folder trust or submitting a prompt.
	routerAuthStopped := false
	routerAuthPending := false
	if plan.blockedRouterPane != "" {
		if rr, rerr := sp.s.herdr.Read(ctx, plan.blockedRouterPane, "detection", "text", 0); rerr == nil {
			opts := sp.routerScreenOptions(ctx, plan.blockedRouterPane, rr.Text)
			if wall, ok := detectCLIAuthWallEx(rr.Text, opts); ok {
				if sp.confirmAuthWall(routerName, plan.blockedRouterPane, wall, now) {
					sp.handleRouterAuthWall(ctx, plan.blockedRouterPane, plan.blockedRouterKind, wall)
					routerAuthStopped = true
					delete(live, routerName)
				} else {
					routerAuthPending = true
				}
			} else {
				sp.clearAuthWallPending(routerName)
				if qdlg, qok := detectQuotaExhaustedDialog(rr.Text, opts); qok {
					sp.dismissQuotaExhaustedDialog(ctx, plan.blockedRouterPane, qdlg)
					sp.mu.Lock()
					curKind, curModel := sp.activeRouterTargetLocked()
					sp.mu.Unlock()
					matchMsg := firstNonEmpty(qdlg.Context, qdlg.Reason)
					if sp.confirmRouterQuotaErrorMatchesActivePool(curKind, curModel, matchMsg) {
						sp.handleRouterQuotaExhausted(ctx, plan.blockedRouterPane, matchMsg, qdlg.ResetHint)
						delete(live, routerName)
					}
					return
				}
			}
		}
		if !routerAuthStopped && !routerAuthPending {
			sp.trustOwnDir(ctx, plan.blockedRouterPane)
		}
	}
}

func (sp *Super) processBlockedWorkers(ctx context.Context, plan *tickPlan, now time.Time) {
	sp.processBlockedWorkersAt(ctx, plan, now, false)
}

func (sp *Super) processBlockedWorkersAt(ctx context.Context, plan *tickPlan, now time.Time, useLiveClock bool) {
	for _, ref := range plan.rememberPanes {
		sp.rememberActiveWorkerPane(ref)
	}
	authStoppedWorkers := map[string]bool{}
	for _, obs := range plan.blockedQuotaErrorWorkers {
		if obs.paneID == "" {
			continue
		}
		if rr, rerr := sp.s.herdr.Read(ctx, obs.paneID, "detection", "text", 0); rerr == nil {
			sp.handleWorkerQuotaDialog(ctx, obs, obs.paneID, rr.Text, "turn")
		}
	}
	for _, obs := range plan.blockedAuthWorkers {
		if obs.paneID == "" {
			continue
		}
		if rr, rerr := sp.s.herdr.Read(ctx, obs.paneID, "detection", "text", 0); rerr == nil {
			sampleAt := now
			if useLiveClock {
				sampleAt = sp.now()
			}
			if matched, _ := sp.handleWorkerScreenAuthWall(obs, obs.paneID, rr.Text, sampleAt); matched {
				authStoppedWorkers[obs.name] = true
			} else if sp.handleWorkerQuotaDialog(ctx, obs, obs.paneID, rr.Text, "turn") {
				authStoppedWorkers[obs.name] = true
			} else {
				sp.mu.Lock()
				if w := sp.observedWorkerLocked(obs); w != nil {
					sp.observeWorkerBlockedScreenLocked(w.Name, w.PaneID, rr, sampleAt)
				}
				sp.mu.Unlock()
			}
		}
	}
	for _, obs := range plan.trustWorkers {
		if authStoppedWorkers[obs.name] {
			continue
		}
		sp.answerWorkerTrust(ctx, obs)
	}
	for _, obs := range plan.blockedSurfaceWorkers {
		if authStoppedWorkers[obs.name] {
			continue
		}
		surfaceAt := now
		if useLiveClock {
			surfaceAt = sp.now()
		}
		sp.mu.Lock()
		if w := sp.observedWorkerLocked(obs); w != nil {
			if sp.markWorkerBlockedLocked(w.Name, surfaceAt, sp.st.Settings.AskPermissions) {
				sp.addEntryLocked("event", w.Thread, w.Name+" 等你确认", w.Name, "blocked")
				sp.changedLocked()
			}
		}
		sp.mu.Unlock()
	}
}

func (sp *Super) archiveGoneWorkers(plan *tickPlan, now time.Time) {
	for _, ga := range plan.goneArchives {
		if sp.workerRefCurrent(ga.ref) {
			sp.archiveWorkerSession(&ga.wk, ga.subs, "gone", now)
		}
	}
}

// finishExpiredTickLocalWork executes state-committed, non-RPC work from the
// local tickPlan before an expired probe returns early.
func (sp *Super) finishExpiredTickLocalWork(plan *tickPlan, now time.Time) {
	sp.archiveGoneWorkers(plan, now)
	for _, f := range plan.fin {
		if !f.blocked {
			continue
		}
		sp.mu.Lock()
		sp.commitBlockedWorkerNotificationLocked(f.worker, ReadResult{}, false, "", "", "")
		sp.mu.Unlock()
	}
}

// runWorkerTickIO executes Phase 3 of tick() outside Super.mu so worker session
// archiving, hibernation reconciliation, turn settlement, ack verification, and
// no-agent/startup liveness checks never hold the state mutex across file/herdr I/O.
func (sp *Super) runWorkerTickIO(ctx context.Context, live map[string]liveAgent, plan *tickPlan, now time.Time) {
	sp.archiveGoneWorkers(plan, now)
	for _, r := range plan.reconcile {
		sp.reconcileHibernatingWorker(ctx, r, now)
	}
	for _, f := range plan.fin {
		sp.workerSettled(ctx, f)
	}
	for _, sc := range plan.staleWorkingChecks {
		sp.reconcileStaleWorkingWorker(ctx, sc, plan.paused, now)
	}
	for _, ck := range plan.pendingAcks {
		sp.verifyWorkerPendingAck(ctx, ck.worker, ck.ack, ck.a)
	}
	for _, nc := range plan.noAgentChecks {
		sp.handleNoAgentTimeout(ctx, nc.worker, nc.a, nc.since, now)
	}
	for _, sw := range plan.startingChecks {
		sp.checkStartingWorkerAt(ctx, sw, live, now, true)
	}
}

// reconcileStaleWorkingWorker performs lock-free screen verification in Phase 3
// for an error/retrying worker whose herdr pane still reports "working".
func (sp *Super) reconcileStaleWorkingWorker(ctx context.Context, ck tickStaleWorkingCheck, paused bool, now time.Time) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || ck.a.Pane == "" {
		return
	}
	currentLocked := func() *Worker {
		w := sp.observedWorkerLocked(ck.worker)
		if w == nil || sp.workerRetryGen[w.Name] != ck.retryGen || sp.workerStaleWorking[w.Name] != ck.mark {
			return nil
		}
		return w
	}
	sp.mu.Lock()
	w := currentLocked()
	if w == nil {
		sp.mu.Unlock()
		return
	}
	snapshot := *cloneWorker(w)
	sp.mu.Unlock()
	res, err := sp.s.herdr.Read(ctx, ck.a.Pane, "detection", "text", 0)
	if err != nil {
		return
	}
	screen := res.Text
	if screenLooksActivelyWorking(screen) {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		cur := currentLocked()
		if cur == nil {
			return
		}
		if sp.transitionWorkerLiveLocked(cur, workerStatusWorking, workerTransitionStaleWorkingActive, "", now) {
			sp.changedLocked()
		}
		return
	}
	if ck.worker.status != "retrying" {
		return
	}
	retryAt := ck.sentAt
	if ck.mark.retriedAt.After(retryAt) {
		retryAt = ck.mark.retriedAt
	}
	if retryAt.IsZero() {
		if !ck.inFlight && !ck.hasTimer && !paused {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			cur := currentLocked()
			if cur == nil || sp.st.Settings.Paused {
				return
			}
			if !sp.workerRetrySentAt[cur.Name].IsZero() || sp.workerRetryInFlight[cur.Name] || sp.workerRetryTimers[cur.Name] != nil {
				return
			}
			cls := classifyWorkerAPIError(cur.LastError)
			waits := sp.workerRetryWaitsFor(cls)
			if !cls.ContentBlocked && cur.RetryCount > 0 && cur.RetryCount <= len(waits) {
				sp.scheduleWorkerRetryLocked(cur.Name, waits[cur.RetryCount-1], cur.LastError)
			} else {
				sp.failWorkerAPIErrorLocked(cur, cur.LastError, "", cur.RetryCount)
			}
		}
		return
	}
	elapsed := now.Sub(retryAt)
	if elapsed < sp.fastSettleDelay() {
		return
	}
	screenHash := progressHash(screen)
	if screenLooksIdle(screen) {
		if errInfo, isErr := sp.detectWorkerStaleAPIError(ctx, &snapshot, screen, ck.a.TerminalTitle); isErr {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			cur := currentLocked()
			if cur == nil {
				return
			}
			delete(sp.workerRetryInFlight, cur.Name)
			delete(sp.workerRetrySentAt, cur.Name)
			sp.handleWorkerStaleWorkingErrorLocked(cur, ck.a.Pane, errInfo, screenHash, now)
			return
		}
		if ck.mark.hash != "" && screenHash != ck.mark.hash {
			sp.workerSettled(ctx, tickFinishedWorker{worker: ck.worker, settledStatus: workerStatusIdle})
			return
		}
	}
	if elapsed >= workerStaleRetryStuckTimeout && (ck.mark.hash == "" || screenHash == ck.mark.hash) {
		fallbackMsg := firstNonEmpty(ck.mark.lastErr, snapshot.LastError, workerResendFallbackErrorText)
		errInfo := classifyWorkerAPIError(fallbackMsg)
		if errInfo.Message == "" {
			errInfo = workerAPIError{Message: workerResendFallbackErrorText, Retryable: true}
		}
		errInfo = sp.enrichWorkerAPIError(&snapshot, errInfo)
		sp.mu.Lock()
		defer sp.mu.Unlock()
		cur := currentLocked()
		if cur == nil {
			return
		}
		delete(sp.workerRetryInFlight, cur.Name)
		delete(sp.workerRetrySentAt, cur.Name)
		sp.handleWorkerStaleWorkingErrorLocked(cur, ck.a.Pane, errInfo, screenHash, now)
	}
}

func (sp *Super) dispatchRouterTick(parent, ctx context.Context, live map[string]liveAgent, list []*Trigger, stale bool, now time.Time) {
	if len(list) == 0 || sp.handingOver() || sp.dreaming() || sp.isHubUpdating() || sp.routerIsOverlappedClosing() {
		return
	}
	a, alive := live[routerName]
	if sp.hasPendingEngineSwitch() && (!alive || isRouterDeadStatus(a.Status) || routerAtIdleBoundary(a.Status, stale)) {
		return
	}
	if !alive {
		sp.ensureRouter(ctx)
		return
	}
	if !sp.agentReadyForDelivery(ctx, routerName, a, stale) {
		return
	}
	sp.mu.Lock()
	retrying := sp.routerRetrying || sp.routerNudgeGraceActiveLocked()
	needNetRebuild := sp.routerNeedsNetRebuild || (sp.routerErr != nil && sp.routerErr.Code == "network")
	sp.mu.Unlock()
	busy := (a.Status == "working" && !stale) || retrying
	if busy {
		list = fromHuman(list)
		if len(list) == 0 {
			return
		}
		sp.refreshRouterUsage(ctx, a, now)
		if deferNonMain, deferMainHuman := sp.shouldDeferMidTurnForHandover(now); deferMainHuman {
			return
		} else if deferNonMain {
			// High watermark while busy (below hard blowup red line): defer
			// background/external mid-turn triggers while keeping direct
			// chat:main human interruptions pass-through.
			list = mainHumanTriggers(list)
			if len(list) == 0 {
				return
			}
		}
	}
	if wait := sp.routerDebounceRemaining(list, now); wait > 0 {
		sp.mu.Lock()
		sp.scheduleRouterDebounceWakeLocked(wait, now)
		sp.mu.Unlock()
		return
	}
	hasHuman := len(fromHuman(list)) > 0
	if needNetRebuild && hasHuman && a.Status != "starting" {
		rctx, rcancel := context.WithTimeout(parent, 90*time.Second)
		rebuilt, _, newPane, _ := sp.relaunchRouterLossless(rctx, a.Pane, a.Kind, a.Session, "network-recover", true)
		rcancel()
		if !rebuilt {
			sp.mu.Lock()
			sp.routerLaunchAt = sp.now()
			sp.mu.Unlock()
			return
		}
		sp.mu.Lock()
		sp.routerNeedsNetRebuild = false
		if sp.routerErr != nil && sp.routerErr.Code == "network" {
			sp.routerErr = nil
		}
		sp.routerRetries = 0
		sp.cancelRouterRetryLocked()
		sp.clearBlockedTriggersLocked()
		sp.changedLocked()
		sp.mu.Unlock()
		if newPane != "" {
			a.Pane = newPane
		}
		a.Status = "idle"
		a.Ready = true
		stale = false
		busy = false
		live[routerName] = a
	}
	if !busy && sp.shouldDeferDeliveryForHandover(hasHuman, now) {
		return
	}
	if !busy && sp.maybeRotateIdleColdRouter(ctx, live, stale, now) {
		return
	}
	sp.deliverWithLive(parent, routerName, list, &a, stale)
}

func (sp *Super) dispatchWorkerTick(parent, ctx context.Context, target string, list []*Trigger, ref workerRef, a liveAgent, alive bool) {
	if !alive {
		sp.rerouteToRouter(target, list, ref)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if ref.generation != 0 && ((ref.paneID != "" && ref.paneID != a.Pane) || !sp.activeWorkerRefCurrent(ref)) {
		return
	}
	if sp.agentReadyForDelivery(ctx, target, a, false) && ctx.Err() == nil {
		// A prompt may already have been accepted when the transport fails.
		// Reserve the normal prompt timeout once ready, independent of probes.
		sp.deliverToSnapshot(parent, target, list, &a, false, ref)
	}
}

func (sp *Super) finalizeRouterTick(ctx context.Context, live map[string]liveAgent, plan *tickPlan, routerStale bool, now time.Time) {
	if a, ok := live[routerName]; ok && routerAtIdleBoundary(a.Status, routerStale) {
		sp.routerSettled(ctx, a.Pane)
	}
	hasRouterDeliveries := len(plan.deliveries[routerName]) > 0
	sp.checkHandoverAt(ctx, live, hasRouterDeliveries, now)
	sp.checkDream(ctx, live, hasRouterDeliveries, routerStale)
	sp.mu.Lock()
	stall := time.Duration(sp.st.Settings.StallMinutes) * time.Minute
	sp.mu.Unlock()
	sp.watchRouter(ctx, live, stall, routerStale, now)
}

// reconcileLiveBypassFlags inspects unverified native CLI (agy/claude/codex)
// router and worker panes in bypass mode via herdr's pane.process_info.
// When herdr restarted and restored a bare resume command (such as
// `agy --conversation <id>`) without bypass/model flags, idle panes are
// losslessly relaunched with full flags immediately while active panes are
// flagged to self-heal as soon as their current turn settles.
// Returns true if the router pane was relaunched during this tick.
func (sp *Super) reconcileLiveBypassFlags(ctx context.Context, live map[string]liveAgent, localOK bool, now time.Time) bool {
	return sp.reconcileBypassFlags(ctx, ctx, live, localOK, now)
}

const defaultBypassRecheckInterval = 30 * time.Second

func (sp *Super) bypassRecheckEvery() time.Duration {
	if sp != nil && sp.bypassRecheckInterval > 0 {
		return sp.bypassRecheckInterval
	}
	return defaultBypassRecheckInterval
}

func (sp *Super) bypassNeedsCheckLocked(pane string, now time.Time) bool {
	if !sp.bypassVerified[pane] {
		return true
	}
	lastCheck := sp.bypassCheckedAt[pane]
	if sp.bypassVerifiedPID[pane] == 0 {
		return !lastCheck.IsZero() && !now.IsZero() && now.Sub(lastCheck) >= sp.bypassRecheckEvery()
	}
	return lastCheck.IsZero() || (!now.IsZero() && now.Sub(lastCheck) >= sp.bypassRecheckEvery())
}

func (sp *Super) reconcileBypassFlags(ctx, parent context.Context, live map[string]liveAgent, localOK bool, now time.Time) bool {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return false
	}
	type target struct {
		isRouter    bool
		worker      workerRef
		name        string
		pane        string
		kind        string
		status      string
		session     string
		wantModel   string
		prevPID     int
		needsHeal   bool
		canRelaunch bool
	}
	var checkList []target

	sp.mu.Lock()
	eff := sp.effectiveRouterSettingsLocked()
	if eff.AskPermissions {
		sp.mu.Unlock()
		return false
	}
	if ra, ok := live[routerName]; ok && localOK && !sp.workerRecoveryBlocked && ra.Pane != "" && !sp.routerLaunching && !ra.LaunchPending {
		if sp.routerNeedsBypassRelaunch && sp.routerBypassPane != "" && sp.routerBypassPane != ra.Pane {
			// A newer router pane already replaced the pane that needed bypass self-heal.
			sp.routerNeedsBypassRelaunch = false
			sp.routerBypassPane = ""
			sp.routerBypassSession = ""
		}
		rk := kinds[ra.Kind]
		if rk == "" {
			rk = kinds[eff.RouterKind]
		}
		needsHeal := sp.routerNeedsBypassRelaunch && (sp.routerBypassPane == "" || sp.routerBypassPane == ra.Pane)
		if isStandaloneCustomKind(eff.RouterKind) {
			// Standalone plugin router is managed by its plugin manifest rather than native CLI relaunch.
		} else if isNativeBypassCheckedKind(rk) && (needsHeal || sp.bypassNeedsCheckLocked(ra.Pane, now)) {
			idle := (ra.Status == "idle" || ra.Status == "done") && sp.routerAskedAt.IsZero() && !sp.routerRetrying && sp.routerNudgeInFlight == nil
			sess := strings.TrimSpace(ra.Session)
			if sess == "" && needsHeal && sp.routerBypassSession != "" {
				sess = sp.routerBypassSession
			}
			checkList = append(checkList, target{
				isRouter:    true,
				name:        routerName,
				pane:        ra.Pane,
				kind:        rk,
				status:      ra.Status,
				session:     sess,
				wantModel:   strings.TrimSpace(eff.RouterModel),
				prevPID:     sp.bypassVerifiedPID[ra.Pane],
				needsHeal:   needsHeal,
				canRelaunch: idle,
			})
		}
	}
	for name, a := range live {
		w := sp.st.Workers[name]
		if w == nil || w.Ended || w.Hibernating || w.Stopped || w.PaneID == "" || sp.bypassRelaunching[w.Name] || sp.isQuarantinedWorkerLocked(w) {
			continue
		}
		if a.Pane == "" || a.Pane != w.PaneID || a.LaunchPending {
			continue
		}
		if isStandaloneCustomKind(w.Kind) {
			continue
		}
		wk := kinds[a.Kind]
		if wk == "" {
			wk = kinds[w.Kind]
		}
		if !isNativeBypassCheckedKind(wk) {
			continue
		}
		needs := sp.workerNeedsBypassRelaunch[w.Name]
		if !needs && !sp.bypassNeedsCheckLocked(a.Pane, now) {
			continue
		}
		sess := strings.TrimSpace(a.Session)
		if sess == "" {
			sess = strings.TrimSpace(w.Session)
		}
		idle := (a.Status == "idle" || a.Status == "done") && (w.Status == "idle" || w.Status == "done") && sess != ""
		checkList = append(checkList, target{
			name:        w.Name,
			worker:      sp.workerRefLocked(w),
			pane:        a.Pane,
			kind:        wk,
			status:      a.Status,
			session:     sess,
			prevPID:     sp.bypassVerifiedPID[a.Pane],
			needsHeal:   needs,
			canRelaunch: idle,
		})
	}
	sp.mu.Unlock()

	routerRelaunched := false
	for _, c := range checkList {
		drifted := c.needsHeal
		if !drifted {
			pctx, pcancel := context.WithTimeout(ctx, 3*time.Second)
			pi, err := sp.s.herdr.ProcessInfo(pctx, c.pane)
			pcancel()
			if err != nil {
				continue
			}
			var matched *PaneProcess
			for i := range pi.ForegroundProcesses {
				if matchesNativeAgentProcess(c.kind, pi.ForegroundProcesses[i]) {
					matched = &pi.ForegroundProcesses[i]
					break
				}
			}
			if matched == nil {
				continue
			}
			if c.prevPID > 0 && matched.PID > 0 && matched.PID != c.prevPID {
				sp.mu.Lock()
				delete(sp.bypassVerified, c.pane)
				delete(sp.bypassVerifiedPID, c.pane)
				delete(sp.bypassCheckedAt, c.pane)
				sp.mu.Unlock()
				log.Printf("bypass self-heal: native process PID changed on %s (%s, pane=%s, pid=%d->%d); re-verifying launch flags",
					c.name, c.kind, c.pane, c.prevPID, matched.PID)
			}
			argv := processArgv(*matched)
			if len(argv) == 0 {
				continue
			}
			if c.session == "" {
				c.session = explicitSessionArg(c.kind, argv)
			}
			drifted = liveArgvMissingBypass(c.kind, argv)
			if !drifted && c.isRouter {
				drifted = liveArgvBareRestoreMissingModel(c.kind, c.wantModel, argv)
			}
			if !drifted {
				sp.mu.Lock()
				if c.isRouter || sp.activeWorkerForRefLocked(c.worker) != nil {
					if sp.bypassVerified == nil {
						sp.bypassVerified = map[string]bool{}
					}
					sp.bypassVerified[c.pane] = true
					if matched.PID > 0 {
						if sp.bypassVerifiedPID == nil {
							sp.bypassVerifiedPID = map[string]int{}
						}
						sp.bypassVerifiedPID[c.pane] = matched.PID
					}
					if !now.IsZero() {
						if sp.bypassCheckedAt == nil {
							sp.bypassCheckedAt = map[string]time.Time{}
						}
						sp.bypassCheckedAt[c.pane] = now
					}
				}
				sp.mu.Unlock()
				continue
			}
			log.Printf("bypass self-heal: detected stripped launch flags on %s (%s, pane=%s, status=%s, argv=%q)", c.name, c.kind, c.pane, c.status, strings.Join(argv, " "))
		}
		if c.isRouter {
			if c.canRelaunch {
				relaunched, retired, keep := sp.relaunchRouterWithFlagsResult(ctx, c.pane, c.kind, c.session)
				if relaunched || (retired && (keep == "" || live[routerName].Pane == c.pane)) {
					routerRelaunched = true
				}
			} else {
				if obsolete, reason, keep := sp.checkRouterSessionObsolete(ctx, c.pane, c.kind, c.session); obsolete {
					log.Printf("bypass self-heal: skipped deferring obsolete router (%s): pane=%s session=%s keep=%s", reason, c.pane, c.session, keep)
					sp.clearRouterBypassState(c.pane)
					continue
				}
				sp.mu.Lock()
				sp.routerNeedsBypassRelaunch = true
				sp.routerBypassPane = c.pane
				sp.routerBypassSession = c.session
				sp.mu.Unlock()
			}
		} else {
			if c.canRelaunch && ctx.Err() == nil {
				// A restart needs time to close the old pane and bind the new one.
				rctx, cancel := context.WithTimeout(parent, 20*time.Second)
				sp.relaunchWorkerWithBypass(rctx, c.worker, c.kind, c.session)
				cancel()
			} else {
				sp.mu.Lock()
				if sp.activeWorkerForRefLocked(c.worker) != nil {
					if sp.workerNeedsBypassRelaunch == nil {
						sp.workerNeedsBypassRelaunch = map[string]bool{}
					}
					sp.workerNeedsBypassRelaunch[c.name] = true
				}
				sp.mu.Unlock()
			}
		}
	}
	return routerRelaunched
}
