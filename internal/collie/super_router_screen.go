package collie

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	legacyRouterAgySettingsFile    = ".agy-router-settings.json"
	legacyRouterClaudeGuardRelPath = ".claude/router-guard.json"
)

func dedupCleanPaths(paths ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		p = filepath.Clean(p)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
		if res, err := filepath.EvalSymlinks(p); err == nil {
			res = filepath.Clean(res)
			if res != "" && !seen[res] {
				seen[res] = true
				out = append(out, res)
			}
		}
	}
	return out
}

// cleanupLegacyRouterGuardFiles removes obsolete engine-layer router hard-lock
// files written by earlier builds so upgraded installations never stay pinned
// to stale path/tool restrictions.
func cleanupLegacyRouterGuardFiles(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	for _, rel := range []string{legacyRouterAgySettingsFile, legacyRouterClaudeGuardRelPath} {
		if err := os.Remove(filepath.Join(dir, rel)); err != nil && !os.IsNotExist(err) {
			log.Printf("remove legacy router guard file %s: %v", rel, err)
		}
	}
}

// routerErrChromePrefix matches optional leading terminal chrome (whitespace,
// bullets, prompt glyphs, box-drawing characters, and bracket wrappers) without
// crossing ASCII letters or Unicode/CJK characters — unlike RE2's ASCII-only \W
// which skips across Chinese prose.
const routerErrChromePrefix = `[\s●⏺✦•○❯›>│┃|├└╰⎿╭╮┌┐┘─━═·*✗✘✕✖\-—–\[\(]*`

// modelConfigErrPattern matches deterministic model-selection and executor-init
// configuration failures that cannot self-heal via retries.
const modelConfigErrPattern = `(?:plan\s+)?model\s+not\s+specified\b|you\s+must\s+specify\s+a\s+valid\s+model\b|invalid\s+model\s+selection\b|failed\s+to\s+construct\s+executor[^\n]{0,80}(?:(?:invalid|unknown|unsupported|missing|unspecified|cannot\s+resolve|not\s+(?:found|specified|configured))\b[^\n]{0,30}\bmodel\b|\bmodel\b[^\n]{0,30}(?:not\s+(?:found|specified|supported|available|configured)|invalid|unknown|unsupported)\b|\bmodel\s+(?:is\s+)?required\b)`

// modelNotFoundErrPattern matches catalog-lookup failures with strict word
// boundaries so unrelated phrases like "unknown modeless option" never match.
const modelNotFoundErrPattern = `\b(?:unknown\s+model|model\s+not\s+found)\b`

// modelNotFoundLinePattern restricts unprefixed lines to unambiguous lookup
// errors so ordinary prose like "Unknown model behavior is documented below."
// never matches.
const modelNotFoundLinePattern = `\b(?:unknown\s+model(?:\s+key\b|\s*[:=])|model\s+not\s+found\b)`

// routerModelNotFoundLineRe matches bare or lightly prefixed CLI error lines
// (including extra whitespace after Error) without matching arbitrary prose.
var routerModelNotFoundLineRe = regexp.MustCompile(`(?i)^(?:(?:error|agent\s+executor\s+error|executor\s+error)\s*[:：]?\s+` + modelNotFoundErrPattern + `|failed\s+to\s+construct\s+executor\s*[:：]?\s+[^\n]{0,80}` + modelNotFoundErrPattern + `|` + modelNotFoundLinePattern + `)`)

// agentHardNonQuotaErrPattern matches explicit CLI/API/auth/region/gRPC/HTTP
// crash markers that are unambiguous errors regardless of surrounding quota
// discussion phrasing.
const agentHardNonQuotaErrPattern = `\bapi error:\s*\d{3}\b|^` + routerErrChromePrefix + `(?:⚠|■)?\s*api error\s*[:：]|(?:please\s+)?(?:run|type|use)\s+/login\b|login\s+(?:reached\s+its\s+time\s+limit|timed?\s*out|expired)\b|invalid api key|not\s+signed\s+in|not\s+logged\s+in|not\s+authenticated|\bunauthenticated\b|authentication\s+(?:required|failed|timed?\s*out)|please\s+(?:sign|log)\s*in|select\s+login\s+method|launch\s+the\s+cli\s+without\s+arguments\s+to\s+sign\s+in|failed_precondition|user\s+location\s+is\s+not\s+supported(?:\s+for\s+the\s+api\s+use)?|location\s+is\s+not\s+supported|region\s+is\s+not\s+supported|unsupported\s+region|not\s+available\s+in\s+your\s+(?:country|region)|country,\s*region,\s*or\s*territory\s+not\s+supported|\bresource_exhausted\b|\b402\s+payment\s+required\b|\b429\s+too\s+many\s+requests\b|overloaded|unauthori[sz]ed|unexpected status \d{3}|rpc error\s+-32000\b|has no llm config\b|no provider is configured\b|` + modelConfigErrPattern + `|未登录|登录(?:超时|已?过期|已?失效|态已?(?:失效|过期)|状态已?(?:失效|过期))|请重新登录|当前(?:网络出口落在了该引擎不支持的)?地区不支持|所在地区不支持`

// agentQuotaErrPattern matches explicit quota, credit, and rate-limit
// exhaustion banners while avoiding bare status nouns ("weekly limit",
// "usage limit", "credit balance") without exhaustion predicates.
const agentQuotaErrPattern = `quota\s+(?:reached|exceeded|exhausted)|quota\s+limit\s+(?:reached|exceeded|exhausted|hit)|exceeded\s+your(?:\s+[\w-]+){0,3}\s+quota|\binsufficient[_\s-]+quota\b|(?:usage|spending|billing|daily|weekly|monthly|5[\s-]*hour)\s+limit\s+(?:reached|exceeded|exhausted|hit)|limit\s+reached|(?:hit|reached)\s+your(?:\s+[\w-]+){0,3}\s+limit|rate.?limit(?:ed|\s*(?:reached|exceeded)|_error)\b|credit\s+balance(?:\s+is)?\s+(?:too\s+low|exhausted|depleted|insufficient|empty|zero|0)\b|insufficient\s+(?:balance|credits?)|out\s+of\s+credits?|` + hardBudgetOr402Pattern + `|额度已?(?:用完|耗尽|满|不足|达到上限)|配额(?:不足|已?用完|已?耗尽|已?满)|余额不足`

// Match non-quota diagnostics at the start of the line after TUI chrome.
var agentHardNonQuotaErrRe = regexp.MustCompile(`(?i)^(?:` + agentHardNonQuotaErrPattern + `)`)

var agentQuotaErrRe = regexp.MustCompile(`(?i)(` + agentQuotaErrPattern + `)`)

// agentErrPrefixRe matches explicit CLI error prefixes at the start of a line
// without matching key=value zero/null fields (such as "error=null" or "error=0").
var agentErrPrefixRe = regexp.MustCompile(`(?i)^` + routerErrChromePrefix + `(⚠|■|error(?:\s*[:：\]\)]|\s*[-—–]\s|\s+\d{3}\b|\s+(?:code|id|status|message|details?)\s*[:：]|\s+(?:occurred|failed|connecting|calling|executing|processing|sending|reading|loading|starting|fetching|generating|streaming|from|during|while|in)\b)|agent\s+executor\s+error\b|executor\s+error\s*[:：]|rpc\s+error\b|grpc\s+error\b)`)

// agentWarnRe matches non-fatal CLI warnings (such as "⚠ Warning" and
// model-fallback notices) so a silent router turn does not mistake a soft
// warning for a fatal API error.
var agentWarnRe = regexp.MustCompile(`(?i)^` + routerErrChromePrefix + `⚠(?:[\s:：\-—–·•|│\[\(【（]*(?:warn(?:ing)?\b|警告)|.*(?:is no longer available\.?\s+using\b|falling back to\b))`)

// agentWarnHardAPIErrRe matches explicit HTTP/API/RPC crash headers that must
// still be caught even when prefixed by "⚠ Warning" (e.g. "⚠ Warning: API Error: 529 overloaded"
// or a "└ unexpected status 429 ..." continuation), while preventing broad prose
// in agentFatalErrRe from overriding non-fatal warnings.
var agentWarnHardAPIErrRe = regexp.MustCompile(`(?i)(?:\bapi error:\s*\d{3}\b|^` + routerErrChromePrefix + `(?:⚠|■)?\s*api error\s*[:：]|unexpected status\s+\d{3}\b|rpc error\s+-32000\b|\bresource_exhausted\b|` + hardBudgetOr402Pattern + `)`)

// routerThinkingLineRe matches CLI thinking/reasoning chrome lines that must
// never be read as fatal agent errors even when discussing quotas or limits.
var routerThinkingLineRe = regexp.MustCompile(`^(?:○\s*Thought\b|[✻✶✳✢·]\s*Thinking\b)`)

// routerQuotaProseVetoRe matches English/Chinese availability, remaining, or
// percentage-status wording on an unprefixed line so normal quota analysis
// prose ("Gemini weekly limit at 67% remaining", "Claude quota reached; Gemini
// remains available") never triggers a fatal router error.
var routerQuotaProseVetoRe = regexp.MustCompile(`(?i)(?:\b(?:remaining|remains?\s+available|available|left|approaching|healthy|plenty)\b|\bat\s+[1-9]\d*(?:\.\d+)?%|\b[1-9]\d*(?:\.\d+)?%\s*(?:remaining|left|available|used|free)\b|(?:仍|还|依然)可用|剩余)`)

// routerAssistantFatalLeadRe matches fatal CLI error banners that appear right
// after an assistant bullet (e.g. "● Gemini quota reached." or "● Please run /login ..."),
// distinguishing them from normal assistant narrative prose ("● Checked status: ...").
var routerAssistantFatalLeadRe = regexp.MustCompile(`(?i)^(?:(?:third[\s-]*party|gemini|claude|gpt|openai|model|account|plan|individual)\s+)?quota\s+(?:reached|exceeded|exhausted)\b`)

// isAgentErrLine reports whether a single terminal line looks like a fatal
// agent/API error rather than normal output, thinking chrome, tool JSON stdout,
// quota-status discussion prose, or a non-fatal CLI warning.
func isAgentErrLine(line string) bool {
	l := strings.TrimSpace(line)
	if l == "" {
		return false
	}
	if routerThinkingLineRe.MatchString(l) {
		return false
	}
	if looksLikeToolJSONLine(stripToolOutputPrefix(l)) {
		return false
	}
	if agentWarnRe.MatchString(l) {
		return agentWarnHardAPIErrRe.MatchString(l)
	}
	body := trimWorkerErrorLine(l)
	if agentHardNonQuotaErrRe.MatchString(body) || cliAuthUnindentedErrCodeRe.MatchString(body) ||
		agentErrPrefixRe.MatchString(l) || matchCLIAuthBannerLine(l) != "" ||
		routerModelNotFoundLineRe.MatchString(body) || isContentBlockErrorBanner(body) {
		return true
	}
	if !agentQuotaErrRe.MatchString(l) {
		return false
	}
	if workerHardQuotaNegEnRe.MatchString(l) ||
		(workerHardQuotaNegZhRe.MatchString(l) && !workerHardQuotaExplicitZhRe.MatchString(l)) ||
		routerQuotaProseVetoRe.MatchString(l) {
		return false
	}
	return true
}

func hasRouterAssistantBullet(trimmed string) bool {
	if trimmed == "" || isToolCallHeaderLine(trimmed) {
		return false
	}
	for _, p := range []string{"●", "⏺", "✦", "•"} {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

func isRouterNormalAssistantLine(trimmed string) bool {
	if !hasRouterAssistantBullet(trimmed) {
		return false
	}
	body := trimWorkerErrorLine(trimmed)
	if body == "" {
		return false
	}
	if agentHardNonQuotaErrRe.MatchString(body) || cliAuthUnindentedErrCodeRe.MatchString(body) ||
		agentErrPrefixRe.MatchString(body) || matchCLIAuthBannerLine(trimmed) != "" ||
		routerModelNotFoundLineRe.MatchString(body) || isContentBlockErrorBanner(body) {
		return false
	}
	if (workerSummaryLeadRe.MatchString(body) || routerAssistantFatalLeadRe.MatchString(body)) &&
		!workerHardQuotaNegEnRe.MatchString(body) &&
		!(workerHardQuotaNegZhRe.MatchString(body) && !workerHardQuotaExplicitZhRe.MatchString(body)) &&
		!routerQuotaProseVetoRe.MatchString(body) {
		return false
	}
	return true
}

func isRouterPromptChromeLine(trimmed string) bool {
	for _, p := range []string{"❯", "›", "─", "✻", "○", "●", "⏺", "✦", "•"} {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return codexFooterStopRe.MatchString(trimmed)
}

func isWarnContinuation(s string) bool {
	for _, p := range []string{"└", "├", "│", "⎿", "╰", "┃"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// routerScreenError scans the router's recent screen output after our last
// prompt (and after the last normal assistant reply block) and returns the
// first fatal agent/API error block, skipping tool output, code/diff lines,
// thinking chrome, and non-fatal CLI warnings with their continuation lines.
func routerScreenError(screen string) string {
	return routerScreenErrorEx(screen, nil)
}

func (sp *Super) routerScreenError(screen string, extraPrompts ...string) string {
	return routerScreenErrorEx(screen, sp.routerDeliveredPrompts(extraPrompts...))
}

func routerScreenErrorEx(screen string, deliveredPrompts []string) string {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	boundary := analyzeCollieInputBoundary(lines, cliAuthDetectOptions{IgnoreSpans: deliveredPrompts, AnchorAfterRouterPrompt: true})
	return routerScreenErrorWithBoundary(lines, boundary)
}

// inspectRouterScreen runs one unified input-boundary and tool-block analysis
// on screen and feeds that shared classification into both CLI auth-wall
// detection and router screen-error detection, avoiding duplicate normalization
// and guaranteeing identical boundaries across both detectors.
func inspectRouterScreen(screen string, deliveredPrompts []string) (cliAuthWall, bool, string) {
	return inspectRouterScreenWithOptions(screen, cliAuthDetectOptions{IgnoreSpans: deliveredPrompts, AnchorAfterRouterPrompt: true})
}

func inspectRouterScreenWithOptions(screen string, opts cliAuthDetectOptions) (cliAuthWall, bool, string) {
	rawLines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	boundary := analyzeCollieInputBoundary(rawLines, opts)
	if wall, ok := detectCLIAuthWallWithBoundary(rawLines, boundary, boundary.scanStart); ok {
		return wall, true, ""
	}
	return cliAuthWall{}, false, routerScreenErrorWithBoundary(rawLines, boundary)
}

func (sp *Super) inspectRouterScreen(ctx context.Context, pane, screen string, extraPrompts ...string) (cliAuthWall, bool, string) {
	return inspectRouterScreenWithOptions(screen, sp.routerScreenOptions(ctx, pane, screen, extraPrompts...))
}

func routerScreenErrorWithBoundary(lines []string, boundary collieInputBoundary) string {
	// Only look at what the agent printed after our prompt, never at the event text itself.
	start := boundary.scanStart
	// Prefer scanning only the tail after the last normal assistant reply block
	// so stale errors from earlier on screen or wrapped prose inside a completed
	// assistant reply cannot trigger false fatal/quota errors.
	lastReply := -1
	for i := start; i < len(lines); i++ {
		if boundary.ignored(i) {
			continue
		}
		trimmed := strings.TrimSpace(lines[i])
		if isRouterNormalAssistantLine(trimmed) {
			lastReply = i
		}
	}
	if lastReply >= start {
		tailStart := lastReply + 1
		for j := lastReply + 1; j < len(lines); j++ {
			raw := lines[j]
			next := strings.TrimSpace(raw)
			if next == "" || boundary.ignored(j) {
				break
			}
			// Only absorb indented wrapped continuation lines belonging to the
			// assistant reply paragraph; stop immediately on chrome, tool output,
			// or explicit CLI/API error lines.
			if raw == strings.TrimLeft(raw, " \t") {
				break
			}
			if isRouterPromptChromeLine(next) || isToolCallHeaderLine(next) || isToolOutputLine(next) ||
				hasExplicitErrorPrefix(next) || strings.HasPrefix(next, "⎿") ||
				agentHardNonQuotaErrRe.MatchString(next) || agentErrPrefixRe.MatchString(next) ||
				routerModelNotFoundLineRe.MatchString(next) {
				break
			}
			tailStart = j + 1
		}
		start = tailStart
	}
	formatErrBlock := func(idx int, first string, inBox bool) string {
		// Messages wrap in the terminal: keep following lines of the same block.
		msg := first
		for j := idx + 1; j < len(lines) && j <= idx+3; j++ {
			rawNext := lines[j]
			next := strings.TrimSpace(rawNext)
			if inBox {
				if rawNext != strings.TrimLeft(rawNext, " \t") {
					break
				}
				inner, ok := unwrapTUIBoxLine(next)
				if !ok {
					break
				}
				next = inner
			}
			if next == "" || boundary.ignored(j) || isRouterPromptChromeLine(next) ||
				hasExplicitErrorPrefix(next) || strings.HasPrefix(next, "Error ID") {
				break
			}
			msg += " " + next
		}
		if r := []rune(msg); len(r) > 240 {
			msg = string(r[:240]) + "…"
		}
		return msg
	}
	for i := start; i < len(lines); i++ {
		if boundary.relayLines[i] {
			continue
		}
		raw := lines[i]
		isIndented := raw != strings.TrimLeft(raw, " \t")
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if boundary.toolLines[i] {
			// Claude Code prints tool-call safety classifier refusals under a
			// tool block as "⎿  Not run: ... stopped by a safety classifier.".
			// Surface those while continuing to ignore ordinary tool stdout.
			if strings.HasPrefix(l, "⎿") && isClaudeSafetyClassifierToolResult(stripToolOutputPrefix(l)) {
				return formatErrBlock(i, l, false)
			}
			continue
		}
		inBox := false
		if !isIndented {
			if inner, ok := unwrapTUIBoxLine(l); ok {
				if inner == "" {
					continue
				}
				if hasExplicitErrorPrefix(inner) || isCLIAuthVerifyHeaderLine(inner) || isAgentErrLine(inner) {
					l = inner
					inBox = true
				}
			}
		}
		if isCollieRelayOrMetaLine(l) || isToolCallHeaderLine(l) || isDetectorSourceOrGrepLine(l) ||
			isToolOutputLine(l) || isCodeOrDiffLine(l) || routerThinkingLineRe.MatchString(l) {
			continue
		}
		if agentWarnRe.MatchString(l) && !agentWarnHardAPIErrRe.MatchString(l) {
			for i+1 < len(lines) {
				next := strings.TrimSpace(lines[i+1])
				if boundary.relayLines[i+1] || !isWarnContinuation(next) {
					break
				}
				if agentWarnHardAPIErrRe.MatchString(next) {
					return formatErrBlock(i+1, next, false)
				}
				i++
			}
			continue
		}
		if !isAgentErrLine(l) {
			continue
		}
		return formatErrBlock(i, l, inBox)
	}
	return ""
}

// routerTranscriptAssistantLooksError reports whether a plain assistant reply
// text in a structured transcript actually starts with a fatal API/auth/quota
// error banner (for CLIs that log crash text without setting Error=true).
func routerTranscriptAssistantLooksError(text string) bool {
	lead := firstLine(strings.TrimSpace(text))
	if lead == "" {
		return false
	}
	return matchCLIAuthBannerLine(lead) != "" || isAgentErrLine(lead)
}

// transcriptMessageRefusalReason extracts a sanitized refusal/content-block
// reason from a single transcript message when it was explicitly marked as a
// safety-classifier refusal or carries an unmistakable refusal/block banner.
func transcriptMessageRefusalReason(m *Message) string {
	if m == nil {
		return ""
	}
	stLow := strings.ToLower(strings.TrimSpace(m.Status))
	if stLow == "refusal" {
		raw := firstNonEmpty(strings.TrimSpace(m.Output), strings.TrimSpace(m.Text))
		if clean := sanitizeContentBlockReason(raw); clean != "" {
			return clean
		}
		if raw != "" {
			return clip(oneLine(raw), 200)
		}
		return "Response stopped by safety classifier (stop_reason: refusal)"
	}
	switch m.Kind {
	case "tool":
		if isSafetyClassifierToolResult(m.Output, m.Error) {
			if clean := sanitizeContentBlockReason(m.Output); clean != "" {
				return clean
			}
			return clip(oneLine(m.Output), 200)
		}
	case "assistant":
		txt := strings.TrimSpace(m.Text)
		if txt == "" {
			return ""
		}
		if (m.Error && isWorkerContentBlockedError(txt)) || isContentBlockErrorBanner(txt) {
			if clean := sanitizeContentBlockReason(txt); clean != "" {
				return clean
			}
			return clip(oneLine(txt), 200)
		}
	}
	return ""
}

// transcriptTurnRefusalError inspects the latest foreground turn after
// lastUserIdx and returns a sanitized refusal reason if the turn ended on a
// safety classifier / content filter refusal without a subsequent clean
// assistant recovery.
func transcriptTurnRefusalError(msgs []*Message, lastUserIdx int) string {
	if lastUserIdx < 0 || len(msgs)-1 <= lastUserIdx {
		return ""
	}
	for i := len(msgs) - 1; i > lastUserIdx; i-- {
		m := msgs[i]
		if m == nil || m.background || m.Kind == "thought" {
			continue
		}
		if reason := transcriptMessageRefusalReason(m); reason != "" {
			return reason
		}
		if m.Kind == "assistant" && !m.Error && m.Phase != "interim" {
			st := strings.ToLower(strings.TrimSpace(m.Status))
			if (st == "" || st == "done") && strings.TrimSpace(m.Text) != "" && !routerTranscriptAssistantLooksError(m.Text) {
				return ""
			}
		}
	}
	return ""
}

func transcriptTailCleanAfterUser(msgs []*Message, lastUserIdx int) bool {
	if lastUserIdx < 0 || len(msgs)-1 <= lastUserIdx {
		return false
	}
	if transcriptTurnRefusalError(msgs, lastUserIdx) != "" {
		return false
	}
	last := msgs[len(msgs)-1]
	if last == nil || last.Kind != "assistant" {
		return false
	}
	if last.Error || last.Phase == "interim" {
		return false
	}
	if st := strings.ToLower(strings.TrimSpace(last.Status)); st != "" && st != "done" {
		return false
	}
	text := strings.TrimSpace(last.Text)
	if text == "" {
		return false
	}
	if routerTranscriptAssistantLooksError(text) {
		return false
	}
	return true
}

// transcriptTurnAPIError inspects the latest foreground turn after lastUserIdx
// and returns the structured error message when the turn ended on an explicit
// m.Error=true assistant error entry without a subsequent clean assistant reply.
func transcriptTurnAPIError(msgs []*Message, lastUserIdx int) string {
	if lastUserIdx < 0 || len(msgs)-1 <= lastUserIdx {
		return ""
	}
	for i := len(msgs) - 1; i > lastUserIdx; i-- {
		m := msgs[i]
		if m == nil || m.background || m.Kind == "thought" {
			continue
		}
		if m.Kind != "assistant" {
			continue
		}
		if m.Error {
			txt := strings.TrimSpace(firstNonEmpty(m.Text, m.Output))
			if strings.TrimSpace(trimWorkerErrorLine(txt)) != "" {
				return clip(oneLine(txt), 240)
			}
			continue
		}
		if m.Phase != "interim" {
			st := strings.ToLower(strings.TrimSpace(m.Status))
			if (st == "" || st == "done") && strings.TrimSpace(m.Text) != "" && !routerTranscriptAssistantLooksError(m.Text) {
				return ""
			}
		}
	}
	return ""
}

// inspectRouterLocalTranscriptTurn evaluates the router's local structured
// JSONL transcript for the current turn, returning whether the turn ended
// cleanly with a normal non-error assistant reply, any safety-classifier /
// content-filter refusal reason, and any structured m.Error=true API error.
func (sp *Super) inspectRouterLocalTranscriptTurn(kind, sess, pane, routerDir string, preUserCnt int, turnTriggers []string, asked time.Time) (clean bool, refusalErr string, apiErr string) {
	if sp == nil || sp.s == nil || !isHubLocalPane(pane) {
		return false, "", ""
	}
	msgs, userCount, _, ok := sp.loadRouterTranscriptDetailed(sp.s, kind, sess, pane, routerDir)
	if !ok || len(msgs) == 0 {
		return false, "", ""
	}
	lastUserIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil && msgs[i].Kind == "user" {
			lastUserIdx = i
			break
		}
	}
	if lastUserIdx < 0 {
		return false, "", ""
	}
	turnMatched := (preUserCnt > 0 && userCount > preUserCnt) ||
		(len(turnTriggers) > 0 && userMsgMatchesAnyTrigger(msgs[lastUserIdx].Text, turnTriggers)) ||
		(msgs[lastUserIdx].StartedAt > 0 && !asked.IsZero() && msgs[lastUserIdx].StartedAt >= asked.Add(-5*time.Second).UnixMilli())
	if !turnMatched {
		return false, "", ""
	}
	if refusal := transcriptTurnRefusalError(msgs, lastUserIdx); refusal != "" {
		return false, refusal, ""
	}
	if txErr := transcriptTurnAPIError(msgs, lastUserIdx); txErr != "" {
		return false, "", txErr
	}
	return transcriptTailCleanAfterUser(msgs, lastUserIdx), "", ""
}

// routerTurnCleanInLocalTranscript reports whether the router's local
// structured JSONL transcript already proves the current turn finished cleanly
// with a normal non-error assistant reply. When true, routerSettled trusts the
// structured transcript instead of fragile PTY screen scraping; when false
// (missing/remote transcript, turn not recorded, or missing/abnormal tail),
// routerSettled falls back to PTY inspection.
func (sp *Super) routerTurnCleanInLocalTranscript(kind, sess, pane, routerDir string, preUserCnt int, turnTriggers []string, asked time.Time) bool {
	clean, refusalErr, apiErr := sp.inspectRouterLocalTranscriptTurn(kind, sess, pane, routerDir, preUserCnt, turnTriggers, asked)
	return clean && refusalErr == "" && apiErr == ""
}
