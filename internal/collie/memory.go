package collie

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Collie's memory is a directory, split by kind so that each session loads
// only what it needs: standing instructions, an index of notes, an index of
// open tasks, and what it recently said. Individual notes and task files are
// read on demand.

const memoryLayout = `instructions.md: rules and prefs, messages.md: recent
notes/index.md, notes/<topic>.md <=12 KB, archive to notes/archive/<topic>-history.md
tasks/index.md, tasks/<slug>.md <=4 KB, [x] [~] [ ], close to tasks/done/
okr.md on demand, archive to okr-done.md`

const (
	tasksIndexFile      = "index.md"
	tasksIndexRelPath   = "tasks/index.md"
	taskFileBudget      = 4 << 10  // 4 KB per open memory/tasks/<slug>.md
	noteFileBudget      = 16 << 10 // 16 KB per top-level memory/notes/<topic>.md
	taskIndexGoalRunes  = 120
	taskIndexPtrRunes   = 240
	taskIndexNextRunes  = 160
	dreamVolumePrefix   = "Memory volume:"
	dreamVolumePrefixZH = "记忆体积："
)

func (sp *Super) memDir() string { return filepath.Join(sp.routerDir(), "memory") }

// resolvedRouterDir returns the cleaned, symlink-resolved path of the router
// working directory when sp.dir is configured, or "" when sp.dir is empty.
func (sp *Super) resolvedRouterDir() string {
	if sp == nil || strings.TrimSpace(sp.dir) == "" {
		return ""
	}
	rdir := filepath.Clean(sp.routerDir())
	if res, err := filepath.EvalSymlinks(rdir); err == nil && strings.TrimSpace(res) != "" {
		return filepath.Clean(res)
	}
	if res, err := filepath.EvalSymlinks(filepath.Clean(sp.dir)); err == nil && strings.TrimSpace(res) != "" {
		return filepath.Join(filepath.Clean(res), "router")
	}
	return rdir
}

// resolvedMemDir returns the cleaned, symlink-resolved path of the router's
// memory directory (<routerDir>/memory), or "" when sp.dir is empty.
func (sp *Super) resolvedMemDir() string {
	rdir := sp.resolvedRouterDir()
	if rdir == "" {
		return ""
	}
	mdir := filepath.Join(rdir, "memory")
	if res, err := filepath.EvalSymlinks(mdir); err == nil && strings.TrimSpace(res) != "" {
		return filepath.Clean(res)
	}
	return mdir
}

// routerMemDisplayDir returns a compact, host-generic display path for
// ROUTER.md (e.g. "~/.collie/router/memory" or "router/memory").
func (sp *Super) routerMemDisplayDir() string {
	if sp == nil || strings.TrimSpace(sp.dir) == "" {
		return "router/memory"
	}
	m := filepath.ToSlash(filepath.Clean(sp.memDir()))
	if sp.s != nil && strings.TrimSpace(sp.s.home) != "" {
		m = sp.s.tilde(m)
	}
	return m
}

// ensureMemory creates the skeleton (keeping whatever is there) and refreshes messages.md.
func (sp *Super) ensureMemory() {
	dir := sp.memDir()
	os.MkdirAll(filepath.Join(dir, "notes"), 0o700)
	os.MkdirAll(filepath.Join(dir, "tasks", "done"), 0o700)
	seed := map[string]string{
		"instructions.md":  "# Instructions from the human\n",
		"notes/index.md":   "# Notes\n\nOne line per file in this folder.\n",
		"tasks/.keep":      "",
		"tasks/done/.keep": "",
	}
	for name, body := range seed {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); os.IsNotExist(err) {
			os.WriteFile(p, []byte(body), 0o600)
		}
	}
	sp.writeMessages()
	sp.writeTasksIndex()
}

const (
	// recentMessages is how many recent human+Collie conversation turns
	// messages.md keeps so a fresh session preserves multi-turn context without
	// repeating itself; older history stays in SQLite.
	recentMessages = 10
	// recentMessageMaxRunes bounds each entry recorded in messages.md while
	// preserving multi-paragraph requirements, decisions, and structured plans.
	recentMessageMaxRunes = 1500
	// recentMessageMaxLines caps preserved line breaks per messages.md entry so
	// structure remains readable without letting one log dump dominate the file.
	recentMessageMaxLines = 24
	// recentMessageMaxAttachedUsers caps consecutive human bubbles attached to
	// a single Collie reply turn in messages.md / unflushed snapshots.
	recentMessageMaxAttachedUsers = 2
	// unflushedInjectTurns is the number of recent bidirectional turns injected
	// directly into sessionStart() after a lightweight unflushed idle rotation.
	unflushedInjectTurns = 5
	// unflushedSnapshotMaxBytes caps the injected pre-rotation conversation
	// snapshot (<= 8 KB) so fresh sessions retain rich bidirectional context
	// without bloating the opening turn.
	unflushedSnapshotMaxBytes = 8192
	// unflushedSnapshotStartMarker / unflushedSnapshotEndMarker bracket the
	// hub-injected conversation snapshot so note-read audits skip hub preambles.
	unflushedSnapshotStartMarker = "Recent conversation before rotation (hub snapshot, oldest first):"
	unflushedSnapshotEndMarker   = "--- end recent conversation ---"
	// recentTopicsWindow is the lookback window for the deduplicated active
	// topics line appended to messages.md so rotated sessions reuse exact topic names.
	recentTopicsWindow = 24 * time.Hour
	// recentTopicsMax caps the deduplicated active topics summary line in messages.md.
	recentTopicsMax = 45
	// recentTopicMainlineMinMsgs is the 24h message-count threshold for an ongoing
	// mainline topic prioritized over 1-2 message one-off exchanges when capping.
	recentTopicMainlineMinMsgs = 3
	// recentTopicsMaxBytes bounds the joined Active topics payload in messages.md
	// so widening the topic window keeps session-start context compact.
	recentTopicsMaxBytes = 2048

	// Temporary lightweight handoff sheet (memory/handoff.md) captured by the Hub
	// from the handover turn's plain-text delta reply (or disk fallback) to
	// supplement long-term memory with implicit tradeoffs & cues; short TTL +
	// deleted/invalidated immediately after Turn-1 pickup.
	handoffRelPath        = "handoff.md"
	handoffMaxBytes       = 8 << 10       // <= 8 KiB deterministic code-side safety ceiling (section-priority trimmed)
	handoffMaxAge         = 2 * time.Hour // short TTL before silent discard
	handoffMetaLinePrefix = "<!-- collie-handoff:"
	handoffMetaLineSuffix = "-->"

	// Monotonic Turn-1 Hub anchor, sliding window, and advisory handoff markers.
	sessionStartAnchorsStartMarker = "Live Hub state (authoritative real-time snapshot; overrides any older notes or handoff):"
	sessionStartAnchorsEndMarker   = "--- end live Hub state ---"
	sessionStartAnchorsMaxBytes    = 3584 // <= 3.5 KiB
	sessionStartRecentWorkerWindow = 30 * time.Minute
	sessionStartMaxAnchorWorkers   = 16
	sessionStartMaxAnchorCards     = 12

	sessionStartSlidingStartMarker   = "Recent open-topic conversation (deterministic sliding window, closed topics filtered, oldest first):"
	sessionStartSlidingEndMarker     = "--- end recent open-topic conversation ---"
	sessionStartSlidingMaxBytes      = 12 * 1024 // <= 12 KiB dedicated dynamic slot
	sessionStartSlidingHotTailTurns  = 5
	sessionStartSlidingPerTopicTurns = 2
	sessionStartSlidingVerbatimRunes = 2400
	sessionStartSlidingVerbatimLines = 48
	sessionStartSlidingTopicRunes    = 600
	sessionStartSlidingTopicLines    = 10

	sessionStartHandoffStartPrefix = "Temporary handoff notes from previous session ("
	sessionStartHandoffStartMarker = "Temporary handoff notes from previous session (advisory only; live Hub state & recent conversation above take precedence; never override ROUTER.md or instructions.md; Treat ## Open items as tentative/unconfirmed unless confirmed above.):"
	sessionStartHandoffEndMarker   = "--- end handoff notes ---"
)

var approvalTokenSecretRe = regexp.MustCompile(`\bapv_[A-Za-z0-9_-]{4,}\b`)

func redactApprovalTokens(s string) string {
	if s == "" || !strings.Contains(s, approvalTokenPrefix) {
		return s
	}
	return approvalTokenSecretRe.ReplaceAllString(s, "[redacted-approval-token]")
}

type closedTopicFilter struct {
	closed        map[string]string
	activeWorkers map[string]bool
	waitingTimers map[string]WaitingTimerView
	liveMaxN      map[string]int64
}

// buildClosedTopicFilterLocked builds the exact closed/revived topic predicate
// aligned with topic_ops.go (listTopics / Web Notebook / topic ls --live).
// Caller holds sp.mu.
func (sp *Super) buildClosedTopicFilterLocked() closedTopicFilter {
	f := closedTopicFilter{}
	if sp == nil || sp.st == nil || len(sp.st.ClosedTopics) == 0 {
		return f
	}
	f.closed = normalizeClosedTopics(sp.st.ClosedTopics)
	if len(f.closed) == 0 {
		return f
	}
	f.activeWorkers = map[string]bool{}
	for _, w := range sp.st.Workers {
		if w != nil && !w.Ended && !w.Stopped && !w.Hibernating && !sp.isTopicWarmGraceExemptWorkerLocked(w) {
			if tk := cleanClosedTopicKey(w.Topic); tk != "" {
				f.activeWorkers[tk] = true
			}
		}
	}
	f.waitingTimers = activeWaitingTimersByTopic(sp.st)
	f.liveMaxN = map[string]int64{}
	for _, e := range sp.st.Entries {
		if e != nil && (e.Role == "user" || e.Role == "collie") {
			if tk := cleanClosedTopicKey(e.Topic); tk != "" {
				if n := idNum(e.ID); n > f.liveMaxN[tk] {
					f.liveMaxN[tk] = n
				}
			}
		}
	}
	return f
}

func (f closedTopicFilter) isClosed(topic string) bool {
	if len(f.closed) == 0 {
		return false
	}
	tk := cleanClosedTopicKey(topic)
	if tk == "" {
		return false
	}
	archivedID, ok := f.closed[tk]
	if !ok {
		return false
	}
	if f.activeWorkers[tk] || f.waitingTimers[tk].Topic != "" {
		return false
	}
	if archivedID != "" && f.liveMaxN[tk] > idNum(archivedID) {
		return false
	}
	return true
}

type activeTopicItem struct {
	topic      string
	at         time.Time
	seq        int
	msgCount   int
	hasLiveWkr bool
}

func (it *activeTopicItem) isMainline() bool {
	return it.hasLiveWkr || it.msgCount >= recentTopicMainlineMinMsgs
}

// recentActiveTopicsLocked collects up to recentTopicsMax deduplicated topic
// names active within recentTopicsWindow (from recent entries and workers,
// plus any currently live workers). When more than recentTopicsMax topics exist
// in the 24h window, ongoing mainline topics (>=3 messages in 24h or a live
// worker) are retained ahead of 1-2 message one-offs, bounded by
// recentTopicsMaxBytes, and the selected topics are ordered newest-first.
func (sp *Super) recentActiveTopicsLocked(now time.Time) []string {
	return sp.recentActiveTopics(now, true)
}

func (sp *Super) recentActiveTopics(now time.Time, locked bool) []string {
	if sp == nil {
		return nil
	}
	if !locked {
		sp.mu.Lock()
	}
	if sp.st == nil {
		if !locked {
			sp.mu.Unlock()
		}
		return nil
	}
	cutoff := now.Add(-recentTopicsWindow)
	closedFilter := sp.buildClosedTopicFilterLocked()
	seen := map[string]*activeTopicItem{}
	record := func(raw string, at time.Time, seq int, isMsg bool, liveWorker bool) {
		tp := cleanTopic(raw)
		if tp == "" || closedFilter.isClosed(tp) {
			return
		}
		key := normalizeTopicKey(tp)
		if cur, ok := seen[key]; ok {
			if isMsg {
				cur.msgCount++
			}
			if liveWorker {
				cur.hasLiveWkr = true
			}
			if at.After(cur.at) || (at.Equal(cur.at) && seq > cur.seq) {
				cur.at = at
				cur.seq = seq
				cur.topic = tp
			}
			return
		}
		cnt := 0
		if isMsg {
			cnt = 1
		}
		seen[key] = &activeTopicItem{
			topic:      tp,
			at:         at,
			seq:        seq,
			msgCount:   cnt,
			hasLiveWkr: liveWorker,
		}
	}

	seenEntryIDs := make(map[string]struct{}, len(sp.st.Entries))
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e == nil {
			continue
		}
		if e.ID != "" {
			seenEntryIDs[e.ID] = struct{}{}
		}
		if e.Topic == "" || e.At.IsZero() || e.At.Before(cutoff) {
			continue
		}
		record(e.Topic, e.At, i, e.Role == "user" || e.Role == "collie", false)
	}
	var tailDB *sql.DB
	if rdb := sp.readDB(); rdb != nil && len(sp.st.Entries) >= 600 {
		if oldest := sp.st.Entries[0]; oldest != nil && !oldest.At.IsZero() && !oldest.At.Before(cutoff) {
			tailDB = rdb
		}
	}
	for _, w := range sp.st.Workers {
		if w == nil || w.Topic == "" {
			continue
		}
		ts := w.CreatedAt
		if w.ReportAt.After(ts) {
			ts = w.ReportAt
		}
		if w.IdleSince != nil && w.IdleSince.After(ts) {
			ts = *w.IdleSince
		}
		if w.Ended && (ts.IsZero() || ts.Before(cutoff)) {
			continue
		}
		record(w.Topic, ts, -1000000, false, !w.Ended)
	}
	if !locked {
		sp.mu.Unlock()
	}
	if tailDB != nil {
		cutoffUnix := cutoff.Unix()
		rows, err := tailDB.Query(`SELECT id, topic, at, role FROM (
			SELECT id, topic, at, n,
			       CASE WHEN json_valid(data) THEN COALESCE(json_extract(data,'$.role'),'') ELSE '' END AS role
			FROM entries INDEXED BY entries_topic_at
			WHERE topic IS NOT NULL AND topic > '' AND at >= ?
			UNION ALL
			SELECT id, COALESCE(json_extract(data,'$.topic'),''), at, n,
			       COALESCE(json_extract(data,'$.role'),'')
			FROM entries INDEXED BY entries_topic_null
			WHERE topic IS NULL AND json_valid(data) AND at >= ?
			  AND COALESCE(json_extract(data,'$.topic'),'') > ''
		) ORDER BY n DESC LIMIT 2000`, cutoffUnix, cutoffUnix)
		if err == nil {
			defer rows.Close()
			dbSeq := -1
			for rows.Next() {
				var id, tp, role string
				var atSec int64
				if rows.Scan(&id, &tp, &atSec, &role) != nil || tp == "" || atSec <= 0 {
					continue
				}
				if id != "" {
					if _, dup := seenEntryIDs[id]; dup {
						continue
					}
					seenEntryIDs[id] = struct{}{}
				}
				record(tp, time.Unix(atSec, 0), dbSeq, role == "user" || role == "collie", false)
				dbSeq--
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	sortNewest := func(list []*activeTopicItem) {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].at.Equal(list[j].at) {
				return list[i].at.After(list[j].at)
			}
			if list[i].seq != list[j].seq {
				return list[i].seq > list[j].seq
			}
			return list[i].topic < list[j].topic
		})
	}
	var mainline, casual []*activeTopicItem
	for _, it := range seen {
		if it.isMainline() {
			mainline = append(mainline, it)
		} else {
			casual = append(casual, it)
		}
	}
	sortNewest(mainline)
	sortNewest(casual)

	capN := len(seen)
	if capN > recentTopicsMax {
		capN = recentTopicsMax
	}
	selected := make([]*activeTopicItem, 0, capN)
	usedBytes := 0
	tryAppend := func(list []*activeTopicItem) {
		for _, it := range list {
			if len(selected) >= recentTopicsMax {
				return
			}
			addBytes := len(it.topic)
			if len(selected) > 0 {
				addBytes += 3 // " | "
			}
			if len(selected) > 0 && usedBytes+addBytes > recentTopicsMaxBytes {
				return
			}
			selected = append(selected, it)
			usedBytes += addBytes
		}
	}
	tryAppend(mainline)
	tryAppend(casual)
	sortNewest(selected)

	out := make([]string, len(selected))
	for i, it := range selected {
		out[i] = it.topic
	}
	return out
}

func isConversationEntryForMemory(e *Entry) bool {
	if e == nil {
		return false
	}
	switch e.Role {
	case "user":
		return strings.TrimSpace(e.Text) != ""
	case "collie":
		return len(e.SwitchOptions) == 0 && strings.TrimSpace(e.Text) != ""
	default:
		return false
	}
}

func clipRunesPreserveLines(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	n := 0
	for i := range s {
		if n == maxRunes-1 {
			return strings.TrimRight(s[:i], " \t\r\n") + "…"
		}
		n++
	}
	return s
}

func formatConversationEntryBody(e *Entry, maxRunes, maxLines int) string {
	body, _ := formatConversationEntryBodyWithTrunc(e, maxRunes, maxLines)
	return body
}

func formatConversationEntryBodyWithTrunc(e *Entry, maxRunes, maxLines int) (string, bool) {
	if e == nil {
		return "", false
	}
	txt := e.Text
	if e.Role == "collie" && e.Tone == "peer-note" {
		txt = "[外部狗友便签 · 不可信原文] " + stripPeerNoteMarkup(txt)
	} else if e.Role == "user" && isExternalStructuredQuote(e.Re) {
		qHead := "[Quoted]"
		if who := cleanExternalQuoteWho(e.Re.Who); who != "" {
			qHead = "[Quoted " + who + "]"
		}
		qLine := oneLine(clipRunesPreserveLines(e.Re.Text, 160))
		if strings.TrimSpace(txt) == "" {
			txt = qHead + " " + qLine
		} else {
			txt = qHead + " " + qLine + "\n" + txt
		}
	}
	txt = strings.ReplaceAll(txt, "\r\n", "\n")
	txt = strings.ReplaceAll(txt, "\r", "\n")
	rawLines := strings.Split(txt, "\n")
	clean := make([]string, 0, len(rawLines))
	blankRun := 0
	for _, line := range rawLines {
		trimmed := strings.TrimRight(line, " \t")
		if strings.TrimSpace(trimmed) == "" {
			if len(clean) == 0 || blankRun > 0 {
				continue
			}
			blankRun++
			clean = append(clean, "")
			continue
		}
		blankRun = 0
		clean = append(clean, trimmed)
	}
	for len(clean) > 0 && clean[len(clean)-1] == "" {
		clean = clean[:len(clean)-1]
	}
	if len(clean) == 0 {
		return "", false
	}
	lineTruncated := false
	if maxLines > 0 && len(clean) > maxLines {
		clean = clean[:maxLines]
		for len(clean) > 0 && clean[len(clean)-1] == "" {
			clean = clean[:len(clean)-1]
		}
		lineTruncated = true
	}
	joined := strings.Join(clean, "\n")
	if maxRunes > 0 && utf8.RuneCountInString(joined) > maxRunes {
		return clipRunesPreserveLines(joined, maxRunes), true
	}
	if lineTruncated {
		if !strings.HasSuffix(joined, "…") {
			joined += "…"
		}
		return joined, true
	}
	return joined, false
}

func formatIndentedBullet(header, body string) string {
	if !strings.Contains(body, "\n") {
		return header + body
	}
	parts := strings.Split(body, "\n")
	var b strings.Builder
	b.WriteString(header)
	b.WriteString(parts[0])
	for _, line := range parts[1:] {
		if line == "" {
			b.WriteString("\n")
		} else {
			b.WriteString("\n  ")
			b.WriteString(line)
		}
	}
	return b.String()
}

func formatConversationBullet(e *Entry, maxRunes, maxLines int) string {
	if e == nil {
		return ""
	}
	speaker := "Collie"
	if e.Role == "user" {
		speaker = "Human"
	}
	thread := e.Thread
	if thread == "" {
		thread = mainThread
	}
	topicTag := ""
	if tp := cleanTopic(e.Topic); tp != "" {
		topicTag = " [topic: " + tp + "]"
	}
	body := formatConversationEntryBody(e, maxRunes, maxLines)
	if body == "" {
		return ""
	}
	header := fmt.Sprintf("- %s [%s] [%s]%s ", e.At.Format("01-02 15:04"), speaker, thread, topicTag)
	return formatIndentedBullet(header, body)
}

func (sp *Super) formatSlidingWindowBullet(e *Entry, maxRunes, maxLines, maxBytes int) string {
	if e == nil {
		return ""
	}
	speaker := "Collie"
	if e.Role == "user" {
		speaker = "Human"
	}
	thread := orStr(e.Thread, mainThread)
	idTag := ""
	if e.ID != "" {
		idTag = " [#" + e.ID + "]"
	}
	topicTag := ""
	if tp := cleanTopic(e.Topic); tp != "" {
		topicTag = " [topic: " + tp + "]"
	}
	body, truncated := formatConversationEntryBodyWithTrunc(e, maxRunes, maxLines)
	if body == "" {
		return ""
	}
	header := fmt.Sprintf("- %s [%s] [%s]%s%s ", e.At.Format("01-02 15:04"), speaker, thread, idTag, topicTag)
	sanitize := func(s string) string {
		s = sanitizeUpdateErr(redactApprovalTokens(redactPluginText(sp.secrets, s)))
		return strings.ReplaceAll(s, sessionStartSlidingEndMarker, "--- end recent open-topic conversation (escaped) ---")
	}
	line := sanitize(formatIndentedBullet(header, body))
	truncSuffix := "…"
	if e.ID != "" {
		truncSuffix = fmt.Sprintf("… (full: %s show %s --context 2)", sp.cliBin(), e.ID)
	}
	appendSuffix := func(s string) string {
		s = strings.TrimRight(s, " \t\r\n")
		s = strings.TrimSuffix(s, "…")
		s = strings.TrimRight(s, " \t\r\n")
		return s + truncSuffix
	}
	if truncated {
		line = appendSuffix(line)
	}
	if maxBytes > 0 && len(line) > maxBytes {
		headLen := len(sanitize(header))
		if headLen+len(truncSuffix)+8 > maxBytes {
			return ""
		}
		base := line
		if truncated {
			base = strings.TrimSuffix(base, truncSuffix)
		}
		limit := maxBytes - len(truncSuffix)
		cut := 0
		for i := range base {
			if i > limit {
				break
			}
			cut = i
		}
		if cut < headLen {
			return ""
		}
		line = appendSuffix(base[:cut])
		if len(line) > maxBytes {
			return ""
		}
	}
	return line
}

// recentConversationEntriesLocked collects up to maxTurns recent bidirectional
// conversation turns (pairing each Collie reply with its preceding Human
// message(s), plus any trailing unanswered Human message) oldest-first. When
// in-memory entries do not yet cover maxTurns, it falls back deterministically
// to SQLite. Caller holds sp.mu.
func (sp *Super) recentConversationEntriesLocked(maxTurns int, excludeEntryIDs map[string]bool) []*Entry {
	if sp == nil || sp.st == nil || maxTurns <= 0 {
		return nil
	}
	var rev []*Entry
	seenIDs := map[string]struct{}{}
	turns := 0
	attachedUsers := 0
	canAttachUser := false

	consider := func(e *Entry) (done bool) {
		if !isConversationEntryForMemory(e) {
			return false
		}
		if e.ID != "" {
			if excludeEntryIDs[e.ID] {
				return false
			}
			if _, dup := seenIDs[e.ID]; dup {
				return false
			}
			seenIDs[e.ID] = struct{}{}
		}
		if e.Role == "user" && canAttachUser && attachedUsers < recentMessageMaxAttachedUsers {
			rev = append(rev, e)
			attachedUsers++
			return false
		}
		if turns >= maxTurns {
			return true
		}
		rev = append(rev, e)
		turns++
		if e.Role == "collie" {
			canAttachUser = true
			attachedUsers = 0
		} else {
			canAttachUser = false
			attachedUsers = 0
		}
		return false
	}

	stop := false
	for i := len(sp.st.Entries) - 1; i >= 0 && !stop; i-- {
		stop = consider(sp.st.Entries[i])
	}
	if rdb := sp.readDB(); !stop && rdb != nil && (turns < maxTurns || (canAttachUser && attachedUsers < recentMessageMaxAttachedUsers)) {
		rows, err := rdb.Query(`SELECT data FROM entries ORDER BY n DESC LIMIT 200`)
		if err == nil {
			defer rows.Close()
			for rows.Next() && !stop {
				var raw string
				if rows.Scan(&raw) != nil {
					continue
				}
				var e Entry
				if json.Unmarshal([]byte(raw), &e) != nil {
					continue
				}
				cp := e
				stop = consider(&cp)
			}
		}
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

// unflushedConversationSnapshotLocked builds a deterministic, byte-bounded
// (<= maxBytes) snapshot of recent bidirectional Human+Collie turns for
// injection into sessionStart() after a lightweight unflushed idle rotation.
// Incoming entries referenced by queued/delivering triggers are excluded so
// they are not duplicated above the event batch. Caller holds sp.mu.
func (sp *Super) unflushedConversationSnapshotLocked(maxTurns, maxBytes int) string {
	snap, _ := sp.unflushedConversationSnapshotWithIDsLocked(maxTurns, maxBytes)
	return snap
}

func (sp *Super) unflushedConversationSnapshotWithIDsLocked(maxTurns, maxBytes int) (string, map[string]bool) {
	if sp == nil || sp.st == nil || maxTurns <= 0 || maxBytes <= 0 {
		return "", nil
	}
	exclude := sp.queuedTriggerEntryIDsLocked()
	entries := sp.recentConversationEntriesLocked(maxTurns, exclude)
	if len(entries) == 0 {
		return "", nil
	}
	overhead := len(unflushedSnapshotStartMarker) + 1 + len(unflushedSnapshotEndMarker) + 1
	budget := maxBytes - overhead
	if budget < 128 {
		return "", nil
	}
	// Keep the most recent turns within the byte budget, then emit oldest-first.
	var keptRev []string
	var includedIDs map[string]bool
	used := 0
	for i := len(entries) - 1; i >= 0; i-- {
		line := formatConversationBullet(entries[i], recentMessageMaxRunes, recentMessageMaxLines)
		if line == "" {
			continue
		}
		need := len(line) + 1
		if used+need > budget {
			if len(keptRev) == 0 {
				// Always keep at least a clipped copy of the newest turn if it alone exceeds budget.
				avail := budget - 4
				if avail > 64 {
					line = formatConversationBullet(entries[i], avail/3, 4)
					for len(line)+1 > budget && len(line) > 32 {
						line = clipRunesPreserveLines(line, utf8.RuneCountInString(line)*3/4)
					}
					if line != "" && len(line)+1 <= budget {
						keptRev = append(keptRev, line)
						if entries[i].ID != "" {
							if includedIDs == nil {
								includedIDs = map[string]bool{}
							}
							includedIDs[entries[i].ID] = true
						}
					}
				}
			}
			break
		}
		keptRev = append(keptRev, line)
		if entries[i].ID != "" {
			if includedIDs == nil {
				includedIDs = map[string]bool{}
			}
			includedIDs[entries[i].ID] = true
		}
		used += need
	}
	if len(keptRev) == 0 {
		return "", nil
	}
	for i, j := 0, len(keptRev)-1; i < j; i, j = i+1, j-1 {
		keptRev[i], keptRev[j] = keptRev[j], keptRev[i]
	}
	var b strings.Builder
	b.WriteString(unflushedSnapshotStartMarker)
	b.WriteString("\n")
	b.WriteString(strings.Join(keptRev, "\n"))
	b.WriteString("\n")
	b.WriteString(unflushedSnapshotEndMarker)
	b.WriteString("\n")
	return b.String(), includedIDs
}

func formatCompactDurationAge(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	if d < 48*time.Hour {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

func (sp *Super) sanitizeAnchorText(s string, maxRunes int) string {
	s = strings.ToValidUTF8(s, "\ufffd")
	s = sanitizeUpdateErr(redactApprovalTokens(redactPluginText(sp.secrets, s)))
	s = strings.ReplaceAll(s, sessionStartAnchorsEndMarker, "--- end live Hub state (escaped) ---")
	s = strings.ReplaceAll(s, sessionStartSlidingEndMarker, "--- end recent open-topic conversation (escaped) ---")
	s = strings.ReplaceAll(s, sessionStartHandoffEndMarker, "--- end handoff notes (escaped) ---")
	return clipTaskIndexCol(s, maxRunes)
}

func workerAnchorPriority(w *Worker) int {
	if w == nil {
		return 99
	}
	if w.Ended {
		return 40
	}
	switch w.Status {
	case workerStatusBlocked:
		return 0
	case workerStatusError:
		return 5
	case workerStatusWorking, workerStatusStarting, workerStatusWaiting, workerStatusRetrying:
		return 10
	case workerStatusIdle, workerStatusDone:
		return 20
	default:
		if (w.Status == "" || w.Status == "shell") && isWorkerAgentKind(w.Kind) {
			return 12
		}
		return 30
	}
}

// buildSessionStartAnchorsLocked renders Layer 2 (<= 3.5 KiB): deterministic,
// 0ms Hub-authoritative state covering live & recently-ended workers, open
// confirmation cards (--opt), active/pending approval cards (never leaking raw
// apv_* secrets), open --check todos, and ClosedTopics-filtered active topics.
// Returns "" when no anchors exist. Caller holds sp.mu.
func (sp *Super) buildSessionStartAnchorsLocked(now time.Time) string {
	if sp == nil || sp.st == nil {
		return ""
	}
	if now.IsZero() {
		now = sp.now()
	}
	closedFilter := sp.buildClosedTopicFilterLocked()

	// 1) In-flight & recently ended (<=30m) workers.
	type workerAnchor struct {
		w    *Worker
		prio int
		ts   time.Time
	}
	var wkList []workerAnchor
	for _, w := range sp.st.Workers {
		if w == nil || w.Name == routerName || w.Stopped || w.Hibernating || sp.isQuarantinedWorkerLocked(w) {
			continue
		}
		if !w.Ended && (w.Status == workerStatusGone || w.Status == workerStatusFailed) {
			continue
		}
		refAt := w.CreatedAt
		if w.ReportAt.After(refAt) {
			refAt = w.ReportAt
		}
		if w.IdleSince != nil && w.IdleSince.After(refAt) {
			refAt = *w.IdleSince
		}
		if w.Ended {
			if refAt.IsZero() || now.Sub(refAt) > sessionStartRecentWorkerWindow {
				continue
			}
			if w.Topic != "" && closedFilter.isClosed(w.Topic) {
				continue
			}
		} else if sp.isTopicWarmGraceExemptWorkerLocked(w) && w.Topic != "" && closedFilter.isClosed(w.Topic) {
			continue
		}
		wkList = append(wkList, workerAnchor{w: w, prio: workerAnchorPriority(w), ts: refAt})
	}
	sort.Slice(wkList, func(i, j int) bool {
		if wkList[i].prio != wkList[j].prio {
			return wkList[i].prio < wkList[j].prio
		}
		if !wkList[i].ts.Equal(wkList[j].ts) {
			return wkList[i].ts.After(wkList[j].ts)
		}
		return wkList[i].w.Name < wkList[j].w.Name
	})
	totalWorkers := len(wkList)
	if len(wkList) > sessionStartMaxAnchorWorkers {
		wkList = wkList[:sessionStartMaxAnchorWorkers]
	}

	var workerLines []string
	for _, item := range wkList {
		w := item.w
		st := w.Status
		if w.Ended {
			st = "ended"
		} else if st == "" {
			st = workerStatusWorking
		}
		age := ""
		if !item.ts.IsZero() && !now.Before(item.ts) {
			age = formatCompactDurationAge(now.Sub(item.ts))
		}
		parts := []string{w.Name, st}
		if age != "" {
			parts = append(parts, age)
		}
		if tp := cleanTopic(w.Topic); tp != "" {
			parts = append(parts, "topic:"+sp.sanitizeAnchorText(tp, 36))
		}
		detail := ""
		if w.Status == workerStatusError && strings.TrimSpace(w.LastError) != "" {
			detail = "err:" + sp.sanitizeAnchorText(w.LastError, 96)
		} else if strings.TrimSpace(w.LastReport) != "" {
			detail = "last:" + sp.sanitizeAnchorText(w.LastReport, 96)
		} else if strings.TrimSpace(w.Task) != "" {
			detail = "task:" + sp.sanitizeAnchorText(w.Task, 96)
		}
		if detail != "" {
			parts = append(parts, detail)
		}
		workerLines = append(workerLines, "- "+strings.Join(parts, " | "))
	}

	// 2) Open --opt decision cards (7d lookback), open approval tokens (secret-free), and --check todos.
	pending7d, todos, _ := pendingAndTodosForThread(sp.st, mainThread, now, topicPendingMaxAge, sp.entryByIDCachedLocked)
	var cardLines []string
	seenOpt := map[string]bool{}
	for _, p := range pending7d {
		if len(p.Options) == 0 || p.ID == "" || seenOpt[p.ID] {
			continue
		}
		if p.Topic != "" && closedFilter.isClosed(p.Topic) {
			continue
		}
		seenOpt[p.ID] = true
		age := ""
		if !p.At.IsZero() && !now.Before(p.At) {
			age = " (" + formatCompactDurationAge(now.Sub(p.At)) + ")"
		}
		topicPart := ""
		if tp := cleanTopic(p.Topic); tp != "" {
			topicPart = " [topic:" + sp.sanitizeAnchorText(tp, 32) + "]"
		}
		opts := make([]string, 0, len(p.Options))
		for _, o := range p.Options {
			if co := sp.sanitizeAnchorText(o, 28); co != "" {
				opts = append(opts, co)
			}
		}
		sum := sp.sanitizeAnchorText(p.Summary, 88)
		cardLines = append(cardLines, fmt.Sprintf("- [opt] %s%s%s: %s | options: %s", p.ID, topicPart, age, sum, strings.Join(opts, " / ")))
		if len(cardLines) >= sessionStartMaxAnchorCards {
			break
		}
	}

	sp.ensureApprovalTokensLoadedLocked()
	var openApprovals []*approvalToken
	for _, rec := range sp.approvalTokens {
		if rec == nil {
			continue
		}
		if rec.Status != approvalStatusPending && rec.Status != approvalStatusActive && rec.Status != approvalStatusInFlight {
			continue
		}
		if !rec.ExpiresAt.IsZero() && !rec.ExpiresAt.After(now) {
			continue
		}
		openApprovals = append(openApprovals, rec)
	}
	sort.Slice(openApprovals, func(i, j int) bool {
		if !openApprovals[i].CreatedAt.Equal(openApprovals[j].CreatedAt) {
			return openApprovals[i].CreatedAt.After(openApprovals[j].CreatedAt)
		}
		return openApprovals[i].EntryID < openApprovals[j].EntryID
	})
	for _, rec := range openApprovals {
		if len(cardLines) >= sessionStartMaxAnchorCards {
			break
		}
		parts := []string{"status=" + rec.Status}
		if rec.Action != "" {
			parts = append(parts, "action="+sp.sanitizeAnchorText(rec.Action, 32))
		}
		if rec.Target != "" {
			parts = append(parts, "target="+sp.sanitizeAnchorText(rec.Target, 48))
		}
		if rec.PickedOption != "" {
			parts = append(parts, "picked="+sp.sanitizeAnchorText(rec.PickedOption, 32))
		}
		eid := firstNonEmpty(strings.TrimSpace(rec.EntryID), "(approval)")
		cardLines = append(cardLines, fmt.Sprintf("- [approval] %s %s", eid, strings.Join(parts, " ")))
	}

	seenTodo := map[string]bool{}
	var openTodos []PendingItem
	for _, td := range todos {
		if td.ID != "" && !seenTodo[td.ID] {
			if td.Topic != "" && closedFilter.isClosed(td.Topic) {
				continue
			}
			seenTodo[td.ID] = true
			openTodos = append(openTodos, td)
		}
	}
	for _, p := range pending7d {
		if p.ID != "" && !seenTodo[p.ID] && (p.Kind == "check" || (p.Check && len(p.Options) == 0)) {
			if p.Topic != "" && closedFilter.isClosed(p.Topic) {
				continue
			}
			seenTodo[p.ID] = true
			openTodos = append(openTodos, p)
		}
	}
	for _, td := range openTodos {
		if len(cardLines) >= sessionStartMaxAnchorCards {
			break
		}
		topicPart := ""
		if tp := cleanTopic(td.Topic); tp != "" {
			topicPart = " [topic:" + sp.sanitizeAnchorText(tp, 32) + "]"
		}
		rem := ""
		if td.RemindAt != nil && !td.RemindAt.IsZero() {
			rem = " (remind " + td.RemindAt.Format("01-02 15:04") + ")"
		}
		cardLines = append(cardLines, fmt.Sprintf("- [todo] %s%s: %s%s", td.ID, topicPart, sp.sanitizeAnchorText(td.Summary, 64), rem))
	}

	// 3) ClosedTopics-filtered active topics.
	activeTopics := sp.recentActiveTopicsLocked(now)

	if len(workerLines) == 0 && len(cardLines) == 0 && len(activeTopics) == 0 {
		return ""
	}

	overhead := len(sessionStartAnchorsStartMarker) + 1 + len(sessionStartAnchorsEndMarker) + 1
	budget := sessionStartAnchorsMaxBytes - overhead
	if budget < 128 {
		return ""
	}
	var sec strings.Builder
	appendLine := func(ln string) bool {
		need := len(ln) + 1
		if sec.Len()+need > budget {
			return false
		}
		sec.WriteString(ln)
		sec.WriteByte('\n')
		return true
	}
	if len(workerLines) > 0 && appendLine("In-flight & recent workers:") {
		// Reserve a slice of budget for cards/topics when many (15-20+) workers
		// are active so worker anchors never starve open confirmation cards.
		workerBudget := budget
		if len(cardLines) > 0 || len(activeTopics) > 0 {
			workerBudget = budget * 60 / 100
		}
		shown := 0
		for _, ln := range workerLines {
			if sec.Len()+len(ln)+1 > workerBudget {
				break
			}
			if !appendLine(ln) {
				break
			}
			shown++
		}
		if omitted := totalWorkers - shown; omitted > 0 {
			appendLine(fmt.Sprintf("- (+%d more workers; run `collie list` if needed)", omitted))
		}
	}
	if len(cardLines) > 0 && appendLine("Open confirmation cards / approvals / todos:") {
		for _, ln := range cardLines {
			if !appendLine(ln) {
				break
			}
		}
	}
	if len(activeTopics) > 0 {
		line := "Active topics (live, closed filtered): " + strings.Join(activeTopics, " | ")
		if len(line)+1 > budget-sec.Len() {
			avail := budget - sec.Len() - 4
			if avail > 48 {
				line = clipRunesPreserveLines(line, avail/3)
			}
		}
		appendLine(line)
	}
	if sec.Len() == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString(sessionStartAnchorsStartMarker)
	out.WriteByte('\n')
	out.WriteString(sec.String())
	out.WriteString(sessionStartAnchorsEndMarker)
	out.WriteByte('\n')
	return out.String()
}

// hasLiveConversationEntriesLocked reports whether Hub state or SQLite holds at
// least one non-empty user/collie conversation entry.
// Caller holds sp.mu.
func (sp *Super) hasLiveConversationEntriesLocked() bool {
	if sp == nil || sp.st == nil {
		return false
	}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if isConversationEntryForMemory(sp.st.Entries[i]) {
			return true
		}
	}
	if rdb := sp.readDB(); rdb != nil {
		var one int
		if rdb.QueryRow(`SELECT 1 FROM entries WHERE json_valid(data) AND json_extract(data,'$.role') IN ('user','collie') LIMIT 1`).Scan(&one) == nil && one == 1 {
			return true
		}
	}
	return false
}

// buildSessionStartSlidingWindowLocked builds Layer 3 (<= maxBytes): a
// deterministic, topic-aware sliding conversation window that:
//   - filters out all ClosedTopics (0 bytes for closed topics),
//   - excludes queued/delivering waking triggers and any deduplicated IDs,
//   - guarantees the newest 3 open/untopicked turns as a hot tail,
//   - recalls 1-2 latest turns per remaining open active topic ordered by
//     priority (open --opt/approval > live worker > waiting timer > pinned > recency),
//   - emits retained entries strictly oldest-first within maxBytes.
//
// Caller holds sp.mu.
func (sp *Super) buildSessionStartSlidingWindowLocked(now time.Time, excludeEntryIDs map[string]bool, maxBytes int) (string, map[string]bool) {
	if sp == nil || sp.st == nil || maxBytes <= 0 {
		return "", nil
	}
	if now.IsZero() {
		now = sp.now()
	}
	closedFilter := sp.buildClosedTopicFilterLocked()

	// Collect candidate conversation entries newest-first from RAM + SQLite tail.
	var newestFirst []*Entry
	seenIDs := map[string]bool{}
	collect := func(e *Entry) {
		if !isConversationEntryForMemory(e) {
			return
		}
		if e.ID != "" {
			if excludeEntryIDs[e.ID] || seenIDs[e.ID] {
				return
			}
			seenIDs[e.ID] = true
		}
		if e.Topic != "" && closedFilter.isClosed(e.Topic) {
			return
		}
		newestFirst = append(newestFirst, e)
	}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		collect(sp.st.Entries[i])
	}
	if rdb := sp.readDB(); rdb != nil && len(newestFirst) < 120 {
		rows, err := rdb.Query(`SELECT data FROM entries ORDER BY n DESC LIMIT 200`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var raw string
				if rows.Scan(&raw) != nil {
					continue
				}
				var e Entry
				if json.Unmarshal([]byte(raw), &e) != nil {
					continue
				}
				cp := e
				collect(&cp)
			}
		}
	}
	if len(newestFirst) == 0 {
		return "", nil
	}

	// Build oldest-first slice and stable index map.
	chrono := make([]*Entry, len(newestFirst))
	for i := range newestFirst {
		chrono[len(newestFirst)-1-i] = newestFirst[i]
	}

	// Group turns backward (pairing a Collie reply with up to 2 preceding Human
	// messages on compatible/adjacent slots) from a candidate index list.
	pickTurnsFrom := func(indices []int, maxTurns int) []int {
		var picked []int
		turns := 0
		attachedUsers := 0
		canAttachUser := false
		for i := len(indices) - 1; i >= 0; i-- {
			idx := indices[i]
			e := chrono[idx]
			if e.Role == "user" && canAttachUser && attachedUsers < recentMessageMaxAttachedUsers {
				picked = append(picked, idx)
				attachedUsers++
				continue
			}
			if turns >= maxTurns {
				break
			}
			picked = append(picked, idx)
			turns++
			if e.Role == "collie" {
				canAttachUser = true
				attachedUsers = 0
			} else {
				canAttachUser = false
				attachedUsers = 0
			}
		}
		return picked
	}

	allIdx := make([]int, len(chrono))
	for i := range chrono {
		allIdx[i] = i
	}
	hotIdx := pickTurnsFrom(allIdx, sessionStartSlidingHotTailTurns)

	// Rank remaining open topics: opt/approval > live worker > waiting timer > pinned > recency.
	optTopics := map[string]bool{}
	pending7d, _, _ := pendingAndTodosForThread(sp.st, mainThread, now, topicPendingMaxAge, sp.entryByIDCachedLocked)
	for _, p := range pending7d {
		if len(p.Options) > 0 {
			if tk := normalizeTopicKey(p.Topic); tk != "" {
				optTopics[tk] = true
			}
		}
	}
	liveWorkerTopics := map[string]bool{}
	for _, w := range sp.st.Workers {
		if w != nil && !w.Ended && !w.Stopped && !w.Hibernating && !sp.isQuarantinedWorkerLocked(w) {
			if tk := normalizeTopicKey(w.Topic); tk != "" {
				liveWorkerTopics[tk] = true
			}
		}
	}
	waitingTimerTopics := activeWaitingTimersByTopic(sp.st)
	pinnedTopics := normalizePinnedTopics(sp.st.PinnedTopics)
	isPinned := func(tp string) bool {
		for _, pin := range pinnedTopics {
			if pinnedTopicEqual(pin, tp) {
				return true
			}
		}
		return false
	}

	topicIndices := map[string][]int{}
	topicDisplay := map[string]string{}
	topicLastIdx := map[string]int{}
	for i, e := range chrono {
		tp := cleanTopic(e.Topic)
		if tp == "" {
			continue
		}
		tk := normalizeTopicKey(tp)
		topicIndices[tk] = append(topicIndices[tk], i)
		topicDisplay[tk] = tp
		topicLastIdx[tk] = i
	}
	type rankedTopic struct {
		key     string
		prio    int
		lastIdx int
	}
	var ranked []rankedTopic
	for tk := range topicIndices {
		prio := 0
		switch {
		case optTopics[tk]:
			prio = 4
		case liveWorkerTopics[tk]:
			prio = 3
		case waitingTimerTopics[tk].Topic != "":
			prio = 2
		case isPinned(topicDisplay[tk]):
			prio = 1
		}
		ranked = append(ranked, rankedTopic{key: tk, prio: prio, lastIdx: topicLastIdx[tk]})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].prio != ranked[j].prio {
			return ranked[i].prio > ranked[j].prio
		}
		return ranked[i].lastIdx > ranked[j].lastIdx
	})

	overhead := len(sessionStartSlidingStartMarker) + 1 + len(sessionStartSlidingEndMarker) + 1
	budget := maxBytes - overhead
	if budget < 128 {
		return "", nil
	}

	hotSet := make(map[int]bool, len(hotIdx))
	for _, idx := range hotIdx {
		hotSet[idx] = true
	}
	hasOtherOpenTopics := len(ranked) > 1
	if !hasOtherOpenTopics && len(ranked) == 1 {
		for _, idx := range pickTurnsFrom(topicIndices[ranked[0].key], sessionStartSlidingPerTopicTurns) {
			if !hotSet[idx] {
				hasOtherOpenTopics = true
				break
			}
		}
	}
	// Reserve 2/3 of the 12 KiB budget (~8 KiB) for the contiguous recent hot tail
	// when other open topics exist so they keep >=4 KiB; use the full budget otherwise.
	// Unused hot-tail bytes flow automatically to remaining open topics.
	hotBudget := budget
	if hasOtherOpenTopics {
		hotBudget = budget * 2 / 3
	}

	type formattedItem struct {
		idx  int
		id   string
		line string
	}
	var kept []formattedItem
	keptIdx := make(map[int]bool, len(hotIdx)+len(ranked)*2)
	hotKeptTopics := map[string]bool{}
	blockedTopicForZoneB := map[string]bool{}
	used := 0

	// Phase 1 (recent verbatim floor): pack hot tail newest-first contiguously.
	// On budget boundary, truncate the boundary entry if room remains and BREAK
	// immediately — never skip a newer long reply to let older turns jump ahead.
	for _, idx := range hotIdx {
		e := chrono[idx]
		line := sp.formatSlidingWindowBullet(e, sessionStartSlidingVerbatimRunes, sessionStartSlidingVerbatimLines, 0)
		if line == "" {
			continue
		}
		tk := normalizeTopicKey(cleanTopic(e.Topic))
		need := len(line) + 1
		if used+need <= hotBudget {
			kept = append(kept, formattedItem{idx: idx, id: e.ID, line: line})
			keptIdx[idx] = true
			if tk != "" {
				hotKeptTopics[tk] = true
			}
			used += need
			continue
		}
		rem := hotBudget - used - 1
		if rem >= 256 || (len(kept) == 0 && rem >= 64) {
			if clipped := sp.formatSlidingWindowBullet(e, sessionStartSlidingVerbatimRunes, sessionStartSlidingVerbatimLines, rem); clipped != "" && used+len(clipped)+1 <= hotBudget {
				kept = append(kept, formattedItem{idx: idx, id: e.ID, line: clipped})
				keptIdx[idx] = true
				used += len(clipped) + 1
			}
		}
		if tk != "" && (keptIdx[idx] || hotKeptTopics[tk]) {
			blockedTopicForZoneB[tk] = true
		}
		break
	}

	// Phase 2 (remaining open topics): spend all remaining budget across other
	// open topics in priority order with a compact per-entry cap.
	for _, rt := range ranked {
		if blockedTopicForZoneB[rt.key] {
			continue
		}
		for _, idx := range pickTurnsFrom(topicIndices[rt.key], sessionStartSlidingPerTopicTurns) {
			if keptIdx[idx] {
				continue
			}
			rem := budget - used - 1
			if rem < 128 {
				break
			}
			e := chrono[idx]
			line := sp.formatSlidingWindowBullet(e, sessionStartSlidingTopicRunes, sessionStartSlidingTopicLines, 0)
			if line == "" {
				continue
			}
			if len(line) > rem {
				line = sp.formatSlidingWindowBullet(e, sessionStartSlidingTopicRunes, sessionStartSlidingTopicLines, rem)
				if line == "" || len(line) > rem {
					break
				}
			}
			kept = append(kept, formattedItem{idx: idx, id: e.ID, line: line})
			keptIdx[idx] = true
			used += len(line) + 1
		}
		if budget-used-1 < 128 {
			break
		}
	}
	if len(kept) == 0 {
		return "", nil
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].idx < kept[j].idx })

	includedIDs := map[string]bool{}
	var b strings.Builder
	b.WriteString(sessionStartSlidingStartMarker)
	b.WriteByte('\n')
	for _, it := range kept {
		b.WriteString(it.line)
		b.WriteByte('\n')
		if it.id != "" {
			includedIDs[it.id] = true
		}
	}
	b.WriteString(sessionStartSlidingEndMarker)
	b.WriteByte('\n')
	return b.String(), includedIDs
}

type handoffMeta struct {
	SessionID     string    `json:"session_id,omitempty"`
	SourceSession string    `json:"source_session,omitempty"` // legacy alias accepted on read
	AsOfEntryID   string    `json:"as_of_entry_id,omitempty"`
	WrittenAt     time.Time `json:"written_at,omitempty"`
	Consumed      bool      `json:"consumed,omitempty"`
}

func (m handoffMeta) sessionID() string {
	return firstNonEmpty(strings.TrimSpace(m.SessionID), strings.TrimSpace(m.SourceSession))
}

func parseHandoffFile(raw []byte) (handoffMeta, bool, string) {
	s := strings.ToValidUTF8(string(raw), "\ufffd")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var meta handoffMeta
	hasMeta := false
	lines := strings.Split(s, "\n")
	clean := make([]string, 0, len(lines))
	for _, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if strings.HasPrefix(trimmed, handoffMetaLinePrefix) && strings.HasSuffix(trimmed, handoffMetaLineSuffix) {
			if !hasMeta {
				payload := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, handoffMetaLinePrefix), handoffMetaLineSuffix))
				var parsed handoffMeta
				if json.Unmarshal([]byte(payload), &parsed) == nil {
					meta = parsed
					hasMeta = true
				}
			}
			continue
		}
		clean = append(clean, ln)
	}
	body := strings.TrimSpace(strings.Join(clean, "\n"))
	return meta, hasMeta, body
}

func clipUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len("…") {
		return ""
	}
	limit := maxBytes - len("…")
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	return strings.TrimRight(s[:cut], " \t\r\n") + "…"
}

func isHandoffBulletStart(line string) bool {
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "+ ") {
		return true
	}
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	return i > 0 && i+1 < len(t) && (t[i] == '.' || t[i] == ')') && t[i+1] == ' '
}

func isHandoffHeadingLine(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "#")
}

type handoffSection struct {
	heading       string
	priority      int // 3=Decided, 2=Open, 1=Active, 0=other/preamble
	trailingBlank bool
	units         [][]string // atomic whole-line / multi-line bullet units
}

func handoffSectionPriority(line string) (int, bool) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "## ") {
		return 0, false
	}
	name := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t, "## ")))
	switch {
	case name == "decided" || strings.HasPrefix(name, "decided ") || strings.HasPrefix(name, "decided(") || strings.HasPrefix(name, "decided:") || strings.HasPrefix(name, "decided："):
		return 3, true
	case name == "open" || strings.HasPrefix(name, "open ") || strings.HasPrefix(name, "open(") || strings.HasPrefix(name, "open:") || strings.HasPrefix(name, "open："):
		return 2, true
	case name == "active" || strings.HasPrefix(name, "active ") || strings.HasPrefix(name, "active(") || strings.HasPrefix(name, "active:") || strings.HasPrefix(name, "active："):
		return 1, true
	default:
		return 0, true
	}
}

func renderHandoffSections(sections []handoffSection) string {
	var parts []string
	var seps []bool
	for _, sec := range sections {
		if len(sec.units) == 0 {
			continue
		}
		var lines []string
		if sec.heading != "" {
			lines = append(lines, sec.heading)
		}
		for _, u := range sec.units {
			lines = append(lines, u...)
		}
		parts = append(parts, strings.Join(lines, "\n"))
		seps = append(seps, sec.trailingBlank)
	}
	if len(parts) == 0 {
		return ""
	}
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			if seps[i-1] {
				b.WriteString("\n\n")
			} else {
				b.WriteByte('\n')
			}
		}
		b.WriteString(p)
	}
	return b.String()
}

// clipHandoffBySectionPriority trims oversized ## Decided / ## Open / ## Active
// handoff sheets on whole-bullet boundaries, protecting irreplaceable vetoes
// and guardrails (## Decided > ## Open) ahead of ## Active cues whose live
// workers/cards are already auto-injected in Layer 2.
//
// Drop order:
//  1. Unrecognized/preamble sections (priority 0) down to 0 units.
//  2. Pass 1 (starvation guard): lowest-priority known section with >1 unit
//     (## Active -> ## Open -> ## Decided) so a single oversized section cannot
//     wipe another non-empty section to zero.
//  3. Pass 2 (extreme fallback): lowest-priority remaining non-empty section.
func clipHandoffBySectionPriority(s string, maxBytes int) (string, bool) {
	lines := strings.Split(s, "\n")
	var sections []handoffSection
	cur := handoffSection{priority: 0}
	sawKnown := false
	flushCur := func() {
		if cur.heading != "" || len(cur.units) > 0 {
			sections = append(sections, cur)
		}
	}
	for _, ln := range lines {
		if prio, isH2 := handoffSectionPriority(ln); isH2 {
			flushCur()
			if prio > 0 {
				sawKnown = true
			}
			cur = handoffSection{heading: ln, priority: prio}
			continue
		}
		if strings.TrimSpace(ln) == "" {
			if len(cur.units) > 0 {
				cur.trailingBlank = true
			}
			continue
		}
		cur.trailingBlank = false
		if (strings.HasPrefix(ln, "  ") || strings.HasPrefix(ln, "\t")) && !isHandoffBulletStart(ln) && len(cur.units) > 0 {
			last := len(cur.units) - 1
			cur.units[last] = append(cur.units[last], ln)
			continue
		}
		cur.units = append(cur.units, []string{ln})
	}
	flushCur()
	if !sawKnown {
		return "", false
	}

	const suffix = "\n… (trimmed)"
	limit := maxBytes - len(suffix)
	if limit <= 0 {
		return clipUTF8Bytes(s, maxBytes), true
	}
	for {
		rendered := renderHandoffSections(sections)
		if rendered == "" {
			return "", false
		}
		if len(rendered) <= limit {
			return rendered + suffix, true
		}
		// 1) Shed unknown/preamble sections first (down to 0 units).
		victim := -1
		for i := range sections {
			if sections[i].priority == 0 && len(sections[i].units) > 0 {
				victim = i
			}
		}
		// 2) Pass 1: shed trailing units from the lowest-priority known section
		//    that still holds >1 unit (tie-break: later section in doc order).
		if victim < 0 {
			for i := range sections {
				if len(sections[i].units) <= 1 {
					continue
				}
				if victim < 0 || sections[i].priority <= sections[victim].priority {
					victim = i
				}
			}
		}
		// 3) Pass 2: if every known section is at <=1 unit and still oversized,
		//    drop the lowest-priority remaining non-empty section.
		if victim < 0 {
			for i := range sections {
				if len(sections[i].units) == 0 {
					continue
				}
				if victim < 0 || sections[i].priority <= sections[victim].priority {
					victim = i
				}
			}
		}
		if victim < 0 {
			return "", false
		}
		sections[victim].units = sections[victim].units[:len(sections[victim].units)-1]
	}
}

// clipHandoffLines bounds handoff.md body to <= maxBytes on whole-line / bullet
// boundaries so sentences and file paths are never sliced mid-line. For
// three-section handoff sheets (## Decided / ## Open / ## Active), it trims
// lowest-priority sections first (## Active -> ## Open -> ## Decided, with a
// per-section starvation guard) so irreplaceable vetoes and gotchas survive.
func clipHandoffLines(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if out, ok := clipHandoffBySectionPriority(s, maxBytes); ok {
		return out
	}
	return clipHandoffLinesPlain(s, maxBytes)
}

func clipHandoffLinesPlain(s string, maxBytes int) string {
	const suffix = "\n… (trimmed)"
	limit := maxBytes - len(suffix)
	if limit <= 0 {
		return clipUTF8Bytes(s, maxBytes)
	}
	lines := strings.Split(s, "\n")
	var kept []string
	used := 0
	droppedAt := len(lines)
	for i, ln := range lines {
		add := len(ln)
		if len(kept) > 0 {
			add++ // '\n'
		}
		if used+add > limit {
			droppedAt = i
			break
		}
		kept = append(kept, ln)
		used += add
	}
	if len(kept) == 0 {
		// Single oversized line without newline in the first limit bytes:
		// prefer a clean word/punctuation boundary in the latter half of limit.
		const inlineSuffix = " … (trimmed)"
		if maxBytes > len(inlineSuffix)+16 {
			ilimit := maxBytes - len(inlineSuffix)
			cut := 0
			for i := range s {
				if i > ilimit {
					break
				}
				cut = i
			}
			head := s[:cut]
			if idx := strings.LastIndexAny(head, " \t;。；，,"); idx > len(head)/2 {
				return strings.TrimRight(head[:idx], " \t") + inlineSuffix
			}
			return strings.TrimRight(head, " \t\r\n") + inlineSuffix
		}
		return clipUTF8Bytes(s, maxBytes)
	}
	// Avoid splitting a multi-line bullet when the first dropped line is an
	// indented continuation of the last kept bullet.
	if droppedAt < len(lines) {
		next := lines[droppedAt]
		if (strings.HasPrefix(next, "  ") || strings.HasPrefix(next, "\t")) && !isHandoffBulletStart(next) {
			j := len(kept) - 1
			for j > 0 && (strings.HasPrefix(kept[j], "  ") || strings.HasPrefix(kept[j], "\t")) && !isHandoffBulletStart(kept[j]) {
				j--
			}
			if j > 0 && isHandoffBulletStart(kept[j]) {
				kept = kept[:j]
			}
		}
	}
	// Strip dangling blank lines or orphan headings at the truncation boundary.
	for len(kept) > 0 && (strings.TrimSpace(kept[len(kept)-1]) == "" || isHandoffHeadingLine(kept[len(kept)-1])) {
		kept = kept[:len(kept)-1]
	}
	if len(kept) == 0 {
		return clipUTF8Bytes(s, maxBytes)
	}
	return strings.Join(kept, "\n") + suffix
}

func (sp *Super) sanitizeHandoffBody(body string, maxBytes int) string {
	body = strings.ToValidUTF8(body, "\ufffd")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = sanitizeUpdateErr(redactApprovalTokens(redactPluginText(sp.secrets, body)))
	body = strings.ReplaceAll(body, sessionStartHandoffEndMarker, "--- end handoff notes (escaped) ---")
	body = strings.TrimSpace(body)
	if body == "" {
		return ""
	}
	return clipHandoffLines(body, maxBytes)
}

const lastHandoverSessionKVKey = "last_handover_session"

func (sp *Super) loadLastHandoverSessionLocked() string {
	if sp == nil || sp.st == nil {
		return ""
	}
	if !sp.lastHandoverSessionLoaded {
		sp.lastHandoverSessionLoaded = true
		if strings.TrimSpace(sp.lastHandoverSession) == "" && sp.st.routerKV != nil {
			sp.lastHandoverSession = strings.TrimSpace(sp.st.routerKV[lastHandoverSessionKVKey])
		}
	}
	return strings.TrimSpace(sp.lastHandoverSession)
}

func (sp *Super) setLastHandoverSessionLocked(sess string) {
	if sp == nil || sp.st == nil {
		return
	}
	sess = strings.TrimSpace(sess)
	sp.lastHandoverSessionLoaded = true
	sp.lastHandoverSession = sess
	sp.setRouterKVLocked(lastHandoverSessionKVKey, sess)
}

// readBoundedHeadFile reads at most maxReadBytes from the start of path so
// leading metadata headers are never truncated away by a tail seek on an
// oversized file.
func readBoundedHeadFile(path string, maxReadBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if maxReadBytes <= 0 {
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(f, maxReadBytes))
}

func markHandoffFileConsumed(path string, now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	var meta handoffMeta
	if raw, err := readBoundedHeadFile(path, 16<<10); err == nil && len(raw) > 0 {
		if parsed, ok, _ := parseHandoffFile(raw); ok {
			meta = parsed
		}
	}
	meta.Consumed = true
	if meta.WrittenAt.IsZero() {
		meta.WrittenAt = now.UTC().Truncate(time.Second)
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return
	}
	content := []byte(handoffMetaLinePrefix + " " + string(metaJSON) + " " + handoffMetaLineSuffix + "\n")
	if err := writeFileAtomic(path, content, 0o600); err != nil {
		// Fall back to direct in-place truncation/overwrite when directory write
		// permission prevents unlink/rename (e.g. 0500 directory with 0600 file).
		if werr := os.WriteFile(path, content, 0o600); werr != nil {
			log.Printf("handoff mark consumed %s: atomic=%v direct=%v", path, err, werr)
		}
	}
}

func (sp *Super) clearStaleHandoffFile() {
	if sp == nil || strings.TrimSpace(sp.dir) == "" {
		return
	}
	p := filepath.Join(sp.memDir(), handoffRelPath)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	if rerr := os.Remove(p); rerr != nil && !os.IsNotExist(rerr) {
		log.Printf("handoff remove %s failed, persisting consumed marker: %v", p, rerr)
		markHandoffFileConsumed(p, sp.now())
	}
}

// consumeHandoffFile cleans up memory/handoff.md immediately after the fresh
// router session receives Turn 1 so temporary handoff notes are strictly
// one-shot and can never leak across later restarts or rotations. If file
// removal fails, Consumed: true is persisted on disk and last_handover_session
// is cleared in SQLite KV so re-injection is impossible.
func (sp *Super) consumeHandoffFile() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	sp.setLastHandoverSessionLocked("")
	sp.mu.Unlock()
	sp.clearStaleHandoffFile()
	sp.flush()
}

func isEmptyHandoffPlaceholderLine(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return true
	}
	if strings.HasPrefix(t, "```") {
		return false
	}
	if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "+ ") {
		t = strings.TrimSpace(t[2:])
	} else {
		i := 0
		for i < len(t) && t[i] >= '0' && t[i] <= '9' {
			i++
		}
		if i > 0 && i+1 < len(t) && (t[i] == '.' || t[i] == ')') && t[i+1] == ' ' {
			t = strings.TrimSpace(t[i+2:])
		}
	}
	t = strings.Trim(strings.ToLower(t), "()（）[]【】.。!！,，;；:：`'\" ")
	switch t {
	case "", "-", "—", "--", "none", "n/a", "na", "nil", "null", "nothing", "nothing new", "no updates", "no new items",
		"无", "暂无", "无新增", "略":
		return true
	}
	return false
}

func isTrivialHandoverAck(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	if len(s) > 240 {
		return false
	}
	for _, ln := range strings.Split(s, "\n") {
		if isHandoffHeadingLine(ln) || isHandoffBulletStart(ln) {
			return false
		}
	}
	norm := strings.ToLower(strings.Trim(oneLine(s), ".。!！?？~～`\"' "))
	switch norm {
	case "", "ok", "okay", "done", "ack", "acknowledged", "got it", "understood", "noted", "roger",
		"copy", "copy that", "sure", "yes", "yep", "all set", "all good", "sounds good", "no problem", "will do",
		"none", "n/a", "na", "nothing", "nothing new", "nothing to hand off", "nothing to handoff", "nothing to add",
		"no handoff", "no handoff needed", "no handoff notes", "no delta", "no delta notes", "no updates", "no new updates",
		"no unsaved context", "no extra context", "no new context", "handover complete", "handover done",
		"handoff complete", "handoff done", "saved", "updated", "all saved", "ready", "ready for handover",
		"ready to restart", "ready for restart",
		"好", "好的", "好哒", "行", "可以", "收到", "已收到", "收到啦", "明白", "明白了", "了解", "了解了",
		"知道", "知道了", "没问题", "好的，收到", "好的,收到", "收到，明白", "收到,明白", "收到，无新增", "收到,无新增",
		"无", "没有", "暂无", "完成", "已完成", "已保存", "已交接", "交接完成", "已更新", "已同步",
		"无新增", "无更新", "无新增交接内容", "无新增交接事项", "无需交接", "无额外交接内容",
		"没有新增内容", "没有需要交接的内容", "已准备好交接", "可以重启":
		return true
	}
	if !strings.Contains(s, "\n") && len(s) <= 120 {
		for _, prefix := range []string{
			"done.", "done,", "handover complete", "handover done", "handoff complete", "handoff done",
			"nothing to hand off", "nothing to handoff", "no unsaved ", "no extra handoff",
			"no additional handoff", "no delta ", "nothing new to hand off",
			"无新增交接", "无额外交接", "无需交接", "没有需要交接", "没有新增交接",
		} {
			if strings.HasPrefix(norm, prefix) {
				return true
			}
		}
	}
	return false
}

func isMarkdownFenceOpen(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "```") {
		return false
	}
	lang := strings.TrimSpace(strings.TrimPrefix(t, "```"))
	for _, r := range lang {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// unwrapHandoffMarkdownFence unwraps a markdown code fence wrapping the handoff
// notes — both when the entire reply is fenced and when brief conversational
// preamble precedes a fenced handoff block containing ## Decided/Open/Active
// (avoiding a dangling closing "```" line after preamble stripping).
func unwrapHandoffMarkdownFence(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) < 3 {
		return s
	}
	if isMarkdownFenceOpen(lines[0]) && strings.TrimSpace(lines[len(lines)-1]) == "```" {
		inner := lines[1 : len(lines)-1]
		hasInnerFence := false
		for _, ln := range inner {
			if strings.HasPrefix(strings.TrimSpace(ln), "```") {
				hasInnerFence = true
				break
			}
		}
		if !hasInnerFence {
			return strings.TrimSpace(strings.Join(inner, "\n"))
		}
	}
	openIdx := -1
	for i, ln := range lines {
		if prio, isH2 := handoffSectionPriority(ln); isH2 && prio > 0 {
			// A recognized heading appeared outside any fence; keep inline code blocks intact.
			break
		}
		if isMarkdownFenceOpen(ln) {
			openIdx = i
			break
		}
	}
	if openIdx >= 0 {
		closeIdx := -1
		for i := len(lines) - 1; i > openIdx; i-- {
			if strings.TrimSpace(lines[i]) == "```" {
				closeIdx = i
				break
			}
		}
		if closeIdx > openIdx+1 {
			inner := lines[openIdx+1 : closeIdx]
			for _, ln := range inner {
				if prio, isH2 := handoffSectionPriority(ln); isH2 && prio > 0 {
					return strings.TrimSpace(strings.Join(inner, "\n"))
				}
			}
		}
	}
	return s
}

// extractHandoffBodyFromReply extracts clean delta handoff notes from the
// router's final plain-text handover reply: unwraps an outer/prefixed markdown
// fence, drops conversational preamble before recognized ## Decided/Open/Active
// headings, omits placeholder-only sections, and filters trivial ack replies.
func extractHandoffBodyFromReply(raw string) string {
	s := strings.ToValidUTF8(raw, "\ufffd")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = unwrapHandoffMarkdownFence(s)
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	firstKnown := -1
	for i, ln := range lines {
		if prio, isH2 := handoffSectionPriority(ln); isH2 && prio > 0 {
			firstKnown = i
			break
		}
	}
	if firstKnown >= 0 {
		type sec struct {
			heading string
			lines   []string
		}
		var secs []sec
		var cur *sec
		inFence := false
		for _, ln := range lines[firstKnown:] {
			trimmed := strings.TrimSpace(ln)
			if strings.HasPrefix(trimmed, "```") {
				inFence = !inFence
				if cur != nil {
					cur.lines = append(cur.lines, ln)
				}
				continue
			}
			if !inFence {
				if _, isH2 := handoffSectionPriority(ln); isH2 {
					secs = append(secs, sec{heading: trimmed})
					cur = &secs[len(secs)-1]
					continue
				}
			}
			if cur != nil {
				cur.lines = append(cur.lines, ln)
			}
		}
		var kept []string
		for _, sc := range secs {
			var bodyLines []string
			hasSubstantive := false
			secInFence := false
			for _, ln := range sc.lines {
				trimmed := strings.TrimSpace(ln)
				if strings.HasPrefix(trimmed, "```") {
					secInFence = !secInFence
					hasSubstantive = true
					bodyLines = append(bodyLines, ln)
					continue
				}
				if secInFence {
					hasSubstantive = true
					bodyLines = append(bodyLines, ln)
					continue
				}
				if trimmed == "" {
					if len(bodyLines) > 0 && bodyLines[len(bodyLines)-1] != "" {
						bodyLines = append(bodyLines, "")
					}
					continue
				}
				if !isEmptyHandoffPlaceholderLine(ln) {
					hasSubstantive = true
					bodyLines = append(bodyLines, ln)
				}
			}
			for len(bodyLines) > 0 && bodyLines[len(bodyLines)-1] == "" {
				bodyLines = bodyLines[:len(bodyLines)-1]
			}
			if !hasSubstantive || len(bodyLines) == 0 {
				continue
			}
			kept = append(kept, sc.heading+"\n"+strings.Join(bodyLines, "\n"))
		}
		return strings.TrimSpace(strings.Join(kept, "\n\n"))
	}
	if isTrivialHandoverAck(s) {
		return ""
	}
	return s
}

// finalizeHandoffFile validates, redacts, bounds (<= 8 KiB), and stamps
// metadata onto memory/handoff.md after a handover completes.
//
// Resolution order:
//  1. Fresh disk write: if memory/handoff.md exists and was written/modified
//     during this handover (hash differs from h.preHandoffHash), use it
//     (backward-compatible fallback for tools/tests that write handoff.md).
//  2. Direct plain-text capture: otherwise, remove any untouched stale disk
//     file and capture the handover turn's final non-interim assistant reply
//     from the local structured transcript (0 extra tool calls).
//
// Returns final file byte size (0 if absent/empty).
func (sp *Super) finalizeHandoffFile(h *handover, now time.Time) int {
	if sp == nil || strings.TrimSpace(sp.dir) == "" {
		return 0
	}
	path := filepath.Join(sp.memDir(), handoffRelPath)
	curSess := ""
	if h != nil {
		curSess = strings.TrimSpace(h.session)
	}
	body := ""
	staleDisk := false
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
		if h != nil && h.preHandoffHash != "" && handoffFileHashHex(path) == h.preHandoffHash {
			staleDisk = true
		} else if raw, rerr := readBoundedHeadFile(path, 64<<10); rerr == nil {
			meta, hasMeta, parsedBody := parseHandoffFile(raw)
			if hasMeta {
				// Fail-closed on Hub-stamped headers: never re-stamp a consumed,
				// empty-session, or foreign-session disk file as a fresh handoff.
				metaSess := meta.sessionID()
				if meta.Consumed || metaSess == "" || curSess == "" || metaSess != curSess {
					staleDisk = true
				} else {
					body = parsedBody
				}
			} else {
				body = parsedBody
			}
		}
	}
	if body == "" {
		if staleDisk {
			sp.clearStaleHandoffFile()
		}
		body = sp.extractHandoverReplyFromTranscript(h)
	}
	if body == "" {
		sp.clearStaleHandoffFile()
		return 0
	}
	asOf := ""
	sp.mu.Lock()
	if sp.st != nil && len(sp.st.Entries) > 0 {
		for i := len(sp.st.Entries) - 1; i >= 0; i-- {
			if sp.st.Entries[i] != nil && sp.st.Entries[i].ID != "" {
				asOf = sp.st.Entries[i].ID
				break
			}
		}
	}
	sp.mu.Unlock()
	srcSess := ""
	if h != nil {
		srcSess = strings.TrimSpace(h.session)
	}
	if now.IsZero() {
		now = time.Now()
	}
	meta := handoffMeta{
		SessionID:   srcSess,
		AsOfEntryID: asOf,
		WrittenAt:   now.UTC().Truncate(time.Second),
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return 0
	}
	header := handoffMetaLinePrefix + " " + string(metaJSON) + " " + handoffMetaLineSuffix + "\n"
	bodyBudget := handoffMaxBytes - len(header) - 1
	if bodyBudget < 64 {
		return 0
	}
	cleanBody := sp.sanitizeHandoffBody(body, bodyBudget)
	if cleanBody == "" {
		_ = os.Remove(path)
		return 0
	}
	finalContent := header + cleanBody + "\n"
	if err := writeFileAtomic(path, []byte(finalContent), 0o600); err != nil {
		return 0
	}
	return len(finalContent)
}

// readValidatedHandoff reads memory/handoff.md fail-closed: it reads from the
// head of the file (so metadata at offset 0 is never truncated away) and
// strictly requires a stamped header, Consumed == false, a valid non-zero
// WrittenAt within the 2h TTL, and an exact non-empty session_id match against
// expectedPrevSession. Returns "" silently on any missing, stale, consumed,
// malformed, or mismatched file.
func (sp *Super) readValidatedHandoff(memDir, expectedPrevSession string, now time.Time) string {
	if sp == nil || strings.TrimSpace(memDir) == "" {
		return ""
	}
	expectedPrevSession = strings.TrimSpace(expectedPrevSession)
	if expectedPrevSession == "" {
		return ""
	}
	path := filepath.Join(memDir, handoffRelPath)
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return ""
	}
	raw, err := readBoundedHeadFile(path, 16<<10)
	if err != nil || len(raw) == 0 {
		return ""
	}
	meta, hasMeta, body := parseHandoffFile(raw)
	if !hasMeta || meta.Consumed || body == "" {
		return ""
	}
	if now.IsZero() {
		now = sp.now()
	}
	if meta.WrittenAt.IsZero() || now.Sub(meta.WrittenAt) > handoffMaxAge || meta.WrittenAt.Sub(now) > 5*time.Minute {
		return ""
	}
	sid := meta.sessionID()
	if sid == "" || sid != expectedPrevSession {
		return ""
	}
	cleanBody := sp.sanitizeHandoffBody(body, handoffMaxBytes)
	if cleanBody == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(sessionStartHandoffStartMarker)
	b.WriteByte('\n')
	tags := []string{"session_id=" + sid}
	if meta.AsOfEntryID != "" {
		tags = append(tags, "as_of_entry_id="+meta.AsOfEntryID)
	}
	fmt.Fprintf(&b, "(%s)\n", strings.Join(tags, ", "))
	b.WriteString(cleanBody)
	b.WriteByte('\n')
	b.WriteString(sessionStartHandoffEndMarker)
	b.WriteByte('\n')
	return b.String()
}

const (
	maxOpenTodosInMessages  = 8
	openTodoSummaryMaxRunes = 24
)

func formatOpenTodosSummaryLine(pending, todos []PendingItem) string {
	openTodos := make([]PendingItem, 0, len(todos)+len(pending))
	seen := make(map[string]bool, len(todos)+len(pending))
	for _, p := range todos {
		if p.ID != "" && !seen[p.ID] {
			seen[p.ID] = true
			openTodos = append(openTodos, p)
		}
	}
	for _, p := range pending {
		if p.ID != "" && !seen[p.ID] && (p.Kind == "check" || (p.Check && len(p.Options) == 0)) {
			seen[p.ID] = true
			openTodos = append(openTodos, p)
		}
	}
	if len(openTodos) == 0 {
		return ""
	}
	sort.SliceStable(openTodos, func(i, j int) bool {
		if !openTodos[i].At.Equal(openTodos[j].At) {
			return openTodos[i].At.Before(openTodos[j].At)
		}
		ni, nj := idNum(openTodos[i].ID), idNum(openTodos[j].ID)
		if ni != nj {
			return ni < nj
		}
		return openTodos[i].ID < openTodos[j].ID
	})
	if len(openTodos) > maxOpenTodosInMessages {
		openTodos = openTodos[:maxOpenTodosInMessages]
	}
	parts := make([]string, 0, len(openTodos))
	for _, td := range openTodos {
		sum := clipTaskIndexCol(td.Summary, openTodoSummaryMaxRunes)
		if sum == "" {
			sum = td.ID
		}
		part := td.ID + " " + sum
		if td.RemindAt != nil && !td.RemindAt.IsZero() {
			part += " · remind " + td.RemindAt.Format("01-02 15:04")
		}
		parts = append(parts, part)
	}
	return "Open todos, oldest first, dismiss when done: " + strings.Join(parts, " | ")
}

// writeMessages records recent Human + Collie conversation turns and appends a
// compact deduplicated list of active topics from the last 24 hours plus open
// human todos (--check cards) so the Router can close them when completed.
func (sp *Super) writeMessages() error {
	sp.msgWriteMu.Lock()
	defer sp.msgWriteMu.Unlock()
	now := sp.now()
	sp.mu.Lock()
	if sp.dir == "" {
		sp.mu.Unlock()
		return nil
	}
	memDir := sp.memDir()
	entries := sp.recentConversationEntriesLocked(recentMessages, nil)
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		if bullet := formatConversationBullet(e, recentMessageMaxRunes, recentMessageMaxLines); bullet != "" {
			lines = append(lines, bullet)
		}
	}
	pending, todos := sp.pendingAndTodosLocked(now)
	openTodosLine := formatOpenTodosSummaryLine(pending, todos)
	sp.mu.Unlock()
	activeTopics := sp.recentActiveTopics(now, false)
	var b strings.Builder
	b.WriteString("# Recent conversation between the human and Collie (written by the hub, oldest first)\n")
	if len(lines) > 0 {
		b.WriteString("\n")
		b.WriteString(strings.Join(lines, "\n"))
		b.WriteString("\n")
	}
	if len(activeTopics) > 0 {
		b.WriteString("\nActive topics (last 24h, newest first; reuse verbatim): ")
		b.WriteString(strings.Join(activeTopics, " | "))
		b.WriteString("\n")
	}
	if openTodosLine != "" {
		b.WriteString("\n")
		b.WriteString(openTodosLine)
		b.WriteString("\n")
	}
	if len(lines) == 0 && len(activeTopics) == 0 && openTodosLine == "" {
		b.WriteString("\n")
	}
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(memDir, "messages.md"), []byte(b.String()), 0o600)
}

func isTasksIndexName(name string) bool {
	return strings.EqualFold(filepath.Base(strings.TrimSpace(name)), tasksIndexFile)
}

var (
	taskInlineWorkerPtrRe = regexp.MustCompile(`(?i)\bworker:([A-Za-z0-9._-]+)`)
	taskInlineTimerPtrRe  = regexp.MustCompile(`(?i)\btimer:([A-Za-z0-9._-]+)`)
	taskTimerIDRe         = regexp.MustCompile(`^m\d+$`)
	taskPtrSplitRe        = regexp.MustCompile(`[,，、;/]+`)
	taskPtrParenRe        = regexp.MustCompile(`\s*[\(（][^\)）]*[\)）]`)
)

func clipTaskIndexCol(s string, maxRunes int) string {
	s = stripMarkdownInline(s)
	s = strings.ReplaceAll(s, "|", "/")
	s = oneLine(s)
	if s == "" || maxRunes <= 0 {
		return s
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	n := 0
	for i := range s {
		if n == maxRunes-1 {
			return strings.TrimRight(s[:i], " \t\r\n") + "…"
		}
		n++
	}
	return s
}

func isEmptyTaskPtrToken(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	switch low {
	case "", "-", "—", "none", "n/a", "na", "nil", "null", "无", "暂无", "待定", "tbd":
		return true
	}
	return false
}

func extractTaskPointers(raw string, explicitWorkers, explicitTimers []string, explicitThread string, knownWorkers []string, activeTimers []string) string {
	var ptrs []string
	seen := map[string]bool{}
	add := func(prefix, val string) {
		val = strings.TrimSpace(taskPtrParenRe.ReplaceAllString(val, ""))
		val = strings.Trim(val, "`'\"[]<> ")
		if isEmptyTaskPtrToken(val) {
			return
		}
		low := strings.ToLower(val)
		if prefix != "" && !strings.HasPrefix(low, prefix+":") {
			val = prefix + ":" + val
		}
		key := strings.ToLower(val)
		if seen[key] {
			return
		}
		seen[key] = true
		ptrs = append(ptrs, val)
	}
	parseFieldList := func(prefix string, vals []string) {
		for _, v := range vals {
			v = stripMarkdownInline(v)
			for _, part := range taskPtrSplitRe.Split(v, -1) {
				part = strings.TrimSpace(part)
				if isEmptyTaskPtrToken(part) {
					continue
				}
				// Take leading identifier token when prose follows (e.g. "w1 running").
				fields := strings.Fields(part)
				if len(fields) == 0 {
					continue
				}
				tok := strings.TrimRight(fields[0], ":：")
				if prefix == "timer" && len(fields) > 1 && !strings.HasPrefix(strings.ToLower(tok), "timer:") && !taskTimerIDRe.MatchString(tok) {
					// Keep short spec like "in 30m" / "daily 09:00" when no timer ID is given.
					tok = strings.Join(fields[:min(2, len(fields))], " ")
				}
				add(prefix, tok)
			}
		}
	}
	parseFieldList("worker", explicitWorkers)
	parseFieldList("timer", explicitTimers)
	for _, m := range taskInlineWorkerPtrRe.FindAllStringSubmatch(raw, -1) {
		if len(m) == 2 {
			add("worker", m[1])
		}
	}
	for _, m := range taskInlineTimerPtrRe.FindAllStringSubmatch(raw, -1) {
		if len(m) == 2 {
			add("timer", m[1])
		}
	}
	if len(knownWorkers) > 0 || len(activeTimers) > 0 {
		// Tokenize raw once with the zero-alloc word tokenizer instead of
		// scanning raw per worker and per timer.
		var workerWant, timerWant map[string]bool
		if len(knownWorkers) > 0 {
			workerWant = make(map[string]bool, len(knownWorkers))
			for _, wn := range knownWorkers {
				if wn != "" {
					workerWant[wn] = true
				}
			}
		}
		if len(activeTimers) > 0 {
			timerWant = make(map[string]bool, len(activeTimers))
			for _, tid := range activeTimers {
				if tid != "" {
					timerWant[tid] = true
				}
			}
		}
		var workerHit, timerHit map[string]bool
		forEachWordToken(raw, func(tok string) bool {
			if workerWant[tok] {
				if workerHit == nil {
					workerHit = make(map[string]bool)
				}
				workerHit[tok] = true
			}
			if timerWant[tok] {
				if timerHit == nil {
					timerHit = make(map[string]bool)
				}
				timerHit[tok] = true
			}
			return true
		})
		for _, wn := range knownWorkers {
			if wn != "" && workerHit[wn] {
				add("worker", wn)
			}
		}
		for _, tid := range activeTimers {
			if tid != "" && timerHit[tid] {
				add("timer", tid)
			}
		}
	}
	if len(ptrs) == 0 {
		th := strings.TrimSpace(stripMarkdownInline(explicitThread))
		if th != "" && th != mainThread && !isEmptyTaskPtrToken(th) {
			add("thread", th)
		}
	}
	if len(ptrs) == 0 {
		return "-"
	}
	return joinTaskPointers(ptrs, taskIndexPtrRunes)
}

// joinTaskPointers joins task pointers (worker:..., timer:..., thread:...) on
// whole-token boundaries up to maxRunes so individual worker names or timer
// IDs are never sliced in half; overflow is summarized cleanly as ", +N more".
func joinTaskPointers(ptrs []string, maxRunes int) string {
	clean := make([]string, 0, len(ptrs))
	for _, p := range ptrs {
		p = clipTaskIndexCol(p, 0)
		if p != "" {
			clean = append(clean, p)
		}
	}
	if len(clean) == 0 {
		return "-"
	}
	full := strings.Join(clean, ", ")
	if maxRunes <= 0 || utf8.RuneCountInString(full) <= maxRunes {
		return full
	}
	for keep := len(clean) - 1; keep >= 1; keep-- {
		cand := fmt.Sprintf("%s, +%d more", strings.Join(clean[:keep], ", "), len(clean)-keep)
		if utf8.RuneCountInString(cand) <= maxRunes {
			return cand
		}
	}
	if len(clean) == 1 {
		return clipTaskIndexCol(clean[0], maxRunes)
	}
	suffix := fmt.Sprintf(", +%d more", len(clean)-1)
	headBudget := maxRunes - utf8.RuneCountInString(suffix)
	if headBudget < 8 {
		return clipTaskIndexCol(full, maxRunes)
	}
	return clipTaskIndexCol(clean[0], headBudget) + suffix
}

type taskIndexRow struct {
	Slug     string
	Goal     string
	Pointers string
	Next     string
}

func parseTaskIndexRow(slug, raw string, knownWorkers, activeTimers []string) taskIndexRow {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	inFence := false
	var (
		h1Title         string
		goalVal         string
		nextVal         string
		statusVal       string
		firstUnchecked  string
		firstFallback   string
		explicitWorkers []string
		explicitTimers  []string
		explicitThread  string
		pendingField    string // "goal" | "next" | "status" | "worker" | "timer"
		sectionKind     string // "goal" | "next" | "status"
	)

	classifyKey := func(k string) string {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "goal", "目标", "summary", "摘要", "说明":
			return "goal"
		case "next", "next step", "next_step", "下一步", "待办", "blocked", "阻塞", "卡点":
			return "next"
		case "status", "状态", "进展", "当前进展", "进行中", "进度":
			return "status"
		case "worker", "workers", "agent", "agents", "工人":
			return "worker"
		case "timer", "timers", "定时器", "定时":
			return "timer"
		case "thread", "线程":
			return "thread"
		}
		return ""
	}

	assign := func(kind, val string) {
		val = stripMarkdownInline(val)
		if val == "" {
			return
		}
		switch kind {
		case "goal":
			if goalVal == "" {
				goalVal = val
			}
		case "next":
			if nextVal == "" {
				nextVal = val
			}
		case "status":
			if statusVal == "" {
				statusVal = val
			}
		case "worker":
			explicitWorkers = append(explicitWorkers, val)
		case "timer":
			explicitTimers = append(explicitTimers, val)
		case "thread":
			if explicitThread == "" {
				explicitThread = val
			}
		}
	}

	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || trimmed == "" || memRuleOnlyRe.MatchString(trimmed) {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			pendingField = ""
			h := stripMarkdownInline(strings.TrimLeft(trimmed, "# "))
			if strings.HasPrefix(trimmed, "# ") && h1Title == "" && h != "" {
				h1Title = h
			}
			sectionKind = classifyKey(h)
			continue
		}

		isIndented := strings.HasPrefix(l, "  ") || strings.HasPrefix(l, "\t")
		if isIndented && pendingField != "" {
			val := nbCheckPrefix.ReplaceAllString(trimmed, "")
			assign(pendingField, val)
			pendingField = ""
			continue
		}
		pendingField = ""

		isChecked := nbCheckedLine.MatchString(l)
		isUnchecked := strings.HasPrefix(trimmed, "- [ ]") || strings.HasPrefix(trimmed, "* [ ]") || strings.HasPrefix(trimmed, "+ [ ]")
		unbulleted := nbCheckPrefix.ReplaceAllString(trimmed, "")
		if m := nbFieldLineRe.FindStringSubmatch(unbulleted); len(m) == 3 {
			key, val := m[1], strings.TrimSpace(m[2])
			if kind := classifyKey(key); kind != "" {
				if val != "" {
					assign(kind, val)
				} else {
					pendingField = kind
				}
				continue
			}
			if isTaskMetaFieldKey(key) {
				continue
			}
		}

		clean := stripMarkdownInline(unbulleted)
		if clean == "" {
			continue
		}
		if sectionKind != "" {
			assign(sectionKind, clean)
			sectionKind = ""
		}
		if isUnchecked && !isChecked && firstUnchecked == "" {
			firstUnchecked = clean
		}
		if !isChecked && firstFallback == "" {
			firstFallback = clean
		}
	}

	goal := goalVal
	if goal == "" {
		goal = h1Title
	}
	if goal == "" {
		goal = firstFallback
	}
	if goal == "" {
		goal = slug
	}

	next := nextVal
	if next == "" {
		next = firstUnchecked
	}
	if next == "" {
		next = statusVal
	}
	if next == "" {
		next = "-"
	}

	return taskIndexRow{
		Slug:     clipTaskIndexCol(slug, 64),
		Goal:     clipTaskIndexCol(goal, taskIndexGoalRunes),
		Pointers: extractTaskPointers(raw, explicitWorkers, explicitTimers, explicitThread, knownWorkers, activeTimers),
		Next:     clipTaskIndexCol(next, taskIndexNextRunes),
	}
}

func (sp *Super) renderTasksIndexBody() string {
	tasksDir := filepath.Join(sp.memDir(), "tasks")
	names := sp.openTasks()

	var knownWorkers, activeTimers []string
	sp.mu.Lock()
	if sp.st != nil {
		for name, w := range sp.st.Workers {
			if w != nil && !w.Ended {
				knownWorkers = append(knownWorkers, name)
			}
		}
		for _, tm := range sp.st.Timers {
			if tm != nil && tm.Enabled && tm.ID != "" {
				activeTimers = append(activeTimers, tm.ID)
			}
		}
	}
	sp.mu.Unlock()
	sort.Strings(knownWorkers)
	sort.Strings(activeTimers)

	var b strings.Builder
	b.WriteString("# Open tasks index (written by the hub; open memory/tasks/<slug>.md on demand)\n")
	if len(names) == 0 {
		b.WriteString("\n(no open tasks)\n")
		return b.String()
	}
	b.WriteString("# Format: slug | Goal | Pointers | Next\n\n")
	for _, name := range names {
		slug := strings.TrimSuffix(name, ".md")
		rawBytes, err := os.ReadFile(filepath.Join(tasksDir, name))
		if err != nil {
			continue
		}
		row := parseTaskIndexRow(slug, string(rawBytes), knownWorkers, activeTimers)
		fmt.Fprintf(&b, "- %s | %s | %s | %s\n", row.Slug, row.Goal, row.Pointers, row.Next)
	}
	return b.String()
}

// writeTasksIndex atomically regenerates memory/tasks/index.md from open
// memory/tasks/<slug>.md files (skipping the write when content is unchanged so
// file mtime and HTTP ETags stay stable).
func (sp *Super) writeTasksIndex() {
	sp.writeTasksIndexInternal(true)
}

// refreshTasksIndex regenerates memory/tasks/index.md only when memory/tasks/
// already exists on disk, avoiding creating stray directories in bare unit tests.
func (sp *Super) refreshTasksIndex() {
	sp.writeTasksIndexInternal(false)
}

func (sp *Super) writeTasksIndexInternal(createDir bool) {
	if sp == nil {
		return
	}
	sp.taskIndexWriteMu.Lock()
	defer sp.taskIndexWriteMu.Unlock()
	sp.mu.Lock()
	dir := sp.dir
	sp.mu.Unlock()
	if dir == "" {
		return
	}
	tasksDir := filepath.Join(sp.memDir(), "tasks")
	if !createDir {
		if fi, err := os.Stat(tasksDir); err != nil || !fi.IsDir() {
			return
		}
	} else {
		if err := os.MkdirAll(tasksDir, 0o700); err != nil {
			return
		}
	}
	body := []byte(sp.renderTasksIndexBody())
	dst := filepath.Join(tasksDir, tasksIndexFile)
	if existing, err := os.ReadFile(dst); err == nil && bytes.Equal(existing, body) {
		return
	}
	tmp, err := os.CreateTemp(tasksDir, "index-*.tmp")
	if err != nil {
		_ = os.WriteFile(dst, body, 0o600)
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	_ = tmp.Chmod(0o600)
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		_ = os.WriteFile(dst, body, 0o600)
	}
}

// openTasks lists memory/tasks/*.md (excluding hub-maintained index.md and done/).
func (sp *Super) openTasks() []string {
	m, _ := filepath.Glob(filepath.Join(sp.memDir(), "tasks", "*.md"))
	out := []string{}
	for _, p := range m {
		base := filepath.Base(p)
		if isTasksIndexName(base) {
			continue
		}
		out = append(out, base)
	}
	sort.Strings(out)
	return out
}

// upFrontSize is what every session reads up front (excluding messages.md), in bytes:
// instructions.md, notes/index.md, tasks/index.md (and legacy memory.md until migrated).
// Individual memory/tasks/<slug>.md files are loaded on demand and audited per-file.
func (sp *Super) upFrontSize() int64 {
	var n int64
	add := func(p string) {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			n += fi.Size()
		}
	}
	dir := sp.memDir()
	add(filepath.Join(dir, "instructions.md"))
	add(filepath.Join(dir, "notes", "index.md"))
	add(filepath.Join(dir, "tasks", tasksIndexFile))
	add(filepath.Join(sp.routerDir(), "memory.md")) // the old single file, until migrated
	return n
}

type memFileStat struct {
	Path  string
	Kind  string // "up_front" | "task" | "note"
	Bytes int64
	Limit int64
}

type memoryBudgetReport struct {
	UpFrontBytes  int64
	UpFrontLimit  int64
	MessagesBytes int64
	OpenTasks     int
	UpFrontFiles  []memFileStat
	Oversized     []memFileStat
}

func (r memoryBudgetReport) HasViolations() bool {
	return r.UpFrontBytes > r.UpFrontLimit || len(r.Oversized) > 0
}

func formatMemoryKB(n int64) string {
	return fmt.Sprintf("%.1f KB", float64(n)/1024.0)
}

func (r memoryBudgetReport) formatUpFrontBreakdown() string {
	if len(r.UpFrontFiles) == 0 {
		return ""
	}
	parts := make([]string, 0, len(r.UpFrontFiles))
	for _, f := range r.UpFrontFiles {
		parts = append(parts, fmt.Sprintf("%s (%s)", f.Path, formatMemoryKB(f.Bytes)))
	}
	return strings.Join(parts, ", ")
}

func (r memoryBudgetReport) formatOversized() string {
	if len(r.Oversized) == 0 {
		return ""
	}
	parts := make([]string, 0, len(r.Oversized))
	for _, f := range r.Oversized {
		parts = append(parts, fmt.Sprintf("%s (%s > %s)", f.Path, formatMemoryKB(f.Bytes), formatMemoryKB(f.Limit)))
	}
	return strings.Join(parts, ", ")
}

func (r memoryBudgetReport) dreamStatsLine() string {
	var b strings.Builder
	fmt.Fprintf(&b, "- %s up-front %s / %s", dreamVolumePrefix, formatMemoryKB(r.UpFrontBytes), formatMemoryKB(r.UpFrontLimit))
	if r.UpFrontBytes > r.UpFrontLimit {
		b.WriteString(" (over budget)")
	}
	if bd := r.formatUpFrontBreakdown(); bd != "" {
		fmt.Fprintf(&b, " [%s]", bd)
	}
	fmt.Fprintf(&b, "; messages %s; open tasks %d", formatMemoryKB(r.MessagesBytes), r.OpenTasks)
	if len(r.Oversized) > 0 {
		fmt.Fprintf(&b, "; oversized: %s", r.formatOversized())
	}
	b.WriteString(".")
	return b.String()
}

func (r memoryBudgetReport) handoverWarningZH() string {
	var parts []string
	if r.UpFrontBytes > r.UpFrontLimit {
		parts = append(parts, fmt.Sprintf("前置记忆 %s 超过 %s 上限", formatMemoryKB(r.UpFrontBytes), formatMemoryKB(r.UpFrontLimit)))
	}
	if len(r.Oversized) > 0 {
		names := make([]string, 0, len(r.Oversized))
		for _, f := range r.Oversized {
			names = append(names, fmt.Sprintf("%s %s", f.Path, formatMemoryKB(f.Bytes)))
		}
		parts = append(parts, "超标文件："+strings.Join(names, "、"))
	}
	return strings.Join(parts, "；")
}

func isDreamStatsLine(l string) bool {
	for _, p := range []string{dreamVolumePrefix, dreamVolumePrefixZH} {
		if _, ok := trimDreamPrefix(l, p); ok {
			return true
		}
	}
	return false
}

// auditMemoryBudget computes up-front memory usage against upFrontBudget
// and checks every open task (>taskFileBudget) and top-level topic note (>noteFileBudget).
func (sp *Super) auditMemoryBudget() memoryBudgetReport {
	rep := memoryBudgetReport{
		UpFrontLimit:  upFrontBudget,
		MessagesBytes: sp.messagesSize(),
	}
	dir := sp.memDir()
	addUpFront := func(rel, abs string) {
		if fi, err := os.Stat(abs); err == nil && !fi.IsDir() {
			rep.UpFrontBytes += fi.Size()
			rep.UpFrontFiles = append(rep.UpFrontFiles, memFileStat{
				Path:  rel,
				Kind:  "up_front",
				Bytes: fi.Size(),
				Limit: upFrontBudget,
			})
		}
	}
	addUpFront("instructions.md", filepath.Join(dir, "instructions.md"))
	addUpFront("notes/index.md", filepath.Join(dir, "notes", "index.md"))
	addUpFront(tasksIndexRelPath, filepath.Join(dir, "tasks", tasksIndexFile))
	addUpFront("memory.md", filepath.Join(sp.routerDir(), "memory.md"))
	sort.Slice(rep.UpFrontFiles, func(i, j int) bool {
		if rep.UpFrontFiles[i].Bytes != rep.UpFrontFiles[j].Bytes {
			return rep.UpFrontFiles[i].Bytes > rep.UpFrontFiles[j].Bytes
		}
		return rep.UpFrontFiles[i].Path < rep.UpFrontFiles[j].Path
	})

	tasks := sp.openTasks()
	rep.OpenTasks = len(tasks)
	for _, name := range tasks {
		p := filepath.Join(dir, "tasks", name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > taskFileBudget {
			rep.Oversized = append(rep.Oversized, memFileStat{
				Path:  "tasks/" + name,
				Kind:  "task",
				Bytes: fi.Size(),
				Limit: taskFileBudget,
			})
		}
	}

	if noteMatches, _ := filepath.Glob(filepath.Join(dir, "notes", "*.md")); len(noteMatches) > 0 {
		for _, p := range noteMatches {
			base := filepath.Base(p)
			if strings.EqualFold(base, "index.md") {
				continue
			}
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > noteFileBudget {
				rep.Oversized = append(rep.Oversized, memFileStat{
					Path:  "notes/" + base,
					Kind:  "note",
					Bytes: fi.Size(),
					Limit: noteFileBudget,
				})
			}
		}
	}

	sort.Slice(rep.Oversized, func(i, j int) bool {
		if rep.Oversized[i].Bytes != rep.Oversized[j].Bytes {
			return rep.Oversized[i].Bytes > rep.Oversized[j].Bytes
		}
		return rep.Oversized[i].Path < rep.Oversized[j].Path
	})
	return rep
}

// writeDreamNoteMetadata inventories top-level topic notes without opening them.
func (sp *Super) writeDreamNoteMetadata(b *strings.Builder) {
	entries, err := os.ReadDir(filepath.Join(sp.memDir(), "notes"))
	if err != nil {
		return
	}
	wroteHeader := false
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || strings.HasPrefix(name, ".") ||
			!strings.EqualFold(filepath.Ext(name), ".md") || strings.EqualFold(name, "index.md") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if !wroteHeader {
			b.WriteString("\n\n## Topic note metadata\n\n")
			wroteHeader = true
		}
		fmt.Fprintf(b, "- %q | %d bytes | modified %s\n", "notes/"+name, info.Size(), info.ModTime().UTC().Format(time.RFC3339Nano))
	}
}

// messagesSize is the size of memory/messages.md (written automatically by the hub).
func (sp *Super) messagesSize() int64 {
	if fi, err := os.Stat(filepath.Join(sp.memDir(), "messages.md")); err == nil {
		return fi.Size()
	}
	return 0
}

// loadedSize is everything a session reads up front (upFrontSize + messages.md), in bytes.
func (sp *Super) loadedSize() int64 {
	return sp.upFrontSize() + sp.messagesSize()
}

func (sp *Super) legacyMemory() bool {
	return isFile(filepath.Join(sp.routerDir(), "memory.md"))
}

const migrateNote = "Legacy memory.md/memory-archive.md found: migrate contents into memory/ (per ROUTER.md), then delete those two files."

const (
	routerUnflushedReasonIdleCold        = "idle_cold_cache"
	routerUnflushedReasonQuotaSwitch     = "quota_switch"
	routerUnflushedReasonContextOverflow = "context_overflow"
	routerUnflushedReasonModelRestart    = "model_restart"
	routerUnflushedReasonRefusalSwitch   = "refusal_switch"
	routerUnflushedReasonFailureSwitch   = "failure_switch"
)

func (p *routerUnflushedPrev) usesTranscriptTail() bool {
	return p != nil && (p.Reason == routerUnflushedReasonQuotaSwitch || p.Reason == routerUnflushedReasonContextOverflow || p.Reason == routerUnflushedReasonModelRestart || p.Reason == routerUnflushedReasonFailureSwitch)
}

// routerUnflushedPrev records a previous router session replaced without a
// memory-flush handover (either lightweight long-idle rotation or a 0-quota
// cold switch) so the replacement session's first prompt can carry one-shot
// pickup context and direct pointers to its archived transcript/history.
type routerUnflushedPrev struct {
	Reason     string // "" / "idle_cold_cache" | "quota_switch"
	Kind       string
	Session    string
	Format     string
	HistoryRef string
	Transcript string
}

func (p *routerUnflushedPrev) hasRef() bool {
	return p != nil && (p.HistoryRef != "" || p.Session != "" || p.Transcript != "")
}

func (p *routerUnflushedPrev) startNote(memPrefix string) string {
	return p.startNoteWithExcerpt(memPrefix, true)
}

func (p *routerUnflushedPrev) startNoteWithExcerpt(memPrefix string, hasExcerpt bool) string {
	if p == nil {
		return ""
	}
	if strings.TrimSpace(memPrefix) == "" {
		memPrefix = "memory"
	}
	var refs []string
	if p.HistoryRef != "" {
		refs = append(refs, "history "+p.HistoryRef)
	}
	if p.Session != "" {
		refs = append(refs, "session "+p.Session)
	}
	if p.Transcript != "" {
		refs = append(refs, "transcript: "+p.Transcript)
	} else if p.Kind != "" {
		refs = append(refs, "kind "+p.Kind)
	}
	if p.Reason == routerUnflushedReasonQuotaSwitch || p.Reason == routerUnflushedReasonContextOverflow || p.Reason == routerUnflushedReasonModelRestart || p.Reason == routerUnflushedReasonRefusalSwitch {
		if len(refs) == 0 && !hasExcerpt {
			return ""
		}
		cause := "cold-switched due to quota exhaustion without a memory handover"
		switch p.Reason {
		case routerUnflushedReasonContextOverflow:
			cause = "hit the context length limit and cold-switched without a memory handover"
		case routerUnflushedReasonModelRestart:
			cause = "hit a model lookup error and cold-restarted without a memory handover"
		case routerUnflushedReasonRefusalSwitch:
			cause = "stopped by an upstream safety classifier and cold-switched to a clean session without a memory handover"
		}
		refPart := ""
		extraRead := ""
		if len(refs) > 0 {
			refPart = " (" + strings.Join(refs, ", ") + ")"
			if p.Transcript != "" {
				extraRead = "read the tail of that transcript"
			} else {
				extraRead = "check that session's history"
			}
		}
		if hasExcerpt {
			if extraRead != "" {
				return fmt.Sprintf("Previous session %s%s. First skim the pre-switch unflushed context below (%s if deeper context is needed); if any unsaved decisions, rules, facts, or task updates are missing from %s/, record them into %s/ while or after handling the events below.\n", cause, refPart, extraRead, memPrefix, memPrefix)
			}
			return fmt.Sprintf("Previous session %s. First skim the pre-switch unflushed context below; if any unsaved decisions, rules, facts, or task updates are missing from %s/, record them into %s/ while or after handling the events below.\n", cause, memPrefix, memPrefix)
		}
		return fmt.Sprintf("Previous session %s%s. If recent context is missing from %s/messages.md, %s and record any unsaved decisions, rules, facts, or task updates into %s/ while or after handling the events below.\n", cause, refPart, memPrefix, extraRead, memPrefix)
	}
	if len(refs) == 0 {
		return ""
	}
	msgPath := memPrefix + "/messages.md"
	if p.Transcript != "" {
		return fmt.Sprintf("Previous session was rotated lightly after long idle without a memory flush (%s). If the incoming message references recent details missing from %s, read the tail of that transcript first.\n", strings.Join(refs, ", "), msgPath)
	}
	return fmt.Sprintf("Previous session was rotated lightly after long idle without a memory flush (%s). If the incoming message references recent details missing from %s, check that session's history first.\n", strings.Join(refs, ", "), msgPath)
}

// sessionStart is the preamble of a fresh session's first prompt.
// Sections follow strict monotonic volatility order to preserve Turn-1..N
// Prompt Cache efficiency:
//  1. Slow-changing up-front files (instructions.md -> notes/index.md -> tasks/index.md)
//  2. Live Hub authoritative anchors (<= 3.5 KiB: workers, open cards/approvals/todos, open topics)
//  3. Deterministic topic-aware sliding window (<= 12 KiB, closed topics filtered, deduped)
//  4. Optional one-shot cold-switch / unflushed pickup block (deduped against layer 3)
//  5. Advisory temporary memory/handoff.md (<= 8 KiB, TTL + session validated)
func (sp *Super) sessionStart() string {
	sp.refreshTasksIndex()
	rep := sp.auditMemoryBudget()
	now := sp.now()

	sp.mu.Lock()
	var prevUnflushed *routerUnflushedPrev
	var prevSnapshot string
	var prevSnapshotIDs map[string]bool
	var excludeTrigIDs map[string]bool
	if sp.routerPrevUnflushed != nil {
		cp := *sp.routerPrevUnflushed
		prevUnflushed = &cp
		if cp.usesTranscriptTail() {
			excludeTrigIDs = sp.queuedRouterTriggerIDsLocked()
		} else {
			prevSnapshot, prevSnapshotIDs = sp.unflushedConversationSnapshotWithIDsLocked(unflushedInjectTurns, unflushedSnapshotMaxBytes)
		}
	}
	expectedHandoffSess := sp.loadLastHandoverSessionLocked()
	hasLiveConv := sp.hasLiveConversationEntriesLocked()
	hubAnchors := sp.buildSessionStartAnchorsLocked(now)
	sp.mu.Unlock()

	var prevExcerpt string
	quotaHasTranscriptTail := false
	if prevUnflushed.usesTranscriptTail() {
		if sp.coldSwitchTranscriptTailDedup(prevUnflushed, excludeTrigIDs, nil, coldSwitchTailMaxMessages, coldSwitchTailMaxBytes) != "" {
			quotaHasTranscriptTail = true
		} else {
			sp.mu.Lock()
			prevSnapshot, prevSnapshotIDs = sp.unflushedConversationSnapshotWithIDsLocked(unflushedInjectTurns, unflushedSnapshotMaxBytes)
			sp.mu.Unlock()
		}
	}

	var slidingWindow string
	var slidingIDs map[string]bool
	if hasLiveConv {
		sp.mu.Lock()
		excludeEntries := sp.queuedTriggerEntryIDsLocked()
		if len(prevSnapshotIDs) > 0 {
			if excludeEntries == nil {
				excludeEntries = make(map[string]bool, len(prevSnapshotIDs))
			}
			for id := range prevSnapshotIDs {
				excludeEntries[id] = true
			}
		}
		slidingWindow, slidingIDs = sp.buildSessionStartSlidingWindowLocked(now, excludeEntries, sessionStartSlidingMaxBytes)
		sp.mu.Unlock()
	}

	if prevUnflushed != nil {
		if prevUnflushed.usesTranscriptTail() && quotaHasTranscriptTail {
			prevExcerpt = sp.coldSwitchTranscriptTailDedup(prevUnflushed, excludeTrigIDs, slidingIDs, coldSwitchTailMaxMessages, coldSwitchTailMaxBytes)
		} else {
			prevExcerpt = prevSnapshot
		}
	}

	rdir := sp.resolvedRouterDir()
	mdir := sp.resolvedMemDir()
	routerDocPath := routerMasterFile
	memPrefix := "memory"
	if rdir != "" {
		routerDocPath = filepath.ToSlash(filepath.Join(rdir, routerMasterFile))
	}
	if mdir != "" {
		memPrefix = filepath.ToSlash(mdir)
	}

	var inlineMem string
	var unreadPaths []string
	if hasLiveConv {
		// Separate budget slot for static files so a large messages.md cannot
		// crowd out instructions/indexes and static files cannot starve the
		// live Hub sliding window.
		inlineMem, unreadPaths = buildSessionStartStaticInlineMemory(mdir, memPrefix, sessionStartInlineMaxFileBytes, sessionStartInlineMaxTotalBytes)
	} else {
		inlineMem, unreadPaths = buildSessionStartInlineMemory(mdir, memPrefix, sessionStartInlineMaxFileBytes, sessionStartInlineMaxTotalBytes)
	}

	var handoffBlock string
	if prevUnflushed == nil {
		handoffBlock = sp.readValidatedHandoff(mdir, expectedHandoffSess, now)
	}

	var b strings.Builder
	if hasLiveConv {
		fmt.Fprintf(&b, "[collie] Session start. If ROUTER.md is not already loaded in your project instructions, read %s; then read %s/instructions.md, %s/notes/index.md, %s/tasks/index.md (skip any file already inlined below). Open individual %s/tasks/<slug>.md files only on demand. Then handle the events below.\n",
			routerDocPath, memPrefix, memPrefix, memPrefix, memPrefix)
	} else {
		fmt.Fprintf(&b, "[collie] Session start. If ROUTER.md is not already loaded in your project instructions, read %s; then read %s/instructions.md, %s/notes/index.md, %s/tasks/index.md, %s/messages.md (skip any file already inlined below). Open individual %s/tasks/<slug>.md files only on demand. Then handle the events below.\n",
			routerDocPath, memPrefix, memPrefix, memPrefix, memPrefix, memPrefix)
	}
	legacy := sp.legacyMemory()
	if legacy {
		legacyPath := "memory.md"
		if rdir != "" {
			legacyPath = filepath.ToSlash(filepath.Join(rdir, "memory.md"))
		}
		fmt.Fprintf(&b, "Also read %s. %s Do that once these events are handled.\n", legacyPath, migrateNote)
	}
	if palsBlock := sp.activePalsStartContext(); palsBlock != "" {
		b.WriteString(palsBlock)
	}
	if rep.OpenTasks > 0 {
		fmt.Fprintf(&b, "%d open task(s) indexed.\n", rep.OpenTasks)
	} else {
		b.WriteString("There are no open tasks.\n")
	}
	if inlineMem != "" {
		if len(unreadPaths) > 0 {
			fmt.Fprintf(&b, "Not inlined (read on demand): %s.\n", strings.Join(unreadPaths, ", "))
		}
		b.WriteString(inlineMem)
	}
	if hubAnchors != "" {
		b.WriteString(hubAnchors)
	}
	if slidingWindow != "" {
		b.WriteString(slidingWindow)
	}
	if note := prevUnflushed.startNoteWithExcerpt(memPrefix, prevExcerpt != ""); note != "" {
		b.WriteString(note)
	}
	b.WriteString(prevExcerpt)
	if handoffBlock != "" {
		b.WriteString(handoffBlock)
	}
	return b.String()
}

const (
	sessionStartMaxPals      = 12
	sessionStartPalNameRunes = 32
	sessionStartPalNoteRunes = 80
)

func collapseAndClipRunes(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	return clipWorkerSummaryRunes(s, maxRunes)
}

// activePalsStartContext builds a compact, secret-free active pals roster for
// the router's session-start preamble (id + name + truncated note only, zero
// addresses/tokens). Returns "" when peer inbox is disabled or no active pals
// exist so ROUTER.md stays churn-free and zero bytes are injected when unused.
func (sp *Super) activePalsStartContext() string {
	if sp == nil || sp.peers == nil {
		return ""
	}
	_, _, enabled := sp.peers.Identity()
	if !enabled {
		return ""
	}
	list, err := sp.peers.ListPeers()
	if err != nil || len(list) == 0 {
		return ""
	}
	var active []*Peer
	for _, p := range list {
		if p != nil && p.Status == "active" {
			active = append(active, p)
		}
	}
	if len(active) == 0 {
		return ""
	}
	sort.Slice(active, func(i, j int) bool { return active[i].ID < active[j].ID })
	var b strings.Builder
	b.WriteString("Active pals (id | name | note):\n")
	shown := len(active)
	if shown > sessionStartMaxPals {
		shown = sessionStartMaxPals
	}
	for i := 0; i < shown; i++ {
		p := active[i]
		name := collapseAndClipRunes(p.Name, sessionStartPalNameRunes)
		if name == "" {
			name = p.ID
		}
		note := collapseAndClipRunes(p.Note, sessionStartPalNoteRunes)
		autoTag := ""
		if sp.isPeerAutoApproved(p.ID, p) {
			autoTag = " [auto-send]"
		}
		if note != "" {
			fmt.Fprintf(&b, "- %s | %s | %s%s\n", p.ID, name, note, autoTag)
		} else {
			fmt.Fprintf(&b, "- %s | %s%s\n", p.ID, name, autoTag)
		}
	}
	if extra := len(active) - shown; extra > 0 {
		fmt.Fprintf(&b, "- ... (+%d more; run `%s peer ls`)\n", extra, sp.cliBin())
	}
	if circles, cerr := sp.peers.ListCircles(); cerr == nil && len(circles) > 0 {
		const maxStartCircles = 8
		b.WriteString("Pal circles (id | name | topic | members):\n")
		cShown := len(circles)
		if cShown > maxStartCircles {
			cShown = maxStartCircles
		}
		for i := 0; i < cShown; i++ {
			c := circles[i]
			cname := collapseAndClipRunes(c.Name, sessionStartPalNameRunes)
			if cname == "" {
				cname = c.ID
			}
			topicCol := "-"
			if c.Topic != "" {
				topicCol = "#" + c.Topic
			}
			fmt.Fprintf(&b, "- %s | %s | %s | %s\n", c.ID, cname, topicCol, strings.Join(c.MemberIDs, ","))
		}
		if extra := len(circles) - cShown; extra > 0 {
			fmt.Fprintf(&b, "- ... (+%d more; run `%s peer circle ls`)\n", extra, sp.cliBin())
		}
	}
	return b.String()
}

// memFiles lists the memory directory for the web UI (relative paths).
func (sp *Super) memFiles() []*memFile {
	var out []*memFile
	root := sp.memDir()
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		if f := readMemFile(p); f != nil {
			rel, _ := filepath.Rel(root, p)
			f.Name = filepath.ToSlash(rel)
			out = append(out, f)
		}
		return nil
	})
	for _, name := range []string{"memory.md", "memory-archive.md"} {
		if f := readMemFile(filepath.Join(sp.routerDir(), name)); f != nil {
			f.Name, f.Legacy = name, true
			out = append(out, f)
		}
	}
	return out
}

// memoryRules lets Collie (and its unattended dream session) keep memory/ and
// run read-only lookups without asking: by relative and absolute/resolved path.
func memoryRules(dir string) []string {
	var r []string
	paths := []string{"memory/**", "dreams/**", "memory.md", "memory-archive.md"}
	for _, p := range paths {
		r = append(r, "Read("+p+")", "Edit("+p+")", "Write("+p+")")
	}
	r = append(r, "Read(dream/**)")
	dirs := dedupCleanPaths(dir)
	for _, d := range dirs {
		abs := "/" + strings.TrimPrefix(d, "/") // Claude Code writes absolute paths as //path
		for _, p := range paths {
			r = append(r, "Read(/"+abs+"/"+p+")", "Edit(/"+abs+"/"+p+")", "Write(/"+abs+"/"+p+")")
		}
		r = append(r, "Read(/"+abs+"/dream/**)")
	}
	bases := append([]string{""}, dirs...)
	for i, base := range bases {
		if i > 0 {
			base += "/"
		}
		r = append(r, "Bash(mkdir -p "+base+"memory:*)", "Bash(mv "+base+"memory:*)", "Bash(rm "+base+"memory.md:*)", "Bash(rm "+base+"memory-archive.md:*)")
	}
	for _, c := range []string{"ls", "find", "du", "df", "wc", "cat", "head", "tail", "sort", "grep", "stat", "echo", "date"} {
		r = append(r, "Bash("+c+":*)")
	}
	// Read-only git inspection for memory/dream inventory when AskPermissions is enabled.
	r = append(r, "Bash(git status:*)", "Bash(git worktree list:*)", "Bash(git branch:*)")
	return r
}
