package collie

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAgentMemoryStandaloneClassifier(t *testing.T) {
	t.Parallel()
	srv := &Server{}

	for _, ext := range []string{".mjs", ".cjs", ".js"} {
		bundle := "/opt/tools/agentmemory/dist/standalone" + ext
		for _, argv := range [][]string{
			{bundle},
			{"node", bundle},
			{"nodejs", bundle},
			{"bun", bundle},
			{"node20", "--no-warnings", bundle},
			{"env", "-u", "DEBUG", "FOO=1", "node", "--enable-source-maps", bundle},
		} {
			if !paneAgentMemorySidecarArgv(argv) {
				t.Errorf("paneAgentMemorySidecarArgv(%q) = false, want true", argv)
			}
			if !paneMCPServer(argv) {
				t.Errorf("paneMCPServer(%q) = false, want true", argv)
			}
			if !panePersistentHelper(argv) {
				t.Errorf("panePersistentHelper(%q) = false, want true", argv)
			}
		}
	}

	bundle := "/opt/tools/agentmemory/dist/standalone.mjs"
	for _, argv := range [][]string{
		{"node", "analyze.js", bundle},
		{"python3", "check.py", bundle},
		{"npm", "run", "build", "--", bundle},
		{"node", "-e", "work()", bundle},
		{"node", "-p", "1", bundle},
		{"node", "-c", bundle},
		{"node", "--check", bundle},
		{"node", "--test", bundle},
		{"node", "--run", "build", bundle},
		{"node", "-", bundle},
		{"node", "", bundle},
		{"node", "--unknown-flag", bundle},
		{"node", "--unknown-opt=1", bundle},
		{"node", "/opt/tools/agentmemory/dist/examples/standalone.js"},
		{"node", "/opt/tools/agentmemory/dist/standalone.ts"},
		{"node", "/opt/tools/agentmemory/dist/standalone.mjs "},
		{"node", "/opt/tools/agentmemory/dist/standalone.mjs/"},
		{"node", "agentmemory/dist/standalone.mjs"},
	} {
		if paneAgentMemorySidecarArgv(argv) {
			t.Errorf("paneAgentMemorySidecarArgv(%q) = true, want false", argv)
		}
		if paneMCPServer(argv) {
			t.Errorf("paneMCPServer(%q) = true, want false", argv)
		}
		if panePersistentHelper(argv) {
			t.Errorf("panePersistentHelper(%q) = true, want false", argv)
		}
	}

	runTree := func(kind string, seq ...[]string) bool {
		var agentArgv []string
		var agentName string
		switch kind {
		case "codex":
			agentArgv, agentName = []string{"/opt/bin/codex"}, "codex"
		case "claude":
			agentArgv, agentName = []string{"/opt/bin/claude"}, "claude"
		default:
			agentArgv, agentName = []string{"/bin/bash"}, "bash"
		}
		info := PaneProcessInfo{
			ShellPID:          10,
			ForegroundGroupID: 20,
		}
		if kind != "bash" {
			info.ForegroundProcesses = []PaneProcess{{PID: 20, Name: agentName, Argv: agentArgv}}
		}
		tree := []procTreeEntry{{PID: 20, PPID: 10, PGID: 20}}
		args := map[int][]string{20: agentArgv}
		parent := 20
		for i, argv := range seq {
			pid := 30 + i*10
			tree = append(tree, procTreeEntry{PID: pid, PPID: parent, PGID: pid})
			args[pid] = argv
			parent = pid
		}
		return srv.paneHasWorkDescendant(info, kind, tree, args)
	}

	cases := []struct {
		name string
		kind string
		seq  [][]string
		work bool
	}{
		{"direct under claude", "claude", [][]string{{"node", bundle}}, false},
		{"child job beneath sidecar", "claude", [][]string{{"node", bundle}, {"go", "test", "./..."}}, true},
		{"under codex app-server", "codex", [][]string{{"codex", "app-server"}, {"node", bundle}}, false},
		{"under codex app-server with child job", "codex", [][]string{{"codex", "app-server"}, {"node", bundle}, {"curl", "https://example.invalid"}}, true},
		{"under ignored mcp parent quiet", "codex", [][]string{{"node", "helper-mcp.js"}, {"node", bundle}}, false},
		{"under ignored mcp parent with child job", "codex", [][]string{{"node", "helper-mcp.js"}, {"node", bundle}, {"go", "test"}}, true},
		{"shell wrapped sidecar with real child", "claude", [][]string{{"sh", "-c", "node " + bundle + "; wait"}, {"node", bundle}, {"go", "test"}}, true},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := runTree(tc.kind, tc.seq...); got != tc.work {
				t.Fatalf("work=%v, want %v", got, tc.work)
			}
		})
	}
}

func TestAgyRelayParentRestrictedClassifier(t *testing.T) {
	t.Parallel()
	srv := &Server{}

	t.Run("bare relay directly under agy agent is idle", func(t *testing.T) {
		t.Parallel()
		info := PaneProcessInfo{
			ShellPID:          10,
			ForegroundGroupID: 20,
			ForegroundProcesses: []PaneProcess{{
				PID:  20,
				Name: "agy",
				Argv: []string{"/opt/agy/bin/agy", "--model", "demo"},
			}},
		}
		tree := []procTreeEntry{
			{PID: 20, PPID: 10, PGID: 20},
			{PID: 30, PPID: 20, PGID: 30},
		}
		args := map[int][]string{
			20: {"/opt/agy/bin/agy", "--model", "demo"},
			30: {"agy-relay"},
		}
		if srv.paneHasWorkDescendant(info, "agy", tree, args) {
			t.Fatal("bare agy-relay directly under agy must be exempted")
		}
	})

	t.Run("bare relay under agy service host launcher chain is idle", func(t *testing.T) {
		t.Parallel()
		info := PaneProcessInfo{
			ShellPID:          10,
			ForegroundGroupID: 20,
			ForegroundProcesses: []PaneProcess{{
				PID:  20,
				Name: "antigravity",
				Argv: []string{"/opt/agy/bin/antigravity"},
			}},
		}
		tree := []procTreeEntry{
			{PID: 20, PPID: 10, PGID: 20},
			{PID: 25, PPID: 20, PGID: 25},
			{PID: 30, PPID: 25, PGID: 30},
		}
		args := map[int][]string{
			20: {"/opt/agy/bin/antigravity"},
			25: {"/opt/agy/bin/host", "--type=service"},
			30: {"agy-relay"},
		}
		if srv.paneHasWorkDescendant(info, "agy", tree, args) {
			t.Fatal("bare agy-relay under agy launcher chain must be exempted")
		}
	})

	t.Run("real child beneath agy-relay still counts as work", func(t *testing.T) {
		t.Parallel()
		info := PaneProcessInfo{
			ShellPID:            10,
			ForegroundGroupID:   20,
			ForegroundProcesses: []PaneProcess{{PID: 20, Name: "agy", Argv: []string{"/opt/agy/bin/agy"}}},
		}
		tree := []procTreeEntry{
			{PID: 20, PPID: 10, PGID: 20},
			{PID: 30, PPID: 20, PGID: 30},
			{PID: 40, PPID: 30, PGID: 40},
		}
		args := map[int][]string{
			20: {"/opt/agy/bin/agy"},
			30: {"agy-relay"},
			40: {"python3", "-m", "pytest", "-q"},
		}
		if !srv.paneHasWorkDescendant(info, "agy", tree, args) {
			t.Fatal("real child spawned beneath agy-relay must count as active work")
		}
	})

	rejectedTrees := []struct {
		name string
		kind string
		info PaneProcessInfo
		tree []procTreeEntry
		args map[int][]string
	}{
		{
			name: "extra flag --export under agy",
			kind: "agy",
			info: PaneProcessInfo{
				ShellPID: 10, ForegroundGroupID: 20,
				ForegroundProcesses: []PaneProcess{{PID: 20, Name: "agy", Argv: []string{"/opt/agy/bin/agy"}}},
			},
			tree: []procTreeEntry{{PID: 20, PPID: 10, PGID: 20}, {PID: 30, PPID: 20, PGID: 30}},
			args: map[int][]string{20: {"/opt/agy/bin/agy"}, 30: {"agy-relay", "--export", "x"}},
		},
		{
			name: "extra flag --stdio under agy",
			kind: "agy",
			info: PaneProcessInfo{
				ShellPID: 10, ForegroundGroupID: 20,
				ForegroundProcesses: []PaneProcess{{PID: 20, Name: "agy", Argv: []string{"/opt/agy/bin/agy"}}},
			},
			tree: []procTreeEntry{{PID: 20, PPID: 10, PGID: 20}, {PID: 30, PPID: 20, PGID: 30}},
			args: map[int][]string{20: {"/opt/agy/bin/agy"}, 30: {"agy-relay", "--stdio"}},
		},
		{
			name: "behind user bash -c under agy",
			kind: "agy",
			info: PaneProcessInfo{
				ShellPID: 10, ForegroundGroupID: 20,
				ForegroundProcesses: []PaneProcess{{PID: 20, Name: "agy", Argv: []string{"/opt/agy/bin/agy"}}},
			},
			tree: []procTreeEntry{
				{PID: 20, PPID: 10, PGID: 20},
				{PID: 25, PPID: 20, PGID: 25},
				{PID: 30, PPID: 25, PGID: 30},
			},
			args: map[int][]string{
				20: {"/opt/agy/bin/agy"},
				25: {"bash", "-c", "agy-relay; wait"},
				30: {"agy-relay"},
			},
		},
		{
			name: "under plain shell without agent ancestor",
			kind: "agy",
			info: PaneProcessInfo{ShellPID: 10, ForegroundGroupID: 20},
			tree: []procTreeEntry{{PID: 20, PPID: 10, PGID: 20}, {PID: 30, PPID: 20, PGID: 30}},
			args: map[int][]string{20: {"/bin/bash"}, 30: {"agy-relay"}},
		},
		{
			name: "directly under pane shell without agent",
			kind: "agy",
			info: PaneProcessInfo{ShellPID: 10},
			tree: []procTreeEntry{{PID: 30, PPID: 10, PGID: 30}},
			args: map[int][]string{30: {"agy-relay"}},
		},
		{
			name: "non-agy worker kind",
			kind: "claude",
			info: PaneProcessInfo{
				ShellPID: 10, ForegroundGroupID: 20,
				ForegroundProcesses: []PaneProcess{{PID: 20, Name: "agy", Argv: []string{"/opt/agy/bin/agy"}}},
			},
			tree: []procTreeEntry{{PID: 20, PPID: 10, PGID: 20}, {PID: 30, PPID: 20, PGID: 30}},
			args: map[int][]string{20: {"/opt/agy/bin/agy"}, 30: {"agy-relay"}},
		},
		{
			name: "under ignored helper parent instead of launcher",
			kind: "agy",
			info: PaneProcessInfo{
				ShellPID: 10, ForegroundGroupID: 20,
				ForegroundProcesses: []PaneProcess{{PID: 20, Name: "agy", Argv: []string{"/opt/agy/bin/agy"}}},
			},
			tree: []procTreeEntry{
				{PID: 20, PPID: 10, PGID: 20},
				{PID: 25, PPID: 20, PGID: 25},
				{PID: 30, PPID: 25, PGID: 30},
			},
			args: map[int][]string{
				20: {"/opt/agy/bin/agy"},
				25: {"node", "helper-mcp.js"},
				30: {"agy-relay"},
			},
		},
	}
	for _, tc := range rejectedTrees {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !srv.paneHasWorkDescendant(tc.info, tc.kind, tc.tree, tc.args) {
				t.Fatalf("%s: expected active work=true", tc.name)
			}
		})
	}

	for _, argv := range [][]string{
		{"agy-relay"},
		{"/usr/local/bin/agy-relay"},
		{"agy-relay", "--stdio"},
		{"agy-relay", "--mcp"},
		{"agy-relay", "--export", "x"},
	} {
		if panePersistentHelper(argv) || paneMCPServer(argv) {
			t.Errorf("global helper/MCP must reject %q", argv)
		}
	}
}

func TestLiveClassifierSymlinkResolutionAndPreservedFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	t.Parallel()

	real := filepath.Join(t.TempDir(), "real")
	bundleDir := filepath.Join(real, "agentmemory", "dist")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"standalone.mjs", "standalone.cjs", "standalone.js"} {
		if err := os.WriteFile(filepath.Join(bundleDir, name), []byte("console.log(1)\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Simulate macOS /tmp -> /private/tmp, Homebrew/nvm/fnm shims, or symlinked $HOME.
	linkRoot := filepath.Join(t.TempDir(), "link-root")
	if err := os.Symlink(real, linkRoot); err != nil {
		t.Skipf("symlink creation unsupported: %v", err)
	}
	for _, name := range []string{"standalone.mjs", "standalone.cjs", "standalone.js"} {
		viaLink := filepath.Join(linkRoot, "agentmemory", "dist", name)
		if !paneAgentMemorySidecarArgvWithMode([]string{"node", viaLink}, true) {
			t.Fatalf("symlinked %s must be recognized in live mode", name)
		}
		if !paneMCPServerArgvWithMode([]string{"node", viaLink}, true) {
			t.Fatalf("symlinked %s must be recognized as MCP in live mode", name)
		}
		if !panePersistentHelperWithMode([]string{"node", viaLink}, true) {
			t.Fatalf("symlinked %s must be recognized as persistent helper in live mode", name)
		}
	}

	// Preserve existing --mcp / --mcp-server / --stdio / --transport=stdio / bun x behavior.
	cli := filepath.Join(real, "cli.js")
	if err := os.WriteFile(cli, []byte("void 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	viaLinkCLI := filepath.Join(linkRoot, "cli.js")
	for _, argv := range [][]string{
		{"node", viaLinkCLI, "--mcp"},
		{"node", viaLinkCLI, "--mcp-server"},
		{"bun", "x", "@modelcontextprotocol/server-memory"},
		{"bun", "run", "@modelcontextprotocol/server-filesystem"},
	} {
		if !paneMCPServerArgvWithMode(argv, true) {
			t.Errorf("paneMCPServerArgvWithMode(%q, live=true) = false, want true", argv)
		}
		if !panePersistentHelperWithMode(argv, true) {
			t.Errorf("panePersistentHelperWithMode(%q, live=true) = false, want true", argv)
		}
	}
	for _, argv := range [][]string{
		{"node", viaLinkCLI, "--stdio"},
		{"node", viaLinkCLI, "--transport=stdio"},
		{"node", viaLinkCLI, "--transport", "stdio"},
	} {
		if !panePersistentHelperWithMode(argv, true) {
			t.Errorf("panePersistentHelperWithMode(%q, live=true) = false, want true", argv)
		}
	}

	// Flags after `--` must not trigger protocol-flag exemption.
	if panePersistentHelperWithMode([]string{"node", viaLinkCLI, "--", "--stdio"}, true) {
		t.Fatal("flags after -- must not match --stdio")
	}
	if paneMCPServerArgvWithMode([]string{"node", viaLinkCLI, "--", "--mcp"}, true) {
		t.Fatal("flags after -- must not match --mcp")
	}

	// Relative entrypoints for generic MCP/LSP helpers are recognized lexically
	// or by explicit protocol flags. Live FS verification is unavailable because
	// /proc/<pid>/cwd may reflect a post-launch chdir, so these keep the
	// pre-PR1 lexical/flag behavior.
	for _, argv := range [][]string{
		{"node", "./mcp/server.mjs"},
		{"node", "./mcp/launch.mjs", "--stdio"},
		{"node", "./bin/typescript-language-server"},
		{"node", "./cli.js", "--stdio"},
		{"node", "./cli.js", "--transport=stdio"},
		{"node", "./cli.js", "--transport", "stdio"},
	} {
		if !panePersistentHelperWithMode(argv, true) {
			t.Errorf("relative helper %q must be recognized in live mode", argv)
		}
	}
	for _, argv := range [][]string{
		{"node", "./mcp/server.mjs"},
		{"node", "./mcp/launch.mjs", "--mcp"},
		{"node", "./cli.js", "--mcp"},
		{"node", "./cli.js", "--mcp-server"},
	} {
		if !paneMCPServerArgvWithMode(argv, true) {
			t.Errorf("relative MCP entry %q must be recognized in live mode", argv)
		}
	}

	// The agentmemory standalone bundle keeps the strict absolute-path and
	// lexical agreement contract: relative forms are rejected by every
	// classifier, and generic protocol flags must not bypass the bundle guard.
	for _, argv := range [][]string{
		{"node", "agentmemory/dist/standalone.mjs"},
		{"node", "./agentmemory/dist/standalone.js"},
		{"node", "./agentmemory/dist/standalone.cjs", "--stdio"},
		{"node", "agentmemory/dist/standalone.mjs", "--mcp"},
	} {
		if paneAgentMemorySidecarArgvWithMode(argv, true) {
			t.Errorf("relative agentmemory bundle %q must be rejected as sidecar", argv)
		}
		if panePersistentHelperWithMode(argv, true) {
			t.Errorf("relative agentmemory bundle %q must not be a generic helper", argv)
		}
		if paneMCPServerArgvWithMode(argv, true) {
			t.Errorf("relative agentmemory bundle %q must not be classified as MCP", argv)
		}
	}

	// Non-existent file must be rejected in live mode.
	missing := filepath.Join(real, "agentmemory", "dist", "missing.mjs")
	if panePersistentHelperWithMode([]string{"node", missing, "--stdio"}, true) {
		t.Fatal("non-existent script must be rejected in live mode")
	}

	// Directory disguised as a script file must be rejected.
	dirAsFile := filepath.Join(real, "fake", "agentmemory", "dist", "standalone.mjs")
	if err := os.MkdirAll(dirAsFile, 0o755); err != nil {
		t.Fatal(err)
	}
	if paneAgentMemorySidecarArgvWithMode([]string{"node", dirAsFile}, true) {
		t.Fatal("directory path must be rejected in live mode")
	}

	// Dangling symlink must be rejected.
	danglingDir := filepath.Join(real, "dangling", "agentmemory", "dist")
	if err := os.MkdirAll(danglingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(danglingDir, "standalone.mjs")
	if err := os.Symlink(filepath.Join(real, "does-not-exist.mjs"), dangling); err != nil {
		t.Fatal(err)
	}
	if paneAgentMemorySidecarArgvWithMode([]string{"node", dangling}, true) {
		t.Fatal("dangling symlink must be rejected in live mode")
	}

	// Canonical-looking path symlinked to an unrelated job must be rejected.
	job := filepath.Join(real, "jobs", "work.mjs")
	if err := os.MkdirAll(filepath.Dir(job), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job, []byte("setInterval(()=>{},1000)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spoofDir := filepath.Join(real, "spoof", "agentmemory", "dist")
	if err := os.MkdirAll(spoofDir, 0o755); err != nil {
		t.Fatal(err)
	}
	spoof := filepath.Join(spoofDir, "standalone.mjs")
	if err := os.Symlink(job, spoof); err != nil {
		t.Fatal(err)
	}
	if paneAgentMemorySidecarArgvWithMode([]string{"node", spoof}, true) {
		t.Fatal("canonical-looking symlink resolving to an unrelated job must be rejected")
	}

	// Non-bundle alias symlinked to the real bundle must be rejected in live mode.
	alias := filepath.Join(real, "custom-alias.mjs")
	if err := os.Symlink(filepath.Join(bundleDir, "standalone.mjs"), alias); err != nil {
		t.Fatal(err)
	}
	if paneAgentMemorySidecarArgvWithMode([]string{"node", alias}, true) {
		t.Fatal("non-bundle alias pointing to standalone.mjs must be rejected in live mode")
	}

	// ".." traversal where raw symlink resolution diverges from lexical Clean must fail.
	nested := filepath.Join(real, "nested", "dir")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	subLink := filepath.Join(nested, "jump")
	if err := os.Symlink(real, subLink); err != nil {
		t.Fatal(err)
	}
	divergent := subLink + "/../cli.js"
	if _, ok := resolveJSEntrypointPath(divergent, true); ok {
		t.Fatal("divergent .. traversal across symlink must be rejected")
	}
}

func TestLiveClassifierBinFileSymlinkShims(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	t.Parallel()

	root := t.TempDir()
	packages := map[string]string{
		"typescript-language-server": "lib/node_modules/typescript-language-server/lib/cli.mjs",
		"my-tool":                    "lib/node_modules/my-tool/dist/index.js",
		"server-memory":              "lib/node_modules/@modelcontextprotocol/server-memory/dist/index.js",
	}
	for _, rel := range packages {
		target := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("void 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// npm/Homebrew/nvm/fnm bin shims keep their launcher name in the lexical
	// argv while EvalSymlinks resolves to a generic cli.mjs/index.js target.
	shims := map[string]string{
		"typescript-language-server": "../lib/node_modules/typescript-language-server/lib/cli.mjs",
		"my-mcp-server":              "../lib/node_modules/my-tool/dist/index.js",
		"generic-launcher":           "../lib/node_modules/@modelcontextprotocol/server-memory/dist/index.js",
	}
	for name, target := range shims {
		if err := os.Symlink(target, filepath.Join(binDir, name)); err != nil {
			t.Skipf("symlink creation unsupported: %v", err)
		}
	}

	tsShim := filepath.Join(binDir, "typescript-language-server")
	mcpShim := filepath.Join(binDir, "my-mcp-server")
	resolvedOnlyShim := filepath.Join(binDir, "generic-launcher")

	// No explicit protocol flags: name matching must accept the lexical shim
	// name even when the resolved basename is generic.
	if !panePersistentHelperWithMode([]string{"node", tsShim}, true) {
		t.Fatalf("typescript-language-server shim must be a persistent helper in live mode")
	}
	if !paneMCPServerArgvWithMode([]string{"node", mcpShim}, true) {
		t.Fatalf("my-mcp-server shim must be an MCP server in live mode")
	}
	if !panePersistentHelperWithMode([]string{"node", mcpShim}, true) {
		t.Fatalf("my-mcp-server shim must be a persistent helper in live mode")
	}
	// The resolved package token also matches even when the lexical shim name
	// itself is generic (OR rather than AND).
	if !paneMCPServerArgvWithMode([]string{"node", resolvedOnlyShim}, true) {
		t.Fatalf("resolved @modelcontextprotocol entrypoint must match in live mode")
	}

	srv := &Server{}
	info := PaneProcessInfo{
		ShellPID:          10,
		ForegroundGroupID: 20,
		ForegroundProcesses: []PaneProcess{{
			PID: 20, Name: "claude", Argv: []string{"/usr/local/bin/claude"},
		}},
	}

	// A recognized helper shim keeps the existing helper subtree semantics:
	// the shim and its descendants are ignored rather than reported as work.
	for _, shim := range []string{tsShim, mcpShim, resolvedOnlyShim} {
		tree := []procTreeEntry{
			{PID: 20, PPID: 10, PGID: 20},
			{PID: 30, PPID: 20, PGID: 30},
			{PID: 40, PPID: 30, PGID: 40},
		}
		args := map[int][]string{
			20: {"/usr/local/bin/claude"},
			30: {"node", shim},
			40: {"sleep", "30"},
		}
		if srv.paneHasWorkDescendantWithMode(info, "claude", tree, args, true) {
			t.Fatalf("helper shim %q subtree must remain ignored", shim)
		}
	}

	// An ordinary background job beneath the agent is still active work.
	jobTree := []procTreeEntry{
		{PID: 20, PPID: 10, PGID: 20},
		{PID: 50, PPID: 20, PGID: 50},
	}
	jobArgs := map[int][]string{
		20: {"/usr/local/bin/claude"},
		50: {"go", "test", "./..."},
	}
	if !srv.paneHasWorkDescendantWithMode(info, "claude", jobTree, jobArgs, true) {
		t.Fatal("ordinary background job must still count as active work")
	}
}

func TestTriStateLocalPaneWorkProbeAndFailClosed(t *testing.T) {
	t.Run("descendantsFromTableVerified", func(t *testing.T) {
		table := []procTreeEntry{
			{PID: 100, PPID: 1, PGID: 100},
			{PID: 101, PPID: 100, PGID: 101},
		}
		if _, found := descendantsFromTableVerified(999, table); found {
			t.Fatal("missing root must return found=false")
		}
		desc, found := descendantsFromTableVerified(100, table)
		if !found || len(desc) != 1 || desc[0].PID != 101 {
			t.Fatalf("descendantsFromTableVerified(100) = (%+v, %v), want 1 child", desc, found)
		}
		desc, found = descendantsFromTableVerified(101, table)
		if !found || len(desc) != 0 {
			t.Fatalf("descendantsFromTableVerified(101) = (%+v, %v), want empty found=true", desc, found)
		}
	})

	ctx := context.Background()

	// Remote panes are non-applicable and stay quiet without inspecting local PIDs.
	var nilSrv *Server
	if got := nilSrv.probeLocalPaneWork(ctx, "w1:p1@remote-node", "claude"); got != localPaneWorkQuiet {
		t.Fatalf("remote pane probe = %v, want localPaneWorkQuiet", got)
	}
	// Hub-local pane with nil server/herdr must fail closed as uncertain.
	if got := nilSrv.probeLocalPaneWork(ctx, "w1:p1", "claude"); got != localPaneWorkUncertain {
		t.Fatalf("nil server local probe = %v, want localPaneWorkUncertain", got)
	}

	local := &gcMockNode{panes: []gcMockPane{{
		name: "wk-probe", paneID: "w1:p1", wsID: "w1", kind: "claude",
		status: "idle", sess: "s1", screen: "> ",
	}}}
	remote := &gcMockNode{panes: []gcMockPane{{
		name: "wk-rem", paneID: "w2:p1", wsID: "w2", kind: "claude",
		status: "idle", sess: "s2", screen: "> ",
	}}}
	srv, sp := newWorkerGCTestEnv(t, local, map[string]*gcMockNode{"remote": remote})
	candLocal := workerGCCandidate{
		workerRef: workerRef{name: "wk-probe", paneID: "w1:p1", workspaceID: "w1"},
		kind:      "claude",
	}
	candRemote := workerGCCandidate{
		workerRef: workerRef{name: "wk-rem", paneID: "w2:p1@remote", workspaceID: "w2@remote", machine: "remote"},
		kind:      "claude",
	}

	// 1) ProcessInfo RPC error -> uncertain, workerGCQuiet fails closed.
	local.mu.Lock()
	local.processErr = errors.New("rpc unavailable")
	local.mu.Unlock()
	if got := srv.probeLocalPaneWork(ctx, "w1:p1", "claude"); got != localPaneWorkUncertain {
		t.Fatalf("rpc error probe = %v, want localPaneWorkUncertain", got)
	}
	if sp.workerGCQuiet(ctx, candLocal) {
		t.Fatal("workerGCQuiet must fail closed when local ProcessInfo fails")
	}

	// 2) Invalid ShellPID (<=1) -> uncertain, workerGCQuiet fails closed.
	local.mu.Lock()
	local.processErr = nil
	local.processInfo = map[string]PaneProcessInfo{"w1:p1": {ShellPID: 0}}
	local.mu.Unlock()
	if got := srv.probeLocalPaneWork(ctx, "w1:p1", "claude"); got != localPaneWorkUncertain {
		t.Fatalf("zero ShellPID probe = %v, want localPaneWorkUncertain", got)
	}
	if sp.workerGCQuiet(ctx, candLocal) {
		t.Fatal("workerGCQuiet must fail closed on invalid ShellPID")
	}

	// 3) Dead/non-existent ShellPID -> uncertain, workerGCQuiet fails closed.
	deadCmd := exec.Command("sh", "-c", "exit 0")
	if err := deadCmd.Run(); err != nil {
		t.Fatal(err)
	}
	local.mu.Lock()
	local.processInfo = map[string]PaneProcessInfo{"w1:p1": {ShellPID: deadCmd.Process.Pid}}
	local.mu.Unlock()
	if got := srv.probeLocalPaneWork(ctx, "w1:p1", "claude"); got != localPaneWorkUncertain {
		t.Fatalf("dead ShellPID probe = %v, want localPaneWorkUncertain", got)
	}
	if sp.workerGCQuiet(ctx, candLocal) {
		t.Fatal("workerGCQuiet must fail closed when ShellPID is missing/dead")
	}

	// 4) Canceled context -> uncertain.
	idlePID := startTestIdleShellPID(t)
	local.mu.Lock()
	local.processInfo = map[string]PaneProcessInfo{"w1:p1": {ShellPID: idlePID}}
	local.mu.Unlock()
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if got := srv.probeLocalPaneWork(canceledCtx, "w1:p1", "claude"); got != localPaneWorkUncertain {
		t.Fatalf("canceled ctx probe = %v, want localPaneWorkUncertain", got)
	}

	// 5) Verified live idle shell -> quiet, workerGCQuiet returns true.
	if got := srv.probeLocalPaneWork(ctx, "w1:p1", "claude"); got != localPaneWorkQuiet {
		t.Fatalf("idle shell probe = %v, want localPaneWorkQuiet", got)
	}
	if !sp.workerGCQuiet(ctx, candLocal) {
		t.Fatal("workerGCQuiet must return true for verified idle local pane")
	}

	// 6) Remote pane retains quiet semantics regardless of local errors.
	if !sp.workerGCQuiet(ctx, candRemote) {
		t.Fatal("workerGCQuiet must return true for quiet remote pane")
	}

	// 7) Live shell with active descendant job -> active, workerGCQuiet returns false.
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		jobCtx, jobCancel := context.WithTimeout(ctx, 10*time.Second)
		defer jobCancel()
		shellCmd := exec.CommandContext(jobCtx, "sh", "-c",
			`sleep 30 & child=$!; echo "$child"; read _; kill "$child" 2>/dev/null; wait "$child" 2>/dev/null`)
		stdin, err := shellCmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := shellCmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := shellCmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = stdin.Close()
			_ = shellCmd.Wait()
		})
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(line)); err != nil || pid <= 1 {
			t.Fatalf("bad child pid %q: %v", line, err)
		}
		local.mu.Lock()
		local.processInfo = map[string]PaneProcessInfo{"w1:p1": {ShellPID: shellCmd.Process.Pid}}
		local.mu.Unlock()
		if got := srv.probeLocalPaneWork(ctx, "w1:p1", "claude"); got != localPaneWorkActive {
			t.Fatalf("active child probe = %v, want localPaneWorkActive", got)
		}
		if !srv.paneHasLocalWork(ctx, "w1:p1", "claude") {
			t.Fatal("paneHasLocalWork must report true for active child")
		}
		if sp.workerGCQuiet(ctx, candLocal) {
			t.Fatal("workerGCQuiet must return false for active child")
		}
	}
}

func TestPaneProcessArgsErrReadFailureAndProbeFailClosed(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("/proc/<pid>/cmdline reading is Linux-specific")
	}
	// Serial: overrides the package-level /proc read seam.
	originalReader := procCmdlineReader
	t.Cleanup(func() { procCmdlineReader = originalReader })

	descendants := []procTreeEntry{{PID: 111}, {PID: 222}}

	// ENOENT (process exited between scan and read) is tolerated and skipped.
	procCmdlineReader = func(pid int) ([]byte, error) {
		if pid == 111 {
			return nil, os.ErrNotExist
		}
		return []byte("node\x00server.js\x00"), nil
	}
	args, err := paneProcessArgsErr(context.Background(), descendants)
	if err != nil {
		t.Fatalf("ENOENT cmdline read must be tolerated: %v", err)
	}
	if _, ok := args[111]; ok {
		t.Fatal("exited process must be omitted from args")
	}
	if got := args[222]; len(got) != 2 || got[0] != "node" || got[1] != "server.js" {
		t.Fatalf("args[222] = %q, want [node server.js]", got)
	}

	// A non-ENOENT read error propagates with the partial map.
	readErr := errors.New("permission denied")
	procCmdlineReader = func(pid int) ([]byte, error) {
		if pid == 111 {
			return []byte("sh\x00"), nil
		}
		return nil, readErr
	}
	args, err = paneProcessArgsErr(context.Background(), descendants)
	if !errors.Is(err, readErr) {
		t.Fatalf("paneProcessArgsErr error = %v, want %v", err, readErr)
	}
	if _, ok := args[111]; !ok {
		t.Fatalf("partial args must retain earlier entries: %v", args)
	}
	// The best-effort wrapper keeps ignoring the error.
	if bestEffort := paneProcessArgs(context.Background(), descendants); len(bestEffort) != 1 {
		t.Fatalf("paneProcessArgs = %v, want partial map", bestEffort)
	}

	// End-to-end: a live shell with a child whose cmdline cannot be read must
	// make the tri-state probe uncertain and workerGCQuiet fail closed.
	jobCtx, jobCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer jobCancel()
	shellCmd := exec.CommandContext(jobCtx, "sh", "-c",
		`sleep 30 & child=$!; echo "$child"; read _; kill "$child" 2>/dev/null; wait "$child" 2>/dev/null`)
	stdin, err := shellCmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := shellCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := shellCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = shellCmd.Wait()
	})
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatal(err)
	}

	procCmdlineReader = func(pid int) ([]byte, error) {
		return nil, readErr
	}
	local := &gcMockNode{panes: []gcMockPane{{
		name: "wk-cmdline-err", paneID: "w1:p1", wsID: "w1", kind: "claude",
		status: "idle", sess: "s-cmdline-err", screen: "> ",
	}}}
	srv, sp := newWorkerGCTestEnv(t, local, nil)
	local.mu.Lock()
	local.processInfo = map[string]PaneProcessInfo{"w1:p1": {ShellPID: shellCmd.Process.Pid}}
	local.mu.Unlock()

	if got := srv.probeLocalPaneWork(context.Background(), "w1:p1", "claude"); got != localPaneWorkUncertain {
		t.Fatalf("cmdline read failure probe = %v, want localPaneWorkUncertain", got)
	}
	cand := workerGCCandidate{
		workerRef: workerRef{name: "wk-cmdline-err", paneID: "w1:p1", workspaceID: "w1"},
		kind:      "claude",
	}
	if sp.workerGCQuiet(context.Background(), cand) {
		t.Fatal("workerGCQuiet must fail closed when cmdline reads fail")
	}
}

func TestNodeScriptArgCommonNode22Flags(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"disable-warning equals", []string{"--disable-warning=DEP0040", "/usr/local/bin/claude"}, "/usr/local/bin/claude"},
		{"disable-warning value", []string{"--disable-warning", "DEP0040", "/usr/local/bin/claude"}, "/usr/local/bin/claude"},
		{"use-env-proxy bool", []string{"--use-env-proxy", "/usr/local/bin/claude"}, "/usr/local/bin/claude"},
		{"mixed common flags", []string{"--max-old-space-size=4096", "--use-env-proxy", "--disable-warning=DEP0040", "/opt/bin/codex.js"}, "/opt/bin/codex.js"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := nodeScriptArg(tc.args); got != tc.want {
				t.Fatalf("nodeScriptArg(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}

	for _, argv := range [][]string{
		{"node", "--disable-warning=DEP0040", "/usr/local/bin/claude"},
		{"node", "--disable-warning", "DEP0040", "/usr/local/bin/claude"},
		{"node", "--use-env-proxy", "/usr/local/bin/claude"},
	} {
		if !matchesNativeAgentProcess("claude", PaneProcess{Argv: argv}) {
			t.Errorf("agent process %q must be recognized with common Node flags", argv)
		}
	}

	// Unknown flags still fail closed for the sidecar/helper classifiers.
	for _, args := range [][]string{
		{"--unknown-flag", "server.js"},
		{"--unknown-opt=1", "server.js"},
	} {
		if got := nodeScriptArg(args); got != "" {
			t.Errorf("nodeScriptArg(%q) = %q, want strict rejection", args, got)
		}
	}
	if paneAgentMemorySidecarArgv([]string{"node", "--unknown-flag", "/opt/tools/agentmemory/dist/standalone.mjs"}) {
		t.Error("unknown Node flag must not bypass the sidecar classifier")
	}
}

func TestAgyRelayCustomDetectAsPlugin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestLegacyAgentPlugin(t, dir, "my-agy-tui", "tui", "/opt/bin/my-agy-tui", "agy")
	srv := &Server{dataDir: dir}

	info := PaneProcessInfo{
		ShellPID:          10,
		ForegroundGroupID: 20,
		ForegroundProcesses: []PaneProcess{{
			PID:  20,
			Name: "my-agy-tui",
			Argv: []string{"/opt/bin/my-agy-tui", "--model", "demo"},
		}},
	}
	tree := []procTreeEntry{
		{PID: 20, PPID: 10, PGID: 20},
		{PID: 30, PPID: 20, PGID: 30},
	}
	args := map[int][]string{
		20: {"/opt/bin/my-agy-tui", "--model", "demo"},
		30: {"agy-relay"},
	}
	if srv.paneHasWorkDescendantWithMode(info, "my-agy-tui", tree, args, true) {
		t.Fatal("relay directly under custom detect_as:agy plugin must be exempted")
	}
}

func TestIdempotentWaitingOneShotRetire(t *testing.T) {
	const (
		bgScreen    = "❯ \n  1 background task running\n"
		quietScreen = "❯ \n"
	)

	setupEnv := func(t *testing.T, node *gcMockNode, grace time.Duration) *Super {
		t.Helper()
		_, sp := newWorkerGCTestEnv(t, node, nil)
		sp.workerOneShotGrace = grace
		stopDrainTimingsMu.Lock()
		stopDrainTimingsOverride[sp] = stopDrainTimings{
			freshWindow: 90 * time.Second,
			maxWait:     200 * time.Millisecond,
			poll:        10 * time.Millisecond,
			idleSettle:  15 * time.Millisecond,
			escSettle:   10 * time.Millisecond,
		}
		stopDrainTimingsMu.Unlock()
		t.Cleanup(func() {
			sp.cancelAllWorkerOneShotRetires()
			stopDrainTimingsMu.Lock()
			delete(stopDrainTimingsOverride, sp)
			stopDrainTimingsMu.Unlock()
		})
		return sp
	}

	t.Run("idempotent recheck keeps grace deadline and retires waiting oneshot", func(t *testing.T) {
		t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk-os-wait", paneID: "w1:p1", wsID: "w1", kind: "claude",
			status: "idle", sess: "s-os-wait", screen: bgScreen,
		}}}
		sp := setupEnv(t, node, 160*time.Millisecond)
		sp.nowFn = func() time.Time { return t0 }

		w := &Worker{
			Name: "wk-os-wait", Kind: "claude", Cwd: sp.dir, Thread: mainThread,
			PaneID: "w1:p1", WorkspaceID: "w1", Session: "s-os-wait",
			CreatedBy: routerName, CreatedAt: t0.Add(-time.Minute),
			Status: workerStatusWorking, OneShot: true,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.workerTurnAt[w.Name] = t0.Add(-30 * time.Second)
		sp.mu.Unlock()

		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "task finished", false); err != nil {
			t.Fatalf("reportWorkerWithOpts: %v", err)
		}

		// Settle with background footer -> enters waiting and arms retire timer.
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		sp.mu.Lock()
		st1 := w.Status
		gen1 := sp.workerOneShotGen[w.Name]
		timer1 := sp.workerOneShotTimers[w.Name]
		repAt1 := sp.workerOneShotReportAt[w.Name]
		sp.mu.Unlock()
		if st1 != workerStatusWaiting {
			t.Fatalf("status=%q, want waiting", st1)
		}
		if timer1 == nil || !repAt1.Equal(t0) {
			t.Fatalf("expected armed retire timer for reportAt=%v, got timer=%v repAt=%v", t0, timer1, repAt1)
		}

		// Repeated waiting rechecks for the same (ref, reportAt) must be idempotent
		// and must NOT reset the grace deadline.
		for i := 0; i < 4; i++ {
			time.Sleep(15 * time.Millisecond)
			sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)
			sp.mu.Lock()
			genCur := sp.workerOneShotGen[w.Name]
			timerCur := sp.workerOneShotTimers[w.Name]
			sp.mu.Unlock()
			if genCur != gen1 || (timerCur != nil && timerCur != timer1) {
				t.Fatalf("recheck %d reset timer: gen %d->%d timer changed=%v", i, gen1, genCur, timerCur != timer1)
			}
		}

		// Background clears while worker is still in waiting; the original
		// armed timer re-validates and retires cleanly without postponement.
		node.mu.Lock()
		node.panes[0].screen = quietScreen
		node.mu.Unlock()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			sp.mu.Lock()
			cur := sp.st.Workers[w.Name]
			retired := cur != nil && cur.Ended && cur.Status == workerStatusDone &&
				!cur.Hibernating && cur.PaneID == "" && cur.WorkspaceID == "" && cur.Session == "s-os-wait"
			sp.mu.Unlock()
			if retired {
				node.mu.Lock()
				closed := len(node.closedWS)
				node.mu.Unlock()
				if closed != 1 {
					t.Fatalf("closedWS=%d, want 1", closed)
				}
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		sp.mu.Lock()
		snap := *sp.st.Workers[w.Name]
		sp.mu.Unlock()
		t.Fatalf("waiting oneshot did not retire: %+v", snap)
	})

	t.Run("non-oneshot with report --done retires from waiting", func(t *testing.T) {
		t0 := time.Date(2026, 12, 25, 10, 5, 0, 0, time.UTC)
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk-done-wait", paneID: "w2:p1", wsID: "w2", kind: "claude",
			status: "idle", sess: "s-done-wait", screen: bgScreen,
		}}}
		sp := setupEnv(t, node, 60*time.Millisecond)
		sp.nowFn = func() time.Time { return t0 }

		w := &Worker{
			Name: "wk-done-wait", Kind: "claude", Cwd: sp.dir, Thread: mainThread,
			PaneID: "w2:p1", WorkspaceID: "w2", Session: "s-done-wait",
			CreatedBy: routerName, CreatedAt: t0.Add(-time.Minute),
			Status: workerStatusWorking, OneShot: false,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.workerTurnAt[w.Name] = t0.Add(-30 * time.Second)
		sp.mu.Unlock()

		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "done with flag", true); err != nil {
			t.Fatalf("reportWorkerWithOpts: %v", err)
		}
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		// Clear background footer before the grace timer fires so the retire
		// run sees quiet screen while Worker.Status is still waiting.
		node.mu.Lock()
		node.panes[0].screen = quietScreen
		node.mu.Unlock()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			sp.mu.Lock()
			cur := sp.st.Workers[w.Name]
			retired := cur != nil && cur.Ended && cur.Status == workerStatusDone && cur.Session == "s-done-wait"
			sp.mu.Unlock()
			if retired {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		sp.mu.Lock()
		snap := *sp.st.Workers[w.Name]
		sp.mu.Unlock()
		t.Fatalf("report --done waiting worker did not retire: %+v", snap)
	})

	t.Run("ordinary non-oneshot waiting worker is never retired", func(t *testing.T) {
		t0 := time.Date(2026, 12, 25, 10, 10, 0, 0, time.UTC)
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk-pool", paneID: "w3:p1", wsID: "w3", kind: "claude",
			status: "idle", sess: "s-pool", screen: bgScreen,
		}}}
		sp := setupEnv(t, node, 30*time.Millisecond)
		sp.nowFn = func() time.Time { return t0 }

		w := &Worker{
			Name: "wk-pool", Kind: "claude", Cwd: sp.dir, Thread: mainThread,
			PaneID: "w3:p1", WorkspaceID: "w3", Session: "s-pool",
			CreatedBy: routerName, CreatedAt: t0.Add(-time.Minute),
			Status: workerStatusWorking, OneShot: false,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.workerTurnAt[w.Name] = t0.Add(-30 * time.Second)
		sp.mu.Unlock()

		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "progress update", false); err != nil {
			t.Fatalf("reportWorkerWithOpts: %v", err)
		}
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		sp.mu.Lock()
		st := w.Status
		armed := sp.workerOneShotTimers[w.Name] != nil
		ref := sp.workerRefLocked(w)
		_, okVerify := sp.verifyOneShotRetireLocked(ref, sp.workerOneShotGen[w.Name], t0, false, false)
		sp.mu.Unlock()
		if st != workerStatusWaiting || armed || okVerify {
			t.Fatalf("ordinary waiting worker must not be retired: status=%q armed=%v okVerify=%v", st, armed, okVerify)
		}
	})

	t.Run("new report resets timer and BLOCKED report cancels retire", func(t *testing.T) {
		now := time.Date(2026, 12, 25, 10, 15, 0, 0, time.UTC)
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk-reset", paneID: "w4:p1", wsID: "w4", kind: "claude",
			status: "idle", sess: "s-reset", screen: bgScreen,
		}}}
		sp := setupEnv(t, node, time.Hour)
		sp.nowFn = func() time.Time { return now }

		w := &Worker{
			Name: "wk-reset", Kind: "claude", Cwd: sp.dir, Thread: mainThread,
			PaneID: "w4:p1", WorkspaceID: "w4", Session: "s-reset",
			CreatedBy: routerName, CreatedAt: now.Add(-time.Minute),
			Status: workerStatusWorking, OneShot: true,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.workerTurnAt[w.Name] = now.Add(-30 * time.Second)
		sp.mu.Unlock()

		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "first report", false); err != nil {
			t.Fatal(err)
		}
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		sp.mu.Lock()
		gen1 := sp.workerOneShotGen[w.Name]
		t1 := sp.workerOneShotReportAt[w.Name]
		sp.mu.Unlock()

		// A newer non-BLOCKED report must reset the timer to the new reportAt.
		now = now.Add(5 * time.Second)
		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "second report", false); err != nil {
			t.Fatal(err)
		}
		sp.mu.Lock()
		gen2 := sp.workerOneShotGen[w.Name]
		t2 := sp.workerOneShotReportAt[w.Name]
		sp.mu.Unlock()
		if gen2 <= gen1 || !t2.Equal(now) || t2.Equal(t1) {
			t.Fatalf("new report must reset timer: gen %d->%d reportAt %v->%v", gen1, gen2, t1, t2)
		}

		// A BLOCKED report must cancel the timer and clear metadata.
		now = now.Add(5 * time.Second)
		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "BLOCKED: need input", false); err != nil {
			t.Fatal(err)
		}
		sp.mu.Lock()
		timerAfterBlocked := sp.workerOneShotTimers[w.Name]
		repAfterBlocked := sp.workerOneShotReportAt[w.Name]
		sp.mu.Unlock()
		if timerAfterBlocked != nil || !repAfterBlocked.IsZero() {
			t.Fatalf("BLOCKED report must cancel timer: timer=%v repAt=%v", timerAfterBlocked, repAfterBlocked)
		}
	})

	t.Run("uncertain local probe aborts waiting retire without losing waiting status", func(t *testing.T) {
		t0 := time.Date(2026, 12, 25, 10, 20, 0, 0, time.UTC)
		node := &gcMockNode{
			panes: []gcMockPane{{
				name: "wk-abort", paneID: "w5:p1", wsID: "w5", kind: "claude",
				status: "idle", sess: "s-abort", screen: bgScreen,
			}},
			processErr: errors.New("probe failure"),
		}
		sp := setupEnv(t, node, 30*time.Millisecond)
		sp.nowFn = func() time.Time { return t0 }

		w := &Worker{
			Name: "wk-abort", Kind: "claude", Cwd: sp.dir, Thread: mainThread,
			PaneID: "w5:p1", WorkspaceID: "w5", Session: "s-abort",
			CreatedBy: routerName, CreatedAt: t0.Add(-time.Minute),
			Status: workerStatusWorking, OneShot: true,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.workerTurnAt[w.Name] = t0.Add(-30 * time.Second)
		sp.mu.Unlock()

		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "done", false); err != nil {
			t.Fatal(err)
		}
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		// Clear screen footer while processErr stays active: timer fires and
		// workerGCQuiet fails closed on uncertain local probe.
		node.mu.Lock()
		node.panes[0].screen = quietScreen
		node.mu.Unlock()

		time.Sleep(150 * time.Millisecond)
		sp.mu.Lock()
		cur := sp.st.Workers[w.Name]
		status, ended, hib := cur.Status, cur.Ended, cur.Hibernating
		sp.mu.Unlock()
		node.mu.Lock()
		closed := len(node.closedWS)
		node.mu.Unlock()
		if closed != 0 || status != workerStatusWaiting || ended || hib {
			t.Fatalf("uncertain probe must abort cleanly: closed=%d status=%q ended=%v hib=%v", closed, status, ended, hib)
		}

		// Once probe recovers and waiting settles to idle (hasBg=false),
		// workerSettled re-arms oneshot retire rather than canceling it.
		node.mu.Lock()
		node.processErr = nil
		node.mu.Unlock()
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			sp.mu.Lock()
			cur = sp.st.Workers[w.Name]
			retired := cur != nil && cur.Ended && cur.Status == workerStatusDone && cur.WorkspaceID == ""
			sp.mu.Unlock()
			if retired {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		sp.mu.Lock()
		snap := *sp.st.Workers[w.Name]
		sp.mu.Unlock()
		t.Fatalf("oneshot did not retire after waiting cleared: %+v", snap)
	})

	t.Run("persistent background work does not re-arm after failed grace run", func(t *testing.T) {
		t0 := time.Date(2026, 12, 25, 10, 30, 0, 0, time.UTC)
		node := &gcMockNode{
			panes: []gcMockPane{{
				name: "wk-bg-loop", paneID: "w7:p1", wsID: "w7", kind: "claude",
				status: "idle", sess: "s-bg-loop", screen: bgScreen,
			}},
			processErr: errors.New("probe failure"),
		}
		sp := setupEnv(t, node, 40*time.Millisecond)
		sp.nowFn = func() time.Time { return t0 }

		w := &Worker{
			Name: "wk-bg-loop", Kind: "claude", Cwd: sp.dir, Thread: mainThread,
			PaneID: "w7:p1", WorkspaceID: "w7", Session: "s-bg-loop",
			CreatedBy: routerName, CreatedAt: t0.Add(-time.Minute),
			Status: workerStatusWorking, OneShot: true,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.workerTurnAt[w.Name] = t0.Add(-30 * time.Second)
		sp.mu.Unlock()

		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "done", false); err != nil {
			t.Fatal(err)
		}
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		sp.mu.Lock()
		gen1 := sp.workerOneShotGen[w.Name]
		timer1 := sp.workerOneShotTimers[w.Name]
		sp.mu.Unlock()
		if timer1 == nil {
			t.Fatal("first waiting entry must arm the grace timer")
		}

		// Quiet footer but the local probe still fails: the armed run aborts
		// fail-closed and clears timer/report metadata.
		node.mu.Lock()
		node.panes[0].screen = quietScreen
		node.mu.Unlock()
		deadline := time.Now().Add(2 * time.Second)
		ran := false
		for time.Now().Before(deadline) {
			sp.mu.Lock()
			timerGone := sp.workerOneShotTimers[w.Name] == nil
			repGone := sp.workerOneShotReportAt[w.Name].IsZero()
			sp.mu.Unlock()
			if timerGone && repGone {
				ran = true
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !ran {
			t.Fatal("grace run did not finish and clear arm metadata")
		}

		// Background work persists: repeated waiting rechecks must not arm a
		// fresh timer, bump the generation, issue another process probe, or
		// close the workspace.
		node.mu.Lock()
		node.panes[0].screen = bgScreen
		node.mu.Unlock()
		node.mu.Lock()
		processCallsBefore := node.processCalls
		node.mu.Unlock()
		for i := 0; i < 4; i++ {
			sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)
			sp.mu.Lock()
			genCur := sp.workerOneShotGen[w.Name]
			timerCur := sp.workerOneShotTimers[w.Name]
			repCur := sp.workerOneShotReportAt[w.Name]
			status := w.Status
			sp.mu.Unlock()
			if timerCur != nil || !repCur.IsZero() || genCur != gen1 || status != workerStatusWaiting {
				t.Fatalf("recheck %d re-armed retire: gen %d->%d timer=%v reportAt=%v status=%q",
					i, gen1, genCur, timerCur != nil, repCur, status)
			}
			node.mu.Lock()
			calls := node.processCalls
			closed := len(node.closedWS)
			node.mu.Unlock()
			if calls != processCallsBefore || closed != 0 {
				t.Fatalf("recheck %d drove another probe/close: processCalls %d->%d closed=%d",
					i, processCallsBefore, calls, closed)
			}
		}

		// Background clears and the probe recovers: the no-background settle
		// path re-arms and the next grace run retires cleanly.
		node.mu.Lock()
		node.processErr = nil
		node.panes[0].screen = quietScreen
		node.mu.Unlock()
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		sp.mu.Lock()
		timer2 := sp.workerOneShotTimers[w.Name]
		gen2 := sp.workerOneShotGen[w.Name]
		sp.mu.Unlock()
		if timer2 == nil || gen2 <= gen1 {
			t.Fatalf("bg clear must re-arm retire: timer=%v gen %d->%d", timer2 != nil, gen1, gen2)
		}

		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			sp.mu.Lock()
			cur := sp.st.Workers[w.Name]
			retired := cur != nil && cur.Ended && cur.Status == workerStatusDone &&
				!cur.Hibernating && cur.PaneID == "" && cur.WorkspaceID == ""
			sp.mu.Unlock()
			node.mu.Lock()
			closed := len(node.closedWS)
			node.mu.Unlock()
			if retired {
				if closed != 1 {
					t.Fatalf("closedWS=%d, want 1", closed)
				}
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		sp.mu.Lock()
		snap := *sp.st.Workers[w.Name]
		sp.mu.Unlock()
		t.Fatalf("oneshot did not retire after background cleared: %+v", snap)
	})

	t.Run("follow-up prompt cancels waiting oneshot retire", func(t *testing.T) {
		t0 := time.Date(2026, 12, 25, 10, 25, 0, 0, time.UTC)
		node := &gcMockNode{panes: []gcMockPane{{
			name: "wk-prompt", paneID: "w6:p1", wsID: "w6", kind: "claude",
			status: "idle", sess: "s-prompt", screen: bgScreen,
		}}}
		sp := setupEnv(t, node, time.Hour)
		sp.nowFn = func() time.Time { return t0 }

		w := &Worker{
			Name: "wk-prompt", Kind: "claude", Cwd: sp.dir, Thread: mainThread,
			PaneID: "w6:p1", WorkspaceID: "w6", Session: "s-prompt",
			CreatedBy: routerName, CreatedAt: t0.Add(-time.Minute),
			Status: workerStatusWorking, OneShot: true,
		}
		sp.mu.Lock()
		sp.installWorkerGenerationLocked(w)
		sp.workerTurnAt[w.Name] = t0.Add(-30 * time.Second)
		sp.mu.Unlock()

		if err := sp.reportWorkerWithOpts(w.Name, w.PaneID, "done", false); err != nil {
			t.Fatal(err)
		}
		sp.testSettleWorker(context.Background(), w, false, workerStatusIdle, false)

		sp.mu.Lock()
		if !sp.transitionWorkerPromptLocked(w, workerTransitionPromptDelivered, t0.Add(time.Second)) {
			sp.mu.Unlock()
			t.Fatal("transitionWorkerPromptLocked failed")
		}
		armed := sp.workerOneShotTimers[w.Name] != nil
		ref := sp.workerRefLocked(w)
		_, okVerify := sp.verifyOneShotRetireLocked(ref, sp.workerOneShotGen[w.Name], t0, false, false)
		sp.mu.Unlock()
		if armed || okVerify {
			t.Fatalf("follow-up prompt must cancel and veto retire: armed=%v okVerify=%v", armed, okVerify)
		}
	})
}
