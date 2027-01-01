package collie

import (
	"context"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// #t16604 Style A — lightweight first-run / not-ready onboarding for the main
// chat page. Everything here is additive and read-mostly: the frontend keeps
// using the existing engine switch and router restart APIs to act on the
// catalog this module describes.

// RouterErrorView is the code-classified last router failure, embedded in the
// super snapshot as router.error and mirrored by GET /api/super/onboarding.
// Code is a stable contract the web UI localizes; Detail is the raw clipped
// diagnostic shown in the native <details> block and copied to the clipboard.
type RouterErrorView struct {
	Code         string    `json:"code"`                    // not_installed|auth|region|rate|overloaded|quota|refusal|stream_cut|network|launch_failed|unknown
	FailureClass string    `json:"failure_class,omitempty"` // "" | "rate_limit" | "overloaded" | "quota" | "refusal" | "stream_cut"
	Reason       string    `json:"reason,omitempty"`
	Kind         string    `json:"kind,omitempty"`
	LoginCmd     string    `json:"login_cmd,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	At           time.Time `json:"at,omitempty"`
	Retries      int       `json:"retries,omitempty"`
}

// OnbCliView is one row of the supported-CLI checklist (the four CLIs the
// approved Style A prototype lists).
type OnbCliView struct {
	ID          string `json:"id"` // claude|codex|antigravity|cursor
	Name        string `json:"name"`
	Bin         string `json:"bin"`            // executable name probed on disk
	WebKind     string `json:"kind,omitempty"` // web RouterKind for router-capable CLIs
	Router      bool   `json:"router"`         // Router-capable (claude/codex/antigravity/cursor/pi/omp)
	Recommended bool   `json:"recommended"`
	InstallCmd  string `json:"install_cmd"`
	Installed   bool   `json:"installed"`
	Path        string `json:"path,omitempty"`
	Version     string `json:"version,omitempty"`
	// DesktopInstalled reports a matching desktop GUI app bundle on macOS
	// (read-only os.Stat of /Applications and ~/Applications). It is false on
	// Linux/Windows and for rows without a known desktop bundle. The web UI
	// pairs it with !Installed to show a precise "desktop app found — CLI still
	// required" hint: installing the IDE/desktop client does not install the
	// command-line binary Collie drives.
	DesktopInstalled bool `json:"desktop_installed,omitempty"`
}

// OnboardingView is the aggregate payload for the Style A guide. Engines is
// the installed Router-capable subset of Clis (same detection pass), in the
// fixed header-switcher order.
type OnboardingView struct {
	Clis      []OnbCliView       `json:"clis"`
	Engines   []RouterEngineView `json:"engines"`
	Current   string             `json:"current"`
	Model     string             `json:"model,omitempty"`
	Error     *RouterErrorView   `json:"error,omitempty"`
	ScannedAt time.Time          `json:"scanned_at"`
}

// onbCLICatalog is the fixed, approved catalog. Install commands are user-facing
// and must be the verified official public installers for each CLI; they contain
// no internal hostnames, mirrors or credentials. Rows without a trustworthy
// one-line command may leave InstallCmd empty and the web UI renders a guidance
// panel instead of a copy button.
var onbCLICatalog = []OnbCliView{
	{
		ID: "claude", Name: "Claude Code", Bin: "claude",
		WebKind: "claude", Router: true, Recommended: true,
		InstallCmd: "npm i -g @anthropic-ai/claude-code",
	},
	{
		ID: "codex", Name: "Codex", Bin: "codex",
		WebKind: "codex", Router: true,
		InstallCmd: "npm i -g @openai/codex",
	},
	{
		ID: "antigravity", Name: "Antigravity", Bin: "agy",
		WebKind: "antigravity", Router: true,
		// Official Antigravity CLI bootstrapper served from antigravity.google
		// (curl -fsSL https://antigravity.google/cli/install.sh | bash): it
		// downloads the checksum-verified flat `agy` binary into ~/.local/bin
		// and runs `agy install` for PATH/shell setup. There is no Homebrew
		// formula for this CLI; the old prototype brew one-liner was fictional
		// and must not return to the catalog.
		InstallCmd: "curl -fsSL https://antigravity.google/cli/install.sh | bash",
	},
	{
		ID: "cursor", Name: "Cursor", Bin: "cursor-agent",
		WebKind: "cursor", Router: true,
		InstallCmd: "curl https://cursor.com/install -fsS | bash",
	},
}

// onbDetectMu serializes explicit rescans (POST detect), which may run the
// slow login-shell probe and version probes. The fast GET aggregate does not
// take this lock.
var onbDetectMu sync.Mutex

// onbFastBin resolves a binary with PATH plus the usual per-user and system
// install dirs only — no login-shell probe, so a GET on a machine missing all
// four CLIs returns immediately instead of waiting on up to four 8s shells.
func onbFastBin(name, home string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, d := range []string{".local/bin", ".npm-global/bin", ".bun/bin", "bin"} {
		if p := filepath.Join(home, d, name); isFile(p) {
			return p
		}
	}
	for _, d := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
		if p := filepath.Join(d, name); isFile(p) {
			return p
		}
	}
	return ""
}

// onbDesktopAppCandidates lists the macOS desktop GUI bundle paths whose
// presence indicates the same vendor's desktop app is installed even when the
// CLI binary is missing from PATH. Every candidate is a plain os.Stat target;
// the probe never shells out. Codex rides inside the ChatGPT desktop bundle
// (ChatGPT.app/Contents/Resources/codex-cli/...), so its desktop signal is
// ChatGPT.app.
func onbDesktopAppCandidates(id, home string) []string {
	homeApps := filepath.Join(home, "Applications")
	switch id {
	case "claude":
		return []string{
			"/Applications/Claude.app",
			filepath.Join(homeApps, "Claude.app"),
		}
	case "codex":
		return []string{
			"/Applications/ChatGPT.app",
			filepath.Join(homeApps, "ChatGPT.app"),
		}
	case "antigravity":
		return []string{
			"/Applications/Antigravity.app",
			filepath.Join(homeApps, "Antigravity.app"),
		}
	case "cursor":
		return []string{
			"/Applications/Cursor.app",
			filepath.Join(homeApps, "Cursor.app"),
		}
	default:
		return nil
	}
}

// onbPathExistsAny reports whether any candidate path exists (bundle directory
// or file). It is separate from the GOOS gate so the stat logic is testable
// on Linux via t.TempDir.
func onbPathExistsAny(paths []string) bool {
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, err := tccPermGuard.stat(p); err == nil {
			return true
		}
	}
	return false
}

// onbDesktopAppInstalled is the production desktop probe: macOS only, pure
// read-only stats (a handful of syscalls, sub-millisecond). On Linux hubs
// (the default self-host topology) it is always false and the JSON field is
// omitted by omitempty.
func onbDesktopAppInstalled(id, home string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	return onbPathExistsAny(onbDesktopAppCandidates(id, home))
}

// onbVersionProbe runs `<path> --version` with a short timeout and returns the
// first trimmed line, clipped. Tests inject Server.onbVersionProbe.
func onbVersionProbe(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	if d := darwinSafeSubprocessDir(""); d != "" {
		cmd.Dir = d
	}
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			out = ee.Stderr
		}
	}
	line := strings.TrimSpace(firstLine(string(out)))
	return clipRunes(line, 80)
}

// onbResolveBin applies the test lookup seam, then the full findBin (explicit
// rescan) or the fast PATH-only lookup (initial aggregate).
func (s *Server) onbResolveBin(binName string, full bool) string {
	if s.engineLookup != nil {
		return strings.TrimSpace(s.engineLookup(binName))
	}
	if full {
		return findBin(binName, s.home)
	}
	return onbFastBin(binName, s.home)
}

// buildOnboardingView runs one catalog detection pass and snapshots the
// persisted router choice plus the latest classified error. full=true adds
// the login-shell fallback and version probes (explicit rescan).
func buildOnboardingView(s *Server, full bool) OnboardingView {
	sp := s.sup
	sp.mu.Lock()
	current := sp.st.Settings.RouterKind
	model := sp.st.Settings.RouterModel
	var errView *RouterErrorView
	if sp.routerErr != nil {
		cp := *sp.routerErr
		errView = &cp
	}
	sp.mu.Unlock()

	clis := make([]OnbCliView, 0, len(onbCLICatalog))
	engines := make([]RouterEngineView, 0, len(routerEngineWebKinds))
	desktopProbe := s.onbDesktopProbe
	if desktopProbe == nil {
		desktopProbe = onbDesktopAppInstalled
	}
	seenEngines := make(map[string]bool, len(routerEngineWebKinds))
	for _, row := range onbCLICatalog {
		view := row // copy the catalog row
		path := s.onbResolveBin(row.Bin, full)
		view.Path = path
		view.Installed = path != ""
		// Cheap read-only bundle probe on macOS; runs for both the fast GET and
		// the explicit rescan so the "desktop app but no CLI" hint is present
		// in the initial aggregate payload too.
		view.DesktopInstalled = desktopProbe(row.ID, s.home)
		if view.Installed && full {
			if s.onbVersionProbe != nil {
				view.Version = s.onbVersionProbe(row.Bin, path)
			} else {
				view.Version = onbVersionProbe(path)
			}
		}
		clis = append(clis, view)
		if row.Router {
			canon := kinds[row.WebKind]
			seenEngines[row.WebKind] = true
			engines = append(engines, RouterEngineView{
				Kind:      row.WebKind,
				Label:     agentNames[canon],
				Bin:       path,
				Installed: path != "",
			})
		}
	}
	// Include any additional Router-capable built-in engines (such as pi/omp)
	// that are installed on disk so onboarding can detect and launch them even
	// though the install checklist remains focused on the 4 primary CLIs.
	for _, webKind := range routerEngineWebKinds {
		if seenEngines[webKind] {
			continue
		}
		canon := kinds[webKind]
		if canon == "" {
			continue
		}
		path := s.onbResolveBin(binForKind(canon), full)
		engines = append(engines, RouterEngineView{
			Kind:      webKind,
			Label:     agentNames[canon],
			Bin:       path,
			Installed: path != "",
		})
	}
	// Re-order explicitly to match routerEngineWebKinds order.
	ordered := make([]RouterEngineView, 0, len(routerEngineWebKinds))
	for _, webKind := range routerEngineWebKinds {
		for _, e := range engines {
			if e.Kind == webKind {
				ordered = append(ordered, e)
				break
			}
		}
	}
	installedEngines := make([]RouterEngineView, 0, len(ordered))
	for _, e := range ordered {
		if e.Installed {
			installedEngines = append(installedEngines, e)
		}
	}

	return OnboardingView{
		Clis:      clis,
		Engines:   installedEngines,
		Current:   current,
		Model:     model,
		Error:     errView,
		ScannedAt: time.Now(),
	}
}

// superOnboarding is the fast initial aggregate (PATH-only detection).
func (s *Server) superOnboarding(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, buildOnboardingView(s, false))
}

// superOnboardingDetect is the explicit 「重新检测」 rescan: full binary
// resolution (login shell knows nvm/homebrew paths) plus version probes.
func (s *Server) superOnboardingDetect(w http.ResponseWriter, r *http.Request) {
	onbDetectMu.Lock()
	defer onbDetectMu.Unlock()
	writeJSON(w, http.StatusOK, buildOnboardingView(s, true))
}

// classifyRouterErrorCode maps raw router/CLI failure text to the stable
// onboarding error code. Keyword matching is deliberately ordered from the
// most specific (missing executable) to the most generic (launch failure).
// Both Chinese and English CLI/OS messages are covered.
func classifyRouterErrorCode(detail string) string {
	d := strings.ToLower(detail)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(d, strings.ToLower(w)) {
				return true
			}
		}
		return false
	}
	switch {
	case has("executable file not found", "command not found", "no such file or directory",
		"enoent", "not installed", "not_installed", "isn't installed", "is not installed",
		"没装", "未安装", "没有安装", "找不到命令", "无法找到该命令"):
		return "not_installed"
	case isHardBudgetOr402Error(detail) || isQuotaExhaustedError(detail):
		return "quota"
	case isRegionRestrictedError(detail):
		return "region"
	case isWorkerOverloadedError(detail):
		return "overloaded"
	case has("429", "rate limit", "rate-limit", "too many requests", "retry-after",
		"频率限制", "限流", "请求过于频繁", "触发频率", "请求次数过多"):
		return "rate"
	case isWorkerContentBlockedError(detail):
		return "refusal"
	case isWorkerStreamCutError(detail):
		return "stream_cut"
	case isCLIAuthNotSignedIn(detail) || has("unauthorized", "unauthenticated", "invalid api key", "invalid apikey",
		"api key", "apikey", "credential", "credentials", "not logged in", "not signed in",
		"please log in", "please login", "log in", "login", "sign in", "auth token",
		"token expired", "token has expired", "reauth", "authentication", "auth failed", "auth_unavailable",
		"401", "403", "permission denied", "permission_denied",
		"登录", "登陆", "未登录", "凭据", "凭证", "认证", "授权", "过期", "失效", "重新登录"):
		return "auth"
	case has("quota", "insufficient balance", "balance", "billing", "payment", "credit",
		"out of credits", "usage limit", "额度", "余额", "欠费", "账单", "充值", "配额"):
		return "quota"
	case networkTransportErrRe.MatchString(detail) || has("network", "timeout", "timed out", "dns", "connection", "网络", "超时"):
		return "network"
	case has("agent_not_ready", "failed to start", "failed to launch", "start agent",
		"launch failed", "启动失败", "无法启动", "启动 agent", "启动代理"):
		return "launch_failed"
	default:
		return "unknown"
	}
}

// classifyRouterError builds the classified view for a launch/settle failure.
func classifyRouterError(kind, detail string, retries int) *RouterErrorView {
	code := classifyRouterErrorCode(detail)
	v := &RouterErrorView{
		Code:         code,
		FailureClass: classifyEngineFailureKind(detail),
		Kind:         kind,
		Detail:       clipRunes(strings.TrimSpace(detail), 2000),
		At:           time.Now(),
		Retries:      retries,
	}
	if code == "auth" {
		spec := cliAuthSpecFor(kind)
		v.LoginCmd = spec.LoginCmd
		if isCLIAuthNotSignedIn(detail) {
			v.Reason = "not_signed_in"
		}
	}
	return v
}
