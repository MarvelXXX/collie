package collie

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// SubagentCall carries structured metadata for a subagent invocation tool call
// (Antigravity invoke_subagent/swarm, Claude Agent/Task, Codex spawn_agent).
type SubagentCall struct {
	Type   string `json:"type,omitempty"`
	Role   string `json:"role,omitempty"`
	Prompt string `json:"prompt,omitempty"`
	Model  string `json:"model,omitempty"`
	ID     string `json:"id,omitempty"`
}

// DiffStat summarizes line-level additions and removals for an edit tool call.
type DiffStat struct {
	Added   int `json:"added,omitempty"`
	Removed int `json:"removed,omitempty"`
}

// Message is one entry of the conversation view that wraps an agent terminal.
type Message struct {
	Kind string `json:"kind"` // user | assistant | thought | tool | ask | compaction | retry
	Text string `json:"text,omitempty"`
	Name string `json:"name,omitempty"`
	// ask: the agent's question to the human (Claude's AskUserQuestion, or
	// the Claude app's end-of-turn box); Options are its answers' labels,
	// Output the answer once given, Input a recap that came with it.
	Options    []string      `json:"options,omitempty"`
	Input      string        `json:"input,omitempty"`
	Detail     string        `json:"detail,omitempty"`
	Output     string        `json:"output,omitempty"`
	Error      bool          `json:"error,omitempty"`
	Subagent   *SubagentCall `json:"subagent,omitempty"`
	Phase      string        `json:"phase,omitempty"`       // assistant: "interim" (timeline note) | ""/"final" (default)
	TurnID     string        `json:"turn_id,omitempty"`     // turn grouping key, advances on each user message
	StepID     string        `json:"step_id,omitempty"`     // stable disclosure key (tool_call_id / byte-offset)
	Category   string        `json:"category,omitempty"`    // tool semantic category: read | search | edit | command | subagent | web
	Status     string        `json:"status,omitempty"`      // running | done | error | interrupted | canceled
	Summary    string        `json:"summary,omitempty"`     // thought first-line summary / tool single-line target
	Diff       string        `json:"diff,omitempty"`        // optional unified diff for edit tools
	DiffStat   *DiffStat     `json:"diff_stat,omitempty"`   // {added, removed}
	StartedAt  int64         `json:"started_at,omitempty"`  // Unix ms
	DurationMs int64         `json:"duration_ms,omitempty"` // elapsed ms
	Truncated  bool          `json:"truncated,omitempty"`   // thought body clipped at maxThought
	at         int64         // where in the log its line starts
	background bool          // Claude task-notification response, for worker settlement
	rawCmd     string        // unexported full command before display clipping
}

// transcript incrementally parses an agent's JSONL session log.
type transcript struct {
	path               string
	format             string // claude | codex | agy | acp | cursor-store | cursor-transcript
	offset             int64
	fileMod            int64 // file-backed logs: last stat mtime (unix nano)
	storeMod           int64 // cursor-store: stat fingerprint of last SQLite read
	msgs               []*Message
	tools              map[string]*Message
	pending            []*Message // agy: tool calls waiting for their output, in order
	lastID             string
	turnID             string   // current turn_id (immutable byte-offset key of the turn's user line)
	lastPlan           *Message // latest update_steps / TodoWrite / update_plan tool call across the full log
	dropped            int      // messages trimmed off the front, so positions stay stable
	userCount          int      // monotonic total user messages parsed in this transcript
	rawAssistantCount  int      // monotonic count of raw assistant/reasoning/tool records parsed
	lastForegroundRaw  int      // ordinal of the last raw assistant record outside a task notification
	lastRawAssistantAt int64    // timestamp of lastForegroundRaw
	lastBackgroundRaw  int      // ordinal of the last raw assistant record in a task notification
	lastBackgroundAt   int64    // timestamp of lastBackgroundRaw
	backgroundTurn     bool     // current Claude input came from a background task notification
	partial            bool     // offset may be mid-line: skip to the next line first
	began              int64    // where reading started (0: the top of the log)
	lineAt             int64    // where the line being parsed starts
	limit              int64    // stop reading here (0: at the end)
	parseErr           bool     // true when a non-blank JSONL line failed JSON or field-type decoding
	strict             bool     // true during shutdown full-file verification
}

func (t *transcript) noteRawAssistant(tsMs int64) {
	t.rawAssistantCount++
	if t.backgroundTurn {
		t.lastBackgroundRaw = t.rawAssistantCount
		t.lastBackgroundAt = max(t.lastBackgroundAt, tsMs)
	} else {
		t.lastForegroundRaw = t.rawAssistantCount
		t.lastRawAssistantAt = max(t.lastRawAssistantAt, tsMs)
	}
}

const (
	maxMessages              = 60       // what a viewer gets first; older ones load on demand
	maxTailTurnMessages      = 240      // bounded lookback for a single long turn without a user boundary in the last maxMessages
	maxTailTurnBytes         = 4 << 20  // max tail byte window grown while looking back for a single long turn's starting user
	maxStrictTranscriptBytes = 64 << 20 // upper bound for full-file shutdown transcript verification
	maxOutput                = 1600
	maxInput                 = 400
	maxDetail                = 2400
	maxThought               = 8000
	maxDiff                  = 4000
)

// resolveTranscriptPath maps Antigravity's compact transcript.jsonl to its
// sibling transcript_full.jsonl when present, since transcript.jsonl clips
// long fields while transcript_full.jsonl keeps the full text line for line.
func resolveTranscriptPath(path, format string) string {
	if format == "agy" && strings.HasSuffix(path, "transcript.jsonl") {
		if full := strings.TrimSuffix(path, "transcript.jsonl") + "transcript_full.jsonl"; full != path && isFile(full) {
			return full
		}
	}
	return path
}

func newTranscript(path, format string) *transcript {
	path = resolveTranscriptPath(path, format)
	return &transcript{path: path, format: format, tools: map[string]*Message{}}
}

func clipRaw(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + " …"
}

func clip(s string, n int) string {
	return clipRaw(strings.TrimSpace(s), n)
}

func clipThoughtRaw(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	return clipRaw(s, n), true
}

func clipThought(s string, n int) (string, bool) {
	return clipThoughtRaw(strings.TrimSpace(s), n)
}

// update reads any complete lines appended since the last call. It reports
// whether the conversation changed.
func (t *transcript) update() bool {
	if t.format == "cursor-store" {
		return t.loadCursorStore(false)
	}
	// If an Antigravity session was opened while only compact transcript.jsonl
	// existed and sibling transcript_full.jsonl appeared afterwards, upgrade to
	// the full log once it has caught up so truncated_fields never persist in
	// live views.
	if t.limit == 0 && t.format == "agy" && strings.HasSuffix(t.path, "transcript.jsonl") {
		if full := resolveTranscriptPath(t.path, t.format); full != t.path {
			if ffi, err := os.Stat(full); err == nil && ffi.Mode().IsRegular() && ffi.Size() > 0 {
				next := newTranscript(full, t.format)
				if ffi.Size() > 1<<20 {
					next.openTail()
				} else {
					next.update()
				}
				if len(next.msgs) > 0 && (ffi.Size() > 1<<20 || len(next.msgs) >= len(t.msgs)) {
					*t = *next
					return true
				}
			}
		}
	}
	if fi, err := os.Stat(t.path); err != nil || (fi.Size() == t.offset && fi.ModTime().UnixNano() == t.fileMod && t.fileMod != 0) {
		return false
	}
	f, fi, err := openRegularFileNoBlock(t.path)
	if err != nil {
		return false
	}
	defer f.Close()
	modNano := fi.ModTime().UnixNano()
	if fi.Size() == t.offset && modNano == t.fileMod && t.fileMod != 0 {
		return false
	}
	if fi.Size() < t.offset || (fi.Size() == t.offset && modNano != t.fileMod && t.fileMod != 0) { // rewritten
		*t = *newTranscript(t.path, t.format)
	}
	f.Seek(t.offset, io.SeekStart)
	r := bufio.NewReaderSize(f, 1<<20)
	if t.partial {
		skip, err := r.ReadBytes('\n')
		if err != nil {
			return false
		}
		t.offset += int64(len(skip))
		t.partial = false
		t.began = t.offset
	}
	changed := false
	for t.limit == 0 || t.offset < t.limit {
		line, err := r.ReadBytes('\n')
		if err != nil { // incomplete trailing line: retry next tick
			break
		}
		t.lineAt = t.offset
		t.offset += int64(len(line))
		changed = t.line(line) || changed
	}
	t.fileMod = modNano
	if len(t.msgs) > maxMessages*2 && t.limit == 0 { // a bounded read keeps all it reads
		if len(t.msgs) > maxTailTurnMessages || t.hasUserInLast(maxMessages) {
			if keepFrom := t.tailStart(); keepFrom > 0 {
				t.dropped += keepFrom
				t.msgs = append([]*Message(nil), t.msgs[keepFrom:]...)
			}
		}
	}
	return changed
}

// readFreshStrictTranscript independently re-opens and validates a transcript
// file from disk for shutdown verification. It uses non-blocking open on Unix
// so FIFOs never stall before regular-file verification, rejects missing/
// unreadable/non-regular/empty/oversized files, rejects unterminated or
// malformed/wrong-type JSONL lines, and reads the entire file so long turns
// exceeding UI display limits are never truncated.
func readFreshStrictTranscript(path, format string) (*transcript, bool) {
	path = resolveTranscriptPath(path, format)
	if path == "" {
		return nil, false
	}
	if format == "cursor-store" {
		fi, err := os.Stat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
			return nil, false
		}
		tr := newTranscript(path, format)
		tr.loadCursorStore(false)
		if tr.parseErr || len(tr.msgs) == 0 {
			return nil, false
		}
		return tr, true
	}
	f, fi, err := openRegularFileNoBlock(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if fi.Size() <= 0 || fi.Size() > maxStrictTranscriptBytes {
		return nil, false
	}
	tr := newTranscript(path, format)
	tr.strict = true
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if err == io.EOF {
				if len(line) > 0 {
					// Unterminated trailing line: write in flight or truncated.
					return nil, false
				}
				break
			}
			return nil, false
		}
		tr.lineAt = tr.offset
		tr.offset += int64(len(line))
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if !strictValidateJSONLine(tr.format, line) {
			return nil, false
		}
		tr.line(line)
		if tr.parseErr {
			return nil, false
		}
	}
	if tr.offset != fi.Size() || tr.parseErr || len(tr.msgs) == 0 {
		return nil, false
	}
	tr.fileMod = fi.ModTime().UnixNano()
	return tr, true
}

func strictJSONObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func strictJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false
	}
	return s, true
}

func strictJSONStringOrArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	// Tool-call-only assistant/user records legitimately carry "content": null.
	if bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	if trimmed[0] != '"' && trimmed[0] != '[' {
		return false
	}
	if trimmed[0] == '"' {
		var s string
		return json.Unmarshal(trimmed, &s) == nil
	}
	var arr []json.RawMessage
	return json.Unmarshal(trimmed, &arr) == nil
}

// strictValidateJSONLine rejects non-object JSONL rows (including bare null)
// and null or wrong-type required fields on known event types before Go's
// struct unmarshaler silently coerces JSON null into zero values.
func strictValidateJSONLine(format string, line []byte) bool {
	obj, ok := strictJSONObject(line)
	if !ok {
		return false
	}
	switch format {
	case "codex":
		typ, ok := strictJSONString(obj["type"])
		if !ok {
			return false
		}
		if typ != "response_item" && typ != "event_msg" {
			return true
		}
		payload, ok := strictJSONObject(obj["payload"])
		if !ok {
			return false
		}
		pType, ok := strictJSONString(payload["type"])
		if !ok {
			return false
		}
		if typ == "event_msg" {
			if pType == "user_message" || pType == "error" {
				_, ok := strictJSONString(payload["message"])
				return ok
			}
			return true
		}
		if pType == "message" {
			role, ok := strictJSONString(payload["role"])
			if !ok {
				return false
			}
			if role == "user" || role == "assistant" {
				raw, exists := payload["content"]
				return exists && strictJSONStringOrArray(raw)
			}
		}
		return true
	case "agy":
		typ, ok := strictJSONString(obj["type"])
		if !ok {
			return false
		}
		if typ == "USER_INPUT" {
			_, ok := strictJSONString(obj["content"])
			return ok
		}
		if typ == "PLANNER_RESPONSE" || typ == "GENERIC" || typ == "ERROR_MESSAGE" {
			if raw, exists := obj["content"]; exists {
				// Tool-call-only planner records may use content: null.
				if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
					return true
				}
				if _, ok := strictJSONString(raw); !ok {
					return false
				}
			}
		}
		return true
	case "cursor-transcript":
		typRaw, hasType := obj["type"]
		roleRaw, hasRole := obj["role"]
		if !hasType && !hasRole {
			return false
		}
		if hasType {
			if _, ok := strictJSONString(typRaw); !ok {
				return false
			}
		}
		if hasRole {
			role, ok := strictJSONString(roleRaw)
			if !ok {
				return false
			}
			if role == "user" || role == "assistant" {
				msg, ok := strictJSONObject(obj["message"])
				if !ok {
					return false
				}
				raw, exists := msg["content"]
				return exists && strictJSONStringOrArray(raw)
			}
		}
		return true
	case "doubao", "cursor", "pi", "omp", "acp":
		typ, ok := strictJSONString(obj["type"])
		if !ok {
			return false
		}
		switch typ {
		case "user", "thought_chunk", "thought", "assistant_chunk", "assistant", "error":
			_, ok := strictJSONString(obj["text"])
			return ok
		case "tool":
			for _, k := range []string{"id", "title", "kind", "status", "input", "output", "diff"} {
				if raw, exists := obj[k]; exists {
					if _, ok := strictJSONString(raw); !ok {
						return false
					}
				}
			}
		}
		return true
	default: // claude
		typ, ok := strictJSONString(obj["type"])
		if !ok {
			return false
		}
		if typ == "user" || typ == "assistant" {
			msg, ok := strictJSONObject(obj["message"])
			if !ok {
				return false
			}
			raw, exists := msg["content"]
			if typ == "user" || exists {
				return exists && strictJSONStringOrArray(raw)
			}
		}
		return true
	}
}

// openTail reads only the end of a long log: enough of it to fill the view,
// growing the window when the last few megabytes hold too few messages or when
// a single long turn has not yet reached its starting user message within the
// bounded lookback cap. A 40 MB Claude session otherwise takes most of a second
// to open.
func (t *transcript) openTail() {
	if t.format == "cursor-store" {
		t.loadCursorStore(true)
		return
	}
	fi, err := os.Stat(t.path)
	if err != nil {
		return
	}
	for win := int64(1 << 20); ; win *= 4 {
		*t = *newTranscript(t.path, t.format)
		if win >= fi.Size() {
			t.update()
			return
		}
		t.offset, t.partial = fi.Size()-win, true
		t.update()
		if len(t.msgs) >= maxMessages/2 {
			if !t.viewHasUser() && len(t.msgs) < maxTailTurnMessages && t.dropped == 0 && win < maxTailTurnBytes {
				continue
			}
			if t.lastPlan == nil && t.began > 0 {
				t.lastPlan = findLatestPlanBefore(t.path, t.format, t.began)
			}
			return
		}
	}
}

func isPlanToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "update_steps", "todowrite", "todo_write", "update_plan":
		return true
	}
	return false
}

func isPlanMessage(m *Message) bool {
	if m == nil || m.Kind != "tool" || !isPlanToolName(m.Name) {
		return false
	}
	return strings.TrimSpace(m.Detail) != "" || strings.TrimSpace(m.Input) != ""
}

const (
	planScanDefaultChunk = 512 << 10
	planScanMaxLineChunk = 16 << 20
	planScanMaxBackScan  = 64 << 20
	planScanACPOverlap   = 64 << 10
)

func isACPFormat(format string) bool {
	return format == "doubao" || format == "cursor" || format == "pi" || format == "omp" || format == "acp"
}

func hasPrefixASCIIFold(b []byte, lower string) bool {
	if len(b) < len(lower) {
		return false
	}
	for i := 0; i < len(lower); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

func chunkHasPlanMarker(b []byte) bool {
	if len(b) < len("todowrite") {
		return false
	}
	last := len(b) - len("todowrite")
	for i := 0; i <= last; i++ {
		switch b[i] {
		case 'u', 'U':
			if hasPrefixASCIIFold(b[i+1:], "pdate_") {
				rest := b[i+len("update_"):]
				if hasPrefixASCIIFold(rest, "steps") || hasPrefixASCIIFold(rest, "plan") {
					return true
				}
			}
		case 't', 'T':
			if hasPrefixASCIIFold(b[i+1:], "odo") {
				rest := b[i+len("todo"):]
				if hasPrefixASCIIFold(rest, "write") || hasPrefixASCIIFold(rest, "_write") {
					return true
				}
			}
		}
	}
	return false
}

// findLineStartAtOrBefore locates the byte offset of the line start at or
// immediately before anchor. It returns (offset, true) when offset starts on a
// line boundary (0 or immediately after '\n'), or (anchor, false) if a single
// line spans more than maxBack bytes before anchor.
func findLineStartAtOrBefore(f *os.File, anchor, maxBack int64) (int64, bool) {
	if anchor <= 0 {
		return 0, true
	}
	floor := int64(0)
	if anchor > maxBack {
		floor = anchor - maxBack
	}
	end := anchor
	step := int64(4 << 10)
	var buf []byte
	for end > floor {
		start := end - step
		if start < floor {
			start = floor
		}
		want := int(end - start)
		if cap(buf) < want {
			buf = make([]byte, want)
		} else {
			buf = buf[:want]
		}
		n, _ := f.ReadAt(buf, start)
		if n < want {
			return anchor, false
		}
		if idx := bytes.LastIndexByte(buf[:n], '\n'); idx >= 0 {
			return start + int64(idx) + 1, true
		}
		if start == 0 {
			return 0, true
		}
		end = start
		if step < planScanDefaultChunk {
			step *= 4
			if step > planScanDefaultChunk {
				step = planScanDefaultChunk
			}
		}
	}
	return anchor, false
}

// findLatestPlanInRange scans backwards within [minStart, before) for the most
// recent structured plan/todo tool call. When minStartAligned is true, minStart
// is known to lie on a line boundary and is not skipped to the next '\n'.
func findLatestPlanInRange(f *os.File, format string, minStart, before int64, minStartAligned bool) *Message {
	if before <= 0 || minStart >= before {
		return nil
	}
	if minStart < 0 {
		minStart = 0
		minStartAligned = true
	}
	if before-minStart > planScanMaxBackScan {
		minStart = before - planScanMaxBackScan
		minStartAligned = false
	}
	if minStart == 0 {
		minStartAligned = true
	}
	isACP := isACPFormat(format)
	end := before
	chunkSize := int64(planScanDefaultChunk)
	var buf []byte
	for end > minStart {
		start := end - chunkSize
		if start < minStart {
			start = minStart
		}
		readEnd := end
		if isACP && end < before {
			readEnd = end + planScanACPOverlap
			if readEnd > before {
				readEnd = before
			}
		}
		want := int(readEnd - start)
		if cap(buf) < want {
			buf = make([]byte, want)
		} else {
			buf = buf[:want]
		}
		n, _ := f.ReadAt(buf, start)
		if n <= 0 {
			break
		}
		buf = buf[:n]
		coreLen := int(end - start)
		if coreLen > len(buf) {
			coreLen = len(buf)
		}
		var aligned []byte
		var nextEnd int64
		if start > minStart || !minStartAligned {
			nl := bytes.IndexByte(buf[:coreLen], '\n')
			if nl < 0 || nl == coreLen-1 || start+int64(nl)+1 >= end {
				if start == minStart || chunkSize >= planScanMaxLineChunk {
					break
				}
				chunkSize *= 2
				continue
			}
			aligned = buf[nl+1:]
			if start == minStart {
				nextEnd = minStart
			} else {
				nextEnd = start + int64(nl) + 1
			}
		} else {
			aligned = buf
			nextEnd = minStart
		}
		if readEnd > end && readEnd < before {
			if lastNL := bytes.LastIndexByte(aligned, '\n'); lastNL >= 0 {
				aligned = aligned[:lastNL+1]
			}
		}
		chunkSize = planScanDefaultChunk
		if chunkHasPlanMarker(aligned) {
			lines := bytes.Split(aligned, []byte{'\n'})
			if isACP {
				tmp := &transcript{format: format, tools: map[string]*Message{}}
				for _, ln := range lines {
					if len(ln) > 0 {
						tmp.line(ln)
					}
				}
				if tmp.lastPlan != nil {
					return tmp.lastPlan
				}
			} else {
				for i := len(lines) - 1; i >= 0; i-- {
					ln := lines[i]
					if len(ln) == 0 || !chunkHasPlanMarker(ln) {
						continue
					}
					tmp := &transcript{format: format, tools: map[string]*Message{}}
					tmp.line(ln)
					if tmp.lastPlan != nil {
						return tmp.lastPlan
					}
				}
			}
		}
		end = nextEnd
	}
	return nil
}

// findLatestPlanBefore scans backwards from `before` for the most recent
// structured plan/todo tool call when openTail's initial byte window started
// past the last update_steps / TodoWrite / update_plan entry.
func findLatestPlanBefore(path, format string, before int64) *Message {
	if before <= 0 || path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	minStart := int64(0)
	if before > planScanMaxBackScan {
		minStart = before - planScanMaxBackScan
	}
	return findLatestPlanInRange(f, format, minStart, before, minStart == 0)
}

// findLatestPlanIncremental scans only the newly appended region starting at
// the line boundary near prevSize (plus a 64 KiB lookback for ACP tool call
// updates that span separate JSONL lines).
func findLatestPlanIncremental(path, format string, prevSize, before int64) (*Message, bool) {
	if before <= 0 || path == "" {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	anchor := prevSize
	if isACPFormat(format) {
		anchor -= planScanACPOverlap
		if anchor < 0 {
			anchor = 0
		}
	}
	if before-anchor > planScanMaxBackScan {
		return findLatestPlanInRange(f, format, before-planScanMaxBackScan, before, false), true
	}
	minStart, aligned := findLineStartAtOrBefore(f, anchor, planScanMaxLineChunk)
	return findLatestPlanInRange(f, format, minStart, before, aligned), true
}

// TodoProgress summarizes an active agent's latest structured plan/todo list
// (from update_steps / TodoWrite / update_plan) for compact sidebar display.
type TodoProgress struct {
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Step    int    `json:"step,omitempty"`    // 1-based active step index (or Done when none active)
	Current string `json:"current,omitempty"` // active step title (empty when all done)
}

type todoCacheEntry struct {
	size    int64
	modNano int64
	format  string
	todo    *TodoProgress
}

var todoCache = struct {
	sync.Mutex
	m map[string]todoCacheEntry
}{m: map[string]todoCacheEntry{}}

func cloneTodoProgress(p *TodoProgress) *TodoProgress {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func parseTodoProgressFromPlan(m *Message) *TodoProgress {
	if !isPlanMessage(m) {
		return nil
	}
	var done, total int
	activeIdx := -1
	var activeTitle, firstPending, firstTitle string

	if det := strings.TrimSpace(m.Detail); det != "" {
		for _, rawLine := range strings.Split(det, "\n") {
			ln := strings.TrimSpace(rawLine)
			if len(ln) < 5 || ln[0] != '[' || ln[2] != ']' || ln[3] != ' ' {
				continue
			}
			title := strings.TrimSpace(ln[4:])
			if title == "" {
				continue
			}
			switch ln[1] {
			case 'x', 'X':
				done++
			case '>':
				if activeIdx < 0 {
					activeIdx = total
					activeTitle = title
				}
			case ' ':
				if firstPending == "" {
					firstPending = title
				}
			case '-', '!':
			default:
				continue
			}
			if firstTitle == "" {
				firstTitle = title
			}
			total++
		}
	}

	if total == 0 {
		raw := strings.TrimSpace(m.Detail)
		if raw == "" {
			raw = strings.TrimSpace(m.Input)
		}
		if strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[") {
			var parsed any
			if json.Unmarshal([]byte(raw), &parsed) == nil {
				var arr []any
				switch v := parsed.(type) {
				case []any:
					arr = v
				case map[string]any:
					if rawSteps, ok := lookupArg(v, "steps", "todos", "plan"); ok {
						arr, _ = rawSteps.([]any)
					}
				}
				for _, item := range arr {
					step, ok := item.(map[string]any)
					if !ok {
						continue
					}
					title := argString(step, "title", "content", "step", "activeForm")
					if title == "" {
						continue
					}
					st := strings.ToLower(argString(step, "status"))
					switch st {
					case "done", "completed":
						done++
					case "in_progress", "running", "active":
						if activeIdx < 0 {
							activeIdx = total
							activeTitle = title
						}
					case "skipped", "cancelled", "canceled", "failed", "error":
					default:
						if firstPending == "" {
							firstPending = title
						}
					}
					if firstTitle == "" {
						firstTitle = title
					}
					total++
				}
			}
		}
	}

	if total == 0 {
		return nil
	}
	step := done
	current := ""
	if activeIdx >= 0 {
		step = activeIdx + 1
		current = activeTitle
	} else if done < total {
		current = firstNonEmpty(firstPending, firstTitle)
	}
	if current != "" {
		current = clipWorkerSummaryRunes(strings.Join(strings.Fields(current), " "), 80)
	}
	return &TodoProgress{Done: done, Total: total, Step: step, Current: current}
}

// transcriptTodoProgress returns the latest structured todo/plan progress from
// a transcript file, reusing chat.go's reverse plan scanner with a stat-keyed
// cache so unchanged logs incur zero file reads and pure-append active logs
// only scan newly appended bytes.
func transcriptTodoProgress(path, format string) *TodoProgress {
	path = resolveTranscriptPath(strings.TrimSpace(path), format)
	if path == "" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() <= 0 {
		todoCache.Lock()
		delete(todoCache.m, path)
		todoCache.Unlock()
		return nil
	}
	size, modNano := fi.Size(), fi.ModTime().UnixNano()
	todoCache.Lock()
	ent, hasEnt := todoCache.m[path]
	todoCache.Unlock()
	if hasEnt && ent.size == size && ent.modNano == modNano && ent.format == format {
		return cloneTodoProgress(ent.todo)
	}

	var todo *TodoProgress
	if hasEnt && ent.format == format && ent.size > 0 && ent.size < size {
		plan, ok := findLatestPlanIncremental(path, format, ent.size, size)
		if !ok {
			return nil
		}
		if plan != nil {
			todo = parseTodoProgressFromPlan(plan)
		} else {
			todo = cloneTodoProgress(ent.todo)
		}
	} else {
		plan := findLatestPlanBefore(path, format, size)
		todo = parseTodoProgressFromPlan(plan)
	}

	todoCache.Lock()
	if len(todoCache.m) >= 128 {
		todoCache.m = map[string]todoCacheEntry{}
	}
	todoCache.m[path] = todoCacheEntry{size: size, modNano: modNano, format: format, todo: cloneTodoProgress(todo)}
	todoCache.Unlock()
	return todo
}

// msgSync sends a transcript to one viewer as patches: the first carries the
// whole view, later ones only the messages from the first one that changed
// (a tool call gets its output, a new message lands), or a compact append_text
// delta when only the trailing assistant message grew its text suffix.
type msgSync struct {
	hasSent  bool
	base     int
	sent     []msgSnapshot
	hasPlan  bool
	sentPlan msgSnapshot
}

// msgSnapshot holds a comparable value snapshot of Message so msgSync.patch
// can diff a 60-message view in O(N) pointer/header comparisons with zero
// json.Marshal allocations per tick.
type msgSnapshot struct {
	kind, text, name, input, detail, output, phase, turnID, stepID, category, status, summary, diff string
	errFlag, truncated                                                                              bool
	startedAt, durationMs                                                                           int64
	options                                                                                         []string
	hasSubagent                                                                                     bool
	subagent                                                                                        SubagentCall
	hasDiffStat                                                                                     bool
	diffStat                                                                                        DiffStat
}

func snapshotMessage(m *Message) msgSnapshot {
	if m == nil {
		return msgSnapshot{}
	}
	s := msgSnapshot{
		kind:       m.Kind,
		text:       m.Text,
		name:       m.Name,
		input:      m.Input,
		detail:     m.Detail,
		output:     m.Output,
		phase:      m.Phase,
		turnID:     m.TurnID,
		stepID:     m.StepID,
		category:   m.Category,
		status:     m.Status,
		summary:    m.Summary,
		diff:       m.Diff,
		errFlag:    m.Error,
		truncated:  m.Truncated,
		startedAt:  m.StartedAt,
		durationMs: m.DurationMs,
	}
	if len(m.Options) > 0 {
		s.options = append([]string(nil), m.Options...)
	}
	if m.Subagent != nil {
		s.hasSubagent = true
		s.subagent = *m.Subagent
	}
	if m.DiffStat != nil {
		s.hasDiffStat = true
		s.diffStat = *m.DiffStat
	}
	return s
}

func msgSnapshotMetaEqual(s *msgSnapshot, m *Message) bool {
	if m == nil {
		return false
	}
	if s.kind != m.Kind || s.name != m.Name || s.input != m.Input || s.detail != m.Detail ||
		s.output != m.Output || s.phase != m.Phase || s.turnID != m.TurnID || s.stepID != m.StepID ||
		s.category != m.Category || s.status != m.Status || s.summary != m.Summary || s.diff != m.Diff ||
		s.errFlag != m.Error || s.truncated != m.Truncated || s.startedAt != m.StartedAt || s.durationMs != m.DurationMs {
		return false
	}
	if len(s.options) != len(m.Options) {
		return false
	}
	for i := range s.options {
		if s.options[i] != m.Options[i] {
			return false
		}
	}
	if s.hasSubagent != (m.Subagent != nil) || (s.hasSubagent && s.subagent != *m.Subagent) {
		return false
	}
	if s.hasDiffStat != (m.DiffStat != nil) || (s.hasDiffStat && s.diffStat != *m.DiffStat) {
		return false
	}
	return true
}

func msgSnapshotEqual(s *msgSnapshot, m *Message) bool {
	return m != nil && s.text == m.Text && msgSnapshotMetaEqual(s, m)
}

func isAppendOnlyAssistantText(prev *msgSnapshot, cur *Message) bool {
	if cur == nil || prev.kind != "assistant" || cur.Kind != "assistant" {
		return false
	}
	if len(cur.Text) <= len(prev.text) || !strings.HasPrefix(cur.Text, prev.text) {
		return false
	}
	return msgSnapshotMetaEqual(prev, cur)
}

type msgPatch struct {
	Base       int        `json:"base"`                  // position of the first message in the view
	From       int        `json:"from"`                  // position of msgs[0] (or pos for append-only delta)
	Msgs       []*Message `json:"msgs,omitempty"`        // full messages from From onwards
	Pos        *int       `json:"pos,omitempty"`         // absolute index of target message for append_text delta
	AppendText string     `json:"append_text,omitempty"` // text suffix appended to the message at Pos
	Earlier    int64      `json:"earlier,omitempty"`     // cursor for older messages (see earlier)
	Plan       *Message   `json:"plan,omitempty"`        // latest plan tool message even when older than the tail view
}

func (p msgPatch) MarshalJSON() ([]byte, error) {
	if p.Pos != nil && p.AppendText != "" {
		type deltaPatch struct {
			Base       int      `json:"base"`
			From       int      `json:"from"`
			Pos        *int     `json:"pos"`
			AppendText string   `json:"append_text"`
			Earlier    int64    `json:"earlier,omitempty"`
			Plan       *Message `json:"plan,omitempty"`
		}
		return json.Marshal(deltaPatch{
			Base:       p.Base,
			From:       p.From,
			Pos:        p.Pos,
			AppendText: p.AppendText,
			Earlier:    p.Earlier,
			Plan:       p.Plan,
		})
	}
	msgs := p.Msgs
	if msgs == nil {
		msgs = []*Message{}
	}
	type fullPatch struct {
		Base    int        `json:"base"`
		From    int        `json:"from"`
		Msgs    []*Message `json:"msgs"`
		Earlier int64      `json:"earlier,omitempty"`
		Plan    *Message   `json:"plan,omitempty"`
	}
	return json.Marshal(fullPatch{
		Base:    p.Base,
		From:    p.From,
		Msgs:    msgs,
		Earlier: p.Earlier,
		Plan:    p.Plan,
	})
}

// patch: what changed since the last call, or nil.
func (m *msgSync) patch(t *transcript) *msgPatch {
	view := t.view()
	base := t.dropped + len(t.msgs) - len(view)
	initial := !m.hasSent
	planChanged := m.hasPlan != (t.lastPlan != nil) || (m.hasPlan && !msgSnapshotEqual(&m.sentPlan, t.lastPlan))

	from := base + len(view)
	if initial {
		from = base
	} else {
		for i, msg := range view {
			oldIdx := (base + i) - m.base
			if oldIdx < 0 || oldIdx >= len(m.sent) || !msgSnapshotEqual(&m.sent[oldIdx], msg) {
				from = base + i
				break
			}
		}
		if from == base+len(view) && base == m.base && len(m.sent) == len(view) && !planChanged {
			return nil
		}
		// Fast path: only the trailing assistant message appended text.
		if !planChanged && base == m.base && len(m.sent) == len(view) && len(view) > 0 && from == base+len(view)-1 {
			last := len(view) - 1
			if isAppendOnlyAssistantText(&m.sent[last], view[last]) {
				delta := view[last].Text[len(m.sent[last].text):]
				m.sent[last].text = view[last].Text
				pos := from
				return &msgPatch{
					Base:       base,
					From:       from,
					Pos:        &pos,
					AppendText: delta,
					Earlier:    t.earlierCursor(),
				}
			}
		}
	}

	nextSent := make([]msgSnapshot, len(view))
	for i, msg := range view {
		if !initial && base+i < from {
			oldIdx := (base + i) - m.base
			if oldIdx >= 0 && oldIdx < len(m.sent) {
				nextSent[i] = m.sent[oldIdx]
				continue
			}
		}
		nextSent[i] = snapshotMessage(msg)
	}
	m.hasSent = true
	m.base = base
	m.sent = nextSent
	m.hasPlan = t.lastPlan != nil
	if m.hasPlan {
		m.sentPlan = snapshotMessage(t.lastPlan)
	} else {
		m.sentPlan = msgSnapshot{}
	}

	p := &msgPatch{Base: base, From: from, Msgs: append([]*Message{}, view[from-base:]...), Earlier: t.earlierCursor()}
	if t.lastPlan != nil && (initial || planChanged || from == base) {
		p.Plan = t.lastPlan
	}
	return p
}

func (t *transcript) curTurnID() string {
	if t.turnID == "" {
		return "turn-0"
	}
	return t.turnID
}

func (t *transcript) add(m *Message) {
	m.at = t.lineAt
	if m.Kind == "user" && isSystemRetryPrompt(m.Text) {
		m.Kind = "retry"
		m.Text = strings.TrimSpace(m.Text)
	}
	if m.Kind == "user" || m.Kind == "retry" {
		t.backgroundTurn = false
	}
	m.background = t.backgroundTurn
	if m.Kind == "user" {
		t.turnID = fmt.Sprintf("turn-%d", t.lineAt)
		t.userCount++
	}
	if m.TurnID == "" {
		m.TurnID = t.curTurnID()
	}
	if m.StepID == "" && (m.Kind == "tool" || m.Kind == "thought") {
		m.StepID = fmt.Sprintf("%s:%d:%d", m.Kind, t.lineAt, len(t.msgs)+t.dropped)
	}
	if m.Kind == "tool" && m.Summary == "" && m.Input != "" {
		m.Summary = m.Input
	}
	if isPlanMessage(m) {
		t.lastPlan = m
	}
	t.msgs = append(t.msgs, m)
}

// markTurnAssistantsInterim marks any earlier non-error assistant prose in the
// current turn as Phase="interim" once a tool call follows it, so short mid-turn
// commentary collapses onto the vertical execution rail while the final reply
// stays at L1.
func (t *transcript) markTurnAssistantsInterim() {
	tid := t.curTurnID()
	for i := len(t.msgs) - 1; i >= 0; i-- {
		m := t.msgs[i]
		if m.TurnID != tid {
			break
		}
		if m.Kind == "user" || m.Kind == "compaction" || m.Kind == "retry" {
			break
		}
		if m.Kind == "assistant" && m.Phase == "" && !m.Error && !strings.HasPrefix(strings.TrimSpace(m.Text), "⚠") {
			m.Phase = "interim"
		}
	}
}

// finishRunningThoughts settles any in-flight thought steps in the current turn
// once a tool call, assistant message, or next user turn arrives.
func (t *transcript) finishRunningThoughts(tsMs int64) {
	tid := t.curTurnID()
	for i := len(t.msgs) - 1; i >= 0; i-- {
		m := t.msgs[i]
		if m.TurnID != tid || m.Kind == "user" || m.Kind == "compaction" || m.Kind == "retry" {
			break
		}
		if m.Kind == "thought" && m.Status == "running" {
			m.Status = "done"
			if tsMs > 0 && m.StartedAt > 0 && tsMs >= m.StartedAt && m.DurationMs == 0 {
				if d := tsMs - m.StartedAt; d < 10*60*1000 {
					m.DurationMs = d
				}
			}
		}
	}
}

// interruptTailThoughts marks contiguous trailing thought steps in the current
// turn as Status="interrupted" (instead of "done") when an API error interrupts
// the response stream mid-turn, backfilling DurationMs when timestamps exist.
func (t *transcript) interruptTailThoughts(tsMs int64) {
	tid := t.curTurnID()
	for i := len(t.msgs) - 1; i >= 0; i-- {
		m := t.msgs[i]
		if m == nil || m.TurnID != tid || m.Kind != "thought" {
			break
		}
		m.Status = "interrupted"
		if m.DurationMs == 0 && tsMs > 0 && m.StartedAt > 0 && tsMs > m.StartedAt {
			if d := tsMs - m.StartedAt; d < 60*60*1000 {
				m.DurationMs = d
			}
		}
	}
}

func parseTimestampMs(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if ts, ok := parseRFC3339Any(raw); ok {
		return ts.UnixMilli()
	}
	return 0
}

// earlierCursor: where the messages before the view end, or 0 when the view
// starts at the top of the log.
func (t *transcript) earlierCursor() int64 {
	view := t.view()
	if len(view) == 0 || (t.began == 0 && len(view) == len(t.msgs) && t.dropped == 0) {
		return 0
	}
	return view[0].at
}

// earlierMessages reads the messages whose lines start before `before`: the
// last `want` of them, and the cursor for the ones before those (0: none).
// It reads a little past `before` too, so a tool call there gets its output.
func earlierMessages(path, format string, before int64, want int) ([]*Message, int64) {
	if format == "cursor-store" {
		return earlierCursorStoreMessages(path, before, want)
	}
	path = resolveTranscriptPath(path, format)
	fi, err := os.Stat(path)
	if err != nil || before <= 0 {
		return nil, 0
	}
	end := min(fi.Size(), before+1<<20)
	for win := int64(512 << 10); ; win *= 4 {
		t := newTranscript(path, format)
		if start := before - win; start > 0 {
			t.offset, t.partial = start, true
		}
		t.limit = end
		t.update()
		var keep []*Message
		for _, m := range t.msgs {
			if m.at < before {
				keep = append(keep, m)
			}
		}
		// Read from the top of the log: nothing is older than what we have.
		top := t.began == 0
		if len(keep) > want {
			keep = keep[len(keep)-want:]
			return keep, keep[0].at
		}
		if top {
			if t.dropped > 0 && len(keep) > 0 {
				return keep, keep[0].at
			}
			return keep, 0
		}
	}
}

// line parses one complete log line.
func (t *transcript) line(line []byte) bool {
	switch t.format {
	case "codex":
		return t.codexLine(line)
	case "agy":
		return t.agyLine(line)
	case "cursor-transcript":
		return t.cursorTranscriptLine(line)
	case "doubao", "cursor", "pi", "omp", "acp":
		return t.acpLine(line)
	}
	return t.claudeLine(line)
}

func (t *transcript) hasUserInLast(n int) bool {
	start := len(t.msgs) - n
	if start < 0 {
		start = 0
	}
	for i := start; i < len(t.msgs); i++ {
		if t.msgs[i] != nil && t.msgs[i].Kind == "user" {
			return true
		}
	}
	return false
}

func (t *transcript) tailStart() int {
	n := len(t.msgs)
	if n <= maxMessages {
		return 0
	}
	start := n - maxMessages
	if t.hasUserInLast(maxMessages) {
		return start
	}
	floor := n - maxTailTurnMessages
	if floor < 0 {
		floor = 0
	}
	for i := start - 1; i >= floor; i-- {
		if t.msgs[i] != nil && t.msgs[i].Kind == "user" {
			return i
		}
	}
	return start
}

func (t *transcript) viewHasUser() bool {
	for _, m := range t.view() {
		if m != nil && m.Kind == "user" {
			return true
		}
	}
	return false
}

func (t *transcript) view() []*Message {
	if start := t.tailStart(); start > 0 {
		return t.msgs[start:]
	}
	return t.msgs
}
