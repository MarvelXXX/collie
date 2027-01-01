package collie

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type modelColdRestartFakeState struct {
	mu            sync.Mutex
	liveWS        map[string]string // wsID -> paneID
	paneName      map[string]string // paneID -> agent name
	paneSession   map[string]string // paneID -> session ID
	screenByPane  map[string]string
	closedWS      []string
	createdWS     []string
	startedPanes  []string
	prompts       []string
	nextWS        int
	defaultScreen string
	paneReadErr   *HerdrError
	onAgentList   func()
	onPaneRead    func()
}

func stubAgyBinForTest(t *testing.T) {
	t.Helper()
	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "agy")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev, hadPrev := binCache.Load("agy")
	binCache.Store("agy", fakeBin)
	t.Cleanup(func() {
		if hadPrev {
			binCache.Store("agy", prev)
		} else {
			binCache.Delete("agy")
		}
	})
}

func newModelColdRestartTestSuper(t *testing.T, initialScreen string) (*Super, *modelColdRestartFakeState) {
	t.Helper()
	stubAgyBinForTest(t)
	st := &modelColdRestartFakeState{
		liveWS:        map[string]string{"w-old": "w-old:p1"},
		paneName:      map[string]string{"w-old:p1": routerName},
		paneSession:   map[string]string{"w-old:p1": "sess-old-1"},
		screenByPane:  map[string]string{"w-old:p1": initialScreen},
		defaultScreen: "Reply with `collie reply`.\n❯ \n",
	}

	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	loaded, err := loadState(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the Unix socket path under the 108-byte sun_path limit even when
	// TMPDIR is nested deep under a cache directory.
	sockDir, err := os.MkdirTemp("/tmp", "cmcr-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "h.sock")
	startFakeHerdrSocket(t, sock, func(method string, params map[string]any) (any, *HerdrError, bool) {
		switch method {
		case "pane.get":
			pid, _ := params["pane_id"].(string)
			ws, _, _ := strings.Cut(pid, ":")
			return map[string]any{"pane": map[string]any{"pane_id": pid, "workspace_id": ws}}, nil, false
		case "pane.read":
			st.mu.Lock()
			readHook := st.onPaneRead
			readErr := st.paneReadErr
			st.mu.Unlock()
			if readHook != nil {
				readHook()
			}
			if readErr != nil {
				return nil, readErr, false
			}
			pid, _ := params["pane_id"].(string)
			st.mu.Lock()
			text, ok := st.screenByPane[pid]
			if !ok {
				text = st.defaultScreen
			}
			st.mu.Unlock()
			return map[string]any{"read": map[string]any{"text": text, "revision": 1}}, nil, false
		case "agent.list":
			st.mu.Lock()
			hook := st.onAgentList
			st.mu.Unlock()
			if hook != nil {
				hook()
			}
			st.mu.Lock()
			var agents []map[string]any
			for pid, nm := range st.paneName {
				if nm == "" {
					continue
				}
				a := map[string]any{
					"pane_id":      pid,
					"name":         nm,
					"agent":        "agy",
					"agent_status": "idle",
					"ready":        true,
				}
				if sess := st.paneSession[pid]; sess != "" {
					a["agent_session"] = map[string]any{"kind": "id", "value": sess}
				}
				agents = append(agents, a)
			}
			st.mu.Unlock()
			return map[string]any{"agents": agents}, nil, false
		case "agent.prompt":
			text, _ := params["text"].(string)
			st.mu.Lock()
			st.prompts = append(st.prompts, text)
			st.mu.Unlock()
			return map[string]any{}, nil, false
		case "workspace.list":
			st.mu.Lock()
			var wss []map[string]any
			for ws := range st.liveWS {
				wss = append(wss, map[string]any{"workspace_id": ws, "label": routerLabel})
			}
			st.mu.Unlock()
			return map[string]any{"workspaces": wss}, nil, false
		case "workspace.close":
			wsID, _ := params["workspace_id"].(string)
			st.mu.Lock()
			st.closedWS = append(st.closedWS, wsID)
			if pid, ok := st.liveWS[wsID]; ok {
				delete(st.paneName, pid)
				delete(st.liveWS, wsID)
			}
			st.mu.Unlock()
			return map[string]any{}, nil, false
		case "workspace.create":
			st.mu.Lock()
			st.nextWS++
			wsID := fmt.Sprintf("w-new-%d", st.nextWS)
			pid := wsID + ":p1"
			st.liveWS[wsID] = pid
			st.paneSession[pid] = fmt.Sprintf("sess-new-%d", st.nextWS)
			st.createdWS = append(st.createdWS, wsID)
			st.mu.Unlock()
			return map[string]any{
				"workspace": map[string]any{"workspace_id": wsID},
				"root_pane": map[string]any{"pane_id": pid},
			}, nil, false
		case "agent.start":
			pid, _ := params["pane_id"].(string)
			nm, _ := params["name"].(string)
			st.mu.Lock()
			for otherPID, otherNM := range st.paneName {
				if otherPID != pid && otherNM == nm {
					st.mu.Unlock()
					return nil, &HerdrError{Code: "agent_name_taken", Message: "name already taken: " + nm}, false
				}
			}
			st.paneName[pid] = nm
			st.startedPanes = append(st.startedPanes, pid)
			st.mu.Unlock()
			return map[string]any{}, nil, false
		case "agent.rename":
			target, _ := params["target"].(string)
			newNM, _ := params["name"].(string)
			st.mu.Lock()
			for otherPID, otherNM := range st.paneName {
				if otherPID != target && otherNM == newNM {
					st.mu.Unlock()
					return nil, &HerdrError{Code: "agent_name_taken", Message: "rename conflict: " + newNM}, false
				}
			}
			st.paneName[target] = newNM
			st.mu.Unlock()
			return map[string]any{}, nil, false
		default:
			return map[string]any{}, nil, false
		}
	})
	herdr := newHerdr(sock, "hub", dir)
	srv := &Server{herdr: herdr, home: dir, engineLookup: engineTestLookup("agy", "claude")}
	sp := &Super{
		s:    srv,
		db:   db,
		dir:  dir,
		bin:  "collie",
		st:   loaded,
		subs: map[chan struct{}]bool{},
		workerRuntime: workerRuntime{
			lastScreen:  map[string]screenMark{},
			transcripts: map[string]*transcript{},
			noAgent:     map[string]time.Time{},
		},
	}
	srv.sup = sp
	sp.mu.Lock()
	sp.st.Settings.RouterKind = "antigravity"
	sp.st.Settings.RouterModel = "example-model"
	sp.st.Settings.WorkerKind = "claude"
	sp.mu.Unlock()
	herdr.Remember("w-old:p1", routerName)
	t.Cleanup(func() {
		sp.cancelRouterRetry()
		waitRouterLaunchDone(t, sp)
		sp.waitMemorySnapshots(context.Background())
		st.mu.Lock()
		didCreate := len(st.createdWS) > 0
		st.mu.Unlock()
		if didCreate {
			waitRouterFilesSettled(t, sp.dir)
		}
	})
	return sp, st
}

func (st *modelColdRestartFakeState) snapshot() (closed, created, started []string, prompts int, liveCount int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Clone(st.closedWS), slices.Clone(st.createdWS), slices.Clone(st.startedPanes), len(st.prompts), len(st.liveWS)
}

func TestRouterModelNotFoundColdRestartAndSlowLoopBreaker(t *testing.T) {
	ctx := context.Background()

	modelErrScreen := "Reply with `collie reply`.\n⚠ failed to construct executor: unknown model key MODEL_KEY: model not found\n❯ \n"
	sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)

	now := time.Now().UTC().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	uPrev := sp.addEntryLocked("user", mainThread, "Context before catalog glitch", "", "")
	uPrev.At = now.Add(-4 * time.Minute)
	cPrev := sp.addEntryLocked("collie", mainThread, "Acknowledged prior context.", "", "")
	cPrev.At = now.Add(-3 * time.Minute)
	uChat := sp.addEntryLocked("user", mainThread, "Please run the status check", "", "")
	uChat.At = now.Add(-16 * time.Second)
	trig := sp.ingestLocked("chat", mainThread, "you", uChat.Text, "", "", uChat.ID)
	trig.Status = "delivered"
	trig.Targets = nil
	timerTrig := sp.ingestLocked("timer", mainThread, "m1", "Periodic check", "", "", "m1")
	timerTrig.Status = "delivered"
	timerTrig.Targets = nil
	sp.st.Timers = []*Timer{{ID: "m1", Runs: []TimerRun{{TriggerID: timerTrig.ID, FiredAt: now.Add(-15 * time.Second), Status: timerRunStatusRunning}}}}
	sp.routerAskedAt = now.Add(-15 * time.Second)
	sp.routerAskedChat = true
	sp.routerTurnTriggers = []string{trig.ID, timerTrig.ID}
	sp.routerTurnPane = "w-old:p1"
	sp.routerTurnSession = "sess-old-1"
	sp.mu.Unlock()

	// 1) First occurrence -> cold-restarts into a fresh workspace/process with 0 retries and 0 LLM prompts.
	sp.routerSettled(ctx, "w-old:p1")
	waitRouterLaunchDone(t, sp)

	closed, created, started, prompts, liveCount := fake.snapshot()
	if !slices.Contains(closed, "w-old") || len(created) != 1 || created[0] != "w-new-1" || len(started) != 1 || started[0] != "w-new-1:p1" || liveCount != 1 || prompts != 0 {
		t.Fatalf("unexpected cold-restart process swap: closed=%v created=%v started=%v liveCount=%d prompts=%d",
			closed, created, started, liveCount, prompts)
	}
	fake.mu.Lock()
	canonicalName := fake.paneName["w-new-1:p1"]
	fake.mu.Unlock()
	if canonicalName != routerName {
		t.Fatalf("replacement pane name = %q, want %q", canonicalName, routerName)
	}

	sp.mu.Lock()
	rErr := sp.routerErr
	retries := sp.routerRetries
	retrying := sp.routerRetrying
	prevPtr := sp.routerPrevUnflushed
	chatStatus, chatTargets := trig.Status, slices.Clone(trig.Targets)
	timerStatus, timerTargets := timerTrig.Status, slices.Clone(timerTrig.Targets)
	timerRunStatus := sp.st.Timers[0].Runs[0].Status
	entries := slices.Clone(sp.st.Entries)
	sp.mu.Unlock()

	if rErr != nil || retries != 0 || retrying {
		t.Fatalf("expected clean state after cold restart: err=%+v retries=%d retrying=%v", rErr, retries, retrying)
	}
	if chatStatus != "queued" || !slices.Contains(chatTargets, routerName) || timerStatus != "queued" || !slices.Contains(timerTargets, routerName) {
		t.Fatalf("triggers must be re-queued for fresh router: chat=(%q,%v) timer=(%q,%v)", chatStatus, chatTargets, timerStatus, timerTargets)
	}
	if timerRunStatus != timerRunStatusRunning {
		t.Fatalf("timer run must stay running for re-queued delivery, got %q", timerRunStatus)
	}
	if prevPtr == nil || prevPtr.Reason != routerUnflushedReasonModelRestart || !prevPtr.usesTranscriptTail() {
		t.Fatalf("routerPrevUnflushed = %+v, want reason=%q with usesTranscriptTail=true", prevPtr, routerUnflushedReasonModelRestart)
	}
	foundNotice := false
	for _, e := range entries {
		if e != nil && e.Tone == "info" && strings.Contains(e.Text, "模型目录异常") && strings.Contains(e.Text, "正在尝试冷重启至新会话") {
			foundNotice = true
			if strings.Contains(e.Text, "上下文") || strings.Contains(e.Text, "MODEL_KEY") || strings.Contains(e.Text, "已自动冷重启") {
				t.Fatalf("cold-restart notice inaccurate or leaked raw error: %q", e.Text)
			}
		}
	}
	if !foundNotice {
		t.Fatalf("expected model cold-restart info notice in timeline, got %+v", entries)
	}

	start := sp.sessionStart()
	if !strings.Contains(start, "hit a model lookup error and cold-restarted without a memory handover") {
		t.Fatalf("sessionStart missing model_restart note:\n%s", start)
	}
	if strings.Contains(start, "context length limit") {
		t.Fatalf("sessionStart mislabeled model_restart as context overflow:\n%s", start)
	}
	if !strings.Contains(start, "Context before catalog glitch") {
		t.Fatalf("sessionStart missing pre-restart conversation pickup:\n%s", start)
	}

	// 2) Slow failure 125s later (past the 2m window!) on the SAME replayed trigger chain
	//    -> MUST NOT restart a second time; falls back immediately to permanent error.
	fake.mu.Lock()
	fake.screenByPane["w-new-1:p1"] = modelErrScreen
	fake.mu.Unlock()
	now = now.Add(125 * time.Second)
	sp.mu.Lock()
	trig.Status = "delivered"
	trig.Targets = nil
	timerTrig.Status = "delivered"
	timerTrig.Targets = nil
	sp.routerAskedAt = time.Now().Add(-15 * time.Second)
	sp.routerAskedChat = true
	sp.routerTurnTriggers = []string{trig.ID, timerTrig.ID}
	sp.routerTurnPane = "w-new-1:p1"
	sp.routerTurnSession = "sess-new-1"
	sp.mu.Unlock()

	sp.routerSettled(ctx, "w-new-1:p1")
	waitRouterLaunchDone(t, sp)

	closed2, created2, _, prompts2, _ := fake.snapshot()
	if len(closed2) != 1 || len(created2) != 1 || prompts2 != 0 {
		t.Fatalf("slow failure (>2m) on same replay chain must not restart again: closed=%v created=%v prompts=%d",
			closed2, created2, prompts2)
	}
	sp.mu.Lock()
	rErr2 := sp.routerErr
	lastEntry := sp.st.Entries[len(sp.st.Entries)-1]
	blocked := slices.Clone(sp.routerBlockedTriggersLocked())
	_, missed := sp.routerMissedEntriesLocked()[uChat.ID]
	timerRunStatus2 := sp.st.Timers[0].Runs[0].Status
	sp.mu.Unlock()

	if rErr2 == nil || rErr2.Code != "unknown" || rErr2.Retries != 0 {
		t.Fatalf("second hit routerErr = %+v, want code=unknown retries=0", rErr2)
	}
	if lastEntry == nil || lastEntry.Tone != "error" || !strings.Contains(lastEntry.Text, "模型不可用") || strings.Contains(lastEntry.Text, "MODEL_KEY") {
		t.Fatalf("unexpected permanent error entry: %+v", lastEntry)
	}
	if !slices.Contains(blocked, trig.ID) || !missed || timerRunStatus2 != timerRunStatusFailed {
		t.Fatalf("permanent fallback bookkeeping wrong: blocked=%v missed=%v timerRun=%q", blocked, missed, timerRunStatus2)
	}

	// 3) Third hit another 125s later on the same replay chain A -> still zero extra restarts.
	now = now.Add(125 * time.Second)
	sp.mu.Lock()
	sp.routerAskedAt = time.Now().Add(-15 * time.Second)
	sp.routerTurnTriggers = []string{trig.ID}
	sp.mu.Unlock()
	sp.routerSettled(ctx, "w-new-1:p1")

	_, created3, _, _, _ := fake.snapshot()
	if len(created3) != 1 {
		t.Fatalf("repeated slow failure on same replay chain must not loop: created=%v", created3)
	}

	// 4) At 250s (past 2m cooldown), a BRAND-NEW trigger B alone must NOT be blocked
	//    by historical blocked ID A from step 2.
	sp.mu.Lock()
	uB := sp.addEntryLocked("user", mainThread, "Brand new request B", "", "")
	uB.At = now.Add(-16 * time.Second)
	tB := sp.ingestLocked("chat", mainThread, "you", uB.Text, "", "", uB.ID)
	tB.Status = "delivered"
	tB.Targets = nil
	sp.routerAskedAt = time.Now().Add(-15 * time.Second)
	sp.routerAskedChat = true
	sp.routerTurnTriggers = []string{tB.ID}
	sp.routerTurnPane = "w-new-1:p1"
	sp.routerTurnSession = "sess-new-1"
	sp.mu.Unlock()

	sp.routerSettled(ctx, "w-new-1:p1")
	waitRouterLaunchDone(t, sp)

	closed4, created4, _, _, liveCount4 := fake.snapshot()
	if !slices.Contains(closed4, "w-new-1") || len(created4) != 2 || created4[1] != "w-new-2" || liveCount4 != 1 {
		t.Fatalf("new trigger B after 2m must not be blocked by historical blocked A: closed=%v created=%v liveCount=%d",
			closed4, created4, liveCount4)
	}

	// 5) Recovery via a real reply clears replay tracking so a subsequent glitch on B after 2m can self-heal.
	fake.mu.Lock()
	fake.screenByPane["w-new-2:p1"] = modelErrScreen
	fake.mu.Unlock()
	sp.mu.Lock()
	askedRec := time.Now().Add(-10 * time.Second)
	rOk := sp.addEntryLocked("collie", mainThread, "Recovered cleanly.", "", "")
	rOk.At = askedRec.Add(time.Second)
	sp.routerAskedAt = askedRec
	sp.routerAskedChat = true
	sp.routerTurnTriggers = nil
	sp.mu.Unlock()
	sp.routerSettled(ctx, "w-new-2:p1")

	now = now.Add(125 * time.Second)
	sp.mu.Lock()
	tB.Status = "delivered"
	tB.Targets = nil
	sp.routerAskedAt = time.Now().Add(-15 * time.Second)
	sp.routerAskedChat = true
	sp.routerTurnTriggers = []string{tB.ID}
	sp.routerTurnPane = "w-new-2:p1"
	sp.routerTurnSession = "sess-new-2"
	sp.mu.Unlock()

	sp.routerSettled(ctx, "w-new-2:p1")
	waitRouterLaunchDone(t, sp)

	closed5, created5, _, _, liveCount5 := fake.snapshot()
	if !slices.Contains(closed5, "w-new-2") || len(created5) != 3 || created5[2] != "w-new-3" || liveCount5 != 1 {
		t.Fatalf("post-recovery glitch after 2m should restart once: closed=%v created=%v liveCount=%d",
			closed5, created5, liveCount5)
	}
}

func TestRouterModelNotFoundAllChatRepliedWithUnfinishedNonChatTriggers(t *testing.T) {
	ctx := context.Background()

	t.Run("screen model error restarts and preserves unfinished timer and worker report", func(t *testing.T) {
		modelErrScreen := "Reply with `collie reply`.\nunknown model key MODEL_KEY: model not found\n❯ \n"
		sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		u1 := sp.addEntryLocked("user", mainThread, "Chat already answered", "", "")
		u1.At = now.Add(-20 * time.Second)
		tChat := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
		tChat.Status = "delivered"
		tChat.Targets = nil
		tTimer := sp.ingestLocked("timer", mainThread, "m-bg", "Periodic check", "", "", "m-bg")
		tTimer.Status = "delivered"
		tTimer.Targets = nil
		sp.st.Timers = []*Timer{{ID: "m-bg", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-17 * time.Second), Status: timerRunStatusRunning}}}}
		tWorker := sp.ingestLocked("worker", mainThread, "wk-1", "Worker finished report", "", "", "wk-1")
		tWorker.Status = "delivered"
		tWorker.Targets = nil
		r1 := sp.addEntryLocked("collie", mainThread, "Answered chat.", "", "")
		r1.Re = &Quote{Entry: u1.ID}
		r1.At = now.Add(-10 * time.Second)
		sp.routerAskedAt = time.Now().Add(-15 * time.Second)
		sp.routerAskedChat = true
		sp.routerTurnTriggers = []string{tChat.ID, tTimer.ID, tWorker.ID}
		sp.routerTurnDeliverAfter = map[string]int64{tChat.ID: idNum(u1.ID)}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		sp.mu.Unlock()

		sp.routerSettled(ctx, "w-old:p1")
		waitRouterLaunchDone(t, sp)

		_, created, _, _, _ := fake.snapshot()
		if len(created) != 1 {
			t.Fatalf("expected 1 cold restart when screen shows error with unfinished non-chat triggers, created=%v", created)
		}
		sp.mu.Lock()
		hChat := sp.isRouterTriggerHandledLocked(tChat.ID)
		hTimer := sp.isRouterTriggerHandledLocked(tTimer.ID)
		hWorker := sp.isRouterTriggerHandledLocked(tWorker.ID)
		sChat, sTimer, sWorker := tChat.Status, tTimer.Status, tWorker.Status
		runStatus := sp.st.Timers[0].Runs[0].Status
		sp.mu.Unlock()
		if !hChat || sChat == "queued" {
			t.Fatalf("replied chat must stay handled and not requeued: handled=%v status=%q", hChat, sChat)
		}
		if hTimer || sTimer != "queued" || runStatus != timerRunStatusRunning {
			t.Fatalf("unfinished timer must remain unhandled, queued, running: handled=%v status=%q run=%q", hTimer, sTimer, runStatus)
		}
		if hWorker || sWorker != "queued" {
			t.Fatalf("unfinished worker report must remain unhandled and queued: handled=%v status=%q", hWorker, sWorker)
		}
	})

	t.Run("clean screen still settles timer silent and worker report handled", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\n❯ \n")
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		u1 := sp.addEntryLocked("user", mainThread, "Chat already answered", "", "")
		u1.At = now.Add(-20 * time.Second)
		tChat := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
		tChat.Status = "delivered"
		tChat.Targets = nil
		tTimer := sp.ingestLocked("timer", mainThread, "m-quiet", "Quiet timer", "", "", "m-quiet")
		tTimer.Status = "delivered"
		tTimer.Targets = nil
		sp.st.Timers = []*Timer{{ID: "m-quiet", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-17 * time.Second), Status: timerRunStatusRunning}}}}
		tWorker := sp.ingestLocked("worker", mainThread, "wk-quiet", "Quiet report", "", "", "wk-quiet")
		tWorker.Status = "delivered"
		tWorker.Targets = nil
		r1 := sp.addEntryLocked("collie", mainThread, "Answered chat.", "", "")
		r1.Re = &Quote{Entry: u1.ID}
		r1.At = now.Add(-10 * time.Second)
		sp.routerAskedAt = time.Now().Add(-15 * time.Second)
		sp.routerAskedChat = true
		sp.routerTurnTriggers = []string{tChat.ID, tTimer.ID, tWorker.ID}
		sp.routerTurnDeliverAfter = map[string]int64{tChat.ID: idNum(u1.ID)}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		sp.mu.Unlock()

		sp.routerSettled(ctx, "w-old:p1")

		_, created, _, _, _ := fake.snapshot()
		sp.mu.Lock()
		hTimer := sp.isRouterTriggerHandledLocked(tTimer.ID)
		hWorker := sp.isRouterTriggerHandledLocked(tWorker.ID)
		runStatus := sp.st.Timers[0].Runs[0].Status
		overlap := sp.routerOverlappedClosings
		sp.mu.Unlock()
		if len(created) != 0 || !hTimer || !hWorker || runStatus != timerRunStatusSilent || overlap != 0 {
			t.Fatalf("clean quiet turn wrong: created=%v hTimer=%v hWorker=%v run=%q overlap=%d",
				created, hTimer, hWorker, runStatus, overlap)
		}
	})

	t.Run("sole timer already replied without --re does not restart or redeliver on model error", func(t *testing.T) {
		modelErrScreen := "Reply with `collie reply`.\nunknown model key MODEL_KEY: model not found\n❯ \n"
		sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		tTimer := sp.ingestLocked("timer", mainThread, "m-replied", "Daily digest", "", "", "m-replied")
		tTimer.Status = "delivered"
		tTimer.Targets = nil
		sp.st.Timers = []*Timer{{ID: "m-replied", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-15 * time.Second), Status: timerRunStatusRunning}}}}
		sp.routerAskedAt = time.Now().Add(-15 * time.Second)
		sp.routerAskedChat = false
		sp.routerTurnTriggers = []string{tTimer.ID}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		// Simulate `collie reply` without --re: marks the sole timer run replied without marking trigger handled.
		replyEntry := sp.addEntryLocked("collie", mainThread, "Digest sent.", "", "")
		replyEntry.At = time.Now().Add(-10 * time.Second)
		sp.attributeTimerReplyLocked("", "", replyEntry.ID, replyEntry.Text, now.Add(-10*time.Second))
		if sp.isRouterTriggerHandledLocked(tTimer.ID) || sp.st.Timers[0].Runs[0].Status != timerRunStatusReplied {
			sp.mu.Unlock()
			t.Fatalf("precondition failed: handled=%v run=%q", sp.isRouterTriggerHandledLocked(tTimer.ID), sp.st.Timers[0].Runs[0].Status)
		}
		sp.mu.Unlock()

		sp.routerSettled(ctx, "w-old:p1")
		waitRouterLaunchDone(t, sp)

		_, created, _, _, _ := fake.snapshot()
		sp.mu.Lock()
		hTimer := sp.isRouterTriggerHandledLocked(tTimer.ID)
		runStatus := sp.st.Timers[0].Runs[0].Status
		sTimer := tTimer.Status
		turnTrigs := slices.Clone(sp.routerTurnTriggers)
		sp.mu.Unlock()
		if len(created) != 0 || !hTimer || runStatus != timerRunStatusReplied || sTimer == "queued" || len(turnTrigs) != 0 {
			t.Fatalf("replied sole timer must not restart or redeliver: created=%v handled=%v run=%q status=%q turnTrigs=%v",
				created, hTimer, runStatus, sTimer, turnTrigs)
		}
	})

	t.Run("pane.read timeout with replied chat and unfinished non-chat restores askedAt for retry and handover", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\n❯ \n")
		fake.mu.Lock()
		fake.paneReadErr = &HerdrError{Code: "timeout", Message: "pane read timed out"}
		fake.mu.Unlock()
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		u1 := sp.addEntryLocked("user", mainThread, "Chat already answered", "", "")
		u1.At = now.Add(-20 * time.Second)
		tChat := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
		tChat.Status = "delivered"
		tChat.Targets = nil
		tTimer := sp.ingestLocked("timer", mainThread, "m-timeout", "Timeout timer", "", "", "m-timeout")
		tTimer.Status = "delivered"
		tTimer.Targets = nil
		sp.st.Timers = []*Timer{{ID: "m-timeout", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-17 * time.Second), Status: timerRunStatusRunning}}}}
		tWorker := sp.ingestLocked("worker", mainThread, "wk-timeout", "Worker report", "", "", "wk-timeout")
		tWorker.Status = "delivered"
		tWorker.Targets = nil
		r1 := sp.addEntryLocked("collie", mainThread, "Answered chat.", "", "")
		r1.Re = &Quote{Entry: u1.ID}
		r1.At = now.Add(-10 * time.Second)
		asked := time.Now().Add(-15 * time.Second)
		sp.routerAskedAt = asked
		sp.routerAskedChat = true
		sp.routerTurnTriggers = []string{tChat.ID, tTimer.ID, tWorker.ID}
		sp.routerTurnDeliverAfter = map[string]int64{tChat.ID: idNum(u1.ID)}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		sp.mu.Unlock()

		// 1) Transient pane.read timeout releases barrier and restores routerAskedAt.
		sp.routerSettled(ctx, "w-old:p1")

		sp.mu.Lock()
		gotAsked := sp.routerAskedAt
		overlap := sp.routerOverlappedClosings
		hChat := sp.isRouterTriggerHandledLocked(tChat.ID)
		hTimer := sp.isRouterTriggerHandledLocked(tTimer.ID)
		hWorker := sp.isRouterTriggerHandledLocked(tWorker.ID)
		remTrigs := slices.Clone(sp.routerTurnTriggers)
		sp.mu.Unlock()
		if gotAsked.IsZero() || overlap != 0 || !hChat || hTimer || hWorker ||
			!slices.Equal(remTrigs, []string{tTimer.ID, tWorker.ID}) {
			t.Fatalf("after pane.read timeout: asked=%v overlap=%d hChat=%v hTimer=%v hWorker=%v rem=%v",
				gotAsked, overlap, hChat, hTimer, hWorker, remTrigs)
		}

		// 2) Subsequent healthy settlement runs (not skipped!) and settles timer silent + worker handled.
		fake.mu.Lock()
		fake.paneReadErr = nil
		fake.mu.Unlock()
		sp.routerSettled(ctx, "w-old:p1")

		sp.mu.Lock()
		hTimer2 := sp.isRouterTriggerHandledLocked(tTimer.ID)
		hWorker2 := sp.isRouterTriggerHandledLocked(tWorker.ID)
		runStatus2 := sp.st.Timers[0].Runs[0].Status
		remTrigs2 := slices.Clone(sp.routerTurnTriggers)
		sp.mu.Unlock()
		if !hTimer2 || !hWorker2 || runStatus2 != timerRunStatusSilent || len(remTrigs2) != 0 {
			t.Fatalf("healthy retry after timeout failed: hTimer=%v hWorker=%v run=%q rem=%v",
				hTimer2, hWorker2, runStatus2, remTrigs2)
		}
	})

	t.Run("RequestHandover after pane.read timeout carries unfinished worker instead of swallowing it", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\n❯ \n")
		fake.mu.Lock()
		fake.paneReadErr = &HerdrError{Code: "timeout", Message: "pane read timed out"}
		fake.mu.Unlock()
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		u1 := sp.addEntryLocked("user", mainThread, "Chat already answered", "", "")
		u1.At = now.Add(-20 * time.Second)
		tChat := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
		tChat.Status = "delivered"
		tChat.Targets = nil
		tWorker := sp.ingestLocked("worker", mainThread, "wk-ho", "Unfinished worker report", "", "", "wk-ho")
		tWorker.Status = "delivered"
		tWorker.Targets = nil
		r1 := sp.addEntryLocked("collie", mainThread, "Answered chat.", "", "")
		r1.Re = &Quote{Entry: u1.ID}
		r1.At = now.Add(-10 * time.Second)
		sp.routerAskedAt = time.Now().Add(-15 * time.Second)
		sp.routerAskedChat = true
		sp.routerTurnTriggers = []string{tChat.ID, tWorker.ID}
		sp.routerTurnDeliverAfter = map[string]int64{tChat.ID: idNum(u1.ID)}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		sp.mu.Unlock()

		sp.routerSettled(ctx, "w-old:p1")
		if _, err := sp.RequestHandover(ctx); err != nil {
			t.Fatalf("RequestHandover after timeout: %v", err)
		}

		sp.mu.Lock()
		hWorker := sp.isRouterTriggerHandledLocked(tWorker.ID)
		var unsettled []string
		if sp.handover != nil {
			unsettled = slices.Clone(sp.handover.unsettledTriggers)
		}
		sp.mu.Unlock()
		if hWorker || !slices.Contains(unsettled, tWorker.ID) {
			t.Fatalf("RequestHandover swallowed unfinished worker: handled=%v unsettled=%v", hWorker, unsettled)
		}
	})

	t.Run("replied sole timer after NudgeRouter refreshes askedAt does not restart or redeliver", func(t *testing.T) {
		modelErrScreen := "Reply with `collie reply`.\nunknown model key MODEL_KEY: model not found\n❯ \n"
		sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		tTimer := sp.ingestLocked("timer", mainThread, "m-nudged", "Digest check", "", "", "m-nudged")
		tTimer.Status = "delivered"
		tTimer.Targets = nil
		sp.st.Timers = []*Timer{{ID: "m-nudged", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-40 * time.Second), Status: timerRunStatusRunning}}}}
		sp.routerAskedAt = time.Now().Add(-40 * time.Second)
		sp.routerAskedChat = false
		sp.routerTurnTriggers = []string{tTimer.ID}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		replyEntry := sp.addEntryLocked("collie", mainThread, "Digest sent.", "", "")
		replyEntry.At = time.Now().Add(-30 * time.Second)
		sp.attributeTimerReplyLocked("", "", replyEntry.ID, replyEntry.Text, now.Add(-30*time.Second))
		// Simulate NudgeRouter advancing routerAskedAt past the earlier reply so hadAnyReply == false.
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.mu.Unlock()

		sp.routerSettled(ctx, "w-old:p1")
		waitRouterLaunchDone(t, sp)

		_, created, _, _, _ := fake.snapshot()
		sp.mu.Lock()
		hTimer := sp.isRouterTriggerHandledLocked(tTimer.ID)
		runStatus := sp.st.Timers[0].Runs[0].Status
		sTimer := tTimer.Status
		plan := tickPlan{deliveries: make(map[string][]*Trigger)}
		sp.routeQueuedTriggersLocked(&plan)
		routed := triggerIDSlice(plan.deliveries[routerName])
		sp.mu.Unlock()
		if len(created) != 0 || !hTimer || runStatus != timerRunStatusReplied || sTimer == "queued" || slices.Contains(routed, tTimer.ID) {
			t.Fatalf("nudged replied timer must not restart or redeliver: created=%v handled=%v run=%q status=%q routed=%v",
				created, hTimer, runStatus, sTimer, routed)
		}
	})

	t.Run("isTimerTriggerSettledLocked checks all runs sharing the same TriggerID", func(t *testing.T) {
		sp, _ := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\n❯ \n")
		now := time.Now().UTC().Truncate(time.Second)

		sp.mu.Lock()
		tTimer := sp.ingestLocked("timer", mainThread, "m-dup", "Duplicate run check", "", "", "m-dup")
		sp.st.Timers = []*Timer{{
			ID: "m-dup",
			Runs: []TimerRun{
				{TriggerID: tTimer.ID, FiredAt: now.Add(-20 * time.Second), Status: timerRunStatusReplied},
				{TriggerID: tTimer.ID, FiredAt: now.Add(-10 * time.Second), Status: timerRunStatusRunning},
			},
		}}
		settledWithRunning := sp.isTimerTriggerSettledLocked(tTimer)
		sp.st.Timers[0].Runs[1].Status = timerRunStatusSilent
		settledAllDone := sp.isTimerTriggerSettledLocked(tTimer)
		sp.mu.Unlock()

		if settledWithRunning {
			t.Fatal("timer with a second still-running run sharing TriggerID must not report settled")
		}
		if !settledAllDone {
			t.Fatal("timer with all matching runs terminal must report settled")
		}
	})

	t.Run("same-tick pane.read timeout defers queued new chat instead of overwriting unfinished turn", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\n❯ \n")
		sp.deliveryQueue.routerDebounceDisabled = true
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		// Fail the first two pane.read calls in tick 1 (initial check + finalizeRouterTick),
		// then succeed cleanly in tick 2.
		var readCalls int
		fake.mu.Lock()
		fake.onPaneRead = func() {
			fake.mu.Lock()
			readCalls++
			if readCalls <= 2 {
				fake.paneReadErr = &HerdrError{Code: "timeout", Message: "pane read timed out"}
			} else {
				fake.paneReadErr = nil
			}
			fake.mu.Unlock()
		}
		fake.mu.Unlock()

		sp.mu.Lock()
		u1 := sp.addEntryLocked("user", mainThread, "Chat already answered", "", "")
		u1.At = now.Add(-20 * time.Second)
		tChat := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
		tChat.Status = "delivered"
		tChat.Targets = nil
		tTimer := sp.ingestLocked("timer", mainThread, "m-tick", "Tick timer", "", "", "m-tick")
		tTimer.Status = "delivered"
		tTimer.Targets = nil
		sp.st.Timers = []*Timer{{ID: "m-tick", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-17 * time.Second), Status: timerRunStatusRunning}}}}
		tWorker := sp.ingestLocked("worker", mainThread, "wk-tick", "Worker report", "", "", "wk-tick")
		tWorker.Status = "delivered"
		tWorker.Targets = nil
		r1 := sp.addEntryLocked("collie", mainThread, "Answered chat.", "", "")
		r1.Re = &Quote{Entry: u1.ID}
		r1.At = now.Add(-10 * time.Second)
		sp.routerAskedAt = time.Now().Add(-15 * time.Second)
		sp.routerAskedChat = true
		sp.routerTurnTriggers = []string{tChat.ID, tTimer.ID, tWorker.ID}
		sp.routerTurnDeliverAfter = map[string]int64{tChat.ID: idNum(u1.ID)}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		uNew := sp.addEntryLocked("user", mainThread, "Queued follow-up chat", "", "")
		uNew.At = now.Add(-5 * time.Second)
		tNew := sp.ingestLocked("chat", mainThread, "you", uNew.Text, "", routerName, uNew.ID)
		sp.mu.Unlock()

		// Tick 1: pane.read times out -> old timer/worker preserved, new chat stays queued (no overwrite).
		sp.tick(ctx)

		_, _, _, prompts1, _ := fake.snapshot()
		sp.mu.Lock()
		asked1 := sp.routerAskedAt
		rem1 := slices.Clone(sp.routerTurnTriggers)
		sNew1 := tNew.Status
		run1 := sp.st.Timers[0].Runs[0].Status
		hWorker1 := sp.isRouterTriggerHandledLocked(tWorker.ID)
		sp.mu.Unlock()
		if prompts1 != 0 || sNew1 != "queued" || asked1.IsZero() ||
			!slices.Equal(rem1, []string{tTimer.ID, tWorker.ID}) ||
			run1 != timerRunStatusRunning || hWorker1 {
			t.Fatalf("tick 1 must defer new chat and preserve old turn: prompts=%d sNew=%q asked=%v rem=%v run=%q hWorker=%v",
				prompts1, sNew1, asked1, rem1, run1, hWorker1)
		}

		// Tick 2: pane.read succeeds -> old timer settles silent, old worker handled, new chat delivered cleanly.
		sp.tick(ctx)

		_, _, _, prompts2, _ := fake.snapshot()
		sp.mu.Lock()
		sNew2 := tNew.Status
		run2 := sp.st.Timers[0].Runs[0].Status
		hWorker2 := sp.isRouterTriggerHandledLocked(tWorker.ID)
		sp.mu.Unlock()
		if prompts2 != 1 || sNew2 != "delivered" || run2 != timerRunStatusSilent || !hWorker2 {
			t.Fatalf("tick 2 must settle old turn and deliver new chat: prompts=%d sNew=%q run=%q hWorker=%v",
				prompts2, sNew2, run2, hWorker2)
		}
	})

	t.Run("Reply(--re chat) then NudgeRouter with single pane.read timeout defers queued new chat", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\n❯ \n")
		sp.deliveryQueue.routerDebounceDisabled = true
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		// Fail ONLY the first pane.read call (main routerSettledDeferred in tick 1);
		// finalizeRouterTick's second read in tick 1 succeeds cleanly.
		var readCalls int
		fake.mu.Lock()
		fake.onPaneRead = func() {
			fake.mu.Lock()
			readCalls++
			if readCalls == 1 {
				fake.paneReadErr = &HerdrError{Code: "timeout", Message: "pane read timed out"}
			} else {
				fake.paneReadErr = nil
			}
			fake.mu.Unlock()
		}
		fake.mu.Unlock()

		sp.mu.Lock()
		u1 := sp.addEntryLocked("user", mainThread, "Chat replied with --re", "", "")
		u1.At = now.Add(-40 * time.Second)
		tChat := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
		tChat.Status = "delivered"
		tChat.Targets = nil
		tTimer := sp.ingestLocked("timer", mainThread, "m-nudge-to", "Nudged timer", "", "", "m-nudge-to")
		tTimer.Status = "delivered"
		tTimer.Targets = nil
		sp.st.Timers = []*Timer{{ID: "m-nudge-to", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-35 * time.Second), Status: timerRunStatusRunning}}}}
		tWorker := sp.ingestLocked("worker", mainThread, "wk-nudge-to", "Worker report", "", "", "wk-nudge-to")
		tWorker.Status = "delivered"
		tWorker.Targets = nil
		r1 := sp.addEntryLocked("collie", mainThread, "Replied to chat.", "", "")
		r1.Re = &Quote{Entry: u1.ID}
		r1.At = now.Add(-30 * time.Second)
		sp.markRouterTriggersHandledLocked([]string{tChat.ID}, now.Add(-29*time.Second))
		// NudgeRouter refreshed routerAskedAt past r1.At so hadAnyReply == false.
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.routerAskedChat = true
		sp.routerTurnTriggers = []string{tChat.ID, tTimer.ID, tWorker.ID}
		sp.routerTurnDeliverAfter = map[string]int64{tChat.ID: idNum(u1.ID)}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		uNew := sp.addEntryLocked("user", mainThread, "Queued chat after nudge", "", "")
		uNew.At = now.Add(-5 * time.Second)
		tNew := sp.ingestLocked("chat", mainThread, "you", uNew.Text, "", routerName, uNew.ID)
		sp.mu.Unlock()

		// Tick 1: first read times out -> dispatchRouterTick deferred; finalizeRouterTick succeeds and settles old turn.
		sp.tick(ctx)

		_, _, _, prompts1, _ := fake.snapshot()
		sp.mu.Lock()
		sNew1 := tNew.Status
		run1 := sp.st.Timers[0].Runs[0].Status
		hWorker1 := sp.isRouterTriggerHandledLocked(tWorker.ID)
		rem1 := slices.Clone(sp.routerTurnTriggers)
		sp.mu.Unlock()
		if prompts1 != 0 || sNew1 != "queued" || run1 != timerRunStatusSilent || !hWorker1 || len(rem1) != 0 {
			t.Fatalf("tick 1 after single timeout must defer new chat and settle old turn: prompts=%d sNew=%q run=%q hWorker=%v rem=%v",
				prompts1, sNew1, run1, hWorker1, rem1)
		}

		// Tick 2: queued new chat is delivered cleanly in its own fresh turn.
		sp.tick(ctx)

		_, _, _, prompts2, _ := fake.snapshot()
		sp.mu.Lock()
		sNew2 := tNew.Status
		sp.mu.Unlock()
		if prompts2 != 1 || sNew2 != "delivered" {
			t.Fatalf("tick 2 must deliver queued new chat: prompts=%d sNew=%q", prompts2, sNew2)
		}
	})

	t.Run("sole chat replied via --re before NudgeRouter takes fast-path without restart or replay leak", func(t *testing.T) {
		modelErrScreen := "Reply with `collie reply`.\nunknown model key MODEL_KEY: model not found\n❯ \n"
		for _, preMarked := range []bool{true, false} {
			name := "pre_handled"
			if !preMarked {
				name = "not_pre_handled"
			}
			t.Run(name, func(t *testing.T) {
				sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
				var readCalls atomic.Int32
				fake.mu.Lock()
				fake.onPaneRead = func() {
					readCalls.Add(1)
				}
				fake.mu.Unlock()
				now := time.Now().UTC().Truncate(time.Second)
				sp.nowFn = func() time.Time { return now }

				sp.mu.Lock()
				u1 := sp.addEntryLocked("user", mainThread, "Sole chat answered via --re", "", "")
				u1.At = now.Add(-40 * time.Second)
				tChat := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
				tChat.Status = "delivered"
				tChat.Targets = nil
				r1 := sp.addEntryLocked("collie", mainThread, "Replied explicitly.", "", "")
				r1.Re = &Quote{Entry: u1.ID}
				r1.At = now.Add(-30 * time.Second)
				if preMarked {
					sp.markRouterTriggersHandledLocked([]string{tChat.ID}, now.Add(-29*time.Second))
				}
				// NudgeRouter refreshed routerAskedAt past r1.At so hadAnyReply == false.
				sp.routerAskedAt = time.Now().Add(-10 * time.Second)
				sp.routerAskedChat = true
				sp.routerTurnTriggers = []string{tChat.ID}
				sp.routerTurnDeliverAfter = map[string]int64{tChat.ID: idNum(u1.ID)}
				sp.routerTurnPane = "w-old:p1"
				sp.routerTurnSession = "sess-old-1"
				sp.mu.Unlock()

				sp.routerSettled(ctx, "w-old:p1")
				waitRouterLaunchDone(t, sp)

				_, created, _, _, _ := fake.snapshot()
				sp.mu.Lock()
				hChat := sp.isRouterTriggerHandledLocked(tChat.ID)
				sChat := tChat.Status
				turnTrigs := slices.Clone(sp.routerTurnTriggers)
				replayed := len(sp.routerModelColdRestartIDs)
				rErr := sp.routerErr
				sp.mu.Unlock()
				if readCalls.Load() != 0 || len(created) != 0 || !hChat || sChat == "queued" || len(turnTrigs) != 0 || replayed != 0 || rErr != nil {
					t.Fatalf("expected fast-path settlement without pane.read/restart/replay leak: reads=%d created=%v handled=%v status=%q turnTrigs=%v replayed=%d err=%+v",
						readCalls.Load(), created, hChat, sChat, turnTrigs, replayed, rErr)
				}
			})
		}
	})

	t.Run("chat replied via --re before NudgeRouter with unfinished non-chat excludes chat from remainingIDs and replay dedupe", func(t *testing.T) {
		modelErrScreen := "Reply with `collie reply`.\nunknown model key MODEL_KEY: model not found\n❯ \n"
		for _, preMarked := range []bool{true, false} {
			name := "pre_handled"
			if !preMarked {
				name = "not_pre_handled"
			}
			t.Run(name, func(t *testing.T) {
				sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
				now := time.Now().UTC().Truncate(time.Second)
				sp.nowFn = func() time.Time { return now }

				sp.mu.Lock()
				u1 := sp.addEntryLocked("user", mainThread, "Chat replied via --re", "", "")
				u1.At = now.Add(-40 * time.Second)
				tChat := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
				tChat.Status = "delivered"
				tChat.Targets = nil
				tTimer := sp.ingestLocked("timer", mainThread, "m-re-rem", "Remaining timer", "", "", "m-re-rem")
				tTimer.Status = "delivered"
				tTimer.Targets = nil
				sp.st.Timers = []*Timer{{ID: "m-re-rem", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-35 * time.Second), Status: timerRunStatusRunning}}}}
				tWorker := sp.ingestLocked("worker", mainThread, "wk-re-rem", "Remaining worker", "", "", "wk-re-rem")
				tWorker.Status = "delivered"
				tWorker.Targets = nil
				r1 := sp.addEntryLocked("collie", mainThread, "Replied explicitly.", "", "")
				r1.Re = &Quote{Entry: u1.ID}
				r1.At = now.Add(-30 * time.Second)
				if preMarked {
					sp.markRouterTriggersHandledLocked([]string{tChat.ID}, now.Add(-29*time.Second))
				}
				// NudgeRouter refreshed routerAskedAt past r1.At so hadAnyReply == false.
				sp.routerAskedAt = time.Now().Add(-10 * time.Second)
				sp.routerAskedChat = true
				sp.routerTurnTriggers = []string{tChat.ID, tTimer.ID, tWorker.ID}
				sp.routerTurnDeliverAfter = map[string]int64{tChat.ID: idNum(u1.ID)}
				sp.routerTurnPane = "w-old:p1"
				sp.routerTurnSession = "sess-old-1"
				sp.mu.Unlock()

				sp.routerSettled(ctx, "w-old:p1")
				waitRouterLaunchDone(t, sp)

				_, created, _, _, _ := fake.snapshot()
				sp.mu.Lock()
				hChat := sp.isRouterTriggerHandledLocked(tChat.ID)
				hTimer := sp.isRouterTriggerHandledLocked(tTimer.ID)
				hWorker := sp.isRouterTriggerHandledLocked(tWorker.ID)
				sChat, sTimer, sWorker := tChat.Status, tTimer.Status, tWorker.Status
				runStatus := sp.st.Timers[0].Runs[0].Status
				hasChatReplay := sp.routerModelColdRestartIDs[tChat.ID]
				hasTimerReplay := sp.routerModelColdRestartIDs[tTimer.ID]
				hasWorkerReplay := sp.routerModelColdRestartIDs[tWorker.ID]
				sp.mu.Unlock()

				if len(created) != 1 || !hChat || sChat == "queued" {
					t.Fatalf("expected 1 restart keeping --re chat handled: created=%v handled=%v status=%q", created, hChat, sChat)
				}
				if hTimer || sTimer != "queued" || runStatus != timerRunStatusRunning || hWorker || sWorker != "queued" {
					t.Fatalf("unfinished non-chat must remain queued: hTimer=%v sTimer=%q run=%q hWorker=%v sWorker=%q",
						hTimer, sTimer, runStatus, hWorker, sWorker)
				}
				if hasChatReplay || !hasTimerReplay || !hasWorkerReplay {
					t.Fatalf("replay dedupe leaked or dropped IDs: chat=%v timer=%v worker=%v",
						hasChatReplay, hasTimerReplay, hasWorkerReplay)
				}
			})
		}
	})

	t.Run("chat replied via --re before NudgeRouter with unanswered chat excludes answered chat from replay dedupe", func(t *testing.T) {
		modelErrScreen := "Reply with `collie reply`.\nunknown model key MODEL_KEY: model not found\n❯ \n"
		sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		u1 := sp.addEntryLocked("user", mainThread, "First chat answered via --re", "", "")
		u1.At = now.Add(-40 * time.Second)
		u2 := sp.addEntryLocked("user", mainThread, "Second chat unanswered", "", "")
		u2.At = now.Add(-38 * time.Second)
		t1 := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
		t1.Status = "delivered"
		t1.Targets = nil
		t2 := sp.ingestLocked("chat", mainThread, "you", u2.Text, "", "", u2.ID)
		t2.Status = "delivered"
		t2.Targets = nil
		r1 := sp.addEntryLocked("collie", mainThread, "Answered first chat.", "", "")
		r1.Re = &Quote{Entry: u1.ID}
		r1.At = now.Add(-30 * time.Second)
		sp.markRouterTriggersHandledLocked([]string{t1.ID}, now.Add(-29*time.Second))
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.routerAskedChat = true
		sp.routerTurnTriggers = []string{t1.ID, t2.ID}
		sp.routerTurnDeliverAfter = map[string]int64{t1.ID: idNum(u2.ID), t2.ID: idNum(u2.ID)}
		sp.routerTurnPane = "w-old:p1"
		sp.routerTurnSession = "sess-old-1"
		sp.mu.Unlock()

		sp.routerSettled(ctx, "w-old:p1")
		waitRouterLaunchDone(t, sp)

		_, created, _, _, _ := fake.snapshot()
		sp.mu.Lock()
		h1, s1 := sp.isRouterTriggerHandledLocked(t1.ID), t1.Status
		h2, s2 := sp.isRouterTriggerHandledLocked(t2.ID), t2.Status
		has1 := sp.routerModelColdRestartIDs[t1.ID]
		has2 := sp.routerModelColdRestartIDs[t2.ID]
		sp.mu.Unlock()
		if len(created) != 1 || !h1 || s1 == "queued" || h2 || s2 != "queued" || has1 || !has2 {
			t.Fatalf("partial --re chat before NudgeRouter wrong: created=%v t1=(h=%v,s=%q,rep=%v) t2=(h=%v,s=%q,rep=%v)",
				created, h1, s1, has1, h2, s2, has2)
		}
	})
}

func TestRouterModelNotFoundPartialReplyPreservesChatAndTimer(t *testing.T) {
	ctx := context.Background()

	modelErrScreen := "Reply with `collie reply`.\nfailed to construct executor: unknown model key MODEL_KEY: model not found\n❯ \n"
	sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
	now := time.Now().UTC().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	u1 := sp.addEntryLocked("user", mainThread, "First chat answered", "", "")
	u1.At = now.Add(-20 * time.Second)
	u2 := sp.addEntryLocked("user", mainThread, "Second chat unanswered", "", "")
	u2.At = now.Add(-18 * time.Second)
	t1 := sp.ingestLocked("chat", mainThread, "you", u1.Text, "", "", u1.ID)
	t1.Status = "delivered"
	t1.Targets = nil
	t2 := sp.ingestLocked("chat", mainThread, "you", u2.Text, "", "", u2.ID)
	t2.Status = "delivered"
	t2.Targets = nil
	tTimer := sp.ingestLocked("timer", mainThread, "m-partial", "Unfinished timer check", "", "", "m-partial")
	tTimer.Status = "delivered"
	tTimer.Targets = nil
	sp.st.Timers = []*Timer{{ID: "m-partial", Runs: []TimerRun{{TriggerID: tTimer.ID, FiredAt: now.Add(-17 * time.Second), Status: timerRunStatusRunning}}}}
	r1 := sp.addEntryLocked("collie", mainThread, "Handled first chat.", "", "")
	r1.Re = &Quote{Entry: u1.ID}
	r1.At = now.Add(-10 * time.Second)
	sp.routerAskedAt = time.Now().Add(-15 * time.Second)
	sp.routerAskedChat = true
	sp.routerTurnTriggers = []string{t1.ID, t2.ID, tTimer.ID}
	sp.routerTurnDeliverAfter = map[string]int64{t1.ID: idNum(u2.ID), t2.ID: idNum(u2.ID)}
	sp.routerTurnPane = "w-old:p1"
	sp.routerTurnSession = "sess-old-1"
	sp.mu.Unlock()

	sp.routerSettled(ctx, "w-old:p1")
	waitRouterLaunchDone(t, sp)

	_, created, _, _, _ := fake.snapshot()
	if len(created) != 1 {
		t.Fatalf("expected 1 cold restart, created=%v", created)
	}
	sp.mu.Lock()
	h1 := sp.isRouterTriggerHandledLocked(t1.ID)
	h2 := sp.isRouterTriggerHandledLocked(t2.ID)
	hTimer := sp.isRouterTriggerHandledLocked(tTimer.ID)
	s1, s2, sTimer := t1.Status, t2.Status, tTimer.Status
	timerTargets := slices.Clone(tTimer.Targets)
	runStatus := sp.st.Timers[0].Runs[0].Status
	plan := tickPlan{deliveries: make(map[string][]*Trigger)}
	sp.routeQueuedTriggersLocked(&plan)
	queuedForRouter := triggerIDSlice(plan.deliveries[routerName])
	sp.mu.Unlock()

	if !h1 || s1 == "queued" {
		t.Fatalf("answered chat t1 must stay handled and not requeued: handled=%v status=%q", h1, s1)
	}
	if h2 || s2 != "queued" {
		t.Fatalf("unanswered chat t2 must remain unhandled and requeued: handled=%v status=%q", h2, s2)
	}
	if hTimer || sTimer != "queued" || !slices.Contains(timerTargets, routerName) || runStatus != timerRunStatusRunning {
		t.Fatalf("unfinished timer must remain unhandled, requeued, and running: handled=%v status=%q targets=%v run=%q",
			hTimer, sTimer, timerTargets, runStatus)
	}
	if slices.Contains(queuedForRouter, t1.ID) || !slices.Contains(queuedForRouter, t2.ID) || !slices.Contains(queuedForRouter, tTimer.ID) {
		t.Fatalf("routeQueuedTriggersLocked selected %v, want [%s %s] (without %s)", queuedForRouter, t2.ID, tTimer.ID, t1.ID)
	}
}

func TestRouterModelNotFoundBlocksConcurrentRequestHandover(t *testing.T) {
	ctx := context.Background()
	modelErrScreen := "Reply with `collie reply`.\nfailed to construct executor: unknown model key MODEL_KEY: model not found\n❯ \n"
	sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)

	var readBarrierOK bool
	var readGuardErr error
	var archiveBarrierOK bool
	var hookMu sync.Mutex
	fake.mu.Lock()
	fake.onPaneRead = func() {
		hookMu.Lock()
		if !readBarrierOK {
			readBarrierOK = sp.routerIsOverlappedClosing()
			sp.mu.Lock()
			readGuardErr = sp.handoverGuardLocked(liveAgent{Pane: "w-old:p1", Kind: "agy", Status: "idle"}, true)
			sp.mu.Unlock()
		}
		hookMu.Unlock()
	}
	fake.onAgentList = func() {
		hookMu.Lock()
		if !archiveBarrierOK {
			archiveBarrierOK = sp.routerIsOverlappedClosing()
		}
		hookMu.Unlock()
	}
	fake.mu.Unlock()

	enteredFlush := make(chan struct{})
	releaseFlush := make(chan struct{})
	var flushOnce sync.Once
	sp.flushSaveFn = func(db *sql.DB, snap *State, deleted []string, cache *flushCache) (map[string]string, error) {
		flushOnce.Do(func() {
			close(enteredFlush)
			<-releaseFlush
		})
		return saveStateCachedWithSearchDelta(db, snap, deleted, cache)
	}

	now := time.Now().UTC().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }
	sp.mu.Lock()
	uChat := sp.addEntryLocked("user", mainThread, "Keep me safe during restart", "", "")
	uChat.At = now.Add(-16 * time.Second)
	trig := sp.ingestLocked("chat", mainThread, "you", uChat.Text, "", "", uChat.ID)
	trig.Status = "delivered"
	trig.Targets = nil
	sp.routerAskedAt = time.Now().Add(-15 * time.Second)
	sp.routerAskedChat = true
	sp.routerTurnTriggers = []string{trig.ID}
	sp.routerTurnPane = "w-old:p1"
	sp.routerTurnSession = "sess-old-1"
	sp.mu.Unlock()

	settleDone := make(chan struct{})
	go func() {
		defer close(settleDone)
		sp.routerSettled(ctx, "w-old:p1")
	}()

	select {
	case <-enteredFlush:
	case <-time.After(5 * time.Second):
		t.Fatal("routerSettled did not enter flush phase")
	}

	hookMu.Lock()
	sawReadBarrier, gotReadGuardErr, sawArchiveBarrier := readBarrierOK, readGuardErr, archiveBarrierOK
	hookMu.Unlock()
	if !sawReadBarrier || gotReadGuardErr != ErrHandoverRouterBusy || !sawArchiveBarrier || !sp.routerIsOverlappedClosing() {
		close(releaseFlush)
		<-settleDone
		t.Fatalf("single-writer barrier must be held from pane.read through archival and flush: read=%v readErr=%v archive=%v flush=%v",
			sawReadBarrier, gotReadGuardErr, sawArchiveBarrier, sp.routerIsOverlappedClosing())
	}
	_, handoverErr := sp.RequestHandover(ctx)
	if handoverErr != ErrHandoverRouterBusy {
		close(releaseFlush)
		<-settleDone
		t.Fatalf("concurrent RequestHandover error = %v, want %v", handoverErr, ErrHandoverRouterBusy)
	}

	close(releaseFlush)
	<-settleDone
	waitRouterLaunchDone(t, sp)

	closed, created, _, prompts, _ := fake.snapshot()
	if !slices.Contains(closed, "w-old") || len(created) != 1 || prompts != 0 {
		t.Fatalf("unexpected restart after concurrent RequestHandover rejection: closed=%v created=%v prompts=%d",
			closed, created, prompts)
	}
	sp.mu.Lock()
	handled := sp.isRouterTriggerHandledLocked(trig.ID)
	_, missed := sp.routerMissedEntriesLocked()[uChat.ID]
	status := trig.Status
	h := sp.handover
	overlap := sp.routerOverlappedClosings
	sp.mu.Unlock()
	if handled || missed || status != "queued" || h != nil || overlap != 0 {
		t.Fatalf("trigger or barrier corrupted: handled=%v missed=%v status=%q handover=%+v overlap=%d",
			handled, missed, status, h, overlap)
	}
}

func TestRouterSettledHoldsOwnOverlappedClosingBarrierWhenPreExistingHolderReleases(t *testing.T) {
	ctx := context.Background()
	modelErrScreen := "Reply with `collie reply`.\nfailed to construct executor: unknown model key MODEL_KEY: model not found\n❯ \n"
	sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)

	enteredRead := make(chan struct{})
	releaseRead := make(chan struct{})
	var readBlocked atomic.Bool
	fake.mu.Lock()
	fake.onPaneRead = func() {
		if readBlocked.CompareAndSwap(false, true) {
			close(enteredRead)
			<-releaseRead
		}
	}
	fake.mu.Unlock()

	now := time.Now().UTC().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }
	sp.mu.Lock()
	uChat := sp.addEntryLocked("user", mainThread, "Protected across barrier release", "", "")
	uChat.At = now.Add(-16 * time.Second)
	trig := sp.ingestLocked("chat", mainThread, "you", uChat.Text, "", "", uChat.ID)
	trig.Status = "delivered"
	trig.Targets = nil
	sp.routerAskedAt = time.Now().Add(-15 * time.Second)
	sp.routerAskedChat = true
	sp.routerTurnTriggers = []string{trig.ID}
	sp.routerTurnPane = "w-old:p1"
	sp.routerTurnSession = "sess-old-1"
	// Simulate another caller already holding the overlapped-closing barrier.
	sp.routerOverlappedClosings = 1
	sp.mu.Unlock()

	settleDone := make(chan struct{})
	go func() {
		defer close(settleDone)
		sp.routerSettled(ctx, "w-old:p1")
	}()

	select {
	case <-enteredRead:
	case <-time.After(5 * time.Second):
		close(releaseRead)
		<-settleDone
		t.Fatal("routerSettled did not enter pane.read")
	}

	sp.mu.Lock()
	overlapBoth := sp.routerOverlappedClosings
	// Release the pre-existing holder while routerSettled is blocked in pane.read.
	sp.routerOverlappedClosings--
	overlapAfterOtherRelease := sp.routerOverlappedClosings
	sp.mu.Unlock()

	if overlapBoth != 2 || overlapAfterOtherRelease != 1 {
		close(releaseRead)
		<-settleDone
		t.Fatalf("refcount gap: overlapBoth=%d (want 2), overlapAfterOtherRelease=%d (want 1)",
			overlapBoth, overlapAfterOtherRelease)
	}
	if _, err := sp.RequestHandover(ctx); err != ErrHandoverRouterBusy {
		close(releaseRead)
		<-settleDone
		t.Fatalf("RequestHandover during pane.read after other holder released = %v, want %v", err, ErrHandoverRouterBusy)
	}

	close(releaseRead)
	<-settleDone
	waitRouterLaunchDone(t, sp)

	closed, created, _, prompts, _ := fake.snapshot()
	sp.mu.Lock()
	handled := sp.isRouterTriggerHandledLocked(trig.ID)
	status := trig.Status
	overlapFinal := sp.routerOverlappedClosings
	sp.mu.Unlock()
	if !slices.Contains(closed, "w-old") || len(created) != 1 || prompts != 0 || handled || status != "queued" || overlapFinal != 0 {
		t.Fatalf("unexpected post-settlement state: closed=%v created=%v prompts=%d handled=%v status=%q overlap=%d",
			closed, created, prompts, handled, status, overlapFinal)
	}
}

func TestRouterModelNotFoundBareScreenAndMultiSpaceVariants(t *testing.T) {
	ctx := context.Background()

	// Word-boundary and prose negatives must not match screen line detection.
	for _, negative := range []string{
		"unknown modeless option",
		"Unknown model behavior is documented below.",
	} {
		if routerModelNotFoundLineRe.MatchString(negative) || isAgentErrLine(negative) {
			t.Fatalf("negative line %q falsely matched model-not-found screen detection", negative)
		}
	}
	if routerPermanentErrRe.MatchString("unknown modeless option") ||
		routerModelErrRe.MatchString("unknown modeless option") ||
		routerModelNotFoundErrRe.MatchString("unknown modeless option") {
		t.Fatal("word-boundary negative falsely matched classifier regexes")
	}

	for _, tc := range []struct {
		name string
		line string
	}{
		{name: "bare screen line", line: "unknown model key MODEL_KEY: model not found"},
		{name: "multi-space Error prefix", line: "Error   unknown  model key MODEL_KEY: model not found"},
		{name: "multi-space colon Error prefix", line: "Error  :  unknown model key MODEL_KEY: model  not  found"},
		{name: "bullet multi-space Error prefix", line: "● Error   unknown  model key X: model not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if cls := classifyRouterTurnError(tc.line); cls != routerErrPermanent {
				t.Fatalf("classifyRouterTurnError(%q) = %v, want routerErrPermanent", tc.line, cls)
			}
			sp, fake := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\n"+tc.line+"\n❯ \n")
			sp.mu.Lock()
			u := sp.addEntryLocked("user", mainThread, "Trigger check", "", "")
			trig := sp.ingestLocked("chat", mainThread, "you", u.Text, "", "", u.ID)
			trig.Status = "delivered"
			trig.Targets = nil
			sp.routerAskedAt = time.Now().Add(-15 * time.Second)
			sp.routerAskedChat = true
			sp.routerTurnTriggers = []string{trig.ID}
			sp.routerTurnPane = "w-old:p1"
			sp.routerTurnSession = "sess-old-1"
			sp.mu.Unlock()

			sp.routerSettled(ctx, "w-old:p1")
			waitRouterLaunchDone(t, sp)

			closed, created, _, _, _ := fake.snapshot()
			sp.mu.Lock()
			handled := sp.isRouterTriggerHandledLocked(trig.ID)
			status := trig.Status
			sp.mu.Unlock()
			if !slices.Contains(closed, "w-old") || len(created) != 1 || handled || status != "queued" {
				t.Fatalf("%s did not trigger cold restart cleanly: closed=%v created=%v handled=%v status=%q",
					tc.name, closed, created, handled, status)
			}
		})
	}
}

func TestRouterModelRestartCooldownIsolationManualResetAndContextIndependence(t *testing.T) {
	ctx := context.Background()
	modelErrScreen := "Reply with `collie reply`.\nfailed to construct executor: unknown model key MODEL_KEY: model not found\n❯ \n"

	t.Run("switching model is not blocked by old model cooldown", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		sp.st.Settings.RouterModel = "model-a"
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.mu.Unlock()
		sp.routerSettled(ctx, "w-old:p1")
		waitRouterLaunchDone(t, sp)

		fake.mu.Lock()
		fake.screenByPane["w-new-1:p1"] = modelErrScreen
		fake.mu.Unlock()
		now = now.Add(30 * time.Second)
		sp.mu.Lock()
		sp.st.Settings.RouterModel = "model-b"
		sp.setRouterLaunch(routerLaunchConfig{Kind: "agy", Model: "model-b"})
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.mu.Unlock()
		sp.routerSettled(ctx, "w-new-1:p1")
		waitRouterLaunchDone(t, sp)

		_, created, _, _, _ := fake.snapshot()
		if len(created) != 2 {
			t.Fatalf("new model must not be blocked by previous model cooldown: created=%v", created)
		}
	})

	t.Run("manual RestartRouter clears model restart cooldown", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.mu.Unlock()
		sp.routerSettled(ctx, "w-old:p1")
		waitRouterLaunchDone(t, sp)

		if err := sp.RestartRouter(ctx); err != nil {
			t.Fatalf("RestartRouter: %v", err)
		}
		waitRouterLaunchDone(t, sp)

		fake.mu.Lock()
		fake.screenByPane["w-new-2:p1"] = modelErrScreen
		fake.mu.Unlock()
		now = now.Add(30 * time.Second)
		sp.mu.Lock()
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.mu.Unlock()
		sp.routerSettled(ctx, "w-new-2:p1")
		waitRouterLaunchDone(t, sp)

		_, created, _, _, _ := fake.snapshot()
		if len(created) != 3 {
			t.Fatalf("post-manual-restart model error should get fresh cold restart: created=%v", created)
		}
	})

	t.Run("active context cooldown does not block model not found restart", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		sp.routerLastContextColdSwitchAt = now.Add(-30 * time.Second)
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.mu.Unlock()

		sp.routerSettled(ctx, "w-old:p1")
		waitRouterLaunchDone(t, sp)

		_, created, _, _, _ := fake.snapshot()
		if len(created) != 1 {
			t.Fatalf("context cooldown must not block model-not-found cold restart: created=%v", created)
		}
	})

	t.Run("active model cooldown does not block context overflow cold switch", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\nAPI Error: 400 context_length_exceeded\n❯ \n")
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		sp.mu.Lock()
		sp.routerLastModelColdRestartAt = now.Add(-30 * time.Second)
		sp.routerModelColdRestartKey = routerTargetKey("antigravity", "example-model")
		sp.routerAskedAt = time.Now().Add(-10 * time.Second)
		sp.mu.Unlock()

		sp.routerSettled(ctx, "w-old:p1")
		waitRouterLaunchDone(t, sp)

		_, created, _, _, _ := fake.snapshot()
		sp.mu.Lock()
		prev := sp.routerPrevUnflushed
		sp.mu.Unlock()
		if len(created) != 1 || prev == nil || prev.Reason != routerUnflushedReasonContextOverflow {
			t.Fatalf("model cooldown must not block context-overflow cold switch: created=%v prev=%+v", created, prev)
		}
	})
}

func TestRouterNonCatalogModelAndExcludedSignalsFailFastWithoutRestart(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name     string
		line     string
		wantCode string
		wantText string
	}{
		{name: "plan model not specified", line: "failed to construct executor: plan model not specified; you must specify a valid model", wantCode: "unknown", wantText: "模型不可用"},
		{name: "invalid model selection", line: "⚠ Error: invalid model selection", wantCode: "unknown", wantText: "模型不可用"},
		{name: "invalid model", line: `⚠ Error: invalid model "nonexistent-v9"`, wantCode: "unknown", wantText: "模型不可用"},
		{name: "unsupported model", line: `failed to construct executor: model "example-v9" is unsupported`, wantCode: "unknown", wantText: "模型不可用"},
		{name: "auth 401 mentioning model not found", line: "API Error: 401 Unauthorized: model not found", wantCode: "auth", wantText: "模型不可用"},
		{name: "auth_unavailable mentioning unknown model key", line: "failed to construct executor: auth_unavailable: unknown model key MODEL_KEY: model not found", wantCode: "auth", wantText: "模型不可用"},
		{name: "PERMISSION_DENIED mentioning model not found", line: "API Error: 400 PERMISSION_DENIED: model not found", wantCode: "auth", wantText: "模型不可用"},
		{name: "not_installed mentioning model not found", line: "failed to construct executor: not_installed: model not found", wantCode: "not_installed", wantText: "未安装"},
		{name: "rate limit 429 mentioning model not found", line: "API Error: 429 rate limit exceeded: model not found", wantCode: "rate", wantText: "频率限制"},
		{name: "billing limit mentioning model not found", line: "API Error: 400 billing limit reached: model not found", wantCode: "quota", wantText: "额度"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, fake := newModelColdRestartTestSuper(t, "Reply with `collie reply`.\n"+tc.line+"\n❯ \n")
			sp.mu.Lock()
			sp.routerAskedAt = time.Now().Add(-10 * time.Second)
			sp.mu.Unlock()

			sp.routerSettled(ctx, "w-old:p1")

			closed, created, _, prompts, _ := fake.snapshot()
			sp.mu.Lock()
			rErr := sp.routerErr
			lastAt := sp.routerLastModelColdRestartAt
			entries := slices.Clone(sp.st.Entries)
			sp.mu.Unlock()

			if len(closed) != 0 || len(created) != 0 || prompts != 0 || !lastAt.IsZero() {
				t.Fatalf("%s must fail fast without restart or stamping cooldown: closed=%v created=%v prompts=%d lastAt=%v",
					tc.name, closed, created, prompts, lastAt)
			}
			if rErr == nil || rErr.Code != tc.wantCode {
				t.Fatalf("routerErr = %+v, want code=%q", rErr, tc.wantCode)
			}
			if tc.wantCode != "rate" && tc.wantCode != "quota" && (len(entries) != 1 || entries[0].Tone != "error" || !strings.Contains(entries[0].Text, tc.wantText)) {
				t.Fatalf("unexpected entries: %+v", entries)
			}
			if tc.wantCode == "quota" && (len(entries) == 0 || !strings.Contains(entries[0].Text, tc.wantText)) {
				t.Fatalf("unexpected quota entries: %+v", entries)
			}
		})
	}
}

func TestRouterModelNotFoundGuardsAndConcurrentCooldown(t *testing.T) {
	ctx := context.Background()
	modelErrScreen := "Reply with `collie reply`.\nfailed to construct executor: unknown model key MODEL_KEY: model not found\n❯ \n"

	for _, tc := range []struct {
		name  string
		setup func(sp *Super)
	}{
		{name: "paused", setup: func(sp *Super) { sp.st.Settings.Paused = true }},
		{name: "routerLaunching", setup: func(sp *Super) { sp.routerLaunching = true }},
		{name: "dreaming", setup: func(sp *Super) { sp.dream = &dreamRun{} }},
		{name: "overlappedClosing", setup: func(sp *Super) { sp.routerOverlappedClosings = 1 }},
	} {
		t.Run("guard_"+tc.name, func(t *testing.T) {
			sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
			sp.mu.Lock()
			tc.setup(sp)
			sp.routerAskedAt = time.Now().Add(-10 * time.Second)
			sp.mu.Unlock()

			sp.routerSettled(ctx, "w-old:p1")

			sp.mu.Lock()
			lastAt := sp.routerLastModelColdRestartAt
			rErr := sp.routerErr
			overlapAfter := sp.routerOverlappedClosings
			sp.routerLaunching = false
			sp.routerOverlappedClosings = 0
			sp.mu.Unlock()

			if tc.name == "overlappedClosing" && overlapAfter != 1 {
				t.Fatalf("overlappedClosing barrier refcount drifted: got %d, want 1", overlapAfter)
			}

			closed, created, _, _, _ := fake.snapshot()
			if len(closed) != 0 || len(created) != 0 || !lastAt.IsZero() || rErr == nil {
				t.Fatalf("guard %s failed: closed=%v created=%v lastAt=%v rErr=%+v", tc.name, closed, created, lastAt, rErr)
			}
		})
	}

	t.Run("concurrent callers trigger at most one restart", func(t *testing.T) {
		sp, fake := newModelColdRestartTestSuper(t, modelErrScreen)
		now := time.Now().UTC().Truncate(time.Second)
		sp.nowFn = func() time.Time { return now }

		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make([]bool, 2)
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				results[idx] = sp.tryAutoColdRestartOnModelNotFound(ctx, "w-old:p1", "unknown model key MODEL_KEY: model not found", nil, false)
			}(i)
		}
		close(start)
		wg.Wait()
		waitRouterLaunchDone(t, sp)

		wins := 0
		for _, ok := range results {
			if ok {
				wins++
			}
		}
		closed, created, _, _, _ := fake.snapshot()
		if wins != 1 || len(created) != 1 || !slices.Contains(closed, "w-old") {
			t.Fatalf("expected exactly 1 concurrent cold restart: wins=%d closed=%v created=%v", wins, closed, created)
		}
	})
}
