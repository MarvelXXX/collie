// Package nodetest provides a hardened runner for Node.js frontend unit tests.
// Every spawned node process receives a strict V8 old-space memory cap, a
// bounded execution timeout with Unix process-group kill (leaving zero orphan
// processes), and a preloaded safety guard (--require scripts/node-test-guard.cjs)
// that prevents circular fake-DOM AssertionError/util.inspect memory blowups.
package nodetest

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// DefaultMaxOldSpaceMB caps V8 old-space heap size for Node test processes.
	// Plenty for every frontend VM test while preventing multi-GiB runaway OOM.
	DefaultMaxOldSpaceMB = 1024

	// DefaultTimeout bounds any single Node test invocation.
	DefaultTimeout = 60 * time.Second

	// DefaultWaitDelay bounds I/O drain after a timed-out process group is killed.
	DefaultWaitDelay = 3 * time.Second
)

// Options customizes a single caged Node invocation.
type Options struct {
	// Dir sets cmd.Dir when non-empty.
	Dir string
	// Timeout overrides DefaultTimeout when > 0.
	Timeout time.Duration
	// MaxOldSpaceMB overrides DefaultMaxOldSpaceMB when > 0.
	MaxOldSpaceMB int
	// Env appends extra KEY=VALUE pairs on top of os.Environ().
	Env []string
	// StdoutOnly captures stdout via cmd.Output instead of cmd.CombinedOutput.
	StdoutOnly bool
	// SkipGuard disables --require scripts/node-test-guard.cjs (for meta-tests only).
	SkipGuard bool
}

// LookPath locates the node executable or skips the test when unavailable.
func LookPath(t testing.TB) string {
	t.Helper()
	bin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	return bin
}

// GuardPath returns the absolute path to scripts/node-test-guard.cjs.
func GuardPath() (string, error) {
	if _, file, _, ok := runtime.Caller(0); ok && file != "" {
		candidate := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "scripts", "node-test-guard.cjs"))
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate, nil
		}
	}
	wd, err := os.Getwd()
	if err == nil {
		dir := wd
		for i := 0; i < 6; i++ {
			candidate := filepath.Join(dir, "scripts", "node-test-guard.cjs")
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", fmt.Errorf("scripts/node-test-guard.cjs not found")
}

// WithNodeMemoryLimitEnv returns an environment slice with NODE_OPTIONS
// containing --max-old-space-size=<maxOldSpaceMB> appended last so it takes
// precedence over any pre-existing setting without discarding unrelated flags.
func WithNodeMemoryLimitEnv(baseEnv []string, maxOldSpaceMB int) []string {
	if maxOldSpaceMB <= 0 {
		maxOldSpaceMB = DefaultMaxOldSpaceMB
	}
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	flag := "--max-old-space-size=" + strconv.Itoa(maxOldSpaceMB)
	out := make([]string, 0, len(baseEnv)+1)
	var existing string
	for _, kv := range baseEnv {
		if strings.HasPrefix(kv, "NODE_OPTIONS=") {
			v := strings.TrimSpace(strings.TrimPrefix(kv, "NODE_OPTIONS="))
			if v != "" {
				if existing != "" {
					existing += " "
				}
				existing += v
			}
			continue
		}
		out = append(out, kv)
	}
	if existing != "" {
		out = append(out, "NODE_OPTIONS="+existing+" "+flag)
	} else {
		out = append(out, "NODE_OPTIONS="+flag)
	}
	return out
}

// Process represents a running caged Node process started via Start.
type Process struct {
	Cmd    *exec.Cmd
	PID    int
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

// Close terminates the caged process group (if still running) and waits for exit.
func (p *Process) Close() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		if p.Stdin != nil {
			_ = p.Stdin.Close()
		}
		if p.cancel != nil {
			p.cancel()
		}
		if p.Cmd != nil && p.Cmd.Process != nil {
			_ = p.Cmd.Wait()
		}
	})
}

// Start launches a long-lived node process under the same memory, timeout,
// process-group, and safety-guard cage as Run, returning its live PID and pipes.
// Cleanup is registered on t so no orphan process can outlive the test.
func Start(t testing.TB, opts Options, nodeArgs ...string) *Process {
	t.Helper()
	nodeBin := LookPath(t)

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxMB := opts.MaxOldSpaceMB
	if maxMB <= 0 {
		maxMB = DefaultMaxOldSpaceMB
	}

	fullArgs := make([]string, 0, len(nodeArgs)+2)
	if !opts.SkipGuard {
		guardPath, err := GuardPath()
		if err != nil {
			t.Fatalf("nodetest: %v", err)
		}
		fullArgs = append(fullArgs, "--require", guardPath)
	}
	fullArgs = append(fullArgs, nodeArgs...)

	parent := t.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, timeout)

	cmd := exec.CommandContext(ctx, nodeBin, fullArgs...)
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	baseEnv := os.Environ()
	if len(opts.Env) > 0 {
		baseEnv = append(baseEnv, opts.Env...)
	}
	cmd.Env = WithNodeMemoryLimitEnv(baseEnv, maxMB)
	configureProcGroup(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatalf("nodetest: StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		t.Fatalf("nodetest: StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cancel()
		t.Fatalf("nodetest: Start: %v", err)
	}
	proc := &Process{
		Cmd:    cmd,
		PID:    cmd.Process.Pid,
		Stdin:  stdin,
		Stdout: stdout,
		cancel: cancel,
	}
	t.Cleanup(proc.Close)
	return proc
}

// Run executes node under the memory/timeout/process-group/guard cage.
func Run(t testing.TB, opts Options, nodeArgs ...string) ([]byte, error) {
	t.Helper()
	nodeBin := LookPath(t)

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxMB := opts.MaxOldSpaceMB
	if maxMB <= 0 {
		maxMB = DefaultMaxOldSpaceMB
	}

	fullArgs := make([]string, 0, len(nodeArgs)+2)
	if !opts.SkipGuard {
		guardPath, err := GuardPath()
		if err != nil {
			t.Fatalf("nodetest: %v", err)
		}
		fullArgs = append(fullArgs, "--require", guardPath)
	}
	fullArgs = append(fullArgs, nodeArgs...)

	parent := t.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, nodeBin, fullArgs...)
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	baseEnv := os.Environ()
	if len(opts.Env) > 0 {
		baseEnv = append(baseEnv, opts.Env...)
	}
	cmd.Env = WithNodeMemoryLimitEnv(baseEnv, maxMB)
	configureProcGroup(cmd)

	var (
		out []byte
		err error
	)
	if opts.StdoutOnly {
		out, err = cmd.Output()
	} else {
		out, err = cmd.CombinedOutput()
	}
	if err != nil && ctx.Err() == context.DeadlineExceeded {
		return out, fmt.Errorf("node test timed out after %s: %w", timeout, err)
	}
	return out, err
}

// RunScript runs `node -e <script> [args...]` inside the test cage.
func RunScript(t testing.TB, dir, script string, args ...string) ([]byte, error) {
	t.Helper()
	nodeArgs := make([]string, 0, 2+len(args))
	nodeArgs = append(nodeArgs, "-e", script)
	nodeArgs = append(nodeArgs, args...)
	return Run(t, Options{Dir: dir}, nodeArgs...)
}

// RunScriptOutput runs `node -e <script> [args...]` and returns stdout only.
func RunScriptOutput(t testing.TB, dir, script string, args ...string) ([]byte, error) {
	t.Helper()
	nodeArgs := make([]string, 0, 2+len(args))
	nodeArgs = append(nodeArgs, "-e", script)
	nodeArgs = append(nodeArgs, args...)
	return Run(t, Options{Dir: dir, StdoutOnly: true}, nodeArgs...)
}

// RunFile runs `node <filePath> [args...]` inside the test cage.
func RunFile(t testing.TB, dir, filePath string, args ...string) ([]byte, error) {
	t.Helper()
	nodeArgs := make([]string, 0, 1+len(args))
	nodeArgs = append(nodeArgs, filePath)
	nodeArgs = append(nodeArgs, args...)
	return Run(t, Options{Dir: dir}, nodeArgs...)
}

// CheckSyntax runs `node --check <filePath>` inside the test cage.
func CheckSyntax(t testing.TB, dir, filePath string) ([]byte, error) {
	t.Helper()
	return Run(t, Options{Dir: dir}, "--check", filePath)
}
