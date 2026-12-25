package collie

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type localPaneWorkState int

const (
	// localPaneWorkQuiet means the local process tree was probed cleanly and
	// confirmed idle, or the pane is remote (where hub-local PID inspection
	// does not apply).
	localPaneWorkQuiet localPaneWorkState = iota
	// localPaneWorkActive means an active descendant job was detected.
	localPaneWorkActive
	// localPaneWorkUncertain means the pane is hub-local, but process
	// inspection failed (RPC error, invalid ShellPID, process-table error, or
	// timeout/cancellation) so shutdown paths must fail closed and not assume
	// quietness.
	localPaneWorkUncertain
)

// probeLocalPaneWork inspects the hub-local PTY shell process tree and returns
// a tri-state result so shutdown paths can refuse to close when local process
// inspection fails or times out, while remote panes retain their existing
// non-applicable semantics.
func (s *Server) probeLocalPaneWork(ctx context.Context, paneID, kind string) localPaneWorkState {
	if !isHubLocalPane(paneID) {
		return localPaneWorkQuiet
	}
	if s == nil || s.herdr == nil {
		return localPaneWorkUncertain
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	info, err := s.herdr.ProcessInfo(probeCtx, paneID)
	if err != nil || info.ShellPID <= 1 || probeCtx.Err() != nil {
		return localPaneWorkUncertain
	}
	descendants, err := listDescendantProcsErr(probeCtx, info.ShellPID)
	if err != nil || probeCtx.Err() != nil {
		return localPaneWorkUncertain
	}
	if len(descendants) == 0 {
		return localPaneWorkQuiet
	}
	args, err := paneProcessArgsErr(probeCtx, descendants)
	if err != nil || probeCtx.Err() != nil {
		return localPaneWorkUncertain
	}
	if s.paneHasWorkDescendantWithMode(info, kind, descendants, args, true) {
		return localPaneWorkActive
	}
	return localPaneWorkQuiet
}

// paneHasLocalWork checks the process tree rooted at the pane's own PTY
// shell. It is a best-effort probe for settlement and watchdog checks.
// Shutdown paths must use probeLocalPaneWork so probe failures are never
// treated as confirmed quietness.
func (s *Server) paneHasLocalWork(ctx context.Context, paneID, kind string) bool {
	return s.probeLocalPaneWork(ctx, paneID, kind) == localPaneWorkActive
}

func paneProcessArgs(ctx context.Context, descendants []procTreeEntry) map[int][]string {
	args, _ := paneProcessArgsErr(ctx, descendants)
	return args
}

// procCmdlineReader reads /proc/<pid>/cmdline on Linux. It is a seam so tests
// can simulate non-ENOENT read failures without spawning special processes.
var procCmdlineReader = func(pid int) ([]byte, error) {
	return os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
}

func paneProcessArgsErr(ctx context.Context, descendants []procTreeEntry) (map[int][]string, error) {
	args := make(map[int][]string, len(descendants))
	if runtime.GOOS == "linux" {
		for _, proc := range descendants {
			if ctx != nil && ctx.Err() != nil {
				return args, ctx.Err()
			}
			raw, err := procCmdlineReader(proc.PID)
			if err != nil {
				// ENOENT means the process exited between the process-table
				// scan and the cmdline read. Any other failure (EACCES/EPERM,
				// hidepid, ...) must surface so probeLocalPaneWork fails
				// closed as uncertain instead of treating a missing argv as
				// an idle tree.
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return args, err
			}
			if len(raw) > 0 {
				args[proc.PID] = strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
			}
		}
		return args, nil
	}
	pids := make([]string, 0, len(descendants))
	for _, proc := range descendants {
		pids = append(pids, strconv.Itoa(proc.PID))
	}
	out, err := exec.CommandContext(ctx, "ps", "-ww", "-p", strings.Join(pids, ","), "-o", "pid=,command=").Output()
	if err != nil {
		return args, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			if pid, err := strconv.Atoi(fields[0]); err == nil {
				args[pid] = fields[1:]
			}
		}
	}
	return args, nil
}

func (s *Server) paneHasWorkDescendant(info PaneProcessInfo, kind string, descendants []procTreeEntry, args map[int][]string) bool {
	return s.paneHasWorkDescendantWithMode(info, kind, descendants, args, false)
}

func (s *Server) paneHasWorkDescendantWithMode(info PaneProcessInfo, kind string, descendants []procTreeEntry, args map[int][]string, liveFS bool) bool {
	parents := make(map[int]int, len(descendants))
	hasChild := make(map[int]bool, len(descendants))
	for _, proc := range descendants {
		parents[proc.PID] = proc.PPID
		hasChild[proc.PPID] = true
	}
	launchers := map[int]bool{}
	addLauncher := func(pid int) {
		for parents[pid] != 0 && !launchers[pid] {
			launchers[pid] = true
			pid = parents[pid]
		}
	}
	addLauncher(info.ForegroundGroupID)

	// A TUI profile can use its own name or the native CLI named by detect_as.
	detectKind := s.resolveTranscriptKind(kind)
	agentNames := agentTitleTokens(kind)
	if detectKind != kind {
		agentNames = append(agentNames, agentTitleTokens(detectKind)...)
	}
	isAgent := func(proc PaneProcess) bool {
		proc.Argv = processArgv(proc)
		return matchesNativeAgentProcess(detectKind, proc) ||
			slices.Contains(agentNames, paneCommandName(proc.Name)) ||
			(len(proc.Argv) > 0 && slices.Contains(agentNames, paneCommandName(proc.Argv[0])))
	}
	agents := map[int]bool{}
	bridgeProviders := map[int]string{}
	for _, proc := range info.ForegroundProcesses {
		if provider, ok := collieBridgeProvider(processArgv(proc)); ok {
			bridgeProviders[proc.PID] = provider
			addLauncher(proc.PID)
		}
		if isAgent(proc) {
			agents[proc.PID] = true
			addLauncher(proc.PID)
		}
	}
	for _, proc := range descendants {
		if provider, ok := collieBridgeProvider(args[proc.PID]); ok {
			bridgeProviders[proc.PID] = provider
			addLauncher(proc.PID)
		}
	}

	// listDescendantProcs visits parents before their children. The launcher
	// chain and idle shells can contain jobs, so keep examining their children.
	acpServers := map[int]string{}
	codexHelpers := map[int]bool{}
	allowedShells := map[int]bool{}
	ignored := map[int]bool{}
	for _, proc := range descendants {
		argv := args[proc.PID]
		if launchers[proc.PID] {
			if provider, ok := bridgeProviders[proc.PPID]; ok {
				acpServers[proc.PID] = provider
			} else if provider, ok := acpServers[proc.PPID]; ok && paneACPServerChild(argv, provider, args[proc.PPID]) {
				acpServers[proc.PID] = provider
			}
			continue
		}
		if len(argv) == 0 {
			continue
		}
		if provider, ok := bridgeProviders[proc.PPID]; ok {
			// Direct child hosted by `collie _bridge <provider>` is the
			// persistent ACP/RPC server; treat it as a launcher so only real
			// background tool processes spawned beneath it count as work.
			launchers[proc.PID] = true
			acpServers[proc.PID] = provider
			continue
		}
		if provider, ok := acpServers[proc.PPID]; ok && paneACPServerChild(argv, provider, args[proc.PPID]) {
			launchers[proc.PID] = true
			acpServers[proc.PID] = provider
			continue
		}
		if launchers[proc.PPID] && paneAgentServiceHost(argv) {
			// Persistent auxiliary host (e.g. file_utils_host / --type=service)
			// stays alive across idle turns, while any tool child beneath it is
			// still inspected as real work.
			launchers[proc.PID] = true
			continue
		}
		if isAgyRelayCmd(argv) {
			if detectKind == "agy" && isAgyRelayArg(argv) && paneAgyRelayUnderAgent(proc.PID, proc.PPID, info.ShellPID, parents, launchers, agents, args) {
				// The agy TUI spawns its built-in bare `agy-relay` protocol sidecar
				// directly beneath itself. Exempt only the relay process itself on
				// that agent-owned chain (stopping at any user shell) and never mark
				// its subtree ignored so child jobs remain visible.
				continue
			}
			// Rejected agy-relay form (extra flags, non-agy kind, user shell,
			// or unrecognized/ignored parent): never fall through to generic
			// helper or ignored-parent exemption.
			return true
		}
		if paneAgentMemorySidecarArgvWithMode(argv, liveFS) {
			if proc.PPID == info.ShellPID || launchers[proc.PPID] || codexHelpers[proc.PPID] || allowedShells[proc.PPID] || ignored[proc.PPID] {
				// Agent-owned persistent MCP bundle (agentmemory/dist/standalone.*).
				// Skip ONLY the sidecar process itself — never add it to ignored
				// even when its parent is ignored — so real background jobs spawned
				// beneath it always remain detected as active work.
				continue
			}
			return true
		}
		if ignored[proc.PPID] || panePersistentHelperWithMode(argv, liveFS) {
			ignored[proc.PID] = true
			continue
		}
		// The foreground group leader can be a shell or an npm wrapper.
		if detectKind == "codex" &&
			((launchers[proc.PPID] && (agents[proc.PPID] || isAgent(PaneProcess{Argv: args[proc.PPID]}))) || codexHelpers[proc.PPID]) &&
			paneCodexHelper(argv) {
			codexHelpers[proc.PID] = true
			continue
		}
		if shellNamesSet[paneCommandName(argv[0])] && (hasChild[proc.PID] || !paneShellRunsCommand(argv[1:])) {
			allowedShells[proc.PID] = true
			continue
		}
		return true
	}
	return false
}

// collieBridgeProvider reports whether argv invokes `collie _bridge <provider>`
// and returns the normalized provider name.
func collieBridgeProvider(argv []string) (string, bool) {
	norm := normalizePaneArgv(argv)
	if len(norm) < 3 {
		return "", false
	}
	cmd := strings.TrimSuffix(paneCommandName(norm[0]), ".exe")
	if cmd != "collie" || norm[1] != "_bridge" {
		return "", false
	}
	provider := strings.ToLower(strings.TrimSpace(norm[2]))
	if provider == "" || strings.HasPrefix(provider, "-") {
		return "", false
	}
	return provider, true
}

// paneACPServerChild reports whether argv launched beneath a bridge's direct
// wrapper process is itself the wrapped ACP/RPC server binary (e.g. a shell or
// node wrapper exec/spawning `cursor-agent ... acp`, `doubao acp serve`,
// `omp ... acp`, `pi --mode rpc`, or a custom `--acp` plugin server).
func paneACPServerChild(argv []string, provider string, parentArgv []string) bool {
	norm := normalizePaneArgv(argv)
	if len(norm) == 0 {
		return false
	}
	cmd := paneCommandName(norm[0])
	if isNonServerUtility(cmd) {
		return false
	}
	for i := 1; i < len(norm); i++ {
		arg := strings.ToLower(norm[i])
		if arg == "acp" || arg == "--acp" || arg == "--mode=rpc" ||
			(arg == "--mode" && i+1 < len(norm) && strings.EqualFold(norm[i+1], "rpc")) {
			return true
		}
	}
	if provider != "" {
		parentNorm := normalizePaneArgv(parentArgv)
		parentCmd := ""
		if len(parentNorm) > 0 {
			parentCmd = paneCommandName(parentNorm[0])
		}
		if shellNamesSet[parentCmd] || isScriptRuntime(parentCmd) {
			want := normalizedToolToken(provider)
			got := normalizedToolToken(norm[0])
			if got == want || got == want+"-agent" || got == want+"-cli" {
				return true
			}
		}
	}
	return false
}

// Codex keeps its stdio Code Mode Host and app-server daemon alive between
// turns. Their children can still run jobs, so skip only the helper processes.
func paneCodexHelper(argv []string) bool {
	norm := normalizePaneArgv(argv)
	if len(norm) == 0 {
		return false
	}
	if paneCommandName(norm[0]) == "codex-code-mode-host" {
		var endpoint string
		switch {
		case len(norm) == 1:
			return true
		case len(norm) == 2 && strings.HasPrefix(norm[1], "--listen="):
			endpoint = strings.TrimPrefix(norm[1], "--listen=")
		case len(norm) == 3 && norm[1] == "--listen":
			endpoint = norm[2]
		default:
			return false
		}
		return endpoint == "grpc+stdio://" || endpoint == "stdio://" || endpoint == "stdio"
	}
	if len(norm) >= 2 && matchesNativeAgentProcess("codex", PaneProcess{Argv: norm}) {
		subIdx := 1
		if first := paneCommandName(norm[0]); first == "node" || first == "nodejs" || first == "bun" || isVersionedCommand(first, "node") {
			script := nodeScriptArg(norm[1:])
			for i := 1; i < len(norm); i++ {
				if norm[i] == script {
					subIdx = i + 1
					break
				}
			}
		}
		if subIdx < len(norm) && strings.EqualFold(norm[subIdx], "app-server") {
			return true
		}
	}
	return false
}

func paneCommandName(arg string) string {
	return strings.ToLower(strings.TrimLeft(filepath.Base(arg), "-"))
}

func isVersionedCommand(cmd, prefix string) bool {
	if !strings.HasPrefix(cmd, prefix) || len(cmd) <= len(prefix) {
		return false
	}
	for _, r := range cmd[len(prefix):] {
		if (r < '0' || r > '9') && r != '.' {
			return false
		}
	}
	return true
}

func unwrapEnvArgv(argv []string) []string {
	for len(argv) > 0 && paneCommandName(argv[0]) == "env" {
		args := argv[1:]
		var next []string
		didSplit := false
		for i := 0; i < len(args); i++ {
			arg := args[i]
			switch {
			case arg == "--":
				next = args[i+1:]
			case arg == "-u" || arg == "--unset" || arg == "-C" || arg == "--chdir":
				i++
				continue
			case (arg == "-S" || arg == "--split-string") && !didSplit:
				if i+1 >= len(args) {
					return nil
				}
				didSplit = true
				args = append(strings.Fields(args[i+1]), args[i+2:]...)
				i = -1
				continue
			case strings.HasPrefix(arg, "-") || strings.Contains(arg, "="):
				continue
			default:
				next = args[i:]
			}
			break
		}
		argv = next
	}
	return argv
}

func normalizePaneArgv(argv []string) []string {
	if len(argv) == 1 {
		// Package runners and CLIs can replace argv[0] with a single title string
		// such as "npm exec @modelcontextprotocol/server-filesystem".
		argv = strings.Fields(argv[0])
	}
	return unwrapEnvArgv(argv)
}

func paneShellRunsCommand(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--rcfile", "--init-file", "-o", "+o", "-O", "+O":
			i++
			continue
		case "--":
			return i+1 < len(args)
		case "--command":
			return true
		}
		if !strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "+") ||
			(strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "c")) {
			return true
		}
	}
	return false
}

func isNonServerUtility(cmd string) bool {
	switch cmd {
	case "cat", "grep", "egrep", "fgrep", "rg", "find", "ls", "rm", "cp", "mv", "echo", "git":
		return true
	}
	return shellNamesSet[cmd]
}

func isScriptRuntime(cmd string) bool {
	switch cmd {
	case "node", "nodejs", "bun", "bunx", "deno", "python", "python3",
		"uv", "uvx", "pipx", "npm", "npx", "pnpm", "pnpx", "yarn",
		"tsx", "ts-node", "docker", "podman":
		return true
	}
	return isVersionedCommand(cmd, "python") || isVersionedCommand(cmd, "node")
}

func normalizedToolToken(arg string) string {
	name := strings.ReplaceAll(paneCommandName(arg), "_", "-")
	name, _, _ = strings.Cut(name, "@")
	switch ext := filepath.Ext(name); ext {
	case ".js", ".mjs", ".cjs", ".py", ".ts", ".exe":
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

func packageNameFromPath(cleanSlashPath string) string {
	for _, root := range []string{"/node_modules/", "/site-packages/"} {
		if idx := strings.LastIndex(cleanSlashPath, root); idx >= 0 {
			parts := strings.Split(cleanSlashPath[idx+len(root):], "/")
			if len(parts) >= 2 && strings.HasPrefix(parts[0], "@") {
				return parts[1]
			}
			if len(parts) >= 1 {
				return parts[0]
			}
		}
	}
	return ""
}

func isMCPName(name string) bool {
	return name == "mcp" || strings.HasPrefix(name, "mcp-") ||
		strings.HasSuffix(name, "-mcp-server") || strings.HasSuffix(name, "-mcp") ||
		strings.HasSuffix(name, "-mcp-helper")
}

func matchesServerSubcommand(args []string, verb string, follow ...string) bool {
	if len(args) == 0 || strings.ToLower(args[0]) != verb {
		return false
	}
	return len(args) == 1 || strings.HasPrefix(args[1], "-") || slices.Contains(follow, strings.ToLower(args[1]))
}

func paneMCPServer(argv []string) bool {
	return paneMCPServerArgv(normalizePaneArgv(argv))
}

func paneMCPServerArgv(argv []string) bool {
	return paneMCPServerArgvWithMode(argv, false)
}

func argsBeforeDoubleDash(args []string) []string {
	if idx := slices.Index(args, "--"); idx >= 0 {
		return args[:idx]
	}
	return args
}

func paneMCPServerArgvWithMode(argv []string, liveFS bool) bool {
	if len(argv) == 0 {
		return false
	}
	cmd := paneCommandName(argv[0])
	if cmd == "codex-code-mode-host" || cmd == "agy-relay" {
		return false
	}
	server := func(arg string) bool {
		// Plugin entry points can launch a persistent server of their own.
		clean := filepath.Clean(arg)
		dir, file := filepath.Split(clean)
		if filepath.Base(dir) == "mcp" {
			stem, ext, _ := strings.Cut(file, ".")
			if (stem == "server" || stem == "launch") && ext != "" {
				return true
			}
		}
		slash := filepath.ToSlash(clean)
		if strings.HasPrefix(arg, "@modelcontextprotocol/") || strings.Contains(slash, "/@modelcontextprotocol/") {
			return true
		}
		if pkg := packageNameFromPath(slash); pkg != "" && isMCPName(normalizedToolToken(pkg)) {
			return true
		}
		return isMCPName(normalizedToolToken(arg))
	}
	if isJSRuntimeCmd(cmd) {
		// Non-script JS execution modes (stdin `-`, `-e`/`--eval`, `-p`/`--print`,
		// `-c`/`--check`, `--test`, `--run`, `--build-snapshot`, REPL, unrecognized
		// flags, etc.) never qualify as a persistent MCP server regardless of any
		// trailing data arguments.
		script := nodeScriptArg(argv[1:])
		if script == "" {
			return false
		}
		lexClean := filepath.Clean(script)
		// The agentmemory standalone bundle is the only helper exempted on a
		// parent-sensitive basis: it requires an absolute entrypoint plus
		// lexical/resolved path agreement. A lexically bundle-shaped argument,
		// including a relative one, must never fall through to generic name or
		// protocol-flag matching, which would ignore the bundle's subtree.
		if isAgentMemoryStandalonePath(lexClean) {
			return isAgentMemoryStandaloneArgWithMode(script, liveFS)
		}
		if cmd == "bun" && (script == "x" || script == "run") {
			// `bun x @modelcontextprotocol/server-*` and package-name runs do not
			// resolve a local entrypoint; the MCP-shaped package token is enough.
			return slices.ContainsFunc(argv[1:], server)
		}
		resolved, ok := resolveJSEntrypointPath(script, liveFS)
		if !ok {
			return false
		}
		// Accept either the lexical shim name (npm/Homebrew/nvm/fnm bin shims
		// keep the launcher path in /proc/<pid>/cmdline while EvalSymlinks
		// resolves to a generic cli.js/index.js target) or the resolved package
		// entrypoint. In live mode an absolute path has already been verified
		// to be a regular file with consistent ".." resolution.
		if server(lexClean) || server(resolved) {
			return true
		}
		// Fall through to the explicit flag/subcommand checks below. Protocol
		// flags such as --mcp identify common Node/Bun MCP servers even for
		// generic entrypoint names (node /path/cli.js --mcp). Relative
		// entrypoints are not FS-verified in live mode because /proc/<pid>/cwd
		// may reflect a post-launch chdir, so lexical naming and explicit
		// protocol flags remain the available evidence.
	} else {
		if paneAgentMemorySidecarArgvWithMode(argv, liveFS) {
			return true
		}
		if server(argv[0]) || (isScriptRuntime(cmd) && slices.ContainsFunc(argv[1:], server)) {
			return true
		}
	}
	if isNonServerUtility(cmd) || len(argv) < 2 {
		return false
	}
	flagArgs := argsBeforeDoubleDash(argv[1:])
	if len(flagArgs) == 0 {
		return false
	}
	switch strings.ToLower(flagArgs[0]) {
	case "mcp-server", "mcp_server", "serve-mcp", "start-mcp-server", "run-mcp-server":
		return true
	}
	if matchesServerSubcommand(flagArgs, "mcp", "serve", "start", "run", "stdio", "server", "gateway") {
		return true
	}
	return slices.Contains(flagArgs, "--mcp") || slices.Contains(flagArgs, "--mcp-server")
}

func isLSPName(arg string) bool {
	name := normalizedToolToken(arg)
	switch name {
	case "gopls", "rust-analyzer", "clangd", "jdtls", "zls", "vtsls", "solargraph",
		"intelephense", "pylsp", "omnisharp", "marksman", "tinymist", "csharp-ls",
		"terraform-ls", "haskell-language-server-wrapper":
		return true
	}
	return strings.HasSuffix(name, "-language-server") || strings.HasSuffix(name, "-languageserver") ||
		strings.HasSuffix(name, "-langserver") || strings.HasSuffix(name, "-lsp") || strings.HasPrefix(name, "lsp-")
}

func isFileUtilsHostArg(arg string) bool {
	return normalizedToolToken(arg) == "file-utils-host"
}

func isJSRuntimeCmd(cmd string) bool {
	return cmd == "node" || cmd == "nodejs" || cmd == "bun" || isVersionedCommand(cmd, "node")
}

// isAgentMemoryStandalonePath reports whether arg ends with the exact three
// path segments "agentmemory/dist/standalone.{mjs,js,cjs}". It preserves exact
// path bytes (no whitespace trimming) so trailing-space filenames never alias.
func isAgentMemoryStandalonePath(arg string) bool {
	if arg == "" || strings.HasSuffix(filepath.ToSlash(arg), "/") {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(arg))
	if clean == "" || clean == "." || clean == "/" {
		return false
	}
	parts := strings.Split(strings.TrimSuffix(clean, "/"), "/")
	if len(parts) < 3 {
		return false
	}
	n := len(parts)
	base := strings.ToLower(parts[n-1])
	if base != "standalone.mjs" && base != "standalone.js" && base != "standalone.cjs" {
		return false
	}
	return strings.EqualFold(parts[n-3], "agentmemory") && strings.EqualFold(parts[n-2], "dist")
}

func pathHasParentTraversal(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// resolveExistingRegularFile resolves absPath via EvalSymlinks and verifies
// that the resolved target currently exists and is a regular file (rejecting
// directories such as folder/index.js packages, deleted/dangling symlinks,
// symlink loops, and non-regular files).
func resolveExistingRegularFile(absPath string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return "", false
	}
	fi, err := os.Stat(resolved)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	return resolved, true
}

// resolveAbsolutePathNoDangling resolves an absolute path and verifies it is
// an existing regular file. In live process inspection ordinary symlinks
// (macOS /tmp -> /private/tmp, Homebrew/nvm/fnm shims, a symlinked home
// directory) are normal and resolve through EvalSymlinks rather than rejecting
// the path; the resolved target must still be an existing regular file, and
// callers additionally compare raw vs cleaned ".." resolution and exact
// agentmemory path segments. Offline classifier tests may use nonexistent
// synthetic paths, so their deepest existing ancestor is resolved to prevent
// parent-symlink spoofing.
func resolveAbsolutePathNoDangling(absPath string, liveFS bool) (string, bool) {
	if liveFS {
		return resolveExistingRegularFile(absPath)
	}
	resolved, err := filepath.EvalSymlinks(absPath)
	if err == nil {
		fi, serr := os.Stat(resolved)
		if serr != nil || !fi.Mode().IsRegular() {
			return "", false
		}
		return resolved, true
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	if _, lerr := os.Lstat(absPath); lerr == nil {
		// Dangling symlink at target itself.
		return "", false
	}
	if pathHasParentTraversal(absPath) {
		return "", false
	}
	cur := absPath
	var tail []string
	for {
		_, lerr := os.Lstat(cur)
		if lerr == nil {
			break
		}
		if !errors.Is(lerr, fs.ErrNotExist) {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
	resolvedPrefix, perr := filepath.EvalSymlinks(cur)
	if perr != nil {
		return "", false
	}
	slices.Reverse(tail)
	return filepath.Join(append([]string{resolvedPrefix}, tail...)...), true
}

// resolveJSEntrypointPath resolves a JS runtime entrypoint while preserving
// exact script argument bytes (never trimming whitespace). When liveFS is true
// (live process probe), absolute paths must resolve to a verified existing
// regular file with lexical/OS agreement on any ".." segments. Relative paths
// are returned lexically without FS verification: /proc/<pid>/cwd reflects the
// current cwd rather than launch-time cwd (a job can call process.chdir), so
// generic helper callers rely on lexical names and explicit protocol flags,
// while the parent-sensitive agentmemory standalone classifier rejects relative
// paths itself via isAgentMemoryStandaloneArgWithMode.
func resolveJSEntrypointPath(script string, liveFS bool) (string, bool) {
	if script == "" || strings.HasSuffix(filepath.ToSlash(script), "/") {
		return "", false
	}
	if filepath.IsAbs(script) {
		if pathHasParentTraversal(script) {
			evalRaw, okRaw := resolveAbsolutePathNoDangling(script, liveFS)
			evalClean, okClean := resolveAbsolutePathNoDangling(filepath.Clean(script), liveFS)
			if !okRaw || !okClean || evalRaw != evalClean {
				return "", false
			}
			return evalClean, true
		}
		return resolveAbsolutePathNoDangling(script, liveFS)
	}
	// Relative entrypoints are returned lexically without FS verification:
	// the live cwd may differ from launch cwd after process.chdir, and the
	// generic helper classifiers match the lexical name/protocol flags. The
	// standalone bundle classifier rejects relative paths before calling this.
	return filepath.Clean(script), true
}

// isAgentMemoryStandaloneArg reports whether arg is the agentmemory standalone
// MCP bundle ("<prefix>/agentmemory/dist/standalone.{mjs,js,cjs}").
func isAgentMemoryStandaloneArg(arg string) bool {
	return isAgentMemoryStandaloneArgWithMode(arg, false)
}

func isAgentMemoryStandaloneArgWithMode(arg string, liveFS bool) bool {
	if !filepath.IsAbs(arg) {
		return false
	}
	resolved, ok := resolveJSEntrypointPath(arg, liveFS)
	if !ok || !filepath.IsAbs(resolved) {
		return false
	}
	if liveFS && !isAgentMemoryStandalonePath(filepath.Clean(arg)) {
		// Post-launch EvalSymlinks alone cannot prove what a non-bundle alias
		// pointed to when the process loaded its script.
		return false
	}
	return isAgentMemoryStandalonePath(resolved)
}

// isAgyRelayCmd reports whether argv invokes the agy-relay binary (with or
// without arguments).
func isAgyRelayCmd(argv []string) bool {
	norm := normalizePaneArgv(argv)
	return len(norm) > 0 && paneCommandName(norm[0]) == "agy-relay"
}

// isAgyRelayArg reports the bare native agy sidecar relay binary (argv0 is
// "agy-relay" or a path ending in it, with no extra command flags/arguments).
// It is a persistent protocol helper spawned by the agy TUI across idle turns.
func isAgyRelayArg(argv []string) bool {
	norm := normalizePaneArgv(argv)
	return len(norm) == 1 && paneCommandName(norm[0]) == "agy-relay"
}

// paneAgyRelayUnderAgent reports whether the agy-relay process at relayPID is
// directly owned by a recognized agy/Antigravity agent on its launcher chain.
// Walking stops immediately at the pane shell, any user shell (e.g. bash -c),
// missing argv, or any non-launcher process so user-launched relay commands
// remain classified as active work. `agents` contains foreground processes
// recognized through the worker kind's agent titles (including custom
// detect_as: agy plugin names), aligning this check with the codex path.
func paneAgyRelayUnderAgent(relayPID, ppid, shellPID int, parents map[int]int, launchers, agents map[int]bool, args map[int][]string) bool {
	pid := ppid
	seen := map[int]bool{relayPID: true}
	for depth := 0; pid > 0 && pid != shellPID && depth < 12; depth++ {
		if seen[pid] {
			break
		}
		seen[pid] = true
		pnorm := normalizePaneArgv(args[pid])
		if len(pnorm) == 0 {
			return false
		}
		if shellNamesSet[paneCommandName(pnorm[0])] {
			return false
		}
		if matchesNativeAgentProcess("agy", PaneProcess{Argv: pnorm}) || agents[pid] {
			return true
		}
		if !launchers[pid] {
			return false
		}
		next, ok := parents[pid]
		if !ok {
			break
		}
		pid = next
	}
	return false
}

// paneAgentMemorySidecarArgv reports an agentmemory standalone stdio MCP bundle
// ("<prefix>/agentmemory/dist/standalone.{mjs,js,cjs}"), either as argv0 or as
// the resolved JS entry point of a Node/Bun runtime (skipping leading runtime
// flags via nodeScriptArg, and never matching data arguments to other scripts
// or syntax checks such as `node --check`).
func paneAgentMemorySidecarArgv(argv []string) bool {
	return paneAgentMemorySidecarArgvWithMode(argv, false)
}

func paneAgentMemorySidecarArgvWithMode(argv []string, liveFS bool) bool {
	norm := normalizePaneArgv(argv)
	if len(norm) == 0 {
		return false
	}
	if isAgentMemoryStandaloneArgWithMode(norm[0], liveFS) {
		return true
	}
	if isJSRuntimeCmd(paneCommandName(norm[0])) {
		if script := nodeScriptArg(norm[1:]); script != "" {
			return isAgentMemoryStandaloneArgWithMode(script, liveFS)
		}
	}
	return false
}

// paneAgentServiceHost reports whether argv starts a persistent agent auxiliary
// host process (such as file_utils_host or an internal --type=service helper)
// that stays alive across idle turns. Callers add matched processes to the
// launcher chain rather than ignoring their subtree so real user commands
// spawned underneath are still detected as active work.
func paneAgentServiceHost(argv []string) bool {
	norm := normalizePaneArgv(argv)
	if len(norm) == 0 {
		return false
	}
	cmd := paneCommandName(norm[0])
	if isNonServerUtility(cmd) {
		return false
	}
	if isFileUtilsHostArg(norm[0]) || (isScriptRuntime(cmd) && slices.ContainsFunc(norm[1:], isFileUtilsHostArg)) {
		return true
	}
	for i := 1; i < len(norm); i++ {
		if norm[i] == "--type=service" ||
			(norm[i] == "--type" && i+1 < len(norm) && norm[i+1] == "service") {
			return true
		}
	}
	return false
}

// panePersistentHelper reports whether argv starts a persistent agent or shell
// infrastructure subtree (MCP server, LSP server, stdio protocol server, or
// shell prompt daemon) that stays alive across idle turns.
func panePersistentHelper(argv []string) bool {
	return panePersistentHelperWithMode(argv, false)
}

func panePersistentHelperWithMode(argv []string, liveFS bool) bool {
	norm := normalizePaneArgv(argv)
	if len(norm) == 0 {
		return false
	}
	cmd := paneCommandName(norm[0])
	if cmd == "codex-code-mode-host" || cmd == "agy-relay" {
		return false
	}
	if isJSRuntimeCmd(cmd) {
		script := nodeScriptArg(norm[1:])
		if script == "" {
			return false
		}
		lexClean := filepath.Clean(script)
		// Bundle-shaped entries stay under the strict standalone classifier,
		// including relative paths; they must not be accepted by the generic
		// LSP/stdio heuristics below.
		if isAgentMemoryStandalonePath(lexClean) {
			return isAgentMemoryStandaloneArgWithMode(script, liveFS)
		}
		if !(cmd == "bun" && (script == "x" || script == "run")) {
			resolved, ok := resolveJSEntrypointPath(script, liveFS)
			if !ok {
				return false
			}
			if paneMCPServerArgvWithMode(norm, liveFS) {
				return true
			}
			// The lexical name covers bin-file shims (typescript-language-server)
			// while the resolved name covers package entrypoints whose basename
			// is generic (cli.mjs/index.js).
			if isLSPName(lexClean) || isLSPName(resolved) {
				return true
			}
			// Explicit stdio protocol flags identify persistent helper servers
			// even when the entrypoint name is generic (node /path/cli.js
			// --stdio). Relative scripts cannot be FS-verified in live mode
			// because /proc/<pid>/cwd may have changed after launch; lexical
			// naming and these explicit flags are the available evidence.
			flagArgs := argsBeforeDoubleDash(norm[1:])
			for i := 0; i < len(flagArgs); i++ {
				if flagArgs[i] == "--stdio" || flagArgs[i] == "--transport=stdio" ||
					(flagArgs[i] == "--transport" && i+1 < len(flagArgs) && flagArgs[i+1] == "stdio") {
					return true
				}
			}
			return false
		}
	}
	if cmd == "gitstatusd" || strings.HasPrefix(cmd, "gitstatusd-") || paneMCPServerArgvWithMode(norm, liveFS) {
		return true
	}
	// Note: the bare `agy-relay` sidecar is deliberately NOT matched here by
	// argv alone; paneHasWorkDescendant exempts it only beneath an agy agent
	// parent (see paneAgyRelayUnderAgent), mirroring the parent-restricted codex
	// helper handling so a plain shell running `agy-relay` stays real work.
	if isLSPName(norm[0]) || ((isScriptRuntime(cmd) || cmd == "java") && slices.ContainsFunc(norm[1:], isLSPName)) {
		return true
	}
	if isNonServerUtility(cmd) || len(norm) < 2 {
		return false
	}
	flagArgs := argsBeforeDoubleDash(norm[1:])
	if len(flagArgs) == 0 {
		return false
	}
	sub := strings.ToLower(flagArgs[0])
	if sub == "lsp-proxy" || ((cmd == "ruff" || cmd == "ty") && sub == "server") ||
		matchesServerSubcommand(flagArgs, "lsp", "stdio", "serve", "start", "run") {
		return true
	}
	for i := 0; i < len(flagArgs); i++ {
		if flagArgs[i] == "--stdio" || flagArgs[i] == "--transport=stdio" ||
			(flagArgs[i] == "--transport" && i+1 < len(flagArgs) && flagArgs[i+1] == "stdio") {
			return true
		}
	}
	return false
}
