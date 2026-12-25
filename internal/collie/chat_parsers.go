package collie

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// noise filters harness-injected text that isn't part of the human conversation.
func noise(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || strings.HasPrefix(s, "<") || strings.HasPrefix(s, "# AGENTS.md") ||
		strings.HasPrefix(s, "Caveat: ")
}

// pastedContentRe matches the <pasted_content> envelope Claude Code writes
// around text delivered through bracketed paste into its PTY — the mechanism
// Collie's herdr uses for worker task briefs and later `collie send`
// follow-ups. The closing tag repeats the id attribute in real transcripts
// (e.g. </pasted_content id="25c2">), so the tag tail is matched loosely.
var pastedContentRe = regexp.MustCompile(`(?s)<pasted_content\b[^>]*>(.*?)</pasted_content\b[^>]*>`)

// unwrapPastedContent strips Claude Code's <pasted_content> wrapper and
// returns the pasted body. Every envelope in s is unwrapped (multiple pastes
// concatenate), while text outside the envelopes is preserved; strings without
// the marker are returned unchanged. Other harness XML such as
// <system-reminder> or <command-name> is never touched, so noise() still
// filters those. An unclosed/malformed envelope is left intact (the safe
// pre-fix behavior: noise() drops it).
func unwrapPastedContent(s string) string {
	if !strings.Contains(s, "<pasted_content") {
		return s
	}
	return strings.TrimSpace(pastedContentRe.ReplaceAllString(s, "$1"))
}

// textOf flattens string-or-blocks content into plain text.
func textOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &blocks)
	var b strings.Builder
	for _, bl := range blocks {
		if bl.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(bl.Text)
		} else if bl.Type == "image" {
			b.WriteString("[image]")
		}
	}
	return b.String()
}

// isClaudeCompactContinuation reports whether text is the auto-compact
// continuation summary Claude Code injects as a synthetic role=user message
// when a conversation runs out of context.
func isClaudeCompactContinuation(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return false
	}
	const prefix = "this session is being continued from a previous conversation that ran out of context"
	return strings.HasPrefix(strings.ToLower(t), prefix)
}

var (
	systemRetryWorkerRe   = regexp.MustCompile(`(?i)^(?:\[collie\]\s+)?retrying after a temporary model interruption\s*[—–-]{1,2}\s*please continue your previous task from where you left off\.?$`)
	systemRetryRouterRe   = regexp.MustCompile(`(?i)^\[collie\]\s+your last turn stopped after a temporary interruption\.\s+carry on with what you were doing;\s+the events you had are still yours to handle\.?$`)
	systemRetryWatchdogRe = regexp.MustCompile(`(?i)^\[collie\]\s+your last turn stopped:\s+(?:nothing on your screen changed for \d+\s+min,\s+so collie interrupted it\.\s+carry on with what you were doing;\s+the events you had are still yours to handle\.(?:\s+a command that hangs is a job for a worker:\s+hand it over\.?)?|(?:interrupted by human after \d+m without progress\.|screen unchanged for \d+m;\s+interrupted\.)\s+resume your pending events\.?)$`)
)

// isSystemRetryPrompt reports whether text is a Hub-injected automatic retry or
// resume prompt (worker model-interruption retry, router temporary-interruption
// retry, or router inactivity watchdog interrupt). Tight full-string anchoring
// avoids false positives on genuine human messages that quote or discuss retries.
func isSystemRetryPrompt(s string) bool {
	norm := strings.Join(strings.Fields(s), " ")
	if norm == "" {
		return false
	}
	return systemRetryWorkerRe.MatchString(norm) ||
		systemRetryRouterRe.MatchString(norm) ||
		systemRetryWatchdogRe.MatchString(norm)
}

func isClaudeBackgroundOrigin(kind string) bool {
	switch kind {
	case "task-notification", "monitor-event":
		return true
	}
	return false
}

func isClaudeBackgroundEnvelope(text string) bool {
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "<system-reminder>"))
	return strings.HasPrefix(text, "<task-notification>") || strings.HasPrefix(text, "<monitor-event>")
}

func (t *transcript) startClaudeBackgroundTurn(tsMs int64) {
	t.finishRunningThoughts(tsMs)
	t.lastID = ""
	t.backgroundTurn = true
}

func (t *transcript) claudeLine(line []byte) bool {
	var e struct {
		Type              string `json:"type"`
		Timestamp         string `json:"timestamp"`
		IsMeta            bool   `json:"isMeta"`
		IsCompactSummary  bool   `json:"isCompactSummary"`
		IsAPIErrorMessage bool   `json:"isApiErrorMessage"`
		Sidechain         bool   `json:"isSidechain"`
		Message           struct {
			ID      string          `json:"id"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Origin *struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
			Body string `json:"body"`
		} `json:"origin"`
		Attachment *struct {
			Type        string          `json:"type"`
			Prompt      json.RawMessage `json:"prompt"`
			CommandMode string          `json:"commandMode"`
			Origin      *struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"origin"`
		} `json:"attachment"`
	}
	if err := json.Unmarshal(line, &e); err != nil {
		t.parseErr = true
		return false
	}
	if e.Sidechain {
		return false
	}
	tsMs := parseTimestampMs(e.Timestamp)
	// What the human typed while the agent was busy is logged as a queued
	// command once the agent takes it, not as a user line.
	if a := e.Attachment; e.Type == "attachment" && a != nil && a.Type == "queued_command" {
		kind := ""
		if a.Origin != nil {
			kind = a.Origin.Kind
		}
		text := promptText(a.Prompt)
		if isClaudeBackgroundOrigin(kind) || isClaudeBackgroundOrigin(a.CommandMode) ||
			(kind == "" && isClaudeBackgroundEnvelope(text)) {
			t.startClaudeBackgroundTurn(tsMs)
			return false
		}
		// Bracketed-paste delivery (Collie briefs and collie send follow-ups)
		// is logged wrapped in <pasted_content>; unwrap before collieBody/noise
		// or noise() drops the whole message as an XML tag.
		text = unwrapPastedContent(text)
		if body, ok := collieBody(text); ok {
			text, kind = body, "human"
		}
		if kind != "human" || strings.TrimSpace(text) == "" || noise(text) {
			return false
		}
		t.finishRunningThoughts(tsMs)
		t.add(&Message{Kind: "user", Text: strings.TrimSpace(text), StartedAt: tsMs})
		t.lastID = ""
		return true
	}
	if e.Type == "user" && ((e.Origin != nil && isClaudeBackgroundOrigin(e.Origin.Kind)) ||
		(e.IsMeta && isClaudeBackgroundEnvelope(textOf(e.Message.Content)))) {
		t.startClaudeBackgroundTurn(tsMs)
		return false
	}
	if len(e.Message.Content) == 0 {
		if e.Type == "assistant" {
			t.noteRawAssistant(tsMs)
		}
		return false
	}
	if e.IsMeta && !e.IsCompactSummary {
		// A message Collie delivered through the peer inbox is logged as meta; it is the human's.
		if e.Type != "user" || e.Origin == nil || e.Origin.Kind != "peer" || e.Origin.Name != "Collie" {
			return false
		}
		body := stripPeerHead(e.Origin.Body)
		if body == "" {
			return false
		}
		t.finishRunningThoughts(tsMs)
		t.add(&Message{Kind: "user", Text: body, StartedAt: tsMs})
		t.lastID = ""
		return true
	}
	switch e.Type {
	case "user":
		var s string
		if json.Unmarshal(e.Message.Content, &s) == nil {
			s = unwrapPastedContent(s)
			isCompact := e.IsCompactSummary || isClaudeCompactContinuation(s)
			if !isCompact {
				if body, ok := collieBody(s); ok {
					s = body // a message Collie delivered through the peer inbox
				}
				if noise(s) {
					return false
				}
			} else if strings.TrimSpace(s) == "" {
				return false
			}
			t.finishRunningThoughts(tsMs)
			kind := "user"
			if isCompact {
				kind = "compaction"
				s = strings.TrimSpace(s)
			}
			t.add(&Message{Kind: kind, Text: s, StartedAt: tsMs})
			t.lastID = ""
			return true
		}
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
			Source    imageSource     `json:"source"`
		}
		if json.Unmarshal(e.Message.Content, &blocks) != nil {
			t.parseErr = true
			return false
		}
		changed := false
		var text []string
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				if m := t.tools[b.ToolUseID]; m != nil {
					attachToolOutput(m, textOf(b.Content), b.IsError)
					if tsMs > 0 && m.StartedAt > 0 && tsMs >= m.StartedAt {
						m.DurationMs = tsMs - m.StartedAt
					}
					changed = true
				}
			case "text":
				bt := unwrapPastedContent(b.Text)
				if !noise(bt) {
					text = append(text, bt)
				}
			case "image":
				text = append(text, imageToken(b.Source))
			}
		}
		if len(text) > 0 {
			joined := strings.Join(text, "\n")
			isCompact := e.IsCompactSummary || isClaudeCompactContinuation(joined)
			t.finishRunningThoughts(tsMs)
			kind := "user"
			if isCompact {
				kind = "compaction"
				joined = strings.TrimSpace(joined)
			}
			t.add(&Message{Kind: kind, Text: joined, StartedAt: tsMs})
			t.lastID = ""
			changed = true
		}
		return changed
	case "assistant":
		t.noteRawAssistant(tsMs)
		var blocks []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		}
		if raw := bytes.TrimSpace(e.Message.Content); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
			if json.Unmarshal(raw, &blocks) != nil {
				var s string
				if json.Unmarshal(raw, &s) != nil {
					t.parseErr = true
					return false
				}
			}
		}
		changed := false
		for bi, b := range blocks {
			switch b.Type {
			case "thinking":
				th := strings.TrimSpace(orStr(b.Thinking, b.Text))
				if th == "" {
					continue
				}
				if n := len(t.msgs); n > 0 && e.Message.ID != "" && t.lastID == e.Message.ID && t.msgs[n-1].Kind == "thought" {
					prev := t.msgs[n-1]
					if !prev.Truncated {
						prev.Text, prev.Truncated = clipThought(prev.Text+"\n\n"+th, maxThought)
						prev.Summary = thoughtSummary(prev.Text)
					}
					if tsMs > 0 && prev.StartedAt > 0 && tsMs > prev.StartedAt {
						prev.DurationMs = tsMs - prev.StartedAt
					}
				} else {
					sid := ""
					if e.Message.ID != "" {
						sid = fmt.Sprintf("thought:%s:%d", e.Message.ID, bi)
					}
					body, truncated := clipThought(th, maxThought)
					t.add(&Message{
						Kind:      "thought",
						Text:      body,
						Summary:   thoughtSummary(body),
						StepID:    sid,
						Status:    "done",
						StartedAt: tsMs,
						Truncated: truncated,
					})
				}
				changed = true
			case "text":
				if strings.TrimSpace(b.Text) == "" {
					continue
				}
				if e.IsAPIErrorMessage {
					t.interruptTailThoughts(tsMs)
				} else {
					t.finishRunningThoughts(tsMs)
				}
				// Claude Code streams one API message as several entries; merge them.
				if n := len(t.msgs); n > 0 && t.lastID == e.Message.ID && t.msgs[n-1].Kind == "assistant" && t.msgs[n-1].Error == e.IsAPIErrorMessage {
					t.msgs[n-1].Text += "\n\n" + b.Text
				} else {
					t.add(&Message{Kind: "assistant", Text: b.Text, Error: e.IsAPIErrorMessage, StartedAt: tsMs})
				}
				changed = true
			case "tool_use":
				t.finishRunningThoughts(tsMs)
				if m := askOf(b.Name, b.Input); m != nil {
					if m.Name == "AskUserQuestion" {
						t.tools[b.ID] = m // its result is the answer
					}
					m.StartedAt = tsMs
					t.add(m)
					changed = true
					continue
				}
				t.markTurnAssistantsInterim()
				m := buildToolMessage(b.Name, b.Input)
				if b.ID != "" {
					m.StepID = "tool:" + b.ID
				}
				m.Status = "running"
				m.StartedAt = tsMs
				t.tools[b.ID] = m
				t.add(m)
				changed = true
			}
		}
		t.lastID = e.Message.ID
		return changed
	}
	return false
}

func isCodexAsyncAskName(name string) bool {
	return name == "request_user_input_async" || name == "message_user:request_user_input_async"
}

func isAsyncAskAcceptedAck(out string) bool {
	var ack struct {
		Accepted bool            `json:"accepted"`
		Answers  json.RawMessage `json:"answers"`
		Answer   json.RawMessage `json:"answer"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(out)), &ack) != nil {
		return false
	}
	return ack.Accepted && len(ack.Answers) == 0 && len(ack.Answer) == 0
}

func (t *transcript) codexLine(line []byte) bool {
	var e struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Message string          `json:"message"`
			Content json.RawMessage `json:"content"`
			Summary []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"summary"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Input     json.RawMessage `json:"input"`
			Action    json.RawMessage `json:"action"`
			CallID    string          `json:"call_id"`
			Output    json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &e); err != nil {
		t.parseErr = true
		return false
	}
	tsMs := parseTimestampMs(e.Timestamp)
	p := e.Payload
	if e.Type == "event_msg" {
		if p.Type == "user_message" {
			if !t.strict {
				return false
			}
			msg := strings.TrimSpace(p.Message)
			if msg == "" || noise(msg) {
				return false
			}
			t.finishRunningThoughts(tsMs)
			t.add(&Message{Kind: "user", Text: p.Message, StartedAt: tsMs})
			return true
		}
		if p.Type != "error" {
			return false
		}
		msg := strings.TrimSpace(p.Message)
		if msg == "" {
			return false
		}
		low := strings.ToLower(msg)
		if strings.HasPrefix(low, "reconnecting") || strings.HasPrefix(low, "retrying") {
			return false
		}
		if extracted, ok := extractCodexJSONError(msg); ok {
			t.finishRunningThoughts(tsMs)
			t.add(&Message{Kind: "assistant", Text: "⚠ " + extracted, StartedAt: tsMs})
			return true
		}
		if workerQuotaRe.MatchString(msg) {
			t.finishRunningThoughts(tsMs)
			t.add(&Message{Kind: "assistant", Text: "⚠ " + msg, StartedAt: tsMs})
			return true
		}
		return false
	}
	if e.Type != "response_item" {
		return false
	}
	switch p.Type {
	case "reasoning":
		t.noteRawAssistant(tsMs)
		var parts []string
		for _, s := range p.Summary {
			if txt := strings.TrimSpace(s.Text); txt != "" {
				parts = append(parts, txt)
			}
		}
		if len(parts) == 0 && len(p.Content) > 0 {
			if txt := strings.TrimSpace(textOf(p.Content)); txt != "" {
				parts = append(parts, txt)
			}
		}
		if len(parts) == 0 {
			return false
		}
		body, truncated := clipThought(strings.Join(parts, "\n\n"), maxThought)
		t.add(&Message{
			Kind:      "thought",
			Text:      body,
			Summary:   thoughtSummary(body),
			Status:    "done",
			StartedAt: tsMs,
			Truncated: truncated,
		})
		return true
	case "message":
		if p.Role != "user" && p.Role != "assistant" {
			return false
		}
		if p.Role == "assistant" {
			t.noteRawAssistant(tsMs)
		}
		var parts []string
		if raw := bytes.TrimSpace(p.Content); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
			var blocks []struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(raw, &blocks) == nil {
				for _, b := range blocks {
					if p.Role == "assistant" || !noise(b.Text) {
						if strings.TrimSpace(b.Text) != "" {
							parts = append(parts, b.Text)
						}
					}
				}
			} else {
				var s string
				if json.Unmarshal(raw, &s) != nil {
					t.parseErr = true
					return false
				}
				if p.Role == "assistant" || !noise(s) {
					if strings.TrimSpace(s) != "" {
						parts = append(parts, s)
					}
				}
			}
		}
		if len(parts) == 0 {
			return false
		}
		body := strings.Join(parts, "\n\n")
		// Strict parsing also consumes the paired event_msg.user_message
		// record emitted immediately before this response_item for the same
		// turn. Skip the duplicate so userCount and the transcript do not count
		// one user turn twice.
		if t.strict && len(t.msgs) > 0 {
			prev := t.msgs[len(t.msgs)-1]
			if prev.Kind == "user" && strings.TrimSpace(prev.Text) == strings.TrimSpace(body) {
				return true
			}
		}
		t.finishRunningThoughts(tsMs)
		t.add(&Message{Kind: p.Role, Text: body, StartedAt: tsMs})
		return true
	case "function_call", "custom_tool_call", "local_shell_call":
		t.noteRawAssistant(tsMs)
		args := p.Arguments
		if len(args) == 0 {
			args = p.Input
		}
		if len(args) == 0 {
			args = p.Action
		}
		toolName := p.Name
		if toolName == "" {
			if p.Type == "local_shell_call" {
				toolName = "local_shell_call"
			} else {
				toolName = "shell"
			}
		}
		t.finishRunningThoughts(tsMs)
		if p.Type == "function_call" {
			if m := askOf(toolName, args); m != nil {
				if p.CallID != "" {
					t.tools[p.CallID] = m
				}
				m.StartedAt = tsMs
				t.add(m)
				return true
			}
		}
		t.markTurnAssistantsInterim()
		m := buildToolMessage(toolName, args)
		if p.CallID != "" {
			m.StepID = "tool:" + p.CallID
		}
		m.Status = "running"
		m.StartedAt = tsMs
		t.tools[p.CallID] = m
		t.add(m)
		return true
	case "function_call_output", "custom_tool_call_output":
		if m := t.tools[p.CallID]; m != nil {
			out := textOf(p.Output)
			if m.Kind == "ask" && isCodexAsyncAskName(m.Name) && isAsyncAskAcceptedAck(out) {
				return false
			}
			isErr := strings.Contains(out, "Process exited with code ") && !strings.Contains(out, "Process exited with code 0")
			attachToolOutput(m, out, isErr)
			if tsMs > 0 && m.StartedAt > 0 && tsMs >= m.StartedAt {
				m.DurationMs = tsMs - m.StartedAt
			}
			return true
		}
	}
	return false
}

var agyRequestRe = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)

// agyLine parses Antigravity CLI's brain/<id>/.system_generated/logs/transcript.jsonl.
func (t *transcript) agyLine(line []byte) bool {
	var e struct {
		Type      string `json:"type"`
		Source    string `json:"source"`
		Status    string `json:"status"`
		CreatedAt string `json:"created_at"`
		Content   string `json:"content"`
		Error     string `json:"error"`
		Thinking  string `json:"thinking"`
		Thought   string `json:"thought"`
		ToolCalls []struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"tool_calls"`
	}
	if err := json.Unmarshal(line, &e); err != nil {
		t.parseErr = true
		return false
	}
	tsMs := parseTimestampMs(e.CreatedAt)
	switch e.Type {
	case "USER_INPUT":
		text := e.Content
		if m := agyRequestRe.FindStringSubmatch(text); m != nil {
			text = m[1]
		} else if noise(text) {
			return false
		}
		if strings.TrimSpace(text) == "" {
			return false
		}
		t.finishRunningThoughts(tsMs)
		t.add(&Message{Kind: "user", Text: text, StartedAt: tsMs})
		return true
	case "PLANNER_RESPONSE":
		t.noteRawAssistant(tsMs)
		changed := false
		th := strings.TrimSpace(orStr(e.Thinking, e.Thought))
		if th != "" {
			body, truncated := clipThought(th, maxThought)
			t.add(&Message{
				Kind:      "thought",
				Text:      body,
				Summary:   thoughtSummary(body),
				Status:    "done",
				StartedAt: tsMs,
				Truncated: truncated,
			})
			changed = true
		}
		if strings.TrimSpace(e.Content) != "" {
			phase := ""
			if len(e.ToolCalls) > 0 {
				phase = "interim"
			}
			msg := &Message{Kind: "assistant", Text: e.Content, Phase: phase, StartedAt: tsMs}
			if strings.EqualFold(strings.TrimSpace(e.Status), "CANCELED") {
				msg.Status = "canceled"
			}
			t.add(msg)
			changed = true
		}
		if len(e.ToolCalls) > 0 {
			t.markTurnAssistantsInterim()
		}
		for i, c := range e.ToolCalls {
			m := buildToolMessage(c.Name, c.Args)
			m.StepID = fmt.Sprintf("tool:%d:%d", t.lineAt, i)
			m.Status = "running"
			m.StartedAt = tsMs
			t.add(m)
			t.pending = append(t.pending, m)
			changed = true
		}
		return changed
	case "GENERIC":
		if len(t.pending) == 0 {
			return false
		}
		m := t.pending[0]
		t.pending = t.pending[1:]
		startMs, endMs := agyTimingFromContent(e.Content)
		if startMs > 0 {
			// Backfill duration on a preceding thought in the same turn when it
			// started at PLANNER_RESPONSE.created_at and has no duration yet.
			for i := len(t.msgs) - 1; i >= 0; i-- {
				prev := t.msgs[i]
				if prev.TurnID != m.TurnID || prev.Kind == "user" || prev.Kind == "compaction" || prev.Kind == "retry" {
					break
				}
				if prev.Kind == "thought" && prev.StartedAt > 0 && prev.DurationMs == 0 && startMs > prev.StartedAt {
					if d := startMs - prev.StartedAt; d < 10*60*1000 {
						prev.DurationMs = d
					}
					break
				}
			}
			m.StartedAt = startMs
		}
		if endMs > 0 && m.StartedAt > 0 && endMs >= m.StartedAt {
			m.DurationMs = endMs - m.StartedAt
		} else if tsMs > 0 && m.StartedAt > 0 && tsMs >= m.StartedAt {
			m.DurationMs = tsMs - m.StartedAt
		}
		isErr := strings.Contains(e.Content, "exited with code") && !strings.Contains(e.Content, "exited with code 0")
		attachToolOutput(m, agyOutput(e.Content), isErr)
		return true
	case "ERROR_MESSAGE":
		msg := orStr(strings.TrimSpace(e.Content), strings.TrimSpace(e.Error))
		if msg == "" {
			return false
		}
		t.finishRunningThoughts(tsMs)
		t.add(&Message{Kind: "assistant", Text: "⚠ " + msg, Error: true, StartedAt: tsMs})
		return true
	}
	return false
}

func agyToolSummary(raw json.RawMessage) string {
	return buildToolMessage("", raw).Input
}

// agyTimingFromContent extracts Created At / Completed At timestamps from
// Antigravity's tool result header before agyOutput strips them for display.
func agyTimingFromContent(s string) (startMs, endMs int64) {
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "Created At:") {
			if ms := parseTimestampMs(strings.TrimPrefix(l, "Created At:")); ms > 0 {
				startMs = ms
			}
		} else if strings.HasPrefix(l, "Completed At:") {
			if ms := parseTimestampMs(strings.TrimPrefix(l, "Completed At:")); ms > 0 {
				endMs = ms
			}
		} else if startMs > 0 && endMs > 0 {
			break
		}
	}
	return startMs, endMs
}

// agyOutput drops agy's timing preamble from a tool result.
func agyOutput(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := lines[:0]
	for _, l := range lines {
		if strings.HasPrefix(l, "Created At:") || strings.HasPrefix(l, "Completed At:") {
			continue
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// acpLine parses one incremental event line persisted by `collie _bridge <kind>`.
func (t *transcript) acpLine(line []byte) bool {
	var e acpLogEntry
	if err := json.Unmarshal(line, &e); err != nil {
		t.parseErr = true
		return false
	}
	switch e.Type {
	case "user":
		if e.Text == "" {
			return false
		}
		if e.ID != "" && len(t.msgs) > 0 && t.lastID == "u:"+e.ID && (t.msgs[len(t.msgs)-1].Kind == "user" || t.msgs[len(t.msgs)-1].Kind == "retry") {
			prev := t.msgs[len(t.msgs)-1]
			prev.Text += e.Text
			if isSystemRetryPrompt(prev.Text) {
				if prev.Kind == "user" && t.userCount > 0 {
					t.userCount--
				}
				prev.Kind = "retry"
				prev.Text = strings.TrimSpace(prev.Text)
			} else if prev.Kind == "retry" {
				prev.Kind = "user"
				t.userCount++
			}
			return true
		}
		if strings.TrimSpace(e.Text) == "" {
			return false
		}
		t.finishRunningThoughts(e.TS)
		t.add(&Message{Kind: "user", Text: e.Text, StartedAt: e.TS})
		if e.ID != "" {
			t.lastID = "u:" + e.ID
		} else {
			t.lastID = ""
		}
		return true
	case "thought_chunk", "thought":
		t.noteRawAssistant(e.TS)
		if e.Text == "" {
			return false
		}
		thKey := "th:" + e.ID
		if len(t.msgs) > 0 && t.lastID == thKey && t.msgs[len(t.msgs)-1].Kind == "thought" {
			prev := t.msgs[len(t.msgs)-1]
			if !prev.Truncated {
				prev.Text, prev.Truncated = clipThoughtRaw(prev.Text+e.Text, maxThought)
				prev.Summary = thoughtSummary(prev.Text)
			}
			if e.TS > 0 && prev.StartedAt > 0 && e.TS >= prev.StartedAt {
				prev.DurationMs = e.TS - prev.StartedAt
			}
			if e.Type == "thought" {
				prev.Status = "done"
			}
			return true
		}
		if strings.TrimSpace(e.Text) == "" {
			return false
		}
		status := "running"
		if e.Type == "thought" {
			status = "done"
		}
		sid := fmt.Sprintf("thought:%d", t.lineAt)
		if e.ID != "" {
			sid = fmt.Sprintf("thought:%s:%d", e.ID, t.lineAt)
		}
		body, truncated := clipThoughtRaw(strings.TrimLeft(e.Text, "\r\n"), maxThought)
		t.add(&Message{
			Kind:      "thought",
			Text:      body,
			Summary:   thoughtSummary(body),
			StepID:    sid,
			Status:    status,
			StartedAt: e.TS,
			Truncated: truncated,
		})
		t.lastID = thKey
		return true
	case "assistant_chunk", "assistant":
		t.noteRawAssistant(e.TS)
		if e.Text == "" {
			return false
		}
		t.finishRunningThoughts(e.TS)
		if e.ID != "" && len(t.msgs) > 0 && t.lastID == e.ID && t.msgs[len(t.msgs)-1].Kind == "assistant" {
			t.msgs[len(t.msgs)-1].Text += e.Text
			return true
		}
		t.add(&Message{Kind: "assistant", Text: e.Text, StartedAt: e.TS})
		t.lastID = e.ID
		return true
	case "tool":
		t.noteRawAssistant(e.TS)
		t.finishRunningThoughts(e.TS)
		t.markTurnAssistantsInterim()
		var m *Message
		if e.ID != "" {
			m = t.tools[e.ID]
		}
		if m == nil {
			m = &Message{
				Kind:      "tool",
				Status:    "running",
				StartedAt: e.TS,
			}
			if e.ID != "" {
				m.StepID = "tool:" + e.ID
				t.tools[e.ID] = m
			}
			t.add(m)
			t.lastID = ""
		}
		title := strings.TrimSpace(e.Title)
		if title != "" && (m.Name == "" || title != doubaoPlaceholderTool) {
			m.Name = title
		}
		if m.Name == "" {
			m.Name = orStr(strings.TrimSpace(e.Kind), "Tool")
		}
		if cat := orStr(acpKindCategory(e.Kind), toolCategory(m.Name, m.Subagent)); cat != "" {
			m.Category = cat
		}
		if strings.TrimSpace(e.Input) != "" || len(e.Locations) > 0 {
			if trimmed := strings.TrimSpace(e.Input); trimmed != "" {
				m.rawCmd = trimmed
			}
			sum, det := acpToolSummary(m.Name, m.Category, e.Input, e.Locations)
			if sum != "" {
				m.Input = sum
				m.Summary = sum
			} else if isCodeModeBoilerplate(e.Input) && m.Summary == "" {
				m.Input = ""
				m.Summary = ""
			}
			if det != "" && m.Detail == "" {
				m.Detail = det
			}
		} else if m.Summary == "" {
			if sem := semanticACPTitleTarget(m.Name, m.Category); sem != "" {
				m.Summary = clip(sem, maxInput)
				if m.Input == "" {
					m.Input = m.Summary
				}
			}
		} else if isCodeModeBoilerplate(m.Summary) {
			if sem := semanticACPTitleTarget(m.Name, m.Category); sem != "" {
				m.Input = clip(sem, maxInput)
				m.Summary = m.Input
			}
		}
		if out := strings.TrimSpace(e.Output); out != "" {
			m.Output = clip(out, maxOutput)
		}
		if d := strings.TrimSpace(e.Diff); d != "" {
			m.Diff = clip(d, maxDiff)
			m.DiffStat = diffStatFromUnified(m.Diff)
		}
		stLow := strings.ToLower(strings.TrimSpace(e.Status))
		if e.Error || stLow == "failed" || stLow == "error" {
			m.Error = true
			m.Status = "error"
		} else if stLow == "completed" || stLow == "done" {
			m.Status = "done"
		} else if stLow == "in_progress" || stLow == "pending" || stLow == "running" {
			if m.Status == "" {
				m.Status = "running"
			}
		} else if m.Output != "" {
			m.Status = "done"
		}
		if e.TS > 0 {
			if m.StartedAt == 0 {
				m.StartedAt = e.TS
			} else if e.TS >= m.StartedAt {
				m.DurationMs = e.TS - m.StartedAt
			}
		}
		if isPlanMessage(m) {
			t.lastPlan = m
		}
		return true
	case "error":
		if strings.TrimSpace(e.Text) == "" {
			return false
		}
		t.finishRunningThoughts(e.TS)
		t.add(&Message{Kind: "assistant", Text: "⚠ " + strings.TrimSpace(e.Text), StartedAt: e.TS})
		t.lastID = ""
		return true
	}
	return false
}

// cursorTranscriptLine parses Cursor's native JSONL transcripts under
// ~/.cursor/projects/<slug>/agent-transcripts/<id>/<id>.jsonl.
func (t *transcript) cursorTranscriptLine(line []byte) bool {
	var e struct {
		Role    string `json:"role"`
		Type    string `json:"type"`
		Status  string `json:"status"`
		Error   string `json:"error"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(line, &e); err != nil {
		t.parseErr = true
		return false
	}
	if e.Type == "turn_ended" {
		if strings.EqualFold(e.Status, "error") && strings.TrimSpace(e.Error) != "" {
			t.finishRunningThoughts(0)
			t.add(&Message{Kind: "assistant", Text: "⚠ " + strings.TrimSpace(e.Error), Error: true})
			return true
		}
		return false
	}
	switch e.Role {
	case "user":
		txt := cleanCursorUserText(cursorBlobContentText(e.Message.Content))
		if txt == "" || noise(txt) {
			return false
		}
		t.finishRunningThoughts(0)
		t.add(&Message{Kind: "user", Text: txt})
		t.lastID = ""
		return true
	case "assistant":
		t.noteRawAssistant(0)
		var s string
		if json.Unmarshal(e.Message.Content, &s) == nil {
			if strings.TrimSpace(s) == "" {
				return false
			}
			t.finishRunningThoughts(0)
			t.add(&Message{Kind: "assistant", Text: s})
			return true
		}
		var blocks []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(e.Message.Content, &blocks) != nil {
			t.parseErr = true
			return false
		}
		changed := false
		for i, b := range blocks {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) == "" {
					continue
				}
				t.finishRunningThoughts(0)
				t.add(&Message{Kind: "assistant", Text: b.Text})
				changed = true
			case "tool_use":
				t.finishRunningThoughts(0)
				t.markTurnAssistantsInterim()
				m := buildToolMessage(b.Name, b.Input)
				m.StepID = fmt.Sprintf("tool:%d:%d", t.lineAt, i)
				// Cursor's agent-transcripts JSONL records tool invocations
				// without separate tool_result entries, so mark them done.
				m.Status = "done"
				t.add(m)
				changed = true
			}
		}
		return changed
	}
	return false
}
