package collie

import (
	"strings"
	"time"
)

type workerLiveSnapshot struct {
	at     time.Time
	byPane map[string]liveAgent
}

func (snap herdrSnapshot) workerLiveSnapshot() workerLiveSnapshot {
	live := workerLiveSnapshot{at: snap.at, byPane: make(map[string]liveAgent, len(snap.panes))}
	for _, p := range snap.panes {
		live.byPane[p.ID] = liveAgent{Pane: p.ID, Workspace: p.WorkspaceID, Kind: deref(p.Agent), Status: p.AgentStatus}
	}
	for _, a := range snap.agents {
		p := live.byPane[a.PaneID]
		if p.Workspace != "" && a.WorkspaceID != "" && p.Workspace != a.WorkspaceID {
			// The workspace changed between the two herdr reads.
			delete(live.byPane, a.PaneID)
			continue
		}
		p.Pane, p.Name = a.PaneID, deref(a.Name)
		p.Workspace = firstNonEmpty(a.WorkspaceID, p.Workspace)
		p.Kind = firstNonEmpty(deref(a.Agent), p.Kind)
		p.Status = firstNonEmpty(p.Status, a.AgentStatus)
		if a.Session != nil {
			p.Session = sessionID(a.Session.Kind, a.Session.Value)
		}
		live.byPane[a.PaneID] = p
	}
	return live
}

// Use the pane binding as the join key. An observation from before a worker
// was created, or one carrying a different workspace or session, cannot
// contribute status or receive metadata from the current worker.
func workerMatchesLivePane(w *Worker, a liveAgent, at time.Time) bool {
	return w.PaneID != "" && a.Pane != "" &&
		w.PaneID == a.Pane &&
		(at.IsZero() || (!at.Before(w.CreatedAt) && !at.Before(w.bindingAt))) &&
		(a.Name == "" || a.Name == w.Name) &&
		(w.WorkspaceID == "" || a.Workspace == "" || w.WorkspaceID == a.Workspace ||
			join(w.WorkspaceID, machineOf(a.Pane)) == a.Workspace) &&
		(w.Session == "" || a.Session == "" || w.Session == a.Session)
}

// workerKindMatchesLive reports whether a worker's configured engine kind is
// compatible with a live pane/agent kind after canonical alias normalization
// (e.g. antigravity <-> agy, cursor-agent <-> cursor, oh-my-pi <-> omp) and
// local plugin detect_as resolution.
func (s *Server) workerKindMatchesLive(workerKind, liveKind string) bool {
	wk := canonicalSessionKind(normalizeRouterLiveKind(workerKind))
	lk := canonicalSessionKind(normalizeRouterLiveKind(liveKind))
	if wk == "" || lk == "" {
		return true
	}
	if wk == lk {
		return true
	}
	if s != nil {
		if rk := s.resolveTranscriptKind(workerKind); rk != "" && rk == lk {
			return true
		}
		if rk := s.resolveTranscriptKind(liveKind); rk != "" && rk == wk {
			return true
		}
	}
	return false
}

type workerDisplayStatus struct {
	status      string
	askSilenced bool
}

// resolveWorkerDisplayStatus applies the same precedence to every view of a
// worker. The caller supplies live status only for a matching pane binding.
func resolveWorkerDisplayStatus(w *Worker, live string, staleWorking, silenceAsk bool) workerDisplayStatus {
	status := w.Status
	if w.Ended || w.Stopped || w.Hibernating || status == workerStatusGone || status == workerStatusFailed {
		return workerDisplayStatus{status: status}
	}
	if (status == "" || status == "shell") && isWorkerAgentKind(w.Kind) {
		status = workerStatusStarting
	}
	sticky := status == workerStatusError || status == workerStatusRetrying || status == workerStatusWaiting
	switch live {
	case workerStatusWorking:
		if !(staleWorking && (status == workerStatusError || status == workerStatusRetrying)) {
			status = live
		}
	case workerStatusIdle, workerStatusDone, workerStatusUnknown:
		if !sticky && !(status == workerStatusStarting && live == workerStatusUnknown) {
			status = live
		}
	case workerStatusBlocked, workerStatusWaiting:
		status = live
	}
	return workerDisplayStatus{status: status, askSilenced: status == workerStatusBlocked && silenceAsk}
}

func isWorkerAgentKind(kind string) bool {
	kind = strings.TrimSpace(kind)
	return kind != "" && !strings.EqualFold(kind, "shell")
}

func (sp *Super) workerAskSilencedLocked(w *Worker, now time.Time) bool {
	if w.Ended || w.Stopped || w.Name == "" || w.Name == routerName ||
		sp.st.Settings.AskPermissions || sp.workerBlockedSurfaced[w.Name] {
		return false
	}
	at := sp.workerBlockedSinceLocked(w.Name)
	return at.IsZero() || now.Sub(at) < sp.bypassBlockedGrace()
}

func (s *Server) workerLivePaneDisplayLocked(w *Worker, live workerLiveSnapshot, now time.Time) (workerDisplayStatus, string, bool) {
	if w.PaneID == "" || len(live.byPane) == 0 {
		return workerDisplayStatus{}, "", false
	}
	a, found := live.byPane[w.PaneID]
	if !found || !workerMatchesLivePane(w, a, live.at) {
		return workerDisplayStatus{}, "", false
	}
	status := ""
	if a.Kind != "" && !w.Ended && !w.Stopped && !w.Hibernating {
		status = s.seen.statusSince(a.Pane, a.Status, w.CreatedAt)
	}
	return s.sup.workerDisplayStatusLocked(w, status, now), a.Pane, true
}

func (s *Server) workerDisplayLocked(w *Worker, live workerLiveSnapshot, now time.Time) (workerDisplayStatus, string) {
	if display, pane, ok := s.workerLivePaneDisplayLocked(w, live, now); ok {
		return display, pane
	}
	return s.sup.workerDisplayStatusLocked(w, "", now), ""
}

func (sp *Super) workerDisplayStatusLocked(w *Worker, live string, now time.Time) workerDisplayStatus {
	if w.Ended || w.Stopped || w.Hibernating || w.Status == workerStatusGone || w.Status == workerStatusFailed {
		return workerDisplayStatus{status: w.Status}
	}
	mark := sp.workerStaleWorking[w.Name]
	return resolveWorkerDisplayStatus(w, live, mark.paneID != "" && mark.paneID == w.PaneID, sp.workerAskSilencedLocked(w, now))
}

func cloneWorkerForDisplay(w *Worker, display workerDisplayStatus) *Worker {
	cp := cloneWorker(w)
	normalizeWorkerViewMeta(cp)
	cp.Status, cp.AskSilenced = display.status, display.askSilenced
	cp.Aborted = isWorkerAborted(w)
	return cp
}

func (sp *Super) workerPaneDisplay(a liveAgent, at, now time.Time) (workerDisplayStatus, bool) {
	if sp == nil {
		return workerDisplayStatus{}, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return workerDisplayStatus{}, false
	}
	var w *Worker
	for _, candidate := range sp.st.Workers {
		if candidate == nil || !workerMatchesLivePane(candidate, a, at) || candidate.Name == routerName {
			continue
		}
		if w == nil || preferWorkerPane(candidate, w.Name, w.CreatedAt, !w.Ended && !w.Stopped) {
			w = candidate
		}
	}
	if w == nil {
		return workerDisplayStatus{}, false
	}
	return sp.workerDisplayStatusLocked(w, a.Status, now), true
}

// The per-pane snapshot contains only value fields. It can be compared to the
// last SSE projection to detect display changes even without a lifecycle event.
type workerPaneDisplay struct {
	name, kind, label, session, lastError string
	createdAt, bindingAt                  time.Time
	generation                            uint64
	run                                   [2]string
	hasRun, active                        bool
	retryCount                            int
	workerDisplayStatus
}

type workerStateSnap struct {
	lastReadEntryID string
	generation      uint64
	byPane          map[string]workerPaneDisplay
}

func (snap *workerStateSnap) add(w *Worker, display workerDisplayStatus, pane string) {
	if snap.byPane == nil {
		snap.byPane = map[string]workerPaneDisplay{}
	}
	active := !w.Ended && !w.Stopped
	if prev, ok := snap.byPane[pane]; ok && !preferWorkerPane(w, prev.name, prev.createdAt, prev.active) {
		return
	}
	p := workerPaneDisplay{
		name: w.Name, kind: strings.TrimSpace(w.Kind), label: cleanWorkerLabel(w.Label), session: w.Session,
		createdAt: w.CreatedAt, bindingAt: w.bindingAt, generation: w.generation, active: active, workerDisplayStatus: display,
	}
	if _, _, run := resolveWorkerEffectiveRun(w); run != nil {
		p.run, p.hasRun = *run, true
	}
	p.lastError, p.retryCount = w.LastError, w.RetryCount
	snap.byPane[pane] = p
}

func preferWorkerPane(w *Worker, name string, createdAt time.Time, active bool) bool {
	// Resolve duplicate bindings consistently when the pane has no agent name.
	if live := !w.Ended && !w.Stopped; live != active {
		return live
	}
	return w.CreatedAt.After(createdAt) || (w.CreatedAt.Equal(createdAt) && w.Name < name)
}

func (s *Server) workerStateSnapshot(live workerLiveSnapshot, now time.Time) workerStateSnap {
	if s.sup == nil {
		return workerStateSnap{}
	}
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return s.workerStateSnapshotLocked(live, now)
}

func (s *Server) workerStateSnapshotLocked(live workerLiveSnapshot, now time.Time) workerStateSnap {
	sp := s.sup
	if sp == nil || sp.st == nil {
		return workerStateSnap{}
	}
	snap := workerStateSnap{lastReadEntryID: sp.st.LastReadEntryID, generation: sp.sseGeneration()}
	if len(live.byPane) == 0 {
		return snap
	}
	for _, w := range sp.st.Workers {
		if w == nil || w.PaneID == "" {
			continue
		}
		if display, pane, ok := s.workerLivePaneDisplayLocked(w, live, now); ok {
			snap.add(w, display, pane)
		}
	}
	return snap
}
