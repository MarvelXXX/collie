package collie

import (
	"context"
	"database/sql"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Super is Collie's super-agent: one resident Router session (the herdr agent
// named "collie") that talks to the human and dispatches work, plus isolated
// Worker sessions (other herdr agents) that do it. Everything that reaches the
// system is a Trigger in a durable inbox; Collie filters, routes, batches and
// delivers triggers whenever the target session is free.
//
// Runtime state is organized into five embedded subdomains by lifecycle and
// lock responsibility:
//   - routerRuntime: resident router lifecycle, turns, retries, context window, and bypass self-heal
//   - workerRuntime: worker liveness, turn/ack/blocked tracking, retry backoff, transcripts, and GC
//   - dreamHandover: handover, nightly/manual dream, routines, and hub self-update restart gates
//   - deliveryQueue: router delivery/debounce/ack queue, say-dedup, approval tokens, outbox, and presence
//   - searchSync:    memory I/O locks, metadata cache, FTS5 search backfill/sync, and WAL checkpointing
type Super struct {
	s    *Server
	db   *sql.DB
	roDB *sql.DB // dedicated read-only WAL connection pool; nil falls back to db
	bin  string
	dir  string // ~/.config/collie

	mu                        sync.Mutex
	flushMu                   sync.Mutex // orders SQLite state commits
	liveMu                    sync.Mutex // guards lastLiveDigest/lastLiveAt/hasLastLive/lastRouter*/liveDigestGen
	lastLiveDigest            [16]byte
	lastRouterAlive           bool
	lastRouterStatus          string
	lastRouterPane            string
	lastRouterSession         string
	lastRouterKind            string
	lastLiveAt                time.Time
	hasLastLive               bool
	liveDigestGen             uint64
	liveLoopRunning           atomic.Bool
	runCtx                    context.Context // hub lifecycle context set by Run(), guarded by mu
	st                        *State
	saved                     *flushCache
	topicsMu                  sync.Mutex
	topicsCache               superTopicsCache // guarded by topicsMu
	dirty                     bool
	dirtyGen                  uint64
	sseGen                    atomic.Uint64
	deletedTimers             []string
	subs                      map[chan struct{}]bool
	nowFn                     func() time.Time                                                                                  // optional deterministic test clock (defaults to time.Now)
	hubStartAt                time.Time                                                                                         // process startup time; bounds post-restart screen-silence detection
	flushSaveFn               func(db *sql.DB, st *State, deletedTimers []string, cache *flushCache) (map[string]string, error) // optional test hook; defaults to saveStateCachedWithSearchDelta
	herdrWasDown              bool                                                                                              // local herdr was unreachable on a prior tick
	lastHerdrReconnectEpoch   uint64                                                                                            // last observed local herdr reconnect/boot epoch
	hubBinding                hubDBBinding
	workerRecoveryBlocked     bool
	workerRecoveryBlockReason string
	quarantinedWorkers        map[string]*Worker // historical workers from a binding-mismatched DB (pointer identity)
	quarantinedTriggers       map[string]bool    // historical queued triggers from a binding-mismatched DB
	tickStats                 superTickStats
	workerTickCursor          string // last Worker serviced by the single background tick

	routerRuntime
	workerRuntime
	dreamHandover
	deliveryQueue
	searchSync
	memGuard memGuardState

	secrets       *SecretStore
	integrations  *IntegrationManager
	feishu        *FeishuAdapter
	feishuOnboard *feishuOnboarder
	telegram      *TelegramAdapter
	wechat        *WeChatAdapter
	wechatOnboard *wechatOnboarder
	peers         *PeerManager
	plugins       *LocalPluginManager
	autoApprove   *unattendedApprovalAllowlist
}

// routerRuntime holds the resident router's in-memory session lifecycle,
// turn/retry state, stale-working & idle/cache-TTL tracking, context-window
// probes, quota fallback, and bypass self-heal flags. Guarded by Super.mu.
type routerRuntime struct {
	routerLaunching         bool
	rereadTrig              *Trigger // the pending "re-read ROUTER.md", if any
	routerLaunchAt          time.Time
	routerFresh             bool
	routerWasAlive          bool                        // router was observed alive; guides immediate recovery after herdr restart
	routerAskedAt           time.Time                   // last delivery to the router not yet followed by a reply or check
	routerAskedChat         bool                        // whether the active router turn includes a human chat trigger
	routerTurnTriggers      []string                    // trigger IDs delivered to the router in the active/latest turn
	routerTurnDeliverAfter  map[string]int64            // trigger ID → max Entry idNum right before prompt delivery (immune to st.Entries head trimming)
	routerInstructionsGuard *instructionsGuardSnapshot  // pre-turn instructions.md snapshot for pure external untrusted turns
	instructionsGuardGen    uint64                      // monotonic generation bumped on human save/import/chat disarm to prevent stale in-flight arming
	routerSilentAckSeq      uint64                      // monotonic counter for live silent-ack flashes
	routerSilentAck         *routerSilentAckState       // ephemeral silent-ack signal emitted when a human chat turn finishes cleanly without a reply
	routerMissed            map[string]missedHumanEntry // persisted unclosed human entries whose turn errored, crashed, or dropped on restart
	routerMissedLoaded      bool
	routerRestoredTurn      *routerActiveTurnCheckpoint // active turn restored from SQLite across a Hub restart, awaiting reconciliation
	routerTurnPane          string                      // pane ID of the active router turn (for restart-drop detection)
	routerTurnSession       string                      // session ID of the active router turn (for restart-drop detection)
	routerTurnPreUserCnt    int                         // router transcript user message count before active turn delivery
	routerRetries           int                         // turns in a row that ended on a retryable error
	routerRetryGen          uint64                      // monotonic token guarding scheduled router retry timers
	routerRetryTimer        *time.Timer                 // pending automatic retry timer for the router
	routerRetrying          bool                        // true while waiting on a silent automatic router retry
	routerRetryWasChat      bool                        // whether the turn being retried was a human chat turn
	routerRetryNextAt       time.Time                   // scheduled fire time of the active router retry timer
	routerRetryWaits        []time.Duration             // optional test override for router server-backoff waits
	routerQuickRetryWaits   []time.Duration             // optional test override for router quick-retry waits
	routerRegionRetryWaits  []time.Duration             // optional test override for router region-restricted retry waits
	routerLastPrompts       []string                    // recent prompts delivered to router (for auth-wall self-trigger exclusion)

	// Network-switch recovery overrides/state (<= 2 fields).
	routerNetworkRetryWaits []time.Duration // optional test override for router network-error retry waits
	routerNeedsNetRebuild   bool            // rebuild router pane losslessly on next network retry or human delivery
	// routerErr is the classified last hard router failure (launch failure or
	// exhausted API-error retries), surfaced as router.error for the Style A
	// onboarding fail state. Cleared on successful launch, recovery, restart
	// and engine switch. Guarded by mu; the pointed-to view is immutable once
	// published (replace the pointer, never mutate).
	routerErr             *RouterErrorView
	routerFallback        *routerFallbackState
	routerFallbackLoaded  bool
	routerBlockedTriggers []string
	routerBlockedLoaded   bool
	routerHandledTriggers map[string]time.Time // trigger IDs already handled by a router session (prevents duplicate re-delivery on switch/handover)
	quotaModelProbe       func(ctx context.Context, canonKind string) *ModelInfo
	routerNudged          bool       // the watchdog successfully interrupted and prompted this turn
	routerNudgeInFlight   *liveAgent // identifies the watchdog attempt across asynchronous RPCs
	routerUsage           ctxUsage
	// The model and effort the running router was launched with (unknown after a hub restart).
	routerRun                 *[2]string
	routerLaunch              *routerLaunchConfig
	routerCanonical           *routerCanonicalState
	routerCanonicalLoaded     bool
	routerWindowProbe         *routerWindowProbeCache
	routerWorkingSince        time.Time             // when router was first seen continuously "working"
	routerWorkingPane         string                // pane id tied to routerWorkingSince
	routerIdleScreen          screenMark            // static idle-looking screen observed while router reports "working"
	routerIdleCheckedAt       time.Time             // throttle pane.read checks during stale-working detection
	routerStaleWorking        bool                  // router is verified idle despite herdr reporting "working"
	routerScreenSamples       int                   // watchRouter progress samples collected in the current working turn
	routerTxStamp             routerTranscriptStamp // last observed bound transcript/.db stamp during current working turn
	routerTxBound             bool                  // true while watchRouter tracks a bound transcript source
	routerLocalWork           bool                  // cached paneHasLocalWork result from lazy >=2m probe
	routerLocalWorkAt         time.Time             // when routerLocalWork was last probed for the current silent period
	routerIdleSince           time.Time             // when alive router entered continuous idle/done state (long-absence idle rotation)
	routerBaselineTokens      int                   // first non-zero context usage observed in a freshly started router session (0 when adopted/unsampled)
	routerBaselineKey         string                // session or pane identity bound to routerBaselineTokens
	routerBaselineArmed       bool                  // true after Hub launches/rotates a fresh router session until its first non-zero usage is sampled
	routerPrevUnflushed       *routerUnflushedPrev  // one-shot pointer to the session rotated lightly without a memory flush
	routerNeedsBypassRelaunch bool                  // router pane missing bypass/model flags; heal once idle
	routerBypassPane          string                // pane ID tied to routerNeedsBypassRelaunch
	routerBypassSession       string                // session ID tied to routerNeedsBypassRelaunch
	routerOverlappedClosings  int                   // refcounted single-writer barrier while overlapped old-workspace close & fresh launch finish
	routerLaunchSeq           uint64                // monotonic sequence for temporary overlapped router launch names (collie-next-<n>)
	routerRestartQueued       bool                  // a RestartRouter arrived while another launch was active; re-run once it finishes
	routerRestartQueuedSilent bool                  // silent flag for the queued follow-up restart
	routerRenamePoll          time.Duration         // optional test override for canonical rename polling (default 150ms)
	routerRenamePendingMax    time.Duration         // optional test override for launch_pending rename wait ceiling (default 65s)
	routerLastRefusalSwitchAt time.Time             // anti-oscillation cooldown timestamp for automatic refusal fallback cold-switch
	routerLastFailureSwitchAt time.Time             // anti-oscillation cooldown timestamp for automatic rate/overload/stream_cut fallback cold-switch
	routerRefusalDialogPane   string                // pane ID where refusal_fallback_prompt was auto-answered
	routerRefusalDialogAt     time.Time             // when refusal_fallback_prompt was last auto-answered on routerRefusalDialogPane
	routerRefusalDialogCount  int                   // consecutive auto-answers on routerRefusalDialogPane within cooldown window
	routerRefusalNotifiedPane string                // pane ID already surfaced to human in ask-before-tool mode
}

// workerRuntime holds per-worker and pane-level liveness, turn/prompt/ack
// watermarks, blocked-dialog & auth-wall guards, bypass self-heal tracking,
// retry backoff timers, transcript caches, and hibernation GC state.
// Guarded by Super.mu except transcripts (guarded by transcriptsMu).
type workerRuntime struct {
	workerGeneration           uint64
	workerStops                map[string]*workerStop
	lastTrust                  map[string]time.Time // pane → when its trust dialog was last answered
	lastAnswer                 map[string]time.Time // pane → when a dialog there was just answered
	bypassVerified             map[string]bool      // pane → live process argv verified to have bypass/model flags
	bypassVerifiedPID          map[string]int       // pane → live native process PID observed when verified
	bypassCheckedAt            map[string]time.Time // pane → last pane.process_info verification timestamp
	bypassRecheckInterval      time.Duration        // optional test override for periodic PID/flag re-check (default 30s)
	bypassRelaunchAt           map[string]time.Time // target (router or worker name) → last bypass self-heal relaunch
	bypassRelaunching          map[string]bool      // worker name → in-flight lossless bypass relaunch (shields missing-pane check)
	workerNeedsBypassRelaunch  map[string]bool      // worker name → pane missing bypass flags; heal once idle
	lastScreen                 map[string]screenMark
	workerWatchdog             map[string]workerWatchdogState // worker → exponential stall-reminder backoff per working turn
	watchdogRegexScans         atomic.Int64                   // count of full auth/quota/stale-error regex scans in watchWorker
	transcriptsMu              sync.Mutex
	transcripts                map[string]*transcript
	noAgent                    map[string]time.Time              // worker → since when its pane has had no agent in it
	workerReadyAt              map[string]time.Time              // worker → when startAgent finished and left "starting"
	workerSeenLive             map[string]bool                   // worker → observed alive in at least one live snapshot
	workerMissed               map[string]int                    // worker → consecutive ticks absent from live snapshot
	workerRetryWaits           []time.Duration                   // optional test override for worker API error retry backoff
	workerRateLimitRetryWaits  []time.Duration                   // optional test override for worker 429/rate-limit retry backoff
	workerJitterFloat64        func() float64                    // optional deterministic test hook returning [0,1] for 429 backoff jitter
	workerFastSettleDelay      time.Duration                     // optional test override for fast-settle detection delay
	workerBgRecheckInterval    time.Duration                     // optional test override for waiting-worker background recheck interval
	workerWaitingConfirmDelay  time.Duration                     // optional test override for fromWaiting silent recheck confirmation delay (default 4s; <0 disables)
	workerAckDelay             time.Duration                     // optional test override for post-delivery consumption check delay
	workerAckEmptyGrace        time.Duration                     // optional test override for empty-composer grace before re-delivery (<0 disables)
	workerFlushGrace           time.Duration                     // optional test override for transcript flush grace re-check
	bypassBlockedGraceOverride time.Duration                     // optional test override for bypass-mode worker blocked silence window
	workerReportCloseGrace     time.Duration                     // optional test override for no-transcript post-report closing-reply grace
	authWallConfirmDelay       time.Duration                     // optional test override for double-tick auth-wall re-scan confirmation (default 2.5s; <0 disables)
	authWallPending            map[string]authWallPendingHit     // target ("collie" or worker name) → first-seen unconfirmed auth-wall candidate
	workerLastPrompts          map[string][]string               // worker name → recent prompts delivered (for auth-wall self-trigger exclusion)
	workerBlockedAt            map[string]time.Time              // worker → when current blocked dialog was first seen
	workerBlockedSurfaced      map[string]bool                   // worker → whether current blocked dialog has surfaced to the human
	workerBlockedActivity      map[string]workerBlockedActivity  // worker → screen/revision activity baseline while blocked
	workerRetryGen             map[string]uint64                 // worker → monotonic retry generation token
	workerRetryTimers          map[string]*time.Timer            // worker → active backoff retry timer
	workerRetryInFlight        map[string]bool                   // worker → retry prompt delivery in progress / just sent
	workerRetrySentAt          map[string]time.Time              // worker → when the latest retry prompt was delivered
	workerTurnAt               map[string]time.Time              // worker → when the current turn started
	workerPromptAt             map[string]time.Time              // worker → when a prompt was delivered, awaiting work/settle
	workerBgCheckAt            map[string]time.Time              // worker → when its background-task footer was last checked while waiting
	workerWaitingClearAt       map[string]time.Time              // worker → when background work first cleared while waiting, awaiting 1-beat confirmation
	workerBaseline             map[string]workerTurnBaseline     // worker → watermark before current turn (blocks stale resume replay)
	workerPendingAck           map[string]pendingWorkerDelivery  // worker → post-delivery consumption verification state
	workerReportState          map[string]workerReportTrack      // worker → post-report activity tracker for automatic mid-turn vs closing detection
	workerStaleWorking         map[string]workerStaleWorkingMark // worker → stale herdr "working" status override after mid-response API error
	workerBridgeIdleProbe      map[string]workerBridgeIdleState  // bridge/ACP/Pi worker → static clean-prompt observation while herdr reports "working"
	workerBridgeStaleThreshold time.Duration                     // optional test override for bridge/ACP/Pi worker stale-working self-heal threshold
	workerBridgeEscCooldown    time.Duration                     // optional test override for bridge/ACP/Pi worker Esc self-heal cooldown
	workerSendResuming         map[string]bool                   // worker → in-flight superSend transparent auto-resume guard
	workerSendResumeClosed     bool                              // shutdown gate under Super.mu preventing late workerSendResumeWG.Add
	workerSendResumeWG         sync.WaitGroup                    // tracks async post-hibernation auto-resume goroutines
	workerSendResumeHook       func(name string)                 // optional test hook called while workerSendResuming is held before spawnWithOptions
	workerInterruptPollBudget  time.Duration                     // optional test override for send --interrupt idle settle wait
	workerSpawnCancels         map[string]workerSpawnHandle      // worker → in-flight SpawnWithTopic cancellation handle
	engineSlotWaiters          map[string][]*engineSlotWaiter    // canonical engine kind → FIFO queue of spawns waiting for a slot
	workerSlotWaiting          map[string]uint64                 // worker name → generation currently waiting for an engine slot
	workerSlotAcquiredAt       map[string]time.Time              // worker name → when engine slot was acquired (startup timeout clock start)
	workerStartupWarned        map[string]time.Time              // worker → when startup watchdog warning was emitted (dedup)
	workerProbeExpiredAt       map[string]map[string]time.Time   // worker -> stage -> last probe-expired log time
	workerStartupSoftTimeout   time.Duration                     // optional test override for startup watchdog soft threshold
	workerStartupHardTimeout   time.Duration                     // optional test override for startup watchdog hard threshold
	watchdogLocalWorkFn        func(ctx context.Context, paneID, kind string) bool
	startingRecoveryPending    bool                          // DB-loaded starting workers waiting for herdr/node to answer
	startingRecoveryCursor     string                        // last starting Worker serviced by restart recovery
	workerOneShotGen           map[string]uint64             // worker → monotonic generation for pending oneshot auto-hibernate
	workerOneShotTimers        map[string]*time.Timer        // worker → grace timer before oneshot auto-hibernate
	workerOneShotCancels       map[string]context.CancelFunc // worker → cancels in-flight oneshot drain/hibernation
	workerOneShotDone          map[string]chan struct{}      // worker → closed when active in-flight retire releases gc.closing
	workerOneShotReportAt      map[string]time.Time          // worker → reportAt bound to pending/in-flight oneshot retire
	workerOneShotRef           map[string]workerRef          // worker → workerRef bound to pending/in-flight oneshot retire
	workerOneShotGrace         time.Duration                 // optional test override for oneshot post-report grace window
	workerOneShotWG            sync.WaitGroup                // tracks active oneshot auto-hibernate goroutines
	autoInFlight               map[string]int                // machine ID -> in-flight --machine auto spawns not yet in st.Workers
	autoRRSeq                  uint64                        // monotonic tie-breaker sequence for --machine auto
	gc                         workerGCState
}

type workerSpawnHandle struct {
	generation uint64
	cancel     context.CancelFunc
}

const (
	defaultWorkerStartupSoftTimeout = 75 * time.Second
	defaultWorkerStartupHardTimeout = 3 * time.Minute
)

func (sp *Super) startupSoftTimeout() time.Duration {
	if sp != nil && sp.workerStartupSoftTimeout > 0 {
		return sp.workerStartupSoftTimeout
	}
	return defaultWorkerStartupSoftTimeout
}

func (sp *Super) startupHardTimeout() time.Duration {
	if sp != nil && sp.workerStartupHardTimeout > 0 {
		return sp.workerStartupHardTimeout
	}
	return defaultWorkerStartupHardTimeout
}

func (sp *Super) registerWorkerSpawnLocked(ref workerRef, cancel context.CancelFunc) {
	if ref.name == "" || cancel == nil {
		return
	}
	if sp.workerSpawnCancels == nil {
		sp.workerSpawnCancels = map[string]workerSpawnHandle{}
	}
	sp.workerSpawnCancels[ref.name] = workerSpawnHandle{generation: ref.generation, cancel: cancel}
}

func (sp *Super) clearWorkerSpawnLocked(name string, generation uint64) {
	if sp == nil || name == "" {
		return
	}
	if cur, ok := sp.workerSpawnCancels[name]; ok && cur.generation == generation {
		delete(sp.workerSpawnCancels, name)
	}
}

func (sp *Super) cancelWorkerSpawnLocked(name string) {
	if sp == nil || name == "" {
		return
	}
	if cur, ok := sp.workerSpawnCancels[name]; ok {
		delete(sp.workerSpawnCancels, name)
		if cur.cancel != nil {
			cur.cancel()
		}
	}
}

func (sp *Super) isWorkerSpawningLocked(w *Worker) bool {
	if sp == nil || w == nil || w.Name == "" {
		return false
	}
	cur, ok := sp.workerSpawnCancels[w.Name]
	return ok && cur.generation == w.generation
}

// dreamHandover tracks memory handover, nightly/manual dream consolidation,
// scheduled routines, and hub self-update restart window gates. Guarded by Super.mu.
type dreamHandover struct {
	handover                      *handover            // set while the router writes its memory before a fresh session
	handoverStarting              bool                 // the handover prompt and marker are being committed
	lastHandoverSession           string               // previous session ID that completed handover (for handoff.md validation)
	lastHandoverSessionLoaded     bool                 // true once last_handover_session KV has been loaded from SQLite
	routerLastSoftPreRotateAt     time.Time            // cooldown timestamp preventing high-frequency soft idle pre-rotations
	routerLastContextColdSwitchAt time.Time            // anti-loop cooldown timestamp for automatic context_length_exceeded cold-switch rescue
	routerLastModelColdRestartAt  time.Time            // anti-loop cooldown timestamp for automatic model-not-found cold-restart rescue
	routerModelColdRestartKey     string               // canonical target key (kind|model) for routerLastModelColdRestartAt
	routerModelColdRestartIDs     map[string]bool      // trigger IDs already replayed once by automatic model-not-found cold restart
	activeHandoverLoaded          bool                 // true once active_handover presence in SQLite is synced in memory
	activeHandoverPresent         bool                 // true while an active_handover marker may exist in SQLite
	activeHandoverGen             uint64               // monotonic mutation counter for active_handover KV writes
	pendingHandoverRetryAfter     time.Time            // backoff gate before retrying auto-handover for pending router config
	memSnapshotMu                 sync.Mutex           // serializes async memory snapshot FIFO queue state
	memSnapshotQueue              []memorySnapshotJob  // pending point-in-time memory snapshots committed off the handover critical path
	memSnapshotRunning            bool                 // true while the single FIFO memory snapshot drainer goroutine is active
	memSnapshotWG                 sync.WaitGroup       // tracks queued/in-flight async memory snapshots for ordered sync & clean teardown
	pendingEngineSwitch           *pendingEngineSwitch // queued cross-engine switch waiting for active router turn to finish
	pendingEngineSwitchSeq        uint64               // monotonic sequence for queued cross-engine switch instances
	dream                         *dreamRun            // set while Collie sleeps and a dream session tidies its memory
	activeDreamPending            bool                 // persisted active_dream marker waiting for restart cleanup
	dreamRetryAfter               time.Time            // backoff gate before retrying a deferred nightly dream
	dreamNightlyRetries           int                  // deferred nightly dream attempts used today
	dreamRetryDay                 string               // local YYYY-MM-DD for dreamNightlyRetries
	dreamSkills                   dreamSkillStore      // persisted skill proposals and decision receipts
	dreamSkillsLoaded             bool                 // true once dreamSkills has been lazy-loaded from kv
	hubUpdating                   bool                 // set during the guarded Hub cutover
	hubDeliveries                 int                  // delivery and acknowledgement work admitted before cutover
	hubDeliveriesDrained          chan struct{}        // closed when those operations finish
	pendingUpdate                 *pendingUpdate       // active queued/pre-downloading/cutting-over Hub self-update
	pendingUpdWG                  sync.WaitGroup       // tracks active pendingUpdate background goroutines (clean shutdown / tests)
	lastUpdateErr                 *UpdateErrorView     // ephemeral manual queued-update failure surfaced to UI
	autoUpdTag                    string               // release tag tracked for auto-update failure backoff / explicit cancel skip
	autoUpdFailures               int                  // consecutive auto-update failure count for autoUpdTag
	autoUpdNextTryAt              time.Time            // earliest retry timestamp for autoUpdTag
	autoUpdWakeCh                 chan struct{}        // non-blocking wake signal for auto-update evaluation in Run()
}

// deliveryQueue tracks router delivery in-flight/ack/debounce/wake state,
// /say deduplication, approval tokens, entry cache, away notification outbox,
// and browser presence. Guarded by Super.mu.
type deliveryQueue struct {
	queueTimedOut                map[queueTarget]bool    // overdue targets logged on the previous worker tick
	queueStalledNotified         map[string]bool         // "<triggerID>\x00<target>" already emitted a one-time queue_stalled alert
	queueStallThreshold          time.Duration           // optional test override for queue_stalled threshold (default 3m)
	workerQueueDelivering        map[queueTarget]int     // prompt reservations per worker and trigger
	routerInterruptedDelivery    *routerDeliveryAttempt  // durable attempt awaiting a prompt result or recovery
	routerDelivering             map[string]bool         // trigger IDs currently mid-flight in deliverWithLive for router
	routerPendingAck             []pendingRouterDelivery // post-delivery consumption verification queue for the router
	routerAckSeq                 uint64                  // monotonic id generator for pendingRouterDelivery entries
	routerAckDelay               time.Duration           // optional test override for router post-delivery ack delay
	routerDebounceDisabled       bool                    // optional test override to bypass router delivery debounce
	deliveryBaselineTimeout      time.Duration           // optional test override for pre-delivery baseline read timeout
	deliveryPromptTimeout        time.Duration           // optional test override for herdr.Prompt guaranteed timeout budget
	deliveryBaselineWarnInterval time.Duration           // optional test override for rate-limited baseline timeout warning interval
	baselineMu                   sync.Mutex              // guards baselineInFlight and baselineWarnAt outside Super.mu
	baselineInFlight             map[string]bool         // key → whether a pre-delivery baseline read is currently executing
	baselineWarnAt               map[string]time.Time    // key → last time a baseline timeout warning was emitted
	webTypingUntil               time.Time               // deadline until which Web UI reports active typing/upload
	routerWakeCh                 chan struct{}           // non-blocking wake signal for Run() on immediate/debounce-due delivery
	routerDebounceTimer          *time.Timer             // one-shot wake timer aligned to the next router debounce deadline
	routerDebounceDueAt          time.Time               // scheduled fire time of routerDebounceTimer
	lastChatDelete               []string
	lastChatDeleteUntil          time.Time
	chatDeleteHold               map[string]time.Time  // entry ID → hold deadline during client 5s undo window
	chatDeleteHoldTimer          *time.Timer           // wakes router loop when earliest delete hold expires
	answeredDialogs              map[string]time.Time  // "<paneID>\x00<dialogID>" → answered timestamp (anti-replay for interactive approvals)
	humanWrite                   *humanWrite           // candidate-only transaction changes
	entryCache                   map[string]*Entry     // older later/pending entries resolved from SQLite
	sayDedup                     map[string]sayReceipt // client_msg_id → recent /api/super/say receipt
	approvalTokens               map[string]*approvalToken
	approvalLoaded               bool
	approvalLegacyCutoff         time.Time
	notifyBuf                    []notice
	notifyAt                     time.Time
	seenAt                       time.Time // when a page of Collie was last open in front of you
	seenURL                      string    // where that page was, for the link in a notification
	timerCheckInFlight           map[string]bool
	timerCheckTimeout            time.Duration
	timerCheckWG                 sync.WaitGroup
}

// searchSync isolates memory file I/O locks, memory metadata caching, FTS5
// search backfill/synchronization, and SQLite WAL checkpoint scheduling so
// heavy I/O never contends with Super.mu.
type searchSync struct {
	memIOMu             sync.Mutex
	memSnapshotLookPath func(string) (string, error) // optional test override for git lookup in memory history snapshots
	memMetaMu           sync.Mutex
	memMeta             map[string]memMetaEntry
	memGen              atomic.Uint64
	msgWriteMu          sync.Mutex
	taskIndexWriteMu    sync.Mutex
	memTaskMoveMu       sync.Mutex
	searchSyncMu        sync.Mutex
	walCheckpointMu     sync.Mutex
	walCheckpointRun    atomic.Bool
	walCheckpointWG     sync.WaitGroup
	walCheckpointFn     func(time.Time) (string, walCheckpointResult, bool)
	lastWALPassive      time.Time
	lastWALTruncate     time.Time
	lastWALBlockedWarn  time.Time
	walBlockedStreak    int
	dbMaintMu           sync.Mutex
	dbMaintRunning      atomic.Bool
	dbMaintWG           sync.WaitGroup
	lastDBMaint         time.Time
	lastDBMaintLoaded   bool
	searchBackfillOnce  sync.Once
	searchBackfillDone  chan struct{}
	searchStop          chan struct{} // closed on shutdown to abort a running backfill
	searchStopOnce      sync.Once
	searchHashesInit    bool
	searchSyncedGen     uint64
	searchSyncedRev     int
	searchSyncedClean   bool
	searchFileCache     map[string]searchFileWatermark
	searchFileCacheInit bool
}

type sayReceipt struct {
	entry   string
	trigger string
	picked  bool
	inPlace bool
	at      time.Time
}

type screenMark struct {
	hash        string
	since       time.Time
	txMod       time.Time
	flag        bool
	scanAt      time.Time
	title       string
	paneID      string
	workingHint bool
}

type workerWatchdogState struct {
	turnAt      time.Time
	alerts      int
	lastAlertAt time.Time
}

type workerBlockedActivity struct {
	paneID       string
	revision     uint64
	hash         string
	lastActiveAt time.Time
}

type workerBridgeIdleState struct {
	paneID    string
	hash      string
	since     time.Time
	lastEscAt time.Time
}

// workerReportTrack records a worker's latest `collie report` within its active
// turn so Hub can automatically tell whether the report closed the turn (suppress
// duplicate "finished a turn") or was merely a mid-turn progress update followed
// by further work (clear suppression so settlement notifies normally).
type workerReportTrack struct {
	reportAt                 time.Time // when Report() was invoked
	turnAt                   time.Time // sp.workerTurnAt[name] at the time of Report()
	paneID                   string    // worker's pane ID when tracked
	oneShotDone              bool      // true when `report --done` requested oneshot auto-hibernate for this report
	lifecycleWorked          bool      // confirmed post-report work (new turn, blocked dialog, prompt, retry, tool activity)
	lifecycleFromWorkingOnly bool      // true only when lifecycleWorked came solely from entering `working` (reversible if turn settles as a verified zero-tool post-done background notification)
	waitingBg                bool      // transiently settled into waiting due to detected background work (clears dedup, does not veto oneshot retire)
	screenWorked             bool      // screen-level post-report work observed while no local transcript is available
	screenInitialized        bool      // true once first post-report working screen was sampled
	sawReportOnScreen        bool      // true if a `collie report` command line was observed on screen
	lastHash                 string    // latest observed progressHash while working after Report()
	lastRev                  uint64    // latest observed pane revision while working after Report()
	lastTool                 string    // bottom-most non-report tool header observed on screen
	screenChanges            int       // distinct progressHash updates after the initial post-report working sample
}

const (
	defaultAuthWallConfirmDelay   = 2500 * time.Millisecond
	coldStartAuthWallConfirmDelay = 6 * time.Second
	coldStartAuthWallGraceWindow  = 15 * time.Second
	authWallPendingStaleWindow    = 15 * time.Second
	maxTrackedPromptsPerTarget    = 4
)

type authWallPendingHit struct {
	paneID       string
	worker       workerObservation
	rule         string
	firstAt      time.Time
	lastAt       time.Time
	confirmDelay time.Duration
}

func (sp *Super) recordRouterPromptLocked(prompt string) {
	if sp == nil || strings.TrimSpace(prompt) == "" {
		return
	}
	sp.routerLastPrompts = append(sp.routerLastPrompts, prompt)
	if len(sp.routerLastPrompts) > maxTrackedPromptsPerTarget {
		sp.routerLastPrompts = append([]string(nil), sp.routerLastPrompts[len(sp.routerLastPrompts)-maxTrackedPromptsPerTarget:]...)
	}
}

func (sp *Super) recordWorkerPromptLocked(name, prompt string) {
	if sp == nil || name == "" || strings.TrimSpace(prompt) == "" {
		return
	}
	if sp.workerLastPrompts == nil {
		sp.workerLastPrompts = map[string][]string{}
	}
	ps := append(sp.workerLastPrompts[name], prompt)
	if len(ps) > maxTrackedPromptsPerTarget {
		ps = append([]string(nil), ps[len(ps)-maxTrackedPromptsPerTarget:]...)
	}
	sp.workerLastPrompts[name] = ps
}

func (sp *Super) routerDeliveredPrompts(extraSpans ...string) []string {
	var raw []string
	if sp != nil {
		sp.mu.Lock()
		raw = make([]string, 0, len(sp.routerLastPrompts)+len(sp.routerPendingAck)+len(extraSpans))
		raw = append(raw, sp.routerLastPrompts...)
		for _, p := range sp.routerPendingAck {
			if strings.TrimSpace(p.Prompt) != "" {
				raw = append(raw, p.Prompt)
			}
		}
		sp.mu.Unlock()
	}
	for _, s := range extraSpans {
		if strings.TrimSpace(s) != "" {
			raw = append(raw, s)
		}
	}
	if len(raw) <= 1 {
		return raw
	}
	seen := make(map[string]struct{}, len(raw))
	spans := make([]string, 0, len(raw))
	for _, s := range raw {
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		spans = append(spans, s)
	}
	return spans
}

func (sp *Super) routerScreenOptions(ctx context.Context, pane, screen string, extraSpans ...string) cliAuthDetectOptions {
	opts := cliAuthDetectOptions{
		IgnoreSpans:             sp.routerDeliveredPrompts(extraSpans...),
		AnchorAfterRouterPrompt: true,
	}
	// recent_unwrapped joins terminal soft wraps. For a col-zero diagnostic
	// under a native TUI's rendered prompt, use the pane's actual width to
	// recognize the remaining hard wrap, including a single wrapped row.
	if sp.s != nil && sp.s.herdr != nil && pane != "" && strings.Contains(screen, "\n⎿") &&
		(strings.Contains(screen, "[collie] ") || strings.HasPrefix(screen, "#t")) {
		layoutCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer cancel()
		if size, err := sp.s.herdr.PaneSize(layoutCtx, pane); err == nil {
			opts.columns = size.Width
		}
	}
	return opts
}

func (sp *Super) workerAuthDetectOptions(w *Worker, extraSpans ...string) cliAuthDetectOptions {
	if sp == nil || w == nil {
		return cliAuthDetectOptions{IgnoreSpans: extraSpans}
	}
	sp.mu.Lock()
	ps := sp.workerLastPrompts[w.Name]
	spans := make([]string, 0, len(ps)+len(extraSpans)+2)
	spans = append(spans, ps...)
	if ack, ok := sp.workerPendingAck[w.Name]; ok && strings.TrimSpace(ack.prompt) != "" {
		spans = append(spans, ack.prompt)
	}
	if strings.TrimSpace(w.Task) != "" {
		spans = append(spans, w.Task)
	}
	sp.mu.Unlock()
	for _, s := range extraSpans {
		if strings.TrimSpace(s) != "" {
			spans = append(spans, s)
		}
	}
	return cliAuthDetectOptions{
		IgnoreSpans: spans,
	}
}

// authWallConfirmDelayLocked resolves the required re-scan confirmation window
// for targetKey. Newly spawned workers (and freshly launched routers) within
// coldStartAuthWallGraceWindow receive a slightly longer confirmation window
// (6s) so transient credential-loading banners during cold start never false-kill
// while genuine unauthenticated sessions still fail promptly (~10s).
func (sp *Super) authWallConfirmDelayLocked(targetKey, rule string, now time.Time) time.Duration {
	if sp == nil {
		return 0
	}
	if sp.authWallConfirmDelay != 0 {
		return sp.authWallConfirmDelay
	}
	delay := defaultAuthWallConfirmDelay
	if rule == workerHardQuotaRule || rule == workerStaleAPIErrorRule {
		return delay
	}
	var startedAt time.Time
	if targetKey == routerName {
		startedAt = sp.routerLaunchAt
	} else if sp.st != nil {
		if w := sp.st.Workers[targetKey]; w != nil {
			startedAt = w.CreatedAt
		}
	}
	if !startedAt.IsZero() {
		age := now.Sub(startedAt)
		if age >= -time.Second && age < coldStartAuthWallGraceWindow {
			delay = coldStartAuthWallConfirmDelay
		}
	}
	return delay
}

// confirmAuthWall enforces a short re-scan confirmation window (default 2.5s,
// or 6s during a target's cold-start grace window) on live sessions before
// stopping a router or worker, so transient tool/search output or cold-start
// credential-loading flashes never trigger a false kill while genuine
// interactive sign-in screens stay pinned and confirm promptly.
func (sp *Super) confirmAuthWall(targetKey, paneID string, wall cliAuthWall, now time.Time) bool {
	if sp == nil {
		return true
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.confirmAuthWallLocked(targetKey, paneID, wall, now, workerObservation{})
}

func (sp *Super) confirmAuthWallLocked(targetKey, paneID string, wall cliAuthWall, now time.Time, obs workerObservation) bool {
	rule := firstNonEmpty(wall.Rule, classifyCLIAuthRule(wall.Reason))
	delay := sp.authWallConfirmDelayLocked(targetKey, rule, now)
	if delay < 0 {
		return true
	}
	if sp.authWallPending == nil {
		sp.authWallPending = map[string]authWallPendingHit{}
	}
	prev, ok := sp.authWallPending[targetKey]
	if !ok || prev.paneID != paneID || prev.worker != obs || prev.rule != rule || now.Sub(prev.lastAt) > authWallPendingStaleWindow {
		sp.authWallPending[targetKey] = authWallPendingHit{
			paneID:       paneID,
			worker:       obs,
			rule:         rule,
			firstAt:      now,
			lastAt:       now,
			confirmDelay: delay,
		}
		log.Printf("auth-wall candidate on %s (pane=%s rule=%s); awaiting %.1fs re-scan confirmation", targetKey, paneID, rule, delay.Seconds())
		return false
	}
	needed := prev.confirmDelay
	if needed <= 0 {
		needed = delay
	}
	if now.Sub(prev.firstAt) < needed {
		prev.lastAt = now
		sp.authWallPending[targetKey] = prev
		return false
	}
	delete(sp.authWallPending, targetKey)
	return true
}

func (sp *Super) confirmWorkerAuthWall(obs workerObservation, paneID string, wall cliAuthWall, now time.Time) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.observedWorkerLocked(obs) != nil && sp.confirmAuthWallLocked(obs.name, paneID, wall, now, obs)
}

type workerAuthCheckResult uint8

const (
	workerAuthNone workerAuthCheckResult = iota
	workerAuthPending
	workerAuthConfirmed
)

// evaluateWorkerAuthWall runs context-aware CLI auth-wall detection on screen
// and gates termination through confirmAuthWall so startup, blocked, and live
// watchdog paths share one source of truth.
func (sp *Super) evaluateWorkerAuthWall(obs workerObservation, paneID, screen string, now time.Time) (cliAuthWall, workerAuthCheckResult) {
	sp.mu.Lock()
	w := sp.observedWorkerLocked(obs)
	if w == nil {
		sp.mu.Unlock()
		return cliAuthWall{}, workerAuthNone
	}
	snapshot := Worker{Name: w.Name, Task: w.Task}
	sp.mu.Unlock()
	wall, ok := detectCLIAuthWallEx(screen, sp.workerAuthDetectOptions(&snapshot))
	if !ok {
		sp.mu.Lock()
		if sp.observedWorkerLocked(obs) != nil {
			if prev, exists := sp.authWallPending[obs.name]; exists && prev.rule != workerHardQuotaRule && prev.rule != workerStaleAPIErrorRule {
				delete(sp.authWallPending, obs.name)
			}
		}
		sp.mu.Unlock()
		return cliAuthWall{}, workerAuthNone
	}
	if sp.confirmWorkerAuthWall(obs, firstNonEmpty(paneID, obs.paneID), wall, now) {
		return wall, workerAuthConfirmed
	}
	return wall, workerAuthPending
}

// handleWorkerScreenAuthWall evaluates screen for a CLI auth wall on w and
// terminates the worker only once confirmAuthWall confirms persistence.
func (sp *Super) handleWorkerScreenAuthWall(obs workerObservation, paneID, screen string, now time.Time) (matched, confirmed bool) {
	wall, res := sp.evaluateWorkerAuthWall(obs, paneID, screen, now)
	switch res {
	case workerAuthConfirmed:
		sp.failWorkerCLIAuthWall(obs, wall)
		return true, true
	case workerAuthPending:
		return true, false
	default:
		return false, false
	}
}

func (sp *Super) clearAuthWallPending(targetKey string) {
	if sp == nil || targetKey == "" {
		return
	}
	sp.mu.Lock()
	delete(sp.authWallPending, targetKey)
	sp.mu.Unlock()
}
