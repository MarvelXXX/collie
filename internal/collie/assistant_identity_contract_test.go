package collie

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestAssistantIdentityFrontendContract pins the restrained custom-nickname /
// avatar feature (#t17083) and the Pals avatar sync (#t17085) across every
// shipped surface: the embedded web app, the generated GitHub Pages demo
// (docs/demo, produced by scripts/demo.sh), the browser-only demo mock
// (scripts/demo/demo.js + its copied docs/demo/demo.js), and the Go route
// wiring. Runtime/security behavior is covered by identity_test.go,
// identity_api_test.go and assistant_avatar_peer_sync_test.go; this test
// guards the static wiring that the isolated-Hub agent-browser verification
// exercises end to end.
func TestAssistantIdentityFrontendContract(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..")
	read := func(rel string) string {
		t.Helper()
		raw, err := readWebBundleFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}

	appBytes, err := readWebAllAppJS(filepath.Join(root, "web"))
	if err != nil {
		t.Fatalf("read web app+panels: %v", err)
	}
	app := string(appBytes)
	demoAppBytes, err := readWebAllAppJS(filepath.Join(root, "docs", "demo"))
	if err != nil {
		t.Fatalf("read demo app+panels: %v", err)
	}
	demoApp := string(demoAppBytes)
	css := read("web/app.css")
	demoCSS := read("docs/demo/app.css")
	i18n := read("web/i18n.js")
	demoMock := read("scripts/demo/demo.js")
	builtDemoMock := read("docs/demo/demo.js")
	serverGo := read("internal/collie/server.go")
	peerAPI := read("internal/collie/peer_api.go")
	identityGo := read("internal/collie/identity.go")

	// 1) Default mark contract. Both hub and demo derive COLLIE_ICON_SRC from the
	//    document's versioned <link rel="icon"> (falling back to /icon.svg or
	//    relative icon.svg under /collie/demo/) so cold boot never double-fetches
	//    an unversioned /icon.svg.
	if want := "const COLLIE_ICON_SRC = versionedIconSrc();\n  const COLLIE_DEFAULT_ICON_HTML = `<img src=\"${esc(COLLIE_ICON_SRC)}\" alt=\"\">`;"; !strings.Contains(app, want) {
		t.Fatalf("web/app.js must derive COLLIE_DEFAULT_ICON_HTML from versioned COLLIE_ICON_SRC")
	}
	if !strings.Contains(demoApp, "const COLLIE_ICON_SRC = versionedIconSrc();") {
		t.Fatalf("docs/demo/app.js must stay synced with versioned COLLIE_ICON_SRC")
	}
	if !strings.Contains(read("scripts/demo.sh"), `s#"/icon.svg"#"icon.svg"#g`) {
		t.Fatal("scripts/demo.sh must rewrite quoted \"/icon.svg\" strings for the Pages subpath")
	}

	// 2) Identity API wiring, client-side crop/compress pipeline and the
	//    settings card + Pals surfaces. Every marker must exist in both the
	//    embedded app and the generated demo app (demo.sh only rewrites path
	//    prefixes, never feature code).
	appMarkers := []string{
		`api("/api/identity")`,
		`api("/api/identity", { method: "POST", body: patch })`,
		// Strict bitmap data-URL allowlist (SVG / external URLs never match).
		`/^data:image\/(?:png|jpeg|webp);base64,[A-Za-z0-9+/]+={0,2}$/`,
		`function processAvatarFile(file)`,
		`const side = Math.min(sw, sh);`, // center-crop square
		`canvas.width = IDENTITY_AVATAR_PX`,
		`for (const q of [0.92, 0.85, 0.78, 0.7, 0.6, 0.5, 0.4])`, // WebP quality ladder <= 48KiB
		`accept="image/png,image/jpeg,image/webp"`,
		`id="prefs-identity-card"`,
		`data-identity-act="upload"`,
		`data-identity-act="restore"`,
		`data-identity-act="save-name"`,
		`id="id-name-input"`,
		`id="id-avatar-file"`,
		`id="id-name-cnt"`,
		`collie.banner.act.retrying`,
		`{ name: identityDisplayName() }`,
		`identityDisplayName()`,
		// Bitmap opt-out of the legacy dark-mode icon invert.
		`class="av-bitmap"`,
		// The sidebar chat-entry icon (#nav-collie) is an assistant surface and
		// must repaint with the custom identity; the top brand marks stay fixed.
		`$("#nav-collie .nav-ico")`,
		`navIco.innerHTML = collieAvatarImgHTML()`,
		`function sideChatCollieLabel()`,
		`function syncNavCollieLabel()`,
		`$("#nav-collie .name")`,
		`$("#rail-collie")`,
		`side.chatCollieName`,
		`syncNavCollieLabel();`,
		// Thread drawer, topic previews, global search hits, quote labels and
		// delete preview must follow the custom nickname with HTML escaping.
		`const threadWhoLabel = (e) => (e?.role === "user" ? tx("common.you", "你") : identityDisplayName());`,
		`const quoteWhoLabel = (who) => {`,
		`const who = h.role === "user" ? tx("common.you", "你") : h.role === "event" ? tx("peer.searchHitWho", "狗友") : identityDisplayName();`,
		`<span class="ss-who ${h.role === "user" ? "user" : h.role === "event" ? "task" : "collie"}">${esc(who)}</span>`,
		`window.__collieRefreshSearchResults?.();`,
		`function syncReplyDraftWho()`,
		`const who = item.role === "user" ? tx("common.you", "你") : item.role === "event" ? tx("collie.taskCard", "任务动态") : identityDisplayName();`,
		// Pals modal keeps quiet personalization jump entry while omitting
		// bulky per-row avatar chrome; chat rows still show synced pal avatars.
		`pm-link-quiet`,
		`data-peer-goto-prefs`,
		`peer.prefsLink`,
		// The Collie 名片 avatar helper remains live-identity backed.
		`function patchPeerCardAvatar()`,
		`box.innerHTML = collieAvatarImgHTML()`,
		// Boot loaders (fire-and-forget with repaint on arrival).
		"loadIdentity();",
		"loadPeerAvatarMap();",
		// Avatar src is always HTML-escaped before injection.
		`<img src="${esc(src)}" alt=""${avatarIsRasterSrc(src) ? ' class="av-bitmap"' : ""}>`,
		// Peer-note rows resolve the sender pal's synced avatar.
		`function collieRowAvatarHTML(e)`,
		`tone === "peer-note"`,
	}
	for _, want := range appMarkers {
		if !strings.Contains(app, want) {
			t.Errorf("web/app.js missing identity contract marker %q", want)
		}
		if !strings.Contains(demoApp, want) {
			t.Errorf("docs/demo/app.js (generated) missing synced marker %q", want)
		}
	}
	// Regression: patchPeerCardAvatar must not resolve the card mark through
	// the async peers caches with a `||` fallback. After a reset clears
	// peerHubAvatarSrc, a previously opened modal's stale
	// intModalDraft.data.hub_avatar (old custom data URL) would otherwise be
	// resurrected on card reopen while every other surface shows default.
	staleChain := `peerHubAvatarSrc || intModalDraft?.data?.hub_avatar`
	if strings.Contains(app, staleChain) || strings.Contains(demoApp, staleChain) {
		t.Errorf("patchPeerCardAvatar must render collieAvatarImgHTML() directly; stale draft chain %q must be removed", staleChain)
	}

	// 3) i18n keys for the new copy exist in BOTH dictionaries (the parity
	//    test enforces key-set equality for every tx() literal; these pin the
	//    feature's own keys so a rename cannot silently drop one side).
	for _, key := range []string{
		`"identity.cardSub"`,
		`"identity.upload"`,
		`"identity.restoreDefault"`,
		`"identity.saveName"`,
		`"identity.nameLabel"`,
		`"identity.namePlaceholder"`,
		`"identity.nameHint"`,
		`"identity.avatarHint"`,
		`"identity.errBadImage"`,
		`"identity.errImageTooBig"`,
		`"identity.resetToast"`,
		`"identity.nameSavedToast"`,
		`"identity.avatarSavedToast"`,
		`"collie.banner.workingName"`,
		`"side.chatCollieName"`,
		`"peer.cardCustomize"`,
		`"peer.cardCustomizeSub"`,
		`"peer.cardAvatarAria"`,
		`"peer.rowAvatarAlt"`,
	} {
		if n := strings.Count(i18n, key+":"); n != 2 {
			t.Errorf("web/i18n.js key %s must appear once in zh and once in en (got %d)", key, n)
		}
	}

	// 4) CSS contract: new layout classes plus the dark-mode invert opt-out
	//    for bitmap avatars, in both the embedded and demo stylesheets.
	cssMarkers := []string{
		`img.av-bitmap { object-fit: cover; }`,
		`:root:not([data-theme="light"]) .avatar img.av-bitmap,`,
		`:root[data-theme="dark"] .avatar img.av-bitmap,`,
		`:root:not([data-theme="light"]) .nav-ico img.av-bitmap,`,
		`:root[data-theme="dark"] .nav-ico img.av-bitmap { filter: none; }`,
		`.id-card-sub {`,
		`.id-card { display: flex; align-items: flex-start; gap: 22px; padding: 16px; flex-wrap: wrap; }`,
		`.id-av-preview {`,
		`.id-name-input {`,
		`.id-char-cnt.is-over`,
		`@media (max-width: 560px)`,
		`.pm-link-quiet {`,
	}
	for _, want := range cssMarkers {
		if !strings.Contains(css, want) {
			t.Errorf("web/app.css missing identity CSS marker %q", want)
		}
		if !strings.Contains(demoCSS, want) {
			t.Errorf("docs/demo/app.css (generated) missing identity CSS marker %q", want)
		}
	}

	// 5) Demo mock parity: the browser-only demo must answer the identity
	//    endpoints with the real view shape/error codes, default to Collie's
	//    own name & monochrome line mark, and seed synced avatars on every
	//    demo pal. The route must be registered before the generic POST
	//    {ok:true} fallback (it is an explicit equality branch earlier in the
	//    interceptor).
	demoMarkers := []string{
		`const demoIdentity = {`,
		`name: "Collie",`,
		`assistant_name: "",`,
		`assistant_avatar: "",`,
		`max_name_runes: 32,`,
		`max_avatar_bytes: 65536,`,
		`p === "/api/identity" && method === "GET"`,
		`p === "/api/identity" && method === "POST"`,
		`body.reset === true`,
		`error: "assistant_name_invalid"`,
		`error: "assistant_avatar_invalid"`,
		`hub_avatar: demoIdentity.assistant_avatar`,
		`avatar: "avatars/pine.png"`,
		`avatar: "avatars/plum.png"`,
		`avatar: "avatars/terracotta.png"`,
		`demoAvatarDataRe`,
		`demoAvatarFixtureRe`,
	}
	for _, want := range demoMarkers {
		if !strings.Contains(demoMock, want) {
			t.Errorf("scripts/demo/demo.js missing demo identity marker %q", want)
		}
		if !strings.Contains(builtDemoMock, want) {
			t.Errorf("docs/demo/demo.js (copied by demo.sh) missing demo identity marker %q", want)
		}
	}
	// The identity POST branch must precede the generic POST fallback.
	idPostIdx := strings.Index(demoMock, `p === "/api/identity" && method === "POST"`)
	genericPostIdx := strings.LastIndex(demoMock, `if (method === "POST") return json({ ok: true });`)
	if idPostIdx < 0 || genericPostIdx < 0 || idPostIdx > genericPostIdx {
		t.Fatalf("demo.js /api/identity POST branch (%d) must precede generic POST fallback (%d)", idPostIdx, genericPostIdx)
	}

	// 6) Go route + security constants wiring.
	for _, want := range []string{
		`api("GET /api/identity", s.getIdentity)`,
		`api("POST /api/identity", s.saveIdentity)`,
		`mux.Handle("POST /api/peer/card", s.peerAuth(s.peerCard, peerAuthInbox))`,
		`MaxAssistantNameRunes = 32`,
		`MaxAssistantAvatarBytes = 64 << 10`,
		`image/svg+xml`, // SVG must remain documented/rejected by the sniff gate
	} {
		switch {
		case strings.Contains(want, "api/identity") || strings.Contains(want, "api/peer/card"):
			if !strings.Contains(serverGo, want) && !strings.Contains(peerAPI, want) {
				t.Errorf("Go route wiring missing %q (server.go / peer_api.go)", want)
			}
		case strings.Contains(want, "MaxAssistant"):
			if !strings.Contains(identityGo, want) {
				t.Errorf("identity.go missing constant %q", want)
			}
		default:
			if !strings.Contains(identityGo, want) {
				t.Errorf("identity.go must keep the SVG rejection contract marker %q", want)
			}
		}
	}
}

// TestAssistantIdentitySidebarChatTitle verifies at runtime (Node + vm) that
// the top-left main chat entry (#nav-collie .name) and collapsed rail entry
// (#rail-collie title / aria-label) follow the customized assistant nickname,
// fall back to default "Collie" when cleared/reset, stay consistent across
// zh/en language switches, and never write nicknames through innerHTML.
func TestAssistantIdentitySidebarChatTitle(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("abs root: %v", err)
	}
	script := `
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");
const { readWebAppJS } = require(path.join(process.cwd(), "scripts/web-bundle.cjs"));

const i18nSrc = fs.readFileSync(path.join(process.cwd(), "web/i18n.js"), "utf8");
const appSrc = readWebAppJS(process.cwd());

function makeEl(attrs = {}) {
  const map = new Map(Object.entries(attrs));
  let _innerHTML = "";
  let _innerHTMLWrites = 0;
  return {
    textContent: "",
    title: "",
    dataset: {},
    get innerHTML() { return _innerHTML; },
    set innerHTML(v) { _innerHTML = String(v); _innerHTMLWrites++; },
    get innerHTMLWrites() { return _innerHTMLWrites; },
    getAttribute(k) { return map.has(k) ? map.get(k) : null; },
    setAttribute(k, v) { map.set(k, String(v)); },
  };
}

const navName = makeEl({ "data-i18n": "side.chatCollie" });
const navIco = makeEl();
const planTitle = makeEl();
const railCollie = makeEl({ "data-i18n-title": "side.chatCollie", "data-i18n-aria": "side.chatCollie" });

const bySelector = {
  "#nav-collie .name": navName,
  "#nav-collie .nav-ico": navIco,
  ".plan-title": planTitle,
  "#rail-collie": railCollie,
};

const doc = {
  documentElement: { lang: "zh-CN", dataset: {} },
  body: {},
  title: "Collie",
  querySelector(sel) { return bySelector[sel] || null; },
  querySelectorAll(sel) {
    if (sel === "[data-i18n]") return [navName];
    if (sel === "[data-i18n-title]") return [railCollie];
    if (sel === "[data-i18n-aria]") return [railCollie];
    return [];
  },
};

const win = {
  document: doc,
  navigator: { language: "zh-CN" },
  localStorage: { getItem: () => null, setItem: () => {} },
  addEventListener: () => {},
};
win.window = win;
win.globalThis = win;

vm.runInNewContext(i18nSrc, win, { filename: "web/i18n.js" });
const I = win.CollieI18n;
assert.ok(I, "CollieI18n should be loaded");

// Extract the real identity helpers from bundled web/app.js so this test
// exercises the exact production implementation.
function extractRange(src, startMarker, endMarker) {
  const s = src.indexOf(startMarker);
  const e = src.indexOf(endMarker, s);
  assert.ok(s >= 0 && e > s, "failed to locate " + startMarker + " .. " + endMarker);
  return src.slice(s, e);
}

const identityCore = extractRange(
  appSrc,
  "const COLLIE_ICON_SRC =",
  "async function processAvatarFile("
);
const identityChrome = extractRange(
  appSrc,
  "function sideChatCollieLabel()",
  "let _dayBoundsAt = 0"
);

let postRes = { name: "Collie", assistant_name: "", assistant_avatar: "", default_name: "Collie", max_name_runes: 32, max_avatar_bytes: 65536 };
const appCtx = {
  window: win,
  document: doc,
  versionedIconSrc: () => "/icon.svg",
  $: (sel) => bySelector[sel] || null,
  esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;", "'": "&#39;" }[c])),
  tx: (k, zh, vars) => I.t(k, vars, zh),
  api: async (url, opts) => {
    if (url === "/api/identity" && opts && opts.method === "POST") {
      const body = opts.body || {};
      if (body.reset) {
        postRes = { ...postRes, name: "Collie", assistant_name: "", assistant_avatar: "" };
      } else if (typeof body.assistant_name === "string") {
        const trimmed = body.assistant_name.trim();
        postRes = { ...postRes, assistant_name: trimmed, name: trimmed || "Collie" };
      }
      return { ...postRes };
    }
    return { ...postRes };
  },
  loadPeerAvatarMap: async () => {},
  renderSide: () => { appCtx.syncNavCollieLabel(); },
  renderSuper: () => {},
  renderThreadDrawer: () => {},
  renderPrefs: () => {},
  intModal: null,
  intModalKind: "",
};
const probeCode = identityCore + "\n" + identityChrome + "\n" +
  "globalThis.applyIdentityView = applyIdentityView;\n" +
  "globalThis.applyIdentityToChrome = applyIdentityToChrome;\n" +
  "globalThis.saveIdentityPatch = saveIdentityPatch;\n" +
  "globalThis.syncNavCollieLabel = syncNavCollieLabel;\n" +
  "globalThis.sideChatCollieLabel = sideChatCollieLabel;\n";
appCtx.globalThis = appCtx;
vm.runInNewContext(probeCode, appCtx, { filename: "identity-sidebar-probe.js" });

I.onChange(() => { appCtx.renderSide(); });

(async () => {
  // 1) Default zh & en fallback when nickname is empty.
  I.setLang("zh", { persist: false, notify: true });
  assert.equal(navName.textContent, "和 Collie 对话");
  assert.equal(railCollie.title, "和 Collie 对话");
  assert.equal(railCollie.getAttribute("aria-label"), "和 Collie 对话");

  I.setLang("en", { persist: false, notify: true });
  assert.equal(navName.textContent, "Chat with Collie");
  assert.equal(railCollie.title, "Chat with Collie");
  assert.equal(railCollie.getAttribute("aria-label"), "Chat with Collie");

  // 2) Saving custom nickname "Nexus" immediately updates sidebar + rail in both locales.
  I.setLang("zh", { persist: false, notify: true });
  await appCtx.saveIdentityPatch({ assistant_name: "Nexus" });
  assert.equal(navName.textContent, "和 Nexus 对话");
  assert.equal(railCollie.title, "和 Nexus 对话");
  assert.equal(railCollie.getAttribute("aria-label"), "和 Nexus 对话");
  assert.equal(planTitle.textContent, "Nexus");

  // 3) Switching language while custom nickname is active preserves nickname (applyDOM must not leave hardcoded Collie).
  I.setLang("en", { persist: false, notify: true });
  assert.equal(navName.textContent, "Chat with Nexus");
  assert.equal(railCollie.title, "Chat with Nexus");
  assert.equal(railCollie.getAttribute("aria-label"), "Chat with Nexus");

  I.setLang("zh", { persist: false, notify: true });
  assert.equal(navName.textContent, "和 Nexus 对话");

  // 4) Clearing nickname (empty string) immediately reverts to default "Collie".
  await appCtx.saveIdentityPatch({ assistant_name: "" });
  assert.equal(navName.textContent, "和 Collie 对话");
  assert.equal(railCollie.title, "和 Collie 对话");
  assert.equal(railCollie.getAttribute("aria-label"), "和 Collie 对话");

  // 5) Restoring default ({ reset: true }) immediately reverts to default "Collie".
  await appCtx.saveIdentityPatch({ assistant_name: "阿牧" });
  assert.equal(navName.textContent, "和 阿牧 对话");
  await appCtx.saveIdentityPatch({ reset: true });
  assert.equal(navName.textContent, "和 Collie 对话");

  // 6) XSS safety: HTML-like nickname is written via textContent/title/aria-label only, never innerHTML.
  const payload = '<img src=x onerror="alert(1)">';
  await appCtx.saveIdentityPatch({ assistant_name: payload });
  assert.equal(navName.textContent, "和 " + payload + " 对话");
  assert.equal(navName.innerHTMLWrites, 0, "#nav-collie .name must never use innerHTML");
  assert.equal(railCollie.innerHTMLWrites, 0, "#rail-collie must never use innerHTML");
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`
	out, err := runNodeTest(t, root, script)
	if err != nil {
		t.Fatalf("sidebar chat title runtime test failed: %v\n%s", err, out)
	}
}

// TestAssistantIdentityThreadDrawerAndSearchLiveSync exercises the full bundled
// web/app.js in Node + vm to verify that custom assistant nicknames apply across
// thread drawer rows/branch refs/target banners/quotes, topic previews, global
// search chat hits, composer quote drafts, and delete-message previews; refresh
// immediately on save/clear/reset while drawer & search remain open; survive
// zh/en language switches; and HTML-escape nicknames everywhere.
func TestAssistantIdentityThreadDrawerAndSearchLiveSync(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("abs root: %v", err)
	}
	script := `
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");
const { readWebAppJS } = require(path.join(process.cwd(), "scripts/web-bundle.cjs"));

const i18nSrc = fs.readFileSync(path.join(process.cwd(), "web/i18n.js"), "utf8");
const appSrc = readWebAppJS(process.cwd());

function makeClassList() {
  const s = new Set();
  return {
    add: (...xs) => xs.forEach((x) => s.add(x)),
    remove: (...xs) => xs.forEach((x) => s.delete(x)),
    toggle: (x, f) => { const on = f === undefined ? !s.has(x) : !!f; on ? s.add(x) : s.delete(x); return on; },
    contains: (x) => s.has(x),
  };
}

const els = new Map();
function makeEl(id = "", tag = "DIV") {
  const attrs = new Map(), listeners = new Map();
  let _html = "", _txt = "";
  const el = {
    id, tagName: tag, localName: tag.toLowerCase(), nodeType: 1,
    hidden: false, disabled: false, open: false, checked: false, value: "", title: "", tabIndex: 0,
    scrollLeft: 0, scrollTop: 0, scrollWidth: 0, clientWidth: 0, scrollHeight: 0, clientHeight: 0,
    style: { setProperty() {}, removeProperty() {}, getPropertyValue: () => "" },
    dataset: {}, classList: makeClassList(), children: [],
    get innerHTML() { return _html; }, set innerHTML(v) { _html = String(v ?? ""); },
    get textContent() { return _txt; }, set textContent(v) { _txt = String(v ?? ""); },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) { attrs.delete(k); },
    hasAttribute(k) { return attrs.has(k); },
    addEventListener(t, fn) { if (!listeners.has(t)) listeners.set(t, []); listeners.get(t).push(fn); },
    removeEventListener() {},
    querySelector(sel) {
      if (sel.startsWith("#")) return getEl(sel);
      return getEl((el.id || "el") + "::" + sel);
    },
    querySelectorAll: () => [],
    closest: () => null,
    contains: () => false,
    focus() {}, blur() {}, scrollIntoView() {}, setSelectionRange() {}, remove() {},
    showModal() { el.open = true; },
    close() { el.open = false; },
    append(...cs) { el.children.push(...cs); },
    prepend(...cs) { el.children.unshift(...cs); },
    appendChild(c) { el.children.push(c); return c; },
    insertBefore(c) { el.children.push(c); return c; },
    replaceChildren(...cs) { el.children = cs; },
    after() {}, before() {},
    animate: () => ({ finished: Promise.resolve(), cancel() {}, onfinish: null }),
    getBoundingClientRect: () => ({ top: 0, left: 0, right: 400, bottom: 300, width: 400, height: 300 }),
  };
  return el;
}
function getEl(sel) {
  if (!els.has(sel)) els.set(sel, makeEl(sel.startsWith("#") ? sel.slice(1) : sel));
  return els.get(sel);
}

let identityState = {
  name: "Collie", assistant_name: "", assistant_avatar: "",
  default_name: "Collie", max_name_runes: 32, max_avatar_bytes: 65536,
};
const deletePreviewPayload = {
  ids: ["e1", "e2"],
  items: [
    { id: "e1", role: "user", text: "Check latency" },
    { id: "e2", role: "collie", text: "Latency is healthy" },
  ],
  queued_ids: [],
};

const storage = new Map();
const ctx = vm.createContext({
  console, Math, Date, JSON, RegExp, Set, Map, Array, Object, String, Number, Boolean, Error, Promise, URL, URLSearchParams,
  encodeURIComponent, decodeURIComponent, parseInt, parseFloat, isNaN, isFinite,
  setTimeout: () => 1, clearTimeout() {}, setInterval: () => 1, clearInterval() {},
  requestAnimationFrame: (fn) => { fn(0); return 1; }, cancelAnimationFrame() {},
  queueMicrotask: (fn) => Promise.resolve().then(fn),
  performance: { now: () => 1000 },
  innerWidth: 1440, innerHeight: 900, devicePixelRatio: 2,
  visualViewport: { width: 1440, height: 900, offsetTop: 0, scale: 1, addEventListener() {}, removeEventListener() {} },
  scrollTo() {}, open() {}, getSelection: () => ({ isCollapsed: true, toString: () => "" }),
  navigator: { platform: "MacIntel", language: "zh-CN", languages: ["zh-CN"], userAgent: "Test", clipboard: { writeText: async () => {} } },
  location: { origin: "http://127.0.0.1:7788", href: "http://127.0.0.1:7788/#/collie", hash: "#/collie", pathname: "/", search: "" },
  history: { replaceState() {}, pushState() {} },
  localStorage: { getItem: (k) => (storage.has(k) ? storage.get(k) : null), setItem: (k, v) => storage.set(k, String(v)), removeItem: (k) => storage.delete(k) },
  sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
  matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
  getComputedStyle: () => ({ getPropertyValue: () => "", paddingLeft: "14px", paddingRight: "14px", paddingTop: "12px", paddingBottom: "12px" }),
  addEventListener() {}, removeEventListener() {}, dispatchEvent() {},
  fetch: async (url, opts = {}) => {
    const u = String(url || "");
    const method = String(opts.method || "GET").toUpperCase();
    const body = opts.body ? JSON.parse(opts.body) : {};
    if (u.endsWith("/api/identity") && method === "POST") {
      if (body.reset) {
        identityState = { ...identityState, name: "Collie", assistant_name: "", assistant_avatar: "" };
      } else if (typeof body.assistant_name === "string") {
        const trimmed = body.assistant_name.trim();
        identityState = { ...identityState, assistant_name: trimmed, name: trimmed || "Collie" };
      }
      return { ok: true, status: 200, headers: { get: () => "" }, json: async () => ({ ...identityState }), text: async () => JSON.stringify(identityState) };
    }
    if (u.endsWith("/api/identity")) {
      return { ok: true, status: 200, headers: { get: () => "" }, json: async () => ({ ...identityState }), text: async () => JSON.stringify(identityState) };
    }
    if (u.endsWith("/api/chat/delete")) {
      return { ok: true, status: 200, headers: { get: () => "" }, json: async () => deletePreviewPayload, text: async () => JSON.stringify(deletePreviewPayload) };
    }
    return { ok: true, status: 200, headers: { get: () => "" }, json: async () => ({}), text: async () => "{}" };
  },
  EventSource: function () { this.close = () => {}; this.addEventListener = () => {}; },
  AbortController: function () { this.signal = {}; this.abort = () => {}; },
  MutationObserver: function () { this.observe = () => {}; this.disconnect = () => {}; },
  ResizeObserver: function () { this.observe = () => {}; this.disconnect = () => {}; },
  IntersectionObserver: function () { this.observe = () => {}; this.disconnect = () => {}; },
  CustomEvent: function (t, o) { this.type = t; this.detail = o?.detail; },
  Event: function (t) { this.type = t; },
  HTMLElement: function () {},
  HTMLDialogElement: function () {},
  Element: function () {},
  Node: { ELEMENT_NODE: 1, TEXT_NODE: 3 },
  CSS: { escape: (s) => String(s), supports: () => false },
  document: {
    hidden: false, visibilityState: "visible", activeElement: null,
    documentElement: {
      lang: "zh-CN", dataset: {}, classList: makeClassList(),
      style: { setProperty() {}, removeProperty() {} },
      getAttribute: () => "light", setAttribute() {}, removeAttribute() {},
    },
    body: makeEl("body", "BODY"),
    head: makeEl("head", "HEAD"),
    querySelector: (sel) => (sel === ".chat-delete" ? null : getEl(sel)),
    querySelectorAll: () => [],
    getElementById: (id) => getEl("#" + id),
    createElement: (tag) => {
      const el = makeEl("", tag.toUpperCase());
      if (tag.toLowerCase() === "dialog") {
        const turn = makeEl("del-turn", "INPUT");
        turn.checked = true;
        turn.parentElement = makeEl("del-turn-wrap", "LABEL");
        turn.nextElementSibling = makeEl("del-turn-lbl", "SPAN");
        const list = makeEl("del-list", "UL");
        const cancelBtn = makeEl("del-cancel", "BUTTON");
        const confirmBtn = makeEl("del-confirm", "BUTTON");
        el._delList = list;
        el.querySelector = (s) => {
          if (s === '[value="turn"]') return turn;
          if (s === "ul") return list;
          if (s === ".confirm") return confirmBtn;
          if (s === "footer button") return cancelBtn;
          return makeEl("", "DIV");
        };
      }
      return el;
    },
    createTextNode: (t) => ({ nodeType: 3, textContent: String(t) }),
    addEventListener() {}, removeEventListener() {},
  },
});
ctx.window = ctx;
ctx.globalThis = ctx;

vm.runInContext(i18nSrc, ctx, { filename: "web/i18n.js" });
const bootMarker = "  boot();\n})();";
assert.equal(appSrc.includes(bootMarker), true, "boot marker present in web/app.js");

const expose = [
  "  window.__ID_TEST = {",
  "    saveIdentityPatch, applyIdentityView, applyIdentityToChrome, identityDisplayName,",
  "    threadWhoLabel, quoteWhoLabel, computeReplyThreads, setReply,",
  "    renderSuperQuoteHtml, buildSuperQuoteInfo, confirmChatDelete,",
  "    setSup: (s) => { sup = normSup(s); },",
  "    openSearchWithHits: (q, hits) => {",
  "      $('#super-search-input').value = q;",
  "      searchQuery = q; searchHits = hits; searchTotal = hits.length; searchHasMore = false;",
  "      superSearchOpen = true; window.__collieRefreshSearchResults();",
  "    },",
  "  };",
].join("\n");
vm.runInContext(appSrc.replace(bootMarker, expose + "\n})();"), ctx, { filename: "web/app.js" });
vm.runInContext(require("./scripts/web-bundle.cjs").readWebAppPanelsJS(), ctx, { filename: "web/app-panels.js" });
const T = ctx.__ID_TEST;
const I = ctx.CollieI18n;

// Seed a thread with an assistant reply, a branched reply referencing an assistant
// parent, a root quote with canonical server who="Collie", and a missing older root.
const now = Date.now();
const entries = [
  { id: "e1", role: "user", text: "Check cache hit rate", at: new Date(now - 120000).toISOString(), topic: "Cache audit", re: { entry: "e0", who: "Collie", text: "Previous audit note", excerpt: true } },
  { id: "e2", role: "collie", text: "Hit rate is 96.4%", at: new Date(now - 90000).toISOString(), topic: "Cache audit", re: { entry: "e1", who: "你", text: "Check cache hit rate" } },
  { id: "e3", role: "user", text: "What about p99?", at: new Date(now - 60000).toISOString(), topic: "Cache audit", re: { entry: "e2", who: "Collie", text: "Hit rate is 96.4%" } },
  { id: "e4", role: "collie", text: "p99 is 14ms", at: new Date(now - 30000).toISOString(), topic: "Cache audit", re: { entry: "e2", who: "Collie", text: "Hit rate is 96.4%" } },
];
const topics = [{
  root_id: "e0",
  latest_id: "e4",
  latest_role: "collie",
  latest_at: entries[3].at,
  entry_ids: ["e1", "e2", "e3", "e4"],
  parent_ids: { e2: "e1", e3: "e2", e4: "e2" },
  total_count: 5,
  reply_count: 4,
  branch_count: 1,
  topic: "Cache audit",
  title: "Cache audit",
  preview: "p99 is 14ms",
  preview_role: "collie",
  missing_root: { id: "e0", who: "Collie", text: "Older root summary" },
}];
T.setSup({
  router: { status: "idle", alive: true },
  entries,
  topics,
  threads: [],
  workers: [],
  pending: [],
  pinned: [],
});

const searchHits = [
  { id: "e1", role: "user", at: entries[0].at, snippet: "Check cache hit rate" },
  { id: "e2", role: "collie", at: entries[1].at, snippet: "Hit rate is 96.4%" },
  { id: "e9", role: "event", at: entries[2].at, snippet: "Pal pinged" },
];

(async () => {
  I.setLang("zh", { persist: false, notify: false });

  // 1) Open search panel and composer quote draft under default identity.
  T.openSearchWithHits("cache", searchHits);
  T.setReply(entries[1], { focus: false });

  const ssList = getEl("#super-search-list");
  const reDraftWho = getEl("#re-draft").querySelector(".re-who");

  assert.equal(T.computeReplyThreads(entries).allThreads.get("e0").preview, "Collie：p99 is 14ms");
  assert.ok(ssList.innerHTML.includes('<span class="ss-who collie">Collie</span>'), "search hit shows default Collie");
  assert.ok(ssList.innerHTML.includes('<span class="ss-who user">你</span>'), "search user hit shows 你");
  assert.ok(ssList.innerHTML.includes('<span class="ss-who task">狗友</span>'), "search event hit shows 狗友");
  assert.equal(reDraftWho.textContent, "Collie", "composer quote draft shows default Collie");

  // 2) Save custom nickname "Nexus" while search panel and quote draft are OPEN.
  await T.saveIdentityPatch({ assistant_name: "Nexus" });

  assert.equal(T.computeReplyThreads(entries).allThreads.get("e0").preview, "Nexus：p99 is 14ms", "topic preview cache invalidates and updates to Nexus");

  assert.ok(ssList.innerHTML.includes('<span class="ss-who collie">Nexus</span>'), "open search panel immediately updates assistant hit to Nexus");
  assert.ok(!ssList.innerHTML.includes('<span class="ss-who collie">Collie</span>'), "open search panel drops stale Collie hit label");
  assert.ok(ssList.innerHTML.includes('<span class="ss-who user">你</span>'), "search user hit remains 你");
  assert.ok(ssList.innerHTML.includes('<span class="ss-who task">狗友</span>'), "search event hit remains 狗友");
  assert.equal(reDraftWho.textContent, "Nexus", "open composer quote draft updates to Nexus");

  // Main chat quote rendering: internal canonical "Collie" maps to Nexus; external author "Collie" & pick "你选择了" stay verbatim.
  const thInfo = T.computeReplyThreads(entries);
  const byId = thInfo.byId;
  const intQi = T.buildSuperQuoteInfo({ entry: "e2", who: "Collie", text: "Hit rate is 96.4%" }, "e3", 2, "", null, entries, thInfo, thInfo, { isUserEntry: true });
  const intQuoteHtml = T.renderSuperQuoteHtml(intQi, entries[2], byId, thInfo, thInfo);
  assert.ok(intQuoteHtml.includes('<span class="re-who">Nexus</span>'), "internal assistant quote renders custom nickname");

  const extQi = T.buildSuperQuoteInfo({ who: "Collie", text: "Quoted external message" }, "e_ext", 0, "", null, entries, thInfo, thInfo, { isUserEntry: true });
  const extQuoteHtml = T.renderSuperQuoteHtml(extQi, { id: "e_ext", role: "user", text: "hi" }, byId, thInfo, thInfo);
  assert.ok(extQuoteHtml.includes('<span class="re-who">Collie</span>'), "external quote author named Collie must stay verbatim");

  const pickQi = T.buildSuperQuoteInfo({ entry: "e2", who: "你选择了", text: "「继续」" }, "e_pick", 0, "", null, entries, thInfo, thInfo, { isUserEntry: true });
  const pickQuoteHtml = T.renderSuperQuoteHtml(pickQi, { id: "e_pick", role: "user", text: "继续" }, byId, thInfo, thInfo);
  assert.ok(pickQuoteHtml.includes('<span class="re-who">你选择了</span>'), "decision pick quote who must stay verbatim");

  // Delete-message preview dialog reflects custom nickname via textContent.
  ctx.document.body.children = [];
  await T.confirmChatDelete("e2");
  const delDialog = ctx.document.body.children.find((c) => c && c.tagName === "DIALOG");
  assert.ok(delDialog, "confirmChatDelete mounts a dialog");
  assert.equal(delDialog._delList.children.length, 2);
  assert.equal(delDialog._delList.children[0].textContent, "你 · Check latency");
  assert.equal(delDialog._delList.children[1].textContent, "Nexus · Latency is healthy");

  // 3) Switching language while custom nickname is active keeps Nexus and translates user/pal labels.
  I.setLang("en", { persist: false, notify: false });
  ctx.window.__collieRefreshSearchLang();
  assert.ok(ssList.innerHTML.includes('<span class="ss-who collie">Nexus</span>'), "en search keeps Nexus");
  assert.ok(ssList.innerHTML.includes('<span class="ss-who user">You</span>'), "en search translates user to You");
  assert.ok(ssList.innerHTML.includes('<span class="ss-who task">Pal</span>'), "en search translates event to Pal");

  I.setLang("zh", { persist: false, notify: false });

  // 4) XSS safety: HTML-like nickname is strictly escaped in search hits.
  const payload = '<img src=x onerror="alert(1)">';
  const escaped = '&lt;img src=x onerror=&quot;alert(1)&quot;&gt;';
  await T.saveIdentityPatch({ assistant_name: payload });
  assert.ok(ssList.innerHTML.includes('<span class="ss-who collie">' + escaped + '</span>'), "search hit HTML-escapes custom nickname");
  assert.ok(!ssList.innerHTML.includes(payload), "search hit must never contain unescaped HTML payload");

  // 5) Clearing and resetting custom nickname immediately revert all open surfaces to "Collie".
  await T.saveIdentityPatch({ assistant_name: "" });
  assert.ok(ssList.innerHTML.includes('<span class="ss-who collie">Collie</span>'), "clearing nickname reverts open search to Collie");
  assert.equal(reDraftWho.textContent, "Collie", "clearing nickname reverts open quote draft to Collie");

  await T.saveIdentityPatch({ assistant_name: "阿牧" });
  assert.ok(ssList.innerHTML.includes('<span class="ss-who collie">阿牧</span>'));
  await T.saveIdentityPatch({ reset: true });
  assert.ok(ssList.innerHTML.includes('<span class="ss-who collie">Collie</span>'), "resetting identity reverts open search to Collie");
  assert.equal(T.computeReplyThreads(entries).allThreads.get("e0").preview, "Collie：p99 is 14ms");
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`
	out, err := runNodeTest(t, root, script)
	if err != nil {
		t.Fatalf("thread drawer & search live-sync runtime test failed: %v\n%s", err, out)
	}
}
