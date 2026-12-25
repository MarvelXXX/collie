package collie

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lihuanyu0w0/collie/web"
)

type Server struct {
	seen     seenPanes // panes you have opened here since they finished
	herdr    *Herdr
	token    string
	home     string
	web      fs.FS
	sup      *Super
	auths    *Auth // hub only: paired devices and computers
	node     bool  // serving the node API inside a tunnel (no auth, no super)
	isolated bool  // isolated/ephemeral mode (--isolated / COLLIE_ISOLATED)
	adoptDB  bool  // adopt herd.db from a different COLLIE_HOME or HERDR_SOCKET_PATH (--adopt / COLLIE_ADOPT_DB)

	port       int               // hub only: listening port, for addresses
	listenIP   net.IP            // hub only: bound socket IP (nil or :: = dual-stack wildcard; 0.0.0.0 = IPv4-only wildcard; specific IP = bound-only)
	localAddr  string            // hub only: local host:port for CLI and loopback links
	publicURLs []string          // hub only: addresses given with -url, shown first
	lanIfaces  func() []lanIface // optional override for tests; nil uses systemLanIfaces

	startMu            sync.Mutex
	started            map[string]time.Time        // pane → when Collie started an agent there (recorded before launch)
	firstSeen          map[string]time.Time        // pane → first observation time for non-Collie panes
	observedNames      map[string]string           // pane → latest agent name observed from herdr
	paneKinds          map[string]string           // pane → known launched agent kind (before herdr detection)
	panePrompts        map[string]string           // pane → expected initial prompt/task for concurrent disambiguation
	paneSessions       map[string]paneBoundSession // pane → explicit session binding (--resume/--conversation/--session-id)
	excludedSessions   map[string]bool             // "kind:session_id" retired or synced exclusions
	liveHerdrSess      map[string]livePaneSession  // local pane → explicit herdr agent_session snapshot
	customCommandPanes map[string]bool             // pane → started via shell custom command / TUI plugin override

	agyResuming    sync.Map // CLI history IDs currently starting in herdr
	cursorResuming sync.Map // Cursor CLI history IDs currently starting in herdr
	imgDims        imageDimCache

	quotaOnce sync.Once
	quota     *quotaManager
	quotaDir  string // optional override for tests; defaults to sup.dir
	dataDir   string // optional override for tests; defaults to sup.dir / collieDir()
	// engineLookup overrides binary resolution for the header engine switcher
	// (tests inject a deterministic map); nil uses findBin against Server.home.
	engineLookup func(binName string) string
	// onbVersionProbe overrides the best-effort `<bin> --version` probe used by
	// POST /api/super/onboarding/detect (tests inject a deterministic value).
	// Signature is (binName, resolvedPath) -> clipped version line.
	onbVersionProbe func(bin, path string) string
	// onbDesktopProbe overrides the read-only macOS desktop-app bundle probe
	// used by the onboarding checklist (tests inject a deterministic result).
	// Signature is (catalogID, serverHome) -> matching desktop bundle present.
	onbDesktopProbe func(id, home string) bool

	startRetryInterval        time.Duration // optional test override (default 600ms)
	nameTakenDelay            time.Duration // optional test override (default 150ms)
	authWatchInitialDelay     time.Duration // optional test override (default 2.5s)
	authWatchPollInterval     time.Duration // optional test override (default 1.5s)
	customCommandReadyTimeout time.Duration // optional test override (default 60s)
	customCommandPollInterval time.Duration // optional test override (default 250ms)
	remoteTitleWait           time.Duration // optional test override (default 400ms)

	bcastMu  sync.Mutex
	bcast    *stateBroadcaster
	stateRev atomic.Uint64

	superCacheMu sync.Mutex
	superCache   [2]superHTTPCacheSlot
}

func (s *Server) broadcasterRunning() bool {
	if s == nil {
		return false
	}
	s.bcastMu.Lock()
	bc := s.bcast
	s.bcastMu.Unlock()
	if bc == nil {
		return false
	}
	bc.mu.Lock()
	running := bc.running
	bc.mu.Unlock()
	return running
}

func (s *Server) markStarted(pane string) {
	local, _ := split(pane)
	now := time.Now()
	s.startMu.Lock()
	if s.started == nil {
		s.started = map[string]time.Time{}
	}
	s.started[local] = now
	if pane != local {
		s.started[pane] = now
	}
	delete(s.firstSeen, local)
	if pane != local {
		delete(s.firstSeen, pane)
	}
	if s.panePrompts != nil {
		delete(s.panePrompts, local)
		delete(s.panePrompts, pane)
	}
	if s.paneSessions != nil {
		delete(s.paneSessions, local)
		delete(s.paneSessions, pane)
	}
	if s.observedNames != nil {
		delete(s.observedNames, local)
		delete(s.observedNames, pane)
	}
	if s.customCommandPanes != nil {
		delete(s.customCommandPanes, local)
		delete(s.customCommandPanes, pane)
	}
	if s.paneKinds != nil {
		delete(s.paneKinds, local)
		delete(s.paneKinds, pane)
	}
	s.startMu.Unlock()
	s.stateRev.Add(1)

	// Retire any transcript previously claimed by this pane id (herdr reuses
	// pane ids) while keeping it marked taken so a fast restart won't steal it.
	var retired [][2]string
	claimed.Lock()
	for p, owner := range claimed.m {
		if owner != "" && (owner == pane || owner == local) {
			claimed.m[p] = ""
			if k, sid := pathSessionIDForClaim(p); k != "" && sid != "" {
				retired = append(retired, [2]string{k, sid})
			}
		}
	}
	claimed.Unlock()
	for _, r := range retired {
		s.excludeSession(r[0], r[1])
	}
	forgetAgySession(pane)
	forgetTitlePane(pane)
}

func (s *Server) startedAt(pane string) (time.Time, bool) {
	local, machine := split(pane)
	s.startMu.Lock()
	if t, ok := s.started[pane]; ok {
		s.startMu.Unlock()
		return t, true
	}
	if t, ok := s.started[local]; ok {
		s.startMu.Unlock()
		return t, true
	}
	s.startMu.Unlock()
	// Survive hub restarts: fall back to the durable worker CreatedAt recorded
	// in Super when the in-memory started map was cleared.
	if machine == "" {
		if t, ok := s.sup.localWorkerCreatedAt(pane, local); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

// agentCreatedAt returns a stable creation timestamp for an agent pane: the
// exact time Collie started it when known, the durable active worker creation
// time for local panes when in-memory state was cleared (e.g. hub restart),
// otherwise its first-observed time.
func (s *Server) agentCreatedAt(pane string, fallback time.Time) time.Time {
	local, machine := split(pane)
	s.startMu.Lock()
	if t, ok := s.started[pane]; ok && !t.IsZero() {
		s.startMu.Unlock()
		return t
	}
	if t, ok := s.started[local]; ok && !t.IsZero() {
		s.startMu.Unlock()
		return t
	}
	s.startMu.Unlock()
	if machine == "" {
		if t, ok := s.sup.localWorkerCreatedAt(pane, local); ok {
			return t
		}
	}
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if s.firstSeen == nil {
		s.firstSeen = map[string]time.Time{}
	}
	if t, ok := s.firstSeen[pane]; ok && !t.IsZero() {
		return t
	}
	s.firstSeen[pane] = fallback
	return fallback
}

func (s *Server) markCustomCommandPane(pane string) {
	if s == nil || pane == "" {
		return
	}
	local, _ := split(pane)
	s.startMu.Lock()
	if s.customCommandPanes == nil {
		s.customCommandPanes = map[string]bool{}
	}
	s.customCommandPanes[pane] = true
	if local != "" && local != pane {
		s.customCommandPanes[local] = true
	}
	s.startMu.Unlock()
	if s.herdr != nil {
		s.herdr.MarkCustomCommand(pane)
	}
}

func (s *Server) isCustomCommandPane(pane string) bool {
	if s == nil || pane == "" {
		return false
	}
	local, _ := split(pane)
	s.startMu.Lock()
	ok := s.customCommandPanes[pane] || (local != "" && s.customCommandPanes[local])
	s.startMu.Unlock()
	return ok
}

func (s *Server) pruneFirstSeen(alive map[string]bool, listed func(machine string) bool) {
	s.startMu.Lock()
	defer s.startMu.Unlock()
	for p := range s.firstSeen {
		if _, m := split(p); !alive[p] && listed(m) {
			delete(s.firstSeen, p)
		}
	}
	for p := range s.customCommandPanes {
		if _, m := split(p); !alive[p] && listed(m) {
			delete(s.customCommandPanes, p)
		}
	}
	for p := range s.paneKinds {
		if _, m := split(p); !alive[p] && listed(m) {
			delete(s.paneKinds, p)
		}
	}
}

func (s *Server) rememberPaneKind(pane, kind string) {
	kind = strings.TrimSpace(kind)
	if pane == "" || kind == "" || strings.EqualFold(kind, "shell") {
		return
	}
	local, _ := split(pane)
	s.startMu.Lock()
	if s.paneKinds == nil {
		s.paneKinds = map[string]string{}
	}
	s.paneKinds[local] = kind
	if pane != local {
		s.paneKinds[pane] = kind
	}
	s.startMu.Unlock()
}

const launchedAgentBootGrace = 2 * time.Minute

func (s *Server) knownLaunchedPane(pane string, now time.Time) (string, string, bool) {
	if s == nil || pane == "" {
		return "", "", false
	}
	local, _ := split(pane)
	s.startMu.Lock()
	kind := s.paneKinds[pane]
	if kind == "" {
		kind = s.paneKinds[local]
	}
	if kind == "" && s.paneSessions != nil {
		if b, ok := s.paneSessions[pane]; ok {
			kind = b.Kind
		} else if b, ok := s.paneSessions[local]; ok {
			kind = b.Kind
		}
	}
	started := s.started[pane]
	if started.IsZero() {
		started = s.started[local]
	}
	s.startMu.Unlock()
	kind = strings.TrimSpace(kind)
	if kind == "" || strings.EqualFold(kind, "shell") {
		return "", "", false
	}
	if s.node || (!started.IsZero() && now.Sub(started) < launchedAgentBootGrace) {
		return kind, "starting", true
	}
	return "", "", false
}

// knownAgentPane reports whether pane belongs to an active managed worker or a
// freshly launched agent pane (even before herdr detects the CLI process).
func (s *Server) knownAgentPane(pane string) (kind, status string, known bool) {
	if s == nil || pane == "" {
		return "", "", false
	}
	local, machine := split(pane)
	if k, st, ok := s.sup.knownWorkerPane(pane, local, machine); ok {
		return k, st, true
	}
	return s.knownLaunchedPane(pane, time.Now())
}

// Agent kinds Collie offers in its launcher, mapped to herdr's --kind values.
// resumeArgs open an agent on an earlier conversation of its own.
func resumeArgs(agent, session string) []string {
	if session == "" {
		return nil
	}
	switch agent {
	case "claude":
		return []string{"--resume", session}
	case "codex":
		return []string{"resume", session}
	case "agy":
		return []string{"--conversation", session}
	case "doubao", "cursor", "pi", "omp", windowsCodexKind:
		return []string{"--resume", session}
	default:
		if pluginIDRe.MatchString(agent) && !pluginReservedID[agent] {
			return []string{"--resume", session}
		}
	}
	return nil
}

var kinds = map[string]string{
	"claude":         "claude",
	"codex":          "codex",
	"antigravity":    "agy",
	"agy":            "agy",
	"doubao":         "doubao",
	"cursor":         "cursor",
	"cursor-agent":   "cursor",
	"pi":             "pi",
	"omp":            "omp",
	"oh-my-pi":       "omp",
	windowsCodexKind: windowsCodexKind,
}

// resolveTranscriptKind maps an engine/worker kind to the canonical transcript
// parser kind ("claude", "codex", "agy", windowsCodexKind, or a bridge/ACP
// kind). Built-in aliases normalize directly; standalone TUI plugins declaring
// a native detect_as ("claude", "codex", "agy") resolve to that native
// transcript parser so findTranscript, collie show, liveness checks, and
// history views share one source of truth without acquiring Super.mu.
func (s *Server) resolveTranscriptKind(kind string) string {
	kind = canonicalSessionKind(normalizeRouterLiveKind(kind))
	if kind == "" {
		return ""
	}
	if kind == "claude" || kind == "codex" || kind == "agy" || kind == windowsCodexKind {
		return kind
	}
	if s != nil {
		if p := s.localStandalonePlugin(kind); p != nil && p.Protocol == "tui" {
			if detectAs := canonicalSessionKind(p.DetectAs); detectAs == "claude" || detectAs == "codex" || detectAs == "agy" {
				return detectAs
			}
		}
	}
	return kind
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", s.rootHandler(s.static()))
	mux.HandleFunc("GET /custom.css", s.customCSS)
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		mux.Handle(m+" /api/", s.auth(http.NotFoundHandler()))
	}
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)

	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }
	api("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		if _, _, tok, fromCookie := s.identityWithToken(r); fromCookie && tok != "" {
			s.setTokenCookie(w, r, tok)
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	// Custom assistant nickname + avatar (#t17083, restrained edition).
	api("GET /api/identity", s.getIdentity)
	api("POST /api/identity", s.saveIdentity)
	// Whitelisted cross-device UI appearance & copy preferences.
	api("GET /api/ui-prefs", s.getUIPrefs)
	api("PATCH /api/ui-prefs", s.patchUIPrefs)
	api("GET /api/events", s.streamState)
	s.machineRoutes(mux, func(h http.HandlerFunc) http.Handler { return s.auth(s.routed(h)) })
	s.superRoutes(mux)
	s.peerRoutes(mux)
	s.hubRoutes(mux)
	return securityHeaders(cors(apiGzip(mux)))
}

// machineRoutes are the endpoints about one machine's panes. The hub serves
// them for its own machine and forwards the rest to the right node; a node
// serves them for itself inside the tunnel.
func (s *Server) machineRoutes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/state", wrap(s.getState))
	mux.Handle("GET /api/dirs", wrap(s.listDirs))
	mux.Handle("GET /api/file", wrap(s.readFile))
	mux.Handle("POST /api/agents", wrap(s.launchAgent))
	mux.Handle("POST /api/agents/{target}/prompt", wrap(s.promptAgent))
	mux.Handle("GET /api/panes/{id}/stream", wrap(s.streamPane))
	mux.Handle("GET /api/panes/{id}/chat", wrap(s.streamChat))
	mux.Handle("GET /api/panes/{id}/earlier", wrap(s.paneEarlier))
	mux.Handle("GET /api/panes/{id}/last", wrap(s.lastMessage))
	mux.Handle("GET /api/panes/{id}/ask", wrap(s.paneAsk))
	mux.Handle("POST /api/panes/{id}/text", wrap(s.sendText))
	mux.Handle("POST /api/panes/{id}/keys", wrap(s.sendKeys))
	mux.Handle("POST /api/workspaces/{id}/close", wrap(s.closeWorkspace))
	mux.Handle("POST /api/uploads", wrap(s.upload))
	mux.Handle("GET /api/titles", wrap(s.getTitles))
	mux.Handle("GET /api/models", wrap(s.listModels))
	mux.Handle("GET /api/agent-plugins", wrap(s.listAgentPlugins))
	mux.Handle("GET /api/quota", wrap(s.getQuota))
	mux.Handle("POST /api/quota/refresh", wrap(s.refreshQuota))
	mux.Handle("POST /api/trust", wrap(s.trustFolder))
	mux.Handle("POST /api/update", wrap(s.selfUpdate))
	mux.Handle("GET /api/transcript", wrap(s.getTranscript))
	mux.Handle("POST /api/seen", wrap(s.seenPane))
	mux.Handle("GET /api/external", wrap(s.listExternal))
	mux.Handle("GET /api/external/{id}/chat", wrap(s.streamExternal))
	mux.Handle("GET /api/external/{id}/snapshot", wrap(s.externalSnapshot))
	mux.Handle("GET /api/external/{id}/earlier", wrap(s.externalEarlier))
	mux.Handle("POST /api/external/{id}/takeover", wrap(s.takeOverExternal))
	mux.Handle("POST /api/external/{id}/send", wrap(s.sendExternal))
	mux.Handle("POST /api/codex/interrupt", wrap(s.interruptCodex))
	mux.Handle("POST /api/external/{id}/reveal", wrap(s.revealExternal))
}

// NodeRoutes is what a node serves to its hub through the tunnel.
func (s *Server) NodeRoutes() http.Handler {
	mux := http.NewServeMux()
	s.machineRoutes(mux, func(h http.HandlerFunc) http.Handler { return h })
	mux.HandleFunc("POST /api/update/relay", s.relayUpdate)
	mux.HandleFunc("POST /api/node/pane-context", s.handleNodePaneContext)
	mux.HandleFunc("POST /api/node/ensure-dir", s.handleNodeEnsureDir)
	mux.HandleFunc("GET /api/node/memory", s.handleNodeMemory)
	return mux
}

// ---------------------------------------------------------------- auth

const cookieName = "collie_token"

// cookieNameForToken derives a hub-instance-scoped cookie name so multiple
// Collie hubs on different ports of the same host never overwrite each other's
// RFC 6265 host-scoped cookie.
func cookieNameForToken(master string) string {
	master = strings.TrimSpace(master)
	if master == "" {
		return cookieName
	}
	sum := sha256.Sum256([]byte("collie-cookie:" + master))
	return cookieName + "_" + hex.EncodeToString(sum[:4])
}

func (s *Server) cookieName() string {
	if s == nil {
		return cookieName
	}
	master := s.token
	if master == "" && s.auths != nil {
		master = s.auths.master
	}
	return cookieNameForToken(master)
}

// pairedDeviceAllowed lists the worker, CLI, and sync APIs available to bare
// machine credentials. Owner controls such as pairing, Hub configuration,
// plugin installation, and live terminals require the Hub owner token or a
// browser session.
func pairedDeviceAllowed(r *http.Request, d *Device) bool {
	if d == nil || d.Kind != "machine" {
		return false
	}
	switch r.Pattern {
	case "GET /api/version", "GET /api/agent-plugins", "POST /api/update",
		"GET /api/quota", "GET /api/models", "GET /api/identity",
		"GET /api/ui-prefs", "PATCH /api/ui-prefs",
		"GET /api/memory/export", "POST /api/memory/import",
		"POST /api/super/report", "POST /api/super/reply", "POST /api/super/react",
		"POST /api/super/subscribe", "POST /api/super/stop", "POST /api/super/answer",
		"POST /api/super/spawn", "POST /api/super/send", "POST /api/super/say",
		"GET /api/super/show/{id}", "GET /api/super/list", "GET /api/super/worker/{name}",
		"GET /api/super/pins", "GET " + topicListPath, "GET /api/super/engines",
		"GET /api/super/triggers", "GET /api/super/events", "GET /api/super/search",
		"GET /api/super/earlier", "GET /api/super/notebook",
		"GET /api/super/memory", "GET /api/super/memory/file", "GET /api/super/memory/done", "GET /api/super/memory/search",
		"POST /api/super/memory", "POST /api/super/memory/task-state",
		"GET /api/super/timers", "POST /api/super/timers", "PATCH /api/super/timers/{id}", "POST /api/super/timers/{id}/delete", "POST /api/super/timers/{id}/run",
		"GET /api/super/peers", "POST /api/super/peers/{id}/ping", "POST /api/super/peers/{id}/send",
		"POST /api/super/integrations/feishu/reply", "POST /api/super/integrations/{kind}/comment",
		"POST /api/super/approvals/consume":
		return true
	default:
		return false
	}
}

func (s *Server) isOwnerInteraction(r *http.Request) bool {
	return isOwnerIdentity(s.identity(r))
}

func writeOwnerInteractionRequired(w http.ResponseWriter) {
	w.Header().Set("X-Collie-Auth", "owner_required")
	writeJSON(w, http.StatusForbidden, map[string]any{
		"code": "owner_required", "error": "sign in with the Hub owner token or a paired browser",
	})
}

func (s *Server) auth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		master, d := s.identity(r)
		if !isOwnerIdentity(master, d) && !pairedDeviceAllowed(r, d) {
			w.Header().Set("X-Collie-Auth", "required")
			writeJSON(w, 401, map[string]any{"error": "unauthorized"})
			return
		}
		if !s.node {
			// Which web app the hub serves: an open page that sees it change offers to reload.
			w.Header().Set("X-Collie-Web", s.webBuild())
		}
		h.ServeHTTP(w, r)
	})
}

var webBuildOnce struct {
	sync.Once
	v string
}

// webBuild fingerprints the web app's files.
func (s *Server) webBuild() string {
	if s.web == nil {
		return ""
	}
	webBuildOnce.Do(func() {
		h := sha256.New()
		for _, p := range []string{"index.html", "i18n.js", "cache.js", "app.js", "app-panels.js", "app-thread.js", "app-worker.js", "app-viewer.js", "app.css", "quota.js", "quota.css", "share-card.js", "share-card.css"} {
			b, _ := fs.ReadFile(s.web, p)
			h.Write(b)
		}
		webBuildOnce.v = hex.EncodeToString(h.Sum(nil)[:6])
	})
	return webBuildOnce.v
}

var authFailDelay = 400 * time.Millisecond

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct{ Token string }
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	tok := strings.TrimSpace(body.Token)
	ok := false
	if tok != "" {
		if s.auths != nil {
			master, d := s.auths.who(tok)
			if master {
				ok = true
			} else if d != nil && d.Kind == "browser" {
				ok = true
				go func() { _ = s.auths.save() }()
			}
		} else {
			a, b := sha256.Sum256([]byte(tok)), sha256.Sum256([]byte(s.token))
			ok = subtle.ConstantTimeCompare(a[:], b[:]) == 1
		}
	}
	if !ok {
		if authFailDelay > 0 {
			time.Sleep(authFailDelay)
		}
		w.Header().Set("X-Collie-Auth", "revoked")
		writeJSON(w, 401, map[string]any{"error": "invalid token"})
		return
	}
	s.setTokenCookie(w, r, tok)
	resp := map[string]any{"ok": true}
	if redir := s.resolveDefaultWebPluginRedirect(r.Context()); redir != "" {
		resp["redirect"] = redir
	}
	writeJSON(w, 200, resp)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	cn := s.cookieName()
	secure := s.requestIsHTTPS(r)
	clearCookie := func(name string) {
		http.SetCookie(w, &http.Cookie{
			Name: name, Value: "", Path: "/", HttpOnly: true,
			SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(0, 0), Secure: secure,
		})
	}
	clearCookie(cn)
	// Clear the legacy unscoped cookie only when it belongs to this hub, so
	// signing out never disturbs an older hub running on another port.
	if cn != cookieName {
		for _, c := range r.Cookies() {
			if c.Name == cookieName && c.Value != "" {
				if m, d := s.whoToken(c.Value); m || d != nil {
					clearCookie(cookieName)
					break
				}
			}
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------------------------------------------------------------- state

type AgentView struct {
	PaneID         string        `json:"pane_id"`
	WorkspaceID    string        `json:"workspace_id"`
	WorkspaceLabel string        `json:"workspace_label"`
	Name           string        `json:"name"`
	Label          string        `json:"label,omitempty"`
	Kind           string        `json:"kind"`
	Status         string        `json:"status"`
	Seen           bool          `json:"seen,omitempty"`
	LastError      string        `json:"last_error,omitempty"`
	RetryCount     int           `json:"retry_count,omitempty"`
	Cwd            string        `json:"cwd"`
	Title          string        `json:"title"`
	Topic          string        `json:"topic,omitempty"`   // the session's own title
	Session        string        `json:"session,omitempty"` // id to resume it by
	IsAgent        bool          `json:"is_agent"`
	AskSilenced    bool          `json:"ask_silenced,omitempty"`
	Machine        string        `json:"machine"`
	CreatedAt      *time.Time    `json:"created_at,omitempty"`
	Model          string        `json:"model,omitempty"`  // launch model ("" = agent default)
	Effort         string        `json:"effort,omitempty"` // launch thinking effort ("" = none/default)
	Run            *[2]string    `json:"run,omitempty"`    // model, effort Collie started it with
	Todo           *TodoProgress `json:"todo,omitempty"`   // latest structured todo progress while working
}

type PaneState struct {
	OK              bool        `json:"ok"`
	Error           string      `json:"error,omitempty"`
	Agents          []AgentView `json:"agents"`
	Shells          []AgentView `json:"shells"`
	Machines        []Machine   `json:"machines"`
	LastReadEntryID string      `json:"last_read_entry_id,omitempty"`
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Server) state(ctx context.Context) PaneState {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.stateFromSnapshot(ctx, s.fetchHerdrSnapshot(ctx))
}

func (s *Server) stateFromSnapshot(ctx context.Context, snap herdrSnapshot) PaneState {
	return s.stateFromSnapshotWithPrune(ctx, snap, true)
}

func (s *Server) stateFromSnapshotWithPrune(ctx context.Context, snap herdrSnapshot, prune bool) PaneState {
	now := time.Now()
	if s.sup != nil {
		now = s.sup.now()
	}
	return s.stateFromSnapshotWithWorkers(ctx, snap, prune, s.workerStateSnapshot(snap.workerLiveSnapshot(), now), now)
}

func (s *Server) stateFromSnapshotWithWorkers(ctx context.Context, snap herdrSnapshot, prune bool, workers workerStateSnap, pollNow time.Time) PaneState {
	machines := s.herdr.Machines()
	if snap.wsErr != nil {
		return PaneState{Error: snap.wsErr.Error(), Agents: []AgentView{}, Shells: []AgentView{}, Machines: machines, LastReadEntryID: workers.lastReadEntryID}
	}
	if snap.panesErr != nil {
		return PaneState{Error: snap.panesErr.Error(), Agents: []AgentView{}, Shells: []AgentView{}, Machines: machines, LastReadEntryID: workers.lastReadEntryID}
	}
	ws, panes, agents := snap.ws, snap.panes, snap.agents

	labels := map[string]string{}
	order := map[string]int{}
	for _, w := range ws {
		labels[w.ID] = w.Label
		order[w.ID] = w.Number
	}
	names := map[string]string{}
	for _, a := range agents {
		names[a.PaneID] = deref(a.Name)
	}

	st := PaneState{OK: true, Agents: []AgentView{}, Shells: []AgentView{}, Machines: machines, LastReadEntryID: workers.lastReadEntryID}
	paneMachines := map[string]bool{}
	for _, p := range panes {
		if _, mid := split(p.ID); mid != "" {
			paneMachines[mid] = true
		}
	}
	topics := map[string]map[string]paneSession{"": s.titlesFor("", ctx)}
	for _, m := range machines {
		if !m.Local && m.Online && paneMachines[m.ID] {
			topics[m.ID] = s.titlesFor(m.ID, ctx)
		}
	}
	for _, p := range panes {
		cwd := deref(p.ForegroundCwd)
		if cwd == "" {
			cwd = deref(p.Cwd)
		}
		v := AgentView{
			PaneID: p.ID, WorkspaceID: p.WorkspaceID, WorkspaceLabel: labels[p.WorkspaceID],
			Kind: deref(p.Agent), Status: p.AgentStatus, Cwd: cwd, Title: deref(p.Title),
			Name: names[p.ID], IsAgent: p.Agent != nil,
		}
		wk, managed := workers.byPane[p.ID]
		if managed && wk.name == routerName {
			managed = false
		}
		if !v.IsAgent {
			if managed && wk.active && isWorkerAgentKind(wk.kind) {
				v.IsAgent, v.Kind = true, wk.kind
			} else if pk, pst, ok := s.knownLaunchedPane(p.ID, pollNow); ok {
				v.IsAgent = true
				v.Kind = pk
				v.Status = pst
			}
		}
		var local string
		local, v.Machine = split(p.ID)
		if v.IsAgent {
			ps := topics[v.Machine][local]
			v.Topic, v.Session = ps.Title, ps.Session
			if managed && wk.session != "" {
				v.Session = wk.session
			}
			if r, ok := s.herdr.Run(p.ID); ok && r != nil {
				cp := *r
				v.Run = &cp // started from here
			} else if ps.Run != nil {
				cp := *ps.Run
				v.Run = &cp // started by that machine's own node
			}
		}
		if managed {
			v.Name = wk.name
		}
		if v.Name == "" {
			v.Name = v.WorkspaceLabel
		}
		if v.IsAgent && managed && wk.hasRun {
			if v.Run == nil {
				run := wk.run
				v.Run = &run
			} else {
				v.Run[0] = firstNonEmpty(strings.TrimSpace(v.Run[0]), wk.run[0])
				v.Run[1] = firstNonEmpty(cleanEffortForView(v.Run[1]), wk.run[1])
			}
		}
		if v.Run != nil {
			v.Model = strings.TrimSpace(v.Run[0])
			v.Effort = cleanEffortForView(v.Run[1])
			v.Run[0], v.Run[1] = v.Model, v.Effort
		}
		if v.IsAgent && v.Name != routerName {
			if managed {
				v.Label = wk.label
			}
			created := wk.createdAt
			if !managed || created.IsZero() {
				created = s.agentCreatedAt(p.ID, pollNow)
			}
			if !created.IsZero() {
				t := created
				v.CreatedAt = &t
			}
		}
		if v.IsAgent {
			if managed {
				v.Status, v.AskSilenced = wk.status, wk.askSilenced
				v.LastError, v.RetryCount = wk.lastError, wk.retryCount
			} else {
				v.Status = s.seen.status(p.ID, v.Status)
				if s.waiting(p.ID, v.Status) {
					v.Status = workerStatusWaiting
				}
			}
			var errCreated time.Time
			if v.CreatedAt != nil {
				errCreated = *v.CreatedAt
			}
			v.Seen = s.seen.observeError(p.ID, v.Status, errCreated)
		}
		if v.IsAgent && v.Name != routerName && v.Status == "working" {
			v.Todo = topics[v.Machine][local].Todo
		}
		if v.IsAgent {
			st.Agents = append(st.Agents, v)
		} else {
			v.Status = "shell"
			st.Shells = append(st.Shells, v)
		}
	}
	less := func(list []AgentView) func(i, j int) bool {
		return func(i, j int) bool {
			if list[i].Machine != list[j].Machine {
				return list[i].Machine < list[j].Machine
			}
			if order[list[i].WorkspaceID] != order[list[j].WorkspaceID] {
				return order[list[i].WorkspaceID] < order[list[j].WorkspaceID]
			}
			return list[i].PaneID < list[j].PaneID
		}
	}
	if prune {
		alive := map[string]bool{}
		for _, p := range panes { // shells too: an agent may not show as one yet
			alive[p.ID] = true
		}
		online := map[string]bool{"": s.herdr.MachineHerdrOK("")}
		for _, m := range machines {
			if m.Local {
				online[m.ID] = s.herdr.MachineHerdrOK("")
			} else {
				online[m.ID] = m.Online && s.herdr.MachineHerdrOK(m.ID)
			}
		}
		listed := func(m string) bool { return online[m] }
		s.herdr.pruneRuns(alive, listed)
		s.pruneFirstSeen(alive, listed)
	}
	agentLess := less(st.Agents)
	sort.SliceStable(st.Agents, func(i, j int) bool {
		ti, tj := st.Agents[i].CreatedAt, st.Agents[j].CreatedAt
		switch {
		case ti != nil && tj != nil && !ti.Equal(*tj):
			return ti.After(*tj)
		case (ti != nil) != (tj != nil):
			return ti != nil
		}
		return agentLess(i, j)
	})
	sort.SliceStable(st.Shells, less(st.Shells))
	return st
}

func (s *Server) getState(w http.ResponseWriter, r *http.Request) {
	if snap, ok := s.freshBroadcasterState(); ok {
		writePrecheckedJSONETag(w, r, snap.stateJSON, snap.stateETag)
		return
	}
	writeJSONETag(w, r, s.state(r.Context()))
}

// streamState pushes the herdr session state and the super-agent view over one
// SSE connection using a shared snapshot broadcaster so N open tabs share a
// single periodic fan-out and JSON marshal cycle.
func (s *Server) streamState(w http.ResponseWriter, r *http.Request) {
	sse, ok := newSSE(w)
	if !ok {
		return
	}
	// Reconnect quickly across Hub self-exec, including once the listener
	// has reopened after a refused connection.
	if _, err := fmt.Fprint(sse.w, "retry: 500\n\n"); err != nil {
		return
	}
	sse.f.Flush()
	bc := s.broadcaster()
	ch, unsub := bc.subscribe(s)
	defer unsub()

	skipSuperETag := strings.TrimSpace(r.URL.Query().Get("super_etag"))
	skipStateETag := strings.TrimSpace(r.URL.Query().Get("state_etag"))
	var lastSuperETag, lastStateETag, lastQuota string
	var lastHashes superSectionHashes
	var lastTopics []superTopicKey
	var lastWorkers []superWorkerKey
	var hasSentSuper bool
	var lastSeq uint64
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	for {
		snap := bc.snapshot()
		if snap.seq > 0 && snap.seq != lastSeq {
			lastSeq = snap.seq
			if snap.hasSuper && snap.superETag != lastSuperETag {
				if skipSuperETag != "" && matchesIfNoneMatch(skipSuperETag, snap.superETag) {
					lastSuperETag = snap.superETag
					lastHashes = snap.superHashes
					lastTopics = snapshotTopicKeys(snap.superTopicEntries)
					lastWorkers = snapshotWorkerKeys(snap.superWorkerEntries)
					hasSentSuper = true
					skipSuperETag = ""
				} else {
					skipSuperETag = ""
					payload := selectSSESuperPayload(snap, hasSentSuper, lastHashes, lastTopics, lastWorkers)
					lastSuperETag = snap.superETag
					lastHashes = snap.superHashes
					lastTopics = snapshotTopicKeys(snap.superTopicEntries)
					lastWorkers = snapshotWorkerKeys(snap.superWorkerEntries)
					hasSentSuper = true
					if sse.sendWithID(snap.superETag, "super", payload) != nil {
						return
					}
				}
			}
			if snap.hasQuota && string(snap.quotaJSON) != lastQuota {
				lastQuota = string(snap.quotaJSON)
				if sse.send("quota", snap.quotaJSON) != nil {
					return
				}
			}
			if snap.hasState && snap.stateETag != lastStateETag {
				if skipStateETag != "" && matchesIfNoneMatch(skipStateETag, snap.stateETag) {
					lastStateETag = snap.stateETag
					skipStateETag = ""
				} else {
					skipStateETag = ""
					lastStateETag = snap.stateETag
					if sse.sendWithID(snap.stateETag, "state", snap.stateJSON) != nil {
						return
					}
				}
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			sse.comment()
		case <-ch:
		}
	}
}

// streamPane mirrors one pane over SSE.
//
//	mode=screen: recent output with ANSI styling, for a scrollable terminal render.
//	mode=log:    recent output with soft wraps joined, for reading on narrow screens.
const screenLines = 500

func (s *Server) streamPane(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	mode := r.URL.Query().Get("mode")
	sse, ok := newSSE(w)
	if !ok {
		return
	}
	interval := 200 * time.Millisecond
	if mode == "log" {
		interval = 700 * time.Millisecond
	}
	var lastText string
	var lastWraps []int
	var lastRev uint64
	var wrapsKnown bool
	var lastSize Rect
	var sentSize Rect
	var sizeAt time.Time
	beat := time.Now()
	for {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		var (
			res   ReadResult
			wraps []int
			err   error
		)
		nextWrapsKnown := wrapsKnown
		if mode == "log" {
			res, err = s.herdr.Read(ctx, id, "recent_unwrapped", "text", 600)
		} else {
			if time.Since(sizeAt) > 2*time.Second {
				if sz, e := s.herdr.PaneSize(ctx, id); e == nil {
					lastSize = sz
				}
				sizeAt = time.Now()
			}
			res, err = s.herdr.Read(ctx, id, "recent", "ansi", screenLines)
			if err == nil {
				res.Text = trimScreenBlankTail(res.Text)
				textChanged := res.Text != lastText
				revChanged := lastText != "" && res.Revision != lastRev
				sizeChanged := lastText != "" && lastSize != sentSize
				if textChanged {
					wraps = nil
					nextWrapsKnown = false
				} else {
					wraps = lastWraps
				}
				if res.Text == "" || !strings.Contains(res.Text, "\n") {
					wraps = nil
					nextWrapsKnown = true
				} else if textChanged || revChanged || sizeChanged || !wrapsKnown {
					logical, e := s.herdr.Read(ctx, id, "recent_unwrapped", "ansi", screenLines)
					if e == nil && logical.Revision == res.Revision {
						wraps = screenSoftWraps(res.Text, trimScreenBlankTail(logical.Text))
						nextWrapsKnown = true
					} else {
						nextWrapsKnown = false
					}
				}
			}
		}
		cancel()
		if err != nil {
			var he *HerdrError
			if errors.As(err, &he) && strings.Contains(he.Code, "not_found") {
				b, _ := json.Marshal(map[string]any{"error": he.Message})
				sse.send("gone", b)
				return
			}
		} else {
			if mode != "log" {
				wrapsKnown = nextWrapsKnown
				if wrapsKnown {
					lastRev = res.Revision
				}
			}
			if res.Text != lastText || !slices.Equal(wraps, lastWraps) || (lastText != "" && lastSize != sentSize) {
				lastText, lastWraps, sentSize = res.Text, wraps, lastSize
				if mode != "log" {
					lastRev = res.Revision
				}
				frame := map[string]any{
					"text": res.Text, "revision": res.Revision, "truncated": res.Truncated,
					"cols": lastSize.Width, "rows": lastSize.Height,
				}
				if len(wraps) > 0 {
					frame["soft_wraps"] = wraps
				}
				b, _ := json.Marshal(frame)
				if sse.send("frame", b) != nil {
					return
				}
				beat = time.Now()
			}
		}
		if time.Since(beat) > 15*time.Second {
			sse.comment()
			beat = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(interval):
		}
	}
}

// screenSoftWraps returns the zero-based rows that continue a logical line.
// Compare visible characters from the bottom up because Herdr can emit
// different SGR runs around a wrap and truncated >screenLines snapshots can
// drop leading logical lines or the start of row 0. Keep the physical frame
// for rendering; if snapshots cannot be aligned, keep their row breaks intact.
func screenSoftWraps(physical, logical string) []int {
	physical = strings.ReplaceAll(stripANSI(physical), "\r\n", "\n")
	logical = strings.ReplaceAll(stripANSI(logical), "\r\n", "\n")
	if physical == logical {
		return nil
	}
	rows := strings.Split(physical, "\n")
	lines := strings.Split(logical, "\n")
	j := len(lines) - 1
	rem := lines[j]
	inWrap := false
	var wraps []int
	for i := len(rows) - 1; i >= 0; i-- {
		if j < 0 {
			return nil
		}
		row := rows[i]
		if row == "" {
			if inWrap || rem != "" {
				return nil
			}
			j--
			if j >= 0 {
				rem = lines[j]
			}
			continue
		}
		var ok bool
		rem, ok = strings.CutSuffix(rem, row)
		if !ok {
			return nil
		}
		if rem != "" {
			if i > 0 {
				wraps = append(wraps, i)
				inWrap = true
			}
		} else {
			inWrap = false
			j--
			if j >= 0 {
				rem = lines[j]
			}
		}
	}
	slices.Reverse(wraps)
	return wraps
}

// trimScreenBlankTail drops unpainted blank rows at the bottom of an ANSI
// snapshot while keeping internal blank rows and background-styled bars.
func trimScreenBlankTail(s string) string {
	for len(s) > 0 {
		i := strings.LastIndexByte(s, '\n')
		line := s[i+1:]
		if !isUnpaintedBlankRow(line) {
			break
		}
		if i < 0 {
			return ""
		}
		if i > 0 && s[i-1] == '\r' {
			i--
		}
		s = s[:i]
	}
	return s
}

func isUnpaintedBlankRow(line string) bool {
	rest := strings.ReplaceAll(line, "\x1b[0m", "")
	rest = strings.ReplaceAll(rest, "\x1b[m", "")
	for i := 0; i < len(rest); i++ {
		if rest[i] != ' ' && rest[i] != '\r' {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- actions

func failPaneInputBinding(w http.ResponseWriter, err error) {
	if errors.Is(err, errWorkerWorkspaceClosing) || errors.Is(err, errAmbiguousPaneTarget) || errors.Is(err, errTargetBindingChanged) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	var he *HerdrError
	if errors.As(err, &he) && he.Code == "invalid_target" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": he.Message})
		return
	}
	if errors.As(err, &he) && he.Code == "agent_not_found" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": he.Message})
		return
	}
	fail(w, err)
}

func keysSubmitCommand(keys []string) bool {
	for _, k := range keys {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "enter", "return":
			return true
		}
	}
	return false
}

func keysCancelCommand(keys []string) bool {
	for _, k := range keys {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "ctrl+c", "esc", "escape":
			return true
		}
	}
	return false
}

func (s *Server) sendText(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text  string `json:"text"`
		Enter bool   `json:"enter"`
	}
	if !decode(w, r, &body) {
		return
	}
	id := r.PathValue("id")
	ctx := r.Context()
	binding, err := s.beginPaneInput(ctx, id)
	if err != nil {
		failPaneInputBinding(w, err)
		return
	}
	if s.sup != nil {
		defer s.sup.endPanePrompt(binding.coordKey)
	}
	hasText := strings.TrimSpace(body.Text) != ""
	hasNewline := strings.ContainsAny(body.Text, "\r\n")
	if body.Text != "" {
		if err := s.herdr.Call(ctx, "pane.send_text", map[string]any{"pane_id": binding.paneID, "text": body.Text}, nil); err != nil {
			fail(w, err)
			return
		}
	}
	if body.Enter {
		if err := s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": binding.paneID, "keys": []string{"enter"}}, nil); err != nil {
			if s.sup != nil && body.Text != "" {
				subOnErr := hasNewline && (hasText || s.sup.hasPendingTermText(binding))
				_ = s.sup.notePaneInputDelivered(binding, subOnErr, hasText)
			}
			fail(w, err)
			return
		}
	}
	submitted := false
	if hasText && (body.Enter || hasNewline) {
		submitted = true
	} else if s.sup != nil && !hasText && (body.Enter || hasNewline) {
		submitted = s.sup.hasPendingTermText(binding)
	}
	if s.sup != nil {
		if err := s.sup.notePaneInputDelivered(binding, submitted, hasText); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "input delivered, failed to persist report invalidation: " + err.Error()})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) sendKeys(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Keys []string `json:"keys"`
	}
	if !decode(w, r, &body) {
		return
	}
	if len(body.Keys) == 0 || len(body.Keys) > 64 {
		writeJSON(w, 400, map[string]any{"error": "keys required"})
		return
	}
	id := r.PathValue("id")
	ctx := r.Context()
	binding, err := s.beginPaneInput(ctx, id)
	if err != nil {
		failPaneInputBinding(w, err)
		return
	}
	if s.sup != nil {
		defer s.sup.endPanePrompt(binding.coordKey)
	}
	if err := s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": binding.paneID, "keys": body.Keys}, nil); err != nil {
		fail(w, err)
		return
	}
	if s.sup != nil {
		submitted := false
		if keysSubmitCommand(body.Keys) {
			submitted = s.sup.hasPendingTermText(binding)
		} else if keysCancelCommand(body.Keys) {
			s.sup.clearPendingTermText(binding)
		}
		if err := s.sup.notePaneInputDelivered(binding, submitted, false); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "input delivered, failed to persist report invalidation: " + err.Error()})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) promptAgent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if !decode(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeJSON(w, 400, map[string]any{"error": "empty prompt"})
		return
	}
	target := r.PathValue("target")
	binding, err := s.beginPaneInput(r.Context(), target)
	if err != nil {
		failPaneInputBinding(w, err)
		return
	}
	if s.sup != nil {
		defer s.sup.endPanePrompt(binding.coordKey)
	}
	if err := s.herdr.Prompt(r.Context(), binding.paneID, body.Text); err != nil {
		var he *HerdrError
		if s.sup != nil && errors.As(err, &he) && (isAgentBlockedWorkingErr(he) || he.Code == "agent_not_ready") {
			if pane, stale := s.sup.workerStalePane(binding.paneID); stale && pane != "" && pane == binding.paneID {
				err = s.herdr.PromptPaneDirect(r.Context(), binding.paneID, body.Text)
			}
		}
		if err != nil {
			fail(w, err)
			return
		}
	}
	if s.sup != nil {
		if err := s.sup.notePaneInputDelivered(binding, true, true); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "prompt delivered, failed to persist report invalidation: " + err.Error()})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// launchAgent opens a fresh herdr workspace in cwd and starts an agent in its
// shell pane, optionally handing it a first task.
func (s *Server) launchAgent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind   string   `json:"kind"`
		Name   string   `json:"name"`
		Cwd    string   `json:"cwd"`
		Prompt string   `json:"prompt"`
		Label  string   `json:"label"`
		Args   []string `json:"args"`
		Model  string   `json:"model"`  // "" = the agent's own default
		Effort string   `json:"effort"` // likewise
		Bypass bool     `json:"bypass"` // default false for legacy nodes / manual Web launches
	}
	if !decode(w, r, &body) {
		return
	}
	if !modelNameRe.MatchString(body.Model) || !modelNameRe.MatchString(body.Effort) {
		writeJSON(w, 400, map[string]any{"error": "invalid model or effort"})
		return
	}
	if body.Kind == "shell" {
		s.openShell(w, r, body.Cwd, body.Label)
		return
	}
	kind, plugin, ok := s.canonicalAgentKind(body.Kind)
	if !ok {
		writeJSON(w, 400, map[string]any{"error": "unsupported agent kind"})
		return
	}
	if body.Name == "" {
		body.Name = s.freeName(r.Context(), kind)
	}
	if !nameRe.MatchString(body.Name) || (body.Name == routerName && !s.node) {
		writeJSON(w, 400, map[string]any{"error": "name must be lowercase letters, digits, - or _ (max 64), starting with a letter; 'collie' is reserved"})
		return
	}
	cwd := s.expand(body.Cwd)
	if !isDir(cwd) {
		writeJSON(w, 400, map[string]any{"error": "directory not found: " + cwd})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	label := body.Label
	if label == "" {
		label = body.Name
	}
	var effort string
	var mArgs []string
	var paneID, wsID string
	var err error
	initialPrompt := strings.TrimSpace(body.Prompt)
	if plugin != nil {
		if plugin.supportsEffort() {
			effort = strings.TrimSpace(body.Effort)
		}
		if !(plugin.Protocol == "acp" && body.Model == "" && effort == "" && contains(body.Args, "--resume")) {
			mArgs = modelArgsForPlugin(plugin, body.Model, effort)
		}
		mArgs = withBypassPlugin(mArgs, plugin, !body.Bypass)
		args := append(slices.Clone(body.Args), mArgs...)
		if plugin.Protocol == "tui" {
			if err = s.agentMissing("", kind); err == nil {
				ov := applyTUIPluginEnv(plugin.toLaunchOverride(), plugin, body.Model, effort, body.Bypass)
				paneID, wsID, err = s.startCustomCommandAgentWithPrompt(ctx, "", kind, ov, body.Name, cwd, label, args, initialPrompt)
			}
		} else {
			paneID, wsID, err = s.startAgentWithPrompt(ctx, "", kind, body.Name, cwd, label, args, initialPrompt)
		}
	} else {
		var engDefaults map[string]string
		if s.sup != nil {
			s.sup.mu.Lock()
			if s.sup.st != nil {
				engDefaults = s.sup.st.Settings.EngineDefaultEfforts
			}
			s.sup.mu.Unlock()
		}
		effort = resolveEngineEffort(body.Kind, body.Model, body.Effort, engDefaults)
		if !(isBridgeKind(kind) && body.Model == "" && body.Effort == "" && effort == "" && contains(body.Args, "--resume")) {
			mArgs = modelArgs(body.Kind, body.Model, effort)
		}
		args := append(mArgs, body.Args...)
		paneID, wsID, err = s.startAgentWithPrompt(ctx, "", kind, body.Name, cwd, label, args, initialPrompt)
	}
	if paneID != "" {
		s.herdr.RememberRun(paneID, body.Model, effort)
	}
	if err != nil {
		var he *HerdrError
		if errors.As(err, &he) && he.Code == "agent_not_ready" {
			writeJSON(w, 202, map[string]any{"pane_id": paneID, "workspace_id": wsID, "warning": "agent 启动时停在了一个对话框上，请在页面里处理"})
			return
		}
		writeJSON(w, 502, map[string]any{"error": err.Error(), "pane_id": paneID, "workspace_id": wsID})
		return
	}
	if p := strings.TrimSpace(body.Prompt); p != "" {
		// A fresh agent takes a few seconds before it takes input.
		var err error
		for wait := time.Now().Add(20 * time.Second); ; {
			err = s.herdr.Prompt(ctx, paneID, p)
			var he *HerdrError
			if err == nil || !errors.As(err, &he) || (he.Code != "agent_not_ready" && he.Code != "agent_not_found") || time.Now().After(wait) || ctx.Err() != nil {
				break
			}
			time.Sleep(1500 * time.Millisecond)
		}
		if err != nil {
			writeJSON(w, 202, map[string]any{"pane_id": paneID, "workspace_id": wsID, "warning": "已启动，但第一个任务发送失败：" + err.Error()})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"pane_id": paneID, "workspace_id": wsID})
}

// openShell opens a plain terminal: a herdr workspace in cwd, no agent.
func (s *Server) openShell(w http.ResponseWriter, r *http.Request, dir, label string) {
	cwd := s.expand(dir)
	if !isDir(cwd) {
		writeJSON(w, 400, map[string]any{"error": "directory not found: " + cwd})
		return
	}
	if label == "" {
		label = filepath.Base(cwd)
		if cwd == s.home {
			label = "~"
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	wsID, paneID, err := s.herdr.CreateWorkspace(ctx, "", cwd, label)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"pane_id": paneID, "workspace_id": wsID})
}

// preparePaneLaunch records pre-launch birth time, retires any previous claims
// for a reused pane ID, binds explicit session IDs (or initial prompt
// fingerprints), and pushes the same guard context to remote nodes BEFORE the
// agent process starts.
func (s *Server) preparePaneLaunch(ctx context.Context, machine, kind, paneID, name, cwd, initialPrompt string, args []string) string {
	kind = canonicalSessionKind(kind)
	s.markStarted(paneID)
	s.rememberPaneKind(paneID, kind)
	explicitSess := explicitSessionArg(kind, args)
	promptForMatch := ""
	if explicitSess != "" {
		s.rememberPaneSession(paneID, kind, explicitSess)
		if machine == "" && kind == "agy" {
			s.rememberAgySession(paneID, explicitSess)
		}
		if machine == "" {
			if p, _ := s.findTranscriptByExplicitID(kind, explicitSess); p != "" {
				claimTranscript(p, paneID)
			}
		}
	} else if p := strings.TrimSpace(initialPrompt); p != "" {
		promptForMatch = p
		s.rememberPanePrompt(paneID, p)
	}
	if name != "" {
		s.setObservedPaneName(paneID, name)
	}
	if machine == "" && name != "" && !isHubSystemName(name) {
		s.raiseWorkerPaneOOMScoreAdj(ctx, paneID, name)
	}
	if machine != "" {
		localPane, _ := split(paneID)
		s.syncRemotePaneContext(ctx, machine, nodePaneContext{
			PaneID:          localPane,
			Name:            name,
			Kind:            kind,
			Cwd:             cwd,
			Prompt:          promptForMatch,
			ExplicitSession: explicitSess,
			MarkStarted:     true,
			ExcludeSessions: s.collectRemoteExcludeSessions(machine),
		})
	}
	return explicitSess
}

type workspaceCreatedCtxKey struct{}

// withWorkspaceCreatedCallback attaches a hook invoked immediately after
// CreateWorkspace returns a pane and workspace ID, before readiness polling
// begins, so callers can persist IDs and react to concurrent stops right away.
func withWorkspaceCreatedCallback(ctx context.Context, fn func(paneID, wsID string)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, workspaceCreatedCtxKey{}, fn)
}

func notifyWorkspaceCreated(ctx context.Context, paneID, wsID string) {
	if ctx == nil || (paneID == "" && wsID == "") {
		return
	}
	if fn, ok := ctx.Value(workspaceCreatedCtxKey{}).(func(paneID, wsID string)); ok && fn != nil {
		fn(paneID, wsID)
	}
}

// startAgent creates a workspace in cwd and starts a herdr agent in its pane.
// An "agent_not_ready" error means the agent is up but sitting on a dialog.
func (s *Server) startAgent(ctx context.Context, machine, herdrKind, name, cwd, label string, args []string) (paneID, wsID string, err error) {
	return s.startAgentWithPrompt(ctx, machine, herdrKind, name, cwd, label, args, "")
}

func (s *Server) startAgentWithPrompt(ctx context.Context, machine, herdrKind, name, cwd, label string, args []string, initialPrompt string) (paneID, wsID string, err error) {
	paneID, wsID, _, err = s.startAgentWithAnchor(ctx, machine, herdrKind, name, cwd, label, args, initialPrompt, startAgentAnchor{})
	return paneID, wsID, err
}

func (s *Server) startAgentWithAnchor(ctx context.Context, machine, herdrKind, name, cwd, label string, args []string, initialPrompt string, anchor startAgentAnchor) (paneID, wsID string, rebound bool, err error) {
	if err := s.agentMissing(machine, herdrKind); err != nil {
		return "", "", false, err
	}
	if isBridgeKind(herdrKind) {
		paneID, wsID, err = s.startBridgeAgent(ctx, machine, herdrKind, name, cwd, label, args)
		return paneID, wsID, false, err
	}
	if machine == "" {
		if p := s.localStandalonePlugin(herdrKind); p != nil {
			if p.Protocol == "acp" {
				paneID, wsID, err = s.startBridgeAgent(ctx, "", p.ID, name, cwd, label, args)
				return paneID, wsID, false, err
			}
			paneID, wsID, err = s.startCustomCommandAgentWithPrompt(ctx, "", p.ID, p.toLaunchOverride(), name, cwd, label, args, initialPrompt)
			return paneID, wsID, false, err
		}
		if ov, _, ok := s.effectiveEngineOverride(herdrKind); ok {
			paneID, wsID, err = s.startCustomCommandAgentWithPrompt(ctx, "", herdrKind, ov, name, cwd, label, args, initialPrompt)
			return paneID, wsID, false, err
		}
	} else {
		if ov, src, ok := s.effectiveEngineOverride(herdrKind); ok && src == "settings" {
			paneID, wsID, err = s.startCustomCommandAgentWithPrompt(ctx, machine, herdrKind, ov, name, cwd, label, args, initialPrompt)
			return paneID, wsID, false, err
		}
	}
	launchArgs := append([]string(nil), args...)
	if herdrKind == "claude" && !hasClaudeSessionFlag(launchArgs) {
		// Pin fresh Claude Code sessions to an explicit UUID so concurrent
		// sessions in the same directory never need heuristic matching.
		launchArgs = append(launchArgs, "--session-id", newUUIDv4())
	}
	if herdrKind == "codex" {
		launchArgs = withCodexNoUpdateCheck(launchArgs)
	}
	s.trustForStart(ctx, machine, herdrKind, cwd, launchArgs)
	wsID, paneID, err = s.herdr.CreateWorkspace(ctx, machine, cwd, label)
	if err != nil {
		return "", "", false, err
	}
	if name != "" && paneID != "" {
		s.herdr.Remember(paneID, name)
	}
	notifyWorkspaceCreated(ctx, paneID, wsID)
	if ctx.Err() != nil {
		return paneID, wsID, false, ctx.Err()
	}
	explicitSess := s.preparePaneLaunch(ctx, machine, herdrKind, paneID, name, cwd, initialPrompt, launchArgs)
	// A brand-new shell needs a moment to reach its prompt; retry until herdr
	// accepts the pane or we run out of patience.
	params := map[string]any{"name": name, "kind": herdrKind, "pane_id": paneID, "timeout_ms": 60000}
	if len(launchArgs) > 0 {
		params["args"] = launchArgs
	}
	retryInterval := s.startRetryInterval
	if retryInterval <= 0 {
		retryInterval = 600 * time.Millisecond
	}
	startCtx, cancelStart := context.WithCancel(ctx)
	defer cancelStart()
	watchCtx, cancelWatch := context.WithCancel(ctx)
	var authMu sync.Mutex
	var detectedAuth *cliAuthWall
	var detectedQuota *WorkerQuotaExhaustedError
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		initDelay := s.authWatchInitialDelay
		if initDelay <= 0 {
			initDelay = 2500 * time.Millisecond
		}
		pollEvery := s.authWatchPollInterval
		if pollEvery <= 0 {
			pollEvery = 1500 * time.Millisecond
		}
		confirmWait := coldStartAuthWallConfirmDelay
		if s.authWatchPollInterval > 0 {
			confirmWait = pollEvery
		}
		timer := time.NewTimer(initDelay)
		defer timer.Stop()
		var firstRule string
		var firstAt time.Time
		quotaOpts := cliAuthDetectOptions{IgnoreSpans: []string{initialPrompt}}
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-timer.C:
			}
			rctx, rcancel := context.WithTimeout(watchCtx, 2*time.Second)
			rr, rerr := s.herdr.Read(rctx, paneID, "detection", "text", 0)
			rcancel()
			if rerr == nil {
				if wall, ok := detectCLIAuthWall(rr.Text); ok {
					rule := firstNonEmpty(wall.Rule, classifyCLIAuthRule(wall.Reason))
					now := time.Now()
					if firstRule == "" || firstRule != rule {
						firstRule = rule
						firstAt = now
					} else if now.Sub(firstAt) >= confirmWait {
						authMu.Lock()
						wcopy := wall
						detectedAuth = &wcopy
						authMu.Unlock()
						cancelStart()
						return
					}
				} else if qMsg, qReset, qOK := detectWorkerStartupQuotaScreen(rr.Text, quotaOpts); qOK {
					now := time.Now()
					if firstRule != workerHardQuotaRule {
						firstRule = workerHardQuotaRule
						firstAt = now
					} else if now.Sub(firstAt) >= confirmWait {
						authMu.Lock()
						detectedQuota = &WorkerQuotaExhaustedError{
							Kind:      herdrKind,
							Reason:    qMsg,
							ResetHint: qReset,
							Phase:     "init",
						}
						authMu.Unlock()
						cancelStart()
						return
					}
				} else {
					firstRule = ""
					firstAt = time.Time{}
				}
			}
			timer.Reset(pollEvery)
		}
	}()
	startLoop := func(loopCtx context.Context, limit time.Duration) error {
		deadline := time.Now().Add(limit)
		var callErr error
		for {
			callErr = s.herdr.Call(loopCtx, "agent.start", params, nil)
			var he *HerdrError
			if callErr == nil || !errors.As(callErr, &he) || he.Code == "agent_not_ready" ||
				he.Code == "agent_name_taken" || time.Now().After(deadline) || loopCtx.Err() != nil {
				return callErr
			}
			select {
			case <-loopCtx.Done():
				return loopCtx.Err()
			case <-time.After(retryInterval):
			}
		}
	}
	err = startLoop(startCtx, 10*time.Second)
	cancelWatch()
	<-watchDone
	authMu.Lock()
	foundAuth := detectedAuth
	foundQuota := detectedQuota
	authMu.Unlock()
	if foundAuth != nil {
		return paneID, wsID, false, &CLIAuthRequiredError{
			Kind:    herdrKind,
			Reason:  foundAuth.Reason,
			Rule:    foundAuth.Rule,
			Waiting: foundAuth.Waiting,
		}
	}
	if foundQuota != nil {
		return paneID, wsID, false, foundQuota
	}
	var he *HerdrError
	if err != nil && errors.As(err, &he) && he.Code == "agent_name_taken" {
		if rPane, rWS, ok, retryStart := s.resolveAgentNameTaken(ctx, machine, herdrKind, name, cwd, paneID, wsID, anchor, he); ok {
			if wsID != "" && wsID != rWS {
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
				if cerr := s.herdr.Call(closeCtx, "workspace.close", map[string]any{"workspace_id": wsID}, nil); cerr != nil && !isHerdrNotFoundErr(cerr) {
					log.Printf("startAgent %s: close unused workspace %s after re-bind: %v", name, wsID, cerr)
				}
				closeCancel()
			}
			if paneID != "" && paneID != rPane {
				s.herdr.ForgetPane(paneID)
			}
			s.herdr.Remember(rPane, name)
			notifyWorkspaceCreated(ctx, rPane, rWS)
			return rPane, rWS, true, nil
		} else if retryStart {
			delay := s.nameTakenDelay
			if delay <= 0 {
				delay = 150 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return paneID, wsID, false, ctx.Err()
			case <-time.After(delay):
			}
			err = startLoop(ctx, 3*time.Second)
		}
	}
	he = nil
	if err != nil && errors.As(err, &he) && he.Code == "agent_not_ready" && ctx.Err() == nil && s.sup == nil {
		rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
		rr, rerr := s.herdr.Read(rctx, paneID, "detection", "text", 0)
		rcancel()
		if rerr == nil {
			if wall, ok := detectCLIAuthWall(rr.Text); ok {
				return paneID, wsID, false, &CLIAuthRequiredError{
					Kind:    herdrKind,
					Reason:  wall.Reason,
					Rule:    wall.Rule,
					Waiting: wall.Waiting,
				}
			}
		}
	}
	he = nil
	if err == nil || (errors.As(err, &he) && he.Code == "agent_not_ready") {
		if machine == "" && explicitSess != "" {
			if p, _ := s.findTranscriptByExplicitID(herdrKind, explicitSess); p != "" {
				claimTranscript(p, paneID)
			}
		}
		s.herdr.Remember(paneID, name)
		if machine == "" && name != "" && !isHubSystemName(name) {
			s.raiseWorkerPaneOOMScoreAdj(ctx, paneID, name)
		}
	}
	return paneID, wsID, false, err
}

func (s *Server) collieBinFor(machine string) string {
	if machine != "" {
		if mc, err := s.herdr.machine(machine); err == nil && mc.Bin != "" {
			return mc.Bin
		}
		return "collie"
	}
	if bin := s.sup.executableBin(); bin != "" {
		return bin
	}
	bin, _ := os.Executable()
	if r, err := filepath.EvalSymlinks(bin); err == nil {
		bin = r
	}
	if bin == "" {
		return "collie"
	}
	return stableBin(bin, collieDir())
}

func (s *Server) bridgeTranscriptDir(kind string) string {
	return filepath.Join(s.collieDataDir(), "transcripts", kind)
}

// startCustomCommandAgent launches a built-in engine command override (such as
// a wrapper script) or a standalone TUI plugin inside a fresh Herdr pane via
// shell input, injecting `HERDR_AGENT=<detect_as>` so Herdr identifies the
// foreground process and applies the expected screen manifest.
func (s *Server) startCustomCommandAgent(ctx context.Context, machine, herdrKind string, ov EngineLaunchOverride, name, cwd, label string, args []string) (paneID, wsID string, err error) {
	return s.startCustomCommandAgentWithPrompt(ctx, machine, herdrKind, ov, name, cwd, label, args, "")
}

func (s *Server) startCustomCommandAgentWithPrompt(ctx context.Context, machine, herdrKind string, ov EngineLaunchOverride, name, cwd, label string, args []string, initialPrompt string) (paneID, wsID string, err error) {
	detectKind := customCommandDetectKind(ov, herdrKind)
	trustKind := herdrKind
	if !strings.EqualFold(detectKind, "none") && detectKind != "" {
		trustKind = detectKind
	}
	launchArgs := append([]string(nil), args...)
	isCodexTarget := (herdrKind == "codex" && !strings.EqualFold(detectKind, "none")) || strings.EqualFold(detectKind, "codex")
	if isCodexTarget && !hasCodexConfigKey(ov.Args, codexNoUpdateCheckKey) {
		launchArgs = withCodexNoUpdateCheck(launchArgs)
	}
	s.trustForStart(ctx, machine, trustKind, cwd, launchArgs)

	wsID, paneID, err = s.herdr.CreateWorkspace(ctx, machine, cwd, label)
	if err != nil {
		return "", "", err
	}
	if name != "" && paneID != "" {
		s.herdr.Remember(paneID, name)
	}
	notifyWorkspaceCreated(ctx, paneID, wsID)
	if ctx.Err() != nil {
		return paneID, wsID, ctx.Err()
	}
	explicitSess := s.preparePaneLaunch(ctx, machine, trustKind, paneID, name, cwd, initialPrompt, launchArgs)
	s.markCustomCommandPane(paneID)

	targetHome := s.home
	if machine != "" {
		if mc, merr := s.herdr.machine(machine); merr == nil && mc.Home != "" {
			targetHome = mc.Home
		} else {
			targetHome = ""
		}
	}
	cmdLine := buildCustomCommandLine(ov, herdrKind, launchArgs, targetHome)

	// Wait briefly for the shell PTY to initialize, then submit the launch command.
	select {
	case <-ctx.Done():
		return paneID, wsID, ctx.Err()
	case <-time.After(150 * time.Millisecond):
	}
	sendErr := s.herdr.Call(ctx, "pane.send_input", map[string]any{
		"pane_id": paneID,
		"text":    cmdLine,
		"keys":    []string{"Enter"},
	}, nil)
	if sendErr != nil {
		if e1 := s.herdr.Call(ctx, "pane.send_text", map[string]any{"pane_id": paneID, "text": cmdLine}, nil); e1 != nil {
			return paneID, wsID, e1
		}
		if e2 := s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": paneID, "keys": []string{"enter"}}, nil); e2 != nil {
			return paneID, wsID, e2
		}
	}

	expectDetect := !strings.EqualFold(detectKind, "none")
	finish := func(blocked bool) (string, string, error) {
		_ = s.herdr.Call(ctx, "agent.rename", map[string]any{"target": paneID, "name": name}, nil)
		if machine == "" && explicitSess != "" {
			if p, _ := s.findTranscriptByExplicitID(trustKind, explicitSess); p != "" {
				claimTranscript(p, paneID)
			}
		}
		s.herdr.Remember(paneID, name)
		if machine == "" && name != "" && !isHubSystemName(name) {
			s.raiseWorkerPaneOOMScoreAdj(ctx, paneID, name)
		}
		if blocked {
			return paneID, wsID, &HerdrError{Code: "agent_not_ready", Message: herdrKind + " custom command blocked on startup"}
		}
		return paneID, wsID, nil
	}

	readyTimeout := s.customCommandReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = 60 * time.Second
	}
	pollInterval := s.customCommandPollInterval
	if pollInterval <= 0 {
		pollInterval = 250 * time.Millisecond
	}
	deadline := time.Now().Add(readyTimeout)
	for poll := 0; ; poll++ {
		var info struct {
			Agent struct {
				Agent         *string `json:"agent"`
				Status        string  `json:"agent_status"`
				Ready         bool    `json:"interactive_ready"`
				LaunchPending bool    `json:"launch_pending"`
			} `json:"agent"`
		}
		if callErr := s.herdr.Call(ctx, "agent.get", map[string]any{"target": paneID}, &info); callErr == nil &&
			info.Agent.Agent != nil && *info.Agent.Agent != "" {
			got := *info.Agent.Agent
			if !expectDetect || got == detectKind || got == herdrKind {
				if info.Agent.Status == "blocked" {
					return finish(true)
				}
				if got == "codex" || detectKind == "codex" {
					if info.Agent.Ready || (!info.Agent.LaunchPending && (info.Agent.Status == "idle" || info.Agent.Status == "done")) {
						return finish(false)
					}
				} else {
					return finish(false)
				}
			}
		}
		if poll > 0 && poll%6 == 0 {
			if rr, rerr := s.herdr.Read(ctx, paneID, "recent_unwrapped", "text", 20); rerr == nil {
				if why := isCustomCommandFatalLine(rr.Text); why != "" {
					return paneID, wsID, errors.New(why)
				}
				if wall, ok := detectCLIAuthWall(rr.Text); ok {
					return paneID, wsID, &CLIAuthRequiredError{
						Kind:    herdrKind,
						Reason:  wall.Reason,
						Rule:    wall.Rule,
						Waiting: wall.Waiting,
					}
				}
				if qMsg, qReset, ok := detectWorkerStartupQuotaScreen(rr.Text, cliAuthDetectOptions{IgnoreSpans: []string{initialPrompt}}); ok {
					return paneID, wsID, &WorkerQuotaExhaustedError{
						Kind:      herdrKind,
						Reason:    qMsg,
						ResetHint: qReset,
						Phase:     "init",
					}
				}
			}
			// Standalone custom TUI without a Herdr detection hint: settle after ~1.5s if no shell error appeared.
			if !expectDetect && poll >= 6 {
				return finish(false)
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			if !time.Now().After(deadline) && errors.Is(ctx.Err(), context.Canceled) {
				return paneID, wsID, ctx.Err()
			}
			return paneID, wsID, s.customCommandTimeoutErr(ctx, paneID, herdrKind, readyTimeout)
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return paneID, wsID, s.customCommandTimeoutErr(ctx, paneID, herdrKind, readyTimeout)
			}
			return paneID, wsID, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func (s *Server) customCommandTimeoutErr(ctx context.Context, paneID, herdrKind string, timeout time.Duration) error {
	rctx := ctx
	var cancel context.CancelFunc
	if rctx == nil || rctx.Err() != nil {
		rctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
	}
	if rr, rerr := s.herdr.Read(rctx, paneID, "recent_unwrapped", "text", 20); rerr == nil {
		if why := isCustomCommandFatalLine(rr.Text); why != "" {
			return errors.New(why)
		}
		if wall, ok := detectCLIAuthWall(rr.Text); ok {
			return &CLIAuthRequiredError{
				Kind:    herdrKind,
				Reason:  wall.Reason,
				Rule:    wall.Rule,
				Waiting: wall.Waiting,
			}
		}
		if qMsg, qReset, ok := detectWorkerStartupQuotaScreen(rr.Text, cliAuthDetectOptions{}); ok {
			return &WorkerQuotaExhaustedError{
				Kind:      herdrKind,
				Reason:    qMsg,
				ResetHint: qReset,
				Phase:     "init",
			}
		}
		if why := deathReason(rr.Text); why != "" {
			return errors.New(why)
		}
	}
	durLabel := timeout.String()
	if timeout >= time.Second && timeout%time.Second == 0 {
		durLabel = fmt.Sprintf("%ds", int(timeout/time.Second))
	}
	return fmt.Errorf("%s custom command did not become ready in time (%s)", herdrKind, durLabel)
}

// startBridgeAgent starts `collie _bridge <kind>` inside a fresh Herdr pane
// without modifying Herdr's built-in agent kinds. The bridge drives the agent's
// ACP stdio server and reports lifecycle state back to Herdr via
// `pane.report_agent`.
func (s *Server) startBridgeAgent(ctx context.Context, machine, kind, name, cwd, label string, args []string) (paneID, wsID string, err error) {
	wsID, paneID, err = s.herdr.CreateWorkspace(ctx, machine, cwd, label)
	if err != nil {
		return "", "", err
	}
	if name != "" && paneID != "" {
		s.herdr.Remember(paneID, name)
	}
	notifyWorkspaceCreated(ctx, paneID, wsID)
	if ctx.Err() != nil {
		return paneID, wsID, ctx.Err()
	}
	s.preparePaneLaunch(ctx, machine, kind, paneID, name, cwd, "", args)
	cmdArgs := []string{s.collieBinFor(machine), "_bridge", kind, "--name", name}
	if machine == "" {
		if dir := s.bridgeTranscriptDir(kind); dir != "" {
			if home := filepath.Dir(filepath.Dir(dir)); home != "" {
				cmdArgs = append(cmdArgs, "--collie-home", home)
			}
		}
	}
	cmdArgs = append(cmdArgs, args...)
	quoted := make([]string, len(cmdArgs))
	for i, a := range cmdArgs {
		quoted[i] = shellQuote(a)
	}
	cmdLine := strings.Join(quoted, " ")

	// Wait briefly for the shell PTY to initialize, then launch the bridge.
	select {
	case <-ctx.Done():
		return paneID, wsID, ctx.Err()
	case <-time.After(150 * time.Millisecond):
	}
	sendErr := s.herdr.Call(ctx, "pane.send_input", map[string]any{
		"pane_id": paneID,
		"text":    cmdLine,
		"keys":    []string{"Enter"},
	}, nil)
	if sendErr != nil {
		if e1 := s.herdr.Call(ctx, "pane.send_text", map[string]any{"pane_id": paneID, "text": cmdLine}, nil); e1 != nil {
			return paneID, wsID, e1
		}
		if e2 := s.herdr.Call(ctx, "pane.send_keys", map[string]any{"pane_id": paneID, "keys": []string{"enter"}}, nil); e2 != nil {
			return paneID, wsID, e2
		}
	}

	fatalPrefix := "[" + kind + "-bridge] fatal:"
	deadline := time.Now().Add(45 * time.Second)
	for poll := 0; ; poll++ {
		var info struct {
			Agent struct {
				Agent  *string `json:"agent"`
				Status string  `json:"agent_status"`
			} `json:"agent"`
		}
		if callErr := s.herdr.Call(ctx, "agent.get", map[string]any{"target": paneID}, &info); callErr == nil &&
			info.Agent.Agent != nil && *info.Agent.Agent == kind {
			_ = s.herdr.Call(ctx, "agent.rename", map[string]any{"target": paneID, "name": name}, nil)
			s.herdr.Remember(paneID, name)
			if machine == "" && name != "" && !isHubSystemName(name) {
				s.raiseWorkerPaneOOMScoreAdj(ctx, paneID, name)
			}
			if info.Agent.Status == "blocked" {
				return paneID, wsID, &HerdrError{Code: "agent_not_ready", Message: kind + " agent blocked on startup"}
			}
			return paneID, wsID, nil
		}
		if poll > 0 && poll%6 == 0 {
			if rr, rerr := s.herdr.Read(ctx, paneID, "recent_unwrapped", "text", 20); rerr == nil {
				for _, l := range strings.Split(rr.Text, "\n") {
					if i := strings.Index(l, fatalPrefix); i >= 0 {
						fatalLine := strings.TrimSpace(l[i:])
						if hardQuotaLineMatches(fatalLine) && !transientRateBurstRe.MatchString(fatalLine) {
							return paneID, wsID, &WorkerQuotaExhaustedError{
								Kind:      kind,
								Reason:    clip(fatalLine, 200),
								ResetHint: extractQuotaResetHint(fatalLine),
								Phase:     "init",
							}
						}
						return paneID, wsID, errors.New(fatalLine)
					}
				}
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			if rr, rerr := s.herdr.Read(ctx, paneID, "recent_unwrapped", "text", 20); rerr == nil {
				if why := deathReason(rr.Text); why != "" {
					return paneID, wsID, errors.New(why)
				}
			}
			return paneID, wsID, errors.New(kind + " bridge did not become ready in time")
		}
		select {
		case <-ctx.Done():
			return paneID, wsID, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *Server) closeWorkspace(w http.ResponseWriter, r *http.Request) {
	if err := s.herdr.Call(r.Context(), "workspace.close", map[string]any{"workspace_id": r.PathValue("id")}, nil); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------------------------------------------------------------- helpers

func (s *Server) expand(p string) string { return expandIn(s.home, p) }

// expandIn resolves "~", "~/x" and relative paths against a home directory.
// It uses "/" so it works for paths on another (Unix) machine too.
func expandIn(home, p string) string {
	p = strings.TrimSpace(p)
	switch {
	case p == "" || p == "~":
		return home
	case strings.HasPrefix(p, "~/"):
		return path.Join(home, p[2:])
	case !strings.HasPrefix(p, "/"):
		return path.Join(home, p)
	}
	return path.Clean(p)
}

func (s *Server) tilde(p string) string {
	if p == s.home {
		return "~"
	}
	if strings.HasPrefix(p, s.home+"/") {
		return "~" + p[len(s.home):]
	}
	return p
}

func isDir(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

// ensureWorkerDirLocal guarantees that a worker's target cwd exists locally by
// running mkdir -p when missing. If creation fails (e.g. permission denied,
// read-only root, or an existing regular file at that path), it falls back to
// home (~) with a clear explanation instead of failing the spawn.
func ensureWorkerDirLocal(dir, home string) (resolved string, created bool, fallbackNote string, err error) {
	dir = strings.TrimSpace(dir)
	home = strings.TrimSpace(home)
	if strings.ContainsRune(dir, 0) {
		return "", false, "", fmt.Errorf("invalid directory path")
	}
	if dir == "" {
		dir = home
	}
	if dir == "" {
		return "", false, "", errors.New("directory path is empty")
	}
	if isDir(dir) {
		return dir, false, "", nil
	}
	mkErr := os.MkdirAll(dir, 0o755)
	if mkErr == nil && isDir(dir) {
		return dir, true, "", nil
	}
	if mkErr == nil {
		mkErr = errors.New("path is not a directory")
	}
	if home != "" && dir != home && isDir(home) {
		note := fmt.Sprintf("目录 %s 不存在且无法自动创建（%v），已回退到家目录 %s", dir, mkErr, home)
		return home, false, note, nil
	}
	return "", false, "", fmt.Errorf("directory %s does not exist and could not be created: %w", dir, mkErr)
}

func isMissingDirErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "directory not found") ||
		strings.Contains(low, "does not exist") ||
		strings.Contains(low, "no such file or directory") ||
		strings.Contains(low, "not a directory") ||
		strings.Contains(low, "invalid cwd") ||
		strings.Contains(low, "enoent")
}

func (s *Server) handleNodeEnsureDir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if !decode(w, r, &body) {
		return
	}
	dir := s.expand(body.Path)
	resolved, created, fallbackNote, err := ensureWorkerDirLocal(dir, s.home)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"cwd":           resolved,
		"created":       created,
		"fallback":      fallbackNote != "",
		"fallback_note": fallbackNote,
	})
}

func (s *Server) ensureRemoteDir(ctx context.Context, machine, dir string) (resolved string, created bool, fallbackNote string, handled bool) {
	if s == nil || s.herdr == nil || machine == "" {
		return dir, false, "", false
	}
	client, err := s.herdr.Client(machine)
	if err != nil || client == nil {
		return dir, false, "", false
	}
	payload, err := json.Marshal(map[string]string{"path": dir})
	if err != nil {
		return dir, false, "", false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node/api/node/ensure-dir", bytes.NewReader(payload))
	if err != nil {
		return dir, false, "", false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return dir, false, "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dir, false, "", false
	}
	var out struct {
		Cwd          string `json:"cwd"`
		Created      bool   `json:"created"`
		Fallback     bool   `json:"fallback"`
		FallbackNote string `json:"fallback_note"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil || strings.TrimSpace(out.Cwd) == "" {
		return dir, false, "", false
	}
	return out.Cwd, out.Created, out.FallbackNote, true
}

func init() {
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	_ = mime.AddExtensionType(".png", "image/png")
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

type staticAsset struct {
	raw          []byte
	gz           []byte
	hash         string
	etag         string
	gzETag       string
	contentType  string
	compressible bool
}

// hubManifestNames returns the PWA manifest name and <=16-rune short_name.
// Without an explicit alias (or duplicating "Collie"), both remain "Collie".
func hubManifestNames(alias string) (name, shortName string) {
	a := stripControlChars(alias)
	if a == "" || strings.EqualFold(a, "Collie") {
		return "Collie", "Collie"
	}
	low := strings.ToLower(a)
	if strings.HasPrefix(low, "collie · ") || strings.HasPrefix(low, "collie·") || strings.HasPrefix(low, "collie - ") {
		name = a
	} else {
		name = "Collie · " + a
	}
	if rs := []rune(name); len(rs) > 16 {
		return name, strings.TrimRight(string(rs[:15]), " ·-") + "…"
	}
	return name, name
}

func (s *Server) serveDynamicManifest(w http.ResponseWriter, r *http.Request) bool {
	if s == nil || s.herdr == nil {
		return false
	}
	name, shortName := hubManifestNames(s.herdr.MachineAlias(""))
	if name == "Collie" && shortName == "Collie" {
		return false
	}
	baseBytes, err := fs.ReadFile(s.web, "manifest.webmanifest")
	if err != nil {
		return false
	}
	var doc map[string]any
	if err := json.Unmarshal(baseBytes, &doc); err != nil || doc == nil {
		return false
	}
	doc["name"], doc["short_name"] = name, shortName
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false
	}
	out = append(out, '\n')
	sum := sha256.Sum256(out)
	base := hex.EncodeToString(sum[:8])
	w.Header().Add("Vary", "Accept-Encoding")
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	var body []byte
	tag := `"` + base + `"`
	useGzip := r.Header.Get("Range") == "" && acceptsGzip(r)
	if useGzip {
		var buf bytes.Buffer
		if zw, zerr := gzip.NewWriterLevel(&buf, gzip.BestCompression); zerr == nil {
			if _, werr := zw.Write(out); werr == nil {
				if cerr := zw.Close(); cerr == nil && buf.Len() > 0 && buf.Len() < len(out) {
					body = buf.Bytes()
					tag = `"` + base + `-gz"`
				}
			}
		}
	}
	if len(body) == 0 {
		useGzip = false
		body = out
	}
	w.Header().Set("ETag", tag)
	if etagMatches(r, tag) {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	if useGzip {
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return true
}

func isCompressibleStatic(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".html", ".js", ".css", ".svg", ".webmanifest":
		return true
	}
	return false
}

func acceptsGzip(r *http.Request) bool {
	ae := r.Header.Get("Accept-Encoding")
	if ae == "" {
		return false
	}
	for _, part := range strings.Split(ae, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tok, params, hasParams := strings.Cut(part, ";")
		tok = strings.ToLower(strings.TrimSpace(tok))
		if tok != "gzip" {
			continue
		}
		if !hasParams {
			return true
		}
		q := 1.0
		for _, kv := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(kv, "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = parsed
				}
			}
		}
		return q > 0
	}
	return false
}

func (s *Server) static() http.Handler {
	if s.web == nil {
		return http.NotFoundHandler()
	}
	files := http.FileServerFS(s.web)
	// Embedded files have no modification time, so browsers would guess how
	// long to keep them and run an old app.js after an upgrade. Tag each file
	// by its content, cache its gzipped representation in memory, and negotiate
	// Content-Encoding with distinct ETags for compressed vs raw responses.
	var cache sync.Map
	buildHash := web.AssetBuildHash(s.web)
	buildAsset := func(p string, b []byte, keepRaw bool) *staticAsset {
		sum := sha256.Sum256(b)
		base := hex.EncodeToString(sum[:8])
		ct := mime.TypeByExtension(path.Ext(p))
		if ct == "" {
			ct = http.DetectContentType(b)
		}
		a := &staticAsset{
			hash:         base,
			etag:         `"` + base + `"`,
			gzETag:       `"` + base + `-gz"`,
			contentType:  ct,
			compressible: isCompressibleStatic(p),
		}
		if keepRaw {
			a.raw = b
		}
		if a.compressible && len(b) > 0 {
			var buf bytes.Buffer
			zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
			if err == nil {
				if _, werr := zw.Write(b); werr == nil {
					if cerr := zw.Close(); cerr == nil && buf.Len() > 0 && buf.Len() < len(b) {
						a.gz = buf.Bytes()
					}
				}
			}
		}
		return a
	}
	loadAsset := func(p string) *staticAsset {
		if v, ok := cache.Load(p); ok {
			return v.(*staticAsset)
		}
		b, err := fs.ReadFile(s.web, p)
		if err != nil {
			return nil
		}
		a := buildAsset(p, b, false)
		actual, _ := cache.LoadOrStore(p, a)
		return actual.(*staticAsset)
	}
	loadIndexWithCustomCSS := func() *staticAsset {
		const key = "index.html+custom"
		if v, ok := cache.Load(key); ok {
			return v.(*staticAsset)
		}
		b, err := fs.ReadFile(s.web, "index.html")
		if err != nil {
			return nil
		}
		if !bytes.Contains(b, []byte("/custom.css")) {
			headClose := []byte("</head>")
			if idx := bytes.Index(b, headClose); idx >= 0 {
				var buf bytes.Buffer
				buf.Grow(len(b) + len(customCSSLinkTag) + 1)
				buf.Write(b[:idx])
				buf.WriteString(customCSSLinkTag)
				buf.WriteByte('\n')
				buf.Write(b[idx:])
				b = buf.Bytes()
			} else {
				b = append(append([]byte(nil), b...), []byte(customCSSLinkTag)...)
			}
		}
		a := buildAsset("index.html", b, true)
		actual, _ := cache.LoadOrStore(key, a)
		return actual.(*staticAsset)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if p == "manifest.webmanifest" && s.serveDynamicManifest(w, r) {
			return
		}
		var a *staticAsset
		if p == "index.html" && s.hasCustomCSS() {
			a = loadIndexWithCustomCSS()
		} else {
			a = loadAsset(p)
		}
		if a != nil {
			if a.compressible {
				w.Header().Add("Vary", "Accept-Encoding")
			}
			useGzip := a.compressible && len(a.gz) > 0 && r.Header.Get("Range") == "" && acceptsGzip(r)
			tag := a.etag
			if useGzip {
				tag = a.gzETag
			}
			w.Header().Set("ETag", tag)
			qv := r.URL.Query().Get("v")
			isVersionedImmutable := p != "index.html" && p != "manifest.webmanifest" && qv != "" && (qv == a.hash || (buildHash != "" && qv == buildHash))
			if strings.HasPrefix(p, "vendor/katex/fonts/") || isVersionedImmutable {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			if etagMatches(r, tag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if useGzip {
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Type", a.contentType)
				w.Header().Set("Content-Length", strconv.Itoa(len(a.gz)))
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(a.gz)
				}
				return
			}
			if len(a.raw) > 0 {
				w.Header().Set("Content-Type", a.contentType)
				w.Header().Set("Content-Length", strconv.Itoa(len(a.raw)))
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(a.raw)
				}
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}

// crossSite reports a request made by a page from another origin: another
// hub's web app showing this hub's sessions.
func crossSite(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" || o == "null" {
		return false
	}
	u, err := url.Parse(o)
	return err != nil || u.Host != r.Host
}

// cors lets another hub's page (the browser shows several hubs in one
// sidebar) call this hub's API. Such calls carry the token themselves. No
// Access-Control-Allow-Credentials: a page asking to send our cookie fails
// the preflight, so allowing any origin hands nothing to a page that doesn't
// already hold a token.
func cors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if crossSite(r) && strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/peer/") {
			hd := w.Header()
			hd.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			hd.Add("Vary", "Origin")
			hd.Set("Access-Control-Expose-Headers", "X-Collie-Web, X-Collie-Auth, X-File-Kind, X-File-Size, X-File-Path, X-File-Thumb, X-Thumb-Mime, X-Image-Width, X-Image-Height, X-Collie-Resolved-Path, ETag, Content-Disposition, Content-Range, Accept-Ranges")
			if r.Method == http.MethodOptions {
				hd.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PATCH, DELETE")
				hd.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Range, If-None-Match")
				hd.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		h.ServeHTTP(w, r)
	})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		writeJSON(w, 400, map[string]any{"error": "invalid JSON body"})
		return false
	}
	return true
}

func fail(w http.ResponseWriter, err error) {
	code := 502
	var he *HerdrError
	if errors.As(err, &he) {
		code = 409
		if strings.Contains(he.Code, "not_found") {
			code = 404
		}
	}
	writeJSON(w, code, map[string]any{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

type sseWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func newSSE(w http.ResponseWriter) (*sseWriter, bool) {
	f, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	f.Flush()
	return &sseWriter{w, f}, true
}

func (s *sseWriter) send(event string, data []byte) error {
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	s.f.Flush()
	return nil
}

func (s *sseWriter) sendWithID(id, event string, data []byte) error {
	if id == "" {
		return s.send(event, data)
	}
	if _, err := fmt.Fprintf(s.w, "id: %s\nevent: %s\ndata: %s\n\n", id, event, data); err != nil {
		return err
	}
	s.f.Flush()
	return nil
}

func (s *sseWriter) comment() { fmt.Fprint(s.w, "event: ping\ndata: {}\n\n"); s.f.Flush() }
