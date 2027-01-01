package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

func (sp *Super) observeCanonicalRouterLocked(a liveAgent, now time.Time) {
	if sp == nil || strings.TrimSpace(a.Pane) == "" {
		return
	}
	pane := strings.TrimSpace(a.Pane)
	kind := canonicalSessionKind(normalizeRouterLiveKind(a.Kind))
	sess := strings.TrimSpace(a.Session)
	cur := sp.routerCanonicalLocked()
	if cur == nil {
		sp.setRouterCanonicalLocked(&routerCanonicalState{
			PaneID:     pane,
			Kind:       kind,
			Session:    sess,
			Generation: 1,
			UpdatedAt:  now,
		})
		return
	}
	if cur.PaneID == pane {
		if (sess != "" && cur.Session != sess) || (kind != "" && cur.Kind != kind) {
			next := *cur
			if kind != "" {
				next.Kind = kind
			}
			if sess != "" {
				next.Session = sess
			}
			next.UpdatedAt = now
			sp.setRouterCanonicalLocked(&next)
		}
		return
	}
	if sess != "" && cur.Session != "" && cur.Session == sess {
		// Same canonical session restored under a new pane ID after herdr restart.
		next := *cur
		next.PaneID = pane
		if kind != "" {
			next.Kind = kind
		}
		next.UpdatedAt = now
		sp.setRouterCanonicalLocked(&next)
	}
}

// isEndedRouterSession reports whether (kind, session) was already archived as
// a retired local router session (e.g. completed handover, idle rotation,
// fallback switch, or dream). Must be called WITHOUT holding sp.mu.
func (sp *Super) isEndedRouterSession(kind, session string) bool {
	if sp == nil {
		return false
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return false
	}
	kind = canonicalSessionKind(normalizeRouterLiveKind(kind))
	matches := func(e *Ended) bool {
		if e == nil || e.Name != routerName || e.Machine != "" || strings.TrimSpace(e.Session) != session {
			return false
		}
		if kind != "" && e.Kind != "" && canonicalSessionKind(normalizeRouterLiveKind(e.Kind)) != kind {
			return false
		}
		return true
	}
	if sp.db != nil {
		var raw string
		if sp.db.QueryRow(`SELECT v FROM kv WHERE k='ended_sessions'`).Scan(&raw) == nil && strings.TrimSpace(raw) != "" {
			var list []*Ended
			if json.Unmarshal([]byte(raw), &list) == nil {
				for _, e := range list {
					if matches(e) {
						return true
					}
				}
			}
		}
	}
	rdir := ""
	if sp.dir != "" {
		rdir = sp.routerDir()
	}
	history.Lock()
	defer history.Unlock()
	if sp.s != nil {
		sp.s.loadHistory()
	}
	for _, e := range history.list {
		if !matches(e) {
			continue
		}
		if rdir != "" && e.Cwd != "" && !sameCleanPath(e.Cwd, rdir) {
			continue
		}
		return true
	}
	return false
}

func (sp *Super) workspaceOfPane(ctx context.Context, paneID string) string {
	paneID = strings.TrimSpace(paneID)
	if paneID == "" {
		return ""
	}
	if sp != nil && sp.s != nil && sp.s.herdr != nil {
		var p Pane
		if err := sp.s.herdr.Call(ctx, "pane.get", map[string]any{"pane_id": paneID}, &struct {
			Pane *Pane `json:"pane"`
		}{&p}); err == nil && strings.TrimSpace(p.WorkspaceID) != "" {
			return strings.TrimSpace(p.WorkspaceID)
		}
	}
	local, machine := split(paneID)
	if ws, _, ok := strings.Cut(local, ":"); ok && ws != "" {
		return join(ws, machine)
	}
	return ""
}

func (sp *Super) clearRouterBypassState(paneID string) {
	if sp == nil {
		return
	}
	paneID = strings.TrimSpace(paneID)
	sp.mu.Lock()
	if paneID != "" {
		delete(sp.bypassVerified, paneID)
		delete(sp.bypassVerifiedPID, paneID)
		delete(sp.bypassCheckedAt, paneID)
	}
	if paneID == "" || sp.routerBypassPane == "" || sp.routerBypassPane == paneID {
		sp.routerNeedsBypassRelaunch = false
		sp.routerBypassPane = ""
		sp.routerBypassSession = ""
	}
	sp.mu.Unlock()
}

// closeRouterPaneOnly closes ONLY obsoletePane's workspace without closing
// keepPane or unrelated router workspaces, and cleans up stale state bound to
// obsoletePane.
func (sp *Super) closeRouterPaneOnly(ctx context.Context, obsoletePane, keepPane string) {
	if sp == nil {
		return
	}
	obsoletePane = strings.TrimSpace(obsoletePane)
	keepPane = strings.TrimSpace(keepPane)
	if obsoletePane == "" || obsoletePane == keepPane {
		return
	}
	if sp.s != nil && sp.s.herdr != nil {
		closeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		obsWS := sp.workspaceOfPane(closeCtx, obsoletePane)
		keepWS := ""
		if keepPane != "" {
			keepWS = sp.workspaceOfPane(closeCtx, keepPane)
		}
		if obsWS != "" && (keepWS == "" || obsWS != keepWS) {
			sp.s.herdr.Call(closeCtx, "workspace.close", map[string]any{"workspace_id": obsWS}, nil)
		}
		sp.s.herdr.ForgetPane(obsoletePane)
	}
	sp.clearRouterBypassState(obsoletePane)
}

func (sp *Super) liveLocalRouterAgents(ctx context.Context) ([]liveAgent, bool) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return nil, false
	}
	_, candidates, ok := sp.routerTickSnapshot(ctx)
	return candidates, ok
}

// checkRouterSessionObsolete verifies before any router self-heal/resurrection
// whether (oldPane, kind, sessionID) has already completed handover, is part
// of an active/persisted handover, or has been superseded by a newer canonical
// router. Must be called WITHOUT holding sp.mu.
func (sp *Super) checkRouterSessionObsolete(ctx context.Context, oldPane, kind, sessionID string) (obsolete bool, reason string, keepPane string) {
	if sp == nil {
		return false, "", ""
	}
	oldPane = strings.TrimSpace(oldPane)
	sessionID = strings.TrimSpace(sessionID)
	canonKind := canonicalSessionKind(normalizeRouterLiveKind(kind))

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

	liveRouters, liveOK := sp.liveLocalRouterAgents(ctx)
	findBestKeep := func() string {
		var best string
		bestScore := -1
		for _, a := range liveRouters {
			if a.Pane == "" || a.Pane == oldPane {
				continue
			}
			if a.Session != "" && sp.isEndedRouterSession(a.Kind, a.Session) {
				continue
			}
			if hCopy != nil && hCopy.matchesPaneOrSession(a.Pane, a.Kind, a.Session) {
				continue
			}
			score := 1
			if canonCopy != nil {
				if canonCopy.PaneID != "" && a.Pane == canonCopy.PaneID {
					score += 200
				}
				if canonCopy.Session != "" && a.Session != "" && a.Session == canonCopy.Session {
					score += 150
				}
			}
			if verified[a.Pane] {
				score += 50
			}
			if a.Ready {
				score += 10
			}
			if score > bestScore {
				bestScore = score
				best = a.Pane
			}
		}
		return best
	}

	// 1. Session already archived as a completed handover / rotated router.
	if sessionID != "" && sp.isEndedRouterSession(canonKind, sessionID) {
		return true, "session_ended_handover", findBestKeep()
	}

	// 2. Session or pane matches an in-flight or persisted handover across Hub restart.
	if hCopy != nil && hCopy.matchesPaneOrSession(oldPane, canonKind, sessionID) {
		return true, "handover_in_progress", findBestKeep()
	}

	// 3. Superseded by persisted/in-memory canonical router state.
	if canonCopy != nil {
		if canonCopy.Session != "" && sessionID != "" && canonCopy.Session != sessionID {
			return true, "superseded_by_canonical_session", findBestKeep()
		}
		if canonCopy.PaneID != "" && oldPane != "" && canonCopy.PaneID != oldPane {
			for _, a := range liveRouters {
				if a.Pane == canonCopy.PaneID && (a.Session == "" || !sp.isEndedRouterSession(a.Kind, a.Session)) {
					return true, "superseded_by_canonical_pane", canonCopy.PaneID
				}
			}
		}
	}

	// 4. Fresh live herdr verification guards against TOCTOU races and dual routers.
	if liveOK {
		var oldLive *liveAgent
		for i := range liveRouters {
			if liveRouters[i].Pane == oldPane {
				cp := liveRouters[i]
				oldLive = &cp
				break
			}
		}
		if oldLive == nil {
			return true, "pane_no_longer_live", findBestKeep()
		}
		liveSess := strings.TrimSpace(oldLive.Session)
		if liveSess != "" && sp.isEndedRouterSession(firstNonEmpty(oldLive.Kind, canonKind), liveSess) {
			return true, "session_ended_handover", findBestKeep()
		}
		if sessionID != "" && liveSess != "" && liveSess != sessionID {
			return true, "session_changed", oldPane
		}
		if keep := findBestKeep(); keep != "" {
			for _, a := range liveRouters {
				if a.Pane != keep {
					continue
				}
				if (canonCopy != nil && (a.Pane == canonCopy.PaneID || (canonCopy.Session != "" && a.Session == canonCopy.Session))) ||
					(a.Session != "" && sessionID != "" && a.Session != sessionID) ||
					verified[a.Pane] {
					return true, "superseded_by_live_canonical", keep
				}
			}
		}
	}

	return false, "", ""
}

func (sp *Super) closeRouterWorkspaces(ctx context.Context, paneID string) {
	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	if paneID != "" {
		if wsID := sp.workspaceOfPane(ctx, paneID); wsID != "" {
			sp.s.herdr.Call(ctx, "workspace.close", map[string]any{"workspace_id": wsID}, nil)
		}
	}
	sp.closeWorkspaces(ctx, routerLabel)
	sp.s.herdr.ForgetName(routerName)
}

// closeStaleRouterWorkspaces removes router workspaces whose agent has exited,
// so a crashed router does not leave an orphan shell behind.
func (sp *Super) closeStaleRouterWorkspaces(ctx context.Context) {
	wss, err := sp.s.herdr.workspacesOnMachine(ctx, "")
	if err != nil {
		return
	}
	for _, ws := range wss {
		if _, m := split(ws.ID); ws.Label == routerLabel && m == "" {
			sp.s.herdr.Call(ctx, "workspace.close", map[string]any{"workspace_id": ws.ID}, nil)
		}
	}
}

func (sp *Super) RestartRouter(ctx context.Context) error {
	sp.mu.Lock()
	sp.routerLastModelColdRestartAt = time.Time{}
	sp.routerModelColdRestartKey = ""
	sp.routerModelColdRestartIDs = nil
	sp.mu.Unlock()
	return sp.restartRouter(ctx, false)
}

func (sp *Super) restartRouter(ctx context.Context, silent bool) error {
	var routerPane string
	if live, _, ok := sp.routerTickSnapshot(ctx); ok {
		if a, ok := live[routerName]; ok {
			routerPane = a.Pane
		}
	}
	return sp.restartRouterOverlapped(ctx, routerPane, silent)
}

// restartRouterOverlapped overlaps closing the pre-captured old router
// workspace(s) with cold-starting the fresh empty CLI process. A strict
// single-writer barrier (closeDone waited inside ensureRouterLaunch before
// clearing routerLaunching / recording canonical router) guarantees Turn 1 is
// never delivered until the old router has completely closed and memory/
// writes are finished.
func (sp *Super) restartRouterOverlapped(ctx context.Context, oldPane string, silent bool) error {
	sp.verifyInstructionsGuard(true)
	oldPane = strings.TrimSpace(oldPane)
	var oldWSIDs []string
	seenWS := map[string]bool{}
	addWS := func(wsID string) {
		wsID = strings.TrimSpace(wsID)
		if wsID == "" || seenWS[wsID] {
			return
		}
		seenWS[wsID] = true
		oldWSIDs = append(oldWSIDs, wsID)
	}
	listedOldWS := true
	if sp.s != nil && sp.s.herdr != nil {
		snapCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		if oldPane != "" {
			addWS(sp.workspaceOfPane(snapCtx, oldPane))
		}
		if wss, err := sp.s.herdr.workspacesOnMachine(snapCtx, ""); err == nil {
			for _, ws := range wss {
				if _, m := split(ws.ID); ws.Label == routerLabel && m == "" {
					addWS(ws.ID)
				}
			}
		} else {
			listedOldWS = false
		}
		cancel()
		if oldPane != "" {
			sp.s.herdr.ForgetPane(oldPane)
		}
		sp.s.herdr.ForgetName(routerName)
	}
	if oldPane != "" {
		sp.clearRouterBypassState(oldPane)
	}

	sp.mu.Lock()
	sp.resetRouterForRestartLocked()
	sp.routerOverlappedClosings++
	sp.mu.Unlock()
	sp.flush()

	var closeDone chan struct{}
	var closeClean atomic.Bool
	if len(oldWSIDs) > 0 && sp.s != nil && sp.s.herdr != nil {
		closeDone = make(chan struct{})
		go func(ids []string, listedAll bool) {
			defer close(closeDone)
			cctx, ccancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer ccancel()
			allOK := listedAll
			for _, wsID := range ids {
				if err := sp.s.herdr.Call(cctx, "workspace.close", map[string]any{"workspace_id": wsID}, nil); err != nil && !isHerdrNotFoundErr(err) {
					allOK = false
				}
			}
			if allOK {
				closeClean.Store(true)
			}
		}(oldWSIDs, listedOldWS)
	}

	started := sp.ensureRouterLaunch(ctx, silent, closeDone, &closeClean, true, true)
	if !started {
		if closeDone != nil {
			select {
			case <-closeDone:
			case <-time.After(10 * time.Second):
				log.Printf("router overlapped close wait timed out (deferred restart)")
			}
		}
		retryNow := false
		sp.mu.Lock()
		if sp.routerOverlappedClosings > 0 {
			sp.routerOverlappedClosings--
		}
		if !sp.hubUpdating && sp.s != nil && sp.s.herdr != nil {
			if sp.routerLaunching {
				if !sp.routerRestartQueued {
					sp.routerRestartQueued = true
					sp.routerRestartQueuedSilent = silent
				} else if !silent {
					sp.routerRestartQueuedSilent = false
				}
			} else if sp.routerErr == nil || sp.routerErr.Code != "auth" {
				retryNow = true
			}
		}
		sp.notifyPendingUpdateWakeLocked()
		sp.mu.Unlock()
		if retryNow {
			return sp.restartRouter(ctx, silent)
		}
		sp.wakeRouterLoop()
	}
	return nil
}

func isWorkerErrorTrigger(t *Trigger) bool {
	if t == nil || t.Source != "worker" {
		return false
	}
	if t.Meta != nil {
		kind := t.Meta[triggerMetaKind]
		if kind == workerTriggerError || kind == workerTriggerStartFailure || t.Meta["quota_exhausted"] == "true" || t.Meta["error_kind"] != "" {
			return true
		}
	}
	return len(t.Meta) == 0 && strings.Contains(t.Text, "stopped on an error")
}

func (sp *Super) resetRouterForRestartLocked() {
	blocked := slices.Clone(sp.routerBlockedTriggersLocked())
	blockedSet := make(map[string]bool, len(blocked))
	for _, bid := range blocked {
		blockedSet[bid] = true
	}
	interruptedAsked := sp.routerAskedAt
	interruptedDA := cloneDeliverAfter(sp.routerTurnDeliverAfter)
	hadTurnReply := !interruptedAsked.IsZero() && sp.hasCollieReplySinceLocked(interruptedAsked)
	var interruptedIDs []string
	var requeueWorkerErrIDs []string
	if !sp.routerAskedAt.IsZero() || sp.routerRetrying || len(sp.routerPendingAck) > 0 {
		for _, id := range sp.routerTurnTriggers {
			if id != "" && !blockedSet[id] {
				interruptedIDs = append(interruptedIDs, id)
				if !hadTurnReply && sp.st != nil && !sp.isRouterTriggerHandledLocked(id) && isWorkerErrorTrigger(sp.st.trigger(id)) {
					requeueWorkerErrIDs = append(requeueWorkerErrIDs, id)
				}
			}
		}
		for _, ack := range sp.routerPendingAck {
			for _, id := range ack.TriggerIDs {
				if id != "" && !blockedSet[id] {
					interruptedIDs = append(interruptedIDs, id)
					if sp.st != nil && !sp.isRouterTriggerHandledLocked(id) && isWorkerErrorTrigger(sp.st.trigger(id)) {
						requeueWorkerErrIDs = append(requeueWorkerErrIDs, id)
					}
				}
			}
		}
	}
	sp.resetRouterTurnStateLocked()
	sp.resetRouterBaselineLocked(true)
	sp.routerLaunchAt = time.Time{}
	sp.routerErr = nil
	sp.routerNeedsNetRebuild = false
	sp.routerWindowProbe = nil
	if len(blocked) > 0 {
		sp.requeueTriggersForRouterLocked(blocked)
		sp.clearBlockedTriggersLocked()
	}
	if len(requeueWorkerErrIDs) > 0 {
		sp.requeueTriggersForRouterLocked(requeueWorkerErrIDs)
	}
	if len(interruptedIDs) > 0 {
		now := sp.now()
		sp.markMissedChatTriggersLocked(interruptedIDs, interruptedAsked, interruptedDA, "interrupted", now)
		sp.settleRunningTimerTriggersLocked(interruptedIDs, timerRunStatusFailed, "", now)
	}
	sp.changedLocked()
}

// followLocked is the soonest one-off timer Collie set itself ("in 30m",
// "at …"): a follow-up. Routines like a weekday check are not one.
func (sp *Super) followLocked() *followView {
	var f *followView
	for _, t := range sp.st.Timers {
		if t.Enabled && t.Owner != "you" && (strings.HasPrefix(t.Spec, "in ") || strings.HasPrefix(t.Spec, "at ")) && t.NextRun.After(time.Now()) {
			if f == nil || t.NextRun.Before(f.Next) {
				f = &followView{Next: t.NextRun, NextText: clip(firstLine(t.Text), 80)}
			}
		}
	}
	return f
}

// routerReadFile keeps a copy of the ROUTER.md the running Collie read.
const routerReadFile = ".router-read.md"

// routerDocChanged: ROUTER.md was just written (a new build, new settings).
// The running Collie read it when its session began; if it now says
// something else, have it read it again.
func (sp *Super) routerDocChanged(dir string, doc []byte) {
	read, err := os.ReadFile(filepath.Join(dir, routerReadFile))
	if err != nil || bytes.Equal(read, doc) {
		return // no session has read it yet, or nothing changed
	}
	os.WriteFile(filepath.Join(dir, routerReadFile), doc, 0o600)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if t := sp.rereadTrig; t != nil && t.Status == "queued" {
		return // already asked
	}
	sp.rereadTrig = sp.ingestLocked("system", mainThread, "collie", "ROUTER.md changed (a new Collie build or new settings). Re-read it now and work by it from here on. Nothing to tell the human.", "", "", "")
}

// routerReadsFresh: a new session is starting and reads ROUTER.md as it is.
func (sp *Super) routerReadsFresh() {
	dir := sp.routerDir()
	if b, err := os.ReadFile(filepath.Join(dir, "ROUTER.md")); err == nil {
		os.WriteFile(filepath.Join(dir, routerReadFile), b, 0o600)
	}
	sp.mu.Lock()
	if t := sp.rereadTrig; t != nil && t.Status == "queued" {
		t.Status = "ignored" // it reads them anyway
	}
	sp.rereadTrig = nil
	sp.mu.Unlock()
}

const routerMasterFile = "ROUTER.md"

// routerInstructionMirrors lists the engine-specific instruction filenames
// auto-discovered by supported router CLIs in the router working directory.
// Each is maintained as a relative symlink -> "ROUTER.md" (with a plain-copy
// fallback when the underlying filesystem disallows symlinks).
var routerInstructionMirrors = []string{"CLAUDE.md", "AGENTS.md", "GEMINI.md"}

// symlinkRouterMirrorFn is overridden in unit tests to exercise restricted
// filesystems where os.Symlink is unsupported or denied.
var symlinkRouterMirrorFn = os.Symlink

// routerInstructionFile returns the primary engine-native project instruction
// filename auto-loaded by routerKind.
func routerInstructionFile(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if canon, ok := kinds[k]; ok {
		k = canon
	}
	switch k {
	case "", "claude":
		return "CLAUDE.md"
	case "agy", "antigravity", "gemini", "gemini-cli":
		return "GEMINI.md"
	default:
		// codex, cursor, doubao, pi, omp, and generic ACP/TUI plugins read
		// AGENTS.md; ROUTER.md is the single regular-file source of truth.
		return "AGENTS.md"
	}
}

func writeRouterMasterFile(dir string, doc []byte) error {
	dst := filepath.Join(dir, routerMasterFile)
	if fi, err := os.Lstat(dst); err == nil && (fi.Mode()&os.ModeSymlink != 0 || fi.IsDir()) {
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	}
	if existing, err := os.ReadFile(dst); err == nil && bytes.Equal(existing, doc) {
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".router-md-*.tmp")
	if err != nil {
		return os.WriteFile(dst, doc, 0o600)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(doc); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	_ = tmp.Chmod(0o600)
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return os.WriteFile(dst, doc, 0o600)
	}
	return nil
}

// syncRouterInstructionMirror ensures dir/<mirrorName> is a relative symlink to
// "ROUTER.md". If it already points to "ROUTER.md", it skips without touching
// the inode; if it is a legacy duplicate file or wrong symlink, it replaces it
// with os.Symlink("ROUTER.md", dst), falling back to a plain file copy only
// when symlinks fail on the host filesystem.
func syncRouterInstructionMirror(dir, mirrorName string, doc []byte) error {
	dst := filepath.Join(dir, mirrorName)
	if fi, err := os.Lstat(dst); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			if target, rerr := os.Readlink(dst); rerr == nil && target == routerMasterFile {
				return nil
			}
		}
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := symlinkRouterMirrorFn(routerMasterFile, dst); err == nil {
		return nil
	}
	// Fallback for filesystems where symlinks are disabled/unsupported.
	_ = os.Remove(dst)
	return os.WriteFile(dst, doc, 0o600)
}

func (sp *Super) writeRouterFiles() error {
	dir := sp.routerDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sp.mu.Lock()
	st := sp.st.Settings
	sp.mu.Unlock()
	replyGuide := "concise, expand on demand"
	if st.ReplyChars > 0 {
		replyGuide = fmt.Sprintf("concise (~%dch), expand on demand", st.ReplyChars)
	}
	wkind := st.WorkerKind
	wcwd := sp.s.tilde(st.WorkerCwd)
	bin := sp.cliBin()
	permsMode := "bypass"
	if st.AskPermissions {
		permsMode = "ask-before-tool"
	}
	defaultsParts := []string{"kind " + wkind, "cwd " + wcwd}
	if m := strings.TrimSpace(st.WorkerMachine); m != "" {
		defaultsParts = append(defaultsParts, "machine "+m)
	}
	if m := strings.TrimSpace(st.WorkerModel); m != "" {
		defaultsParts = append(defaultsParts, "model "+m)
	}
	if e := sp.resolveEffortForEngine(st.WorkerKind, st.WorkerModel, st.WorkerEffort, st.EngineDefaultEfforts); e != "" {
		defaultsParts = append(defaultsParts, "effort "+e)
	}
	defaultsParts = append(defaultsParts, "permissions "+permsMode)
	wdefaults := strings.Join(defaultsParts, ", ")
	layout := "  " + strings.ReplaceAll(memoryLayout, "\n", "\n  ")
	doc := strings.NewReplacer(
		"{{LAYOUT}}", layout,
		"{{MEMDIR}}", sp.routerMemDisplayDir(),
		"{{BIN}}", bin,
		"{{REPLY_GUIDE}}", replyGuide,
		"{{WKIND}}", wkind,
		"{{WDEFAULTS}}", wdefaults,
		"{{PERMS}}", permsMode,
		"{{BUDGET}}", fmt.Sprint(upFrontBudget>>10),
	).Replace(routerDoc)
	docBytes := []byte(doc)
	if err := writeRouterMasterFile(dir, docBytes); err != nil {
		return err
	}
	for _, mirror := range routerInstructionMirrors {
		if err := syncRouterInstructionMirror(dir, mirror, docBytes); err != nil {
			return err
		}
	}
	sp.routerDocChanged(dir, docBytes)
	cleanupLegacyRouterGuardFiles(dir)
	// Claude Code asks before every shell command when AskPermissions is enabled;
	// pre-allow collie CLI, memory/ housekeeping, and read-only peeks without
	// adding artificial deny hard-locks that diverge from other router engines.
	// Note: DISABLE_AUTO_COMPACT=1 is injected strictly per-process via Herdr's
	// CreateWorkspaceWithEnv (claudeWorkspaceEnvForAgent) and custom-command
	// launch env (applyManagedClaudeRouterEnv) so it never leaks from
	// router/.claude/settings.json into Dream sessions that share router/.
	perms, _ := json.MarshalIndent(map[string]any{
		"permissions": map[string]any{
			"allow": collieAllow(sp.bin, append(memoryRules(dir),
				// Read-only peeks at a worker's terminal.
				"Bash(herdr agent read:*)", "Bash(herdr agent list:*)", "Bash(herdr agent get:*)", "Bash(herdr pane read:*)")...),
		},
	}, "", "  ")
	os.MkdirAll(filepath.Join(dir, ".claude"), 0o700)
	if err := os.WriteFile(filepath.Join(dir, ".claude", "settings.json"), perms, 0o600); err != nil {
		return err
	}
	sp.ensureMemory()
	return nil
}
