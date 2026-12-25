package collie

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// workerTurnBaseline records the transcript watermark before a worker's active
// turn so lastAssistant() and remote /api/panes/{id}/last never regurgitate a
// previous turn's final reply on resume or brief-drop.
type workerTurnBaseline struct {
	deliveredAt       time.Time
	lastTurnID        string
	lastAssistantAt   int64
	lastActivityAt    int64
	msgCount          int
	userCount         int
	rawAssistantCount int
	emptyAlerted      bool
	resumed           bool
}

func (b workerTurnBaseline) active() bool {
	return !b.deliveredAt.IsZero() || b.lastTurnID != "" || b.lastAssistantAt > 0 || b.lastActivityAt > 0 || b.msgCount > 0 || b.rawAssistantCount > 0 || b.resumed
}

// workerTurnActivity summarizes non-text transcript activity produced strictly
// after a worker's turn baseline (e.g. thinking or tool calls that ended with
// zero visible assistant text output).
type workerTurnActivity struct {
	hasActivity       bool
	hasUserTurn       bool
	hasBackground     bool
	thoughts          int
	tools             int
	asks              int
	rawAssistant      bool
	lastTool          string
	lastInterim       string
	latestTurnID      string
	latestAt          int64
	msgCount          int
	userCount         int
	rawAssistantCount int
}

type workerTxSource struct {
	path   string
	format string
}

type postReportTxSnapshot struct {
	sources          []workerTxSource
	primaryPath      string
	primaryFormat    string
	userCount        int
	askCount         int
	nonPlanToolCount int
}

type workerTurnOutcome struct {
	summary              string
	foundNew             bool
	newTurnID            string
	newAssistantAt       int64
	hasTranscript        bool
	transcriptUnreliable bool
	txPostReportWorked   bool
	txSnap               postReportTxSnapshot
	agentGetErr          error
	agentDetailInvalid   bool
	liveConflict         bool
	liveWorked           bool
	sessionConflict      bool
	liveSession          string
	screenText           string
	hasScreenRead        bool
	screenReadErr        error
	activity             workerTurnActivity
}

type pendingWorkerDelivery struct {
	deliveredAt     time.Time
	prompt          string
	paneID          string
	preUserCnt      int
	triggerIDs      []string
	attempts        int
	enterSent       bool
	emptyGraceUntil time.Time
}

const (
	defaultWorkerAckDelay             = 5 * time.Second
	defaultWorkerAckEmptyGrace        = 14 * time.Second
	defaultWorkerFlushGrace           = 350 * time.Millisecond
	defaultBypassBlockedGrace         = 28 * time.Second
	defaultPostReportCloseGrace       = 12 * time.Second
	defaultWorkerBridgeStaleThreshold = 30 * time.Second
	defaultWorkerBridgeEscCooldown    = 30 * time.Second

	postReportToolSkewMs      = 1500
	postReportReportLookback  = 5000
	postReportLongToolMs      = 5000
	workerTurnSummaryMaxRunes = 16000
)

func (sp *Super) workerBridgeIdleThreshold() time.Duration {
	if sp != nil && sp.workerBridgeStaleThreshold > 0 {
		return sp.workerBridgeStaleThreshold
	}
	return defaultWorkerBridgeStaleThreshold
}

func (sp *Super) workerBridgeEscCooldownDuration() time.Duration {
	if sp != nil && sp.workerBridgeEscCooldown > 0 {
		return sp.workerBridgeEscCooldown
	}
	return defaultWorkerBridgeEscCooldown
}

// isBridgeOrACPWorkerKind strictly identifies workers managed by Collie's
// supervised bridge (`collie _bridge <kind>`, including Pi/ACP/Doubao/Cursor/OMP)
// or a local standalone ACP plugin. Native TUI engines (claude, codex, agy,
// shell, TUI plugins, unknown kinds) return false so idle-Esc self-heal never
// interrupts a live TUI shell command.
func isBridgeOrACPWorkerKind(s *Server, kind string) bool {
	k := normalizeRouterLiveKind(strings.ToLower(strings.TrimSpace(kind)))
	if k == "" {
		return false
	}
	if isBridgeKind(k) && k != windowsCodexKind {
		return true
	}
	if s != nil {
		if p := s.localStandalonePlugin(k); p != nil {
			return p.Protocol == "acp"
		}
	}
	return false
}

// screenBottomHasCleanBridgePrompt reports whether the pane shows an idle
// screen (no approval dialog, no active working cue, no background footer, no
// bare shell prompt) ending in a clean standalone `❯` bridge prompt line.
func screenBottomHasCleanBridgePrompt(screen string) bool {
	if !screenLooksIdle(screen) {
		return false
	}
	bottom := bottomNonEmptyLines(screen, 1)
	return len(bottom) == 1 && strings.TrimSpace(bottom[0]) == "❯"
}

// workerTranscriptMsgsSettled reports whether parsed local transcript messages
// prove the worker's latest turn has reached a terminal assistant/error reply
// with no running tool calls or unanswered asks remaining.
func workerTranscriptMsgsSettled(msgs []*Message, base workerTurnBaseline) bool {
	if len(msgs) == 0 {
		return false
	}
	lastUserIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil && (msgs[i].Kind == "user" || msgs[i].Kind == "retry") {
			lastUserIdx = i
			break
		}
	}
	if lastUserIdx < 0 || len(msgs)-1 <= lastUserIdx {
		return false
	}
	for _, m := range msgs[lastUserIdx+1:] {
		if m == nil {
			continue
		}
		if m.Kind == "tool" && strings.EqualFold(strings.TrimSpace(m.Status), "running") {
			return false
		}
		if m.Kind == "ask" && strings.TrimSpace(m.Output) == "" {
			return false
		}
	}
	last := msgs[len(msgs)-1]
	if last == nil || last.Kind != "assistant" || last.Phase == "interim" {
		return false
	}
	if st := strings.ToLower(strings.TrimSpace(last.Status)); st == "running" {
		return false
	}
	if strings.TrimSpace(last.Text) == "" {
		return false
	}
	if base.active() {
		_, _, _, ok := selectAssistantAfterBaseline(msgs, base)
		return ok
	}
	return true
}

func (sp *Super) workerLocalTranscriptSettled(w *Worker, sess, paneID string, base workerTurnBaseline) bool {
	if sp == nil || sp.s == nil || w == nil || workerMachineID(w) != "" || !isHubLocalPane(paneID) {
		return false
	}
	txKind := sp.s.resolveTranscriptKind(w.Kind)
	localPane, _ := split(paneID)
	var txPath, txFormat string
	if sess != "" {
		txPath, txFormat = sp.s.findTranscript(txKind, "id", sess, localPane, w.Cwd)
	}
	if txPath == "" && localPane != "" {
		txPath, txFormat = sp.s.findTranscript(txKind, "", "", localPane, w.Cwd)
	}
	if txPath == "" {
		return false
	}
	tr := newTranscript(txPath, txFormat)
	tr.openTail()
	return workerTranscriptMsgsSettled(tr.view(), base)
}

// maybeSelfHealBridgeStaleWorking recovers bridge/ACP/Pi workers whose herdr
// pane stays stuck on "working" after the bridge already finished its turn:
// when herdr reports "working" past threshold while the pane sits statically
// at a clean bottom `❯` prompt AND the local transcript confirms the turn
// settled, send Esc so the idle bridge re-reports "idle" to herdr.
func (sp *Super) maybeSelfHealBridgeStaleWorking(ctx context.Context, obs workerObservation, w *Worker, a liveAgent, screen, screenHash string, now time.Time) bool {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || w == nil {
		return false
	}
	kind := firstNonEmpty(a.Kind, w.Kind)
	if a.Status != workerStatusWorking || a.Pane == "" || !isHubLocalPane(a.Pane) || workerMachineID(w) != "" {
		return false
	}
	if !isBridgeOrACPWorkerKind(sp.s, kind) {
		return false
	}
	if !screenBottomHasCleanBridgePrompt(screen) {
		sp.mu.Lock()
		delete(sp.workerBridgeIdleProbe, w.Name)
		sp.mu.Unlock()
		return false
	}

	threshold := sp.workerBridgeIdleThreshold()
	cooldown := sp.workerBridgeEscCooldownDuration()

	sp.mu.Lock()
	cur := sp.observedWorkerLocked(obs)
	if cur == nil || cur.Status != workerStatusWorking || sp.st.Settings.Paused {
		sp.mu.Unlock()
		return false
	}
	if _, pendingAck := sp.workerPendingAck[w.Name]; pendingAck {
		sp.mu.Unlock()
		return false
	}
	if sp.workerBridgeIdleProbe == nil {
		sp.workerBridgeIdleProbe = map[string]workerBridgeIdleState{}
	}
	probe := sp.workerBridgeIdleProbe[w.Name]
	if probe.paneID != a.Pane || probe.hash != screenHash {
		lastEsc := time.Time{}
		if probe.paneID == a.Pane {
			lastEsc = probe.lastEscAt
		}
		sp.workerBridgeIdleProbe[w.Name] = workerBridgeIdleState{
			paneID:    a.Pane,
			hash:      screenHash,
			since:     now,
			lastEscAt: lastEsc,
		}
		sp.mu.Unlock()
		return false
	}
	if now.Sub(probe.since) < threshold {
		sp.mu.Unlock()
		return false
	}
	if !probe.lastEscAt.IsZero() && now.Sub(probe.lastEscAt) < cooldown {
		sp.mu.Unlock()
		return false
	}
	base := sp.workerBaseline[w.Name]
	sess := firstNonEmpty(cur.Session, a.Session)
	snap := *cloneWorker(cur)
	sp.mu.Unlock()

	if !sp.workerLocalTranscriptSettled(&snap, sess, a.Pane, base) {
		return false
	}

	sp.mu.Lock()
	cur = sp.observedWorkerLocked(obs)
	if cur == nil || cur.Status != workerStatusWorking || sp.st.Settings.Paused {
		sp.mu.Unlock()
		return false
	}
	if _, pendingAck := sp.workerPendingAck[w.Name]; pendingAck {
		sp.mu.Unlock()
		return false
	}
	probe = sp.workerBridgeIdleProbe[w.Name]
	if probe.paneID != a.Pane || probe.hash != screenHash || now.Sub(probe.since) < threshold ||
		(!probe.lastEscAt.IsZero() && now.Sub(probe.lastEscAt) < cooldown) {
		sp.mu.Unlock()
		return false
	}
	probe.lastEscAt = now
	sp.workerBridgeIdleProbe[w.Name] = probe
	sp.mu.Unlock()

	if err := sp.s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": a.Pane, "keys": []string{"esc"}}, nil); err != nil {
		log.Printf("worker %s: stale working self-heal Esc failed on %s: %v", w.Name, a.Pane, err)
		return false
	}
	log.Printf("worker %s: stale working self-heal on %s (%s): sent Esc to trigger idle re-report (static=%s)",
		w.Name, a.Pane, kind, now.Sub(probe.since).Round(time.Second))
	return true
}

// clipWorkerTurnSummary preserves up to workerTurnSummaryMaxRunes runes of a
// worker's final assistant reply verbatim so router deliveries (inline up to
// routerInlineDeliverSpillRunes, full via `collie show <trigger-id>`) never
// suffer pointerless hard truncation. Only genuinely huge outputs beyond the
// cap are trimmed on a UTF-8 rune boundary with an explicit recovery pointer.
func clipWorkerTurnSummary(raw, workerName, bin, transcriptPath string) string {
	text := strings.TrimSpace(strings.ToValidUTF8(raw, "\ufffd"))
	runes := []rune(text)
	if len(runes) <= workerTurnSummaryMaxRunes {
		return text
	}
	bin = orStr(strings.TrimSpace(bin), "collie")
	head := strings.TrimRight(string(runes[:workerTurnSummaryMaxRunes]), " \t\r\n")
	var ptrs []string
	if p := strings.TrimSpace(transcriptPath); p != "" {
		ptrs = append(ptrs, "transcript: "+p)
	}
	if name := strings.TrimSpace(workerName); name != "" {
		ptrs = append(ptrs, fmt.Sprintf("run `%s show --screen %s`", bin, name))
	}
	if len(ptrs) == 0 {
		return fmt.Sprintf("%s … [truncated at %d/%d runes]", head, workerTurnSummaryMaxRunes, len(runes))
	}
	return fmt.Sprintf("%s … [truncated at %d/%d runes; %s]", head, workerTurnSummaryMaxRunes, len(runes), strings.Join(ptrs, " or "))
}

func (sp *Super) bypassBlockedGrace() time.Duration {
	if sp != nil && sp.bypassBlockedGraceOverride > 0 {
		return sp.bypassBlockedGraceOverride
	}
	return defaultBypassBlockedGrace
}

func (sp *Super) postReportCloseGrace() time.Duration {
	if sp != nil && sp.workerReportCloseGrace > 0 {
		return sp.workerReportCloseGrace
	}
	return defaultPostReportCloseGrace
}

var (
	screenPlanToolRe    = regexp.MustCompile(`(?i)^[•●⏺✓✔✗✘✖]\s+(?:update_steps|todowrite|todo_write|update_plan)\s*[:(]`)
	screenToolDigitsRe  = regexp.MustCompile(`\d+`)
	trustTrailingBaseRe = regexp.MustCompile(`/([^/\n]+?)/?[ \t\f\r]*$`)
)

type shellCmdSeg struct {
	tokens    []string
	opAfter   string
	hasStdin  bool
	hasUnsafe bool
}

// lexShellCommand splits a shell command line into operator-delimited segments
// while respecting POSIX single/double quotes and backslash escapes. Unclosed
// quotes, subshells, and command substitutions mark the command unusable as a
// proven report anchor.
func lexShellCommand(s string) ([]shellCmdSeg, bool) {
	var segs []shellCmdSeg
	var seg shellCmdSeg
	var cur strings.Builder
	inSingle, inDouble, escaped, hasWord, skipNext := false, false, false, false, false
	flushWord := func() {
		if !hasWord {
			return
		}
		tok := cur.String()
		cur.Reset()
		hasWord = false
		if skipNext {
			skipNext = false
			return
		}
		seg.tokens = append(seg.tokens, tok)
	}
	flushSeg := func(op string) {
		flushWord()
		if skipNext {
			seg.hasUnsafe = true
			skipNext = false
		}
		seg.opAfter = op
		if len(seg.tokens) > 0 || seg.hasUnsafe || op != "" {
			segs = append(segs, seg)
		}
		seg = shellCmdSeg{}
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			if ch != '\n' {
				cur.WriteByte(ch)
				hasWord = true
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if inDouble {
			switch ch {
			case '\\':
				if i+1 < len(s) {
					next := s[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' {
						cur.WriteByte(next)
						i++
						continue
					}
					if next == '\n' {
						i++
						continue
					}
				}
				cur.WriteByte(ch)
			case '"':
				inDouble = false
			case '`':
				seg.hasUnsafe = true
				cur.WriteByte(ch)
			case '$':
				if i+1 < len(s) && s[i+1] == '(' {
					seg.hasUnsafe = true
				}
				cur.WriteByte(ch)
			default:
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '\\':
			escaped = true
		case '\'':
			inSingle = true
			hasWord = true
		case '"':
			inDouble = true
			hasWord = true
		case '`', '(', ')':
			seg.hasUnsafe = true
			cur.WriteByte(ch)
			hasWord = true
		case '$':
			if i+1 < len(s) && s[i+1] == '(' {
				seg.hasUnsafe = true
			}
			cur.WriteByte(ch)
			hasWord = true
		case ' ', '\t', '\r':
			flushWord()
		case '#':
			if !hasWord {
				for i+1 < len(s) && s[i+1] != '\n' {
					i++
				}
			} else {
				cur.WriteByte(ch)
				hasWord = true
			}
		case '\n':
			flushSeg("\n")
		case ';':
			flushSeg(";")
		case '&':
			if i+1 < len(s) && s[i+1] == '&' {
				flushSeg("&&")
				i++
			} else {
				flushSeg("&")
			}
		case '|':
			if i+1 < len(s) && s[i+1] == '|' {
				flushSeg("||")
				i++
			} else {
				flushSeg("|")
			}
		case '<':
			if hasWord && isAllDigits(cur.String()) {
				cur.Reset()
				hasWord = false
			} else {
				flushWord()
			}
			seg.hasStdin = true
			if i+1 < len(s) && s[i+1] == '<' {
				seg.hasUnsafe = true
				i++
			} else if i+1 < len(s) && s[i+1] == '&' {
				i++
				skipNext = true
			} else {
				skipNext = true
			}
		case '>':
			if hasWord && isAllDigits(cur.String()) {
				cur.Reset()
				hasWord = false
			} else {
				flushWord()
			}
			if i+1 < len(s) && (s[i+1] == '>' || s[i+1] == '&') {
				i++
			}
			skipNext = true
		default:
			cur.WriteByte(ch)
			hasWord = true
		}
	}
	if inSingle || inDouble || escaped {
		return nil, false
	}
	flushSeg("")
	if len(segs) == 0 {
		return nil, false
	}
	return segs, true
}

func shellBaseName(tok string) string {
	idx := strings.LastIndexAny(tok, `/\`)
	if idx >= 0 {
		tok = tok[idx+1:]
	}
	return strings.ToLower(tok)
}

func isEnvAssign(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

func stripEnvPrefix(tokens []string) []string {
	i := 0
	for i < len(tokens) {
		if tokens[i] == "env" && i == 0 {
			i++
			continue
		}
		if isEnvAssign(tokens[i]) {
			i++
			continue
		}
		break
	}
	return tokens[i:]
}

func isShellDashC(flag string) bool {
	if len(flag) < 2 || flag[0] != '-' {
		return false
	}
	hasC := false
	for i := 1; i < len(flag); i++ {
		switch flag[i] {
		case 'c':
			hasC = true
		case 'l', 'e', 'u', 'x', 'i':
			// Safe shell execution modifiers.
		default:
			// Reject non-execution flags such as -n (noexec) and unknown flags.
			return false
		}
	}
	return hasC
}

func stripWSLPrefix(tokens []string) ([]string, bool) {
	if len(tokens) == 0 || shellBaseName(tokens[0]) != "wsl.exe" {
		return tokens, false
	}
	i := 1
	for i < len(tokens) {
		tok := tokens[i]
		switch tok {
		case "--", "-e", "--exec":
			return tokens[i+1:], true
		case "-d", "--distribution", "--cd", "-u", "--user":
			if i+1 >= len(tokens) {
				return nil, true
			}
			i += 2
		default:
			if strings.HasPrefix(tok, "-") {
				i++
				continue
			}
			return tokens[i:], true
		}
	}
	return nil, true
}

func matchCollieReportTokens(tokens []string, hasStdin bool, workerName string) (invoked, validAnchor bool) {
	tokens = stripEnvPrefix(tokens)
	if len(tokens) == 0 {
		return false, false
	}
	base := shellBaseName(tokens[0])
	if base != "collie" && base != "collie.exe" {
		return false, false
	}
	i := 1
	if i >= len(tokens) {
		return false, false
	}
	if tokens[i] == "-h" || tokens[i] == "--help" || tokens[i] == "-help" {
		return false, false
	}
	if tokens[i] != "report" {
		return false, false
	}
	invoked = true
	hasText, sawDash, afterDoubleDash := false, false, false
	workerVal, sawWorker := "", false
	for j := i + 1; j < len(tokens); j++ {
		tok := tokens[j]
		if !afterDoubleDash {
			if tok == "--" {
				afterDoubleDash = true
				continue
			}
			if tok == "-h" || tok == "--help" || tok == "-help" {
				return invoked, false
			}
			if tok == "--worker" || tok == "-worker" {
				if j+1 >= len(tokens) {
					return invoked, false
				}
				j++
				workerVal = tokens[j]
				sawWorker = true
				if strings.TrimSpace(workerVal) == "" {
					return invoked, false
				}
				continue
			}
			if strings.HasPrefix(tok, "--worker=") || strings.HasPrefix(tok, "-worker=") {
				_, workerVal, _ = strings.Cut(tok, "=")
				sawWorker = true
				if strings.TrimSpace(workerVal) == "" {
					return invoked, false
				}
				continue
			}
			if tok == "--done" || tok == "-done" ||
				tok == "--done=true" || tok == "-done=true" ||
				tok == "--done=false" || tok == "-done=false" {
				continue
			}
			if tok == "-" {
				sawDash = true
				continue
			}
			if strings.HasPrefix(tok, "-") {
				return invoked, false
			}
		}
		if strings.TrimSpace(tok) != "" {
			hasText = true
		}
	}
	if sawWorker && workerName != "" && workerVal != workerName {
		return invoked, false
	}
	if !hasText && !sawDash && !hasStdin {
		return invoked, false
	}
	return invoked, true
}

func matchCollieReportCommand(cmd, workerName string, depth int) bool {
	if depth > 2 || strings.TrimSpace(cmd) == "" {
		return false
	}
	segs, ok := lexShellCommand(cmd)
	if !ok || len(segs) == 0 {
		return false
	}
	for i := 0; i < len(segs); i++ {
		if segs[i].hasUnsafe {
			return false
		}
		if i < len(segs)-1 {
			if segs[i].opAfter != "&&" && segs[i].opAfter != "|" {
				return false
			}
			if invoked, _ := matchCollieReportTokens(segs[i].tokens, segs[i].hasStdin, workerName); invoked {
				return false
			}
		}
	}
	last := segs[len(segs)-1]
	if last.opAfter != "" || len(last.tokens) == 0 {
		return false
	}
	lastHasStdin := last.hasStdin || (len(segs) >= 2 && segs[len(segs)-2].opAfter == "|")
	tokens := stripEnvPrefix(last.tokens)
	if len(tokens) == 0 {
		return false
	}
	if base := shellBaseName(tokens[0]); (base == "sh" || base == "bash" || base == "zsh" || base == "dash") &&
		len(tokens) == 3 && isShellDashC(tokens[1]) {
		return matchCollieReportCommand(tokens[2], workerName, depth+1)
	}
	if rest, isWSL := stripWSLPrefix(tokens); isWSL {
		if len(rest) == 0 {
			return false
		}
		tokens = rest
		if base := shellBaseName(tokens[0]); (base == "sh" || base == "bash" || base == "zsh" || base == "dash") &&
			len(tokens) == 3 && isShellDashC(tokens[1]) {
			return matchCollieReportCommand(tokens[2], workerName, depth+1)
		}
	}
	_, valid := matchCollieReportTokens(tokens, lastHasStdin, workerName)
	return valid
}

func isCollieReportCommandForWorker(cmd, workerName string) bool {
	return matchCollieReportCommand(cmd, workerName, 0)
}

func isCollieReportTool(m *Message) bool {
	return isCollieReportToolForWorker(m, "")
}

func isCollieReportToolForWorker(m *Message, workerName string) bool {
	if m == nil || m.Kind != "tool" {
		return false
	}
	cat := m.Category
	if cat == "" {
		cat = toolCategory(m.Name, m.Subagent)
	}
	if cat != "" && cat != "command" {
		return false
	}
	// Prefer the full unclipped command (rawCmd before Detail/Input/Summary)
	// so a truncated preview can never hide trailing compound shell operators
	// or flags like --help / --worker.
	cmd := firstNonEmpty(m.rawCmd, m.Detail, m.Input, m.Summary)
	if cmd == "" {
		return false
	}
	return isCollieReportCommandForWorker(cmd, workerName)
}

func isCompletedSuccessfulReportAnchor(m *Message) bool {
	return isCompletedSuccessfulReportAnchorForWorker(m, "")
}

func isCompletedSuccessfulReportAnchorForWorker(m *Message, workerName string) bool {
	if !isCollieReportToolForWorker(m, workerName) || m.Error {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(m.Status)) {
	case "", "done", "completed", "success":
		return true
	default:
		return false
	}
}

// transcriptHasPostReportWork inspects a worker's parsed transcript messages to
// determine whether substantive work happened after the latest `collie report`
// call at reportAt. In every agent loop, a closing `collie report` is followed
// at most by optional thinking, optional plan checklist closure, and the final
// assistant reply — never by another substantive tool call, ask, or user turn.
func transcriptHasPostReportWork(msgs []*Message, reportAt, turnAt time.Time) bool {
	return transcriptHasPostReportWorkForWorker(msgs, "", reportAt, turnAt)
}

func transcriptHasPostReportWorkForWorker(msgs []*Message, workerName string, reportAt, turnAt time.Time) bool {
	if len(msgs) == 0 || reportAt.IsZero() {
		return false
	}
	reportMs := reportAt.UnixMilli()
	turnMs := int64(0)
	if !turnAt.IsZero() {
		turnMs = turnAt.UnixMilli()
	}

	// Locate the latest successfully completed `collie report` anchor belonging
	// to this worker and report BEFORE slicing on later user turns, so a
	// follow-up user turn immediately after reportAt (or without timestamps)
	// never truncates the report anchor, and a subsequent failed, running,
	// --help, wrong-worker, or compound report command can never preempt it.
	reportIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if !isCompletedSuccessfulReportAnchorForWorker(m, workerName) {
			continue
		}
		if m.StartedAt > 0 {
			if m.StartedAt > reportMs+postReportReportLookback {
				continue
			}
			if turnMs > 0 && m.StartedAt < turnMs-postReportReportLookback {
				continue
			}
		}
		// If a later user message strictly predates reportAt beyond clock skew
		// (and is later than this report tool when timestamped), this report
		// belongs to an earlier turn before the current turn started.
		olderTurn := false
		for _, later := range msgs[i+1:] {
			if later != nil && later.Kind == "user" && later.StartedAt > 0 && later.StartedAt < reportMs-postReportToolSkewMs &&
				(m.StartedAt == 0 || m.StartedAt < later.StartedAt) {
				olderTurn = true
				break
			}
		}
		if olderTurn {
			break
		}
		reportIdx = i
		break
	}

	if reportIdx >= 0 {
		rep := msgs[reportIdx]
		// Compound command (e.g. `collie report "phase 1" && ./phase2.sh`) that
		// kept running well after `collie report` executed.
		if strings.EqualFold(strings.TrimSpace(rep.Status), "running") {
			return true
		}
		if rep.StartedAt > 0 && rep.DurationMs > 0 && rep.StartedAt+rep.DurationMs > reportMs+postReportLongToolMs {
			return true
		}
		// Find the start of the turn containing reportIdx to inspect sibling
		// parallel tools in the same turn without scanning earlier turns.
		turnStart := 0
		for i := reportIdx - 1; i >= 0; i-- {
			if msgs[i] != nil && msgs[i].Kind == "user" {
				turnStart = i + 1
				break
			}
		}
		for _, m := range msgs[turnStart:reportIdx] {
			if m == nil || m.Kind != "tool" || isPlanToolName(m.Name) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(m.Status), "running") {
				return true
			}
			if isCollieReportToolForWorker(m, workerName) {
				continue
			}
			if m.StartedAt > 0 && m.DurationMs > 0 && m.StartedAt+m.DurationMs > reportMs+postReportLongToolMs {
				return true
			}
		}
		// Message order strictly after the located `collie report` anchor is
		// authoritative: any subsequent user turn, interactive ask, substantive
		// tool, or still-running report compound command proves post-report work
		// regardless of timestamp skew or missing timestamps.
		for _, m := range msgs[reportIdx+1:] {
			if m == nil {
				continue
			}
			switch m.Kind {
			case "user", "ask":
				return true
			case "tool":
				if isPlanToolName(m.Name) {
					continue
				}
				if !isCollieReportToolForWorker(m, workerName) || strings.EqualFold(strings.TrimSpace(m.Status), "running") {
					return true
				}
			}
		}
		return false
	}

	// Fallback when `collie report` was invoked indirectly (e.g. wrapper script,
	// curl, or scrolled past the tail window): narrow only on user turns that
	// strictly predate reportAt, never truncating on post-report or untimestamped
	// user turns, and never filtering an actively running non-plan tool.
	turnStart := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m != nil && m.Kind == "user" && m.StartedAt > 0 && m.StartedAt < reportMs {
			turnStart = i + 1
			break
		}
	}
	for _, m := range msgs[turnStart:] {
		if m == nil {
			continue
		}
		switch m.Kind {
		case "user", "ask":
			if m.StartedAt > reportMs+postReportToolSkewMs {
				return true
			}
		case "tool":
			if isPlanToolName(m.Name) {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(m.Status), "running") {
				return true
			}
			if isCollieReportToolForWorker(m, workerName) {
				continue
			}
			if m.StartedAt <= 0 {
				continue
			}
			if m.StartedAt > reportMs+postReportToolSkewMs {
				return true
			}
			if m.DurationMs > 0 && m.StartedAt+m.DurationMs > reportMs+postReportLongToolMs {
				return true
			}
		}
	}
	return false
}

func screenLineIsPlanTool(line string) bool {
	return screenPlanToolRe.MatchString(strings.TrimSpace(line))
}

func screenLineIsCollieReport(line string) bool {
	return screenLineIsCollieReportForWorker(line, "")
}

func screenLineIsCollieReportForWorker(line, workerName string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	if isCollieReportCommandForWorker(t, workerName) {
		return true
	}
	if !isToolCallHeaderLine(t) {
		return false
	}
	// Strip TUI tool-header wrapper (e.g. "⏺ Bash(collie report ...)",
	// "• Ran collie report ...", "✓ Command: collie report ...").
	body := ""
	if idx := strings.IndexByte(t, '('); idx >= 0 {
		body = strings.TrimSuffix(strings.TrimSpace(t[idx+1:]), ")")
	} else if idx := strings.IndexByte(t, ':'); idx >= 0 {
		body = strings.TrimSpace(t[idx+1:])
	} else if strings.HasPrefix(t, "•") {
		rest := strings.TrimSpace(strings.TrimPrefix(t, "•"))
		if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
			body = strings.TrimSpace(rest[sp+1:])
		}
	}
	return body != "" && isCollieReportCommandForWorker(body, workerName)
}

func normalizeScreenToolHeader(line string) string {
	return strings.TrimSpace(screenToolDigitsRe.ReplaceAllString(strings.TrimSpace(line), ""))
}

// inspectScreenPostReportTools scans a terminal screen snapshot for `collie
// report` invocations and substantive non-plan tool headers. It returns:
//   - sawReport: whether a `collie report` command line is visible on screen
//   - hasToolAfter: whether any non-plan, non-report tool header appears below
//     the latest visible `collie report` line
//   - lastNonReportTool: normalized bottom-most non-plan, non-report tool header
func inspectScreenPostReportTools(screen string) (sawReport, hasToolAfter bool, lastNonReportTool string) {
	return inspectScreenPostReportToolsForWorker(screen, "")
}

func inspectScreenPostReportToolsForWorker(screen, workerName string) (sawReport, hasToolAfter bool, lastNonReportTool string) {
	if strings.TrimSpace(screen) == "" {
		return false, false, ""
	}
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	lastReportIdx := -1
	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if screenLineIsCollieReportForWorker(t, workerName) {
			lastReportIdx = i
			sawReport = true
			continue
		}
		if isToolCallHeaderLine(t) && !screenLineIsPlanTool(t) {
			lastNonReportTool = normalizeScreenToolHeader(t)
		}
	}
	if lastReportIdx >= 0 {
		for _, raw := range lines[lastReportIdx+1:] {
			t := strings.TrimSpace(raw)
			if t == "" {
				continue
			}
			if isToolCallHeaderLine(t) && !screenLineIsCollieReportForWorker(t, workerName) && !screenLineIsPlanTool(t) {
				hasToolAfter = true
				break
			}
		}
	}
	return sawReport, hasToolAfter, lastNonReportTool
}

func (sp *Super) recordWorkerReportRetireVetoLocked(w *Worker, reportAt time.Time, confirmedWork, screenWorked bool) {
	if sp == nil || w == nil || w.Name == "" || reportAt.IsZero() || (!confirmedWork && !screenWorked) {
		return
	}
	if sp.workerReportRetireVetoes == nil {
		sp.workerReportRetireVetoes = map[string]workerReportRetireVeto{}
	}
	gen := sp.workerRefLocked(w).generation
	prev := sp.workerReportRetireVetoes[w.Name]
	if prev.generation == gen && prev.reportAt.Equal(reportAt) {
		prev.confirmedWork = prev.confirmedWork || confirmedWork
		prev.screenWorked = prev.screenWorked || screenWorked
		sp.workerReportRetireVetoes[w.Name] = prev
		return
	}
	sp.workerReportRetireVetoes[w.Name] = workerReportRetireVeto{
		generation:    gen,
		reportAt:      reportAt,
		confirmedWork: confirmedWork,
		screenWorked:  screenWorked,
	}
}

func (sp *Super) workerReportRetireVetoedLocked(w *Worker, reportAt time.Time, ignoreScreenWorked bool) bool {
	if sp == nil || w == nil || reportAt.IsZero() {
		return false
	}
	if !w.ReportInvalidatedAt.IsZero() && !w.ReportInvalidatedAt.Before(reportAt) {
		return true
	}
	name := w.Name
	if rt, ok := sp.workerReportState[name]; ok && rt.reportAt.Equal(reportAt) {
		if rt.lifecycleWorked {
			return true
		}
		if rt.screenWorked && !ignoreScreenWorked {
			return true
		}
	}
	if v, ok := sp.workerReportRetireVetoes[name]; ok && v.reportAt.Equal(reportAt) &&
		(v.generation == 0 || w.generation == 0 || v.generation == w.generation) {
		if v.confirmedWork {
			return true
		}
		if v.screenWorked && !ignoreScreenWorked {
			return true
		}
	}
	return false
}

// markWorkerPostReportWorkLocked marks an active post-report tracker (or
// persisted ReportAt) as having confirmed substantive post-report work
// (new working turn, blocked dialog, new prompt, retry, or confirmed post-report
// tool activity), clearing closing-report dedup suppression and permanently
// vetoing oneshot auto-retirement for that report across settlement and reload.
func (sp *Super) markWorkerPostReportWorkLocked(name string) {
	if sp == nil || name == "" {
		return
	}
	var w *Worker
	if sp.st != nil {
		w = sp.st.Workers[name]
	}
	if rt, ok := sp.workerReportState[name]; ok {
		rt.lifecycleWorked = true
		sp.workerReportState[name] = rt
		if w != nil && !rt.reportAt.IsZero() {
			sp.recordWorkerReportRetireVetoLocked(w, rt.reportAt, true, rt.screenWorked)
			if w.ReportAt.Equal(rt.reportAt) && sp.invalidateWorkerReportLocked(w, rt.reportAt) {
				sp.changedLocked()
			}
		}
		return
	}
	if w != nil && !w.ReportAt.IsZero() {
		if sp.workerReportState == nil {
			sp.workerReportState = map[string]workerReportTrack{}
		}
		sp.workerReportState[name] = workerReportTrack{
			reportAt:        w.ReportAt,
			turnAt:          sp.workerTurnAt[name],
			paneID:          w.PaneID,
			lifecycleWorked: true,
		}
		sp.recordWorkerReportRetireVetoLocked(w, w.ReportAt, true, false)
		if sp.invalidateWorkerReportLocked(w, w.ReportAt) {
			sp.changedLocked()
		}
	}
}

// markWorkerWaitingBgLocked records that a worker transiently settled into
// `waiting` because background work was detected. Unlike lifecycleWorked, this
// clears closing-report dedup suppression when the background work finishes
// without permanently vetoing oneshot auto-retirement once background clears.
func (sp *Super) markWorkerWaitingBgLocked(name string) {
	if sp == nil || name == "" {
		return
	}
	if rt, ok := sp.workerReportState[name]; ok {
		rt.waitingBg = true
		sp.workerReportState[name] = rt
		return
	}
	if sp.st != nil {
		if w := sp.st.Workers[name]; w != nil && !w.ReportAt.IsZero() {
			if sp.workerReportState == nil {
				sp.workerReportState = map[string]workerReportTrack{}
			}
			sp.workerReportState[name] = workerReportTrack{
				reportAt:  w.ReportAt,
				turnAt:    sp.workerTurnAt[name],
				paneID:    w.PaneID,
				waitingBg: true,
			}
		}
	}
}

// observeWorkerPostReportScreenLocked observes a still-working worker's live
// terminal screen after `collie report`. Used as the automatic fallback when
// no local transcript is available (remote workers, custom CLIs, mocks):
// new tool headers after `collie report` or sustained screen progression clear
// closing-report dedup suppression while ignoring brief single-shot closing
// reply output.
func (sp *Super) observeWorkerPostReportScreenLocked(name, paneID string, res ReadResult, now time.Time) {
	if sp == nil || name == "" {
		return
	}
	rt, ok := sp.workerReportState[name]
	if !ok || rt.screenWorked {
		return
	}
	h := progressHash(res.Text)
	sawReport, hasToolAfter, lastTool := inspectScreenPostReportToolsForWorker(res.Text, name)
	if sawReport {
		rt.sawReportOnScreen = true
	}
	if hasToolAfter {
		rt.screenWorked = true
		rt.lastHash = h
		rt.lastRev = res.Revision
		rt.lastTool = lastTool
		sp.workerReportState[name] = rt
		if sp.st != nil {
			sp.recordWorkerReportRetireVetoLocked(sp.st.Workers[name], rt.reportAt, false, true)
		}
		return
	}
	if !rt.screenInitialized {
		rt.screenInitialized = true
		rt.paneID = paneID
		rt.lastHash = h
		rt.lastRev = res.Revision
		rt.lastTool = lastTool
		sp.workerReportState[name] = rt
		return
	}
	if (lastTool != "" && lastTool != rt.lastTool) || (rt.sawReportOnScreen && !sawReport && lastTool != "") {
		rt.screenWorked = true
		rt.lastHash = h
		rt.lastRev = res.Revision
		rt.lastTool = lastTool
		sp.workerReportState[name] = rt
		if sp.st != nil {
			sp.recordWorkerReportRetireVetoLocked(sp.st.Workers[name], rt.reportAt, false, true)
		}
		return
	}
	if h != rt.lastHash {
		rt.lastHash = h
		rt.lastRev = res.Revision
		if lastTool != "" {
			rt.lastTool = lastTool
		}
		rt.screenChanges++
		if rt.screenChanges >= 2 || (!rt.reportAt.IsZero() && now.Sub(rt.reportAt) >= sp.postReportCloseGrace()) {
			rt.screenWorked = true
			if sp.st != nil {
				sp.recordWorkerReportRetireVetoLocked(sp.st.Workers[name], rt.reportAt, false, true)
			}
		}
	}
	sp.workerReportState[name] = rt
}

// shouldSuppressSettledByReportLocked reports whether the worker's latest
// `collie report` genuinely closed this turn (suppressing duplicate
// "finished a turn" notifications). When a local transcript is available,
// transcript tool-call analysis is authoritative (so slow closing replies
// never false-trigger); otherwise screen-level activity observed during
// polling and settlement is consulted.
func (sp *Super) shouldSuppressSettledByReportLocked(
	w *Worker,
	turnAt, checkedReportAt, now time.Time,
	hasTranscript, txPostReportWorked, screenToolAfter bool,
) bool {
	if w == nil {
		return false
	}
	rt, hasTrack := sp.workerReportState[w.Name]
	if hasTrack {
		if !turnAt.IsZero() && rt.reportAt.Before(turnAt) {
			return false
		}
		// If a fresh `collie report` arrived while workerSettled was inspecting
		// the transcript/screen outside sp.mu, those earlier checks belong to
		// the previous report and do not invalidate the brand-new closing report.
		if !checkedReportAt.IsZero() && rt.reportAt.After(checkedReportAt) {
			txPostReportWorked = false
			screenToolAfter = false
		}
		if rt.lifecycleWorked || rt.waitingBg {
			return false
		}
		if hasTranscript {
			return !txPostReportWorked
		}
		return !rt.screenWorked && !screenToolAfter
	}
	// Fallback when no in-memory tracker exists (e.g. across Hub restart or
	// tests stamping w.ReportAt directly).
	if !sp.workerReportedSinceLocked(w, turnAt, now) {
		return false
	}
	if hasTranscript {
		return !txPostReportWorked
	}
	return !screenToolAfter
}

func (sp *Super) clearWorkerBlockedLocked(name string) {
	delete(sp.workerBlockedAt, name)
	delete(sp.workerBlockedSurfaced, name)
	delete(sp.workerBlockedActivity, name)
}

// workerBlockedSinceLocked returns the timestamp from which a blocked worker's
// bypass grace window is measured: the latest observed terminal activity time
// when a screen baseline exists, falling back fail-open to first-seen blocked
// time when pane.read has not succeeded.
func (sp *Super) workerBlockedSinceLocked(name string) time.Time {
	if act, ok := sp.workerBlockedActivity[name]; ok && !act.lastActiveAt.IsZero() {
		return act.lastActiveAt
	}
	return sp.workerBlockedAt[name]
}

// observeWorkerBlockedScreenLocked records the terminal revision & progress
// hash while a worker reports "blocked". Whenever the revision advances or the
// non-numeric screen progress hash changes, lastActiveAt refreshes to now so an
// async question widget rendered alongside active tool execution does not
// falsely escalate to a human confirmation card.
func (sp *Super) observeWorkerBlockedScreenLocked(name, paneID string, res ReadResult, now time.Time) {
	if sp == nil || name == "" {
		return
	}
	if sp.workerBlockedAt == nil {
		sp.workerBlockedAt = map[string]time.Time{}
	}
	if sp.workerBlockedAt[name].IsZero() {
		sp.workerBlockedAt[name] = now
	}
	if sp.workerBlockedActivity == nil {
		sp.workerBlockedActivity = map[string]workerBlockedActivity{}
	}
	h := progressHash(res.Text)
	prev, ok := sp.workerBlockedActivity[name]
	if !ok || prev.paneID != paneID {
		initAt := sp.workerBlockedAt[name]
		if initAt.IsZero() {
			initAt = now
		}
		sp.workerBlockedActivity[name] = workerBlockedActivity{
			paneID:       paneID,
			revision:     res.Revision,
			hash:         h,
			lastActiveAt: initAt,
		}
		return
	}
	if (res.Revision > 0 && res.Revision > prev.revision) || h != prev.hash {
		prev.revision = res.Revision
		prev.hash = h
		prev.lastActiveAt = now
		sp.workerBlockedActivity[name] = prev
		return
	}
	if res.Revision > 0 && res.Revision < prev.revision {
		prev.revision = res.Revision
		sp.workerBlockedActivity[name] = prev
	}
}

// markWorkerBlockedLocked records a worker's active blocked dialog timestamp
// and returns true once when it should surface to the human (immediately when
// AskPermissions is enabled, or after bypassBlockedGrace of screen stillness in
// bypass mode).
func (sp *Super) markWorkerBlockedLocked(name string, now time.Time, askPermissions bool) bool {
	if sp.workerBlockedAt == nil {
		sp.workerBlockedAt = map[string]time.Time{}
	}
	if sp.workerBlockedSurfaced == nil {
		sp.workerBlockedSurfaced = map[string]bool{}
	}
	if sp.workerBlockedAt[name].IsZero() {
		sp.workerBlockedAt[name] = now
	}
	if sp.workerBlockedSurfaced[name] {
		return false
	}
	ref := sp.workerBlockedSinceLocked(name)
	if ref.IsZero() {
		ref = now
	}
	if askPermissions || now.Sub(ref) >= sp.bypassBlockedGrace() {
		sp.workerBlockedSurfaced[name] = true
		return true
	}
	return false
}

func (sp *Super) ackDelay() time.Duration {
	if sp != nil && sp.workerAckDelay > 0 {
		return sp.workerAckDelay
	}
	return defaultWorkerAckDelay
}

func (sp *Super) ackEmptyGrace() time.Duration {
	if sp != nil && sp.workerAckEmptyGrace > 0 {
		return sp.workerAckEmptyGrace
	}
	if sp != nil && sp.workerAckEmptyGrace < 0 {
		return 0
	}
	return defaultWorkerAckEmptyGrace
}

func (sp *Super) flushGrace() time.Duration {
	if sp != nil && sp.workerFlushGrace > 0 {
		return sp.workerFlushGrace
	}
	if sp != nil && sp.workerFlushGrace < 0 {
		return 0
	}
	return defaultWorkerFlushGrace
}

// handleNoAgentTimeout cross-checks pane/screen/transcript liveness before
// transitioning a worker to failed when herdr reports agent=null past grace.
func (sp *Super) handleNoAgentTimeout(ctx context.Context, obs workerObservation, a liveAgent, since, now time.Time) {
	sp.mu.Lock()
	w := sp.observedWorkerLocked(obs)
	if w == nil || !sp.noAgent[obs.name].Equal(since) {
		sp.mu.Unlock()
		return
	}
	paneID := firstNonEmpty(a.Pane, w.PaneID)
	kind, sess, cwd := w.Kind, firstNonEmpty(w.Session, a.Session), w.Cwd
	sp.mu.Unlock()

	alive, why := false, ""
	if sp.s != nil {
		alive, why = sp.s.checkPaneLiveness(ctx, paneID, kind, sess, cwd, a.TerminalTitle, since)
	}
	sp.mu.Lock()
	w = sp.observedWorkerLocked(obs)
	if w == nil || probeExpired(ctx) || !sp.noAgent[obs.name].Equal(since) {
		sp.mu.Unlock()
		return
	}
	if alive {
		sp.noAgent[w.Name] = now
		if w.PaneID == "" && paneID != "" {
			sp.bindWorkerLocked(w, paneID, "", "")
		}
		sp.mu.Unlock()
		log.Printf("worker %s: herdr reports no agent in %s, but liveness cross-check passed (%s); keeping alive", obs.name, paneID, why)
		return
	}

	if !sp.endWorkerLocked(w, workerTransitionNoAgentTimeout, a.Pane, w.WorkspaceID, w.WorkspaceHistory, "", now) {
		sp.mu.Unlock()
		return
	}
	for _, t := range sp.st.Triggers {
		if t.Status == "queued" && len(t.Targets) == 1 && t.Targets[0] == w.Name {
			sp.ignoreWorkerTriggerLocked(t, timerRunStatusFailed, "目标任务无法继续运行："+w.Name, now)
		}
	}
	ref := sp.workerRefLocked(w)
	sp.changedLocked()
	sp.mu.Unlock()
	sp.workerDead(ctx, ref)
}

// workerDead tells the router that a worker's agent isn't running, with
// what its screen says (usually the error it died with).
func (sp *Super) workerDead(ctx context.Context, ref workerRef) {
	if ref.paneID == "" || sp.s == nil || sp.s.herdr == nil {
		return
	}
	if !sp.workerRefCurrent(ref) {
		return
	}
	tail := ""
	if res, err := sp.s.herdr.Read(ctx, ref.paneID, "recent_unwrapped", "text", 40); err == nil {
		var keep []string
		for _, l := range strings.Split(res.Text, "\n") {
			if l = strings.TrimRight(l, " "); strings.TrimSpace(l) != "" {
				keep = append(keep, l)
			}
		}
		if len(keep) > 12 {
			keep = keep[len(keep)-12:]
		}
		tail = strings.Join(keep, "\n")
	}
	why := deathReason(tail)
	if len([]rune(why)) > 160 {
		why = string([]rune(why)[:160]) + "…"
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w := sp.recordWorkerDeathLocked(ref, why)
	if w == nil {
		return
	}
	log.Printf("worker %s: no agent in its pane %s; marked failed", w.Name, w.PaneID)
	sp.ingestWorkerTriggerLocked(w, workerTriggerError, fmt.Sprintf(
		"worker %s failed: %s not running in pane (task undelivered).\nScreen:\n%s",
		w.Name, w.Kind, tail), "出错了："+orStr(why, w.Kind+" 未运行，任务未送达"))
	sp.changedLocked()
}

// deathReason picks the line that says why: "Error: …" or a structured CLI
// login/auth error over a stack frame like "throw new Error(".
func deathReason(screen string) string {
	var loose string
	for _, l := range strings.Split(screen, "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if m := matchCLIAuthBannerLine(t); m != "" {
			return m
		}
		cleaned := trimWorkerErrorLine(t)
		if cleaned != "" && workerQuotaRe.MatchString(cleaned) && workerSummaryLeadRe.MatchString(cleaned) {
			return cleaned
		}
		low := strings.ToLower(t)
		if strings.Contains(low, "error:") || strings.HasPrefix(low, "fatal") || strings.Contains(low, "panic:") ||
			strings.Contains(low, "command not found") || strings.Contains(low, "no such file") {
			return t
		}
		if loose == "" && strings.Contains(low, "error") {
			loose = t
		}
	}
	return loose
}

// readWorkerDetectionScreen reads the worker's live terminal detection screen.
func (sp *Super) readWorkerDetectionScreen(ctx context.Context, w *Worker) (string, bool) {
	if sp == nil || w == nil || w.PaneID == "" || sp.s == nil || sp.s.herdr == nil {
		return "", false
	}
	rr, err := sp.s.herdr.Read(ctx, w.PaneID, "detection", "text", 0)
	if err != nil {
		return "", false
	}
	return rr.Text, true
}

// workerSettled reads a turn's outcome and applies it only to the observed turn.
func (sp *Super) workerSettled(ctx context.Context, fin tickFinishedWorker) {
	obs := fin.worker
	blocked, settledStatus, errorOnly := fin.blocked, fin.settledStatus, fin.errorOnly
	fromWaiting := obs.status == workerStatusWaiting
	turnAt := obs.turnAt
	sp.mu.Lock()
	w := sp.observedWorkerLocked(obs)
	if w == nil {
		sp.mu.Unlock()
		return
	}
	snapshot := *cloneWorker(w)
	base := sp.workerBaseline[w.Name]
	retryGen := sp.workerRetryGen[w.Name]
	promptAt := sp.workerPromptAt[w.Name]
	checkedReportAt := w.ReportAt
	if rt, ok := sp.workerReportState[w.Name]; ok && !rt.reportAt.IsZero() {
		checkedReportAt = rt.reportAt
	}
	sp.mu.Unlock()
	if blocked && sp.answerWorkerTrust(ctx, obs) {
		return
	}
	detectScreen := ""
	hasDetectScreen := false
	hasBg := false
	if !blocked && !errorOnly {
		detectScreen, hasDetectScreen = sp.readWorkerDetectionScreen(ctx, &snapshot)
		hasBg = hasBackground(detectScreen)
	}
	outcome := sp.inspectWorkerTurnOutcome(ctx, &snapshot, base, checkedReportAt, turnAt, !blocked && !errorOnly && !hasBg)
	summary := outcome.summary
	foundNew := outcome.foundNew
	newTurnID := outcome.newTurnID
	newAssistantAt := outcome.newAssistantAt
	hasTranscript := outcome.hasTranscript
	txPostReportWorked := outcome.txPostReportWorked
	turnAct := outcome.activity
	if blocked {
		var screenText string
		var readRes ReadResult
		var readOK bool
		if snapshot.PaneID != "" && sp.s != nil && sp.s.herdr != nil {
			if res, err := sp.s.herdr.Read(ctx, snapshot.PaneID, "detection", "text", 0); err == nil {
				readRes = res
				readOK = true
				screenText = res.Text
				if matched, _ := sp.handleWorkerScreenAuthWall(obs, snapshot.PaneID, screenText, sp.now()); matched {
					return
				}
			}
		}
		if !foundNew && screenText != "" {
			// On a blocked dialog, the terminal screen itself holds the dialog text.
			summary = tailLines(screenText, 14)
		}
		choices := sp.choicesText(ctx, snapshot.PaneID)
		sp.mu.Lock()
		defer sp.mu.Unlock()
		w := sp.observedWorkerLocked(obs)
		if w == nil {
			return
		}
		delete(sp.workerBgCheckAt, w.Name)
		delete(sp.workerPendingAck, w.Name)
		sp.markWorkerPostReportWorkLocked(w.Name)
		now := sp.now()
		if readOK {
			sp.observeWorkerBlockedScreenLocked(w.Name, w.PaneID, readRes, now)
		}
		askNow := sp.st.Settings.AskPermissions
		surfaceNow := sp.markWorkerBlockedLocked(w.Name, now, askNow)
		note := "human sees card"
		if !askNow && !surfaceNow {
			note = fmt.Sprintf("bypass: silent for %ds before surfacing", int(sp.bypassBlockedGrace().Seconds()))
		}
		text := formatWorkerBlockedTriggerText(w.Name, note, sp.cliBin(), summary, choices, askNow, screenText)
		quote := workerScreenQuote("等你确认", summary+choices)
		if surfaceNow {
			sp.ingestWorkerEventLocked(w, workerTriggerBlocked, text, quote, w.Name+" 等你确认", "blocked")
		} else {
			sp.ingestWorkerTriggerLocked(w, workerTriggerBlocked, text, quote)
		}
		return
	}
	errInfo := sp.detectWorkerAPIError(ctx, &snapshot, summary)
	if errInfo.Message == "" && !errorOnly && !hasBg {
		hasBg = sp.s.paneHasLocalWork(ctx, snapshot.PaneID, snapshot.Kind)
	}
	screenToolAfter := false
	if hasDetectScreen && !hasTranscript && !checkedReportAt.IsZero() {
		_, screenToolAfter, _ = inspectScreenPostReportToolsForWorker(detectScreen, snapshot.Name)
	}
	now := sp.now()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w = sp.observedWorkerLocked(obs)
	if w == nil || probeExpired(ctx) || (w.Status == workerStatusRetrying && sp.workerRetryGen[w.Name] != retryGen) {
		return
	}
	if fin.syncStatus {
		if !sp.transitionWorkerLiveLocked(w, settledStatus, workerTransitionLiveSync, "", now) {
			return
		}
		sp.changedLocked()
	}
	if fromWaiting {
		sp.initWorkerRetryMapsLocked()
		sp.workerBgCheckAt[w.Name] = now
	}
	_, hasPendingReport := sp.workerReportState[w.Name]
	if !errorOnly && (w.Status == workerStatusError || w.Status == workerStatusBlocked || (w.Status == workerStatusStarting && !hasPendingReport)) {
		return
	}
	// Error detection always runs first and is never swallowed by `collie report`.
	if errInfo.Message != "" {
		// Its agent stopped on a model API error (outage, rate limit, auth,
		// quota, region drift, invalid model...): the turn ended, the work did not.
		sp.handleWorkerAPIErrorLocked(w, errInfo, summary)
		return
	}
	if errorOnly {
		if sp.workerPromptAt[w.Name].Equal(promptAt) {
			delete(sp.workerPromptAt, w.Name)
		}
		return
	}
	reportOneShotDone := false
	if rt, ok := sp.workerReportState[w.Name]; ok && rt.reportAt.Equal(w.ReportAt) {
		reportOneShotDone = rt.oneShotDone
	}
	probeForCurrentReport := checkedReportAt.IsZero() || !w.ReportAt.After(checkedReportAt)
	probeWorked := probeForCurrentReport && ((hasTranscript && txPostReportWorked) || (!hasTranscript && screenToolAfter) || outcome.liveWorked || outcome.sessionConflict)
	canRetireCurrentReport := func() bool {
		if (!w.OneShot && !reportOneShotDone) || w.ReportAt.IsZero() || isBlockedWorkerReport(w.LastReport) {
			return false
		}
		if !workerReportMatchesBinding(w, w.ReportAt) {
			return false
		}
		if probeWorked {
			return false
		}
		if sp.workerTurnAt[w.Name].After(w.ReportAt) ||
			sp.workerPromptAt[w.Name].After(w.ReportAt) ||
			sp.gc.activity[w.Name].After(w.ReportAt) ||
			hasTriggerForWorkerAfterLocked(sp.st.Triggers, w.Name, w.ReportAt) {
			return false
		}
		if sp.workerReportRetireVetoedLocked(w, w.ReportAt, hasTranscript) {
			return false
		}
		return true
	}
	if hasBg {
		if fromWaiting || !sp.transitionWorkerSettledLocked(w, workerStatusWaiting, now) {
			if probeWorked {
				sp.markWorkerPostReportWorkLocked(w.Name)
				sp.cancelWorkerOneShotRetireLocked(w.Name)
			} else if canRetireCurrentReport() {
				// Arm (without resetting an already-armed timer for the same
				// report) so a oneshot with a successful non-BLOCKED report
				// re-evaluates via drain/live/quiet/transcript once bg clears.
				sp.scheduleWorkerOneShotRetireLocked(w, w.ReportAt)
			}
			return
		}
		sp.changedLocked()
		log.Printf("worker %s: turn ended with background work active; suppressing mid-turn wake", w.Name)
		if sp.s != nil {
			sp.s.onWorkerSettledQuota(w.Kind)
		}
		if probeWorked {
			sp.markWorkerPostReportWorkLocked(w.Name)
			sp.cancelWorkerOneShotRetireLocked(w.Name)
		} else if canRetireCurrentReport() {
			sp.scheduleWorkerOneShotRetireLocked(w, w.ReportAt)
		}
		return
	}
	if probeWorked {
		// Record confirmed post-report work BEFORE transitionWorkerSettledLocked
		// clears workerReportState so the stale report stays vetoed across settlement.
		sp.markWorkerPostReportWorkLocked(w.Name)
	}
	prevStatus := w.Status
	fromWorking := prevStatus == "working"
	suppressSettled := sp.shouldSuppressSettledByReportLocked(w, turnAt, checkedReportAt, now, hasTranscript, txPostReportWorked, screenToolAfter)
	waitingOneShotRetire := fromWaiting && canRetireCurrentReport()
	retireEligible := canRetireCurrentReport()
	curBase := sp.workerBaseline[w.Name]
	alertEmpty := !suppressSettled && !foundNew && !txPostReportWorked && !screenToolAfter &&
		shouldAlertEmptyTurn(turnAct, fromWorking, hasTranscript, w.ReportAt, turnAt, curBase)
	if suppressSettled {
		settledStatus = workerStatusDone
	} else if settledStatus == "" {
		settledStatus = workerStatusIdle
	}
	if !sp.transitionWorkerSettledLocked(w, settledStatus, now) {
		return
	}
	if foundNew || alertEmpty || turnAct.hasBackground {
		sp.initWorkerRetryMapsLocked()
		if newTurnID != "" {
			curBase.lastTurnID = newTurnID
		}
		if newAssistantAt > curBase.lastAssistantAt {
			curBase.lastAssistantAt = newAssistantAt
		}
		if newTurnID == "" && turnAct.latestTurnID != "" {
			curBase.lastTurnID = turnAct.latestTurnID
		}
		curBase.lastActivityAt = max(curBase.lastActivityAt, turnAct.latestAt, newAssistantAt)
		if turnAct.msgCount > curBase.msgCount {
			curBase.msgCount = turnAct.msgCount
		}
		if turnAct.userCount > curBase.userCount {
			curBase.userCount = turnAct.userCount
		}
		if turnAct.rawAssistantCount > curBase.rawAssistantCount {
			curBase.rawAssistantCount = turnAct.rawAssistantCount
		}
		curBase.emptyAlerted = alertEmpty || (curBase.emptyAlerted && !foundNew)
		sp.workerBaseline[w.Name] = curBase
	}
	sp.changedLocked()
	if suppressSettled {
		log.Printf("worker %s: closing report already delivered for this turn; suppressing duplicate finished-a-turn", w.Name)
		if retireEligible {
			sp.scheduleWorkerOneShotRetireLocked(w, w.ReportAt)
		}
	} else {
		if waitingOneShotRetire {
			// Background work cleared after a successful non-BLOCKED report
			// (including after a Hub restart without an in-memory tracker):
			// keep/arm oneshot retirement rather than canceling it.
			sp.scheduleWorkerOneShotRetireLocked(w, w.ReportAt)
		} else {
			sp.cancelWorkerOneShotRetireLocked(w.Name)
		}
		if foundNew {
			sp.ingestWorkerTurnLocked(w, summary)
		} else if txPostReportWorked || screenToolAfter {
			fallback := summary
			if (fallback == "" || fallback == "(no new output captured for this turn)") && hasDetectScreen && strings.TrimSpace(detectScreen) != "" {
				fallback = tailLines(detectScreen, 14)
			}
			sp.ingestWorkerTurnLocked(w, fallback)
		} else if alertEmpty {
			detail := formatWorkerEmptyTurnActivity(turnAct, hasTranscript)
			log.Printf("worker %s: abnormal empty-output settle (%s); alerting router", w.Name, detail)
			bin := sp.cliBin()
			body := fmt.Sprintf(
				"worker %s settled with empty output and no report (%s). Inspect via `%s show %s`.",
				w.Name, detail, bin, w.Name,
			)
			if turnAct.lastInterim != "" {
				body += "\nLast interim note: " + turnAct.lastInterim
			}
			sp.ingestWorkerTriggerLocked(w, workerTriggerError, body, "无输出或回报："+detail)
		} else {
			log.Printf("worker %s: turn settled with no new output; suppressing router wake", w.Name)
		}
	}
	if sp.s != nil {
		sp.s.onWorkerSettledQuota(w.Kind)
	}
}

func (sp *Super) ingestWorkerTurnLocked(w *Worker, summary string) *Trigger {
	quote := strings.TrimSpace(summary)
	if quote == "" || quote == "(no output captured)" {
		quote = "完成了一轮"
	}
	return sp.ingestWorkerEventLocked(w, workerTriggerTurn,
		fmt.Sprintf("worker %s finished a turn. Last message:\n%s", w.Name, summary), quote, w.Name+" 完成了一轮", "done")
}

func (sp *Super) hasWorkerTranscriptLocked(name string, gen, stopEpoch uint64) bool {
	if sp == nil || name == "" {
		return false
	}
	prefix := name + "|"
	suffix := fmt.Sprintf("|%d|%d", gen, stopEpoch)
	sp.transcriptsMu.Lock()
	defer sp.transcriptsMu.Unlock()
	for k := range sp.transcripts {
		if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

func (sp *Super) workerCachedTranscriptSourcesLocked(name string, gen, stopEpoch uint64) []workerTxSource {
	if sp == nil || name == "" {
		return nil
	}
	prefix := name + "|"
	suffix := fmt.Sprintf("|%d|%d", gen, stopEpoch)
	sp.transcriptsMu.Lock()
	defer sp.transcriptsMu.Unlock()
	var out []workerTxSource
	for k, tr := range sp.transcripts {
		if tr == nil || tr.path == "" {
			continue
		}
		if strings.HasPrefix(k, prefix) && strings.HasSuffix(k, suffix) {
			out = append(out, workerTxSource{path: tr.path, format: tr.format})
		}
	}
	return out
}

func countTranscriptWorkSignals(msgs []*Message) (asks, nonPlanTools int) {
	for _, m := range msgs {
		if m == nil {
			continue
		}
		switch m.Kind {
		case "ask":
			asks++
		case "tool":
			if !isPlanToolName(m.Name) {
				nonPlanTools++
			}
		}
	}
	return asks, nonPlanTools
}

func sameTranscriptFile(pathA, pathB string) bool {
	if pathA == "" || pathB == "" {
		return false
	}
	if pathA == pathB {
		return true
	}
	fa, fia, err := openRegularFileNoBlock(pathA)
	if err != nil {
		return false
	}
	fa.Close()
	fb, fib, err := openRegularFileNoBlock(pathB)
	if err != nil {
		return false
	}
	fb.Close()
	return os.SameFile(fia, fib)
}

func mergeTxSources(lists ...[]workerTxSource) []workerTxSource {
	var out []workerTxSource
	seen := map[workerTxSource]bool{}
	for _, list := range lists {
		for _, s := range list {
			if s.path == "" || seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (sp *Super) forgetWorkerTranscripts(name string) {
	if sp == nil || name == "" {
		return
	}
	prefix := name + "|"
	sp.transcriptsMu.Lock()
	for k := range sp.transcripts {
		if strings.HasPrefix(k, prefix) {
			delete(sp.transcripts, k)
		}
	}
	sp.transcriptsMu.Unlock()
}

// lockWorkerTranscript resolves paths before taking transcriptsMu. Transcript
// discovery can acquire Super.mu, which also guards cache invalidation at Stop.
// Callers unlock transcriptsMu after reading the transcript, including on a miss.
func (sp *Super) lockWorkerTranscript(w Worker, pane string, a agentDetail) *transcript {
	ck, kind, sessKind, value := sp.s.transcriptCacheKey(w.Name, pane, a)
	ck += fmt.Sprintf("|%d|%d", w.generation, w.stopEpoch)
	sp.transcriptsMu.Lock()
	if tr := sp.transcripts[ck]; tr != nil {
		return tr
	}
	sp.transcriptsMu.Unlock()

	path, format := sp.s.findTranscript(kind, sessKind, value, pane, deref(a.Cwd))
	sp.transcriptsMu.Lock()
	if path == "" {
		return nil
	}
	if tr := sp.transcripts[ck]; tr != nil {
		return tr
	}
	if sp.transcripts == nil {
		sp.transcripts = map[string]*transcript{}
	}
	tr := newTranscript(path, format)
	sp.transcripts[ck] = tr
	return tr
}

// selectAssistantAfterBaseline returns the latest non-interim assistant message
// from msgs that was produced strictly after base. Interim tool-lead commentary
// (Phase == "interim") is skipped so an interrupted mid-turn narration cannot
// masquerade as a completed turn. When base is inactive (zero), it falls back
// to returning the latest non-interim assistant message.
func selectAssistantAfterBaseline(msgs []*Message, base workerTurnBaseline) (text, turnID string, startedAt int64, ok bool) {
	sinceMs := int64(0)
	if !base.deliveredAt.IsZero() {
		sinceMs = base.deliveredAt.UnixMilli() - 1000
	}
	watermarkAt := max(base.lastActivityAt, base.lastAssistantAt)
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil || m.Kind != "assistant" || m.Phase == "interim" {
			continue
		}
		if !base.active() {
			return m.Text, m.TurnID, m.StartedAt, true
		}
		// The tail can stay at a fixed length as new messages displace old
		// ones. Use timestamps when available and counts as a fallback.
		if base.msgCount > 0 && i < base.msgCount && (m.StartedAt == 0 || (watermarkAt == 0 && sinceMs == 0)) {
			continue
		}
		if base.lastTurnID != "" && m.TurnID == base.lastTurnID && !m.background {
			continue
		}
		after := base.lastAssistantAt
		if m.background {
			after = watermarkAt
			if m.StartedAt == 0 && base.lastTurnID != "" && m.TurnID == base.lastTurnID {
				continue
			}
		}
		if m.StartedAt > 0 && m.StartedAt <= after {
			continue
		}
		if m.StartedAt > 0 && sinceMs > 0 {
			if m.StartedAt >= sinceMs {
				return m.Text, m.TurnID, m.StartedAt, true
			}
			continue
		}
		if m.background && m.StartedAt > watermarkAt {
			return m.Text, m.TurnID, m.StartedAt, true
		}
		if base.lastTurnID != "" && m.TurnID != "" && m.TurnID != base.lastTurnID {
			return m.Text, m.TurnID, m.StartedAt, true
		}
		if base.msgCount > 0 && i >= base.msgCount {
			return m.Text, m.TurnID, m.StartedAt, true
		}
		if sinceMs == 0 && base.lastTurnID == "" && base.msgCount == 0 && !base.resumed {
			return m.Text, m.TurnID, m.StartedAt, true
		}
	}
	return "", "", 0, false
}

// selectTurnActivityAfterBaseline inspects transcript messages and raw
// assistant counters strictly after base to detect turns that did substantive
// work (thinking, tool calls, interactive asks, or empty/redacted assistant
// records) without producing any visible assistant text message.
func selectTurnActivityAfterBaseline(msgs []*Message, tr *transcript, base workerTurnBaseline) workerTurnActivity {
	act := workerTurnActivity{
		msgCount: len(msgs),
	}
	if tr != nil {
		act.userCount = tr.userCount
		act.rawAssistantCount = tr.rawAssistantCount
	}
	sinceMs := int64(0)
	if !base.deliveredAt.IsZero() {
		sinceMs = base.deliveredAt.UnixMilli() - 1000
	}
	watermarkAt := max(base.lastActivityAt, base.lastAssistantAt)
	for i, m := range msgs {
		if m == nil || m.background {
			continue
		}
		isInterim := m.Kind == "assistant" && m.Phase == "interim"
		if m.Kind != "thought" && m.Kind != "tool" && m.Kind != "ask" && m.Kind != "user" && !isInterim {
			continue
		}
		if base.active() {
			if base.msgCount > 0 && i < base.msgCount && (m.StartedAt == 0 || (watermarkAt == 0 && sinceMs == 0)) {
				continue
			}
			if watermarkAt > 0 && m.StartedAt > 0 && m.StartedAt <= watermarkAt {
				continue
			}
			if base.lastTurnID != "" && m.TurnID != "" && m.TurnID == base.lastTurnID {
				sameTurnFresh := (base.msgCount > 0 && i >= base.msgCount) ||
					(m.StartedAt > 0 && (sinceMs == 0 || m.StartedAt >= sinceMs) && (watermarkAt == 0 || m.StartedAt > watermarkAt))
				if !sameTurnFresh {
					continue
				}
			}
			if m.StartedAt > 0 && sinceMs > 0 && m.StartedAt < sinceMs {
				continue
			}
			if m.StartedAt == 0 {
				structural := (base.msgCount > 0 && i >= base.msgCount) ||
					(base.lastTurnID != "" && m.TurnID != "" && m.TurnID != base.lastTurnID) ||
					(sinceMs == 0 && base.lastTurnID == "" && base.msgCount == 0 && !base.resumed)
				if !structural {
					continue
				}
			}
		}
		if m.TurnID != "" {
			act.latestTurnID = m.TurnID
		}
		if m.StartedAt > act.latestAt {
			act.latestAt = m.StartedAt
		}
		switch m.Kind {
		case "thought":
			act.thoughts++
			act.hasActivity = true
		case "tool":
			act.tools++
			act.hasActivity = true
			if nm := strings.TrimSpace(m.Name); nm != "" {
				act.lastTool = nm
			}
		case "ask":
			act.asks++
			act.hasActivity = true
		case "assistant":
			if m.Phase == "interim" {
				act.hasActivity = true
				if txt := oneLine(m.Text); txt != "" {
					act.lastInterim = clip(txt, 160)
				}
			}
		case "user":
			act.hasUserTurn = true
		}
	}
	if tr != nil {
		fresh := func(index int, at int64) bool {
			if index == 0 {
				return false
			}
			if !base.active() {
				return true
			}
			if at == 0 {
				return base.rawAssistantCount > 0 && index > base.rawAssistantCount
			}
			return at > watermarkAt && at >= sinceMs && index > base.rawAssistantCount
		}
		if act.rawAssistant = fresh(tr.lastForegroundRaw, tr.lastRawAssistantAt); act.rawAssistant {
			act.hasActivity = true
			act.latestAt = max(act.latestAt, tr.lastRawAssistantAt)
		}
		if act.hasBackground = fresh(tr.lastBackgroundRaw, tr.lastBackgroundAt); act.hasBackground {
			act.latestAt = max(act.latestAt, tr.lastBackgroundAt)
		}
	}
	return act
}

func reportedInTurn(reportAt, turnAt time.Time) bool {
	if reportAt.IsZero() {
		return false
	}
	return turnAt.IsZero() || !reportAt.Before(turnAt)
}

func shouldAlertEmptyTurn(act workerTurnActivity, fromWorking, hasTranscript bool, reportAt, turnAt time.Time, base workerTurnBaseline) bool {
	if act.hasActivity {
		return true
	}
	if !fromWorking || reportedInTurn(reportAt, turnAt) || base.emptyAlerted {
		return false
	}
	if act.hasUserTurn {
		return true
	}
	return !hasTranscript && (!turnAt.IsZero() || !base.deliveredAt.IsZero())
}

func formatWorkerEmptyTurnActivity(act workerTurnActivity, hasTranscript bool) string {
	var parts []string
	if act.thoughts > 0 {
		unit := "thought block"
		if act.thoughts > 1 {
			unit = "thought blocks"
		}
		parts = append(parts, fmt.Sprintf("%d %s", act.thoughts, unit))
	}
	if act.tools > 0 {
		unit := "tool call"
		if act.tools > 1 {
			unit = "tool calls"
		}
		s := fmt.Sprintf("%d %s", act.tools, unit)
		if act.lastTool != "" {
			s += fmt.Sprintf(" (last: %s)", clip(act.lastTool, 40))
		}
		parts = append(parts, s)
	}
	if act.asks > 0 {
		unit := "prompt"
		if act.asks > 1 {
			unit = "prompts"
		}
		parts = append(parts, fmt.Sprintf("%d %s", act.asks, unit))
	}
	if len(parts) > 0 {
		return "transcript recorded " + strings.Join(parts, ", ") + " after baseline"
	}
	if act.lastInterim != "" {
		return "transcript recorded only an interim note with no final assistant reply after baseline"
	}
	if act.rawAssistant {
		return "transcript recorded an assistant response with no visible text after baseline"
	}
	if act.hasUserTurn {
		return "prompt was consumed in transcript but the turn ended with no assistant output"
	}
	if !hasTranscript {
		return "settled from working without a readable transcript or report"
	}
	return "settled from working without visible output"
}

type workerTranscriptSnap struct {
	hasTranscript bool
	userCount     int
	recentUsers   []routerUserMsg
}

func (sp *Super) readLocalWorkerTranscriptSnap(ctx context.Context, w *Worker) (workerTurnBaseline, workerTranscriptSnap) {
	var base workerTurnBaseline
	var snap workerTranscriptSnap
	if sp == nil || w == nil || w.PaneID == "" || sp.s == nil || sp.s.herdr == nil {
		return base, snap
	}
	if _, machine := split(w.PaneID); machine != "" {
		return base, snap
	}
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	if sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": w.PaneID}, &info) != nil {
		return base, snap
	}
	if (info.Agent.Agent == nil || strings.TrimSpace(*info.Agent.Agent) == "") && w.Kind != "" {
		k := w.Kind
		info.Agent.Agent = &k
	}
	if w.Session != "" && (info.Agent.Session == nil || sessionID(info.Agent.Session.Kind, info.Agent.Session.Value) != w.Session) {
		info.Agent.Session = &struct {
			Kind  string `json:"kind"`
			Value string `json:"value"`
		}{Kind: "id", Value: w.Session}
	}
	tr := sp.lockWorkerTranscript(*w, w.PaneID, info.Agent)
	defer sp.transcriptsMu.Unlock()
	if tr == nil {
		return base, snap
	}
	tr.update()
	msgs := tr.view()
	base.msgCount = len(msgs)
	base.rawAssistantCount = tr.rawAssistantCount
	base.lastActivityAt = max(tr.lastRawAssistantAt, tr.lastBackgroundAt)
	inViewUsers := 0
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if m.Kind == "user" {
			inViewUsers++
		}
		if m.TurnID != "" {
			base.lastTurnID = m.TurnID
		}
		if m.Kind == "assistant" && m.StartedAt > base.lastAssistantAt {
			base.lastAssistantAt = m.StartedAt
		}
		if (m.Kind == "assistant" || m.Kind == "thought" || m.Kind == "tool" || m.Kind == "ask") && m.StartedAt > base.lastActivityAt {
			base.lastActivityAt = m.StartedAt
		}
	}
	totalUsers := tr.userCount
	if totalUsers < inViewUsers {
		totalUsers = inViewUsers
	}
	base.userCount = totalUsers
	recent := make([]routerUserMsg, 0, inViewUsers)
	seq := totalUsers - inViewUsers
	for _, m := range msgs {
		if m != nil && m.Kind == "user" {
			seq++
			recent = append(recent, routerUserMsg{seq: seq, text: m.Text, startedAt: m.StartedAt})
		}
	}
	snap = workerTranscriptSnap{
		hasTranscript: true,
		userCount:     totalUsers,
		recentUsers:   recent,
	}
	return base, snap
}

func (sp *Super) captureLocalWorkerBaseline(ctx context.Context, w *Worker) workerTurnBaseline {
	base, _ := sp.readLocalWorkerTranscriptSnap(ctx, w)
	return base
}

// workerSnapConfirmsAck reports whether a worker's local transcript snapshot
// proves that ack's prompt was consumed. Trigger-ID content matching
// (userMsgMatchesAnyTrigger, matching "ref #t..." carried by follow-ups) is
// checked first so a skewed count or shifted tail window still confirms
// consumption; monotonic userCount growth is checked second while skipping
// messages that clearly belong to another Collie trigger batch.
func workerSnapConfirmsAck(snap workerTranscriptSnap, ack pendingWorkerDelivery) (string, bool) {
	if !snap.hasTranscript {
		return "", false
	}
	if len(ack.triggerIDs) > 0 {
		for i := len(snap.recentUsers) - 1; i >= 0; i-- {
			if userMsgMatchesAnyTrigger(snap.recentUsers[i].text, ack.triggerIDs) {
				return "transcript-id", true
			}
		}
	}
	if snap.userCount > ack.preUserCnt {
		promptCarriesTriggerID := len(ack.triggerIDs) > 0 && userMsgMatchesAnyTrigger(ack.prompt, ack.triggerIDs)
		if !promptCarriesTriggerID || len(snap.recentUsers) == 0 {
			return "transcript-count", true
		}
		for i := len(snap.recentUsers) - 1; i >= 0; i-- {
			u := snap.recentUsers[i]
			if u.seq <= ack.preUserCnt {
				break
			}
			if !looksLikeOtherCollieBatch(u.text, ack.triggerIDs) {
				return "transcript-count", true
			}
		}
	}
	return "", false
}

func (sp *Super) lastAssistant(ctx context.Context, w *Worker) string {
	var base workerTurnBaseline
	if sp != nil && w != nil {
		sp.mu.Lock()
		base = sp.workerBaseline[w.Name]
		sp.mu.Unlock()
	}
	txt, _, _, _ := sp.lastAssistantWithBaseline(ctx, w, base, false)
	return txt
}

func (sp *Super) lastAssistantWithBaseline(ctx context.Context, w *Worker, base workerTurnBaseline, allowFlushRetry bool) (string, bool, string, int64) {
	txt, ok, tid, sat, _, _ := sp.lastAssistantWithReportCheck(ctx, w, base, time.Time{}, time.Time{}, allowFlushRetry)
	return txt, ok, tid, sat
}

func (sp *Super) lastAssistantWithReportCheck(ctx context.Context, w *Worker, base workerTurnBaseline, reportAt, turnAt time.Time, allowFlushRetry bool) (string, bool, string, int64, bool, bool) {
	out := sp.inspectWorkerTurnOutcome(ctx, w, base, reportAt, turnAt, allowFlushRetry)
	return out.summary, out.foundNew, out.newTurnID, out.newAssistantAt, out.hasTranscript, out.txPostReportWorked
}

func (sp *Super) inspectWorkerTurnOutcome(ctx context.Context, w *Worker, base workerTurnBaseline, reportAt, turnAt time.Time, allowFlushRetry bool) workerTurnOutcome {
	return sp.inspectWorkerTurnOutcomeWithOpts(ctx, w, base, reportAt, turnAt, allowFlushRetry, false, nil)
}

func (sp *Super) inspectWorkerTurnOutcomeStrict(ctx context.Context, w *Worker, base workerTurnBaseline, reportAt, turnAt time.Time) workerTurnOutcome {
	return sp.inspectWorkerTurnOutcomeWithOpts(ctx, w, base, reportAt, turnAt, false, true, nil)
}

func (sp *Super) inspectWorkerTurnOutcomeStrictWithPrev(ctx context.Context, w *Worker, base workerTurnBaseline, reportAt, turnAt time.Time, prevTx *postReportTxSnapshot) workerTurnOutcome {
	return sp.inspectWorkerTurnOutcomeWithOpts(ctx, w, base, reportAt, turnAt, false, true, prevTx)
}

func liveIDMatchesWorker(liveID, workerID string) bool {
	liveID = strings.TrimSpace(liveID)
	workerID = strings.TrimSpace(workerID)
	if liveID == "" || workerID == "" {
		return true
	}
	lp, lm := split(liveID)
	wp, wm := split(workerID)
	if lp != wp {
		return false
	}
	return lm == "" || lm == wm
}

func (sp *Super) inspectWorkerTurnOutcomeWithOpts(ctx context.Context, w *Worker, base workerTurnBaseline, reportAt, turnAt time.Time, allowFlushRetry, freshStrict bool, prevTx *postReportTxSnapshot) workerTurnOutcome {
	if sp == nil || w == nil || sp.s == nil || sp.s.herdr == nil {
		if base.active() {
			return workerTurnOutcome{summary: "(no new output captured for this turn)"}
		}
		return workerTurnOutcome{summary: "(no output captured)"}
	}
	bin := sp.cliBin()
	if !base.active() && !turnAt.IsZero() && sp.s.resolveTranscriptKind(w.Kind) == "claude" {
		// Direct input and monitor notifications can start a Claude turn
		// without a Collie delivery. Use the observed turn as its lower bound.
		base.deliveredAt = turnAt
	}
	if pane, machine := split(w.PaneID); machine != "" {
		// Its transcript lives on that computer: ask its node.
		if c, err := sp.s.herdr.Client(machine); err == nil {
			q := url.Values{}
			if k := strings.TrimSpace(w.Kind); k != "" {
				q.Set("kind", k)
			}
			if sess := strings.TrimSpace(w.Session); sess != "" {
				q.Set("session", sess)
			}
			if !base.deliveredAt.IsZero() {
				q.Set("since_ms", strconv.FormatInt(base.deliveredAt.UnixMilli(), 10))
			}
			if base.lastTurnID != "" {
				q.Set("after_turn", base.lastTurnID)
			}
			if base.lastAssistantAt > 0 {
				q.Set("after_ms", strconv.FormatInt(base.lastAssistantAt, 10))
			}
			if base.lastActivityAt > 0 {
				q.Set("after_activity_ms", strconv.FormatInt(base.lastActivityAt, 10))
			}
			if base.msgCount > 0 {
				q.Set("after_count", strconv.Itoa(base.msgCount))
			}
			if base.rawAssistantCount > 0 {
				q.Set("after_raw_assistant", strconv.Itoa(base.rawAssistantCount))
			}
			u := "http://node/api/panes/" + url.PathEscape(pane) + "/last"
			if enc := q.Encode(); enc != "" {
				u += "?" + enc
			}
			fetch := func() workerTurnOutcome {
				req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
				resp, err := c.Do(req)
				if err != nil {
					return workerTurnOutcome{}
				}
				var out struct {
					Text              string `json:"text"`
					TurnID            string `json:"turn_id"`
					StartedAt         int64  `json:"started_at"`
					Stale             bool   `json:"stale"`
					HasTranscript     bool   `json:"has_transcript"`
					HasActivity       bool   `json:"has_activity"`
					HasUserTurn       bool   `json:"has_user_turn"`
					ThoughtCount      int    `json:"thought_count"`
					ToolCount         int    `json:"tool_count"`
					AskCount          int    `json:"ask_count"`
					RawAssistant      bool   `json:"raw_assistant"`
					LastTool          string `json:"last_tool"`
					LastInterim       string `json:"last_interim"`
					ActivityAt        int64  `json:"activity_at"`
					ActivityTurnID    string `json:"activity_turn_id"`
					MsgCount          int    `json:"msg_count"`
					UserCount         int    `json:"user_count"`
					RawAssistantCount int    `json:"raw_assistant_count"`
				}
				_ = json.NewDecoder(resp.Body).Decode(&out)
				resp.Body.Close()
				res := workerTurnOutcome{
					newTurnID:      out.TurnID,
					newAssistantAt: out.StartedAt,
					hasTranscript:  out.HasTranscript,
					activity: workerTurnActivity{
						hasActivity:       out.HasActivity,
						hasUserTurn:       out.HasUserTurn,
						thoughts:          out.ThoughtCount,
						tools:             out.ToolCount,
						asks:              out.AskCount,
						rawAssistant:      out.RawAssistant,
						lastTool:          out.LastTool,
						lastInterim:       out.LastInterim,
						latestTurnID:      out.ActivityTurnID,
						latestAt:          out.ActivityAt,
						msgCount:          out.MsgCount,
						userCount:         out.UserCount,
						rawAssistantCount: out.RawAssistantCount,
					},
				}
				if out.Text != "" {
					res.summary = clipWorkerTurnSummary(out.Text, w.Name, bin, "")
					res.foundNew = true
				}
				return res
			}
			res := fetch()
			if res.foundNew {
				return res
			}
			if allowFlushRetry && base.active() {
				if grace := sp.flushGrace(); grace > 0 {
					select {
					case <-ctx.Done():
					case <-time.After(grace):
						res = fetch()
						if res.foundNew {
							return res
						}
					}
				}
			}
			if base.active() || res.hasTranscript {
				res.summary = "(no new output captured for this turn)"
				return res
			}
		}
	} else if w.PaneID != "" {
		var info struct {
			Agent *agentDetail `json:"agent"`
		}
		target := w.PaneID
		if target == "" {
			target = w.Name
		}
		var lastRes workerTurnOutcome
		if err := sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": target}, &info); err != nil {
			lastRes.agentGetErr = err
		} else if info.Agent == nil {
			lastRes.agentDetailInvalid = true
		} else {
			a := *info.Agent
			liveStatus := strings.TrimSpace(a.Status)
			liveName := strings.TrimSpace(deref(a.Name))
			liveKind := strings.TrimSpace(deref(a.Agent))
			livePane := strings.TrimSpace(a.PaneID)
			liveWS := strings.TrimSpace(a.WorkspaceID)
			emptyDetail := a.Name == nil && a.Agent == nil && liveStatus == "" &&
				livePane == "" && liveWS == "" && a.Session == nil && a.Cwd == nil
			liveSess := ""
			unparseableSess := false
			if a.Session != nil {
				rawVal := strings.TrimSpace(a.Session.Value)
				if rawVal != "" {
					liveSess = strings.TrimSpace(sessionID(a.Session.Kind, rawVal))
					if liveSess == "" {
						unparseableSess = true
					}
				}
			}
			detailInvalid := emptyDetail || unparseableSess
			liveConflict := false
			liveWorked := false
			sessionConflict := false
			if liveStatus != "" && liveStatus != workerStatusIdle && liveStatus != workerStatusDone {
				liveConflict = true
				if liveStatus == workerStatusWorking || liveStatus == workerStatusBlocked {
					liveWorked = true
				}
			}
			if liveName != "" && w.Name != "" && liveName != w.Name {
				liveConflict = true
			}
			if liveKind != "" && w.Kind != "" && !sp.s.workerKindMatchesLive(w.Kind, liveKind) {
				liveConflict = true
			}
			if !liveIDMatchesWorker(livePane, w.PaneID) {
				liveConflict = true
			}
			if !liveIDMatchesWorker(liveWS, w.WorkspaceID) {
				liveConflict = true
			}
			if liveSess != "" && strings.TrimSpace(w.Session) != "" && liveSess != strings.TrimSpace(w.Session) {
				liveConflict = true
				sessionConflict = true
			}
			if !detailInvalid && (a.Agent == nil || strings.TrimSpace(*a.Agent) == "") && w.Kind != "" {
				k := w.Kind
				a.Agent = &k
			}
			// Only fill missing session from w.Session when detail is valid and
			// no unparseable or conflicting session was returned by the live agent.
			if !detailInvalid && !sessionConflict && w.Session != "" && liveSess == "" {
				a.Session = &struct {
					Kind  string `json:"kind"`
					Value string `json:"value"`
				}{Kind: "id", Value: w.Session}
			}
			readLocal := func() workerTurnOutcome {
				res := workerTurnOutcome{
					agentDetailInvalid: detailInvalid,
					liveConflict:       liveConflict,
					liveWorked:         liveWorked,
					sessionConflict:    sessionConflict,
					liveSession:        liveSess,
				}
				if detailInvalid {
					return res
				}
				explicitPathSource := a.Session != nil &&
					strings.EqualFold(strings.TrimSpace(a.Session.Kind), "path") &&
					strings.TrimSpace(a.Session.Value) != ""
				var prevSources []workerTxSource
				if freshStrict {
					cachedSources := sp.workerCachedTranscriptSourcesLocked(w.Name, w.generation, w.stopEpoch)
					if prevTx != nil {
						prevSources = mergeTxSources(cachedSources, prevTx.sources)
					} else {
						prevSources = cachedSources
					}
				}
				hadCachedTx := sp.hasWorkerTranscriptLocked(w.Name, w.generation, w.stopEpoch) || len(prevSources) > 0
				tr := sp.lockWorkerTranscript(*w, w.PaneID, a)
				if tr == nil {
					sp.transcriptsMu.Unlock()
					if freshStrict && (explicitPathSource || hadCachedTx) {
						res.transcriptUnreliable = true
					}
					return res
				}
				var msgs []*Message
				var reportMsgs []*Message
				var activeTr *transcript
				priorWorked := false
				if freshStrict {
					trPath, trFormat := tr.path, tr.format
					sp.transcriptsMu.Unlock()
					freshTr, ok := readFreshStrictTranscript(trPath, trFormat)
					if !ok {
						res.transcriptUnreliable = true
						return res
					}
					// If the session switched to a distinct readable file (not
					// the same inode hard link or AGY compact->full upgrade),
					// continuity cannot be proven and every prior source must
					// still be inspected for new user/tool work.
					for _, prev := range prevSources {
						resolvedPrev := resolveTranscriptPath(prev.path, prev.format)
						if resolvedPrev == trPath && prev.format == trFormat {
							continue
						}
						if prev.format == trFormat && sameTranscriptFile(resolvedPrev, trPath) {
							continue
						}
						res.transcriptUnreliable = true
						if prevTr, pok := readFreshStrictTranscript(prev.path, prev.format); pok {
							if !reportAt.IsZero() && transcriptHasPostReportWorkForWorker(prevTr.msgs, w.Name, reportAt, turnAt) {
								priorWorked = true
							}
						}
					}
					asks, nonPlanTools := countTranscriptWorkSignals(freshTr.msgs)
					if prevTx != nil && prevTx.primaryPath != "" &&
						(prevTx.primaryPath == trPath || sameTranscriptFile(prevTx.primaryPath, trPath)) &&
						(freshTr.userCount > prevTx.userCount || asks > prevTx.askCount) {
						// Proven new user turn or ask appended between Phase 1
						// and Phase 2 checks (independent of timestamps, clock
						// skew tolerance, or report anchor). Completed tools
						// backfilled before an anchor do not count as new work.
						priorWorked = true
					}
					res.txSnap = postReportTxSnapshot{
						sources:          mergeTxSources(prevSources, []workerTxSource{{path: trPath, format: trFormat}}),
						primaryPath:      trPath,
						primaryFormat:    trFormat,
						userCount:        freshTr.userCount,
						askCount:         asks,
						nonPlanToolCount: nonPlanTools,
					}
					activeTr = freshTr
					msgs = freshTr.view()
					// Shutdown safety must inspect the full parsed transcript so
					// UI display limits (60/240) never drop in-flight turn tools.
					reportMsgs = freshTr.msgs
				} else {
					defer sp.transcriptsMu.Unlock()
					tr.update()
					activeTr = tr
					msgs = tr.view()
					reportMsgs = msgs
				}
				worked := priorWorked || (!reportAt.IsZero() && transcriptHasPostReportWorkForWorker(reportMsgs, w.Name, reportAt, turnAt))
				act := selectTurnActivityAfterBaseline(msgs, activeTr, base)
				txt, tid, sat, ok := selectAssistantAfterBaseline(msgs, base)
				res.hasTranscript = true
				res.txPostReportWorked = worked
				res.activity = act
				if ok {
					res.summary = clipWorkerTurnSummary(txt, w.Name, bin, activeTr.path)
					res.foundNew = true
					res.newTurnID = tid
					res.newAssistantAt = sat
				}
				return res
			}
			lastRes = readLocal()
			if lastRes.foundNew {
				return lastRes
			}
			if lastRes.hasTranscript && allowFlushRetry && base.active() {
				if grace := sp.flushGrace(); grace > 0 {
					select {
					case <-ctx.Done():
					case <-time.After(grace):
						lastRes = readLocal()
						if lastRes.foundNew {
							return lastRes
						}
					}
				}
			}
		}
		if (base.active() && (lastRes.hasTranscript || base.resumed)) || lastRes.activity.hasBackground || (lastRes.hasTranscript && lastRes.activity.hasActivity) {
			// Do not fall back to raw terminal lines when a transcript exists or the
			// session was resumed: the screen still holds previous-turn output.
			lastRes.summary = "(no new output captured for this turn)"
			return lastRes
		}
		if res, err := sp.s.herdr.Read(ctx, w.PaneID, "detection", "text", 0); err == nil {
			lastRes.summary = tailLines(res.Text, 14)
			lastRes.foundNew = true
			lastRes.screenText = res.Text
			lastRes.hasScreenRead = true
			return lastRes
		} else {
			lastRes.screenReadErr = err
		}
		if base.active() {
			lastRes.summary = "(no new output captured for this turn)"
		} else {
			lastRes.summary = "(no output captured)"
		}
		return lastRes
	}
	if base.active() {
		return workerTurnOutcome{summary: "(no new output captured for this turn)"}
	}
	return workerTurnOutcome{summary: "(no output captured)"}
}

// screenHasUnsentPrompt detects whether a delivered prompt was pasted into the
// agent's composer box without being submitted (Enter swallowed), without ever
// matching empty/placeholder prompt text.
func screenHasUnsentPrompt(screen, prompt string) bool {
	tailLinesList := bottomNonEmptyLines(screen, 10)
	if len(tailLinesList) == 0 {
		return false
	}
	// bottomNonEmptyLines returns lines bottom-to-top (index 0 is bottom-most).
	// Limit the scan to the active composer box (from the bottom-most prompt line
	// downward) so an earlier sent turn in scrollback above an empty composer is
	// never mistaken for an unsent draft.
	activeLines := tailLinesList
	for i, l := range tailLinesList {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "›") || strings.HasPrefix(t, "❯") || strings.HasPrefix(t, ">") {
			activeLines = tailLinesList[:i+1]
			break
		}
	}
	lowTail := strings.ToLower(strings.Join(activeLines, "\n"))
	if strings.Contains(lowTail, "[pasted content") || strings.Contains(lowTail, "[pasted text") {
		return true
	}
	first := strings.TrimSpace(firstLine(prompt))
	runes := []rune(first)
	if len(runes) > 16 {
		runes = runes[:16]
	}
	snippet := strings.TrimSpace(string(runes))
	if len([]rune(snippet)) >= 6 {
		for _, l := range activeLines {
			t := strings.TrimSpace(l)
			if strings.HasPrefix(t, "›") || strings.HasPrefix(t, "❯") || strings.HasPrefix(t, ">") {
				if strings.Contains(t, snippet) {
					return true
				}
			}
		}
	}
	return false
}

// verifyWorkerPendingAck checks whether a delivered prompt was actually picked
// up by the worker. Consumption is confirmed via transcript content matching
// (trigger IDs) or monotonic user count; if Enter was swallowed it sends a
// single Enter; if the composer is already empty it grants a short grace window
// (~14s) for delayed transcript flush / mid-turn transitions and re-checks the
// transcript once more right before re-delivering (up to 2 times); otherwise it
// alerts the router instead of silently dropping work.
func (sp *Super) verifyWorkerPendingAck(ctx context.Context, obs workerObservation, ack pendingWorkerDelivery, a liveAgent) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return
	}
	currentLocked := func() (*Worker, pendingWorkerDelivery) {
		w := sp.observedWorkerLocked(obs)
		cur, ok := sp.workerPendingAck[obs.name]
		if w == nil || !ok || !cur.deliveredAt.Equal(ack.deliveredAt) ||
			cur.paneID != ack.paneID || cur.prompt != ack.prompt {
			return nil, pendingWorkerDelivery{}
		}
		return w, cur
	}
	sp.mu.Lock()
	w, _ := currentLocked()
	pane := firstNonEmpty(a.Pane, ack.paneID, obs.paneID)
	if sp.hubUpdating || w == nil || pane == "" || (obs.paneID != "" && obs.paneID != pane) || (ack.paneID != "" && ack.paneID != pane) {
		sp.mu.Unlock()
		return
	}
	snapshot := *cloneWorker(w)
	base := sp.workerBaseline[w.Name]
	sp.hubDeliveries++
	sp.mu.Unlock()
	defer sp.finishHubDelivery()

	clearAck := func() {
		sp.mu.Lock()
		if w, _ := currentLocked(); w != nil {
			delete(sp.workerPendingAck, obs.name)
		}
		sp.mu.Unlock()
	}
	canSend := func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		w, _ := currentLocked()
		return w != nil && !probeExpired(ctx) && !sp.hubUpdating && !sp.st.Settings.Paused
	}
	now := sp.now()
	_, machine := split(pane)
	isLocal := machine == ""

	checkConsumed := func() (string, bool) {
		if isLocal {
			_, snap := sp.readLocalWorkerTranscriptSnap(ctx, &snapshot)
			return workerSnapConfirmsAck(snap, ack)
		}
		// Remote worker: if post-baseline assistant output or turn activity already arrived, it was consumed.
		out := sp.inspectWorkerTurnOutcome(ctx, &snapshot, base, time.Time{}, time.Time{}, false)
		if out.foundNew || out.activity.hasUserTurn || out.activity.hasActivity {
			return "remote-assistant", true
		}
		return "", false
	}

	// 1. Transcript consumption check (trigger ID content match first, then userCount).
	if reason, ok := checkConsumed(); ok {
		log.Printf("worker %s: delivery acked (%s): triggers=%v pane=%s attempt=%d", obs.name, reason, ack.triggerIDs, pane, ack.attempts)
		clearAck()
		return
	}

	// 2. Inspect detection screen to distinguish auth walls, fatal API errors, working/dialog, unsent composer text, or dropped brief.
	rr, err := sp.s.herdr.Read(ctx, pane, "detection", "text", 0)
	if err != nil {
		return
	}
	wall, hasWall, stopLine := inspectWorkerScreen(rr.Text, "", sp.workerAuthDetectOptions(&snapshot, ack.prompt))
	if hasWall {
		if canSend() {
			sp.failWorkerCLIAuthWall(obs, wall)
		}
		return
	}
	hasUnsent := screenHasUnsentPrompt(rr.Text, ack.prompt)
	// If the composer still visibly holds our prompt, press Enter before treating
	// any error line in the scrollback as this delivery's outcome: a retryable
	// stop line may just be an earlier turn's error that has not scrolled away.
	sendEnterIfUnsent := func() bool {
		if !hasUnsent || ack.enterSent || !canSend() {
			return false
		}
		if e := sp.s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": pane, "keys": []string{"enter"}}, nil); e != nil {
			return false
		}
		log.Printf("worker %s: detected unsent prompt in composer on %s; sent enter", obs.name, pane)
		sp.mu.Lock()
		if w, cur := currentLocked(); w != nil {
			cur.enterSent = true
			cur.deliveredAt = now
			cur.emptyGraceUntil = time.Time{}
			sp.workerPendingAck[obs.name] = cur
		}
		sp.mu.Unlock()
		return true
	}
	if stopLine != "" {
		errInfo := classifyWorkerAPIError(stopLine)
		if errInfo.Message != "" {
			if errInfo.Retryable && sendEnterIfUnsent() {
				return
			}
			errInfo = sp.enrichWorkerAPIError(&snapshot, errInfo)
			sp.mu.Lock()
			if w, _ := currentLocked(); w != nil {
				sp.handleWorkerAPIErrorLocked(w, errInfo, "")
			}
			sp.mu.Unlock()
			return
		}
	}
	if screenLooksActivelyWorking(rr.Text) || screenAsks(rr.Text) {
		clearAck()
		return
	}
	if sendEnterIfUnsent() {
		return
	}

	// 3. Ambiguous empty-composer mid-turn window: when the composer has already
	// cleared (!hasUnsent), keep ack armed for a grace window (~14s) so delayed
	// transcript writes can confirm consumption before we re-deliver.
	if !hasUnsent {
		if grace := sp.ackEmptyGrace(); grace > 0 {
			if ack.emptyGraceUntil.IsZero() {
				until := now.Add(grace)
				log.Printf("worker %s: composer empty without transcript confirmation yet; deferring re-delivery for %s (triggers=%v)",
					obs.name, grace, ack.triggerIDs)
				sp.mu.Lock()
				if w, cur := currentLocked(); w != nil {
					cur.emptyGraceUntil = until
					sp.workerPendingAck[obs.name] = cur
				}
				sp.mu.Unlock()
				return
			}
			if now.Before(ack.emptyGraceUntil) {
				return
			}
		}
	}

	// 4. Final transcript refresh right before re-delivering via herdr.Prompt.
	if reason, ok := checkConsumed(); ok {
		log.Printf("worker %s: delivery acked before retry (%s): triggers=%v pane=%s attempt=%d", obs.name, reason, ack.triggerIDs, pane, ack.attempts)
		clearAck()
		return
	}

	if !canSend() {
		return
	}
	if ack.attempts < 2 {
		if e := sp.s.herdr.Prompt(ctx, pane, ack.prompt); e == nil {
			retryAt := sp.now()
			log.Printf("worker %s: prompt appeared unconsumed after %s; re-delivered (attempt %d/2)", obs.name, retryAt.Sub(ack.deliveredAt).Round(time.Millisecond), ack.attempts+1)
			sp.mu.Lock()
			if w, cur := currentLocked(); w != nil {
				cur.attempts++
				cur.enterSent = false
				cur.emptyGraceUntil = time.Time{}
				cur.deliveredAt = retryAt
				sp.workerPendingAck[obs.name] = cur
				if b, ok := sp.workerBaseline[obs.name]; ok {
					b.deliveredAt = retryAt
					sp.workerBaseline[obs.name] = b
				}
				sp.workerPromptAt[obs.name] = retryAt
			}
			sp.mu.Unlock()
			return
		}
	}
	// Retries exhausted without confirmation. Alert only while this delivery
	// still belongs to the observed worker and turn.
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w, _ := currentLocked(); w != nil && !probeExpired(ctx) {
		delete(sp.workerPendingAck, w.Name)
		log.Printf("worker %s: prompt still unconsumed after retries on %s", w.Name, pane)
		sp.ingestWorkerTriggerLocked(w, workerTriggerError,
			formatWorkerPromptRetryExhaustedTrigger(w.Name, ack.attempts), "重试后任务仍未启动")
	}
}

func formatWorkerPromptRetryExhaustedTrigger(workerName string, attempts int) string {
	return fmt.Sprintf("worker %s did not start after %d prompt retries; inspect or resend.", workerName, attempts)
}

// choicesText lists a dialog's choices for the router, numbered as `collie
// answer` takes them.
func (sp *Super) choicesText(ctx context.Context, pane string) string {
	rr, err := sp.s.herdr.Read(ctx, pane, "detection", "text", 0)
	if err != nil || !screenAsks(rr.Text) {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nChoices:")
	for i, c := range parseApproval(rr.Text).Choices {
		fmt.Fprintf(&b, "\n  %d. %s", i+1, c.Label)
	}
	return b.String()
}

// trustOwnDir answers the "do you trust this folder?" dialog for the router's
// own working directory. Collie created that directory and wrote every file in
// it, so asking the human adds friction without adding safety. Any other
// dialog (and any other directory) is left for the human.
func (sp *Super) trustOwnDir(ctx context.Context, pane string) {
	if sp.answerTrust(ctx, pane, sp.routerDir()) {
		log.Printf("router: trusted its own directory %s", sp.routerDir())
	}
}

func isTrustChoice(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	return (strings.HasPrefix(l, "yes") && strings.Contains(l, "trust")) || strings.HasPrefix(l, "trust and continue")
}

func isContinueWithoutTrustingChoice(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	return strings.Contains(l, "continue without trusting")
}

// isBypassCommandApprovalDialog reports whether screen is a live interactive
// tool/command permission dialog (such as agy's "Run this command?" or Claude
// Code's "Do you want to proceed?") that should be auto-approved under bypass
// mode (AskPermissions == false). It intentionally excludes general human
// design questions and never selects choices that persist to settings.json.
func isBypassCommandApprovalDialog(screen string) (Choice, bool) {
	if !screenAsks(screen) {
		return Choice{}, false
	}
	a := parseApproval(screen)
	if len(a.Choices) < 2 {
		return Choice{}, false
	}
	lowQ := strings.ToLower(a.Question + "\n" + a.Screen)
	hasPromptCue := strings.Contains(lowQ, "run this command") ||
		strings.Contains(lowQ, "requesting permission for") ||
		strings.Contains(lowQ, "do you want to proceed") ||
		strings.Contains(lowQ, "do you want to run") ||
		strings.Contains(lowQ, "would you like to run") ||
		strings.Contains(lowQ, "allow this command") ||
		strings.Contains(lowQ, "execute this command") ||
		strings.Contains(lowQ, "approve this command") ||
		strings.Contains(lowQ, "permission to run") ||
		strings.Contains(lowQ, "permission to read") ||
		strings.Contains(lowQ, "permission to write") ||
		strings.Contains(lowQ, "permission to edit")

	var sessionChoice *Choice
	var onceChoice *Choice
	hasApproveChoiceCue := false
	for i := range a.Choices {
		c := a.Choices[i]
		l := strings.ToLower(strings.TrimSpace(c.Label))
		if strings.Contains(l, "persist") || strings.Contains(l, "settings.json") {
			continue
		}
		if strings.HasPrefix(l, "yes, and always allow in this conversation") ||
			strings.HasPrefix(l, "yes, and don't ask again") ||
			(strings.HasPrefix(l, "yes, allow") && (strings.Contains(l, "this session") || strings.Contains(l, "this conversation"))) ||
			strings.HasPrefix(l, "always allow in this conversation") ||
			strings.HasPrefix(l, "allow for this session") {
			hasApproveChoiceCue = true
			if sessionChoice == nil {
				cp := c
				sessionChoice = &cp
			}
			continue
		}
		if l == "yes, run command" ||
			strings.HasPrefix(l, "yes, run ") ||
			l == "yes, allow" ||
			l == "allow once" ||
			l == "allow" ||
			l == "run command" ||
			l == "approve" {
			hasApproveChoiceCue = true
			if onceChoice == nil {
				cp := c
				onceChoice = &cp
			}
			continue
		}
		if l == "yes" || strings.HasPrefix(l, "yes, proceed") {
			if onceChoice == nil {
				cp := c
				onceChoice = &cp
			}
		}
	}
	if !hasPromptCue && !hasApproveChoiceCue {
		return Choice{}, false
	}
	if sessionChoice != nil {
		return *sessionChoice, true
	}
	if onceChoice != nil {
		return *onceChoice, true
	}
	return Choice{}, false
}

// workerBlockedHooksTrustHint returns an on-demand guidance sentence for
// trust/hooks approval dialogs so Codex hooks micro-operations stay out of the
// static ROUTER.md prompt (zero footprint during normal operation).
func workerBlockedHooksTrustHint(askNow bool, screenText, summary string) string {
	combined := screenText
	if summary != "" {
		if combined != "" {
			combined += "\n"
		}
		combined += summary
	}
	low := strings.ToLower(combined)
	isHooks := isCodexHooksReviewDialog(screenText) || isCodexHooksReviewDialog(summary) ||
		strings.Contains(low, "hooks need review") || strings.Contains(low, "review hooks")
	isTrust := strings.Contains(low, "trust this folder") || strings.Contains(low, "trust hooks") ||
		strings.Contains(low, "continue without trusting")
	if !isHooks && !isTrust {
		return ""
	}
	if askNow {
		return ` For trust/hooks dialogs under ask-before-tool, leave the choice to the human and never select "Review hooks".`
	}
	if isHooks {
		return ` For Codex hooks review in bypass mode, pick "Continue without trusting" or send esc; never select "Review hooks".`
	}
	return ` For trust dialogs in bypass mode, answer safely via choice or esc; never select "Review hooks".`
}

func formatWorkerBlockedTriggerText(workerName, note, bin, summary, choices string, askNow bool, screenText string) string {
	hint := workerBlockedHooksTrustHint(askNow, screenText, summary)
	return fmt.Sprintf("worker %s is BLOCKED on a dialog (%s). Answer routine prompts via `%s answer %s <choice>`; else leave for human.%s\nScreen:\n%s%s",
		workerName, note, bin, workerName, hint, summary, choices)
}

// isCodexHooksReviewDialog matches Codex's startup "Hooks need review" prompt
// only when the active approval menu itself lists hook-review choices, avoiding
// false positives on unrelated tool prompts that happen to mention hooks above.
func isCodexHooksReviewDialog(screen string) bool {
	if !strings.Contains(strings.ToLower(screen), "hooks need review") || !screenAsks(screen) {
		return false
	}
	for _, c := range parseApproval(screen).Choices {
		l := strings.ToLower(strings.TrimSpace(c.Label))
		if strings.Contains(l, "continue without trusting") || strings.Contains(l, "review hooks") {
			return true
		}
	}
	return false
}

func (sp *Super) noteAnsweredLocked(w *Worker) {
	if sp.lastAnswer == nil {
		sp.lastAnswer = map[string]time.Time{}
	}
	if w == nil || w.Ended || w.Stopped {
		return
	}
	if w.PaneID != "" {
		sp.lastAnswer[w.PaneID] = time.Now()
	}
	if sp.transitionWorkerPromptLocked(w, workerTransitionDialogAnswered, sp.now()) {
		sp.changedLocked()
	}
}

// isClaudeSecurityNotesScreen narrowly anchors Claude Code's first-run
// "Security notes:" disclaimer screen, which only accepts Enter and has no
// selection cursor or idle prompt below it.
func isClaudeSecurityNotesScreen(screen string) bool {
	low := strings.ToLower(screen)
	if !strings.Contains(low, "security notes:") ||
		!strings.Contains(low, "claude can make mistakes.") ||
		!strings.Contains(low, "prompt injection") ||
		!strings.Contains(low, "press enter to continue") {
		return false
	}
	a := parseApproval(screen)
	return !a.idleBelow && a.after <= maxBelowMenu && isSingleEnterContinueChoice(a)
}

func (sp *Super) isRouterOwnDir(dir string) bool {
	if sp == nil || strings.TrimSpace(dir) == "" || strings.TrimSpace(sp.dir) == "" {
		return false
	}
	cleanDir := filepath.Clean(dir)
	if cleanDir == filepath.Clean(sp.routerDir()) {
		return true
	}
	if rr := sp.resolvedRouterDir(); rr != "" {
		home := ""
		if sp.s != nil {
			home = sp.s.home
		}
		if !shouldSkipMacOSBackgroundPath(home, cleanDir) {
			if resolved, err := filepath.EvalSymlinks(cleanDir); err == nil && filepath.Clean(resolved) == rr {
				return true
			}
		}
	}
	return false
}

// answerTrust picks "Yes, I trust this folder" / "Trust and continue" when
// pane shows a folder-trust dialog for dir, the folder Collie started that
// agent in. Under bypass mode, it also safely dismisses Codex's "Hooks need
// review" startup prompt by picking "Continue without trusting" (or Esc skip),
// never trusting unreviewed hooks and never entering the "Review hooks" submenu.
// When AskPermissions is enabled, non-router directories are strictly refused
// so Collie never sends keys on behalf of the human.
func (sp *Super) answerTrust(ctx context.Context, pane, dir string) bool {
	return sp.answerTrustGuarded(ctx, pane, dir, nil)
}

func (sp *Super) answerWorkerTrust(ctx context.Context, obs workerObservation) bool {
	sp.mu.Lock()
	w := sp.observedWorkerLocked(obs)
	if w == nil || sp.st.Settings.AskPermissions {
		sp.mu.Unlock()
		return false
	}
	dir := w.Cwd
	sp.mu.Unlock()

	if !sp.answerTrustGuarded(ctx, obs.paneID, dir, func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return !sp.st.Settings.AskPermissions && sp.observedWorkerLocked(obs) != nil
	}) {
		return false
	}
	sp.mu.Lock()
	if w := sp.observedWorkerLocked(obs); w != nil {
		sp.noteAnsweredLocked(w)
	}
	sp.mu.Unlock()
	log.Printf("worker %s: trusted its folder %s", obs.name, dir)
	return true
}

func (sp *Super) answerTrustGuarded(ctx context.Context, pane, dir string, current func() bool) bool {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || pane == "" {
		return false
	}
	isRouterDir := sp.isRouterOwnDir(dir)
	sp.mu.Lock()
	ask := sp.st != nil && sp.st.Settings.AskPermissions
	if ask && !isRouterDir {
		sp.mu.Unlock()
		return false
	}
	if sp.lastTrust == nil {
		sp.lastTrust = map[string]time.Time{}
	}
	if time.Since(sp.lastTrust[pane]) < 5*time.Second {
		sp.mu.Unlock()
		return false
	}
	sp.lastTrust[pane] = time.Now()
	sp.mu.Unlock()

	rr, err := sp.s.herdr.Read(ctx, pane, "detection", "text", 0)
	if err != nil || (current != nil && !current()) {
		return false
	}
	if (!ask || isRouterDir) && isClaudeSecurityNotesScreen(rr.Text) {
		return sp.s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": pane, "keys": []string{"enter"}}, nil) == nil
	}
	if (!ask || isRouterDir) && screenAsks(rr.Text) && trustDialogFor(rr.Text, dir, sp.s.tilde(dir)) {
		for _, c := range parseApproval(rr.Text).Choices {
			if isTrustChoice(c.Label) {
				return sp.choose(ctx, pane, c) == nil
			}
		}
		return false
	}
	if !ask && isCodexHooksReviewDialog(rr.Text) {
		for _, c := range parseApproval(rr.Text).Choices {
			if isContinueWithoutTrustingChoice(c.Label) {
				return sp.choose(ctx, pane, c) == nil
			}
		}
		return sp.s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": pane, "keys": []string{"esc"}}, nil) == nil
	}
	if !ask {
		if choice, ok := isBypassCommandApprovalDialog(rr.Text); ok {
			if err := sp.choose(ctx, pane, choice); err == nil {
				log.Printf("bypass: auto-approved tool dialog on %s (%s)", pane, clip(choice.Label, 80))
				return true
			}
		}
	}
	return false
}

// choose answers a dialog in pane with one of its choices: cursor movement and
// Enter when the menu has a cursor, else its digit for a cursorless numbered menu.
func (sp *Super) choose(ctx context.Context, pane string, c Choice) error {
	if len(c.Keys) > 0 {
		return sp.s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": pane, "keys": c.Keys}, nil)
	}
	if c.Text != "" {
		return sp.s.herdr.Call(ctx, "pane.send_text", map[string]any{"pane_id": pane, "text": c.Text}, nil)
	}
	return sp.s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": pane, "keys": []string{"enter"}}, nil)
}

// pickChoice finds the choice the router named: its number as shown ("3"),
// its position, or words of its label.
func pickChoice(a Approval, want string) (Choice, bool) {
	want = strings.TrimSpace(want)
	for _, c := range a.Choices {
		if c.Text != "" && c.Text == want {
			return c, true
		}
	}
	if n, err := strconv.Atoi(want); err == nil && n >= 1 && n <= len(a.Choices) {
		return a.Choices[n-1], true
	}
	var hit []Choice
	for _, c := range a.Choices {
		if want != "" && strings.Contains(strings.ToLower(c.Label), strings.ToLower(want)) {
			hit = append(hit, c)
		}
	}
	if len(hit) == 1 {
		return hit[0], true
	}
	return Choice{}, false
}

func isPathContByte(b byte, allowUpperBoundary bool) bool {
	if !allowUpperBoundary && b >= 'A' && b <= 'Z' {
		return true
	}
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' || b == '/'
}

func containsTrustPath(text, cand string, allowUpperBoundary bool) bool {
	cand = strings.TrimRight(strings.TrimSpace(cand), "/")
	if cand == "" || cand == "~" {
		return false
	}
	off := 0
	for {
		idx := strings.Index(text[off:], cand)
		if idx < 0 {
			return false
		}
		pos := off + idx
		end := pos + len(cand)
		prevOK := pos == 0 || !isPathContByte(text[pos-1], false)
		nextOK := end == len(text) || !isPathContByte(text[end], allowUpperBoundary)
		if !nextOK && text[end] == '/' {
			nextOK = end+1 == len(text) || !isPathContByte(text[end+1], allowUpperBoundary)
		}
		if prevOK && nextOK {
			return true
		}
		off = pos + 1
	}
}

// trustDialogFor: the screen asks whether to trust a folder, and names dir
// (as given, symlink-resolved, with ~, line-wrapped across a narrow terminal,
// or by its last segment when a symlink prefix differs).
func trustDialogFor(screen, dir, tilde string) bool {
	if !strings.Contains(strings.ToLower(screen), "trust") || strings.TrimSpace(dir) == "" {
		return false
	}
	cleanDir := filepath.Clean(dir)
	var exactCands []string
	var bases []string
	addCand := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || p == "~" || p == "/" {
			return
		}
		if !slices.Contains(exactCands, p) {
			exactCands = append(exactCands, p)
		}
		if b := path.Base(filepath.ToSlash(p)); b != "" && b != "." && b != "/" && b != "~" && !slices.Contains(bases, b) {
			bases = append(bases, b)
		}
	}
	addCand(cleanDir)
	if tilde != "" && tilde != "~" {
		addCand(tilde)
	}
	if !shouldSkipMacOSBackgroundPath("", cleanDir) {
		if resolved, err := filepath.EvalSymlinks(cleanDir); err == nil && resolved != "" {
			addCand(filepath.Clean(resolved))
		}
	}
	for _, cand := range exactCands {
		if containsTrustPath(screen, cand, false) {
			return true
		}
	}

	rawLines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	norm := make([]string, len(rawLines))
	for i, l := range rawLines {
		norm[i] = strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "│┃|"))
	}

	// Join contiguous non-frame paragraphs without newlines so narrow-terminal
	// hard-wrapped paths (including paths with spaces) still match exact candidates.
	var para strings.Builder
	checkPara := func() bool {
		if para.Len() == 0 {
			return false
		}
		s := para.String()
		para.Reset()
		for _, cand := range exactCands {
			if containsTrustPath(s, cand, true) {
				return true
			}
		}
		return false
	}
	for _, l := range norm {
		if l == "" || frameRe.MatchString(l) || ruleRe.MatchString(l) {
			if checkPara() {
				return true
			}
			continue
		}
		para.WriteString(l)
	}
	if checkPara() {
		return true
	}

	// Progressive path-line joiner handles wrapped symlinked paths where the
	// prefix differs (e.g. remote host or mock path) and only /<base> matches.
	for i, l := range norm {
		if !strings.HasPrefix(l, "/") && !strings.HasPrefix(l, "~/") {
			continue
		}
		joined := l
		for step := 0; step < 4; step++ {
			trimmed := strings.TrimRight(joined, "/")
			for _, cand := range exactCands {
				if trimmed == strings.TrimRight(cand, "/") {
					return true
				}
			}
			for _, base := range bases {
				if strings.HasSuffix(trimmed, "/"+base) {
					return true
				}
			}
			if i+step+1 >= len(norm) {
				break
			}
			next := norm[i+step+1]
			if next == "" || frameRe.MatchString(next) || ruleRe.MatchString(next) ||
				cursorRe.MatchString(next) || numberedRe.MatchString(next) ||
				hintRe.MatchString(next) || strings.ContainsAny(next, " \t") {
				break
			}
			joined += next
		}
	}

	for i, l := range rawLines {
		if strings.IndexByte(l, '/') < 0 {
			continue
		}
		if m := trustTrailingBaseRe.FindStringSubmatch(l); len(m) == 2 && slices.Contains(bases, m[1]) {
			return true
		}
		if norm[i] != l {
			if m := trustTrailingBaseRe.FindStringSubmatch(norm[i]); len(m) == 2 && slices.Contains(bases, m[1]) {
				return true
			}
		}
	}
	return false
}
