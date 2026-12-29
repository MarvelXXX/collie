package collie

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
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
	reportAt          time.Time // when Report() was invoked
	turnAt            time.Time // sp.workerTurnAt[name] at the time of Report()
	paneID            string    // worker's pane ID when tracked
	oneShotDone       bool      // true when `report --done` requested oneshot auto-hibernate for this report
	lifecycleWorked   bool      // confirmed post-report work (new turn, blocked dialog, prompt, retry, tool activity)
	waitingBg         bool      // transiently settled into waiting due to detected background work (clears dedup, does not veto oneshot retire)
	screenWorked      bool      // screen-level post-report work observed while no local transcript is available
	screenInitialized bool      // true once first post-report working screen was sampled
	sawReportOnScreen bool      // true if a `collie report` command line was observed on screen
	lastHash          string    // latest observed progressHash while working after Report()
	lastRev           uint64    // latest observed pane revision while working after Report()
	lastTool          string    // bottom-most non-report tool header observed on screen
	screenChanges     int       // distinct progressHash updates after the initial post-report working sample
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

func (sp *Super) now() time.Time {
	if sp != nil && sp.nowFn != nil {
		return sp.nowFn()
	}
	return time.Now()
}

const (
	routerName  = "collie"
	routerLabel = "collie · router"
)

const mainThread = "chat:main"

var detectInitialSettingsFn = func(s *Server, home string) Settings {
	return s.detectInitialSettings(home)
}

func newSuper(s *Server, dir string) (*Super, error) {
	bin, _ := os.Executable()
	if r, err := filepath.EvalSymlinks(bin); err == nil {
		bin = r
	}
	bin = stableBin(bin, dir)
	sp := &Super{
		s: s, dir: dir, bin: bin,
		subs:       map[chan struct{}]bool{},
		hubStartAt: time.Now(),
		workerRuntime: workerRuntime{
			lastScreen:            map[string]screenMark{},
			workerWatchdog:        map[string]workerWatchdogState{},
			workerStaleWorking:    map[string]workerStaleWorkingMark{},
			transcripts:           map[string]*transcript{},
			noAgent:               map[string]time.Time{},
			workerReadyAt:         map[string]time.Time{},
			workerSeenLive:        map[string]bool{},
			workerMissed:          map[string]int{},
			workerRetryGen:        map[string]uint64{},
			workerRetryTimers:     map[string]*time.Timer{},
			workerRetryInFlight:   map[string]bool{},
			workerRetrySentAt:     map[string]time.Time{},
			workerTurnAt:          map[string]time.Time{},
			workerPromptAt:        map[string]time.Time{},
			workerBlockedActivity: map[string]workerBlockedActivity{},
			workerBaseline:        map[string]workerTurnBaseline{},
			workerPendingAck:      map[string]pendingWorkerDelivery{},
			workerReportState:     map[string]workerReportTrack{},
			gc:                    workerGCState{startedAt: time.Now()},
		},
		deliveryQueue: deliveryQueue{
			routerWakeCh: make(chan struct{}, 1),
			sayDedup:     map[string]sayReceipt{},
		},
		searchSync: searchSync{
			searchStop: make(chan struct{}),
		},
		autoApprove: loadAutoApproveAllowlistFromEnv(),
	}
	if len(sp.autoApprove.feishuChats) > 0 || len(sp.autoApprove.peers) > 0 {
		log.Printf("collie: unattended approval allowlist enabled (feishu_chats=%d, peers=%d)", len(sp.autoApprove.feishuChats), len(sp.autoApprove.peers))
	}
	dbPath := filepath.Join(dir, "herd.db") // ~/.collie/collie.db belongs to another app
	db, err := openDB(dbPath)
	if err != nil {
		return nil, err
	}
	sp.db = db
	if sp.st, err = initState(db, s.home, func(home string) Settings { return detectInitialSettingsFn(s, home) }); err != nil {
		_ = db.Close()
		return nil, err
	}
	var bindSock string
	var isolated, adopt bool
	if s != nil {
		if s.herdr != nil {
			bindSock = s.herdr.LocalSocket()
		}
		isolated = s.isolated
		adopt = s.adoptDB
	}
	if !adopt {
		adopt = envTruthy(os.Getenv(collieAdoptDBEnv))
	}
	if !isolated {
		isolated = envTruthy(os.Getenv(collieIsolatedEnv))
	}
	bindDec, err := evaluateHubDBBinding(db, dir, bindSock, isolated, adopt, sp.st)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if roDB, roErr := openReadOnlyDB(dbPath); roErr == nil {
		sp.roDB = roDB
	} else {
		log.Printf("db: open read-only pool (%s): %v (falling back to primary handle)", dbPath, roErr)
	}
	sp.applyHubBindingDecision(bindDec)
	sp.loadLastDBMaint()
	if !sp.workerRecoveryBlocked {
		_, sp.activeDreamPending = sp.loadActiveDream()
		hm, ok := sp.loadActiveHandover()
		sp.activeHandoverLoaded = true
		sp.activeHandoverPresent = ok
		if ok {
			sp.handover = hm.toHandover()
		}
	} else {
		sp.activeHandoverLoaded = true
	}
	sec, err := openSecretStore(dir)
	if err != nil {
		sp.closeReadDB()
		_ = db.Close()
		return nil, err
	}
	sp.secrets = sec
	sp.integrations = newIntegrationManager(sp, db, sec)
	sp.feishu = newFeishuAdapter(sp, sp.integrations)
	sp.feishuOnboard = newFeishuOnboarder(sp, sp.integrations)
	sp.telegram = newTelegramAdapter(sp, sp.integrations)
	sp.wechat = newWeChatAdapter(sp, sp.integrations)
	sp.wechatOnboard = newWeChatOnboarder(sp, sp.integrations)
	sp.integrations.Register(sp.feishu)
	sp.integrations.Register(sp.telegram)
	sp.integrations.Register(sp.wechat)
	sp.integrations.Register(newGitForgeAdapter(sp, sp.integrations, newGitHubProvider()))
	for _, cliProv := range DiscoverCLIProviders(dir) {
		sp.integrations.Register(newGitForgeAdapter(sp, sp.integrations, cliProv))
	}
	sp.peers = newPeerManager(sp, db, sec)
	sp.plugins = newLocalPluginManager(dir, s.home, sec, sp.integrations, func() {
		sp.mu.Lock()
		sp.changedLocked()
		sp.mu.Unlock()
	})
	sp.plugins.defaultWebPluginFn = sp.defaultWebPlugin
	sp.plugins.safeAutoUpdateFn = sp.pluginSafeAutoUpdateEnabled
	sp.plugins.hasActiveWorkersFn = sp.hasActiveWorkers
	// #t17087: collapse duplicate open option groups already in the loaded
	// state (stacks accumulated before this feature or cards written through
	// direct entry paths) so the first snapshot after upgrade is clean.
	dirtyGen := sp.dirtyGen
	if !sp.workerRecoveryBlocked {
		if !sp.loadHubRestartCheckpointLocked() {
			sp.loadActiveTurnCheckpointLocked()
		}
	}
	reconciledIDs := sp.reconcileDuplicateOptionsLocked(time.Now())
	startupDirty := sp.dirtyGen != dirtyGen
	if startupDirty || len(reconciledIDs) > 0 {
		sp.flush()
	}
	if len(reconciledIDs) > 0 {
		if sp.integrations != nil {
			summary := "相同选项组已被更新的重复提问自动顶替"
			for _, id := range reconciledIDs {
				id := id
				go sp.integrations.SyncResolved(context.Background(), id, summary, "")
			}
		}
	}
	// First boot after the FTS5 upgrade builds the unified index in the
	// background (500 rows/batch, 10ms yield) so startup never blocks on it.
	sp.startSearchBackfill()
	return sp, nil
}

// ---------------------------------------------------------------- state plumbing

func (sp *Super) changedLocked() {
	sp.markDirtyLocked()
	if sp.humanWrite == nil {
		sp.broadcastSSELocked()
	}
}

func (sp *Super) markDirtyLocked() {
	sp.dirty = true
	sp.dirtyGen++
}

// broadcastSSELocked wakes live /api/super/events SSE subscribers for ephemeral
// UI-only state updates (such as router micro-status) without dirtying persisted
// SQLite state or emitting chat/Feishu notifications.
func (sp *Super) broadcastSSELocked() {
	sp.sseGen.Add(1)
	for ch := range sp.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (sp *Super) sseGeneration() uint64 {
	if sp == nil {
		return 0
	}
	return sp.sseGen.Load()
}

func (sp *Super) subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	sp.mu.Lock()
	sp.subs[ch] = true
	sp.mu.Unlock()
	return ch, func() { sp.mu.Lock(); delete(sp.subs, ch); sp.mu.Unlock() }
}

func cloneEntry(e *Entry) *Entry {
	if e == nil {
		return nil
	}
	ec := *e
	if e.Re != nil {
		re := *e.Re
		ec.Re = &re
	}
	ec.Options = slices.Clone(e.Options)
	ec.SwitchOptions = slices.Clone(e.SwitchOptions)
	if e.Pick != nil {
		pk := *e.Pick
		ec.Pick = &pk
	}
	ec.Files = slices.Clone(e.Files)
	ec.Reactions = cloneEntryReactions(e.Reactions)
	ec.Grounding = cloneEntryGrounding(e.Grounding)
	ec.feishuOriginChain = nil
	return &ec
}

func cloneWorker(w *Worker) *Worker {
	if w == nil {
		return nil
	}
	wc := *w
	wc.WorkspaceHistory = slices.Clone(w.WorkspaceHistory)
	if w.Run != nil {
		r := *w.Run
		wc.Run = &r
	}
	if w.IdleSince != nil {
		ts := *w.IdleSince
		wc.IdleSince = &ts
	}
	return &wc
}

func cloneTimer(tm *Timer) *Timer {
	cp := *tm
	if tm.LastRun != nil {
		at := *tm.LastRun
		cp.LastRun = &at
	}
	if tm.LastTriggeredAt != nil {
		at := *tm.LastTriggeredAt
		cp.LastTriggeredAt = &at
	}
	cp.StandingKeys = slices.Clone(tm.StandingKeys)
	cp.Runs = cloneTimerRuns(tm.Runs)
	return &cp
}

func cloneStateForFlushFiltered(st *State, cache *flushCache, workerStops map[string]*workerStop) *State {
	if st == nil {
		return nil
	}
	cp := &State{
		routerKV:         cloneStringMap(st.routerKV),
		offWindowAcks:    maps.Clone(st.offWindowAcks),
		Seq:              st.Seq,
		ChatRevision:     st.ChatRevision,
		Pinned:           slices.Clone(st.Pinned),
		PinnedTopics:     slices.Clone(st.PinnedTopics),
		ClosedTopics:     cloneStringMap(st.ClosedTopics),
		TopicMeta:        cloneTopicMeta(st.TopicMeta),
		PendingIDs:       slices.Clone(st.PendingIDs),
		LastReadEntryID:  st.LastReadEntryID,
		TopicReadFloor:   st.TopicReadFloor,
		TopicReadCursors: cloneStringMap(st.TopicReadCursors),
		Settings:         cloneSettingsForFlush(st.Settings),
	}
	var h flushSigHasher
	if st.Triggers != nil {
		cp.Triggers = make([]*Trigger, 0)
		for _, t := range st.Triggers {
			if t == nil {
				continue
			}
			if prev, ok := cache.triggers[t.ID]; ok && prev == h.trigger(t) {
				continue
			}
			tc := *t
			tc.Targets = slices.Clone(t.Targets)
			cp.Triggers = append(cp.Triggers, &tc)
		}
	}
	if st.Threads != nil {
		cp.Threads = make(map[string]*Thread, len(st.Threads))
		for k, th := range st.Threads {
			if th == nil {
				continue
			}
			thc := *th
			thc.Subscribers = slices.Clone(th.Subscribers)
			thc.Triggers = slices.Clone(th.Triggers)
			cp.Threads[k] = &thc
		}
	}
	if st.Workers != nil {
		cp.Workers = make(map[string]*Worker)
		for k, w := range st.Workers {
			if w == nil {
				continue
			}
			if workerStops[k] == nil {
				if prev, ok := cache.workers[k]; ok && prev == h.worker(w) {
					continue
				}
			}
			cp.Workers[k] = cloneWorker(w)
		}
	}
	if st.Entries != nil {
		cp.Entries = make([]*Entry, 0, len(st.Entries))
		for _, e := range st.Entries {
			if e == nil {
				continue
			}
			cp.Entries = append(cp.Entries, cloneEntry(e))
		}
	}
	if st.Dismissed != nil {
		cp.Dismissed = make(map[string]bool, len(st.Dismissed))
		for k, v := range st.Dismissed {
			cp.Dismissed[k] = v
		}
	}
	if st.Timers != nil {
		cp.Timers = make([]*Timer, 0)
		for _, tm := range st.Timers {
			if tm == nil {
				continue
			}
			if prev, ok := cache.timers[tm.ID]; ok && prev == h.timer(tm) {
				continue
			}
			cp.Timers = append(cp.Timers, cloneTimer(tm))
		}
	}
	if len(st.BuiltinTimers) > 0 {
		cp.BuiltinTimers = make(map[string]*Timer, len(st.BuiltinTimers))
		for k, tm := range st.BuiltinTimers {
			if tm != nil {
				cp.BuiltinTimers[k] = cloneTimer(tm)
			}
		}
	}
	if cache.workerTopics == nil || len(cp.Workers) > 0 || cache.workerTopicsCount != len(st.Workers) {
		wt := make(map[string]*topicAgg)
		for _, w := range st.Workers {
			if isTopicAggWorker(w) {
				addTopicAgg(wt, w.Topic, w.CreatedAt, w.Thread, w.Name)
			}
		}
		flat := make(map[string]topicAgg, len(wt))
		for k, a := range wt {
			flat[k] = *a
		}
		cache.workerTopics = flat
		cache.workerTopicsCount = len(st.Workers)
	}
	aggs := make(map[string]*topicAgg, len(cache.workerTopics)+8)
	for k, a := range cache.workerTopics {
		cpAgg := a
		aggs[k] = &cpAgg
	}
	for _, e := range st.Entries {
		if isTopicAggEntry(e) {
			addTopicAgg(aggs, e.Topic, e.At, e.Thread, e.ID)
		}
	}
	cp.flushDelta = &flushStateDelta{
		totalWorkers:  len(st.Workers),
		totalTimers:   len(st.Timers),
		totalTriggers: len(st.Triggers),
		topicAggs:     aggs,
	}
	return cp
}

func cloneStateForFlush(st *State) *State {
	if st == nil {
		return nil
	}
	cp := &State{
		routerKV:         cloneStringMap(st.routerKV),
		offWindowAcks:    maps.Clone(st.offWindowAcks),
		Seq:              st.Seq,
		ChatRevision:     st.ChatRevision,
		Pinned:           slices.Clone(st.Pinned),
		PinnedTopics:     slices.Clone(st.PinnedTopics),
		ClosedTopics:     cloneStringMap(st.ClosedTopics),
		TopicMeta:        cloneTopicMeta(st.TopicMeta),
		PendingIDs:       slices.Clone(st.PendingIDs),
		LastReadEntryID:  st.LastReadEntryID,
		TopicReadFloor:   st.TopicReadFloor,
		TopicReadCursors: cloneStringMap(st.TopicReadCursors),
		Settings:         cloneSettingsForFlush(st.Settings),
	}
	if st.Triggers != nil {
		cp.Triggers = make([]*Trigger, 0, len(st.Triggers))
		for _, t := range st.Triggers {
			if t == nil {
				continue
			}
			tc := *t
			tc.Targets = slices.Clone(t.Targets)
			cp.Triggers = append(cp.Triggers, &tc)
		}
	}
	if st.Threads != nil {
		cp.Threads = make(map[string]*Thread, len(st.Threads))
		for k, th := range st.Threads {
			if th == nil {
				continue
			}
			thc := *th
			thc.Subscribers = slices.Clone(th.Subscribers)
			thc.Triggers = slices.Clone(th.Triggers)
			cp.Threads[k] = &thc
		}
	}
	if st.Workers != nil {
		cp.Workers = make(map[string]*Worker, len(st.Workers))
		for k, w := range st.Workers {
			if w == nil {
				continue
			}
			cp.Workers[k] = cloneWorker(w)
		}
	}
	if st.Entries != nil {
		cp.Entries = make([]*Entry, 0, len(st.Entries))
		for _, e := range st.Entries {
			if e == nil {
				continue
			}
			cp.Entries = append(cp.Entries, cloneEntry(e))
		}
	}
	if st.Dismissed != nil {
		cp.Dismissed = make(map[string]bool, len(st.Dismissed))
		for k, v := range st.Dismissed {
			cp.Dismissed[k] = v
		}
	}
	if st.Timers != nil {
		cp.Timers = make([]*Timer, 0, len(st.Timers))
		for _, tm := range st.Timers {
			if tm == nil {
				continue
			}
			cp.Timers = append(cp.Timers, cloneTimer(tm))
		}
	}
	if len(st.BuiltinTimers) > 0 {
		cp.BuiltinTimers = make(map[string]*Timer, len(st.BuiltinTimers))
		for k, tm := range st.BuiltinTimers {
			if tm != nil {
				cp.BuiltinTimers[k] = cloneTimer(tm)
			}
		}
	}
	return cp
}

func cloneSettingsForFlush(s Settings) Settings {
	s.RouterArgs = slices.Clone(s.RouterArgs)
	s.EngineOverrides = cloneEngineOverrides(s.EngineOverrides)
	s.MorningBrief = cloneRoutineConfig(s.MorningBrief)
	s.WeeklyReview = cloneRoutineConfig(s.WeeklyReview)
	s.StaleFollow = cloneRoutineConfig(s.StaleFollow)
	s.ProactiveCheckin = cloneRoutineConfig(s.ProactiveCheckin)
	if s.AutoUpdate != nil {
		s.AutoUpdate = newBool(*s.AutoUpdate)
	}
	if s.PluginSafeAutoUpdate != nil {
		s.PluginSafeAutoUpdate = newBool(*s.PluginSafeAutoUpdate)
	}
	if s.DelegateDecisionEnabled != nil {
		s.DelegateDecisionEnabled = newBool(*s.DelegateDecisionEnabled)
	}
	if s.DelegateDecisionLabel != nil {
		s.DelegateDecisionLabel = newString(*s.DelegateDecisionLabel)
	}
	return s
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// stateSilentlyChangedSinceSnapshot catches rare in-place mutations that set
// sp.dirty = true directly without bumping sp.dirtyGen via sp.changedLocked()
// (e.g. worker Session/IdleSince updates in super_loop.go or topic backbinding),
// ensuring flush never drops their dirty flag or trims unflushed state.
func stateSilentlyChangedSinceSnapshot(snap, cur *State, saved *flushCache) bool {
	if snap == nil || cur == nil {
		return snap != cur
	}
	expectedWorkers := len(snap.Workers)
	expectedTimers := len(snap.Timers)
	expectedTriggers := len(snap.Triggers)
	if snap.flushDelta != nil {
		expectedWorkers = snap.flushDelta.totalWorkers
		expectedTimers = snap.flushDelta.totalTimers
		expectedTriggers = snap.flushDelta.totalTriggers
	}
	if cur.Seq != snap.Seq ||
		cur.LastReadEntryID != snap.LastReadEntryID ||
		cur.TopicReadFloor != snap.TopicReadFloor ||
		!maps.Equal(cur.TopicReadCursors, snap.TopicReadCursors) ||
		len(cur.Triggers) != expectedTriggers ||
		len(cur.Threads) != len(snap.Threads) ||
		len(cur.Workers) != expectedWorkers ||
		len(cur.Entries) != len(snap.Entries) ||
		len(cur.Timers) != expectedTimers ||
		len(cur.Pinned) != len(snap.Pinned) ||
		!slices.Equal(cur.PinnedTopics, snap.PinnedTopics) ||
		!maps.Equal(cur.ClosedTopics, snap.ClosedTopics) ||
		!topicMetaEqual(cur.TopicMeta, snap.TopicMeta) ||
		len(cur.PendingIDs) != len(snap.PendingIDs) ||
		len(cur.Dismissed) != len(snap.Dismissed) {
		return true
	}
	if snap.flushDelta != nil && saved != nil {
		for name, cw := range cur.Workers {
			if cw == nil {
				continue
			}
			if sw, ok := snap.Workers[name]; ok {
				if cw.Session != sw.Session || !timePtrEqual(cw.IdleSince, sw.IdleSince) || cw.Status != sw.Status || cw.Topic != sw.Topic {
					return true
				}
				continue
			}
			if q, ok := saved.workerQuicks[name]; !ok || !q.matches(cw) {
				return true
			}
		}
	} else {
		for name, sw := range snap.Workers {
			cw := cur.Workers[name]
			if cw == nil || cw.Session != sw.Session || !timePtrEqual(cw.IdleSince, sw.IdleSince) || cw.Status != sw.Status || cw.Topic != sw.Topic {
				return true
			}
		}
	}
	for i, se := range snap.Entries {
		ce := cur.Entries[i]
		if se == nil || ce == nil {
			if se != ce {
				return true
			}
			continue
		}
		if ce.ID != se.ID || ce.Topic != se.Topic || ce.SilentAck != se.SilentAck || !slices.Equal(ce.Reactions, se.Reactions) || ce.clapCount() != se.clapCount() || ce.isDownvoted() != se.isDownvoted() {
			return true
		}
	}
	return false
}

func (sp *Super) flush() {
	_ = sp.flushErr()
}

func (sp *Super) flushErr() error {
	if sp == nil || sp.db == nil {
		return nil
	}
	sp.flushMu.Lock()
	defer sp.flushMu.Unlock()
	return sp.flushLocked(false, nil, nil)
}

// flushLocked persists sp.st to SQLite while the caller holds sp.flushMu (and
// NOT sp.mu). When force is false it skips clean state. Optional mutateSnap
// stages a candidate change onto the flushed snapshot without exposing
// uncommitted state in sp.st, and applyOnSuccess commits that change under
// sp.mu only after the save succeeds.
func (sp *Super) flushLocked(force bool, mutateSnap func(*State), applyOnSuccess func()) error {
	sp.mu.Lock()
	if sp.st == nil || (!force && !sp.dirty) {
		sp.mu.Unlock()
		return nil
	}
	if sp.saved == nil {
		sp.saved = newFlushCache()
	} else {
		sp.saved.ensureMaps()
	}
	saveFn := sp.flushSaveFn
	var snap *State
	if !force && mutateSnap == nil && saveFn == nil && len(sp.saved.workers) > 0 {
		snap = cloneStateForFlushFiltered(sp.st, sp.saved, sp.workerStops)
	} else {
		snap = cloneStateForFlush(sp.st)
	}
	for name, stop := range sp.workerStops {
		if w := sp.st.Workers[name]; w != nil && w.generation == stop.ref.generation && w.stopEpoch == stop.ref.stopEpoch {
			// A hub restart during close uses the last committed lifecycle.
			// Normal pane reconciliation handles a workspace already closed.
			restoreWorkerBeforeStopForFlush(snap.Workers[name], stop)
		}
	}
	if mutateSnap != nil {
		mutateSnap(snap)
	}
	delTimers := slices.Clone(sp.deletedTimers)
	delCount := len(sp.deletedTimers)
	gen := sp.dirtyGen
	// Non-search maps in sp.saved are exclusively accessed under sp.flushMu.
	// Only sp.saved.search is shared with search_index.go under sp.mu, so pass
	// a snapshot copy and merge newly indexed hashes back under sp.mu after commit.
	workCache := &flushCache{
		kv:                sp.saved.kv,
		triggers:          sp.saved.triggers,
		threads:           sp.saved.threads,
		workers:           sp.saved.workers,
		workerQuicks:      sp.saved.workerQuicks,
		entries:           sp.saved.entries,
		timers:            sp.saved.timers,
		search:            cloneStringMap(sp.saved.search),
		workerTopics:      sp.saved.workerTopics,
		workerTopicsCount: sp.saved.workerTopicsCount,
		topicAggs:         sp.saved.topicAggs,
	}
	if workCache.search == nil {
		workCache.search = map[string]string{}
	}
	sp.mu.Unlock()

	if saveFn == nil {
		saveFn = saveStateCachedWithSearchDelta
	}
	searchDelta, err := saveFn(sp.db, snap, delTimers, workCache)
	if err != nil {
		log.Printf("save state: %v", err)
		return err
	}

	sp.mu.Lock()
	if sp.saved == nil {
		sp.saved = newFlushCache()
	} else {
		sp.saved.ensureMaps()
	}
	for k, v := range searchDelta {
		sp.saved.search[k] = v
	}
	if workCache.topicAggs != nil && sp.saved.topicAggs != nil {
		sp.saved.topicAggs = workCache.topicAggs
	}
	for id, ack := range snap.offWindowAcks {
		if current, ok := sp.st.offWindowAcks[id]; ok && current == ack {
			delete(sp.st.offWindowAcks, id)
		}
	}
	if delCount > 0 {
		if len(sp.deletedTimers) <= delCount {
			sp.deletedTimers = nil
		} else {
			sp.deletedTimers = append([]string(nil), sp.deletedTimers[delCount:]...)
		}
	}
	if applyOnSuccess != nil {
		applyOnSuccess()
	}
	if sp.dirtyGen == gen && !stateSilentlyChangedSinceSnapshot(snap, sp.st, sp.saved) {
		sp.st.trim() // history beyond the working set stays in SQLite
		sp.saved.prune(sp.st)
		sp.dirty = false
	}
	sp.mu.Unlock()
	return nil
}

func (sp *Super) addEntryLocked(role, thread, text, ref, tone string) *Entry {
	return sp.addEntryReplyLocked(role, thread, text, ref, tone, nil, nil, false)
}

// addSilentEntryLocked records an Entry in the local timeline without queuing
// any external push notifications (Lark/Feishu/webhook). Used by offline
// background maintenance such as nightly dreaming so it never wakes the human.
func (sp *Super) addSilentEntryLocked(role, thread, text, ref, tone string) *Entry {
	e := &Entry{ID: sp.st.nextID("e"), Role: role, Thread: thread, Text: text, At: time.Now(), Ref: ref, Tone: tone}
	sp.st.Entries = append(sp.st.Entries, e)
	sp.changedLocked()
	return e
}

func (sp *Super) addEntryReLocked(role, thread, text, ref, tone string, re *Quote) *Entry {
	return sp.addEntryReplyLocked(role, thread, text, ref, tone, re, nil, false)
}

func (sp *Super) addEntryReplyLocked(role, thread, text, ref, tone string, re *Quote, opts []string, check bool, files ...string) *Entry {
	e := &Entry{ID: sp.st.nextID("e"), Role: role, Thread: thread, Text: text, At: time.Now(), Ref: ref, Tone: tone, Re: re, Options: opts, Files: files, Check: check}
	sp.publishEntryLocked(e, false)
	return e
}

func (sp *Super) publishEntryLocked(e *Entry, externalOrigin bool) {
	if e.Role == "event" && isWorkerEntryRef(e.Ref) && sp.st != nil {
		if w := sp.st.Workers[e.Ref]; w != nil {
			e.WorkerID = w.ID
			if tp := sp.workerTopicLocked(e.Ref); tp != "" {
				e.Topic = tp
			}
			if e.replyChannel == "" {
				e.replyChannel = sp.resolveWorkerIMChannelLocked(w, 0)
			}
		}
	}
	sp.st.Entries = append(sp.st.Entries, e)
	if entryInThread(e, mainThread) && (e.Role == "user" || e.Role == "collie") {
		sp.reviveClosedTopicForEntryLocked(e)
	}
	if e.Role == "collie" && e.ID != "" && (len(cleanOptions(e.Options)) > 0 || e.Check) {
		sp.trackPendingLocked(e.ID)
	}
	if e.Role == "collie" || e.Tone == "blocked" || e.Tone == "error" {
		ext := externalOrigin || isExternalQuote(e.Re) || e.replyChannel != ""
		if sp.queueNotifyWithOriginLocked(e.Role, e.Text, e.Tone, e.Re, e.Check, ext, e.Options...) {
			idx := len(sp.notifyBuf) - 1
			sp.notifyBuf[idx].entryID = e.ID
			sp.notifyBuf[idx].topic = sp.effectiveEntryTopicDisplayLocked(e)
			sp.notifyBuf[idx].workerLabel = sp.effectiveEntryWorkerLabelLocked(e)
			sp.notifyBuf[idx].targetChannel = e.replyChannel
		}
	}
	sp.changedLocked()
}

const (
	maxReplyOptions           = 6
	maxReplyOptionRunes       = 240
	maxReplySuggestRunes      = 80
	maxReplyFiles             = 12
	topicInputMaxRunes        = 40
	sayDedupTTL               = 2 * time.Minute
	maxSayDedup               = 512
	replyBackfillWorkerMaxAge = 90 * time.Second
	// autoSourceReMaxAge bounds how old the human's latest external chat:main
	// message may be for an unquoted Collie reply (`collie reply` without --re)
	// to automatically inherit its quote so the UI Copy & open button resolves.
	autoSourceReMaxAge = time.Hour
)

func isWorkerNameBoundaryBlock(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func replyMentionsWorkerName(text, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || text == "" {
		return false
	}
	for off := 0; off < len(text); {
		idx := strings.Index(text[off:], name)
		if idx < 0 {
			return false
		}
		start := off + idx
		end := start + len(name)
		leftOK := start == 0 || !isWorkerNameBoundaryBlock(text[start-1])
		rightOK := end == len(text) || !isWorkerNameBoundaryBlock(text[end])
		if leftOK && rightOK {
			return true
		}
		off = start + 1
	}
	return false
}

// backfillMentionedBareWorkersLocked closes attribution gaps when the router
// spawns a recent worker without --topic/--origin (or hits the multi-topic
// ambiguity guard) and then explicitly names that worker in a same-turn reply,
// or replies directly to/mentioning a recently-reported done (non-gone) worker.
// Existing Topic/OriginEntry values are never overwritten and conflicting
// topics are never bridged.
func (sp *Super) backfillMentionedBareWorkersLocked(thread, text, replyTopic, replyOrigin, reWorker string, now time.Time) bool {
	if sp == nil || sp.st == nil || (text == "" && strings.TrimSpace(reWorker) == "") {
		return false
	}
	replyTopic = cleanTopic(replyTopic)
	replyOrigin = strings.TrimSpace(replyOrigin)
	reWorker = strings.TrimSpace(reWorker)
	if replyTopic == "" && replyOrigin == "" {
		return false
	}
	wantThread := normalizeThreadID(thread)
	replyTopicKey := normalizeTopicKey(replyTopic)
	changed := false
	topicChanged := false
	spawnTopicTargets := map[string]*Worker{}
	for _, w := range sp.st.Workers {
		if w == nil || w.Name == "" || normalizeThreadID(w.Thread) != wantThread {
			continue
		}
		if w.Status == "gone" {
			continue
		}
		curTopic := cleanTopic(w.Topic)
		curOrigin := strings.TrimSpace(w.OriginEntry)
		if curTopic != "" && curOrigin != "" {
			continue
		}
		if curTopic != "" && replyTopicKey != "" && normalizeTopicKey(curTopic) != replyTopicKey {
			continue
		}
		if curOrigin != "" && replyTopicKey != "" {
			if orig := sp.findEntryLocked(curOrigin); orig != nil {
				if ot := cleanTopic(orig.Topic); ot != "" && normalizeTopicKey(ot) != replyTopicKey {
					continue
				}
			}
		}
		isReWorker := reWorker != "" && w.Name == reWorker
		if !isReWorker {
			recent := false
			if !w.CreatedAt.IsZero() {
				age := now.Sub(w.CreatedAt)
				if age >= -5*time.Second && age <= replyBackfillWorkerMaxAge {
					recent = true
				}
			}
			if !recent && w.Status == "done" && !w.ReportAt.IsZero() {
				reportAge := now.Sub(w.ReportAt)
				if reportAge >= -5*time.Second && reportAge <= replyBackfillWorkerMaxAge {
					recent = true
				}
			}
			if !recent {
				continue
			}
			if !replyMentionsWorkerName(text, w.Name) {
				continue
			}
		}
		wChanged := false
		if curTopic == "" && replyTopic != "" {
			w.Topic = replyTopic
			wChanged = true
			topicChanged = true
			spawnTopicTargets[w.Name] = w
		}
		if curOrigin == "" && replyOrigin != "" {
			w.OriginEntry = replyOrigin
			wChanged = true
		}
		if wChanged {
			changed = true
			if sp.saved != nil {
				sp.saved.invalidateWorker(w.Name)
			}
		}
	}
	if len(spawnTopicTargets) > 0 {
		for i := len(sp.st.Entries) - 1; i >= 0; i-- {
			ent := sp.st.Entries[i]
			if ent == nil || ent.Role != "event" || ent.Tone != "spawn" {
				continue
			}
			w := spawnTopicTargets[ent.Ref]
			if w == nil || cleanTopic(ent.Topic) != "" {
				continue
			}
			if w.ID != "" && ent.WorkerID != "" && ent.WorkerID != w.ID {
				continue
			}
			if !ent.At.IsZero() && ent.At.Before(w.CreatedAt.Add(-5*time.Second)) {
				continue
			}
			cp := *ent
			cp.Topic = replyTopic
			sp.st.Entries[i] = &cp
			if sp.entryCache != nil {
				if _, ok := sp.entryCache[ent.ID]; ok {
					sp.entryCache[ent.ID] = &cp
				}
			}
			if sp.saved != nil && ent.ID != "" {
				delete(sp.saved.entries, ent.ID)
			}
			changed = true
		}
	}
	if changed {
		sp.changedLocked()
	}
	return topicChanged
}

func cleanOptions(raw []string) []string {
	var out []string
	for _, s := range raw {
		s = oneLine(s)
		if r := []rune(s); len(r) > maxReplyOptionRunes {
			s = strings.TrimSpace(string(r[:maxReplyOptionRunes]))
		}
		if s == "" || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
		if len(out) >= maxReplyOptions {
			break
		}
	}
	return out
}

func cleanSuggest(raw string) string {
	s := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	s = oneLine(s)
	if s == "" {
		return ""
	}
	for _, pair := range [][2]string{
		{`"`, `"`},
		{`'`, `'`},
		{"\u201c", "\u201d"},
		{"\u2018", "\u2019"},
		{"\u300c", "\u300d"},
	} {
		if strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) && len(s) > len(pair[0])+len(pair[1]) {
			inner := strings.TrimSpace(s[len(pair[0]) : len(s)-len(pair[1])])
			if inner != "" && !strings.Contains(inner, pair[0]) && !strings.Contains(inner, pair[1]) {
				s = inner
				break
			}
		}
	}
	if r := []rune(s); len(r) > maxReplySuggestRunes {
		s = strings.TrimSpace(string(r[:maxReplySuggestRunes]))
	}
	return s
}

func cleanFiles(raw []string) []string {
	var out []string
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" || strings.ContainsAny(s, "\r\n\x00") || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
		if len(out) >= maxReplyFiles {
			break
		}
	}
	return out
}

// ---------------------------------------------------------------- router tool guardrails

var externalChannelRoutingTagRe = regexp.MustCompile(
	`(?i)(?:\[|【)\s*(?:` +
		`群只读反馈` +
		`|受控回群(?:指引)?` +
		`|(?:好?狗友|好友边牧)来信` +
		`|模式[:：]\s*(?:无在线订阅\s*Agent[，,]?\s*降级为)?只读调研建议` +
		`|(?:(?:collie\s+|friend\s+collie\s+)?pal|peer)\s+mail` +
		`|(?:(?:feishu|lark)\s+)?(?:read[- ]?only\s+)?group\s+(?:read[- ]?only\s+)?feedback` +
		`|(?:feishu|lark)\s+read[- ]?only\s+feedback` +
		`|read[- ]?only\s+feedback` +
		`|controlled\s+group\s+reply` +
		`|mode[:：]\s*read[- ]?only\s+advise` +
		`)(?:\s*[\]】]|[\s·:：\-—–|/….,][^\r\n\]】]*[\]】])`,
)

func stripInlineBackticks(line string) string {
	if !strings.ContainsRune(line, '`') {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	for i := 0; i < len(line); {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++
			continue
		}
		j := i
		for j < len(line) && line[j] == '`' {
			j++
		}
		ticks := j - i
		closeEnd := -1
		for k := j; k < len(line); {
			if line[k] != '`' {
				k++
				continue
			}
			m := k
			for m < len(line) && line[m] == '`' {
				m++
			}
			if m-k == ticks {
				closeEnd = m
				break
			}
			k = m
		}
		if closeEnd >= 0 {
			b.WriteByte(' ')
			i = closeEnd
		} else {
			b.WriteString(line[i:j])
			i = j
		}
	}
	return b.String()
}

func stripMarkdownCodeSpans(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	var fenceChar byte
	fenceLen := 0
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if !inFence {
			if len(trim) >= 3 && (trim[0] == '`' || trim[0] == '~') {
				ch := trim[0]
				n := 0
				for n < len(trim) && trim[n] == ch {
					n++
				}
				if n >= 3 && (ch == '~' || !strings.ContainsRune(trim[n:], '`')) {
					inFence = true
					fenceChar = ch
					fenceLen = n
					continue
				}
			}
			out = append(out, stripInlineBackticks(line))
		} else if len(trim) >= fenceLen && trim[0] == fenceChar {
			n := 0
			for n < len(trim) && trim[n] == fenceChar {
				n++
			}
			if n >= fenceLen && strings.TrimSpace(trim[n:]) == "" {
				inFence = false
			}
		}
	}
	return strings.Join(out, "\n")
}

// findExternalChannelRoutingTag scans a worker brief or send payload for copied
// router-only external channel routing tags (Feishu group feedback, Pal mail,
// GitForge read-only advise headers, and their English forms), ignoring code
// spans/fences and Markdown links.
func findExternalChannelRoutingTag(text string) string {
	cleaned := stripMarkdownCodeSpans(text)
	for _, loc := range externalChannelRoutingTagRe.FindAllStringIndex(cleaned, -1) {
		// Skip Markdown links like [Group feedback](https://...).
		if loc[1] < len(cleaned) && cleaned[loc[1]] == '(' {
			continue
		}
		return cleaned[loc[0]:loc[1]]
	}
	return ""
}

// validateWorkerBrief rejects router-only external channel routing headers
// accidentally copied verbatim into `collie spawn` or `collie send`.
func validateWorkerBrief(text string) error {
	if tag := findExternalChannelRoutingTag(text); tag != "" {
		return fmt.Errorf(
			"brief contains copied external channel routing tag %q; remove router-only channel wrappers and write a self-contained worker brief (goal, context, constraints, done criteria; wrap literal tag names in backticks if referencing them in code)",
			clip(oneLine(tag), 64),
		)
	}
	return nil
}

// validateReplyCheckOptExclusion enforces mutual exclusion between --check
// (pure offline wrap-up) and --opt (actionable buttons that wake Collie).
func validateReplyCheckOptExclusion(check bool, options []string) error {
	if check && len(options) > 0 {
		return fmt.Errorf("--check and --opt cannot be used together (use --check alone for a pure offline finish needing no Collie follow-up, or --opt alone when Collie should act on the human's pick)")
	}
	return nil
}

const (
	topicDatePattern = `(?:` +
		`20\d{2}[-/.](?:1[0-2]|0?[1-9])[-/.](?:3[01]|[12]\d|0?[1-9])` +
		`|20\d{2}(?:1[0-2]|0[1-9])(?:3[01]|[12]\d|0[1-9])` +
		`|20\d{2}-?[Ww](?:5[0-3]|[1-4]\d|0?[1-9])` +
		`|(?:1[0-2]|0?[1-9])[-/](?:3[01]|[12]\d|0?[1-9])(?:[-/]20\d{2})?` +
		`|(?:20\d{2}年)?(?:1[0-2]|0?[1-9])月(?:3[01]|[12]\d|0?[1-9])[日号]` +
		`|(?:[Jj]an(?:uary)?|[Ff]eb(?:ruary)?|[Mm]ar(?:ch)?|[Aa]pr(?:il)?|[Mm]ay|[Jj]un(?:e)?|[Jj]ul(?:y)?|[Aa]ug(?:ust)?|[Ss]ep(?:t(?:ember)?)?|[Oo]ct(?:ober)?|[Nn]ov(?:ember)?|[Dd]ec(?:ember)?)\.?\s+(?:3[01]|[12]\d|0?[1-9])(?:st|nd|rd|th)?(?:,\s*20\d{2})?` +
		`)`
	topicTimePattern = `(?:2[0-3]|1\d|0?\d):[0-5]\d(?::[0-5]\d)?(?:\s*[AaPp][Mm])?`
)

var topicDateTimeExprRe = regexp.MustCompile(`^(?:` + topicDatePattern + `(?:\s+` + topicTimePattern + `)?|` + topicTimePattern + `)`)

func cleanTopicSpaces(s string) string {
	if s == "" {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func trimTopicPrefixSeparators(s string) string {
	return strings.TrimLeft(s, " \t-–—:：·|/_、，,")
}

func isTopicPrefixBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if strings.ContainsRune(" \t-–—:：·|/_、，,", r) {
		return true
	}
	return r >= 0x80 && !unicode.IsDigit(r)
}

func stripLeadingTopicDateTime(s string) (string, bool) {
	cur := strings.TrimSpace(s)
	stripped := false
	for pass := 0; pass < 3 && cur != ""; pass++ {
		var closeStr string
		var openLen int
		switch {
		case strings.HasPrefix(cur, "["):
			closeStr, openLen = "]", 1
		case strings.HasPrefix(cur, "("):
			closeStr, openLen = ")", 1
		case strings.HasPrefix(cur, "【"):
			closeStr, openLen = "】", len("【")
		case strings.HasPrefix(cur, "（"):
			closeStr, openLen = "）", len("（")
		}
		if openLen > 0 {
			if idx := strings.Index(cur[openLen:], closeStr); idx > 0 {
				inner := strings.TrimSpace(cur[openLen : openLen+idx])
				if loc := topicDateTimeExprRe.FindStringIndex(inner); loc != nil && loc[1] == len(inner) {
					cur = trimTopicPrefixSeparators(cur[openLen+idx+len(closeStr):])
					stripped = true
					continue
				}
			}
		}
		loc := topicDateTimeExprRe.FindStringIndex(cur)
		if loc == nil {
			break
		}
		rest := cur[loc[1]:]
		if !isTopicPrefixBoundary(rest) {
			break
		}
		cur = trimTopicPrefixSeparators(rest)
		stripped = true
	}
	return strings.TrimSpace(cur), stripped
}

// normalizeTopicInput cleans an explicit --topic value from CLI/API callers:
// collapses control characters/whitespace, silently strips leading date/time
// prefixes (rejecting pure date/time topics), and enforces topicInputMaxRunes.
func normalizeTopicInput(raw string) (topic string, err error) {
	orig := cleanTopicSpaces(raw)
	if orig == "" {
		return "", nil
	}
	cleaned, stripped := stripLeadingTopicDateTime(orig)
	if stripped && cleaned == "" {
		return "", fmt.Errorf("--topic %q contains only a date/time; pass a short fixed title without a date/time prefix", orig)
	}
	if n := utf8.RuneCountInString(cleaned); n > topicInputMaxRunes {
		return "", fmt.Errorf("--topic is too long (%d chars, max %d); pass a concise title (4–12 CJK chars or a few English words)", n, topicInputMaxRunes)
	}
	return cleaned, nil
}

func (sp *Super) lookupSayDedupLocked(id string, now time.Time) (sayReceipt, bool) {
	if id == "" || len(sp.sayDedup) == 0 {
		return sayReceipt{}, false
	}
	r, ok := sp.sayDedup[id]
	if !ok {
		return sayReceipt{}, false
	}
	if now.Sub(r.at) > sayDedupTTL {
		delete(sp.sayDedup, id)
		return sayReceipt{}, false
	}
	return r, true
}

func (sp *Super) recordSayDedupLocked(id, entryID, triggerID string, now time.Time) {
	if id == "" {
		return
	}
	if sp.sayDedup == nil {
		sp.sayDedup = map[string]sayReceipt{}
	}
	for k, v := range sp.sayDedup {
		if now.Sub(v.at) > sayDedupTTL {
			delete(sp.sayDedup, k)
		}
	}
	for len(sp.sayDedup) >= maxSayDedup {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range sp.sayDedup {
			if oldestKey == "" || v.at.Before(oldestAt) {
				oldestKey, oldestAt = k, v.at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(sp.sayDedup, oldestKey)
	}
	sp.sayDedup[id] = sayReceipt{entry: entryID, trigger: triggerID, at: now}
}

// Reply posts Collie's message to a conversation thread, with optional quote,
// quick-reply buttons or --check review flag, and returns any soft warning for the CLI.
func (sp *Super) Reply(thread, text, reID string, options []string, check ...bool) (*Entry, string) {
	chk := len(check) > 0 && check[0]
	return sp.ReplyFiles(thread, text, reID, options, chk, nil)
}

// ReplyFiles posts Collie's message with optional attached deliverable file paths.
func (sp *Super) ReplyFiles(thread, text, reID string, options []string, check bool, files []string) (*Entry, string) {
	return sp.ReplyWithSource(thread, text, reID, options, check, files, SourceMeta{})
}

// ReplyWithSource posts Collie's message with optional deliverable file paths,
// external source badge metadata (source_label + http(s):// or native app scheme://
// source_url + source_handoff), and optional noCopyOpen opt-out flag.
func (sp *Super) ReplyWithSource(thread, text, reID string, options []string, check bool, files []string, src SourceMeta, noCopyOpen ...bool) (*Entry, string) {
	hideCopyOpen := len(noCopyOpen) > 0 && noCopyOpen[0]
	return sp.ReplyWithTopic(thread, text, reID, options, check, files, src, hideCopyOpen, "")
}

// ReplyWithTopic posts Collie's message with optional source metadata,
// noCopyOpen flag, and optional short topic title. When topic is non-empty,
// it is persisted on the reply and auto-backbound to the originating untagged
// message (from --re or the unique active trigger on thread).
func (sp *Super) ReplyWithTopic(thread, text, reID string, options []string, check bool, files []string, src SourceMeta, noCopyOpen bool, topic string) (*Entry, string) {
	return sp.ReplyWithTopicWorker(thread, text, reID, "", options, check, files, src, noCopyOpen, topic)
}

// ReplyWithTopicWorker posts Collie's message like ReplyWithTopic, additionally
// accepting an optional worker name when --re is omitted. Provenance resolves
// strictly in priority order: explicit --re > explicit --worker / single-worker
// active turn (tracing OriginEntry first, falling back to worker label) > topic.
func (sp *Super) ReplyWithTopicWorker(thread, text, reID, worker string, options []string, check bool, files []string, src SourceMeta, noCopyOpen bool, topic string) (*Entry, string) {
	e, warn, err := sp.postReplyWithGrounding(thread, text, reID, worker, cleanOptions(options), check, files, src, noCopyOpen, topic, nil, approvalScope{})
	if err != nil {
		return nil, err.Error()
	}
	return e, warn
}

func (sp *Super) postReplyWithGrounding(thread, text, reID, worker string, opts []string, check bool, files []string, src SourceMeta, noCopyOpen bool, topic string, scan *routerReplyGrounding, scope approvalScope) (*Entry, string, error) {
	e, _, warn, err := sp.postReplyWithGroundingAndSupersedes(thread, text, reID, worker, opts, check, files, src, noCopyOpen, topic, nil, scan, scope)
	return e, warn, err
}

func (sp *Super) postReplyWithGroundingAndSupersedes(thread, text, reID, worker string, opts []string, check bool, files []string, src SourceMeta, noCopyOpen bool, topic string, supersedes []string, scan *routerReplyGrounding, scope approvalScope) (*Entry, []string, string, error) {
	e, sup, _, warn, err := sp.postReplyWithRemind(thread, text, reID, worker, opts, check, files, src, false, noCopyOpen, topic, supersedes, "", "", scan, scope)
	return e, sup, warn, err
}

func (sp *Super) postReplyWithRemind(thread, text, reID, worker string, opts []string, check bool, files []string, src SourceMeta, copyOpen, noCopyOpen bool, topic string, supersedes []string, remindSpec string, suggest string, scan *routerReplyGrounding, scope approvalScope) (*Entry, []string, string, string, error) {
	return sp.postReplyWithRemindAndSummary(thread, text, reID, worker, opts, check, files, src, copyOpen, noCopyOpen, topic, "", supersedes, remindSpec, suggest, scan, scope)
}

func (sp *Super) postReplyWithRemindAndSummary(thread, text, reID, worker string, opts []string, check bool, files []string, src SourceMeta, copyOpen, noCopyOpen bool, topic string, summary string, supersedes []string, remindSpec string, suggest string, scan *routerReplyGrounding, scope approvalScope) (*Entry, []string, string, string, error) {
	text = strings.TrimSpace(text)
	rawThread := strings.TrimSpace(thread)
	peerThreadFallback := strings.HasPrefix(rawThread, "peer:")
	if rawThread == "" || peerThreadFallback {
		thread = mainThread
	} else {
		thread = rawThread
	}
	if check && len(opts) > 0 {
		check = false
	}
	var suggestWarn string
	sg := cleanSuggest(suggest)
	if sg != "" && (len(opts) > 0 || check) {
		sg = ""
		suggestWarn = "--suggest ignored when --opt or --check is set"
	}
	remindSpec = strings.TrimSpace(remindSpec)
	fs := sp.persistReplyImageFiles(cleanFiles(files))
	sm := cleanSourceMeta(src)
	tp := cleanTopic(topic)
	sp.mu.Lock()
	now := sp.now()
	var remindNext time.Time
	if remindSpec != "" {
		var err error
		remindNext, err = parseSpec(remindSpec, now)
		if err != nil {
			sp.mu.Unlock()
			return nil, nil, "", "", err
		}
	}
	re, effReID, reWarn := sp.resolveReplyQuoteLocked(reID, tp)
	var workerWarn, resolvedWorker string
	if re == nil && strings.TrimSpace(reID) == "" {
		if wn := strings.TrimSpace(worker); wn != "" {
			re, workerWarn = sp.workerProvenanceQuoteLocked(wn, tp, true)
			if re != nil {
				resolvedWorker = wn
			}
		} else if !peerThreadFallback {
			if sm.URL == "" && normalizeThreadID(thread) == mainThread {
				re = sp.autoExternalSourceQuoteLocked(now, tp)
			}
			if re == nil {
				if wn := sp.singleTurnWorkerLocked(thread, tp); wn != "" {
					re, _ = sp.workerProvenanceQuoteLocked(wn, tp, false)
					if re != nil {
						resolvedWorker = wn
					}
				}
			}
		}
	}
	originChain := sp.replyOriginChainLocked(re, effReID, now)
	if strings.TrimSpace(reID) != "" && effReID != "" && tp != "" {
		if targetTopic := sp.explicitReplyTargetTopicLocked(re, effReID, originChain, now); targetTopic != "" && !topicsConflict(targetTopic, tp) {
			tp = targetTopic
		}
	}
	reFromFeishu := false
	for _, oid := range originChain {
		if ref := sp.findEntryLocked(oid); ref != nil && ref.Channel == feishuKind {
			reFromFeishu = true
			break
		}
	}
	if !reFromFeishu {
		if tid := strings.TrimPrefix(strings.TrimSpace(effReID), "#"); tid != "" {
			if trig := sp.findTriggerLocked(tid); trig != nil && (trig.Source == "webhook:"+feishuKind || (trig.Source == "chat" && trig.From == feishuKind)) {
				reFromFeishu = true
			}
		}
	}
	var turnOrigin string
	if re == nil && strings.TrimSpace(reID) == "" && !peerThreadFallback {
		turnOrigin = sp.replyTurnOriginLocked(thread, tp)
	}
	peerRef, suppressMention := sp.peerReplyMetaLocked(effReID, re)
	if peerRef == "" && peerThreadFallback {
		peerRef = rawThread
	}
	var replyChannel string
	if !peerThreadFallback && peerRef == "" {
		replyChannel = sp.resolveReplyIMChannelLocked(thread, reID, effReID, firstNonEmpty(strings.TrimSpace(worker), resolvedWorker), turnOrigin, re, now)
	}
	if replyChannel != "" && replyChannel != feishuKind {
		reFromFeishu = false
	} else if replyChannel == "" && reFromFeishu {
		replyChannel = feishuKind
	}
	externalOrigin := sp.isExternalReplyOriginLocked(thread, turnOrigin, re, effReID, originChain, sm, reFromFeishu || replyChannel != "", now)
	if sm.Label == "" {
		if circleLabel := sp.peerBroadcastSourceLabelLocked(effReID, re); circleLabel != "" {
			sm.Label = circleLabel
		}
	}
	e := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: thread, Topic: tp, Text: text, At: now,
		Ref: peerRef, Re: re, Options: opts, Files: fs, Check: check, Suggest: sg, ApprovalAction: scope.label,
		feishuOriginChain: originChain,
		replyChannel:      replyChannel,
	}
	if len(opts) > 0 && scope.action != "" {
		if err := sp.issueApprovalTokenLocked(e, scope, now); err != nil {
			sp.mu.Unlock()
			return nil, nil, "", "", err
		}
	}
	sp.publishEntryLocked(e, externalOrigin)
	if re == nil && reID == "" && thread == mainThread {
		e.TurnOrigin = turnOrigin
	}
	sp.routerErr = nil
	sp.routerRetries = 0
	sp.routerSilentAck = nil
	if re != nil && strings.TrimSpace(re.Entry) != "" {
		reIDClean := strings.TrimSpace(re.Entry)
		sp.clearSilentAckLocked(sp.findEntryLocked(reIDClean))
		sp.clearMissedEntryLocked(reIDClean)
	}
	var explicitReTrig *Trigger
	if reTrigID := strings.TrimPrefix(strings.TrimSpace(effReID), "#"); reTrigID != "" {
		explicitReTrig = sp.findTriggerLocked(reTrigID)
		if explicitReTrig != nil {
			sp.markRouterTriggersHandledLocked([]string{explicitReTrig.ID}, now)
		}
	}
	if len(sp.routerTurnTriggers) > 0 {
		answeredNow, _ := sp.classifyChatTriggersLocked(sp.routerTurnTriggers, sp.routerAskedAt, sp.routerTurnDeliverAfter)
		if len(answeredNow) > 0 {
			answeredIDs := make([]string, 0, len(answeredNow))
			for _, t := range answeredNow {
				if t != nil && t.ID != "" && !sp.isTriggerPendingRouterAckLocked(t.ID) {
					answeredIDs = append(answeredIDs, t.ID)
				}
			}
			if len(answeredIDs) > 0 {
				sp.clearMissedForTriggersLocked(answeredIDs)
				if explicitReTrig == nil || explicitReTrig.Source == "chat" {
					sp.markRouterTriggersHandledLocked(answeredIDs, now)
				}
			}
		}
	}
	sp.cancelRouterRetryLocked()
	sp.clearBlockedTriggersLocked()
	sp.attributeTimerReplyLocked(reID, effReID, e.ID, text, sp.now())
	sp.attributeDreamSkillsReplyLocked(reID, effReID, e, sp.now())
	e.SourceLabel = sm.Label
	e.SourceURL = sm.URL
	e.SourceHandoff = sm.Handoff
	if copyOpen && !noCopyOpen {
		e.CopyOpen = true
	}
	if noCopyOpen {
		e.NoCopyOpen = true
	}
	if peerRef == "" {
		e.Grounding = sp.resolveReplyGroundingLocked(e, thread, effReID, worker, resolvedWorker, tp, scan)
	}
	var backbindID string
	if re != nil && re.Entry != "" {
		if ref := sp.findEntryLocked(re.Entry); ref != nil && (ref.Role == "user" || ref.Role == "collie") {
			backbindID = ref.ID
		}
	}
	if backbindID == "" {
		for _, oid := range originChain {
			if ref := sp.findEntryLocked(oid); ref != nil && (ref.Role == "user" || ref.Role == "collie") {
				backbindID = ref.ID
				break
			}
		}
	}
	if backbindID == "" && strings.TrimSpace(reID) == "" {
		switch {
		case re == nil:
			backbindID = turnOrigin
		default:
			backbindID = sp.replyTurnOriginLocked(thread, tp)
		}
	}
	if tp != "" && backbindID != "" {
		sp.bindEntryTopicLocked(backbindID, tp)
	}
	effectiveTopic := tp
	if effectiveTopic == "" {
		effectiveTopic = sp.effectiveEntryTopicDisplayLocked(e)
	}
	if effectiveTopic == "" {
		if tid := strings.TrimPrefix(strings.TrimSpace(effReID), "#"); tid != "" {
			if trig := sp.findTriggerLocked(tid); trig != nil {
				if ttp := cleanTopic(trig.Topic); ttp != "" {
					effectiveTopic = ttp
					if trig.Source == "timer" && cleanTopic(e.Topic) == "" {
						e.Topic = ttp
					}
				}
			}
		}
	}
	if effectiveTopic == "" && strings.TrimSpace(reID) == "" && strings.TrimSpace(effReID) == "" {
		if trig := sp.uniquePureTimerTurnTriggerLocked(); trig != nil && trig.Source == "timer" {
			if ttp := cleanTopic(trig.Topic); ttp != "" {
				effectiveTopic = ttp
				if cleanTopic(e.Topic) == "" {
					e.Topic = ttp
				}
			}
		}
	}
	if backbindID == "" && strings.TrimSpace(reID) == "" && effectiveTopic != "" && re != nil {
		backbindID = sp.replyTurnOriginLocked(thread, effectiveTopic)
	}
	if sumClean := cleanTopicSummary(summary); sumClean != "" {
		metaKey := cleanTopicMetaKey(effectiveTopic)
		if metaKey == "" && normalizeThreadID(thread) == mainThread {
			startID := backbindID
			if startID == "" {
				startID = e.ID
			}
			var rootID string
			if startID != "" {
				if startEntry := sp.findEntryLocked(startID); startEntry != nil {
					rootID = resolveTodayEntryRoot(startEntry, sp.findEntryLocked)
				}
				if rootID == "" {
					rootID = startID
				}
			}
			metaKey = cleanTopicMetaKey(rootID)
		}
		if metaKey != "" {
			if sp.st.TopicMeta == nil {
				sp.st.TopicMeta = map[string]TopicMeta{}
			}
			cur := sp.st.TopicMeta[metaKey]
			cur.Summary = sumClean
			cur.UpdatedAt = now.UTC()
			sp.st.TopicMeta[metaKey] = cur
			sp.st.TopicMeta = normalizeTopicMeta(sp.st.TopicMeta)
			sp.changedLocked()
		}
	}
	backfilledWorkerTopic := false
	if peerRef == "" && normalizeThreadID(thread) == mainThread && (effectiveTopic != "" || backbindID != "") {
		reWorker := ""
		if re != nil && strings.TrimSpace(re.Worker) != "" {
			reWorker = strings.TrimSpace(re.Worker)
		} else if explicitReTrig != nil && explicitReTrig.Source == "worker" {
			if w := sp.workerForTriggerLocked(explicitReTrig); w != nil {
				reWorker = w.Name
			}
		} else if resolvedWorker != "" {
			reWorker = resolvedWorker
		}
		backfilledWorkerTopic = sp.backfillMentionedBareWorkersLocked(thread, text, effectiveTopic, backbindID, reWorker, sp.now())
	}
	effectiveWorkerLabel := sp.effectiveEntryWorkerLabelLocked(e)
	if effectiveWorkerLabel == "" && resolvedWorker != "" {
		effectiveWorkerLabel = sp.readableWorkerLabelLocked(resolvedWorker)
	}
	if effectiveWorkerLabel == "" {
		if tid := strings.TrimPrefix(strings.TrimSpace(effReID), "#"); tid != "" {
			if trig := sp.findTriggerLocked(tid); trig != nil && trig.Source == "worker" {
				if w := sp.workerForTriggerLocked(trig); w != nil {
					effectiveWorkerLabel = sp.readableWorkerLabelLocked(w.Name)
				}
			}
		}
	}
	if len(sp.notifyBuf) > 0 && sp.notifyBuf[len(sp.notifyBuf)-1].entryID == e.ID {
		if effectiveTopic != "" {
			sp.notifyBuf[len(sp.notifyBuf)-1].topic = effectiveTopic
		}
		if effectiveWorkerLabel != "" {
			sp.notifyBuf[len(sp.notifyBuf)-1].workerLabel = effectiveWorkerLabel
		}
	}
	if suppressMention {
		e.suppressFeishuMention = true
		if len(sp.notifyBuf) > 0 && sp.notifyBuf[len(sp.notifyBuf)-1].entryID == e.ID {
			sp.notifyBuf[len(sp.notifyBuf)-1].suppressMention = true
		}
	}
	instantFeishu := (e.replyChannel == "" || e.replyChannel == feishuKind) && sp.feishu != nil && sp.feishu.ShouldInstantSync(e, reFromFeishu)
	instantOther := sp.integrations != nil && sp.integrations.ShouldInstantSyncEntry(e)
	instant := sp.integrations != nil && (instantFeishu || instantOther)
	queuedInstant := instant && sp.reserveInstantNoticeLocked(e.ID)
	// Explicit supersession declared via `collie reply --supersedes` runs first
	// so automatic hooks do not double-process or double-sync the same cards.
	explicitSupersededIDs := sp.supersedeExplicitOnWriteLocked(e, supersedes, now)
	// #t17087: a new option card that duplicates an open card in the same
	// thread auto-supersedes the older one(s) before the snapshot is served.
	supersededIDs := sp.supersedeDuplicatesOnWriteLocked(e)
	var topicSupersededIDs []string
	if len(opts) > 0 {
		// Same-topic option iteration: when Collie posts a newer --opt card in
		// a named topic after human progression (regular follow-up or a <=5m
		// burst-inverted user turn), upgrade older open/receded --opt cards in
		// that same topic to "superseded" pointing to this new card.
		topicSupersededIDs = sp.supersedeTopicProgressedOptionsLocked(e, now)
	}
	var timerID string
	if remindSpec != "" {
		tm := &Timer{
			ID:      sp.st.nextID("m"),
			Spec:    remindSpec,
			Thread:  thread,
			Topic:   effectiveTopic,
			Text:    pendingEntrySummary(e, opts),
			For:     e.ID,
			NextRun: remindNext,
			Enabled: true,
			Owner:   "collie",
		}
		sp.st.Timers = append(sp.st.Timers, tm)
		timerID = tm.ID
		sp.changedLocked()
	}
	seenURL := sp.seenURL
	eCopy := *e
	eCopy.Suggest = ""
	if cleanTopic(eCopy.Topic) == "" && effectiveTopic != "" {
		eCopy.Topic = effectiveTopic
	}
	if strings.TrimSpace(eCopy.feishuWorkerLabel) == "" && effectiveWorkerLabel != "" {
		eCopy.feishuWorkerLabel = effectiveWorkerLabel
	}
	wroteMessages := tp != "" || cleanTopic(e.Topic) != "" || backfilledWorkerTopic || e.Check || timerID != "" || len(explicitSupersededIDs) > 0
	dir := sp.dir
	sp.mu.Unlock()
	if wroteMessages && dir != "" {
		sp.writeMessages()
	}
	if instant {
		link := sp.resolveJumpLink(seenURL, "")
		go sp.sendInstantReply(&eCopy, link, queuedInstant)
	}
	if (scope.label != "" || timerID != "" || len(explicitSupersededIDs) > 0 || len(supersededIDs) > 0 || len(topicSupersededIDs) > 0) && sp.db != nil {
		// Save scoped cards, linked reminders, and supersession receipts promptly.
		sp.flush()
	}
	if sp.integrations != nil {
		if len(explicitSupersededIDs) > 0 {
			summary := "已被新的回复顶替"
			for _, id := range explicitSupersededIDs {
				id := id
				go sp.integrations.SyncResolved(context.Background(), id, summary, "")
			}
		}
		if len(supersededIDs) > 0 {
			summary := "相同选项组已被更新的重复提问自动顶替"
			for _, id := range supersededIDs {
				id := id
				go sp.integrations.SyncResolved(context.Background(), id, summary, "")
			}
		}
		if len(topicSupersededIDs) > 0 {
			summary := "已被同话题更新的选项提问自动顶替"
			for _, id := range topicSupersededIDs {
				id := id
				go sp.integrations.SyncResolved(context.Background(), id, summary, "")
			}
		}
	}
	var warnParts []string
	if reWarn != "" {
		warnParts = append(warnParts, reWarn)
	} else if workerWarn != "" {
		warnParts = append(warnParts, workerWarn)
	} else if strings.TrimSpace(reID) != "" && re == nil {
		warnParts = append(warnParts, "--re "+reID+" is not an event or message I know; the reply went out without it")
	}
	if suggestWarn != "" {
		warnParts = append(warnParts, suggestWarn)
	}
	warn := strings.Join(warnParts, "; ")
	return e, explicitSupersededIDs, timerID, warn, nil
}

// notifyEventImmediate records an actionable system event on thread and,
// whenever Feishu WS fallback delivery is configured, mirrors it immediately
// via OutboundIntegration (bypassing the 20s batch delay and 75s browser-seen
// silence so high-priority events like incoming pal requests still trigger a
// mobile push with <at>). The notice stays in notifyBuf so batch delivery can
// handle the remaining channels and send to Feishu if mirroring fails.
func (sp *Super) notifyEventImmediate(thread, text, ref, tone, fallbackBaseURL string) *Entry {
	if sp == nil {
		return nil
	}
	if thread == "" {
		thread = mainThread
	}
	sp.mu.Lock()
	e := sp.addEntryLocked("event", thread, text, ref, tone)
	instantFeishu := sp.feishu != nil && sp.feishu.CanSendFallback()
	instantOther := sp.integrations != nil && sp.integrations.ShouldInstantEvent("")
	instant := sp.integrations != nil && (instantFeishu || instantOther)
	queuedInstant := instant && sp.reserveInstantNoticeLocked(e.ID)
	seenURL := sp.seenURL
	eCopy := *e
	eCopy.instantBroadcast = instantOther
	if cleanTopic(eCopy.Topic) == "" {
		eCopy.Topic = sp.effectiveEntryTopicDisplayLocked(e)
	}
	if strings.TrimSpace(eCopy.feishuWorkerLabel) == "" {
		eCopy.feishuWorkerLabel = sp.effectiveEntryWorkerLabelLocked(e)
	}
	sp.mu.Unlock()
	if instant {
		link := sp.resolveJumpLink(seenURL, fallbackBaseURL)
		go sp.sendInstantReply(&eCopy, link, queuedInstant)
	}
	return e
}

func (sp *Super) latestEntryIDByRefLocked(ref string) string {
	if ref == "" {
		return ""
	}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if sp.st.Entries[i].Ref == ref {
			return sp.st.Entries[i].ID
		}
	}
	return ""
}

func (sp *Super) threadLocked(id string) *Thread {
	th := sp.st.Threads[id]
	if th == nil {
		th = &Thread{ID: id, Subscribers: []string{}, Triggers: []string{}}
		sp.st.Threads[id] = th
	}
	return th
}

// Ingest puts one trigger in the inbox after the fast-path policy check.
// It returns the trigger (nil when it was a duplicate).
func (sp *Super) Ingest(source, thread, from, text, key, target, ref string, meta ...map[string]string) *Trigger {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.ingestLocked(source, thread, from, text, key, target, ref, meta...)
}

// IngestIntegration puts an active-integration trigger in the inbox with an
// explicit action override (e.g. "respond") so user-enabled integrations are
// not downgraded by default webhook policies.
func (sp *Super) IngestIntegration(source, thread, from, text, key, target, ref, action string, meta ...map[string]string) *Trigger {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t := sp.ingestLocked(source, thread, from, text, key, target, ref, meta...)
	if t == nil {
		return nil
	}
	if action != "" {
		t.Action = action
		if action == "ignore" {
			t.Status = "ignored"
		} else {
			t.Status = "queued"
		}
		sp.changedLocked()
	}
	return t
}

// IngestNotify records a notify-only integration event in the inbox without
// waking Router (status="done") and posts a concise summary to the user stream
// and configured notification channels.
func (sp *Super) IngestNotify(source, thread, from, text, key, ref, summary, tone string, meta ...map[string]string) *Trigger {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.ingestNotifyLocked(source, thread, from, text, key, ref, summary, tone, meta...)
}

func (sp *Super) ingestNotifyLocked(source, thread, from, text, key, ref, summary, tone string, meta ...map[string]string) *Trigger {
	if key != "" {
		for i := len(sp.st.Triggers) - 1; i >= 0 && i > len(sp.st.Triggers)-400; i-- {
			if sp.st.Triggers[i].Key == key {
				return nil
			}
		}
	}
	if thread == "" {
		thread = mainThread
	}
	t := &Trigger{
		ID: sp.st.nextID("t"), Source: source, Thread: thread, From: from, Text: text,
		At: time.Now(), Action: "notify", Status: "done", Key: key, Ref: ref,
	}
	if len(meta) > 0 {
		t.Meta = maps.Clone(meta[0])
	}
	sp.st.Triggers = append(sp.st.Triggers, t)
	th := sp.threadLocked(thread)
	th.LastAt = t.At
	th.Triggers = append(th.Triggers, t.ID)

	sum := strings.TrimSpace(summary)
	if sum == "" {
		sum = clip(oneLine(text), 220)
	}
	if tone == "" {
		tone = "info"
	}
	e := sp.addEntryLocked("event", mainThread, sum, ref, tone)
	t.Entry = e.ID
	if tone == "info" {
		// addEntryLocked only auto-queues error/blocked events; notify-only
		// summaries should still reach Feishu/webhook outbox when away.
		sp.queueNotifyLocked("event", sum, tone, nil, false)
		if n := len(sp.notifyBuf); n > 0 {
			sp.notifyBuf[n-1].entryID = e.ID
			sp.notifyBuf[n-1].topic = sp.effectiveEntryTopicDisplayLocked(e)
			sp.notifyBuf[n-1].workerLabel = sp.effectiveEntryWorkerLabelLocked(e)
		}
	}
	sp.changedLocked()
	return t
}

func (sp *Super) peerReplyMetaLocked(reID string, re *Quote) (peerRef string, suppressMention bool) {
	if tid := strings.TrimPrefix(strings.TrimSpace(reID), "#"); tid != "" {
		if trig := sp.findTriggerLocked(tid); trig != nil && strings.HasPrefix(trig.Source, "peer:") {
			if strings.HasPrefix(trig.Thread, "peer:") {
				peerRef = trig.Thread
			}
			if peerTriggerKind(trig) == "fyi" {
				suppressMention = true
			}
			return peerRef, suppressMention
		}
	}
	if re != nil && re.Entry != "" {
		if refEntry := sp.findEntryLocked(re.Entry); refEntry != nil && strings.HasPrefix(refEntry.Ref, "peer:") {
			peerRef = refEntry.Ref
			for i := len(sp.st.Triggers) - 1; i >= 0; i-- {
				trig := sp.st.Triggers[i]
				if trig.Entry == refEntry.ID && strings.HasPrefix(trig.Source, "peer:") {
					if peerTriggerKind(trig) == "fyi" {
						suppressMention = true
					}
					return peerRef, suppressMention
				}
			}
			if rdb := sp.readDB(); rdb != nil {
				peerID, _, _ := strings.Cut(strings.TrimPrefix(peerRef, "peer:"), ":")
				var kind string
				if rdb.QueryRow("SELECT kind FROM peer_messages WHERE peer_id=? AND entry_id=? AND direction='in'", peerID, refEntry.ID).Scan(&kind) == nil {
					return peerRef, kind == "fyi"
				}
			}
			if refEntry.Role == "event" {
				header, _, _ := strings.Cut(refEntry.Text, "：")
				if strings.HasSuffix(header, "发来知会") || strings.Contains(header, "发来知会（#") {
					suppressMention = true
				}
			}
		}
	}
	return peerRef, suppressMention
}

func (sp *Super) peerBroadcastSourceLabelLocked(reID string, re *Quote) string {
	formatLabel := func(name string) string {
		name = strings.TrimSpace(name)
		if name == "" {
			return ""
		}
		return cleanSourceLabel("狗友圈 · " + name)
	}
	if tid := strings.TrimPrefix(strings.TrimSpace(reID), "#"); tid != "" {
		if trig := sp.findTriggerLocked(tid); trig != nil && strings.HasPrefix(trig.Source, "peer:") {
			if lbl := formatLabel(trig.Meta[triggerMetaCircleName]); lbl != "" {
				return lbl
			}
		}
	}
	if re != nil && re.Entry != "" {
		for i := len(sp.st.Triggers) - 1; i >= 0; i-- {
			trig := sp.st.Triggers[i]
			if trig != nil && trig.Entry == re.Entry && strings.HasPrefix(trig.Source, "peer:") {
				if lbl := formatLabel(trig.Meta[triggerMetaCircleName]); lbl != "" {
					return lbl
				}
			}
		}
	}
	return ""
}

// activeTurnBroadcasts inspects triggers bound to the active router turn
// (both routerTurnTriggers and any armed instructionsGuardSnapshot) and
// returns the unique inbound broadcast IDs, their sender peer IDs, and whether
// the active turn is purely external/untrusted.
func (sp *Super) activeTurnBroadcasts() (bcIDs []string, senderPeerIDs map[string]bool, pureExternal bool) {
	if sp == nil {
		return nil, nil, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	seenTrig := map[string]bool{}
	seenBC := map[string]bool{}
	senderPeerIDs = map[string]bool{}
	var trigList []*Trigger
	collect := func(tid string) {
		tid = strings.TrimSpace(tid)
		if tid == "" || seenTrig[tid] {
			return
		}
		seenTrig[tid] = true
		t := sp.findTriggerLocked(tid)
		if t == nil {
			return
		}
		trigList = append(trigList, t)
		if bcID := strings.TrimSpace(t.Meta[triggerMetaBroadcastID]); bcID != "" {
			if !seenBC[bcID] {
				seenBC[bcID] = true
				bcIDs = append(bcIDs, bcID)
			}
			if strings.HasPrefix(t.Source, "peer:") {
				if pid := strings.TrimSpace(strings.TrimPrefix(t.Source, "peer:")); pid != "" {
					senderPeerIDs[pid] = true
				}
			}
		}
	}
	for _, tid := range sp.routerTurnTriggers {
		collect(tid)
	}
	if sp.routerInstructionsGuard != nil {
		for _, tid := range sp.routerInstructionsGuard.TriggerIDs {
			collect(tid)
		}
	}
	pureExternal = sp.routerInstructionsGuard != nil || (len(trigList) > 0 && isPureExternalUntrustedBatch(trigList))
	return bcIDs, senderPeerIDs, pureExternal
}

// isExternalUntrustedTurnActive reports whether the router is currently
// processing an untrusted external turn (such as an inbound peer/broadcast
// message or webhook), so unattended auto-broadcasts fail closed.
func (sp *Super) isExternalUntrustedTurnActive() bool {
	if sp == nil {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.routerInstructionsGuard != nil {
		return true
	}
	for _, tid := range sp.routerTurnTriggers {
		if t := sp.findTriggerLocked(tid); t != nil && isExternalUntrustedTrigger(t) {
			return true
		}
	}
	return false
}

func (sp *Super) isPeerFYIEntry(entryID string) bool {
	if sp == nil || strings.TrimSpace(entryID) == "" {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	_, suppress := sp.peerReplyMetaLocked("", &Quote{Entry: entryID})
	return suppress
}

func (sp *Super) ingestLocked(source, thread, from, text, key, target, ref string, meta ...map[string]string) *Trigger {
	if key != "" {
		for i := len(sp.st.Triggers) - 1; i >= 0 && i > len(sp.st.Triggers)-400; i-- {
			if sp.st.Triggers[i].Key == key {
				return nil
			}
		}
	}
	if thread == "" {
		thread = mainThread
	}
	t := sp.newTriggerLocked(source, thread, from, text, key, target, ref)
	if len(meta) > 0 {
		t.Meta = maps.Clone(meta[0])
	}
	t.ID = sp.st.nextID("t")
	sp.st.Triggers = append(sp.st.Triggers, t)
	th := sp.threadLocked(thread)
	th.LastAt = t.At
	th.Triggers = append(th.Triggers, t.ID)
	sp.wakeForTriggerLocked(t)
	sp.changedLocked()
	return t
}

func (sp *Super) wakeForTriggerLocked(t *Trigger) {
	if t.Status == "queued" && (len(t.Targets) == 0 || slices.Contains(t.Targets, routerName)) && t.Source != "chat" {
		sp.scheduleRouterDebounceWakeLocked(routerDebounceBackground, t.At)
	}
}

func (sp *Super) newTriggerLocked(source, thread, from, text, key, target, ref string) *Trigger {
	action := triggerActionForSource(source)
	topic := ""
	if target == "" {
		topic = sp.workerEventTopicLocked(source, from, ref)
	}
	entry := ""
	if source == "chat" {
		entry = ref
	}
	t := &Trigger{
		Source: source, Thread: thread, From: from, Topic: topic, Text: strings.ToValidUTF8(text, "\ufffd"),
		At: sp.now(), Action: action, Status: "queued", Key: key, Ref: ref, Entry: entry,
	}
	if action == "ignore" {
		t.Status = "ignored"
	} else if target != "" {
		t.Targets = []string{target}
	}
	return t
}

// ingestWorkerEventLocked queues a worker trigger and records the hidden
// timeline row it stands for, linking t.Entry back to that row. Without this
// link, --re dereferencing cannot tell that a trigger represents an invisible
// chatter/error/exit row once the worker also has a visible spawn row.
func (sp *Super) ingestWorkerEventLocked(w *Worker, kind, text, summary, entryText, tone string) *Trigger {
	t := sp.ingestWorkerTriggerLocked(w, kind, text, summary)
	t.Entry = sp.addEntryLocked("event", w.Thread, entryText, w.Name, tone).ID
	return t
}

func (sp *Super) ingestWorkerTriggerLocked(w *Worker, kind, text, summary string) *Trigger {
	return sp.ingestLocked("worker", w.Thread, w.Name, text, "", "", w.Name, workerTriggerMeta(w, kind, summary))
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (sp *Super) findEntryInMemLocked(eid string) *Entry {
	if eid == "" || sp == nil || sp.st == nil {
		return nil
	}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if e := sp.st.Entries[i]; e != nil && e.ID == eid {
			return e
		}
	}
	if sp.humanWrite != nil {
		if e := sp.humanWrite.entries[eid]; e != nil {
			return e
		}
		if e := sp.entryCache[eid]; e != nil {
			return e
		}
	}
	return nil
}

func loadTriggerFromDB(db *sql.DB, tid string) *Trigger {
	if db == nil || tid == "" {
		return nil
	}
	var raw string
	var t Trigger
	if db.QueryRow(`SELECT data FROM triggers WHERE id = ?`, tid).Scan(&raw) == nil &&
		json.Unmarshal([]byte(raw), &t) == nil {
		return &t
	}
	return nil
}

func cloneTrigger(t *Trigger) *Trigger {
	if t == nil {
		return nil
	}
	tc := *t
	tc.Targets = slices.Clone(t.Targets)
	tc.Meta = maps.Clone(t.Meta)
	return &tc
}

func (sp *Super) findEntryLocked(eid string) *Entry {
	if eid == "" {
		return nil
	}
	if e := sp.findEntryInMemLocked(eid); e != nil {
		return e
	}
	if rdb := sp.readDB(); rdb != nil {
		var raw string
		var e Entry
		if rdb.QueryRow(`SELECT data FROM entries WHERE id = ?`, eid).Scan(&raw) == nil &&
			json.Unmarshal([]byte(raw), &e) == nil {
			sp.applyPendingSilentAckLocked(&e)
			return &e
		}
	}
	return nil
}

func (sp *Super) findTriggerLocked(tid string) *Trigger {
	if tid == "" {
		return nil
	}
	if t := sp.st.trigger(tid); t != nil {
		return t
	}
	return loadTriggerFromDB(sp.readDB(), tid)
}

func (sp *Super) cliBin() string {
	if sp != nil && strings.TrimSpace(sp.bin) != "" {
		return sp.bin
	}
	return "collie"
}

func (sp *Super) isLocalMachine(machine string) bool {
	m := strings.TrimSpace(machine)
	if m == "" || m == "hub" {
		return true
	}
	if sp != nil && sp.s != nil && sp.s.herdr != nil {
		if mc, err := sp.s.herdr.machine(m); err == nil {
			return mc.Local
		}
	}
	return false
}

func (sp *Super) binForTarget(target string) string {
	if sp == nil || target == "" || target == routerName {
		return sp.cliBin()
	}
	sp.mu.Lock()
	var machine string
	if sp.st != nil {
		if w := sp.st.Workers[target]; w != nil {
			machine = w.Machine
		}
	}
	sp.mu.Unlock()
	if machine != "" && sp.s != nil && sp.s.herdr != nil {
		if m, err := sp.s.herdr.machine(machine); err == nil && !m.Local {
			return orStr(strings.TrimSpace(m.Bin), "collie")
		}
	}
	return sp.cliBin()
}

// stableBin returns a path to this binary that agents can keep calling. A
// `go run` build lives in a temp dir that vanishes on restart, so in that case
// copy the executable to ~/.collie/bin/collie and hand out that path instead.
func stableBin(exe, dir string) string {
	if !strings.Contains(exe, "go-build") {
		return exe
	}
	dst := filepath.Join(dir, "bin", "collie")
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return exe
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		return exe
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, b, 0o755); err != nil {
		return exe
	}
	if err := os.Rename(tmp, dst); err != nil {
		return exe
	}
	return dst
}

func (sp *Super) settings() Settings {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.st.Settings
}

// ---------------------------------------------------------------- narrow cross-file accessors

func (sp *Super) dataDir() string {
	if sp == nil {
		return ""
	}
	return sp.dir
}

func (sp *Super) executableBin() string {
	if sp == nil {
		return ""
	}
	return sp.bin
}

func (sp *Super) readDB() *sql.DB {
	if sp == nil {
		return nil
	}
	if sp.roDB != nil {
		return sp.roDB
	}
	return sp.db
}

func (sp *Super) closeReadDB() {
	if sp != nil && sp.roDB != nil {
		_ = sp.roDB.Close()
	}
}

func (sp *Super) hasDB() bool {
	return sp != nil && sp.db != nil
}

func (sp *Super) loadKV(key string) (string, bool) {
	rdb := sp.readDB()
	if rdb == nil || key == "" {
		return "", false
	}
	var raw string
	if err := rdb.QueryRow(`SELECT v FROM kv WHERE k = ?`, key).Scan(&raw); err != nil {
		return "", false
	}
	return raw, true
}

func (sp *Super) saveKV(key, val string) error {
	if sp == nil || sp.db == nil {
		return fmt.Errorf("kv store unavailable")
	}
	_, err := sp.db.Exec(
		`INSERT INTO kv(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`,
		key, val,
	)
	return err
}

func (sp *Super) peerManager() *PeerManager {
	if sp == nil {
		return nil
	}
	return sp.peers
}

func (sp *Super) localPlugins() *LocalPluginManager {
	if sp == nil {
		return nil
	}
	return sp.plugins
}

func (sp *Super) secretStore() *SecretStore {
	if sp == nil {
		return nil
	}
	return sp.secrets
}

func (sp *Super) redactSecret(s string) string {
	if sp == nil || sp.secrets == nil {
		return s
	}
	return sp.secrets.Redact(s)
}

func (sp *Super) memoryGeneration() uint64 {
	if sp == nil {
		return 0
	}
	return sp.memGen.Load()
}

func (sp *Super) markChanged() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	sp.changedLocked()
	sp.mu.Unlock()
}

func (sp *Super) workerMatchesGenerationLocked(name string, old *Worker, createdAt time.Time) (*Worker, bool) {
	if sp == nil || sp.st == nil || name == "" || old == nil {
		return nil, false
	}
	cur := sp.st.Workers[name]
	if cur == nil || cur != old || !cur.CreatedAt.Equal(createdAt) {
		return nil, false
	}
	return cur, true
}

func (sp *Super) feishuOwnerDisplayName() (string, bool) {
	if sp == nil || sp.feishu == nil {
		return "", false
	}
	return sp.feishu.ownerDisplayName(), true
}

func (sp *Super) effectiveRouterKind() string {
	if sp == nil {
		return ""
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.effectiveRouterSettingsLocked().RouterKind
}

func (sp *Super) defaultWebPlugin() string {
	if sp == nil {
		return ""
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(sp.st.Settings.DefaultWebPlugin))
}

func (sp *Super) pluginSafeAutoUpdateEnabled() bool {
	if sp == nil {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return false
	}
	return sp.st.Settings.pluginSafeAutoUpdateEnabled()
}

func (sp *Super) hasActiveWorkers() bool {
	if sp == nil {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return false
	}
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped {
			continue
		}
		switch w.Status {
		case "working", "blocked", "starting":
			return true
		}
	}
	return false
}

func (sp *Super) engineOverride(canonKind string) (EngineLaunchOverride, bool) {
	if sp == nil {
		return EngineLaunchOverride{}, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return EngineLaunchOverride{}, false
	}
	raw, exists := sp.st.Settings.EngineOverrides[canonKind]
	if !exists || strings.TrimSpace(raw.Command) == "" {
		return EngineLaunchOverride{}, false
	}
	return EngineLaunchOverride{
		Command:           raw.Command,
		Args:              slices.Clone(raw.Args),
		Env:               cloneStringMap(raw.Env),
		DetectAs:          raw.DetectAs,
		QuotaKind:         raw.QuotaKind,
		ContextWindow:     raw.ContextWindow,
		AutoCompactWindow: raw.AutoCompactWindow,
		CacheTTL:          raw.CacheTTL,
	}, true
}

func (sp *Super) activeThreadSubscribers(thread string) []string {
	if sp == nil || thread == "" {
		return nil
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return nil
	}
	th := sp.st.Threads[thread]
	if th == nil || len(th.Subscribers) == 0 {
		return nil
	}
	var active []string
	for _, sub := range th.Subscribers {
		if w := sp.st.Workers[sub]; w != nil && !w.Ended {
			active = append(active, sub)
		}
	}
	return active
}

func (sp *Super) notebookSnapshot(ctx context.Context, now time.Time, extraEntryIDs, extraTriggerIDs []string, mentionedWorkerNames map[string]struct{}) (entries []*Entry, pending []PendingItem, workers []*Worker, timers []*Timer, pinnedTopics []string, memDir string, history messageHistory) {
	if sp == nil {
		return nil, nil, nil, nil, []string{}, "", messageHistory{
			entry:   func(string) *Entry { return nil },
			trigger: func(string) *Trigger { return nil },
			topic:   func(*Entry) string { return "" },
		}
	}
	sp.mu.Lock()
	if sp.st == nil {
		sp.mu.Unlock()
		return nil, nil, nil, nil, []string{}, sp.memDir(), messageHistory{
			entry:   func(string) *Entry { return nil },
			trigger: func(string) *Trigger { return nil },
			topic:   func(*Entry) string { return "" },
		}
	}
	st, cached := sp.snapshotMessagesLocked()
	workers = make([]*Worker, 0, 32)
	for _, wk := range sp.st.Workers {
		if wk == nil {
			continue
		}
		if isNotebookInactiveWorker(wk) && mentionedWorkerNames != nil {
			if _, ok := mentionedWorkerNames[wk.Name]; !ok {
				continue
			}
		}
		workers = append(workers, cloneWorker(wk))
	}
	for _, timer := range sp.st.Timers {
		if timer == nil || !timer.Enabled || timer.NextRun.IsZero() || strings.TrimSpace(timer.For) != "" {
			continue
		}
		timers = append(timers, &Timer{
			ID:      timer.ID,
			Spec:    timer.Spec,
			Text:    timer.Text,
			For:     timer.For,
			NextRun: timer.NextRun,
			Target:  timer.Target,
			Topic:   timer.Topic,
			Owner:   timer.Owner,
			Enabled: true,
		})
	}
	pinnedTopics = sp.pinnedTopicsLocked()
	sp.mu.Unlock()

	h := indexHistory(st, cached)
	if len(extraTriggerIDs) > 0 {
		_ = h.loadTriggers(ctx, sp.readDB(), extraTriggerIDs)
	}
	roots := pendingHistoryRoots(st)
	if len(extraEntryIDs) > 0 {
		roots = append(roots, extraEntryIDs...)
	}
	for _, tid := range extraTriggerIDs {
		if tr := h.triggers[tid]; tr != nil && strings.TrimSpace(tr.Entry) != "" {
			roots = append(roots, strings.TrimSpace(tr.Entry))
		}
	}
	for _, wk := range workers {
		if wk != nil && cleanTopic(wk.Topic) == "" && strings.TrimSpace(wk.OriginEntry) != "" {
			roots = append(roots, strings.TrimSpace(wk.OriginEntry))
		}
	}
	_ = h.loadEntryLinks(ctx, sp.readDB(), st, roots)
	hr := h.reader(st.Workers)
	pending, _ = pendingForThread(st, mainThread, now, pendingMaxAge, hr.entry)
	return st.Entries, pending, workers, sortedTimers(timers), pinnedTopics, sp.memDir(), hr
}
