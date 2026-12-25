package nodetest

import (
	"bufio"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWithNodeMemoryLimitEnv(t *testing.T) {
	t.Parallel()

	t.Run("injects_default_when_unset", func(t *testing.T) {
		got := WithNodeMemoryLimitEnv([]string{"PATH=/usr/bin"}, 0)
		found := ""
		for _, kv := range got {
			if strings.HasPrefix(kv, "NODE_OPTIONS=") {
				found = kv
			}
		}
		want := "NODE_OPTIONS=--max-old-space-size=1024"
		if found != want {
			t.Fatalf("NODE_OPTIONS = %q, want %q", found, want)
		}
	})

	t.Run("preserves_unrelated_flags_and_appends_cap_last", func(t *testing.T) {
		base := []string{"FOO=bar", "NODE_OPTIONS=--trace-warnings --max-old-space-size=8192"}
		got := WithNodeMemoryLimitEnv(base, 512)
		var nodeOpts []string
		for _, kv := range got {
			if strings.HasPrefix(kv, "NODE_OPTIONS=") {
				nodeOpts = append(nodeOpts, kv)
			}
		}
		if len(nodeOpts) != 1 {
			t.Fatalf("expected 1 NODE_OPTIONS entry, got %v", nodeOpts)
		}
		want := "NODE_OPTIONS=--trace-warnings --max-old-space-size=8192 --max-old-space-size=512"
		if nodeOpts[0] != want {
			t.Fatalf("NODE_OPTIONS = %q, want %q", nodeOpts[0], want)
		}
	})
}

func TestRunAppliesHeapLimitAndGuard(t *testing.T) {
	t.Parallel()
	LookPath(t)

	script := `
const v8 = require("v8");
const util = require("util");
const limitMB = Math.round(v8.getHeapStatistics().heap_size_limit / (1024 * 1024));
const opts = util.inspect.defaultOptions;
console.log(JSON.stringify({
  guard: Boolean(globalThis[Symbol.for("collie.nodeTestGuardInstalled")]),
  limitMB,
  depth: opts.depth,
  maxArrayLength: opts.maxArrayLength,
  maxStringLength: opts.maxStringLength,
  breakLength: opts.breakLength,
  getters: opts.getters,
}));
`
	out, err := Run(t, Options{MaxOldSpaceMB: 256, Timeout: 15 * time.Second}, "-e", script)
	if err != nil {
		t.Fatalf("Run failed: %v\n%s", err, string(out))
	}
	s := strings.TrimSpace(string(out))
	if !strings.Contains(s, `"guard":true`) {
		t.Fatalf("expected preload guard installed, got: %s", s)
	}
	if !strings.Contains(s, `"depth":3`) || !strings.Contains(s, `"maxArrayLength":20`) || !strings.Contains(s, `"maxStringLength":500`) || !strings.Contains(s, `"getters":false`) {
		t.Fatalf("unexpected util.inspect.defaultOptions: %s", s)
	}
	// Verify V8 heap_size_limit reflects --max-old-space-size=256 (V8 adds small young-gen overhead).
	idx := strings.Index(s, `"limitMB":`)
	if idx < 0 {
		t.Fatalf("missing limitMB in %s", s)
	}
	rest := s[idx+len(`"limitMB":`):]
	if comma := strings.IndexByte(rest, ','); comma >= 0 {
		rest = rest[:comma]
	}
	limitMB, err := strconv.Atoi(strings.TrimSpace(rest))
	if err != nil {
		t.Fatalf("parse limitMB %q: %v", rest, err)
	}
	if limitMB <= 0 || limitMB > 512 {
		t.Fatalf("expected heap_size_limit bounded near 256 MiB, got %d MiB", limitMB)
	}
}

func TestStartAppliesHeapLimitGuardAndCleanup(t *testing.T) {
	t.Parallel()
	LookPath(t)

	script := `
const guard = Boolean(globalThis[Symbol.for("collie.nodeTestGuardInstalled")]);
console.log("ready:" + guard);
process.stdin.resume();
`
	proc := Start(t, Options{MaxOldSpaceMB: 256, Timeout: 10 * time.Second}, "-e", script)
	if proc.PID <= 1 {
		t.Fatalf("expected valid PID, got %d", proc.PID)
	}
	line, err := bufio.NewReader(proc.Stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready:true" {
		t.Fatalf("unexpected ready line: %q err=%v", line, err)
	}
	proc.Close()
}
