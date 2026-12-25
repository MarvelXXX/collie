package collie

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Which models (and thinking efforts) each agent can run here, so the human can
// pick from a list instead of typing launch flags. Each agent is asked in its
// own way: Claude Code's settings (a gateway lists its models and what they
// support), Codex's app-server model/list, `agy models`.

type ModelOpt struct {
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
	Note  string `json:"note,omitempty"`
	// Efforts lists the thinking efforts this model accepts independently.
	// nil (JSON null) inherits ModelInfo.Efforts; an empty non-nil slice
	// (JSON []) explicitly means this model does not accept --effort.
	Efforts           []string `json:"efforts"`
	ContextWindow     int      `json:"context_window,omitempty"`
	AutoCompactWindow int      `json:"auto_compact_window,omitempty"`
}

type ModelInfo struct {
	Kind              string     `json:"kind"`
	Models            []ModelOpt `json:"models"`
	Efforts           []string   `json:"efforts"`
	Default           string     `json:"default,omitempty"` // what the agent uses when nothing is chosen
	DefaultEffort     string     `json:"default_effort,omitempty"`
	ContextWindow     int        `json:"context_window,omitempty"`
	AutoCompactWindow int        `json:"auto_compact_window,omitempty"`
}

var (
	allEfforts = []string{"low", "medium", "high", "xhigh", "max"}
	piEfforts  = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}
	ompEfforts = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max", "auto"}
)

// splitPiModelThinking splits an explicit `:<thinking>` suffix from a Pi/Omp
// model selector (e.g. "openai/gpt-5:high" -> "openai/gpt-5", "high", true),
// leaving non-thinking suffixes such as ":free" or ":latest" untouched.
func splitPiModelThinking(model string) (base, thinking string, ok bool) {
	m := strings.TrimSpace(model)
	idx := strings.LastIndexByte(m, ':')
	if idx <= 0 || idx == len(m)-1 {
		return m, "", false
	}
	suf := strings.ToLower(strings.TrimSpace(m[idx+1:]))
	switch suf {
	case "off", "minimal", "low", "medium", "high", "xhigh", "max", "auto":
		return m[:idx], suf, true
	}
	return m, "", false
}

const (
	defaultDoubaoModel   = "Auto"
	defaultDoubaoModelID = "9"
	defaultDoubaoEffort  = "high"
)

// builtinEngineDefaultEfforts holds Collie's built-in per-engine default
// thinking efforts keyed by canonical engine kind. Engines not listed defer to
// their own CLI/server default unless overridden via Settings.EngineDefaultEfforts.
var builtinEngineDefaultEfforts = map[string]string{
	"doubao": defaultDoubaoEffort,
}

var cursorBakedEffortRe = regexp.MustCompile(`(?i)\[[^\]]*\beffort\s*=`)

// cursorModelHasBakedEffort reports whether a Cursor parameterized model ID
// already embeds an explicit effort=... parameter (e.g.
// "claude-opus-4-8[context=1m,effort=high,fast=false]").
func cursorModelHasBakedEffort(model string) bool {
	return cursorBakedEffortRe.MatchString(strings.TrimSpace(model))
}

func canonicalEngineKind(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return ""
	}
	if c := kinds[k]; c != "" {
		return c
	}
	return k
}

// normalizeAndValidateEngineDefaultEfforts canonicalizes and validates
// per-engine default thinking effort entries. Empty values and "default"
// clear an override rather than storing a redundant entry.
func normalizeAndValidateEngineDefaultEfforts(in map[string]string) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(in))
	for rawK, rawV := range in {
		canon := canonicalEngineKind(rawK)
		if canon == "" || !modelNameRe.MatchString(canon) {
			return nil, fmt.Errorf("invalid engine key %q in engine_default_efforts", rawK)
		}
		v := strings.TrimSpace(rawV)
		if v == "" || strings.EqualFold(v, "default") {
			continue
		}
		if !modelNameRe.MatchString(v) {
			return nil, fmt.Errorf("invalid default effort %q for engine %q", rawV, canon)
		}
		out[canon] = strings.ToLower(v)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// defaultEngineEffort returns the configured or built-in default thinking
// effort for kind/model when no explicit effort was chosen.
func defaultEngineEffort(kind, model string, configured map[string]string) string {
	canon := canonicalEngineKind(kind)
	if canon == "" {
		return ""
	}
	if len(configured) > 0 {
		for _, key := range []string{canon, strings.ToLower(strings.TrimSpace(kind))} {
			if raw := strings.TrimSpace(configured[key]); raw != "" {
				return effectiveEffort(kind, model, raw)
			}
		}
	}
	if canon == "doubao" {
		m := strings.TrimSpace(model)
		if m == "" || strings.EqualFold(m, defaultDoubaoModel) || m == defaultDoubaoModelID {
			return builtinEngineDefaultEfforts["doubao"]
		}
		return ""
	}
	if def := builtinEngineDefaultEfforts[canon]; def != "" {
		return effectiveEffort(kind, model, def)
	}
	return ""
}

// resolveEngineEffort returns explicitEffort when provided (normalized for
// kind/model), otherwise falling back to the engine's configured or built-in
// default effort.
func resolveEngineEffort(kind, model, explicitEffort string, configured map[string]string) string {
	if e := effectiveEffort(kind, model, explicitEffort); e != "" {
		return e
	}
	return defaultEngineEffort(kind, model, configured)
}

// splitAgyModelEffort splits an agy model ID that bakes the thinking effort
// into its suffix (e.g. "gemini-4-neon-medium" -> "gemini-4-neon", "medium").
func splitAgyModelEffort(model string) (base, effort string, ok bool) {
	m := strings.TrimSpace(model)
	low := strings.ToLower(m)
	for _, e := range allEfforts {
		suf := "-" + e
		if len(low) > len(suf) && strings.HasSuffix(low, suf) {
			return m[:len(m)-len(suf)], e, true
		}
	}
	return m, "", false
}

// agyRejectsEffort reports whether agy rejects an independent --effort flag
// for this model ID (suffixed models conflict with --effort; orchestrator
// models explicitly reject --effort).
func agyRejectsEffort(model string) bool {
	if _, _, ok := splitAgyModelEffort(model); ok {
		return true
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "orchestrator")
}

// effectiveEffort drops effort only when the chosen agent/model genuinely
// cannot accept an independent effort setting (e.g. a Cursor parameterized
// model with baked effort=..., an Agy suffixed/orchestrator model, or a Pi/Omp
// model carrying an explicit :thinking suffix).
func effectiveEffort(kind, model, effort string) string {
	effort = strings.TrimSpace(effort)
	if effort == "" || strings.EqualFold(effort, "default") {
		return ""
	}
	canon := kinds[kind]
	if canon == "cursor" && cursorModelHasBakedEffort(model) {
		return ""
	}
	if canon == "agy" && agyRejectsEffort(model) {
		return ""
	}
	if canon == "pi" || canon == "omp" {
		if _, _, hasThinking := splitPiModelThinking(model); hasThinking {
			return ""
		}
		if canon == "pi" && strings.EqualFold(effort, "auto") {
			return ""
		}
	}
	return effort
}

var effortDowngradeOrder = map[string][]string{
	"ultra":  {"max", "xhigh", "high", "medium", "low"},
	"max":    {"xhigh", "high", "medium", "low"},
	"xhigh":  {"high", "medium", "low"},
	"high":   {"medium", "low"},
	"medium": {"low"},
}

// alignEffortToChoices matches rawEffort against an explicit allow-list of
// thinking effort levels, stepping down along effortDowngradeOrder when a
// higher tier isn't supported by the target engine/plugin.
func alignEffortToChoices(choices []string, rawEffort string) string {
	rawEffort = strings.TrimSpace(rawEffort)
	if rawEffort == "" || strings.EqualFold(rawEffort, "default") || len(choices) == 0 {
		return ""
	}
	low := strings.ToLower(rawEffort)
	for _, c := range choices {
		c = strings.TrimSpace(c)
		if c != "" && strings.EqualFold(c, low) {
			return c
		}
	}
	for _, cand := range effortDowngradeOrder[low] {
		for _, c := range choices {
			c = strings.TrimSpace(c)
			if c != "" && strings.EqualFold(c, cand) {
				return c
			}
		}
	}
	return ""
}

// fallbackRouterEffort carries prevEffort across an engine/model switch or
// automatic quota fallback when the target supports an independent effort
// setting, preserving high/xhigh/max across engines (including Doubao and
// Cursor) and dropping only engine-incompatible values (e.g. pi/omp-only
// "off"/"minimal"/"auto" on non-pi engines).
func fallbackRouterEffort(kind, model, prevEffort string) string {
	e := effectiveEffort(kind, model, prevEffort)
	if e == "" {
		return ""
	}
	canon := canonicalEngineKind(kind)
	low := strings.ToLower(e)
	switch canon {
	case "codex", windowsCodexKind, "claude", "agy", "doubao", "cursor":
		switch low {
		case "low", "medium", "high", "xhigh", "max":
			return low
		case "ultra":
			return "max"
		default:
			return ""
		}
	case "pi":
		switch low {
		case "off", "minimal", "low", "medium", "high", "xhigh", "max":
			return low
		case "ultra":
			return "max"
		default:
			return ""
		}
	case "omp":
		switch low {
		case "off", "minimal", "low", "medium", "high", "xhigh", "max", "auto":
			return low
		case "ultra":
			return "max"
		default:
			return ""
		}
	default:
		switch low {
		case "low", "medium", "high", "xhigh", "max":
			return low
		case "ultra":
			return "max"
		default:
			return ""
		}
	}
}

// modelArgsWithDefaults builds launch flags while applying per-engine default
// efforts when explicit effort is omitted.
func modelArgsWithDefaults(kind, model, effort string, engineDefaults map[string]string) []string {
	return modelArgs(kind, model, resolveEngineEffort(kind, model, effort, engineDefaults))
}

// modelArgs are the launch flags for a model and effort ("" = the agent's own default).
func modelArgs(kind, model, effort string) []string {
	effort = effectiveEffort(kind, model, effort)
	var a []string
	switch kinds[kind] {
	case "codex":
		if model != "" {
			a = append(a, "-m", model)
		}
		if effort != "" {
			a = append(a, "-c", "model_reasoning_effort="+strconvQuote(effort))
		}
	case "claude", "agy", "pi", "omp", windowsCodexKind:
		if model != "" {
			a = append(a, "--model", model)
		}
		if effort != "" {
			a = append(a, "--effort", effort)
		}
	case "doubao":
		if model == "" {
			model = defaultDoubaoModel
		}
		if effort == "" {
			effort = defaultEngineEffort("doubao", model, nil)
		}
		a = append(a, "--model", model)
		if effort != "" {
			a = append(a, "--effort", effort)
		}
	case "cursor":
		if model != "" {
			a = append(a, "--model", model)
		}
		if effort != "" {
			a = append(a, "--effort", effort)
		}
	}
	return a
}

// bypassArgs: the launch flag that turns off an agent's permission prompts.
func bypassArgs(kind string) []string {
	switch kinds[kind] {
	case "claude", "agy":
		return []string{"--dangerously-skip-permissions"}
	case "codex":
		return []string{"--dangerously-bypass-approvals-and-sandbox"}
	case "doubao":
		return []string{"-y"}
	case "cursor":
		return []string{"--force"}
	case "pi":
		return []string{"--approve"}
	case "omp":
		return []string{"--auto-approve"}
	}
	return nil
}

// withBypass adds bypassArgs to args unless permissions are asked for or the
// flag is already there.
func withBypass(args []string, kind string, ask bool) []string {
	if ask {
		return args
	}
	for _, f := range bypassArgs(kind) {
		if !contains(args, f) {
			args = append(args, f)
		}
	}
	return args
}

const (
	codexNoUpdateCheckKey    = "check_for_update_on_startup"
	codexNoUpdateCheckConfig = codexNoUpdateCheckKey + "=false"
)

func codexConfigKey(expr string) string {
	k, _, ok := strings.Cut(expr, "=")
	if !ok {
		return ""
	}
	return strings.TrimSpace(k)
}

// hasCodexConfigKey reports whether args already pass a Codex `-c`/`--config`
// override for key (stopping at `--`).
func hasCodexConfigKey(args []string, key string) bool {
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "--" {
			return false
		}
		var expr string
		switch {
		case a == "-c" || a == "--config":
			if i+1 < len(args) {
				i++
				expr = args[i]
			}
		case strings.HasPrefix(a, "--config="):
			expr = strings.TrimPrefix(a, "--config=")
		case strings.HasPrefix(a, "-c="):
			expr = strings.TrimPrefix(a, "-c=")
		case len(a) > 2 && strings.HasPrefix(a, "-c"):
			expr = a[2:]
		}
		if expr != "" && codexConfigKey(expr) == key {
			return true
		}
	}
	return false
}

// withCodexNoUpdateCheck ensures Codex launches pass
// `-c check_for_update_on_startup=false` unless the caller already overrides
// `check_for_update_on_startup`, preventing the interactive update modal from
// blocking unattended startups without modifying ~/.codex/config.toml.
func withCodexNoUpdateCheck(args []string) []string {
	out := append([]string(nil), args...)
	if hasCodexConfigKey(out, codexNoUpdateCheckKey) {
		return out
	}
	if idx := slices.Index(out, "--"); idx >= 0 {
		res := make([]string, 0, len(out)+2)
		res = append(res, out[:idx]...)
		res = append(res, "-c", codexNoUpdateCheckConfig)
		res = append(res, out[idx:]...)
		return res
	}
	return append(out, "-c", codexNoUpdateCheckConfig)
}

// isNativeBypassCheckedKind reports whether kind is a native CLI agent managed
// directly in a herdr pane whose launch flags can be stripped on herdr restore.
func isNativeBypassCheckedKind(kind string) bool {
	switch kinds[strings.ToLower(strings.TrimSpace(kind))] {
	case "agy", "claude", "codex":
		return true
	}
	return false
}

// matchesNativeAgentProcess reports whether proc matches the expected native
// CLI agent binary (agy, claude, or codex).
func matchesNativeAgentProcess(kind string, proc PaneProcess) bool {
	canon := kinds[strings.ToLower(strings.TrimSpace(kind))]
	if canon == "" {
		return false
	}
	check := func(tok string) bool {
		clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(tok)))
		base := strings.ToLower(filepath.Base(clean))
		switch canon {
		case "agy":
			return base == "agy" || base == "agy.exe" || base == "antigravity" || base == "antigravity.exe"
		case "claude":
			if base == "claude" || base == "claude.exe" || base == "claude.js" || base == "claude.mjs" || base == "claude.cjs" {
				return true
			}
			return base == "cli.js" && strings.Contains(strings.ToLower(clean), "/@anthropic-ai/claude-code/")
		case "codex":
			return base == "codex" || base == "codex.exe" || base == "codex.js" || base == "codex.mjs" || base == "codex.cjs"
		default:
			return false
		}
	}
	argv := unwrapEnvArgv(proc.Argv)
	if len(argv) > 0 {
		if check(argv[0]) {
			return true
		}
		// Node/Bun-wrapped CLIs, including leading runtime flags
		// (e.g. `node --no-warnings /usr/local/bin/claude ...`).
		first := paneCommandName(argv[0])
		if first == "node" || first == "nodejs" || first == "bun" || isVersionedCommand(first, "node") {
			if script := nodeScriptArg(argv[1:]); script != "" && check(script) {
				return true
			}
		}
	}
	return proc.Name != "" && check(proc.Name)
}

func nodeScriptArg(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "" {
			// An empty first positional argument is never skipped by Node to
			// execute a following data argument as the entrypoint script.
			return ""
		}
		switch {
		case arg == "--":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		case arg == "-":
			// Node reads script source from stdin; following args are script argv.
			return ""
		case arg == "-e" || arg == "--eval" ||
			arg == "-p" || arg == "--print" ||
			arg == "-c" || arg == "--check" ||
			arg == "-i" || arg == "--interactive" ||
			arg == "-v" || arg == "--version" ||
			arg == "-h" || arg == "--help" ||
			arg == "--test" || arg == "--run" ||
			arg == "--build-snapshot" || arg == "--build-snapshot-config" ||
			arg == "--snapshot-blob" ||
			arg == "--completion-bash" || arg == "--prof-process" || arg == "--v8-options" ||
			strings.HasPrefix(arg, "--eval=") ||
			strings.HasPrefix(arg, "--print=") ||
			strings.HasPrefix(arg, "--check=") ||
			strings.HasPrefix(arg, "--test=") ||
			strings.HasPrefix(arg, "--run=") ||
			strings.HasPrefix(arg, "--build-snapshot-config=") ||
			strings.HasPrefix(arg, "--snapshot-blob=") ||
			strings.HasPrefix(arg, "-e=") ||
			strings.HasPrefix(arg, "-p="):
			// Non-script execution modes (stdin, inline eval/print, syntax check,
			// package script runner, test runner, snapshot build, REPL/info).
			return ""
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(arg) > 2 &&
			strings.ContainsAny(arg[1:], "epcivh"):
			// Combined short flags like -pe, -ep, -ic.
			return ""
		case isNodeValueFlag(arg):
			if i+1 >= len(args) {
				return ""
			}
			i++
			continue
		case strings.HasPrefix(arg, "--") && strings.Contains(arg, "="):
			flagName, _, _ := strings.Cut(arg, "=")
			if isNodeEqFlag(flagName) {
				continue
			}
			// Fail closed on unrecognized --flag=value options whose execution
			// mode semantics are unknown (e.g. future runner modes).
			return ""
		case isNodeKnownBoolFlag(arg):
			continue
		case strings.HasPrefix(arg, "-"):
			// Fail closed on unrecognized options that might consume the next
			// argument as a data value or change execution mode.
			return ""
		}
		return arg
	}
	return ""
}

func isNodeEqFlag(flag string) bool {
	if isNodeValueFlag(flag) {
		return true
	}
	switch flag {
	case "--inspect", "--inspect-brk", "--inspect-wait",
		"--allow-fs-read", "--allow-fs-write",
		"--experimental-specifier-resolution":
		return true
	}
	return false
}

func isNodeValueFlag(arg string) bool {
	switch arg {
	case "-r", "--require", "--import", "--loader", "--experimental-loader",
		"-C", "--conditions",
		"--env-file", "--env-file-if-exists",
		"--input-type", "--title", "--inspect-port",
		"--diagnostic-dir", "--redirect-warnings",
		"--report-dir", "--report-directory", "--report-filename", "--report-signal",
		"--heapsnapshot-signal", "--heapsnapshot-near-heap-limit", "--openssl-config",
		"--cpu-prof-dir", "--cpu-prof-name", "--cpu-prof-interval",
		"--heap-prof-dir", "--heap-prof-name", "--heap-prof-interval",
		"--max-http-header-size", "--max-old-space-size", "--max-semi-space-size",
		"--trace-event-categories", "--trace-event-file-pattern",
		"--es-module-specifier-resolution", "--experimental-default-type",
		"--experimental-policy", "--policy-integrity",
		"--dns-result-order", "--network-family-autoselection-attempt-timeout",
		"--icu-data-dir", "--secure-heap", "--secure-heap-min",
		"--v8-pool-size", "--stack-size",
		"--disable-proto", "--unhandled-rejections",
		"--tls-cipher-list", "--tls-keylog",
		"--watch-path",
		"--test-name-pattern", "--test-reporter", "--test-reporter-destination",
		"--test-shard", "--test-concurrency", "--test-timeout",
		"--config", "--cwd", "--preload", "--define", "--target", "--port",
		"--disable-warning",
		"--experimental-config-file", "--experimental-sea-config",
		"--inspect-publish-uid", "--localstorage-file",
		"--max-old-space-size-percentage", "--trace-require-module",
		"--use-largepages", "--watch-kill-signal",
		"--test-isolation", "--experimental-test-isolation":
		return true
	}
	return false
}

func isNodeKnownBoolFlag(arg string) bool {
	switch arg {
	case "--no-warnings", "--no-deprecation", "--no-addons",
		"--no-extra-info-on-fatal-exception", "--no-force-async-hooks-checks",
		"--no-global-search-paths", "--no-network-family-autoselection",
		"--no-experimental-fetch", "--no-experimental-detect-module",
		"--no-experimental-require-module", "--no-experimental-sqlite",
		"--no-experimental-strip-types", "--no-experimental-websocket",
		"--no-experimental-global-navigator", "--no-experimental-global-webcrypto",
		"--no-experimental-repl-await", "--no-experimental-webstorage",
		"--no-experimental-default-type",
		"--throw-deprecation", "--trace-deprecation", "--trace-warnings", "--trace-uncaught",
		"--pending-deprecation", "--enable-source-maps",
		"--preserve-symlinks", "--preserve-symlinks-main",
		"--expose-gc", "--inspect", "--inspect-brk", "--inspect-wait",
		"--zero-fill-buffers", "--frozen-intrinsics",
		"--prof", "--cpu-prof", "--heap-prof",
		"--report-on-fatalerror", "--report-uncaught-exception", "--report-on-signal",
		"--watch", "--watch-preserve-output",
		"--use-bundled-ca", "--use-openssl-ca", "--use-system-ca",
		"--tls-min-v1.0", "--tls-min-v1.1", "--tls-min-v1.2", "--tls-min-v1.3",
		"--tls-max-v1.2", "--tls-max-v1.3",
		"--abort-on-uncaught-exception", "--disallow-code-generation-from-strings",
		"--force-fips", "--enable-fips", "--permission", "--experimental-permission",
		"--allow-child-process", "--allow-worker", "--allow-addons", "--allow-wasi",
		"--experimental-vm-modules", "--experimental-fetch", "--experimental-strip-types",
		"--experimental-transform-types", "--experimental-sqlite", "--experimental-webstorage",
		"--experimental-require-module", "--experimental-detect-module",
		"--experimental-network-imports", "--experimental-websocket",
		"--experimental-wasm-modules", "--experimental-import-meta-resolve",
		"--smol", "--bun", "--hot", "--silent", "--prefer-offline", "--prefer-latest",
		"--use-env-proxy",
		"--disable-sigusr1", "--disable-wasm-trap-handler",
		"--enable-network-family-autoselection", "--entry-url",
		"--experimental-addon-modules", "--experimental-default-config-file",
		"--experimental-eventsource", "--experimental-network-inspection",
		"--experimental-storage-inspection", "--experimental-test-module-mocks",
		"--experimental-worker-inspection", "--jitless",
		"--no-require-module", "--require-module",
		"--openssl-legacy-provider", "--openssl-shared-config",
		"--report-compact", "--report-exclude-env", "--report-exclude-network",
		"--trace-exit", "--trace-promises", "--trace-sigint",
		"--trace-sync-io", "--trace-tls", "--track-heap-objects",
		"--node-memory-debug", "--insecure-http-parser",
		"--force-context-aware", "--allow-inspector":
		return true
	}
	return false
}

// processArgv extracts argv from a PaneProcess, falling back to whitespace
// splitting Cmdline when herdr provides cmdline without argv.
func processArgv(proc PaneProcess) []string {
	if len(proc.Argv) > 0 {
		return proc.Argv
	}
	if s := strings.TrimSpace(proc.Cmdline); s != "" {
		return strings.Fields(s)
	}
	return nil
}

// liveArgvMissingBypass reports whether a live native CLI agent process is
// missing its expected permission-bypass launch flag (for example after herdr
// restores a pane with a bare `agy --conversation <id>` command).
func liveArgvMissingBypass(kind string, argv []string) bool {
	if !isNativeBypassCheckedKind(kind) || len(argv) == 0 {
		return false
	}
	want := bypassArgs(kind)
	if len(want) == 0 {
		return false
	}
	for _, f := range want {
		if contains(argv, f) {
			return false
		}
	}
	return true
}

// liveArgvBareRestoreMissingModel reports whether a live native CLI agent
// process was restored with a bare resume flag (`--conversation`, `--resume`,
// `-r`, or `resume`) and dropped an explicitly configured model flag.
func liveArgvBareRestoreMissingModel(kind, wantModel string, argv []string) bool {
	wantModel = strings.TrimSpace(wantModel)
	if wantModel == "" || !isNativeBypassCheckedKind(kind) || len(argv) < 2 {
		return false
	}
	hasResume := false
	hasModel := false
	for i := 1; i < len(argv); i++ {
		a := strings.TrimSpace(argv[i])
		switch {
		case a == "--conversation" || strings.HasPrefix(a, "--conversation=") ||
			a == "--resume" || strings.HasPrefix(a, "--resume=") ||
			a == "-r" || strings.HasPrefix(a, "-r=") ||
			(kinds[strings.ToLower(strings.TrimSpace(kind))] == "codex" && a == "resume"):
			hasResume = true
		case a == "--model" || strings.HasPrefix(a, "--model=") ||
			a == "-m" || strings.HasPrefix(a, "-m="):
			hasModel = true
		}
	}
	return hasResume && !hasModel
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

const modelCacheTTL = 10 * time.Minute

var modelProbeTimeout = 25 * time.Second

type modelFlight struct {
	done chan struct{}
	info *ModelInfo
}

var modelCache = struct {
	sync.Mutex
	m        map[string]modelMark
	inflight map[string]*modelFlight
}{
	m:        map[string]modelMark{},
	inflight: map[string]*modelFlight{},
}

type modelMark struct {
	at   time.Time
	info *ModelInfo
}

// cachedPluginModelWindow reads per-model or catalog-level context window
// metadata from the in-memory modelCache for spec without running subprocesses.
func cachedPluginModelWindow(spec *AgentPluginSpec, modelID string) contextWindowSpec {
	if spec == nil {
		return contextWindowSpec{}
	}
	cacheKey := "plugin:" + spec.fingerprint()
	modelCache.Lock()
	mk := modelCache.m[cacheKey]
	info := mk.info
	modelCache.Unlock()
	if info == nil {
		return contextWindowSpec{}
	}
	want := strings.TrimSpace(modelID)
	if want == "" {
		want = strings.TrimSpace(info.Default)
	}
	var out contextWindowSpec
	if want != "" {
		for _, m := range info.Models {
			if strings.EqualFold(strings.TrimSpace(m.ID), want) {
				out = sanitizeContextWindowSpec(m.ContextWindow, m.AutoCompactWindow)
				break
			}
		}
	}
	return out.mergeFallback(sanitizeContextWindowSpec(info.ContextWindow, info.AutoCompactWindow))
}

func (s *Server) probeModels(ctx context.Context, kind string, plugin *AgentPluginSpec) *ModelInfo {
	info := &ModelInfo{Kind: kind, Efforts: allEfforts}
	if plugin != nil {
		s.pluginModels(ctx, info, plugin)
	} else {
		switch kind {
		case "claude":
			s.claudeModels(info)
		case "codex":
			s.codexModels(ctx, info)
		case windowsCodexKind:
			if inst, err := findWindowsCodex(s.home); err == nil {
				info.Models = codexModelListWithEnv(ctx, inst.bin, windowsCodexEnv(os.Environ()))
			}
		case "agy":
			s.agyModels(ctx, info)
		case "doubao":
			s.doubaoModels(ctx, info)
		case "cursor":
			s.cursorModels(ctx, info)
		case "pi":
			s.piModels(ctx, info)
		case "omp":
			s.ompModels(ctx, info)
		}
	}
	if info.Models == nil {
		info.Models = []ModelOpt{}
	}
	if info.Efforts == nil {
		info.Efforts = []string{}
	}
	return info
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("kind")
	if q == "agy" { // the web app's short name
		q = "antigravity"
	}
	kind := kinds[q]
	var plugin *AgentPluginSpec
	if kind == "" {
		plugin = s.localStandalonePlugin(q)
		if plugin == nil {
			writeJSON(w, 400, map[string]any{"error": "unknown agent kind"})
			return
		}
		kind = plugin.ID
	}
	cacheKey := kind
	if plugin != nil {
		cacheKey = "plugin:" + plugin.fingerprint()
	}
	refresh := r.URL.Query().Get("refresh") != ""

	applyConfiguredDefaultEffort := func(info *ModelInfo) *ModelInfo {
		if info == nil || s.sup == nil {
			return info
		}
		s.sup.mu.Lock()
		var configured map[string]string
		if s.sup.st != nil {
			configured = s.sup.st.Settings.EngineDefaultEfforts
		}
		s.sup.mu.Unlock()
		if len(configured) == 0 {
			return info
		}
		if def := defaultEngineEffort(kind, info.Default, configured); def != "" {
			cp := *info
			cp.DefaultEffort = def
			return &cp
		}
		return info
	}

	modelCache.Lock()
	mk := modelCache.m[cacheKey]
	if !refresh && mk.info != nil && len(mk.info.Models) > 0 && time.Since(mk.at) <= modelCacheTTL {
		info := mk.info
		modelCache.Unlock()
		writeJSON(w, 200, applyConfiguredDefaultEffort(info))
		return
	}
	fl := modelCache.inflight[cacheKey]
	if fl == nil {
		fl = &modelFlight{done: make(chan struct{})}
		modelCache.inflight[cacheKey] = fl
		go func(fl *modelFlight) {
			ctx, cancel := context.WithTimeout(context.Background(), modelProbeTimeout)
			defer cancel()
			var info *ModelInfo
			defer func() {
				if info == nil {
					info = &ModelInfo{Kind: kind, Models: []ModelOpt{}, Efforts: []string{}}
				}
				modelCache.Lock()
				if len(info.Models) > 0 {
					modelCache.m[cacheKey] = modelMark{at: time.Now(), info: info}
					fl.info = info
				} else if prev := modelCache.m[cacheKey]; prev.info != nil && len(prev.info.Models) > 0 {
					// Preserve the last known-good catalog on transient probe failures
					// instead of poisoning the cache with an empty list for 10 minutes.
					fl.info = prev.info
				} else {
					// Never cache an empty catalog so the next request can retry
					// immediately once the CLI or upstream recovers.
					fl.info = info
				}
				delete(modelCache.inflight, cacheKey)
				close(fl.done)
				modelCache.Unlock()
			}()
			info = s.probeModels(ctx, kind, plugin)
		}(fl)
	}
	modelCache.Unlock()

	select {
	case <-fl.done:
		writeJSON(w, 200, applyConfiguredDefaultEffort(fl.info))
	case <-r.Context().Done():
		// Caller disconnected; let the detached singleflight probe finish and
		// warm modelCache for the next caller instead of aborting it mid-flight.
		return
	}
}

// claudeSettings is the part of Claude Code's settings.json that matters here.
type claudeSettings struct {
	Model  string            `json:"model"`
	Effort string            `json:"effortLevel"`
	Env    map[string]string `json:"env"`
}

func (s *Server) readClaudeSettings() claudeSettings {
	var c claudeSettings
	root := envOr("CLAUDE_CONFIG_DIR", filepath.Join(s.home, ".claude"))
	if b, err := os.ReadFile(filepath.Join(root, "settings.json")); err == nil {
		json.Unmarshal(b, &c)
	}
	return c
}

// claudeEnv is a variable from Claude's settings, else the process environment.
func (c claudeSettings) env(k string) string {
	if v := c.Env[k]; v != "" {
		return v
	}
	return os.Getenv(k)
}

func (s *Server) claudeModels(info *ModelInfo) {
	cfg := s.readClaudeSettings()
	info.Default, info.DefaultEffort = cfg.Model, cfg.Effort
	seen := map[string]bool{}
	add := func(o ModelOpt) {
		if o.ID != "" && !seen[o.ID] {
			seen[o.ID] = true
			info.Models = append(info.Models, o)
		}
	}
	// Aliases first, showing what each points to when a gateway remaps them.
	for _, a := range []struct{ id, env string }{{"opus", "ANTHROPIC_DEFAULT_OPUS_MODEL"}, {"sonnet", "ANTHROPIC_DEFAULT_SONNET_MODEL"}, {"haiku", "ANTHROPIC_DEFAULT_HAIKU_MODEL"}} {
		add(ModelOpt{ID: a.id, Label: strings.Title(a.id), Note: cfg.env(a.env)})
	}
	// A gateway declares its models and what they support:
	// "model=effort,xhigh_effort,max_effort;other=effort".
	var gw []ModelOpt
	for _, part := range strings.Split(cfg.env("CLAUDE_CODE_MODEL_CAPABILITIES"), ";") {
		id, caps, hasCaps := strings.Cut(strings.TrimSpace(part), "=")
		if id == "" {
			continue
		}
		o := ModelOpt{ID: id}
		if hasCaps {
			o.Efforts = []string{}
			for _, c := range strings.Split(caps, ",") {
				switch strings.TrimSpace(c) {
				case "effort":
					o.Efforts = append(o.Efforts, "low", "medium", "high")
				case "xhigh_effort":
					o.Efforts = append(o.Efforts, "xhigh")
				case "max_effort":
					o.Efforts = append(o.Efforts, "max")
				}
			}
		}
		gw = append(gw, o)
	}
	sort.SliceStable(gw, func(i, j int) bool { return gw[i].ID < gw[j].ID })
	for _, o := range gw {
		add(o)
	}
	add(ModelOpt{ID: cfg.Model})
}

func (s *Server) codexModels(ctx context.Context, info *ModelInfo) {
	home := s.codexHome()
	// The configured default (config.toml's top-level model / model_reasoning_effort).
	if b, err := os.ReadFile(filepath.Join(home, "config.toml")); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "[") {
				break
			}
			k, v, ok := strings.Cut(l, "=")
			if !ok {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			switch strings.TrimSpace(k) {
			case "model":
				info.Default = v
			case "model_reasoning_effort":
				info.DefaultEffort = v
			}
		}
	}
	bin := findBin("codex", s.home)
	if bin != "" {
		for _, m := range codexModelList(ctx, bin) {
			info.Models = append(info.Models, m)
		}
	}
	if info.Default != "" {
		found := false
		for _, m := range info.Models {
			found = found || m.ID == info.Default
		}
		if !found {
			info.Models = append([]ModelOpt{{ID: info.Default, Note: "当前默认"}}, info.Models...)
		}
	}
	union := map[string]bool{}
	for _, m := range info.Models {
		for _, e := range m.Efforts {
			union[e] = true
		}
	}
	if len(union) > 0 {
		info.Efforts = nil
		for _, e := range []string{"minimal", "low", "medium", "high", "xhigh", "max", "ultra"} {
			if union[e] {
				info.Efforts = append(info.Efforts, e)
			}
		}
	}
}

// codexModelList asks a short-lived `codex app-server` (stdio, JSON lines).
func codexModelList(ctx context.Context, bin string) []ModelOpt {
	return codexModelListWithEnv(ctx, bin, nil)
}

func codexModelListWithEnv(ctx context.Context, bin string, env []string) []ModelOpt {
	cmd := exec.CommandContext(ctx, bin, "app-server")
	if d := darwinSafeSubprocessDir(""); d != "" {
		cmd.Dir = d
	}
	cmd.Env = env
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if cmd.Start() != nil {
		return nil
	}
	defer func() { in.Close(); cmd.Process.Kill(); cmd.Wait() }()
	send := func(v any) { in.Write(append(jsonNoEscape(v), '\n')) }
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	wait := func(id int) json.RawMessage {
		for sc.Scan() {
			var m struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal(sc.Bytes(), &m) == nil && m.ID != nil && *m.ID == id && m.Method == "" {
				return m.Result
			}
		}
		return nil
	}
	send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"clientInfo": map[string]any{"name": "collie", "version": "1"}}})
	if wait(1) == nil {
		return nil
	}
	send(map[string]any{"method": "initialized", "params": map[string]any{}})
	send(map[string]any{"id": 2, "method": "model/list", "params": map[string]any{}})
	var res struct {
		Data []struct {
			ID      string `json:"id"`
			Model   string `json:"model"`
			Display string `json:"displayName"`
			Desc    string `json:"description"`
			Hidden  bool   `json:"hidden"`
			Efforts []struct {
				Effort string `json:"reasoningEffort"`
			} `json:"supportedReasoningEfforts"`
		} `json:"data"`
	}
	json.Unmarshal(wait(2), &res)
	var list []ModelOpt
	for _, d := range res.Data {
		if d.Hidden {
			continue
		}
		id := d.Model
		if id == "" {
			id = d.ID
		}
		o := ModelOpt{ID: id, Label: d.Display, Note: d.Desc}
		if d.Efforts != nil {
			o.Efforts = make([]string, 0, len(d.Efforts))
			for _, e := range d.Efforts {
				o.Efforts = append(o.Efforts, e.Effort)
			}
		}
		list = append(list, o)
	}
	return list
}

var (
	agyModelTabRe   = regexp.MustCompile(`^(\S+)\t+(.+)$`)
	agyModelSpaceRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._/-]{1,119})\s{2,}(.+)$`)
)

func orderedAgyEfforts(set map[string]bool) []string {
	out := []string{}
	for _, e := range allEfforts {
		if set[e] {
			out = append(out, e)
		}
	}
	return out
}

func (s *Server) readAgyDefaultModel() string {
	var cfg struct {
		Model string `json:"model"`
	}
	if b, err := os.ReadFile(filepath.Join(s.agyCLIHome(), "settings.json")); err == nil {
		json.Unmarshal(b, &cfg)
	}
	return strings.TrimSpace(cfg.Model)
}

func isValidAgyModelID(id string) bool {
	if id == "" || strings.HasSuffix(id, ":") || !modelNameRe.MatchString(id) {
		return false
	}
	switch strings.ToLower(id) {
	case "id", "model", "name", "error", "warning":
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			return true
		}
	}
	return false
}

func parseAgyModels(raw string) []ModelOpt {
	cleaned := strings.ReplaceAll(stripANSI(raw), "\r\n", "\n")
	seen := map[string]bool{}
	var out []ModelOpt
	for _, l := range strings.Split(cleaned, "\n") {
		if idx := strings.LastIndexByte(l, '\r'); idx >= 0 {
			l = l[idx+1:]
		}
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		m := agyModelTabRe.FindStringSubmatch(l)
		if m == nil {
			m = agyModelSpaceRe.FindStringSubmatch(l)
		}
		if m == nil {
			continue
		}
		id := strings.TrimSpace(m[1])
		label := strings.TrimSpace(m[2])
		if !isValidAgyModelID(id) || label == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, ModelOpt{ID: id, Label: label})
	}
	return out
}

func lastAgyStderrLine(raw string) string {
	cleaned := strings.ReplaceAll(stripANSI(raw), "\r\n", "\n")
	lines := strings.Split(cleaned, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if idx := strings.LastIndexByte(l, '\r'); idx >= 0 {
			l = l[idx+1:]
		}
		l = strings.TrimSpace(l)
		if l != "" {
			if len(l) > 200 {
				l = l[:200]
			}
			return l
		}
	}
	return ""
}

// applyAgyModelCapabilities annotates agy models and default-model efforts.
// Concrete agy models either bake their thinking level into the ID suffix
// (conflicting with --effort) or are fixed profiles like orchestrators (which
// reject --effort). Omitting --model lets agy apply --effort to the configured
// default model's base family, limited to the efforts that family actually has.
func applyAgyModelCapabilities(info *ModelInfo, defaultSetting string) {
	familyEfforts := map[string]map[string]bool{}
	for _, m := range info.Models {
		if base, eff, ok := splitAgyModelEffort(m.ID); ok {
			if familyEfforts[base] == nil {
				familyEfforts[base] = map[string]bool{}
			}
			familyEfforts[base][eff] = true
		}
	}
	for i := range info.Models {
		m := &info.Models[i]
		if agyRejectsEffort(m.ID) {
			m.Efforts = []string{}
		} else if fam := orderedAgyEfforts(familyEfforts[m.ID]); len(fam) > 0 {
			m.Efforts = fam
		} else {
			m.Efforts = []string{}
		}
	}

	info.Default = ""
	info.DefaultEffort = ""
	info.Efforts = []string{}
	defaultSetting = strings.TrimSpace(defaultSetting)
	if defaultSetting == "" {
		return
	}
	var matched *ModelOpt
	for i := range info.Models {
		if info.Models[i].ID == defaultSetting || strings.EqualFold(info.Models[i].Label, defaultSetting) {
			matched = &info.Models[i]
			break
		}
	}
	defID := defaultSetting
	if matched != nil {
		defID = matched.ID
	}
	info.Default = defID
	if base, eff, ok := splitAgyModelEffort(defID); ok {
		info.DefaultEffort = eff
		info.Efforts = orderedAgyEfforts(familyEfforts[base])
	} else if matched != nil && len(matched.Efforts) > 0 {
		info.Efforts = append([]string{}, matched.Efforts...)
	} else if fam := orderedAgyEfforts(familyEfforts[defID]); len(fam) > 0 {
		info.Efforts = fam
	}
}

// fetchAgyModels runs `<bin> models` within ctx and parses its model list.
// It injects headless browser-suppression environment variables and cancels
// immediately if agy emits an interactive sign-in prompt on stderr.
func fetchAgyModels(ctx context.Context, bin string) ([]ModelOpt, error) {
	if bin == "" {
		return nil, nil
	}
	mctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(mctx, bin, "models")
	if d := darwinSafeSubprocessDir(""); d != "" {
		cmd.Dir = d
	}
	cmd.Env = agyHeadlessEnv(os.Environ())
	cmd.WaitDelay = 500 * time.Millisecond
	var stdout bytes.Buffer
	stderrWatcher := newAgyAuthPromptWatcher(cancel)
	cmd.Stdout = &stdout
	cmd.Stderr = stderrWatcher
	err := cmd.Run()
	if stderrWatcher.Triggered() {
		return nil, errors.New("antigravity authentication required")
	}
	models := parseAgyModels(stdout.String())
	if err != nil {
		// If agy exited cleanly after printing models, a lingering child holding
		// stdout/stderr open triggers ErrWaitDelay; keep the parsed catalog.
		if errors.Is(err, exec.ErrWaitDelay) && mctx.Err() == nil && len(models) > 0 {
			return models, nil
		}
		if msg := lastAgyStderrLine(stderrWatcher.String()); msg != "" {
			return nil, fmt.Errorf("%w (%s)", err, msg)
		}
		return nil, err
	}
	return models, nil
}

// fetchAgyModelsForHome skips spawning `agy models` when local Antigravity
// credentials are missing, preventing unintended OAuth flows on unauthenticated nodes.
func fetchAgyModelsForHome(ctx context.Context, bin, home string) ([]ModelOpt, error) {
	if bin == "" {
		return nil, nil
	}
	if !agyCredentialState(home).hasCreds {
		return nil, errors.New("antigravity not signed in")
	}
	return fetchAgyModels(ctx, bin)
}

func (s *Server) agyModels(ctx context.Context, info *ModelInfo) {
	info.Efforts = []string{}
	bin := findBin("agy", s.home)
	if bin == "" {
		return
	}
	if !agyCredentialState(s.home).hasCreds {
		return
	}
	models, err := fetchAgyModels(ctx, bin)
	if err != nil {
		log.Printf("agy models probe failed: %v", err)
		return
	}
	if len(models) == 0 {
		log.Printf("agy models probe returned 0 models")
		return
	}
	info.Models = models
	applyAgyModelCapabilities(info, s.readAgyDefaultModel())
}

// parseDoubaoModels parses `doubao model list --json` stdout into Collie's
// ModelInfo fields, aligning default model/effort with the `is_default: true`
// entry (Auto + high).
func parseDoubaoModels(raw []byte) (models []ModelOpt, defID, defEffort string, defEfforts []string, ok bool) {
	var env struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		IsError bool   `json:"is_error"`
		Result  struct {
			Type   string `json:"type"`
			Models []struct {
				ID            string   `json:"id"`
				Name          string   `json:"name"`
				IsDefault     bool     `json:"is_default"`
				Efforts       []string `json:"efforts"`
				DefaultEffort string   `json:"default_effort"`
			} `json:"models"`
		} `json:"result"`
	}
	decode := func(b []byte) bool {
		return json.Unmarshal(b, &env) == nil && env.Subtype == "success" && !env.IsError && len(env.Result.Models) > 0
	}
	if !decode(raw) {
		lines := strings.Split(string(raw), "\n")
		matched := false
		for i := len(lines) - 1; i >= 0; i-- {
			l := strings.TrimSpace(lines[i])
			if strings.HasPrefix(l, "{") && decode([]byte(l)) {
				matched = true
				break
			}
		}
		if !matched {
			return nil, "", "", nil, false
		}
	}

	models = make([]ModelOpt, 0, len(env.Result.Models))
	autoIdx := -1
	defIdx := -1
	for i, m := range env.Result.Models {
		if m.ID == "" {
			continue
		}
		effs := make([]string, 0, len(m.Efforts))
		for _, e := range m.Efforts {
			if e = strings.TrimSpace(e); e != "" {
				effs = append(effs, e)
			}
		}
		models = append(models, ModelOpt{
			ID:      m.ID,
			Label:   strings.TrimSpace(m.Name),
			Efforts: effs,
		})
		idx := len(models) - 1
		if m.IsDefault && defIdx < 0 {
			defIdx = idx
			defID = m.ID
			defEffort = strings.TrimSpace(m.DefaultEffort)
			defEfforts = effs
		}
		if autoIdx < 0 && (strings.EqualFold(strings.TrimSpace(m.Name), defaultDoubaoModel) || m.ID == defaultDoubaoModelID) {
			autoIdx = idx
		}
		_ = i
	}
	if len(models) == 0 {
		return nil, "", "", nil, false
	}
	if defIdx < 0 {
		pick := autoIdx
		if pick < 0 {
			pick = 0
		}
		defID = models[pick].ID
		defEfforts = models[pick].Efforts
		for _, m := range env.Result.Models {
			if m.ID == defID && strings.TrimSpace(m.DefaultEffort) != "" {
				defEffort = strings.TrimSpace(m.DefaultEffort)
				break
			}
		}
	}
	if defEffort == "" {
		defEffort = defaultDoubaoEffort
	}
	return models, defID, defEffort, defEfforts, true
}

func (s *Server) doubaoModels(ctx context.Context, info *ModelInfo) {
	// Default alignment ("Auto" + built-in default effort) even if the probe fails
	// or times out, without clamping away xhigh/max tiers.
	info.Default = defaultDoubaoModel
	info.DefaultEffort = builtinEngineDefaultEfforts["doubao"]
	info.Efforts = append([]string(nil), allEfforts...)

	bin := findBin("doubao", s.home)
	if bin == "" {
		return
	}
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(dctx, bin, "model", "list", "--json")
	if d := darwinSafeSubprocessDir(""); d != "" {
		cmd.Dir = d
	}
	cmd.Env = doubaoEnv(os.Environ())
	cmd.WaitDelay = 500 * time.Millisecond
	// Read stdout only: `doubao model list --json` prints progress/telemetry on stderr.
	out, err := cmd.Output()
	if err != nil {
		return
	}
	models, defID, defEffort, defEfforts, ok := parseDoubaoModels(out)
	if !ok {
		return
	}
	info.Models = models
	info.Default = defID
	info.DefaultEffort = defEffort
	if len(defEfforts) > 0 {
		info.Efforts = append([]string(nil), defEfforts...)
	}
}

var ansiEscapeRe = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)

func stripANSI(s string) string {
	return ansiEscapeRe.ReplaceAllString(s, "")
}

// stripCursorModelMarkers strips trailing "(default)", "(current)", or
// "(current, default)" tags without disturbing display-name parentheticals
// such as "(Max)" or "(High)".
func stripCursorModelMarkers(s string) (clean string, isDefault, isCurrent bool) {
	clean = strings.TrimSpace(s)
	for strings.HasSuffix(clean, ")") {
		open := strings.LastIndex(clean, "(")
		if open < 0 {
			break
		}
		inner := strings.TrimSpace(clean[open+1 : len(clean)-1])
		if inner == "" {
			break
		}
		parts := strings.Split(inner, ",")
		allMarker := true
		var foundDef, foundCur bool
		for _, p := range parts {
			switch strings.ToLower(strings.TrimSpace(p)) {
			case "default":
				foundDef = true
			case "current":
				foundCur = true
			default:
				allMarker = false
			}
		}
		if !allMarker || (!foundDef && !foundCur) {
			break
		}
		isDefault = isDefault || foundDef
		isCurrent = isCurrent || foundCur
		clean = strings.TrimSpace(clean[:open])
	}
	return clean, isDefault, isCurrent
}

func isValidCursorModelID(id string) bool {
	if id == "" || strings.ContainsAny(id, " \t") || !modelNameRe.MatchString(id) {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			return true
		}
	}
	return false
}

// parseCursorModels parses `cursor-agent --list-models` stdout after stripping
// ANSI escape sequences. Supports the native "<id> - <displayName> (current, default)"
// format as well as optional leading list bullets or bare model ID lines.
func parseCursorModels(raw string) (models []ModelOpt, defID string) {
	cleaned := strings.ReplaceAll(stripANSI(raw), "\r\n", "\n")
	seen := map[string]bool{}
	var defaultID, currentID string

	for _, line := range strings.Split(cleaned, "\n") {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		low := strings.ToLower(l)
		if low == "available models" || low == "available models:" ||
			strings.HasPrefix(low, "tip:") ||
			strings.HasPrefix(low, "no models available") ||
			strings.HasPrefix(low, "error:") ||
			strings.HasPrefix(low, "warning:") ||
			strings.HasPrefix(l, "⚠") ||
			strings.HasPrefix(low, "loading") {
			continue
		}
		for _, bullet := range []string{"- ", "* ", "• "} {
			if strings.HasPrefix(l, bullet) {
				l = strings.TrimSpace(strings.TrimPrefix(l, bullet))
				break
			}
		}

		var id, label string
		var isDef, isCur bool
		if left, right, hasSep := strings.Cut(l, " - "); hasSep {
			id = strings.TrimSpace(left)
			label, isDef, isCur = stripCursorModelMarkers(right)
			if !isDef && !isCur {
				var idDef, idCur bool
				id, idDef, idCur = stripCursorModelMarkers(id)
				isDef = isDef || idDef
				isCur = isCur || idCur
			}
		} else {
			id, isDef, isCur = stripCursorModelMarkers(l)
		}
		if !isValidCursorModelID(id) || seen[id] {
			continue
		}
		seen[id] = true
		var effs []string
		if cursorModelHasBakedEffort(id) {
			effs = []string{}
		}
		models = append(models, ModelOpt{
			ID:      id,
			Label:   label,
			Efforts: effs,
		})
		if isDef && defaultID == "" {
			defaultID = id
		}
		if isCur && currentID == "" {
			currentID = id
		}
	}
	return models, orStr(defaultID, currentID)
}

func (s *Server) cursorModels(ctx context.Context, info *ModelInfo) {
	// Cursor ACP sessions can configure thinking effort via session/set_config_option
	// for models that do not already bake effort=... into bracket parameters.
	info.Efforts = append([]string(nil), allEfforts...)

	bin := findBin("cursor-agent", s.home)
	if bin == "" {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "--list-models")
	if d := darwinSafeSubprocessDir(""); d != "" {
		cmd.Dir = d
	}
	cmd.Env = append(cursorEnv(os.Environ()), "NO_COLOR=1")
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return
	}
	models, defID := parseCursorModels(string(out))
	if len(models) == 0 {
		return
	}
	info.Models = models
	info.Default = defID
}

// parsePiModels parses `pi --list-models --offline` table output:
// `provider  model  context  max-out  thinking  images`
func parsePiModels(raw string) []ModelOpt {
	cleaned := strings.ReplaceAll(stripANSI(raw), "\r\n", "\n")
	seen := map[string]bool{}
	var out []ModelOpt
	for _, line := range strings.Split(cleaned, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 6 {
			continue
		}
		if strings.EqualFold(fields[0], "provider") && strings.EqualFold(fields[1], "model") {
			continue
		}
		provider := strings.TrimSpace(fields[0])
		model := strings.TrimSpace(fields[1])
		ctxCol := strings.TrimSpace(fields[2])
		thinking := strings.TrimSpace(fields[len(fields)-2])
		if provider == "" || model == "" {
			continue
		}
		id := provider + "/" + model
		if base, _, ok := splitPiModelThinking(id); ok {
			id = base
		}
		if !modelNameRe.MatchString(id) || seen[id] {
			continue
		}
		seen[id] = true
		note := provider
		if ctxCol != "" && ctxCol != "-" {
			note += " · " + ctxCol
		}
		effs := []string{}
		if strings.EqualFold(thinking, "yes") || strings.EqualFold(thinking, "true") {
			effs = append([]string(nil), piEfforts...)
		}
		out = append(out, ModelOpt{
			ID:      id,
			Label:   model,
			Note:    note,
			Efforts: effs,
		})
	}
	return out
}

func readPiSettings(home string) (defModel, defEffort string) {
	root := envOr("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	b, err := os.ReadFile(filepath.Join(root, "settings.json"))
	if err != nil {
		return "", ""
	}
	var cfg struct {
		DefaultProvider      string `json:"defaultProvider"`
		DefaultModel         string `json:"defaultModel"`
		DefaultThinkingLevel string `json:"defaultThinkingLevel"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return "", ""
	}
	m := strings.TrimSpace(cfg.DefaultModel)
	p := strings.TrimSpace(cfg.DefaultProvider)
	eff := strings.TrimSpace(cfg.DefaultThinkingLevel)
	if m != "" {
		if base, suf, ok := splitPiModelThinking(m); ok {
			m = base
			if eff == "" {
				eff = suf
			}
		}
		if !strings.Contains(m, "/") && p != "" {
			m = p + "/" + m
		}
	}
	return m, eff
}

func (s *Server) piModels(ctx context.Context, info *ModelInfo) {
	info.Efforts = append([]string(nil), piEfforts...)
	info.Default, info.DefaultEffort = readPiSettings(s.home)

	bin := findBin("pi", s.home)
	if bin == "" {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, bin, "--list-models", "--offline")
	if d := darwinSafeSubprocessDir(""); d != "" {
		cmd.Dir = d
	}
	cmd.Env = append(piEnv(os.Environ()), "NO_COLOR=1")
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return
	}
	models := parsePiModels(string(out))
	if len(models) == 0 {
		return
	}
	info.Models = models
	if info.Default != "" {
		for _, m := range models {
			if m.ID == info.Default {
				info.Efforts = append([]string{}, m.Efforts...)
				break
			}
		}
	}
}

func normalizeOmpModelEfforts(thinking []string) []string {
	have := map[string]bool{}
	var extras []string
	for _, e := range thinking {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" || have[e] {
			continue
		}
		have[e] = true
		known := false
		for _, k := range ompEfforts {
			if k == e {
				known = true
				break
			}
		}
		if !known {
			extras = append(extras, e)
		}
	}
	if len(have) == 0 {
		return []string{}
	}
	// Reasoning models accept "off", their declared thinking levels, and "auto".
	have["off"] = true
	have["auto"] = true
	out := make([]string, 0, len(have))
	for _, k := range ompEfforts {
		if have[k] {
			out = append(out, k)
		}
	}
	out = append(out, extras...)
	return out
}

// parseOmpModels parses `omp models --json` stdout into Collie's ModelOpt list.
func parseOmpModels(raw []byte) []ModelOpt {
	var env struct {
		Models []struct {
			Provider  string   `json:"provider"`
			ID        string   `json:"id"`
			Selector  string   `json:"selector"`
			Name      string   `json:"name"`
			Reasoning bool     `json:"reasoning"`
			Thinking  []string `json:"thinking"`
		} `json:"models"`
	}
	if json.Unmarshal(raw, &env) != nil {
		// Fall back to the first JSON object if a banner preceded stdout.
		if idx := strings.IndexByte(string(raw), '{'); idx >= 0 {
			if json.Unmarshal(raw[idx:], &env) != nil {
				return nil
			}
		} else {
			return nil
		}
	}
	seen := map[string]bool{}
	out := make([]ModelOpt, 0, len(env.Models))
	for _, m := range env.Models {
		id := strings.TrimSpace(m.Selector)
		if id == "" {
			p := strings.TrimSpace(m.Provider)
			mid := strings.TrimSpace(m.ID)
			if p != "" && mid != "" && !strings.Contains(mid, "/") {
				id = p + "/" + mid
			} else {
				id = mid
			}
		}
		if base, _, ok := splitPiModelThinking(id); ok {
			id = base
		}
		if id == "" || !modelNameRe.MatchString(id) || seen[id] {
			continue
		}
		seen[id] = true
		effs := []string{}
		if m.Reasoning && len(m.Thinking) > 0 {
			effs = normalizeOmpModelEfforts(m.Thinking)
		}
		out = append(out, ModelOpt{
			ID:      id,
			Label:   orStr(strings.TrimSpace(m.Name), strings.TrimSpace(m.ID)),
			Note:    strings.TrimSpace(m.Provider),
			Efforts: effs,
		})
	}
	return out
}

// parseOmpConfig extracts `modelRoles.default` (stripping optional `:effort`)
// and top-level `defaultThinkingLevel` from `~/.omp/agent/config.yml`.
func parseOmpConfig(raw string) (defModel, defEffort string) {
	cleanYAMLVal := func(v string) string {
		v = strings.TrimSpace(v)
		if v == "" {
			return ""
		}
		if (strings.HasPrefix(v, "\"") && strings.HasSuffix(v, "\"")) ||
			(strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'")) {
			if len(v) >= 2 {
				return strings.TrimSpace(v[1 : len(v)-1])
			}
		}
		if idx := strings.Index(v, " #"); idx >= 0 {
			v = v[:idx]
		}
		return strings.TrimSpace(v)
	}
	inRoles := false
	roleEffort := ""
	topEffort := ""
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
		if !indented {
			inRoles = false
			k, v, ok := strings.Cut(trimmed, ":")
			if !ok {
				continue
			}
			key := strings.TrimSpace(k)
			val := cleanYAMLVal(v)
			switch key {
			case "modelRoles":
				if val == "" {
					inRoles = true
				}
			case "defaultThinkingLevel":
				topEffort = val
			}
			continue
		}
		if inRoles {
			k, v, ok := strings.Cut(trimmed, ":")
			if !ok {
				continue
			}
			if strings.TrimSpace(k) == "default" {
				val := cleanYAMLVal(v)
				if val != "" {
					if base, suf, has := splitPiModelThinking(val); has {
						defModel = base
						roleEffort = suf
					} else {
						defModel = val
					}
				}
			}
		}
	}
	defEffort = orStr(roleEffort, topEffort)
	return defModel, defEffort
}

func readOmpConfig(home string) (defModel, defEffort string) {
	var paths []string
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		paths = append(paths, filepath.Join(dir, "config.yml"))
	}
	paths = append(paths, filepath.Join(home, ".omp", "agent", "config.yml"))
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil {
			return parseOmpConfig(string(b))
		}
	}
	return "", ""
}

func (s *Server) ompModels(ctx context.Context, info *ModelInfo) {
	info.Efforts = append([]string(nil), ompEfforts...)
	info.Default, info.DefaultEffort = readOmpConfig(s.home)

	bin := findBin("omp", s.home)
	if bin == "" {
		return
	}
	octx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(octx, bin, "models", "--json")
	if d := darwinSafeSubprocessDir(""); d != "" {
		cmd.Dir = d
	}
	cmd.Env = append(ompEnv(os.Environ()), "NO_COLOR=1")
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return
	}
	models := parseOmpModels(out)
	if len(models) == 0 {
		return
	}
	info.Models = models
	if info.Default != "" {
		for _, m := range models {
			if m.ID == info.Default {
				info.Efforts = append([]string{}, m.Efforts...)
				return
			}
		}
	}
	union := map[string]bool{}
	for _, m := range models {
		for _, e := range m.Efforts {
			union[e] = true
		}
	}
	if len(union) > 0 {
		info.Efforts = make([]string, 0, len(union))
		for _, e := range ompEfforts {
			if union[e] {
				info.Efforts = append(info.Efforts, e)
			}
		}
	}
}

// detectInitialSettings probes local agents for a brand-new installation and,
// when `agy models` succeeds, warms modelCache so the first settings/composer
// load does not pay for a second CLI round-trip.
func (s *Server) detectInitialSettings(home string) Settings {
	return resolveDefaultSettings(home, findBin, func(ctx context.Context, bin string) ([]ModelOpt, error) {
		models, err := fetchAgyModelsForHome(ctx, bin, home)
		if err == nil && len(models) > 0 && s != nil {
			info := &ModelInfo{
				Kind:    "agy",
				Models:  append([]ModelOpt(nil), models...),
				Efforts: []string{},
			}
			applyAgyModelCapabilities(info, s.readAgyDefaultModel())
			modelCache.Lock()
			modelCache.m["agy"] = modelMark{at: time.Now(), info: info}
			modelCache.Unlock()
		}
		return models, err
	}, defaultAgyProbeTimeout)
}

// findBin locates an agent's program: PATH, the usual install places, then
// the user's login shell (which knows nvm and friends).
var binCache sync.Map

func findBin(name, home string) string {
	if v, ok := binCache.Load(name); ok {
		return v.(string)
	}
	found := ""
	if p, err := exec.LookPath(name); err == nil {
		found = p
	}
	for _, d := range []string{".local/bin", ".npm-global/bin", ".bun/bin", "bin"} {
		if found == "" && isFile(filepath.Join(home, d, name)) {
			found = filepath.Join(home, d, name)
		}
	}
	for _, d := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
		if found == "" && isFile(filepath.Join(d, name)) {
			found = filepath.Join(d, name)
		}
	}
	if found == "" {
		sh := os.Getenv("SHELL")
		if sh == "" {
			sh = "/bin/bash"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		cmd := exec.CommandContext(ctx, sh, "-lic", "command -v "+name)
		if d := darwinSafeSubprocessDir(home); d != "" {
			cmd.Dir = d
		}
		out, _ := cmd.Output()
		cancel()
		for _, l := range strings.Split(string(out), "\n") {
			if l = strings.TrimSpace(l); filepath.IsAbs(l) && isFile(l) {
				found = l
			}
		}
	}
	if found == "" && name == "codex" {
		found = desktopCodex(home)
	}
	if found != "" {
		binCache.Store(name, found)
	}
	return found
}

// The ChatGPT desktop app bundles Codex without installing it on PATH.
func desktopCodex(home string) string {
	if desktopGOOS != "darwin" {
		return ""
	}
	return desktopCodexInDirs([]string{filepath.Join(home, "Applications"), "/Applications"})
}

func desktopCodexInDirs(appDirs []string) string {
	for _, dir := range appDirs {
		if dir == "" {
			continue
		}
		bundle := filepath.Join(dir, "ChatGPT.app")
		path := filepath.Join(bundle, "Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex")
		if tccPermGuard.isDenied(bundle) || tccPermGuard.isDenied(path) {
			continue
		}
		if _, err := tccPermGuard.stat(bundle); err != nil {
			continue
		}
		fi, err := tccPermGuard.stat(path)
		if err != nil || fi.IsDir() {
			continue
		}
		bin, err := exec.LookPath(path)
		if err != nil {
			if isPermError(err) {
				tccPermGuard.markDenied(path, err)
			}
			continue
		}
		if filepath.IsAbs(bin) {
			return bin
		}
	}
	return ""
}
