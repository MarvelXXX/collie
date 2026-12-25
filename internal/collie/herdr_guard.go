package collie

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	herdrLifecycleEnv       = "COLLIE_HERDR_LIFECYCLE"
	collieIsolatedEnv       = "COLLIE_ISOLATED"
	collieExitWithParentEnv = "COLLIE_EXIT_WITH_PARENT"
	collieParentPIDEnv      = "COLLIE_PARENT_PID"
	collieAdoptDBEnv        = "COLLIE_ADOPT_DB"

	defaultHerdrGuardGrace       = 1500 * time.Millisecond
	defaultHerdrGuardKillTimeout = 1500 * time.Millisecond
	defaultHerdrGuardPoll        = 250 * time.Millisecond
	defaultParentWatchPoll       = 250 * time.Millisecond
)

// herdrLifecycleMode controls whether an auto-started `herdr server` detaches
// as a persistent host daemon (production default) or is bound tightly to the
// lifetime of the Collie process that launched it (isolated/test mode).
type herdrLifecycleMode uint8

const (
	herdrLifecyclePersistent herdrLifecycleMode = iota
	herdrLifecycleIsolated
)

func (m herdrLifecycleMode) String() string {
	switch m {
	case herdrLifecycleIsolated:
		return "isolated"
	default:
		return "persistent"
	}
}

type herdrStartRequest struct {
	Socket     string
	CollieHome string
	UserHome   string
	Mode       herdrLifecycleMode
	Tracker    *herdrGuardTracker
}

type herdrDialConfig struct {
	Socket     string
	CollieHome string
	UserHome   string
	Isolated   bool
	Tracker    *herdrGuardTracker
}

type herdrOptions struct {
	CollieHome string
	Isolated   bool
}

var (
	herdrSelfExecutable = os.Executable
	herdrGuardConfigSeq atomic.Uint64
)

func envTruthy(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func envInt(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}

func defaultHerdrSocket(userHome string) string {
	if strings.TrimSpace(userHome) == "" {
		userHome, _ = herdrUserHomeDir()
	}
	if strings.TrimSpace(userHome) == "" {
		return ""
	}
	return filepath.Join(userHome, ".config", "herdr", "herdr.sock")
}

func isPathWithinRoot(path, root string) bool {
	p := canonicalBindingPath(path)
	r := canonicalBindingPath(root)
	if p == "" || r == "" {
		return false
	}
	if p == r {
		return true
	}
	sep := string(os.PathSeparator)
	if !strings.HasSuffix(r, sep) {
		r += sep
	}
	return strings.HasPrefix(p, r)
}

// isTempLikePath reports whether p resides inside an OS or user temporary
// directory (/tmp, /private/tmp, /var/tmp, /dev/shm, macOS /var/folders,
// os.TempDir(), or $TMPDIR). It uses strict directory-boundary matching so
// sibling paths like /tmpfoo are never misclassified.
func isTempLikePath(p string) bool {
	canon := canonicalBindingPath(p)
	if canon == "" {
		return false
	}
	roots := []string{
		"/tmp",
		"/private/tmp",
		"/var/tmp",
		"/private/var/tmp",
		"/dev/shm",
		"/var/folders",
		"/private/var/folders",
	}
	if td := strings.TrimSpace(os.TempDir()); td != "" {
		roots = append(roots, td)
	}
	if td := strings.TrimSpace(herdrGetenv("TMPDIR")); td != "" {
		clean := filepath.Clean(td)
		home, _ := herdrUserHomeDir()
		if clean != "/" && clean != "." && (home == "" || !sameBindingPath(clean, home)) {
			roots = append(roots, clean)
		}
	}
	for _, root := range roots {
		r := canonicalBindingPath(root)
		if r == "" || r == string(os.PathSeparator) {
			continue
		}
		if canon == r {
			return true
		}
		sep := string(os.PathSeparator)
		if !strings.HasSuffix(r, sep) {
			r += sep
		}
		if strings.HasPrefix(canon, r) {
			return true
		}
	}
	return false
}

// resolveHerdrLifecycleMode decides whether an auto-started `herdr server`
// for socket should run in persistent daemon mode or isolated parent-bound
// mode. Real production default sockets (~/.config/herdr/herdr.sock outside
// temporary directories) are unconditionally protected as persistent so
// production herdr-server survives hub restarts and upgrades.
func resolveHerdrLifecycleMode(socket, collieHome, userHome string, isolatedFlag bool) herdrLifecycleMode {
	override := strings.ToLower(strings.TrimSpace(herdrGetenv(herdrLifecycleEnv)))
	switch override {
	case "persistent", "detached":
		return herdrLifecyclePersistent
	}

	defSock := defaultHerdrSocket(userHome)
	if socket == "" || (defSock != "" && sameBindingPath(socket, defSock) && !isTempLikePath(socket)) {
		return herdrLifecyclePersistent
	}

	switch override {
	case "isolated", "ephemeral":
		return herdrLifecycleIsolated
	}
	if isolatedFlag || envTruthy(herdrGetenv(collieIsolatedEnv)) {
		return herdrLifecycleIsolated
	}
	if isTempLikePath(socket) {
		return herdrLifecycleIsolated
	}
	if collieHome != "" && isTempLikePath(collieHome) {
		return herdrLifecycleIsolated
	}
	return herdrLifecyclePersistent
}

// ---------------------------------------------------------------- process tree helpers

type procTreeEntry struct {
	PID  int
	PPID int
	PGID int
}

// parseLinuxProcStat parses one /proc/<pid>/stat line, handling process names
// that contain spaces or parentheses by anchoring on the final ')'.
func parseLinuxProcStat(raw string) (pid, ppid, pgrp int, state byte, ok bool) {
	s := strings.TrimSpace(raw)
	rparen := strings.LastIndexByte(s, ')')
	lparen := strings.IndexByte(s, '(')
	if lparen <= 0 || rparen <= lparen || rparen+2 >= len(s) {
		return 0, 0, 0, 0, false
	}
	p, err := strconv.Atoi(strings.TrimSpace(s[:lparen]))
	if err != nil || p <= 0 {
		return 0, 0, 0, 0, false
	}
	fields := strings.Fields(s[rparen+1:])
	if len(fields) < 3 || len(fields[0]) == 0 {
		return 0, 0, 0, 0, false
	}
	pp, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, 0, 0, false
	}
	pg, err := strconv.Atoi(fields[2])
	if err != nil {
		return 0, 0, 0, 0, false
	}
	return p, pp, pg, fields[0][0], true
}

// parsePSProcTable parses `ps -axo pid=,ppid=,pgid=,stat=` output, skipping
// zombie entries (`Z`) so teardown loops do not spin on already-dead processes.
func parsePSProcTable(raw string) []procTreeEntry {
	lines := strings.Split(raw, "\n")
	out := make([]procTreeEntry, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if len(fields) >= 4 && strings.HasPrefix(strings.ToUpper(fields[3]), "Z") {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		pgid, err3 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil || err3 != nil || pid <= 0 {
			continue
		}
		out = append(out, procTreeEntry{PID: pid, PPID: ppid, PGID: pgid})
	}
	return out
}

var errRootProcessNotFound = errors.New("root process not found")

func descendantsFromTableVerified(rootPID int, entries []procTreeEntry) ([]procTreeEntry, bool) {
	if rootPID <= 1 || len(entries) == 0 {
		return nil, false
	}
	found := false
	for _, e := range entries {
		if e.PID == rootPID {
			found = true
			break
		}
	}
	if !found {
		return nil, false
	}
	return descendantsFromTable(rootPID, entries), true
}

func descendantsFromTable(rootPID int, entries []procTreeEntry) []procTreeEntry {
	if rootPID <= 1 || len(entries) == 0 {
		return nil
	}
	byParent := make(map[int][]procTreeEntry, len(entries))
	for _, e := range entries {
		if e.PID <= 1 || e.PID == rootPID {
			continue
		}
		byParent[e.PPID] = append(byParent[e.PPID], e)
	}
	seen := map[int]bool{rootPID: true}
	var out []procTreeEntry
	queue := []int{rootPID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range byParent[cur] {
			if seen[ch.PID] {
				continue
			}
			seen[ch.PID] = true
			out = append(out, ch)
			queue = append(queue, ch.PID)
		}
	}
	return out
}

// ---------------------------------------------------------------- isolated herdr config & env

func withEnvOverrides(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return append([]string(nil), base...)
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, replace := overrides[k]; replace {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		if v == "" {
			continue
		}
		out = append(out, k+"="+v)
	}
	return out
}

// ensureIsolatedHerdrConfig writes a minimal temporary herdr config with
// `resume_agents_on_restore = false` alongside socket so an isolated herdr
// server never auto-resumes production agent sessions from host state.
func ensureIsolatedHerdrConfig(socket string) string {
	if strings.TrimSpace(herdrGetenv("HERDR_CONFIG_PATH")) != "" {
		return ""
	}
	dir := filepath.Dir(strings.TrimSpace(socket))
	if dir == "" || dir == "." {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	seq := herdrGuardConfigSeq.Add(1)
	cfgPath := filepath.Join(dir, fmt.Sprintf(".collie-isolated-herdr-%d-%d.toml", os.Getpid(), seq))
	body := "# Auto-generated by Collie isolated mode; prevents restoring host agent sessions.\n[session]\nresume_agents_on_restore = false\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		return ""
	}
	return cfgPath
}

func canDialUnixSocket(socket string) bool {
	if strings.TrimSpace(socket) == "" {
		return false
	}
	c, err := net.DialTimeout("unix", socket, 150*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func cleanupGuardArtifacts(socket, configPath string, cleanupSocket bool) {
	if configPath != "" {
		_ = os.Remove(configPath)
	}
	if cleanupSocket && socket != "" && !canDialUnixSocket(socket) {
		_ = os.Remove(socket)
	}
}

// ---------------------------------------------------------------- managed isolated guard handle

type managedHerdrGuard struct {
	cmd           *exec.Cmd
	wPipe         *os.File
	done          chan struct{}
	socket        string
	configPath    string
	cleanupSocket bool
	viaGuard      bool
	grace         time.Duration

	closeOnce sync.Once
}

func (g *managedHerdrGuard) PID() int {
	if g == nil {
		return 0
	}
	return cmdPid(g.cmd)
}

func (g *managedHerdrGuard) Alive() bool {
	if g == nil {
		return false
	}
	select {
	case <-g.done:
		return false
	default:
		return true
	}
}

// Close deterministically stops the supervised isolated herdr server (and its
// entire descendant process tree) and waits for cleanup to finish.
func (g *managedHerdrGuard) Close() error {
	if g == nil {
		return nil
	}
	g.closeOnce.Do(func() {
		// Closing wPipe immediately delivers EOF to the guard process on both
		// Linux and macOS, triggering its graceful + descendant-tree teardown.
		if g.wPipe != nil {
			_ = g.wPipe.Close()
		}
		pid := g.PID()
		if g.viaGuard {
			if pid > 1 {
				_ = signalProcess(pid, syscall.SIGTERM)
			}
			waitBudget := g.grace + defaultHerdrGuardKillTimeout + time.Second
			if waitBudget < 3*time.Second {
				waitBudget = 3 * time.Second
			}
			select {
			case <-g.done:
			case <-time.After(waitBudget):
				if pid > 1 {
					_ = signalProcessGroup(pid, syscall.SIGKILL)
					_ = signalProcess(pid, syscall.SIGKILL)
				}
				select {
				case <-g.done:
				case <-time.After(500 * time.Millisecond):
				}
			}
		} else if pid > 1 {
			grace := g.grace
			if grace <= 0 {
				grace = defaultHerdrGuardGrace
			}
			teardownDirectChild(pid, g.done, grace, defaultHerdrGuardKillTimeout)
		}
		cleanupGuardArtifacts(g.socket, g.configPath, g.cleanupSocket)
	})
	return nil
}

// herdrGuardTracker owns the isolated herdr guard instance (if any) spawned by
// a single Herdr client so Server/Node shutdown closes only its own isolated
// herdr and never interferes with sibling instances or production herdr-server.
type herdrGuardTracker struct {
	mu     sync.Mutex
	guard  *managedHerdrGuard
	lastAt int64
	closed bool
	guards []*managedHerdrGuard // historical guards to ensure none escape Close()
}

func newHerdrGuardTracker() *herdrGuardTracker {
	return &herdrGuardTracker{}
}

func (t *herdrGuardTracker) allowStart(now int64, cooldown int64) bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	if t.guard != nil && t.guard.Alive() {
		return false
	}
	if cooldown > 0 && now-t.lastAt < cooldown {
		return false
	}
	t.lastAt = now
	return true
}

func (t *herdrGuardTracker) relaxCooldown(cooldown, guard int64) {
	if t == nil || cooldown <= guard {
		return
	}
	floor := time.Now().Unix() - (cooldown - guard)
	t.mu.Lock()
	if t.lastAt > floor {
		t.lastAt = floor
	}
	t.mu.Unlock()
}

func (t *herdrGuardTracker) setGuard(g *managedHerdrGuard) bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		_ = g.Close()
		return false
	}
	t.guard = g
	t.guards = append(t.guards, g)
	t.mu.Unlock()
	return true
}

func (t *herdrGuardTracker) clearIfMatch(g *managedHerdrGuard) {
	if t == nil || g == nil {
		return
	}
	t.mu.Lock()
	if t.guard == g {
		t.guard = nil
	}
	t.mu.Unlock()
}

func (t *herdrGuardTracker) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	t.closed = true
	list := append([]*managedHerdrGuard(nil), t.guards...)
	t.guard = nil
	t.guards = nil
	t.mu.Unlock()
	for _, g := range list {
		_ = g.Close()
	}
	return nil
}

func buildIsolatedHerdrChildEnv(home, socket, configPath string) []string {
	overrides := map[string]string{}
	if strings.TrimSpace(socket) != "" {
		overrides["HERDR_SOCKET_PATH"] = socket
	}
	if strings.TrimSpace(configPath) != "" && strings.TrimSpace(os.Getenv("HERDR_CONFIG_PATH")) == "" {
		overrides["HERDR_CONFIG_PATH"] = configPath
	}
	if codex := desktopCodex(home); codex != "" {
		dirs := append(filepath.SplitList(os.Getenv("PATH")), filepath.Dir(codex))
		overrides["PATH"] = strings.Join(dirs, string(os.PathListSeparator))
	}
	return withEnvOverrides(os.Environ(), overrides)
}

func resolveGuardExecutable() string {
	exe, err := herdrSelfExecutable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return ""
	}
	if strings.HasSuffix(exe, " (deleted)") {
		return ""
	}
	st, err := os.Stat(exe)
	if err != nil || st.IsDir() {
		return ""
	}
	return exe
}

// startManagedIsolatedHerdr starts `herdr server` (or an arbitrary command in
// tests) under the cross-platform parent-death guard (`collie _herdr-guard`).
// If the current process exits normally OR is killed with SIGKILL, the guard
// receives kernel pipe-EOF (and parent-PID watchdog confirmation) and destroys
// the entire herdr process tree (including setsid PTY children).
func startManagedIsolatedHerdr(bin, home, socket string, extraArgs []string, tracker *herdrGuardTracker) (*managedHerdrGuard, error) {
	if socket != "" {
		_ = os.MkdirAll(filepath.Dir(socket), 0o700)
	}
	cfgPath := ensureIsolatedHerdrConfig(socket)
	childArgs := extraArgs
	if len(childArgs) == 0 {
		childArgs = []string{"server"}
	}
	cleanupSock := socket != "" && !sameBindingPath(socket, defaultHerdrSocket(home))

	workDir := home
	if herdrGOOS == "darwin" && strings.TrimSpace(home) != "" {
		safeDir := filepath.Join(filepath.Clean(home), ".collie")
		if os.MkdirAll(safeDir, 0o700) == nil {
			workDir = safeDir
		}
	}
	guardExe := resolveGuardExecutable()
	startFn := herdrStartCmd
	waitFn := herdrWaitCmd
	if guardExe != "" && runtime.GOOS != "windows" {
		rPipe, wPipe, err := os.Pipe()
		if err == nil {
			args := []string{
				"_herdr-guard",
				"--parent-pid", strconv.Itoa(os.Getpid()),
				"--pipe-fd", "3",
				"--dir", workDir,
			}
			if socket != "" {
				args = append(args, "--socket", socket)
			}
			if cfgPath != "" {
				args = append(args, "--config", cfgPath)
			}
			if cleanupSock {
				args = append(args, "--cleanup-socket")
			}
			args = append(args, "--", bin)
			args = append(args, childArgs...)

			cmd := exec.Command(guardExe, args...)
			cmd.Dir = workDir
			cmd.Env = buildIsolatedHerdrChildEnv(home, socket, cfgPath)
			cmd.ExtraFiles = []*os.File{rPipe}
			configureHerdrGuardSysProcAttr(cmd)

			if err := startFn(cmd); err != nil {
				_ = rPipe.Close()
				_ = wPipe.Close()
				cleanupGuardArtifacts("", cfgPath, false)
				return nil, err
			}
			// Parent closes read end immediately so ONLY the guard holds rPipe
			// and ONLY the parent holds wPipe (O_CLOEXEC).
			_ = rPipe.Close()

			g := &managedHerdrGuard{
				cmd:           cmd,
				wPipe:         wPipe,
				done:          make(chan struct{}),
				socket:        socket,
				configPath:    cfgPath,
				cleanupSocket: cleanupSock,
				viaGuard:      true,
				grace:         defaultHerdrGuardGrace,
			}
			if !tracker.setGuard(g) {
				return nil, errors.New("herdr guard tracker already closed")
			}
			go func() {
				_ = waitFn(cmd)
				_ = wPipe.Close()
				close(g.done)
				tracker.clearIfMatch(g)
			}()
			return g, nil
		}
	}

	// Fallback when guard executable cannot be re-execed: launch child directly
	// in its own process group (never systemd-run/Setsid) and register with
	// tracker for deterministic Close() cleanup.
	cmd := exec.Command(bin, childArgs...)
	cmd.Dir = workDir
	cmd.Env = buildIsolatedHerdrChildEnv(home, socket, cfgPath)
	configureHerdrChildSysProcAttr(cmd, false)
	if err := startFn(cmd); err != nil {
		cleanupGuardArtifacts("", cfgPath, false)
		return nil, err
	}
	g := &managedHerdrGuard{
		cmd:           cmd,
		done:          make(chan struct{}),
		socket:        socket,
		configPath:    cfgPath,
		cleanupSocket: cleanupSock,
		viaGuard:      false,
		grace:         defaultHerdrGuardGrace,
	}
	if !tracker.setGuard(g) {
		return nil, errors.New("herdr guard tracker already closed")
	}
	go func() {
		_ = waitFn(cmd)
		close(g.done)
		tracker.clearIfMatch(g)
	}()
	return g, nil
}

// ---------------------------------------------------------------- _herdr-guard supervisor subcommand

// runHerdrGuard implements `collie _herdr-guard`: a lightweight cross-platform
// supervisor that launches an isolated `herdr server` (or test command) and
// guarantees its entire process tree is destroyed whenever the parent process
// exits (normally or via SIGKILL), the inherited lifecycle pipe hits EOF, or
// the guard receives SIGTERM/SIGINT.
func runHerdrGuard(args []string) {
	os.Exit(executeHerdrGuard(args))
}

func executeHerdrGuard(args []string) int {
	fs := flag.NewFlagSet("_herdr-guard", flag.ContinueOnError)
	parentPID := fs.Int("parent-pid", 0, "parent process PID to monitor")
	pipeFD := fs.Int("pipe-fd", 3, "inherited parent lifecycle pipe fd (<=0 disables)")
	socketPath := fs.String("socket", "", "isolated herdr socket path")
	configPath := fs.String("config", "", "temporary isolated herdr config path to remove on exit")
	workDir := fs.String("dir", "", "working directory for child command")
	cleanupSock := fs.Bool("cleanup-socket", false, "remove stale isolated socket on teardown")
	grace := fs.Duration("grace", defaultHerdrGuardGrace, "grace period between SIGTERM and SIGKILL")
	killTimeout := fs.Duration("kill-timeout", defaultHerdrGuardKillTimeout, "maximum wait for SIGKILL tree sweep")
	poll := fs.Duration("poll", defaultHerdrGuardPoll, "parent-PID watchdog poll interval")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fmt.Fprintln(os.Stderr, "_herdr-guard: missing target command after --")
		return 2
	}
	if *grace <= 0 {
		*grace = defaultHerdrGuardGrace
	}
	if *killTimeout <= 0 {
		*killTimeout = defaultHerdrGuardKillTimeout
	}
	if *poll <= 0 {
		*poll = defaultHerdrGuardPoll
	}

	// Lock this goroutine to its OS thread for the entire lifetime of the guard
	// so Linux PR_SET_PDEATHSIG on the direct child can never fire spuriously
	// from an idle Go thread exiting.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	_ = enableChildSubreaper()

	parentGone := make(chan string, 1)
	notifyParentGone := func(reason string) {
		select {
		case parentGone <- reason:
		default:
		}
	}

	var pipeFile *os.File
	if *pipeFD > 2 {
		closeOnExecFD(*pipeFD)
		pipeFile = os.NewFile(uintptr(*pipeFD), "collie-herdr-guard-pipe")
		if pipeFile != nil {
			defer pipeFile.Close()
			go func(f *os.File) {
				buf := make([]byte, 64)
				for {
					_, err := f.Read(buf)
					if err != nil {
						notifyParentGone("parent pipe closed")
						return
					}
				}
			}(pipeFile)
		}
	}

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	directParent := *parentPID > 1 && os.Getppid() == *parentPID
	parentPGID := 0
	if *parentPID > 1 {
		parentPGID = getProcessGroup(*parentPID)
		go func(ppid int, direct bool, interval time.Duration) {
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-stopWatch:
					return
				case <-ticker.C:
					if (direct && os.Getppid() != ppid) || !processAlive(ppid) {
						notifyParentGone(fmt.Sprintf("parent pid %d exited", ppid))
						return
					}
				}
			}
		}(*parentPID, directParent, *poll)
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	// Fast-abort before spawning the child if the parent already died during startup.
	if *parentPID > 1 && ((directParent && os.Getppid() != *parentPID) || !processAlive(*parentPID)) {
		cleanupGuardArtifacts(*socketPath, *configPath, *cleanupSock)
		return 0
	}
	select {
	case <-parentGone:
		cleanupGuardArtifacts(*socketPath, *configPath, *cleanupSock)
		return 0
	case <-sigCh:
		cleanupGuardArtifacts(*socketPath, *configPath, *cleanupSock)
		return 0
	default:
	}

	child := exec.Command(cmdArgs[0], cmdArgs[1:]...)
	if strings.TrimSpace(*workDir) != "" {
		child.Dir = *workDir
	}
	envOverrides := map[string]string{}
	if strings.TrimSpace(*socketPath) != "" {
		envOverrides["HERDR_SOCKET_PATH"] = *socketPath
	}
	if strings.TrimSpace(*configPath) != "" && strings.TrimSpace(os.Getenv("HERDR_CONFIG_PATH")) == "" {
		envOverrides["HERDR_CONFIG_PATH"] = *configPath
	}
	child.Env = withEnvOverrides(os.Environ(), envOverrides)
	configureHerdrChildSysProcAttr(child, true)

	if err := child.Start(); err != nil {
		log.Printf("isolated herdr guard: start %s: %v", cmdArgs[0], err)
		cleanupGuardArtifacts(*socketPath, *configPath, *cleanupSock)
		return 1
	}

	childPID := cmdPid(child)
	childDone := make(chan error, 1)
	go func() {
		childDone <- child.Wait()
	}()

	var exitCode int
	select {
	case err := <-childDone:
		// Child exited on its own; still sweep any orphaned descendants left
		// behind by PTY panes or background jobs.
		teardownGuardTree(childPID, *parentPID, parentPGID, nil, *grace, *killTimeout)
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && ee.ExitCode() >= 0 {
				exitCode = ee.ExitCode()
			} else {
				exitCode = 1
			}
		}
	case <-parentGone:
		teardownGuardTree(childPID, *parentPID, parentPGID, childDone, *grace, *killTimeout)
	case <-sigCh:
		teardownGuardTree(childPID, *parentPID, parentPGID, childDone, *grace, *killTimeout)
	}

	cleanupGuardArtifacts(*socketPath, *configPath, *cleanupSock)
	return exitCode
}

// teardownGuardTree destroys the direct supervised child and every descendant
// process (including setsid PTY children and grandchildren). On Linux,
// PR_SET_CHILD_SUBREAPER reparents every escaped descendant back to this guard;
// on macOS, snapshotting the process tree via `ps` before signaling the child
// captures detached grandchildren before they can reparent to PID 1.
func teardownGuardTree(childPID, parentPID, parentPGID int, childDone <-chan error, grace, killTimeout time.Duration) {
	selfPID := os.Getpid()
	selfPGID := getProcessGroup(selfPID)
	safePID := func(pid int) bool {
		return pid > 1 && pid != selfPID && pid != parentPID
	}
	safePGID := func(pgid int) bool {
		return pgid > 1 && pgid != selfPGID && (parentPGID <= 1 || pgid != parentPGID)
	}

	knownPIDs := map[int]bool{}
	knownPGIDs := map[int]bool{}
	recordTree := func() []procTreeEntry {
		if safePID(childPID) {
			knownPIDs[childPID] = true
		}
		if safePGID(childPID) {
			knownPGIDs[childPID] = true
		}
		desc := listDescendantProcs(selfPID)
		for _, p := range desc {
			if safePID(p.PID) {
				knownPIDs[p.PID] = true
			}
			if safePGID(p.PGID) {
				knownPGIDs[p.PGID] = true
			}
		}
		return desc
	}

	// Phase 1: Snapshot full tree BEFORE sending SIGTERM so detached PTY/setsid
	// descendants are captured while their parent chain is still intact.
	recordTree()

	childExited := childDone == nil
	checkChildDone := func() bool {
		if childExited {
			return true
		}
		select {
		case <-childDone:
			childExited = true
			return true
		default:
			return false
		}
	}

	anyAlive := func() bool {
		done := checkChildDone()
		if done {
			reapOrphanZombies()
		}
		if len(recordTree()) > 0 {
			return true
		}
		for pid := range knownPIDs {
			if !safePID(pid) {
				continue
			}
			if pid == childPID && done {
				continue
			}
			if processAlive(pid) {
				return true
			}
		}
		return !done
	}

	// Phase 2: Graceful SIGTERM to the child's process group and every known
	// descendant process group / PID.
	if safePGID(childPID) {
		_ = signalProcessGroup(childPID, syscall.SIGTERM)
	}
	if safePID(childPID) {
		_ = signalProcess(childPID, syscall.SIGTERM)
	}
	for pgid := range knownPGIDs {
		if pgid != childPID && safePGID(pgid) {
			_ = signalProcessGroup(pgid, syscall.SIGTERM)
		}
	}
	for pid := range knownPIDs {
		if pid != childPID && safePID(pid) {
			_ = signalProcess(pid, syscall.SIGTERM)
		}
	}

	graceDeadline := time.Now().Add(grace)
	for time.Now().Before(graceDeadline) {
		if !anyAlive() {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}

	// Phase 3: Forceful SIGKILL sweep until zero descendants remain or bounded
	// deadline expires. Re-scanning catches any process forked during SIGTERM
	// or reparented under Linux PR_SET_CHILD_SUBREAPER.
	killDeadline := time.Now().Add(killTimeout)
	for {
		desc := recordTree()
		aliveCount := 0
		for pgid := range knownPGIDs {
			if safePGID(pgid) {
				_ = signalProcessGroup(pgid, syscall.SIGKILL)
			}
		}
		for _, p := range desc {
			if safePGID(p.PGID) {
				_ = signalProcessGroup(p.PGID, syscall.SIGKILL)
			}
			if safePID(p.PID) {
				_ = signalProcess(p.PID, syscall.SIGKILL)
				aliveCount++
			}
		}
		for pid := range knownPIDs {
			if !safePID(pid) || (pid == childPID && childExited) {
				continue
			}
			if processAlive(pid) {
				_ = signalProcess(pid, syscall.SIGKILL)
				aliveCount++
			}
		}
		if checkChildDone() {
			reapOrphanZombies()
		}
		if aliveCount == 0 && childExited {
			return
		}
		if !time.Now().Before(killDeadline) {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func teardownDirectChild(childPID int, done <-chan struct{}, grace, killTimeout time.Duration) {
	if childPID <= 1 {
		return
	}
	selfPID := os.Getpid()
	selfPGID := getProcessGroup(selfPID)
	safePID := func(pid int) bool { return pid > 1 && pid != selfPID }
	safePGID := func(pgid int) bool { return pgid > 1 && pgid != selfPGID }

	knownPIDs := map[int]bool{childPID: true}
	knownPGIDs := map[int]bool{}
	if safePGID(childPID) {
		knownPGIDs[childPID] = true
	}
	collect := func() []procTreeEntry {
		desc := listDescendantProcs(childPID)
		for _, p := range desc {
			if safePID(p.PID) {
				knownPIDs[p.PID] = true
			}
			if safePGID(p.PGID) {
				knownPGIDs[p.PGID] = true
			}
		}
		return desc
	}
	collect()

	if safePGID(childPID) {
		_ = signalProcessGroup(childPID, syscall.SIGTERM)
	}
	if safePID(childPID) {
		_ = signalProcess(childPID, syscall.SIGTERM)
	}
	for pgid := range knownPGIDs {
		if pgid != childPID && safePGID(pgid) {
			_ = signalProcessGroup(pgid, syscall.SIGTERM)
		}
	}
	for pid := range knownPIDs {
		if pid != childPID && safePID(pid) {
			_ = signalProcess(pid, syscall.SIGTERM)
		}
	}

	select {
	case <-done:
		if len(collect()) == 0 {
			return
		}
	case <-time.After(grace):
	}

	killDeadline := time.Now().Add(killTimeout)
	for {
		desc := collect()
		alive := false
		for pgid := range knownPGIDs {
			if safePGID(pgid) {
				_ = signalProcessGroup(pgid, syscall.SIGKILL)
			}
		}
		for _, p := range desc {
			if safePID(p.PID) {
				_ = signalProcess(p.PID, syscall.SIGKILL)
				alive = true
			}
		}
		for pid := range knownPIDs {
			if safePID(pid) && processAlive(pid) {
				_ = signalProcess(pid, syscall.SIGKILL)
				alive = true
			}
		}
		select {
		case <-done:
			if !alive {
				return
			}
		default:
			alive = true
		}
		if !alive || !time.Now().Before(killDeadline) {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
}

// watchParentPID monitors parentPID and calls cancel as soon as that parent
// process disappears (either reparented away from direct parent or ESRCH).
// Used by `collie serve/node --exit-with-parent` and `--parent-pid`.
func watchParentPID(ctx context.Context, parentPID int, cancel context.CancelFunc) {
	watchParentPIDInterval(ctx, parentPID, defaultParentWatchPoll, cancel)
}

func watchParentPIDInterval(ctx context.Context, parentPID int, interval time.Duration, cancel context.CancelFunc) {
	if parentPID <= 1 || cancel == nil {
		return
	}
	if interval <= 0 {
		interval = defaultParentWatchPoll
	}
	directParent := os.Getppid() == parentPID
	checkDead := func() bool {
		if directParent && os.Getppid() != parentPID {
			return true
		}
		return !processAlive(parentPID)
	}
	if checkDead() {
		log.Printf("collie: parent pid %d exited; shutting down", parentPID)
		cancel()
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if checkDead() {
				log.Printf("collie: parent pid %d exited; shutting down", parentPID)
				cancel()
				return
			}
		}
	}
}
