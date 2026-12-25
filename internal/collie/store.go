package collie

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Durable state for the super-agent: the trigger inbox, threads, workers,
// the human-facing conversation, timers, and settings.
// It lives in one JSON file so the router/worker sessions (compute) can be
// restarted at any time without losing what the system knows (state).

type Trigger struct {
	ID            string    `json:"id"`
	Source        string    `json:"source"` // chat | timer | worker | webhook:<name> | system
	Thread        string    `json:"thread"`
	From          string    `json:"from,omitempty"`
	SourceLabel   string    `json:"source_label,omitempty"`   // optional external origin label (e.g. "Bridge · #ops")
	SourceContext string    `json:"source_context,omitempty"` // optional hidden external context delivered to Router before the message
	Topic         string    `json:"topic,omitempty"`          // optional topic title (e.g. propagated from worker on worker events)
	Text          string    `json:"text"`
	At            time.Time `json:"at"`
	Action        string    `json:"action"` // respond | candidate | ignore (fast-path decision)
	Status        string    `json:"status"` // queued | delivered | ignored
	Targets       []string  `json:"targets,omitempty"`
	Key           string    `json:"key,omitempty"`            // idempotency key
	Ref           string    `json:"ref,omitempty"`            // related object id (worker, timer…)
	Entry         string    `json:"entry,omitempty"`          // main-chat timeline entry created for this trigger, if any
	Immediate     bool      `json:"immediate,omitempty"`      // true for one-click option picks (0ms router dispatch)
	Channel       string    `json:"channel,omitempty"`        // originating human channel (e.g. "feishu"); empty for Web UI
	ApprovalToken string    `json:"approval_token,omitempty"` // hub-activated deferred approval token for one external write

	Meta map[string]string `json:"meta,omitempty"` // immutable after ingestion
}

const (
	triggerMetaKind         = "kind"
	triggerMetaSummary      = "summary"
	triggerMetaSubject      = "subject"
	triggerMetaChannelTag   = "channel_tag"
	triggerMetaWorkerID     = "worker_id"
	triggerMetaQuoteWho     = "quote_who"
	triggerMetaQuoteText    = "quote_text"
	triggerMetaOneShotState = "oneshot_state"
)

type Thread struct {
	ID          string    `json:"id"`
	Title       string    `json:"title,omitempty"`
	Subscribers []string  `json:"subscribers"`
	LastAt      time.Time `json:"last_at"`
	Triggers    []string  `json:"triggers"`
}

type Worker struct {
	ID               string    `json:"id,omitempty"` // immutable for this worker incarnation
	Name             string    `json:"name"`
	Label            string    `json:"label,omitempty"`
	Kind             string    `json:"kind"`
	Machine          string    `json:"machine,omitempty"` // "" = the hub's own machine
	Cwd              string    `json:"cwd"`
	Task             string    `json:"task"`
	Thread           string    `json:"thread"`
	PaneID           string    `json:"pane_id,omitempty"`
	WorkspaceID      string    `json:"workspace_id,omitempty"`
	WorkspaceHistory []string  `json:"workspace_history,omitempty"`
	CreatedBy        string    `json:"created_by"`
	CreatedAt        time.Time `json:"created_at"`
	Model            string    `json:"model,omitempty"`  // asked for when spawned (empty: the default)
	Effort           string    `json:"effort,omitempty"` // likewise
	// Run is the model and effort it was launched with, settings' defaults
	// applied; "" is the agent's own default. Nil for workers from before.
	Run        *[2]string `json:"run,omitempty"`
	Status     string     `json:"status"` // starting | working | idle | done | blocked | waiting | error | retrying | unknown | gone | failed
	Note       string     `json:"note,omitempty"`
	LastError  string     `json:"last_error,omitempty"`
	RetryCount int        `json:"retry_count,omitempty"`
	LastReport string     `json:"last_report,omitempty"`
	// TaskClipped, LastReportClipped, LastErrorClipped, and AskSilenced are
	// ephemeral view markers populated only on /api/super responses (never
	// persisted onto sp.st.Workers). The *Clipped flags signal clients to fetch
	// /api/super/worker/{name} for full text; AskSilenced hides orange approval
	// chrome during the bypass-mode startup/auto-handle grace window.
	TaskClipped       bool      `json:"task_clipped,omitempty"`
	LastReportClipped bool      `json:"last_report_clipped,omitempty"`
	LastErrorClipped  bool      `json:"last_error_clipped,omitempty"`
	NoteClipped       bool      `json:"note_clipped,omitempty"`
	AskSilenced       bool      `json:"ask_silenced,omitempty"`
	ReportAt          time.Time `json:"report_at,omitempty"`
	// ReportSession, ReportPaneID, and ReportWorkspaceID associate LastReport/
	// ReportAt with the live binding that produced the report, while
	// ReportInvalidatedAt records a report timestamp whose automatic release
	// authority was revoked (for example when rebinding to a different
	// non-empty session, pane, or workspace). Persisted so Hub restarts never
	// revive a stale report's auto-release authority.
	ReportSession       string    `json:"report_session,omitempty"`
	ReportPaneID        string    `json:"report_pane_id,omitempty"`
	ReportWorkspaceID   string    `json:"report_workspace_id,omitempty"`
	ReportInvalidatedAt time.Time `json:"report_invalidated_at,omitempty"`
	Ended               bool      `json:"ended,omitempty"`
	EndedAt           time.Time `json:"ended_at,omitzero"`
	// Stopped records an explicit `collie stop` so herdr pane-recovery polling
	// never resurrects the worker or fires follow-up failure alerts.
	Stopped bool `json:"stopped,omitempty"`
	// Aborted marks an explicit stop that interrupted unfinished work (no normal
	// completion report for the latest turn, or stopped while starting/working/
	// blocked/waiting/retrying/error/failed).
	Aborted bool `json:"aborted,omitempty"`
	// IdleSince tracks when the worker entered continuous idle/done state for
	// lossless hibernation GC; persisted so Hub restarts don't reset the clock.
	IdleSince *time.Time `json:"idle_since,omitempty"`
	// Hibernating is persisted BEFORE closing the herdr workspace so a crash or
	// RPC timeout reconciles quietly instead of reporting an unexpected exit.
	Hibernating bool `json:"hibernating,omitempty"`
	// HibernationClosePending is persisted immediately BEFORE issuing
	// workspace.close so an ambiguous close outcome (EOF, timeout, cancel, or
	// reload) stays fenced against new input and tick rollback until a
	// definitive close confirmation or explicit HerdrError refusal clears it.
	HibernationClosePending bool `json:"hibernation_close_pending,omitempty"`
	// PendingTermText records that non-whitespace terminal text was delivered
	// without an accompanying submit key so a subsequent empty-text+enter,
	// newline, or post-reload Enter key still invalidates the prior report.
	PendingTermText bool `json:"pending_term_text,omitempty"`
	// StartupFailed marks a managed worker that failed on launch without running
	// a resumable session, allowing GC to reap its empty shell workspace.
	StartupFailed bool `json:"startup_failed,omitempty"`
	// Keep exempts a worker from automatic idle/LRU hibernation GC.
	Keep bool `json:"keep,omitempty"`
	// OneShot auto-hibernates this worker losslessly (preserving Session for
	// --resume) shortly after it submits a normal (non-BLOCKED) report.
	OneShot bool `json:"oneshot,omitempty"`
	// OriginEntry is the chat entry ID (e.g. a human message or picked option
	// card) that originated this worker, so outbound adapters (such as Feishu)
	// can route worker reports back to the originating conversation topic.
	OriginEntry string `json:"origin_entry,omitempty"`
	// Topic is an optional short topic title declared by the router to group
	// this worker with related messages in the UI.
	Topic string `json:"topic,omitempty"`
	// Session is its agent's conversation id, kept after it stops so a later
	// `spawn --resume` can carry on where it left off.
	Session string `json:"session,omitempty"`
	// cwdFallbackNote holds an in-memory notice when spawn fell back to home (~)
	// because the requested cwd did not exist and could not be created.
	cwdFallbackNote string
	// cwdCreatedEmpty is true when spawn auto-created a missing remote directory
	// (other than ~) via /api/node/ensure-dir, signalling the repo is not cloned there yet.
	cwdCreatedEmpty bool
	// topicLockWarning holds an in-memory warning when spawn locked the worker's
	// topic to the explicit --origin's existing topic instead of a conflicting --topic.
	topicLockWarning string
	// In-memory identity for work performed outside Super.mu. A stop attempt
	// invalidates earlier observations even when its workspace remains open.
	generation uint64
	stopEpoch  uint64
	bindingAt  time.Time // when this generation last changed pane, workspace or session
}

const (
	workerLabelMaxRunes = 64
	topicMaxRunes       = 64
)

// cleanTopic normalizes an optional short topic title: strips control
// characters, collapses whitespace/newlines to a single line, and caps rune length.
func cleanTopic(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "\ufffd")
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if len(s) <= topicMaxRunes || utf8.RuneCountInString(s) <= topicMaxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == topicMaxRunes {
			return strings.TrimSpace(s[:i])
		}
		n++
	}
	return s
}

// normalizeTopicKey returns the canonical case-insensitive topic key used for
// cross-topic boundaries and thread grouping, or "" when untagged.
func normalizeTopicKey(s string) string {
	return strings.ToLower(cleanTopic(s))
}

// topicsConflict reports whether two topic labels are both non-empty and refer
// to different topics (case-insensitive after cleanTopic normalization).
func topicsConflict(a, b string) bool {
	ka, kb := normalizeTopicKey(a), normalizeTopicKey(b)
	return ka != "" && kb != "" && ka != kb
}

// cleanWorkerLabel normalizes an optional short human-facing worker label:
// collapses whitespace/newlines and bounds extreme inputs without trimming
// normal short labels (4–6 CJK characters or a couple of English words).
func cleanWorkerLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if len(s) <= workerLabelMaxRunes || utf8.RuneCountInString(s) <= workerLabelMaxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == workerLabelMaxRunes {
			return strings.TrimSpace(s[:i])
		}
		n++
	}
	return s
}

// DecisionPick records how the human resolved a Collie --opt (or --check) card.
type DecisionPick struct {
	State   string    `json:"state"`          // picked | custom | dismissed | superseded | receded
	Text    string    `json:"text,omitempty"` // picked option label or custom reply text
	At      time.Time `json:"at"`
	InPlace bool      `json:"in_place,omitempty"` // true when custom reply settled in-place without a main-bottom bubble
	// By is the entry ID of the newer duplicate card that auto-superseded
	// this one (State == superseded only), letting the receipt jump to it.
	By string `json:"by,omitempty"`
}

// RouterSwitchOption describes one clickable one-click router recovery target
// attached to a quota-exhausted prompt entry (synced across Web UI & Feishu).
type RouterSwitchOption struct {
	Label  string `json:"label"`
	Kind   string `json:"kind"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// EntryReaction represents one lightweight reaction or feedback signal stamped
// on a chat entry without adding a reply floor or unread noise.
type EntryReaction struct {
	Kind  string    `json:"kind"`            // ack | watching | approved | clap | downvote
	By    string    `json:"by,omitempty"`    // collie (default for stamps) | you (for clap/downvote or human stamps)
	Count int       `json:"count,omitempty"` // clap count (1..maxEntryClaps)
	Note  string    `json:"note,omitempty"`  // optional brief semantic hover note (<= 80 runes)
	At    time.Time `json:"at,omitempty"`
}

const (
	GroundingModeChecked  = "checked"
	GroundingModeFromTask = "from_task"
	GroundingModeMemory   = "memory"
	GroundingModeNoCheck  = "no_check"
)

// GroundingEvidence preserves evidence stored by earlier releases.
type GroundingEvidence struct {
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
	Worker  string `json:"worker,omitempty"`
}

// EntryGrounding records tool use observed in the Router transcript at reply time.
// Earlier entries can also carry a label, worker, and evidence.
type EntryGrounding struct {
	Mode     string              `json:"mode"`
	Label    string              `json:"label,omitempty"`
	Worker   string              `json:"worker,omitempty"`
	Evidence []GroundingEvidence `json:"evidence,omitempty"`
}

// Entry is one line of the human-facing super-agent conversation.
type Entry struct {
	// TurnOrigin links an unquoted reply to one unambiguous source without rendering a quote.
	TurnOrigin string    `json:"turn_origin,omitempty"`
	ID         string    `json:"id"`
	Role       string    `json:"role"` // user | collie | event
	Thread     string    `json:"thread"`
	Text       string    `json:"text"`
	At         time.Time `json:"at"`
	Ref        string    `json:"ref,omitempty"`
	WorkerID   string    `json:"worker_id,omitempty"` // worker that emitted this event
	Tone       string    `json:"tone,omitempty"`      // event flavour: spawn | done | blocked | info | error | quota-switch
	// What a reply is about, when Collie said (collie reply --re): copied at
	// the time, so it still reads right after the original is trimmed away.
	Re *Quote `json:"re,omitempty"`
	// Quick-reply choices Collie offered with its question; tapped to answer.
	Options []string `json:"options,omitempty"`
	// Optional structured one-click router switch targets paired 1:1 with Options
	// on quota-exhausted recovery cards.
	SwitchOptions []RouterSwitchOption `json:"switch_options,omitempty"`
	// Resolved receipt for a Collie --opt decision card (pure click, custom note, or dismissed).
	Pick *DecisionPick `json:"pick,omitempty"`
	// InPlace marks a targeted user reply sent while scrolled above the bottom:
	// settled under its target message and grouped into its reply thread without
	// adding a stray user bubble to the bottom of the main timeline.
	InPlace bool `json:"in_place,omitempty"`
	// Structured deliverable paths attached via `collie reply --file`.
	Files []string `json:"files,omitempty"`
	// FileMeta carries ephemeral read-time attachment metadata (e.g. natural
	// image width/height) populated only on API snapshots, never persisted.
	FileMeta []FileMeta `json:"file_meta,omitempty"`
	// Marked by Collie (--check) when a reply without options still awaits the human's review or action.
	Check bool `json:"check,omitempty"`
	// ApprovalAction records an explicit external-write approval scope bound via
	// --approval-action / SetApprovalScope ("feishu_reply", "forge_comment",
	// "peer_send", "plugin:<id>:<verb>", or "external" when target/payload/options
	// were explicitly scoped).
	ApprovalAction string `json:"approval_action,omitempty"`
	// External chat channel that originated this entry (e.g. "feishu"), empty for Web UI.
	Channel string `json:"channel,omitempty"`
	// ClientMsgID echoes the sender's idempotency token so optimistic UI entries
	// reconcile 1:1 with SSE snapshots even when SSE arrives before the HTTP reply.
	ClientMsgID string `json:"client_msg_id,omitempty"`
	// Legacy read-compat fields folded into Reactions on normalize/load and
	// omitted from newly persisted rows and API snapshots.
	Claps     int  `json:"claps,omitempty"`
	Downvoted bool `json:"downvoted,omitempty"`
	// SilentAck marks a human message or resolved option receipt that Collie
	// processed and chose to absorb silently without sending a visible reply.
	SilentAck bool `json:"silent_ack,omitempty"`
	// Reactions holds all lightweight reactions and feedback signals stamped on
	// this entry (stamps: ack/watching/approved; human reply feedback:
	// clap/downvote). Collie's SilentAck unifies onto the default "ack" paw
	// reaction in the bottom-edge slot so explicit reactions and silent ack
	// never collide.
	Reactions []EntryReaction `json:"reactions,omitempty"`
	// Optional external origin badge shown on messages pushed by external
	// sidecars, plugins, bridges, or webhooks (e.g. "Bridge · #ops").
	SourceLabel string `json:"source_label,omitempty"`
	// Optional http(s):// or native app scheme:// deep link back to the original external message.
	SourceURL string `json:"source_url,omitempty"`
	// Optional hint that SourceURL hands off to an external app (e.g. Universal Link
	// or app launcher redirector) so temporary browser stub tabs auto-close on return.
	SourceHandoff bool `json:"source_handoff,omitempty"`
	// Explicit flag set via `collie reply --no-copy-open` (e.g. intermediate progress
	// receipts to external chats) to hide the Copy & open button on this reply.
	NoCopyOpen bool `json:"no_copy_open,omitempty"`
	// Optional short topic title declared via `collie reply/spawn --topic` (or
	// auto-backbound to the originating message) for UI thread grouping & naming.
	Topic string `json:"topic,omitempty"`
	// Optional tool-use signal from the reply's active Router transcript.
	Grounding *EntryGrounding `json:"grounding,omitempty"`
	// suppressFeishuMention silences <at> push on Feishu cards for low-urgency
	// replies (e.g. peer FYI change notices) while preserving interactive buttons.
	suppressFeishuMention bool
	// feishuOriginChain carries pre-resolved candidate origin entry IDs for
	// ShouldInstantSync (which runs while sp.mu is held and must not re-lock sp.mu).
	feishuOriginChain []string
	// feishuWorkerLabel carries an optional pre-resolved readable worker label
	// for Feishu card header subtitle synthesis (never persisted).
	feishuWorkerLabel string
	// On outbound snapshots only, indexed like Files. Keys are stored with
	// the integration message, never in the shared conversation entry.
	feishuImageKeys []string
}

// SourceMeta carries optional external message origin metadata.
type SourceMeta struct {
	Label   string
	URL     string
	Handoff bool
}

func cleanSourceMeta(m SourceMeta) SourceMeta {
	out := SourceMeta{
		Label: cleanSourceLabel(m.Label),
		URL:   cleanSourceURL(m.URL),
	}
	if out.URL != "" {
		out.Handoff = m.Handoff
	}
	return out
}

const (
	maxEntryClaps         = 50
	sourceLabelMaxRunes   = 80
	sourceURLMaxBytes     = 2048
	sourceContextMaxRunes = 4000
)

var (
	// RFC 3986 section 3.1: scheme = ALPHA *( ALPHA / DIGIT / "+" / "-" / "." )
	// followed immediately by "://".
	sourceURLSchemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://`)

	// Safe lowercase external channel identifier (e.g. "feishu", "slack").
	sourceChannelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,31}$`)

	// Explicitly forbidden schemes even when written with "://" (e.g. javascript://%0aalert(1)).
	blockedSourceURLSchemes = map[string]bool{
		"javascript":           true,
		"data":                 true,
		"vbscript":             true,
		"file":                 true,
		"blob":                 true,
		"about":                true,
		"chrome":               true,
		"chrome-extension":     true,
		"chrome-search":        true,
		"chrome-untrusted":     true,
		"edge":                 true,
		"view-source":          true,
		"moz-extension":        true,
		"safari-extension":     true,
		"safari-web-extension": true,
		"devtools":             true,
		"filesystem":           true,
		"ftp":                  true,
		"ftps":                 true,
		"ws":                   true,
		"wss":                  true,
		"jar":                  true,
		"wyciwyg":              true,
		"ms-msdt":              true,
		"search-ms":            true,
		"jscript":              true,
		"livescript":           true,
	}
)

// cleanSourceChannel validates an optional external chat channel identifier
// submitted via /api/super/say (e.g. "feishu", "slack"). Local/web markers and
// malformed values are rejected so ordinary Web UI messages keep Channel empty.
func cleanSourceChannel(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "web" || s == "ui" || s == "local" {
		return ""
	}
	if !sourceChannelRe.MatchString(s) {
		return ""
	}
	return s
}

// cleanSourceLabel normalizes an optional external origin badge label:
// strips control characters, collapses whitespace/newlines, and caps rune length
// so arbitrarily long bridge headers cannot break bubble layout.
func cleanSourceLabel(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "\ufffd")
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if len(s) <= sourceLabelMaxRunes || utf8.RuneCountInString(s) <= sourceLabelMaxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == sourceLabelMaxRunes {
			return strings.TrimSpace(s[:i])
		}
		n++
	}
	return s
}

// cleanSourceURL validates an optional external origin link. It allows
// http:// and https:// web URLs as well as safe native custom app URL schemes
// (RFC 3986 scheme + "://"), while strictly rejecting dangerous or
// browser-internal schemes (javascript:, data:, vbscript:, file:, blob:,
// about:, chrome:, edge:, view-source:, etc.), whitespace/control characters,
// embedded credentials, backslashes in authority, empty targets, and oversized
// values.
func cleanSourceURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > sourceURLMaxBytes {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ""
		}
	}
	if !sourceURLSchemeRe.MatchString(raw) {
		return ""
	}
	sepIdx := strings.Index(raw, "://")
	if sepIdx <= 0 {
		return ""
	}
	scheme := strings.ToLower(raw[:sepIdx])
	if blockedSourceURLSchemes[scheme] {
		return ""
	}
	after := raw[sepIdx+3:]
	if after == "" {
		return ""
	}
	authEnd := strings.IndexAny(after, "/?#")
	authority := after
	if authEnd >= 0 {
		authority = after[:authEnd]
	}
	if strings.ContainsAny(authority, "\\@") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if strings.ToLower(u.Scheme) != scheme || u.User != nil || strings.ContainsRune(u.Host, '\\') {
		return ""
	}
	if scheme == "http" || scheme == "https" {
		if u.Host == "" || u.Hostname() == "" {
			return ""
		}
	} else {
		if u.Host != "" && u.Hostname() == "" {
			return ""
		}
		if u.Hostname() == "" && strings.TrimLeft(u.Path, "/") == "" {
			return ""
		}
	}
	u.Scheme = scheme
	out := u.String()
	if len(out) > sourceURLMaxBytes {
		return ""
	}
	return out
}

// cleanSourceContext normalizes optional hidden external conversation context
// delivered to the Router before the user's message (never shown in the UI
// chat bubble). It normalizes line endings, strips unsafe control characters
// while keeping newlines and tabs, trims outer whitespace, and truncates safely
// on a rune boundary at sourceContextMaxRunes.
func cleanSourceContext(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "\ufffd")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= sourceContextMaxRunes || utf8.RuneCountInString(s) <= sourceContextMaxRunes {
		return s
	}
	limit := sourceContextMaxRunes - 1
	n := 0
	for i := range s {
		if n == limit {
			return strings.TrimRightFunc(s[:i], unicode.IsSpace) + "…"
		}
		n++
	}
	return s
}

// SearchHit is one matched item in a conversation, worker, topic, memory or
// file search. Entry hits keep their original fields for backward compatibility.
type SearchHit struct {
	ID            string          `json:"id"`
	Role          string          `json:"role"`
	At            time.Time       `json:"at"`
	Snippet       string          `json:"snippet"`
	ReplySnippet  string          `json:"reply_snippet,omitempty"`
	Topic         string          `json:"topic,omitempty"`
	InPlace       bool            `json:"in_place,omitempty"`
	TargetID      string          `json:"target_id,omitempty"`
	SourceLabel   string          `json:"source_label,omitempty"`
	SourceURL     string          `json:"source_url,omitempty"`
	SourceHandoff bool            `json:"source_handoff,omitempty"`
	Kind          string          `json:"kind,omitempty"`
	Title         string          `json:"title,omitempty"`
	Thread        string          `json:"thread,omitempty"`
	Route         json.RawMessage `json:"route,omitempty"`
	Score         float64         `json:"score,omitempty"`
}

// SearchResult is the response payload of GET /api/super/search.
type SearchResult struct {
	Query      string      `json:"query"`
	Results    []SearchHit `json:"results"`
	Total      int         `json:"total"`
	HasMore    bool        `json:"has_more"`
	Scope      string      `json:"scope,omitempty"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// A Quote is what a reply answers: a message of yours, a worker report/event, or a timer.
type Quote struct {
	Entry         string `json:"entry,omitempty"`          // main-chat entry (message or timeline event) to locate
	WorkerID      string `json:"worker_id,omitempty"`      // worker incarnation associated with this quote
	Worker        string `json:"worker,omitempty"`         // worker involved, if any
	Who           string `json:"who"`                      // 你 | Collie | the worker's name | 定时
	Text          string `json:"text"`                     // quoted message text or user-selected excerpt
	Excerpt       bool   `json:"excerpt,omitempty"`        // true when Text is a user-selected excerpt rather than the full message
	SourceLabel   string `json:"source_label,omitempty"`   // copied from the quoted entry when it carries external origin metadata
	SourceURL     string `json:"source_url,omitempty"`     // copied http(s):// or native app scheme:// origin link so replies keep jumpability even after parent trims
	SourceHandoff bool   `json:"source_handoff,omitempty"` // copied app-handoff hint from the quoted entry
}

// ExternalQuoteInput carries a structured external reply-quote attached to an
// inbound chat-bridge message. It is persisted in Entry.Re with Entry == ""
// and Excerpt == false (no schema migration required).
type ExternalQuoteInput struct {
	Who  string `json:"who"`
	Text string `json:"text"`
}

const (
	quoteExcerptMaxRunes     = 300
	externalQuoteMaxRunes    = 4000
	externalQuoteWhoMaxRunes = 80
)

// cleanExternalQuoteWho normalizes the optional author label of an external
// quote: repairs invalid UTF-8, collapses whitespace into one line, strips
// control characters, and caps length at externalQuoteWhoMaxRunes runes.
func cleanExternalQuoteWho(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "\ufffd")
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if len(s) <= externalQuoteWhoMaxRunes || utf8.RuneCountInString(s) <= externalQuoteWhoMaxRunes {
		return s
	}
	limit := externalQuoteWhoMaxRunes - 1
	n := 0
	for i := range s {
		if n == limit {
			return strings.TrimRightFunc(s[:i], unicode.IsSpace) + "…"
		}
		n++
	}
	return s
}

// cleanExternalQuoteText normalizes the body of a structured external quote:
// repairs invalid UTF-8, normalizes line endings, preserves newlines and tabs
// while stripping unsafe control characters, trims outer whitespace, and caps
// length on a rune boundary at externalQuoteMaxRunes runes.
func cleanExternalQuoteText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "\ufffd")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) <= externalQuoteMaxRunes || utf8.RuneCountInString(s) <= externalQuoteMaxRunes {
		return s
	}
	limit := externalQuoteMaxRunes - 1
	n := 0
	for i := range s {
		if n == limit {
			return strings.TrimRightFunc(s[:i], unicode.IsSpace) + "…"
		}
		n++
	}
	return s
}

// cleanExternalQuote converts an ExternalQuoteInput into a persisted Quote
// (Entry == "", Excerpt == false), returning nil when the quote text is empty.
func cleanExternalQuote(in *ExternalQuoteInput) *Quote {
	if in == nil {
		return nil
	}
	text := cleanExternalQuoteText(in.Text)
	if text == "" {
		return nil
	}
	return &Quote{
		Who:  cleanExternalQuoteWho(in.Who),
		Text: text,
	}
}

// isExternalStructuredQuote reports whether q is an inbound structured quote
// from an external chat bridge (stored in Entry.Re without a local entry or
// worker target).
func isExternalStructuredQuote(q *Quote) bool {
	return q != nil && q.Entry == "" && q.Worker == "" && !q.Excerpt && strings.TrimSpace(q.Text) != ""
}

// cleanQuoteExcerpt normalizes an optional user-selected quote excerpt: repairs
// invalid UTF-8, replaces line breaks and tabs with spaces, strips remaining
// control characters, collapses whitespace, trims outer spaces, and caps length
// at quoteExcerptMaxRunes runes (appending "…" when truncated).
func cleanQuoteExcerpt(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "\ufffd")
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if len(s) <= quoteExcerptMaxRunes || utf8.RuneCountInString(s) <= quoteExcerptMaxRunes {
		return s
	}
	limit := quoteExcerptMaxRunes - 1
	n := 0
	for i := range s {
		if n == limit {
			return strings.TrimRightFunc(s[:i], unicode.IsSpace) + "…"
		}
		n++
	}
	return s
}

const (
	maxTimerRuns            = 10
	timerRunSummaryMaxRunes = 80
	timerRunOrphanTimeout   = 30 * time.Minute

	timerRunStatusRunning    = "running"
	timerRunStatusReplied    = "replied"
	timerRunStatusDispatched = "dispatched"
	timerRunStatusSilent     = "silent"
	timerRunStatusSkipped    = "skipped"
	timerRunStatusFailed     = "failed"
)

// TimerRun records one recent execution of a custom timer or official routine.
type TimerRun struct {
	TriggerID string     `json:"trigger_id,omitempty"`
	FiredAt   time.Time  `json:"fired_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Status    string     `json:"status"` // running | replied | dispatched | silent | skipped | failed
	Summary   string     `json:"summary,omitempty"`
	EntryID   string     `json:"entry_id,omitempty"`
	Worker    string     `json:"worker,omitempty"`
}

func cloneTimerRuns(in []TimerRun) []TimerRun {
	if len(in) == 0 {
		return nil
	}
	out := make([]TimerRun, len(in))
	for i, r := range in {
		if r.EndedAt != nil {
			t := *r.EndedAt
			r.EndedAt = &t
		}
		out[i] = r
	}
	return out
}

func cleanTimerRunSummary(s string) string {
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
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	if len(s) <= timerRunSummaryMaxRunes || utf8.RuneCountInString(s) <= timerRunSummaryMaxRunes {
		return s
	}
	limit := timerRunSummaryMaxRunes - 1
	n := 0
	for i := range s {
		if n == limit {
			return strings.TrimRightFunc(s[:i], unicode.IsSpace) + "…"
		}
		n++
	}
	return s
}

func prependTimerRun(runs []TimerRun, run TimerRun) []TimerRun {
	run.Summary = cleanTimerRunSummary(run.Summary)
	if run.EndedAt != nil {
		t := *run.EndedAt
		run.EndedAt = &t
	}
	keep := len(runs)
	if keep >= maxTimerRuns {
		keep = maxTimerRuns - 1
	}
	out := make([]TimerRun, 0, keep+1)
	out = append(out, run)
	for i := 0; i < keep; i++ {
		r := runs[i]
		if r.EndedAt != nil {
			t := *r.EndedAt
			r.EndedAt = &t
		}
		out = append(out, r)
	}
	return out
}

func convergeOrphanTimerRuns(runs []TimerRun, now time.Time, isIgnoredTrigger func(string) bool) bool {
	changed := false
	for i := range runs {
		run := &runs[i]
		if run.Status != timerRunStatusRunning {
			continue
		}
		if (run.FiredAt.IsZero() || now.Sub(run.FiredAt) <= timerRunOrphanTimeout) && !isIgnoredTrigger(run.TriggerID) {
			continue
		}
		end := now
		run.Status = timerRunStatusFailed
		run.EndedAt = &end
		changed = true
	}
	return changed
}

type Timer struct {
	ID        string     `json:"id"`
	Builtin   bool       `json:"builtin,omitempty"` // true for official built-in timers (id = "builtin:<kind>")
	Kind      string     `json:"kind,omitempty"`    // official built-in kind: morning_brief | weekly_review | stale_follow | proactive_checkin | dream
	Spec      string     `json:"spec"`              // "in 30m" | "every 2h" | "daily 09:00" | "weekdays 09:00" | "weekly mon,thu 09:00" | "at 2026-11-18 09:00"
	Thread    string     `json:"thread"`
	Target    string     `json:"target,omitempty"` // worker name; empty = router
	Topic     string     `json:"topic,omitempty"`
	Text      string     `json:"text"`
	CheckCmd  string     `json:"check_cmd,omitempty"` // optional local shell pre-filter: exit 0 + empty stdout => silent run (no router wake)
	NextRun   time.Time  `json:"next_run"`
	LastRun   *time.Time `json:"last_run,omitempty"`
	Enabled   bool       `json:"enabled"`
	Owner     string     `json:"owner,omitempty"`
	FireCount int        `json:"fire_count,omitempty"`
	Runs      []TimerRun `json:"runs,omitempty"`
	// Built-in timer bookkeeping stored directly on the unified Timer row.
	LastDate        string     `json:"last_date,omitempty"`
	LastOutcome     string     `json:"last_outcome,omitempty"`
	LastTriggeredAt *time.Time `json:"last_triggered_at,omitempty"`
	StandingKeys    []string   `json:"standing_keys,omitempty"`
}

// EngineLaunchOverride customizes the launch command, static args, environment,
// Herdr agent-detection hint, quota attribution, and optional context window
// sizing for a built-in engine (e.g. a custom wrapper script or local gateway launcher).
type EngineLaunchOverride struct {
	Command           string            `json:"command"`
	Args              []string          `json:"args,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
	DetectAs          string            `json:"detect_as,omitempty"`
	QuotaKind         string            `json:"quota_kind,omitempty"`
	ContextWindow     int               `json:"context_window,omitempty"`
	AutoCompactWindow int               `json:"auto_compact_window,omitempty"`
	CacheTTL          string            `json:"cache_ttl,omitempty"`
}

type Settings struct {
	RouterKind string   `json:"router_kind"`
	RouterArgs []string `json:"router_args,omitempty"`
	// Model and thinking effort, "" for the agent's own default.
	RouterModel  string `json:"router_model,omitempty"`
	RouterEffort string `json:"router_effort,omitempty"`
	// Optional automatic fallback engine & model when the router hits
	// deterministic quota exhaustion. Both empty disables auto-switching.
	RouterFallbackKind  string `json:"router_fallback_kind,omitempty"`
	RouterFallbackModel string `json:"router_fallback_model,omitempty"`
	WorkerModel         string `json:"worker_model,omitempty"`
	WorkerEffort        string `json:"worker_effort,omitempty"`
	WorkerKind          string `json:"worker_kind"`
	WorkerCwd           string `json:"worker_cwd"`
	WorkerMachine       string `json:"worker_machine"`
	// Optional per-engine launch command overrides keyed by canonical kind
	// (e.g. "claude", "codex", "agy"). Empty/omitted uses built-in defaults.
	EngineOverrides map[string]EngineLaunchOverride `json:"engine_overrides,omitempty"`
	// Optional per-engine default thinking effort keyed by canonical kind
	// (e.g. "claude", "codex", "cursor", "doubao"). Empty/omitted defers
	// to each engine's built-in default.
	EngineDefaultEfforts map[string]string `json:"engine_default_efforts,omitempty"`
	NotifyWebhook        string            `json:"notify_webhook,omitempty"`
	// Send notifications via the hub's local lark-cli fallback (as bot, to
	// whoever is logged in) when no Feishu bot WebSocket is connected.
	NotifyLark bool `json:"notify_lark,omitempty"`
	// AlwaysNotify keeps pushing through every configured channel even while the
	// Web UI is open and visible (the default silence avoids duplicate alerts).
	AlwaysNotify bool   `json:"always_notify,omitempty"`
	NotifyLevel  string `json:"notify_level"` // quiet | normal
	StallMinutes int    `json:"stall_minutes"`
	// Optional soft target length for chat replies in characters (0 = no fixed
	// character cap; keep replies concise and expand on demand).
	ReplyChars int `json:"reply_chars"`
	// The old limit in words (a Chinese character counted as half a word); read once to migrate.
	ReplyWords int  `json:"reply_words,omitempty"`
	Paused     bool `json:"paused,omitempty"`
	// Collie starts itself in a fresh session (memory.md carries over) once its
	// context is this full: 0 means the default (75), -1 never.
	RotatePct int `json:"rotate_pct,omitempty"`
	// Optional anti-rot / tail-latency soft token cap on automatic router
	// handover: 0 means default (272000, or COLLIE_ROTATE_MAX_TOKENS if set),
	// -1 disables the soft cap, >0 sets an explicit token ceiling.
	RotateMaxTokens int `json:"rotate_max_tokens,omitempty"`
	// When Collie dreams (reviews recent sessions and tidies its memory):
	// "HH:MM" each night, "" for 04:00, "off" never.
	DreamAt string `json:"dream_at,omitempty"`
	// Official routines (default-enabled for fresh installs; zero-token gated before waking Router).
	MorningBrief     *RoutineConfig `json:"morning_brief,omitempty"`
	WeeklyReview     *RoutineConfig `json:"weekly_review,omitempty"`
	StaleFollow      *RoutineConfig `json:"stale_follow,omitempty"`
	ProactiveCheckin *RoutineConfig `json:"proactive_checkin,omitempty"`
	// Collie and its workers run with the agent's permission checks off
	// (--dangerously-skip-permissions and the like) unless this is set.
	AskPermissions bool `json:"ask_permissions,omitempty"`
	// Idle minutes before a managed worker is hibernated (workspace closed,
	// session archived for lossless resume): 0 means default (120), -1 never.
	WorkerIdleGCMinutes int `json:"worker_idle_gc_minutes,omitempty"`
	// Soft cap of live managed workers per machine before LRU hibernation kicks
	// in for idle workers (>=45m): 0 means default (12), -1 disables cap LRU.
	// Physical memory pressure is primarily managed by mem_guard.go.
	WorkerMaxLivePerMachine int `json:"worker_max_live_per_machine,omitempty"`
	// Optional local loopback web plugin ID to redirect authenticated `/`
	// navigations to (`/plugins/<id>/`). Empty (default) serves native `/`.
	DefaultWebPlugin string `json:"default_web_plugin,omitempty"`
	// AutoUpdate enables silent background upgrades to newer stable minor/patch
	// releases during idle windows. Nil defaults to true.
	AutoUpdate *bool `json:"auto_update,omitempty"`
	// PluginSafeAutoUpdate enables silent background updates for managed local
	// plugins when compatibility passes, manifest diff requires no confirmation,
	// and no active workers would be disrupted. Nil defaults to false.
	PluginSafeAutoUpdate *bool `json:"plugin_safe_auto_update,omitempty"`
	// DelegateDecisionEnabled controls whether the single decision-bar delegate
	// button ("就决定交给你了" / "Your call") is displayed. Nil defaults to true.
	DelegateDecisionEnabled *bool `json:"delegate_decision_enabled,omitempty"`
	// DelegateDecisionLabel overrides the delegate button copy across devices
	// (1–24 runes, sanitized single-line text). Nil or empty falls back to the
	// locale default copy.
	DelegateDecisionLabel *string `json:"delegate_decision_label,omitempty"`
	// Coat stores the cross-device coat palette ID (border-collie | shiba |
	// husky | russian-blue | ragdoll | black-cat). Empty defaults to border-collie.
	Coat string `json:"coat,omitempty"`
	// PhrasePack stores the cross-device thinking phrase style ID (collie |
	// minimal | neko | anime | worker | custom). Empty defaults to collie.
	PhrasePack string `json:"phrase_pack,omitempty"`
	// PhraseCustom stores sanitized newline-delimited custom thinking phrases
	// (up to 60 lines, 48 runes/line). Empty falls back to collie on display.
	PhraseCustom string `json:"phrase_custom,omitempty"`
	// ComposerDispatchBarEnabled controls whether the collapsible temporary
	// dispatch-override capsule (and adjacent dispatch-target quota %) is shown
	// in the main Collie composer bar. Defaults to false (off).
	ComposerDispatchBarEnabled bool `json:"composer_dispatch_bar_enabled,omitempty"`
	// UIPrefsUpdatedAt records the last Unix-ms write timestamp for whitelisted
	// UI preferences. 0 indicates no explicit write yet (enabling one-time
	// migration of non-default legacy localStorage values on first open).
	UIPrefsUpdatedAt int64 `json:"ui_prefs_updated_at,omitempty"`
}

const MaxDelegateDecisionLabelRunes = 24

func newBool(v bool) *bool       { return &v }
func newString(v string) *string { return &v }

func (s Settings) autoUpdateEnabled() bool {
	return s.AutoUpdate == nil || *s.AutoUpdate
}

func (s Settings) pluginSafeAutoUpdateEnabled() bool {
	return s.PluginSafeAutoUpdate != nil && *s.PluginSafeAutoUpdate
}

func (s Settings) delegateDecisionEnabled() bool {
	return s.DelegateDecisionEnabled == nil || *s.DelegateDecisionEnabled
}

func cleanDelegateDecisionLabel(raw string) string {
	valid := strings.ToValidUTF8(raw, "")
	var b strings.Builder
	b.Grow(len(valid))
	for _, r := range valid {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// NormalizeDelegateDecisionLabel sanitizes and validates a custom delegate
// button label. Empty/whitespace-only input normalizes to "" (locale default).
func NormalizeDelegateDecisionLabel(raw string) (string, error) {
	clean := cleanDelegateDecisionLabel(raw)
	if clean == "" {
		return "", nil
	}
	if utf8.RuneCountInString(clean) > MaxDelegateDecisionLabelRunes {
		return "", fmt.Errorf("delegate decision label must be at most %d characters", MaxDelegateDecisionLabelRunes)
	}
	return clean, nil
}

// SanitizeDelegateDecisionLabel cleans a persisted custom delegate label and
// clips it to MaxDelegateDecisionLabelRunes without failing.
func SanitizeDelegateDecisionLabel(raw string) string {
	clean := cleanDelegateDecisionLabel(raw)
	if clean == "" {
		return ""
	}
	runes := []rune(clean)
	if len(runes) <= MaxDelegateDecisionLabelRunes {
		return clean
	}
	return strings.TrimSpace(string(runes[:MaxDelegateDecisionLabelRunes]))
}

func (s Settings) delegateDecisionLabel() string {
	if s.DelegateDecisionLabel == nil {
		return ""
	}
	return SanitizeDelegateDecisionLabel(*s.DelegateDecisionLabel)
}

type State struct {
	hubRestart    *hubRestartCheckpoint // set only on the final SQLite snapshot before self-exec
	routerKV      map[string]string     // Router lifecycle records written with their Trigger and Entry rows
	offWindowAcks map[string]bool       // pending SilentAck changes on entries outside the working set
	flushDelta    *flushStateDelta      // non-nil only on incremental flush snapshots skipping unchanged workers/timers

	ChatRevision    int                `json:"chat_revision,omitempty"`
	Seq             int                `json:"seq"`
	Triggers        []*Trigger         `json:"triggers"`
	Threads         map[string]*Thread `json:"threads"`
	Workers         map[string]*Worker `json:"workers"`
	Entries         []*Entry           `json:"entries"`
	Dismissed       map[string]bool    `json:"dismissed,omitempty"`
	Pinned          []string           `json:"pinned,omitempty"`
	PinnedTopics    []string           `json:"pinned_topics,omitempty"`
	ClosedTopics    map[string]string  `json:"closed_topics,omitempty"`
	PendingIDs      []string           `json:"pending_ids,omitempty"`
	LastReadEntryID string             `json:"last_read_entry_id,omitempty"`
	Timers          []*Timer           `json:"timers"`
	BuiltinTimers   map[string]*Timer  `json:"builtin_timers,omitempty"`
	Settings        Settings           `json:"settings"`
}

const (
	defaultAgyRouterModel  = "gemini-4-neon-medium"
	defaultAgyWorkerModel  = "gemini-4-neon-xhigh"
	defaultAgyProbeTimeout = 15 * time.Second
)

func defaultSettings(home string) Settings {
	return Settings{
		RouterKind: "claude", WorkerKind: "claude", WorkerCwd: home,
		NotifyLevel: "quiet", StallMinutes: 12, ReplyChars: 0,
		MorningBrief:            defaultMorningBriefConfig(),
		WeeklyReview:            defaultWeeklyReviewConfig(),
		StaleFollow:             defaultStaleFollowConfig(),
		ProactiveCheckin:        defaultProactiveCheckinConfig(),
		AutoUpdate:              newBool(true),
		DelegateDecisionEnabled: newBool(true),
	}
}

func defaultState(home string) *State {
	return &State{
		Threads:       map[string]*Thread{},
		Workers:       map[string]*Worker{},
		Dismissed:     map[string]bool{},
		BuiltinTimers: map[string]*Timer{},
		Settings:      defaultSettings(home),
	}
}

// detectDefaultSettings picks initial agent settings for a brand-new install
// (when no persisted settings exist yet). It checks local `agy`, then `claude`,
// then `codex`, falling back to "claude" if none are installed. When `agy` is
// found, it queries `agy models` with a bounded timeout and only selects the
// preferred models if that installation actually offers them; otherwise model
// fields stay empty so `agy` uses its own default.
func detectDefaultSettings(home string) Settings {
	return resolveDefaultSettings(home, findBin, func(ctx context.Context, bin string) ([]ModelOpt, error) {
		return fetchAgyModelsForHome(ctx, bin, home)
	}, defaultAgyProbeTimeout)
}

func resolveDefaultSettings(
	home string,
	lookupBin func(name, home string) string,
	probeAgy func(ctx context.Context, bin string) ([]ModelOpt, error),
	timeout time.Duration,
) Settings {
	s := defaultSettings(home)
	if lookupBin == nil {
		lookupBin = findBin
	}
	if agyBin := lookupBin("agy", home); agyBin != "" {
		s.RouterKind = "antigravity"
		s.WorkerKind = "antigravity"
		s.RouterModel = ""
		s.WorkerModel = ""
		s.RouterEffort = ""
		s.WorkerEffort = ""
		if probeAgy != nil {
			if timeout <= 0 {
				timeout = defaultAgyProbeTimeout
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			models, err := probeAgy(ctx, agyBin)
			cancel()
			if err == nil {
				has := make(map[string]bool, len(models))
				for _, m := range models {
					has[m.ID] = true
				}
				if has[defaultAgyRouterModel] {
					s.RouterModel = defaultAgyRouterModel
				}
				if has[defaultAgyWorkerModel] {
					s.WorkerModel = defaultAgyWorkerModel
				}
			}
		}
		return s
	}
	if lookupBin("claude", home) != "" {
		s.RouterKind = "claude"
		s.WorkerKind = "claude"
		return s
	}
	if lookupBin("codex", home) != "" {
		s.RouterKind = "codex"
		s.WorkerKind = "codex"
		return s
	}
	return s
}

func (st *State) nextID(prefix string) string {
	st.Seq++
	return prefix + strconv.Itoa(st.Seq)
}

const (
	maxPinned         = 200
	maxPinnedTopics   = 50
	maxClosedTopics   = 500
	maxTrackedPending = 200
)

// cleanPinnedTopicName trims whitespace, strips legacy topic prefixes ("t:",
// "topic:") case-insensitively, and rejects internal-key-only entries ("r:",
// "root:", "task:", "worker:").
func cleanPinnedTopicName(raw string) string {
	s := strings.TrimSpace(raw)
	for s != "" {
		low := strings.ToLower(s)
		switch {
		case strings.HasPrefix(low, "topic:"):
			s = strings.TrimSpace(s[len("topic:"):])
		case strings.HasPrefix(low, "t:"):
			s = strings.TrimSpace(s[len("t:"):])
		case strings.HasPrefix(low, "r:") ||
			strings.HasPrefix(low, "root:") ||
			strings.HasPrefix(low, "task:") ||
			strings.HasPrefix(low, "worker:"):
			return ""
		default:
			return s
		}
	}
	return ""
}

func pinnedTopicEqual(a, b string) bool {
	ca := cleanPinnedTopicName(a)
	cb := cleanPinnedTopicName(b)
	return ca != "" && strings.EqualFold(ca, cb)
}

// normalizePinnedTopics trims whitespace, strips legacy topic prefixes ("t:",
// "topic:"), drops empty or internal-key-only entries ("r:", "root:", "task:",
// "worker:"), deduplicates case-insensitively while preserving pin order and
// first-seen casing, and keeps the most recent maxPinnedTopics items.
func normalizePinnedTopics(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	out := make([]string, 0, min(len(raw), maxPinnedTopics))
	for _, t := range raw {
		t = cleanPinnedTopicName(t)
		if t == "" {
			continue
		}
		if slices.ContainsFunc(out, func(existing string) bool {
			return pinnedTopicEqual(existing, t)
		}) {
			continue
		}
		out = append(out, t)
	}
	if n := len(out); n > maxPinnedTopics {
		out = append([]string(nil), out[n-maxPinnedTopics:]...)
	}
	return out
}

// cleanClosedTopicKey normalizes a topic title (or thread root entry ID) into
// the canonical case-insensitive key stored in kv.closed_topics, isomorphic to
// cleanPinnedTopicName.
func cleanClosedTopicKey(raw string) string {
	return normalizeTopicKey(cleanPinnedTopicName(raw))
}

func maxEntryID(a, b string) string {
	a, b = normalizeEntryIDToken(a), normalizeEntryIDToken(b)
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	na, nb := idNum(a), idNum(b)
	if na != nb {
		if na > nb {
			return a
		}
		return b
	}
	if a >= b {
		return a
	}
	return b
}

// normalizeClosedTopics trims/normalizes keys via cleanClosedTopicKey, keeps
// valid entry IDs (or "" when a topic had no entries at close time), resolves
// case collisions to the higher entry_id, and caps the map at maxClosedTopics
// newest entries.
func normalizeClosedTopics(raw map[string]string) map[string]string {
	if len(raw) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, min(len(raw), maxClosedTopics))
	for k, v := range raw {
		ck := cleanClosedTopicKey(k)
		if ck == "" {
			continue
		}
		eid := normalizeEntryIDToken(v)
		if eid != "" && !isValidEntryID(eid) {
			eid = ""
		}
		if prev, ok := out[ck]; ok {
			out[ck] = maxEntryID(prev, eid)
		} else {
			out[ck] = eid
		}
	}
	if len(out) > maxClosedTopics {
		keys := make([]string, 0, len(out))
		for k := range out {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b string) int {
			na, nb := idNum(out[a]), idNum(out[b])
			if na != nb {
				if na > nb {
					return -1
				}
				return 1
			}
			return strings.Compare(a, b)
		})
		trimmed := make(map[string]string, maxClosedTopics)
		for _, k := range keys[:maxClosedTopics] {
			trimmed[k] = out[k]
		}
		out = trimmed
	}
	return out
}

func (st *State) trim() {
	const keepTriggers, keepEntries = 600, 600
	if n := len(st.Triggers); n > keepTriggers {
		// A concurrent flush can run between selecting a Router batch and
		// committing its delivery. Keep undelivered work in the live queue.
		cut := n - keepTriggers
		var kept []*Trigger
		for _, t := range st.Triggers[:cut] {
			if t.Status == "queued" {
				kept = append(kept, t)
			}
		}
		st.Triggers = append(kept, st.Triggers[cut:]...)
	}
	if n := len(st.Entries); n > keepEntries {
		st.Entries = append([]*Entry(nil), st.Entries[n-keepEntries:]...)
	}
	if n := len(st.Pinned); n > maxPinned {
		st.Pinned = append([]string(nil), st.Pinned[n-maxPinned:]...)
	}
	if len(st.PinnedTopics) > 0 {
		st.PinnedTopics = normalizePinnedTopics(st.PinnedTopics)
	}
	if len(st.ClosedTopics) > 0 {
		st.ClosedTopics = normalizeClosedTopics(st.ClosedTopics)
	}
	if n := len(st.PendingIDs); n > maxTrackedPending {
		st.PendingIDs = append([]string(nil), st.PendingIDs[n-maxTrackedPending:]...)
	}
	for _, th := range st.Threads {
		if n := len(th.Triggers); n > 60 {
			th.Triggers = append([]string(nil), th.Triggers[n-60:]...)
		}
	}
	const keepDismissed = 1000
	if len(st.Dismissed) > keepDismissed {
		ids := make([]string, 0, len(st.Dismissed))
		for id := range st.Dismissed {
			ids = append(ids, id)
		}
		// Keep the highest entry numbers so recent dismissals never fall out.
		slices.SortFunc(ids, func(a, b string) int {
			if c := cmp.Compare(idNum(a), idNum(b)); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
		keep := make(map[string]bool, keepDismissed)
		for _, id := range ids[len(ids)-keepDismissed:] {
			keep[id] = true
		}
		st.Dismissed = keep
	}
}

func (st *State) trigger(id string) *Trigger {
	for i := len(st.Triggers) - 1; i >= 0; i-- {
		if st.Triggers[i].ID == id {
			return st.Triggers[i]
		}
	}
	return nil
}

func triggerActionForSource(source string) string {
	switch source {
	case "chat", "worker", "timer", "system", "router":
		return "respond"
	default:
		return "candidate"
	}
}

// ---------------------------------------------------------------- timers

// parseSpec returns the first run time for a timer spec.
func parseSpec(spec string, now time.Time) (time.Time, error) {
	f := strings.Fields(strings.TrimSpace(spec))
	if len(f) < 2 {
		return time.Time{}, fmt.Errorf("spec must be 'in 30m', 'every 2h', 'daily 09:00', 'weekdays 09:00', 'weekly mon,thu 09:00' or 'at 2026-11-18 09:00'")
	}
	switch f[0] {
	case "in", "every":
		d, err := time.ParseDuration(f[1])
		if err != nil || d < time.Minute {
			return time.Time{}, fmt.Errorf("duration must be ≥1m, like 30m or 2h")
		}
		return now.Add(d), nil
	case "daily", "weekdays", "weekly":
		days, clock, err := clockSpec(f)
		if err != nil {
			return time.Time{}, err
		}
		next := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location())
		for !next.After(now) || !days[next.Weekday()] {
			next = next.AddDate(0, 0, 1)
		}
		return next, nil
	case "at":
		t, err := time.ParseInLocation("2006-01-02 15:04", strings.Join(f[1:], " "), now.Location())
		if err != nil {
			return time.Time{}, fmt.Errorf("at needs 'YYYY-MM-DD HH:MM'")
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("unknown spec %q", f[0])
}

// isOneShotSpec reports whether spec is a non-recurring one-shot timer
// ("in ..." or "at ...").
func isOneShotSpec(spec string) bool {
	f := strings.Fields(strings.TrimSpace(spec))
	if len(f) < 2 {
		return false
	}
	return f[0] == "in" || f[0] == "at"
}

// isActiveOneShotTimer reports whether t is an enabled one-shot timer with a
// scheduled next run time.
func isActiveOneShotTimer(t *Timer) bool {
	return t != nil && t.Enabled && !t.NextRun.IsZero() && isOneShotSpec(t.Spec)
}

var weekdayNames = map[string]time.Weekday{"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday}

// clockSpec reads the days and time of day of a daily / weekdays / weekly spec.
func clockSpec(f []string) (map[time.Weekday]bool, time.Time, error) {
	days := map[time.Weekday]bool{}
	clockAt := 1
	switch f[0] {
	case "daily":
		for d := time.Sunday; d <= time.Saturday; d++ {
			days[d] = true
		}
	case "weekdays":
		for d := time.Monday; d <= time.Friday; d++ {
			days[d] = true
		}
	case "weekly":
		if len(f) < 3 {
			return nil, time.Time{}, fmt.Errorf("weekly needs days and HH:MM, like 'weekly mon,thu 09:00'")
		}
		for _, n := range strings.Split(strings.ToLower(f[1]), ",") {
			d, ok := weekdayNames[strings.TrimSpace(n)]
			if !ok {
				return nil, time.Time{}, fmt.Errorf("unknown day %q (mon tue wed thu fri sat sun)", n)
			}
			days[d] = true
		}
		clockAt = 2
	}
	t, err := time.Parse("15:04", f[clockAt])
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s needs HH:MM", f[0])
	}
	return days, t, nil
}

// advance moves a fired timer to its next run; one-shot timers are disabled.
func (t *Timer) advance(now time.Time) {
	f := strings.Fields(t.Spec)
	switch f[0] {
	case "every":
		d, _ := time.ParseDuration(f[1])
		next := t.NextRun
		for !next.After(now) {
			next = next.Add(d)
		}
		t.NextRun = next
	case "daily", "weekdays", "weekly":
		days, _, err := clockSpec(f)
		if err != nil {
			t.Enabled = false
			return
		}
		next := t.NextRun
		for !next.After(now) || !days[next.Weekday()] {
			next = next.AddDate(0, 0, 1)
		}
		t.NextRun = next
	default:
		t.Enabled = false
	}
}

// migrateReply migrates the old word limit into characters while leaving
// ReplyChars=0 uncapped (concise by default) instead of forcing a 200-char cap.
func (s *Settings) migrateReply() {
	if s.ReplyChars < 0 {
		s.ReplyChars = 0
	}
	if s.ReplyChars == 0 && s.ReplyWords > 0 {
		s.ReplyChars = s.ReplyWords * 2
	}
	s.ReplyWords = 0
}
