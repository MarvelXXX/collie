  // ───────────────────────────── Unified Minimalist Right Floating Side Card（「小本本」）
  const NOTES_COMPACT_PLANS = 2, NOTES_COMPACT_FILES = 2, NOTES_COMPACT_TIMERS = 1, THREADS_COMPACT_ACTIVE = 3;
  const NOTES_TABS = ["threads", "pins"], NOTES_REF_KEYS = ["plans", "files", "timers"];
  const NP_ICON_EXPAND = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M14 4h6v6M10 20H4v-6M20 4l-6.5 6.5M4 20l6.5-6.5"/></svg>';
  const NP_ICON_SHRINK = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 14h6v6M20 10h-6V4M14 10l6.5-6.5M10 14l-6.5 6.5"/></svg>';
  const notesPane = $("#notes-pane"), notesScrim = $("#notes-scrim"), notesBtn = $("#open-notes-btn");
  const npTabsEl = $("#np-tabs"), npTabThreadsBtn = $("#np-tab-threads"), npTabPinsBtn = $("#np-tab-pins");
  const npSecTasksEl = $("#np-sec-tasks"), npPanelThreadsEl = $("#np-panel-threads"), npPanelPinsEl = $("#np-panel-pins");
  const npThreadsMoreEl = $("#np-threads-more"), npPinsMoreEl = $("#np-pins-more");
  const npExpBtn = $("#np-exp-btn");
  const npSecPlansEl = $("#np-sec-plans"), npPlansCountEl = $("#np-plans-count"), npPlansMoreEl = $("#np-plans-more");
  const npPlansListEl = $("#np-plans-list"), npPlansTreeEl = $("#np-plans-tree"), npPlansGroupsEl = $("#np-plans-groups"), npPlansFootEl = $("#np-plans-foot");
  const npDateEl = $("#np-date"), npHeadEl = $("#np-head"), npBodyEl = $("#np-body"), npRefEl = $("#np-ref");
  const thPopList = $("#collie-threads-list");

  function normalizeNotesTab(v) { return v === "pins" ? "pins" : "threads"; }
  const normalizeSidePanePref = (v) => (v === "pins") ? "pins" : (v === "threads" || v === "notes") ? "threads" : v === "none" ? "none" : "";
  let sidePanePref = normalizeSidePanePref(store.get("sidePane", "")) || (store.get("notesClosed", false) ? "none" : "threads");
  var sidePaneActiveMode = sidePanePref === "pins" ? "pins" : "threads";
  let notebookData = null, notebookFetching = false, notebookRefreshTimer = 0, notebookLastRefreshSig = "";
  let notebookRefreshPendingSigChanged = false;
  let _nbLoadSettled = false, _nbInitialLoadArmed = false, _nbFetchSeq = 0, _nbFetchPromise = null, _nbFetchStartedAt = 0, _nbLastFetchedAt = 0;
  let threadsExpanded = store.get("notesExpanded", false) === true, _npHasExtraThreads = false, _npHasExtraPlans = false;
  var notesExpanded = threadsExpanded, _npHasExtraPins = false, _lastNotesDrawerMode = null;
  let _npRefExtras = { plans: 0, files: 0, timers: 0 }, _npPlansMoreDoneOnly = false, _lastCollieTopH = 0, _lastNotebookRenderKey = "", _lastNbTasksKey = "";
  let _lastNbDateSig = "", _lastNbPlansSig = "", _lastNbFilesSig = "", _lastNbTimersSig = "", _lastNbColdLoading = false;
  var _npDomGen = 0;
  let _lastNpExpandedSig = "", _lastNpRefSig = "";
  var _npScrollEdgeRAF = 0;
  function isNotebookColdLoading() {
    return !notebookData && (notebookFetching || _nbInitialLoadArmed);
  }
  function armNotebookColdLoad() {
    if (!notebookData && !_nbLoadSettled) _nbInitialLoadArmed = true;
  }
  function needsNotebookWarmup() {
    return !notebookData && !notebookFetching && !_nbLoadSettled;
  }
  function warmNotebook() {
    if (!notebookData && !notebookFetching) loadNotebook(false);
  }
  function stripNotebookInternalPrefix(raw) {
    let s = typeof raw === "string" ? raw.trim() : "";
    while (s) {
      const m = /^(?:(?:topic|task|worker|t):|w:(?=[a-z0-9_.-]))\s*/i.exec(s);
      if (m) { s = s.slice(m[0].length); continue; }
      const r = /^(?:root|r):\s*/i.exec(s);
      if (r) {
        const sub = s.slice(r[0].length);
        if (!sub || /^[a-z]?\d+$/i.test(sub)) return "";
        s = sub;
        continue;
      }
      return s;
    }
    return "";
  }
  function cleanNotebookTitle(raw) {
    const stripped = stripNotebookInternalPrefix(raw);
    return typeof cleanTopicText === "function" ? cleanTopicText(stripped) : stripped;
  }
  function taskProgressRatio(done, doing, total, state, hasRunning = false) {
    if (total <= 0) return 0;
    if (done >= total) return 1;
    const raw = (done + doing * 0.45) / total;
    const inFlight = doing > 0 || !!hasRunning || state === "active";
    if (done === 0 && (inFlight || state === "stuck")) {
      return Math.max(state === "stuck" ? 0.25 : 0.22, Math.min(0.95, raw));
    }
    if (raw > 0) return Math.max(0.18, Math.min(0.95, raw));
    return state === "stuck" ? 0.25 : 0;
  }
  function taskRingSVG(done, doing, total, state, hasRunning = false) {
    const isDone = total > 0 && done >= total;
    const cls = (state === "stuck" ? " is-stuck" : state === "attn" ? " is-attn" : state === "idle" ? " is-idle" : "") + (isDone ? " is-done" : "");
    if (isDone) {
      return `<svg class="np-ring np-task-ring${cls}" viewBox="0 0 12 12" aria-hidden="true"><circle class="np-ring-fl" cx="6" cy="6" r="4.85"/><path class="np-ring-chk" d="M3.7 6.15l1.55 1.55 3.1-3.25"/></svg>`;
    }
    const r = 4.75, c = 2 * Math.PI * r;
    const pct = taskProgressRatio(done, doing, total, state, hasRunning);
    const arcStyle = pct <= 0 ? ' stroke-opacity="0"' : "";
    return `<svg class="np-ring np-task-ring${cls}" viewBox="0 0 12 12" aria-hidden="true"><circle class="np-ring-tr" cx="6" cy="6" r="${r}"/><circle class="np-ring-fl" cx="6" cy="6" r="${r}" stroke-dasharray="${(c * pct).toFixed(2)} ${c.toFixed(2)}"${arcStyle}/></svg>`;
  }
  function isWorkerStuckStatus(w) {
    const st = w && !w.ended ? (typeof workerStatus === "function" ? workerStatus(w) : w.status) : "";
    return st === "blocked" || st === "error";
  }
  function isWorkerRunningStatus(w) {
    const st = w && !w.ended ? (typeof workerStatus === "function" ? workerStatus(w) : w.status) : "";
    return st === "working" || st === "starting" || st === "retrying";
  }
  function isWorkerQuiescentStatus(w) {
    const st = w && !w.ended ? (typeof workerStatus === "function" ? workerStatus(w) : w.status) : "";
    return st === "waiting" || st === "idle" || st === "done";
  }
  function workerStateLabel(w) {
    return isWorkerStuckStatus(w) ? tx("notes.stuckCue", "卡住")
      : isWorkerRunningStatus(w) ? tx("tl.badgeRunning", "运行中")
      : isWorkerQuiescentStatus(w) ? (w.status === "done" ? tx("st.done", "已完成") : tx("st.idle", "空闲")) : "";
  }
  function notebookUrgentCue(stuck, pendingKind) {
    if (stuck) return { kind: "stuck", label: tx("notes.stuckCue", "卡住"), prefix: tx("notes.stuckPrefix", "卡住，") };
    if (pendingKind === "opt") return { kind: "opt", label: tx("collie.needsDecision", "待拍板"), prefix: tx("notes.decisionPrefix", "待拍板，") };
    if (pendingKind === "check") return { kind: "check", label: tx("collie.todoCue", "待处理"), prefix: tx("notes.pendingPrefix", "待处理，") };
    return null;
  }
  function notebookTasksFingerprint(data = notebookData) {
    const raw = Array.isArray(data?.tasks) ? data.tasks : [];
    if (!raw.length) return "0";
    return raw.map((tk) => [
      tk?.id || "", tk?.kind || "", tk?.ad_hoc ? 1 : 0, tk?.title || "", tk?.note || "", tk?.tone || "",
      tk?.pending_kind || "", tk?.worker || "", tk?.entry_id || "", tk?.topic || "", tk?.file_path || tk?.path || "",
      tk?.updated_at || "",
      Number(tk?.progress_done) || 0, Number(tk?.progress_in_progress) || 0, Number(tk?.progress_total) || 0,
      Array.isArray(tk?.workers) ? tk.workers.map((w) => `${w?.name || ""}:${w?.status || ""}:${w?.label || ""}`).join(",") : "",
    ].join("|")).join("\x1e");
  }
  function notebookPlanItemSig(p) {
    if (!p || typeof p !== "object") return "";
    return [
      p.id || "", p.title || "", p.status || "", p.state || "",
      typeof p.progress === "number" && Number.isFinite(p.progress) ? p.progress : "",
      p.detail || "", p.trigger || "", p.trigger_detail || "", p.objective || "",
      p.file_path || "", Number(p.line) || 0,
    ].join("|");
  }
  function notebookPlansFingerprint(data = notebookData) {
    const plans = Array.isArray(data?.plans) ? data.plans : [];
    const okr = data?.okr && typeof data.okr === "object" ? data.okr : null;
    const objs = Array.isArray(okr?.objectives)
      ? okr.objectives.filter((o) => o && Array.isArray(o.items) && o.items.length > 0)
      : [];
    const plansPart = plans.length ? plans.map(notebookPlanItemSig).join("\x1e") : "0";
    const okrPart = okr
      ? [
          okr.exists ? 1 : 0, okr.file_path || "", okr.done_exists ? 1 : 0, okr.done_file_path || "",
          objs.map((o) => [o.id || "", o.title || "", Number(o.line) || 0, o.items.map(notebookPlanItemSig).join("\x1d")].join("|")).join("\x1e"),
        ].join("\x1c")
      : "0";
    return `${plansPart}\x1b${okrPart}`;
  }
  function notebookArtifactsFingerprint(data = notebookData) {
    const files = Array.isArray(data?.artifacts) ? data.artifacts : [];
    if (!files.length) return "0";
    return files.map((f) => [f?.kind || "", f?.path || "", f?.url || "", f?.name || "", f?.title || "", f?.ext || "", f?.topic || "", f?.root_id || "", f?.at || ""].join("|")).join("\x1e");
  }
  function activeNotebookTopicMatchContext() {
    const curRoot = activeThreadRoot || "";
    if (!curRoot) return { curRoot: "", curTopicKey: "" };
    const t = (sup?.topics || []).find((x) => x?.root_id === curRoot)
      || (sup?.threads || []).find((x) => x?.root_id === curRoot);
    const curTopicKey = normalizeTopicKey(t?.topic || "");
    return { curRoot, curTopicKey };
  }
  function syncNotebookActiveArtifactMarks() {
    const listEl = $("#np-files-list");
    if (!listEl) return;
    const { curRoot, curTopicKey } = activeNotebookTopicMatchContext();
    for (const el of listEl.querySelectorAll?.(".np-file") || []) {
      const r = el.dataset?.npRoot || "";
      const tp = el.dataset?.npTopic || "";
      const isCur = !!curRoot && ((r && r === curRoot) || (!r && tp && curTopicKey && normalizeTopicKey(tp) === curTopicKey));
      if (el.classList?.contains("is-cur") !== isCur) el.classList?.toggle("is-cur", isCur);
    }
  }
  function notebookTimersFingerprint(data = notebookData) {
    const timers = Array.isArray(data?.timers) ? data.timers : [];
    const dayKey = typeof dayBounds === "function" ? dayBounds() : "";
    if (!timers.length) return `0|${dayKey}`;
    return `${dayKey}|${timers.map((tm) => [tm?.id || "", tm?.spec || "", tm?.text || "", tm?.next_run || ""].join("|")).join("\x1e")}`;
  }
  function notebookPinnedTopicsSig(list) {
    if (!Array.isArray(list) || !list.length) return "";
    return list.map((x) => (typeof extractPinnedTopicKeys === "function" ? extractPinnedTopicKeys(x).join(",") : String(x ?? "").trim().toLowerCase())).join("|");
  }
  function notebookBodyFingerprint(data = notebookData) {
    if (!data || typeof data !== "object") return "";
    return [
      data.date || "",
      notebookTasksFingerprint(data),
      notebookPlansFingerprint(data),
      notebookArtifactsFingerprint(data),
      notebookTimersFingerprint(data),
    ].join("\x1f");
  }
  const notesFolded = new Set((Array.isArray(store.get("notesFold", [])) ? store.get("notesFold", []) : []).filter((k) => NOTES_REF_KEYS.includes(k)));
  const notesRefExpanded = new Set();
  let _collieShiftMode = null, _collieShiftCur = 0, _collieShiftTarget = 0, _npModeAnimTimer = 0;
  var _collieShiftTimer = 0, _collieShiftEndCleanup = null;

  function isWideNotesViewport() {
    return getViewportSnap().wideNotes;
  }
  function isNotesDrawerMode() { return !isWideNotesViewport(); }
  function isNotebookExpanded() { return !!notesExpanded || isNotesDrawerMode(); }
  function currentColW() { return Math.max(780, Math.min(880, 480 + vpWidth() * (100 / 480))); }
  function computeCollieShiftPx(reservePx = 280, overrideSideW) {
    if (reservePx <= 0) return 0;
    const sideW = (typeof overrideSideW === "number" && overrideSideW >= 0) ? overrideSideW : currentSideW();
    const free = (Math.max(0, vpWidth() - sideW) - currentColW()) / 2;
    return Math.round(-Math.min(reservePx / 2, Math.max(0, free - 20))) || 0;
  }
  function syncCollieTopThreadClearance(px) {
    const colEl = $("#v-collie"), topEl = $("#v-collie .collie-top");
    if (px > 0) {
      const v = Math.round(px) + "px";
      if (topEl?.style && topEl.style.getPropertyValue?.("--thread-top-pr") !== v) topEl.style.setProperty("--thread-top-pr", v);
      if (colEl?.style && colEl.style.getPropertyValue?.("--notes-stage-pr") !== v) colEl.style.setProperty("--notes-stage-pr", v);
    } else {
      if (topEl?.style?.getPropertyValue?.("--thread-top-pr")) topEl.style.removeProperty("--thread-top-pr");
      if (colEl?.style?.getPropertyValue?.("--notes-stage-pr")) colEl.style.removeProperty("--notes-stage-pr");
    }
  }
  function stopCollieShiftTransition() {
    if (_collieShiftTimer) { clearTimeout(_collieShiftTimer); _collieShiftTimer = 0; }
    if (_collieShiftEndCleanup) { const fn = _collieShiftEndCleanup; _collieShiftEndCleanup = null; fn(); }
  }
  function clearCollieShiftInline() {
    stopCollieShiftTransition();
    const colEl = $("#v-collie");
    if (colEl?.classList?.contains("is-collie-gliding") || colEl?.classList?.contains("is-notes-shifting")) {
      colEl.classList.remove("is-collie-gliding", "is-notes-shifting");
    }
    for (const el of [$("#super-thread"), $("#super-working"), $("#super-composer")]) if (el?.style && el.style.transform) el.style.transform = "";
  }
  function syncCollieLeftShift(mode, opts = {}) {
    const nextMode = mode === "notes" && isWideNotesViewport() ? "notes" : "none";
    const reserve = nextMode === "notes" ? 280 : 0;
    const targetX = reserve > 0 ? computeCollieShiftPx(reserve, opts.sideW) : 0;
    syncCollieTopThreadClearance(0);
    const prevMode = _collieShiftMode, prevTarget = _collieShiftTarget;
    const wasActive = !!_collieShiftTimer;
    _collieShiftMode = nextMode; _collieShiftTarget = targetX;
    const colEl = $("#v-collie"), els = [$("#super-thread"), $("#super-working"), $("#super-composer")].filter((e) => e?.style);
    const settle = () => {
      stopCollieShiftTransition();
      _collieShiftCur = targetX;
      if (colEl?.classList?.contains("is-collie-gliding") || colEl?.classList?.contains("is-notes-shifting")) {
        colEl.classList.remove("is-collie-gliding", "is-notes-shifting");
      }
      for (const el of els) if (el.style.transform) el.style.transform = "";
    };
    const reduced = vpReducedMotion();
    if (!opts.immediate && !reduced && prevMode === nextMode && Math.abs(prevTarget - targetX) < 0.5 && wasActive) return;
    const changed = wasActive ? (prevMode !== nextMode || Math.abs(prevTarget - targetX) >= 0.5) : Math.abs(targetX - _collieShiftCur) >= 0.5;
    if (opts.immediate || prevMode === null || (prevMode === nextMode && Math.abs(prevTarget - targetX) < 0.5) || reduced || !els.length || !changed) {
      settle(); return;
    }
    stopCollieShiftTransition();
    for (const el of els) if (el.style.transform) el.style.transform = "";
    colEl?.classList?.add("is-collie-gliding", "is-notes-shifting");
    const watchEl = $("#super-composer") || els[0];
    if (watchEl?.addEventListener) {
      const onEnd = (ev) => {
        if (ev && ev.target && ev.target !== watchEl) return;
        if (ev && ev.propertyName && ev.propertyName !== "transform") return;
        settle();
      };
      watchEl.addEventListener("transitionend", onEnd);
      watchEl.addEventListener("transitioncancel", onEnd);
      _collieShiftEndCleanup = () => {
        watchEl.removeEventListener?.("transitionend", onEnd);
        watchEl.removeEventListener?.("transitioncancel", onEnd);
      };
    }
    // Match the 340ms CSS transform transition (+40ms buffer) so transitionend
    // finishes naturally without a premature 70ms cutoff snap.
    _collieShiftTimer = setTimeout(settle, 380);
  }
  function persistSidePanePref(next) {
    sidePanePref = normalizeSidePanePref(next) || "none";
    store.set("sidePane", sidePanePref);
    store.set("notesClosed", sidePanePref === "none");
  }
  function syncCollieTopHeight(measuredH) {
    if (!notesPane) return;
    let h = typeof measuredH === "number" && measuredH > 0 ? Math.round(measuredH) : Math.round($("#v-collie .collie-top")?.offsetHeight || 0);
    if (!h) return;
    if (h !== _lastCollieTopH) { _lastCollieTopH = h; notesPane.style.setProperty("--collie-top-h", h + "px"); }
    if (toastHost?.children?.length > 0) syncToastTopOffset(toastHost);
  }
  function syncSection1MorePills() {
    const m = sidePaneActiveMode, exp = isNotebookExpanded();
    if (npThreadsMoreEl) npThreadsMoreEl.hidden = m !== "threads" || exp || !_npHasExtraThreads;
    if (npPinsMoreEl) npPinsMoreEl.hidden = m !== "pins" || exp || !_npHasExtraPins;
  }
  function formatNotebookDate(isoDate) {
    const d = isoDate ? new Date(isoDate + "T00:00:00") : new Date();
    return Number.isNaN(d.getTime()) ? "" : tx("common.monthDay", "{m} 月 {d} 日", { m: d.getMonth() + 1, d: d.getDate() });
  }
  function formatNotebookTimerClock(nextRunIso) {
    const d = new Date(nextRunIso);
    if (Number.isNaN(d.getTime())) return "";
    const now = new Date(), hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
    if (d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()) return hm;
    const tmr = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1);
    if (d.getFullYear() === tmr.getFullYear() && d.getMonth() === tmr.getMonth() && d.getDate() === tmr.getDate()) return tx("common.tomorrowShort", "明 {hm}", { hm });
    return `${d.getMonth() + 1}/${d.getDate()} ${hm}`;
  }
  function formatNotebookTimerFreq(spec) {
    const k = String(spec || "").trim().split(/\s+/)[0];
    return k === "daily" ? tx("timer.modeDaily", "每天") : k === "weekdays" ? tx("timer.modeWeekdays", "工作日") : k === "weekly" ? tx("timer.modeWeekly", "每周") : k === "every" ? tx("timer.badgeEvery", "循环") : (k === "in" || k === "at") ? tx("timer.badgeOnce", "单次") : "";
  }
  var _inNotebookColdReveal = false;
  var _inNotebookSilentUpdate = false;
  var _nbColdHydrateTimer = 0;
  function clearNotebookColdHydrating(reveal = true) {
    if (_nbColdHydrateTimer) { clearTimeout(_nbColdHydrateTimer); _nbColdHydrateTimer = 0; }
    if (!notesPane?.classList?.contains("is-np-cold-hydrating")) return;
    notesPane.classList.remove("is-np-cold-hydrating");
    if (reveal && notesOpen && !notesPane.classList.contains("is-hidden") && gmLive()) {
      gmIn(notesPane, "is-np-reveal");
    }
  }
  var _npTrans = null;
  var _inNotebookTransition = false;
  function stopNotebookTransition() {
    clearNotesSlotMotion();
    const t = _npTrans;
    if (!t) return;
    _npTrans = null;
    if (t.timer) { clearTimeout(t.timer); t.timer = 0; }
    for (const a of t.anims) {
      if (!a) continue;
      a.onfinish = a.oncancel = null;
      try { a.cancel(); } catch {}
    }
    if (notesPane?.style) notesPane.style.height = "";
    if (typeof scheduleNotebookScrollEdge === "function") scheduleNotebookScrollEdge();
  }
  function runNotebookTransition(mutateFn, opts = {}) {
    const canAnim = !!(notesPane && notesOpen && gmLive()
      && !notesPane.classList.contains("is-hidden")
      && !$("#v-collie")?.classList?.contains("no-notes-anim"));
    if (!canAnim || typeof notesPane.animate !== "function") {
      stopNotebookTransition();
      mutateFn();
      if (opts.resetScrollTop && npBodyEl) npBodyEl.scrollTop = 0;
      if (opts.revealEl && canAnim) gmIn(opts.revealEl, opts.revealCls === "is-gm-swap" ? "is-gm-swap" : "is-np-reveal");
      if (typeof scheduleNotebookScrollEdge === "function") scheduleNotebookScrollEdge();
      return;
    }
    const wide = isWideNotesViewport();
    const curLiveH = _npTrans && _npTrans.fromH > 0 ? (() => {
      const p = _npTrans.cardAnim?.effect?.getComputedTiming?.()?.progress;
      const frac = (typeof p === "number" && Number.isFinite(p)) ? p : Math.min(1, Math.max(0, (performance.now() - _npTrans.t0) / Math.max(1, _npTrans.dur)));
      return _npTrans.fromH + (_npTrans.toH - _npTrans.fromH) * frac;
    })() : 0;
    const fromH = wide ? (curLiveH || (notesPane.getBoundingClientRect?.()?.height || 0)) : 0;
    const snapY = (el) => { const r = el && !el.hidden && el.isConnected && el.getBoundingClientRect?.(); return (r && r.height > 0) ? r.top : null; };
    const refSecs = [npRefEl, npSecPlansEl, $("#np-sec-files"), $("#np-sec-timers")].filter(Boolean);
    const beforeY = new Map();
    if (!opts.resetScrollTop) {
      for (const s of refSecs) { const y = snapY(s); if (y !== null) beforeY.set(s, y); }
    }
    stopNotebookTransition();
    _inNotebookTransition = true;
    let toH = 0;
    try {
      mutateFn();
      if (opts.resetScrollTop && npBodyEl) npBodyEl.scrollTop = 0;
      if (wide) toH = notesPane.getBoundingClientRect?.()?.height || 0;
    } finally {
      _inNotebookTransition = false;
    }
    const deltaH = (wide && fromH > 0 && toH > 0) ? (toH - fromH) : 0;
    const closing = opts.isCollapse != null ? !!opts.isCollapse : deltaH < -0.5;
    const dur = closing ? 240 : 280;
    const easing = closing ? "cubic-bezier(0.32, 0.72, 0, 1)" : "cubic-bezier(0.22, 1, 0.36, 1)";
    const anims = [];
    let cardAnim = null;
    if (Math.abs(deltaH) >= 1) {
      try {
        cardAnim = notesPane.animate([{ height: fromH.toFixed(1) + "px" }, { height: toH.toFixed(1) + "px" }], { duration: dur, easing, fill: "none" });
        if (cardAnim) anims.push(cardAnim);
      } catch {}
    }
    for (const [s, bY] of beforeY) {
      const aY = snapY(s);
      if (aY === null) continue;
      const dy = Math.max(-240, Math.min(240, bY - aY));
      if (Math.abs(dy) < 1) continue;
      try {
        const a = s.animate([{ transform: `translate3d(0, ${dy.toFixed(1)}px, 0)` }, { transform: "translate3d(0, 0, 0)" }], { duration: dur, easing });
        if (a) anims.push(a);
      } catch {}
    }
    if (opts.revealEl) gmIn(opts.revealEl, opts.revealCls === "is-gm-swap" ? "is-gm-swap" : "is-np-reveal");
    if (!anims.length) {
      if (typeof scheduleNotebookScrollEdge === "function") scheduleNotebookScrollEdge();
      return;
    }
    const st = { anims, cardAnim, fromH, toH, dur, t0: performance.now(), timer: 0 };
    _npTrans = st;
    const finish = () => { if (_npTrans === st) stopNotebookTransition(); };
    if (cardAnim) cardAnim.onfinish = finish;
    else anims[0].onfinish = finish;
    st.timer = setTimeout(finish, dur + 60);
  }
  const gmNotes = () => {
    if (_inNotebookTransition || _npTrans
      || _inNotebookColdReveal
      || _inNotebookSilentUpdate
      || (notesPane?._slideSettleAt && notesPane._slideSettleAt > performance.now() + 16)) return null;
    const b = notesOpen && gmSnap([npSecPlansEl, $("#np-sec-files"), $("#np-sec-timers")]);
    return () => { if (!b) return; gmFlip(b, npBodyEl, 190); };
  };
  function readNotebookScrollEdge() {
    if (!notesPane || !npBodyEl || _inNotebookTransition) return null;
    return isWideNotesViewport()
      && notesOpen
      && !notesPane.classList.contains("is-hidden")
      && (npBodyEl.scrollHeight - npBodyEl.scrollTop - npBodyEl.clientHeight) > 2;
  }
  function writeNotebookScrollEdge(moreBottom) {
    if (!notesPane || moreBottom === null) return;
    if (notesPane.classList.contains("has-scroll-bottom") !== moreBottom) {
      notesPane.classList.toggle("has-scroll-bottom", moreBottom);
    }
  }
  function syncNotebookScrollEdge() {
    writeNotebookScrollEdge(readNotebookScrollEdge());
  }
  function scheduleNotebookScrollEdge() {
    if (typeof scheduleCollieLayoutBatch === "function") {
      scheduleCollieLayoutBatch({ notebookScrollEdge: true });
      return;
    }
    if (_npScrollEdgeRAF) return;
    if (typeof requestAnimationFrame === "function") {
      let ran = false;
      const id = requestAnimationFrame(() => {
        ran = true;
        _npScrollEdgeRAF = 0;
        syncNotebookScrollEdge();
      });
      if (!ran) _npScrollEdgeRAF = id;
    } else syncNotebookScrollEdge();
  }
  function setElAttr(el, k, v) { if (el && el.getAttribute?.(k) !== v) el.setAttribute?.(k, v); }
  function setElCls(el, c, on) { if (el?.classList && el.classList.contains(c) !== on) el.classList.toggle(c, on); }
  function syncNotebookRefSections() {
    const allOpen = isNotebookExpanded();
    const plansTotal = (notebookData?.plans || []).length;
    const filesTotal = (notebookData?.artifacts || []).length;
    const timersTotal = (notebookData?.timers || []).length;
    const refSig = `${_npDomGen}|${allOpen ? 1 : 0}|${curLang()}|${[...notesFolded].sort().join(",")}|${[...notesRefExpanded].sort().join(",")}|${_npRefExtras.plans}:${_npPlansMoreDoneOnly ? 1 : 0}:${plansTotal}|${_npRefExtras.files}:${filesTotal}|${_npRefExtras.timers}:${timersTotal}|${npSecPlansEl?.hidden ? 1 : 0}`;
    if (refSig === _lastNpRefSig) return;
    _lastNpRefSig = refSig;
    for (const [key, sec, moreBtn, total, titleKey, titleDef] of [
      ["plans", npSecPlansEl, npPlansMoreEl, plansTotal, "notes.morePlansTitle", "展开查看全部 {n} 项目标"],
      ["files", $("#np-sec-files"), $("#np-files-more"), filesTotal, "notes.moreFilesTitle", "展开查看全部 {n} 个产物"],
      ["timers", $("#np-sec-timers"), $("#np-timers-more"), timersTotal, "notes.moreTimersTitle", "展开查看全部 {n} 条定时"],
    ]) {
      if (!sec) continue;
      const folded = notesFolded.has(key), refOpen = allOpen || notesRefExpanded.has(key);
      setElCls(sec, "is-folded", folded);
      setElCls(sec, "is-ref-open", refOpen && !folded);
      setElAttr(sec.querySelector?.(`[data-np-fold="${key}"]`), "aria-expanded", folded ? "false" : "true");
      if (key === "plans") {
        const showTree = !sec.hidden && refOpen && !folded;
        if (npPlansListEl && npPlansListEl.hidden !== showTree) npPlansListEl.hidden = showTree;
        if (npPlansTreeEl && npPlansTreeEl.hidden !== !showTree) npPlansTreeEl.hidden = !showTree;
      }
      const rem = _npRefExtras[key] || 0;
      if (moreBtn) {
        const hideMore = allOpen || folded || rem <= 0;
        if (moreBtn.hidden !== hideMore) moreBtn.hidden = hideMore;
        const nextTab = hideMore ? -1 : 0;
        if (moreBtn.tabIndex !== nextTab) moreBtn.tabIndex = nextTab;
        setElAttr(moreBtn, "aria-hidden", hideMore ? "true" : "false");
        setElAttr(moreBtn, "aria-expanded", refOpen ? "true" : "false");
        if (!hideMore) {
          const nextTxt = refOpen
            ? tx("notes.shrink", "收起")
            : (key === "plans" && _npPlansMoreDoneOnly ? tx("notes.morePlansDone", "+{n} 已完成", { n: rem }) : `+${rem}`);
          if (moreBtn.textContent !== nextTxt) moreBtn.textContent = nextTxt;
          const nextTitle = refOpen ? tx("notes.shrink", "收起") : tx(titleKey, titleDef, { n: total });
          if (moreBtn.title !== nextTitle) moreBtn.title = nextTitle;
        }
      }
      const inertVal = folded || !refOpen;
      const nextInertAh = inertVal ? "true" : "false";
      for (const el of sec.querySelectorAll?.(".np-fold-more") || []) {
        if ("inert" in el && el.inert !== inertVal) el.inert = inertVal;
        setElAttr(el, "aria-hidden", nextInertAh);
      }
    }
    scheduleNotebookScrollEdge();
  }
  function syncNotebookExpanded() {
    if (!notesPane) return;
    const drawer = isNotesDrawerMode(), exp = drawer || !!notesExpanded;
    const expSig = `${_npDomGen}|${drawer ? 1 : 0}|${exp ? 1 : 0}|${sidePaneActiveMode}|${_npHasExtraThreads ? 1 : 0}|${_npHasExtraPins ? 1 : 0}|${curLang()}`;
    if (expSig === _lastNpExpandedSig) {
      syncNotebookRefSections();
      return;
    }
    _lastNpExpandedSig = expSig;
    setElCls(notesPane, "is-expanded", exp);
    const nextExpAttr = exp ? "true" : "false";
    setElAttr(notesPane, "data-expanded", nextExpAttr);
    if (npHeadEl) {
      if (drawer) {
        if (npHeadEl.hasAttribute?.("title")) npHeadEl.removeAttribute?.("title");
        else if (npHeadEl.title) npHeadEl.title = "";
      } else {
        const headTitle = tx("notes.headTitle", "点击空白处切换紧凑或展开");
        if (npHeadEl.title !== headTitle) npHeadEl.title = headTitle;
      }
    }
    if (npExpBtn) {
      if (drawer && document.activeElement === npExpBtn && typeof npExpBtn.blur === "function") npExpBtn.blur();
      if (npExpBtn.hidden !== drawer) npExpBtn.hidden = drawer;
      const nextExpTab = drawer ? -1 : 0;
      if (npExpBtn.tabIndex !== nextExpTab) npExpBtn.tabIndex = nextExpTab;
      setElAttr(npExpBtn, "aria-hidden", drawer ? "true" : "false");
      if (!drawer) {
        const lbl = exp ? tx("notes.shrink", "收起") : tx("notes.expand", "展开");
        if (npExpBtn._npExpIcon !== exp) {
          npExpBtn._npExpIcon = exp;
          npExpBtn.innerHTML = exp ? NP_ICON_SHRINK : NP_ICON_EXPAND;
        }
        if (npExpBtn.title !== lbl) npExpBtn.title = lbl;
        setElAttr(npExpBtn, "aria-label", lbl);
        setElAttr(npExpBtn, "aria-pressed", nextExpAttr);
      }
    }
    for (const el of npSecTasksEl?.querySelectorAll?.(".np-fold-more") || []) {
      if ("inert" in el && el.inert !== !exp) el.inert = !exp;
      setElAttr(el, "aria-hidden", exp ? "false" : "true");
    }
    syncSection1MorePills();
    for (const [id, active] of [["#np-threads-more", sidePaneActiveMode === "threads"], ["#np-pins-more", sidePaneActiveMode === "pins"]]) {
      const pill = $(id);
      if (!pill) continue;
      const hiddenState = !active || exp || pill.hidden;
      const nextPillTab = hiddenState ? -1 : 0;
      if (pill.tabIndex !== nextPillTab) pill.tabIndex = nextPillTab;
      setElAttr(pill, "aria-hidden", hiddenState ? "true" : "false");
    }
    syncNotebookRefSections();
  }
  function setNotesExpanded(next) {
    if (isNotesDrawerMode()) {
      syncNotebookExpanded();
      if (typeof renderNotebookPins === "function") renderNotebookPins();
      return;
    }
    const want = !!next;
    threadsExpanded = want;
    const changed = want !== notesExpanded;
    notesExpanded = want;
    if (changed) store.set("notesExpanded", want);
    if (!changed) {
      syncNotebookExpanded();
      if (typeof renderNotebookPins === "function") renderNotebookPins();
      return;
    }
    if (!want) {
      notesRefExpanded.clear();
    }
    runNotebookTransition(() => {
      syncNotebookExpanded();
      if (typeof renderNotebookPins === "function") renderNotebookPins();
    }, { isCollapse: !want, resetScrollTop: true });
  }
  function toggleNotebookRefFold(key) {
    if (!NOTES_REF_KEYS.includes(key)) return;
    const bodyEl = $(`#np-body-${key}`);
    const willFold = !notesFolded.has(key);
    runNotebookTransition(() => {
      willFold ? notesFolded.add(key) : notesFolded.delete(key);
      store.set("notesFold", [...notesFolded]);
      syncNotebookRefSections();
    }, { isCollapse: willFold, revealEl: !willFold ? bodyEl : null, revealCls: "is-np-reveal" });
  }
  function toggleNotebookRefExpand(key) {
    if (!NOTES_REF_KEYS.includes(key) || isNotebookExpanded()) return;
    const willOpen = !notesRefExpanded.has(key);
    runNotebookTransition(() => {
      notesFolded.delete(key);
      willOpen ? notesRefExpanded.add(key) : notesRefExpanded.delete(key);
      syncNotebookRefSections();
    }, {
      isCollapse: !willOpen,
      revealEl: key === "plans" ? (willOpen ? npPlansTreeEl : npPlansListEl) : null,
      revealCls: key === "plans" ? (willOpen ? "is-np-reveal" : "is-gm-swap") : "is-np-reveal",
    });
  }
  function pickCompactGoals(allPlans, limit = NOTES_COMPACT_PLANS) {
    const doing = [], ready = [], confirm = [], waiting = [];
    for (const p of allPlans) {
      if (!p) continue;
      if (p.status === "doing" || p.state === "doing") doing.push(p);
      else if (p.status !== "done") (p.state === "ready" ? ready : p.state === "confirm" ? confirm : waiting).push(p);
    }
    const active = [...doing, ...ready, ...confirm, ...waiting];
    return (active.length ? active : allPlans).slice(0, limit);
  }
  function planProgress(p) {
    if (!p) return 0;
    if (p.status === "done" || p.state === "done") return 1;
    if (typeof p.progress === "number" && Number.isFinite(p.progress)) return Math.max(0, Math.min(1, p.progress));
    const txt = `${p.title || ""} ${p.detail || ""} ${p.trigger_detail || ""}`;
    const pm = /(\d{1,3})\s*%/.exec(txt);
    if (pm) return Math.max(0.08, Math.min(0.95, Number(pm[1]) / 100));
    const rm = /(?:已完成|完成|已读|达成|进度|done|completed)\D{0,4}(\d{1,3})\s*\/\s*(\d{1,3})/i.exec(txt) || /(\d{1,3})\s*\/\s*(\d{1,3})\s*(?:项|条|个|本|次|步)/.exec(txt);
    if (rm && Number(rm[2]) > 0 && Number(rm[1]) <= Number(rm[2])) return Math.max(0.08, Math.min(0.95, Number(rm[1]) / Number(rm[2])));
    return (p.status === "doing" || p.state === "doing") ? 0.55 : p.state === "ready" ? 0.3 : 0;
  }
  function planRingSVG(p) {
    if (p && (p.status === "done" || p.state === "done")) {
      return '<svg class="np-ring" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="5.25" fill="var(--fg-3)" stroke="none"/><path d="M3.8 6.1l1.5 1.5 2.9-3" stroke="var(--bg)" stroke-width="1.4" fill="none" stroke-linecap="round" stroke-linejoin="round"/></svg>';
    }
    const r = 4.75, c = 2 * Math.PI * r;
    return `<svg class="np-ring" viewBox="0 0 12 12" aria-hidden="true"><circle class="np-ring-tr" cx="6" cy="6" r="${r}"/><circle class="np-ring-fl" cx="6" cy="6" r="${r}" stroke-dasharray="${(c * planProgress(p)).toFixed(2)} ${c.toFixed(2)}"/></svg>`;
  }
  function planCueText(p) {
    if (!p) return "";
    if (p.trigger) return String(p.trigger);
    return p.status === "doing" ? tx("notes.planDoing", "推进中") : p.status === "done" ? tx("notes.planDone", "已完成") : p.state === "ready" ? tx("notes.planReady", "条件已就绪") : p.state === "confirm" ? tx("notes.planConfirm", "待确认") : "";
  }
  function setThreadsExpanded(next) { setNotesExpanded(next); }
  function renderNotebook(opts = {}) {
    clearNotesIdlePreRender();
    if (!notesPane) return;
    const coldLoading = isNotebookColdLoading();
    const data = notebookData || { date: "", tasks: [], plans: [], okr: null, artifacts: [], timers: [] };
    const lang = curLang();
    const loadTag = coldLoading ? "L" : "R";
    const dateSig = `${lang}|${loadTag}|${data.date || ""}`;
    const tasksSig = `${loadTag}|${notebookTasksFingerprint(data)}`;
    const plansSig = `${lang}|${loadTag}|${notebookPlansFingerprint(data)}`;
    const filesSig = `${lang}|${loadTag}|${notebookArtifactsFingerprint(data)}`;
    const timersSig = `${lang}|${loadTag}|${notebookTimersFingerprint(data)}`;
    const renderKey = `${dateSig}\x1f${tasksSig}\x1f${plansSig}\x1f${filesSig}\x1f${timersSig}`;
    const forceAll = !_lastNotebookRenderKey;
    const tasksChanged = forceAll || tasksSig !== _lastNbTasksKey || !!opts.forceTasksRender;
    if (!forceAll && renderKey === _lastNotebookRenderKey && !opts.forceTasksRender) {
      notesPane.classList.toggle("is-np-loading", coldLoading);
      if (npRefEl) npRefEl.setAttribute("aria-busy", coldLoading ? "true" : "false");
      if (!coldLoading) clearNotebookColdHydrating(true);
      if (!opts.skipSyncExpanded) syncNotebookExpanded();
      return;
    }

    const prevColdLoading = _lastNbColdLoading;
    const dateChanged = forceAll || dateSig !== _lastNbDateSig;
    const plansChanged = forceAll || plansSig !== _lastNbPlansSig;
    const filesChanged = forceAll || filesSig !== _lastNbFilesSig;
    const timersChanged = forceAll || timersSig !== _lastNbTimersSig;

    _lastNotebookRenderKey = renderKey;
    _lastNbColdLoading = coldLoading;
    _lastNbDateSig = dateSig;
    _lastNbTasksKey = tasksSig;
    _lastNbPlansSig = plansSig;
    _lastNbFilesSig = filesSig;
    _lastNbTimersSig = timersSig;

    const allPlans = Array.isArray(data.plans) ? data.plans : [];
    const okr = data.okr && typeof data.okr === "object" ? data.okr : null;
    const allFiles = Array.isArray(data.artifacts) ? data.artifacts : [];
    const allTimers = Array.isArray(data.timers) ? data.timers : [];

    const slideSettled = !notesPane._slideSettleAt || performance.now() >= notesPane._slideSettleAt - 16;
    const wantSmooth = !!opts.smooth && !opts.noMorph && !forceAll && notesOpen
      && !notesPane.classList.contains("is-hidden") && slideSettled && gmLive();
    const isColdReveal = prevColdLoading && !coldLoading;
    const wantColdReveal = wantSmooth && isColdReveal;
    const changedEls = [];
    const skelRowHTML = (wPct) => `<li class="np-skel-row" aria-hidden="true"><span class="np-skel-bar" style="--skel-w:${wPct}%"></span></li>`;

    const applyDom = () => {
      notesPane.classList.toggle("is-np-loading", coldLoading);
      if (npRefEl) npRefEl.setAttribute("aria-busy", coldLoading ? "true" : "false");
      if (dateChanged && npDateEl) {
        npDateEl.textContent = coldLoading && !data.date ? "" : formatNotebookDate(data.date);
      }
      if (tasksChanged && thPopList && typeof renderCollieThreadsMenu === "function") {
        const prevThHtml = wantColdReveal ? thPopList.innerHTML : "";
        renderCollieThreadsMenu();
        if (wantColdReveal && !coldLoading && sidePaneActiveMode === "threads" && thPopList.innerHTML !== prevThHtml) {
          changedEls.push(thPopList);
        }
      }

      if (plansChanged) {
        const wasPlansHidden = !!npSecPlansEl?.hidden;
        if (coldLoading) {
          if (npSecPlansEl) npSecPlansEl.hidden = true;
          _npPlansMoreDoneOnly = false;
          _npRefExtras.plans = 0;
          _npHasExtraPlans = false;
          if (npPlansCountEl) npPlansCountEl.textContent = "";
          if (npPlansListEl) npPlansListEl.innerHTML = "";
          if (npPlansGroupsEl) npPlansGroupsEl.innerHTML = "";
          if (npPlansFootEl) { npPlansFootEl.innerHTML = ""; npPlansFootEl.hidden = true; }
        } else {
          const rawObjs = Array.isArray(okr?.objectives) ? okr.objectives.filter((o) => o && Array.isArray(o.items) && o.items.length > 0) : [];
          const planGroups = rawObjs.length ? rawObjs : (allPlans.length ? [{ id: "obj-all", title: "", line: 0, items: allPlans }] : []);
          const hasGoals = allPlans.length > 0;
          if (npSecPlansEl) npSecPlansEl.hidden = !hasGoals;
          const topPlans = hasGoals ? pickCompactGoals(allPlans, NOTES_COMPACT_PLANS) : [];
          const activePlansCnt = hasGoals ? allPlans.filter((p) => p && p.status !== "done" && p.state !== "done").length : 0;
          const donePlansCnt = hasGoals ? Math.max(0, allPlans.length - activePlansCnt) : 0;
          const extraActivePlans = activePlansCnt > 0 ? Math.max(0, activePlansCnt - topPlans.length) : 0;
          _npPlansMoreDoneOnly = hasGoals && activePlansCnt > 0 && extraActivePlans === 0 && donePlansCnt > 0;
          _npRefExtras.plans = !hasGoals ? 0 : (activePlansCnt > 0 ? (extraActivePlans || donePlansCnt) : Math.max(0, allPlans.length - topPlans.length));
          _npHasExtraPlans = _npRefExtras.plans > 0;
          const okrFilePath = okr?.file_path || "", okrDoneFilePath = okr?.done_file_path || "";
          if (npPlansCountEl) {
            const cnt = activePlansCnt || allPlans.length;
            npPlansCountEl.textContent = hasGoals && cnt > 0 ? String(cnt) : "";
          }
          const planRowHTML = (p) => {
            const st = p.state || (p.status === "done" ? "done" : p.status === "doing" ? "doing" : "waiting");
            const rowCls = st === "ready" ? " is-ready" : st === "confirm" ? " is-confirm" : st === "done" ? " is-done" : st === "doing" ? " is-doing" : "";
            const cue = planCueText(p);
            const planTitle = stripNotebookInternalPrefix(p.title) || String(p.title || "");
            const planObj = stripNotebookInternalPrefix(p.objective) || String(p.objective || "");
            const fp = p.file_path || okrFilePath, lineNum = Number(p.line) > 0 ? String(Number(p.line)) : "";
            const aria = [planTitle, cue].filter(Boolean).join(" · "), tip = [planObj, planTitle, p.trigger_detail || p.detail || cue].filter(Boolean).join(" · ");
            return `<li><button type="button" class="np-plan-row${rowCls}" data-np-plan="${esc(p.id || "")}" data-np-file-path="${esc(fp)}" data-np-anchor-kind="item" data-np-anchor-title="${esc(p.title || "")}" data-np-anchor-obj="${esc(p.objective || "")}" data-np-anchor-line="${esc(lineNum)}" aria-label="${esc(aria)}" title="${esc(tip)}"><div class="np-plan-main">${planRingSVG(p)}<span class="np-plan-title">${esc(planTitle)}</span>${cue ? `<span class="np-plan-cue">${esc(cue)}</span>` : "<span></span>"}</div></button></li>`;
          };
          if (npPlansListEl) npPlansListEl.innerHTML = topPlans.length ? topPlans.map(planRowHTML).join("") : `<li class="np-empty">${esc(tx("notes.emptyPlans", "暂无目标"))}</li>`;
          if (npPlansGroupsEl) {
            npPlansGroupsEl.innerHTML = planGroups.map((g) => {
              const objLine = Number(g.line) > 0 ? String(Number(g.line)) : "", objFp = okrFilePath || g.items?.[0]?.file_path || "";
              const objTitle = stripNotebookInternalPrefix(g.title) || String(g.title || "");
              const cntSpan = `<span class="np-okr-obj-cnt">${g.items.filter((it) => it && (it.status === "done" || it.state === "done")).length}/${g.items.length}</span>`;
              const headHtml = objTitle
                ? (objFp
                  ? `<h4 class="np-okr-obj"><button type="button" class="np-okr-obj-btn" data-np-okr-obj="${esc(g.id || "")}" data-np-file-path="${esc(objFp)}" data-np-anchor-kind="heading" data-np-anchor-title="${esc(g.title)}" data-np-anchor-line="${esc(objLine)}" title="${esc(objTitle)}"><span class="np-okr-obj-txt">${esc(objTitle)}</span>${cntSpan}</button></h4>`
                  : `<h4 class="np-okr-obj" title="${esc(objTitle)}"><span class="np-okr-obj-txt">${esc(objTitle)}</span>${cntSpan}</h4>`)
                : "";
              return `<div class="np-okr-group">${headHtml}<ul class="np-list" role="list">${g.items.map(planRowHTML).join("")}</ul></div>`;
            }).join("");
          }
          if (npPlansFootEl) {
            if (okr?.exists && okrFilePath) {
              const parts = [`<button type="button" class="np-plan-src-link" data-np-okr-open data-np-file-path="${esc(okrFilePath)}" title="${esc(okrFilePath)}">${esc(tx("notes.plansFile", "okr.md"))}</button>`];
              if (okr.done_exists && okrDoneFilePath) parts.push(`<span class="np-plan-foot-sep" aria-hidden="true">·</span><button type="button" class="np-plan-src-link" data-np-okr-open data-np-file-path="${esc(okrDoneFilePath)}" title="${esc(okrDoneFilePath)}">${esc(tx("notes.plansArchive", "已归档"))} okr-done.md</button>`);
              npPlansFootEl.innerHTML = parts.join(""); npPlansFootEl.hidden = false;
            } else { npPlansFootEl.innerHTML = ""; npPlansFootEl.hidden = true; }
          }
          if (wantColdReveal && hasGoals && npSecPlansEl && !notesFolded.has("plans")) {
            if (wasPlansHidden) changedEls.push(npSecPlansEl);
            else {
              const showTree = isNotebookExpanded() || notesRefExpanded.has("plans");
              changedEls.push(showTree ? npPlansGroupsEl : npPlansListEl);
            }
          }
        }
      }

      if (filesChanged) {
        const filesCntEl = $("#np-files-count");
        const filesListEl = $("#np-files-list");
        if (coldLoading) {
          _npRefExtras.files = 0;
          if (filesCntEl) filesCntEl.textContent = "";
          if (filesListEl) filesListEl.innerHTML = skelRowHTML(66);
        } else {
          const extraFiles = allFiles.slice(NOTES_COMPACT_FILES);
          _npRefExtras.files = extraFiles.length;
          if (filesCntEl) filesCntEl.textContent = allFiles.length > 0 ? String(allFiles.length) : "";
          const { curRoot, curTopicKey } = activeNotebookTopicMatchContext();
          const formatArtifactTime = (rawAt) => {
            const ts = toValidTs(rawAt);
            if (!ts) return "";
            const dayLbl = formatSubtleDayLabel(ts, { hideToday: true });
            return dayLbl ? `${dayLbl} ${hhmm(ts)}` : hhmm(ts);
          };
          const fileRowHTML = (f) => {
            const isLink = f.kind === "link" && /^https?:\/\//i.test(String(f.url || ""));
            const ext = String(f.ext || (isLink ? "link" : "")).toLowerCase();
            const timeTxt = formatArtifactTime(f.at);
            const topicLbl = cleanNotebookTitle(f.topic || "");
            const sub = [topicLbl || f.name, timeTxt].filter(Boolean).join(" · ");
            const subHtml = sub ? `<div class="np-fold" style="--stagger: 25ms"><div class="np-fold-inner"><div class="np-file-sub">${esc(sub)}</div></div></div>` : "";
            const isCur = !!curRoot && ((f.root_id && f.root_id === curRoot) || (!f.root_id && topicLbl && curTopicKey && normalizeTopicKey(topicLbl) === curTopicKey));
            const curCls = isCur ? " is-cur" : "";
            const metaAttrs = `${f.root_id ? ` data-np-root="${esc(f.root_id)}"` : ""}${topicLbl ? ` data-np-topic="${esc(topicLbl)}"` : ""}`;
            if (isLink) {
              const tip = [f.title || f.name, f.name, timeTxt].filter(Boolean).join(" · ");
              const badge = `${(ext || "link").toUpperCase()} ↗`;
              return `<li><a class="np-file is-link${curCls}" href="${esc(f.url)}" target="_blank" rel="noopener noreferrer" data-np-link="${esc(f.url)}"${metaAttrs} title="${esc(tip)}"><div class="np-file-main"><svg class="np-file-ico is-link" viewBox="0 0 24 24" aria-hidden="true"><path d="M7 17L17 7M9 7h8v8"/></svg><span class="np-file-title">${esc(f.title || f.name)}</span><span class="np-file-ext is-link">${esc(badge)}</span></div>${subHtml}</a></li>`;
            }
            return `<li><button type="button" class="np-file${curCls}" data-np-file="${esc(f.path)}"${metaAttrs} title="${esc(f.path)}"><div class="np-file-main"><svg class="np-file-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/></svg><span class="np-file-title">${esc(f.title || f.name)}</span><span class="np-file-ext${ext === "html" || ext === "htm" ? " is-html" : ""}">${esc(ext.toUpperCase())}</span></div>${subHtml}</button></li>`;
          };
          if (filesListEl) {
            filesListEl.innerHTML = allFiles.length
              ? allFiles.slice(0, NOTES_COMPACT_FILES).map(fileRowHTML).join("") + (extraFiles.length ? `<li class="np-fold np-fold-more" style="--stagger: 45ms"><div class="np-fold-inner"><ul class="np-list">${extraFiles.map(fileRowHTML).join("")}</ul></div></li>` : "")
              : `<li class="np-empty">${esc(tx("notes.emptyFiles", "暂无近期产物"))}</li>`;
          }
          if (wantColdReveal && filesListEl && !notesFolded.has("files")) changedEls.push(filesListEl);
        }
      }

      if (timersChanged) {
        const timersCntEl = $("#np-timers-count");
        const timersListEl = $("#np-timers-list");
        if (coldLoading) {
          _npRefExtras.timers = 0;
          if (timersCntEl) timersCntEl.textContent = "";
          if (timersListEl) timersListEl.innerHTML = skelRowHTML(54);
        } else {
          const extraTimers = allTimers.slice(NOTES_COMPACT_TIMERS);
          _npRefExtras.timers = extraTimers.length;
          if (timersCntEl) timersCntEl.textContent = allTimers.length > 0 ? String(allTimers.length) : "";
          const timerRowHTML = (tm) => {
            const clk = formatNotebookTimerClock(tm.next_run), freq = formatNotebookTimerFreq(tm.spec);
            const tip = tx("notes.timerOpenTitle", "查看定时详情：{text}", { text: tm.text || "" });
            return `<li><button type="button" class="np-timer np-timer-btn" data-np-timer="${esc(tm.id || "")}" data-np-timer-spec="${esc(tm.spec || "")}" data-np-timer-text="${esc(tm.text || "")}" data-np-timer-next="${esc(tm.next_run || "")}" title="${esc(tip)}"><span class="np-timer-at">${esc(clk)}</span><span class="np-timer-txt">${esc(tm.text)}</span>${freq ? `<span class="np-timer-freq">${esc(freq)}</span>` : "<span></span>"}</button></li>`;
          };
          if (timersListEl) {
            timersListEl.innerHTML = allTimers.length
              ? allTimers.slice(0, NOTES_COMPACT_TIMERS).map(timerRowHTML).join("") + (extraTimers.length ? `<li class="np-fold np-fold-more" style="--stagger: 45ms"><div class="np-fold-inner"><ul class="np-list">${extraTimers.map(timerRowHTML).join("")}</ul></div></li>` : "")
              : `<li class="np-empty">${esc(tx("notes.emptyTimers", "暂无待跑定时"))}</li>`;
          }
          if (wantColdReveal && timersListEl && !notesFolded.has("timers")) changedEls.push(timersListEl);
        }
      }

      if (plansChanged || filesChanged || timersChanged) _npDomGen++;
      if (!opts.skipSyncExpanded) syncNotebookExpanded();
      else syncNotebookRefSections();
    };

    const doneSilent = (wantSmooth && !isColdReveal) ? gmNotes() : null;
    _inNotebookColdReveal = isColdReveal;
    _inNotebookSilentUpdate = !!doneSilent;
    try { applyDom(); } finally {
      _inNotebookColdReveal = false;
      _inNotebookSilentUpdate = false;
    }
    if (doneSilent) doneSilent();
    if (!coldLoading) clearNotebookColdHydrating(true);
    if (wantColdReveal) for (const el of changedEls) if (el && !el.hidden) gmIn(el, "is-np-reveal");
  }

  let _noNotesAnimRAF = 0, _notesClosingTimer = 0, _notesCloseOnEnd = null;
  let _notesSlotTimer = 0, _notesSlotOnEnd = null, _notesSlotPhase = "";
  const NOTES_SLOT_CLASSES = ["is-slot-exit-right", "is-slot-exit-left", "is-slot-enter-left", "is-slot-enter-right", "is-slot-delayed"];
  function clearNotesSlotMotion() {
    if (_notesSlotTimer) { clearTimeout(_notesSlotTimer); _notesSlotTimer = 0; }
    if (_notesSlotOnEnd && notesPane) {
      notesPane.removeEventListener?.("animationend", _notesSlotOnEnd);
      notesPane.removeEventListener?.("animationcancel", _notesSlotOnEnd);
      _notesSlotOnEnd = null;
    }
    _notesSlotPhase = "";
    if (notesPane) {
      notesPane.classList?.remove(...NOTES_SLOT_CLASSES);
      notesPane.style?.removeProperty?.("--np-exit-dx");
    }
  }
  function computeLeftNotesExitDx(sideShiftDx = 0) {
    const prevDrawerW = isDesktopDrawerViewport() ? (_lastDrawerW || drawerDefaultW(SIDE_RAIL_W)) : 0;
    const prevStageW = Math.max(320, vpWidth() - SIDE_RAIL_W - prevDrawerW);
    const prevLeft = computeLeftNotesGutter(prevStageW, currentColW());
    return sideShiftDx + (prevLeft - 16);
  }
  function playNotesSlotMotion(kind, opts = {}) {
    if (!notesPane) return;
    const prevPhase = _notesSlotPhase;
    clearNotesSlotMotion();
    const reduced = vpReducedMotion();
    if (reduced || !isWideNotesViewport()) return;
    const startEnter = (targetSide, delayed = false) => {
      if (!notesPane || notesPane.classList.contains("is-hidden")) { clearNotesSlotMotion(); return; }
      const enterCls = targetSide === "left" ? "is-slot-enter-left" : "is-slot-enter-right";
      const animName = targetSide === "left" ? "np-slot-enter-left" : "np-slot-enter-right";
      _notesSlotPhase = targetSide === "left" ? "enter-left" : "enter-right";
      notesPane.classList.add(enterCls);
      if (delayed) notesPane.classList.add("is-slot-delayed");
      const done = (ev) => {
        if (ev && ev.target !== notesPane) return;
        if (ev && ev.animationName && ev.animationName !== animName) return;
        clearNotesSlotMotion();
      };
      _notesSlotOnEnd = done;
      notesPane.addEventListener?.("animationend", done);
      notesPane.addEventListener?.("animationcancel", done);
      _notesSlotTimer = setTimeout(done, delayed ? 390 : 300);
    };
    if (kind === "enter-left" || kind === "enter-right") {
      startEnter(kind === "enter-left" ? "left" : "right", !!opts.delayed);
      return;
    }
    if (kind === "to-right" && prevPhase === "exit-right") { startEnter("right", false); return; }
    if (kind === "to-left" && prevPhase === "exit-left") { startEnter("left", false); return; }
    const exitLeft = kind === "to-right" || kind === "hide-left";
    const exitCls = exitLeft ? "is-slot-exit-left" : "is-slot-exit-right";
    const exitAnim = exitLeft ? "np-slot-exit-left" : "np-slot-exit-right";
    _notesSlotPhase = exitLeft ? "exit-left" : "exit-right";
    if (exitLeft && typeof opts.exitDx === "number" && Math.abs(opts.exitDx) >= 0.5) {
      notesPane.style?.setProperty?.("--np-exit-dx", Math.round(opts.exitDx) + "px");
    }
    notesPane.classList.add(exitCls);
    const finishExit = (ev) => {
      if (ev && ev.target !== notesPane) return;
      if (ev && ev.animationName && ev.animationName !== exitAnim) return;
      clearNotesSlotMotion();
      if (kind === "to-left") startEnter("left", false);
      else if (kind === "to-right") startEnter("right", false);
    };
    _notesSlotOnEnd = finishExit;
    notesPane.addEventListener?.("animationend", finishExit);
    notesPane.addEventListener?.("animationcancel", finishExit);
    _notesSlotTimer = setTimeout(finishExit, 115);
  }
  function clearNotesPendingTimers() {
    clearTimeout(_notesReturnAnimTimer); _notesReturnAnimTimer = 0;
    clearTimeout(_notesDeferredRenderTimer); _notesDeferredRenderTimer = 0;
  }
  function clearNotesDismissMotion(col = $("#v-collie")) {
    if (_notesClosingTimer) { clearTimeout(_notesClosingTimer); _notesClosingTimer = 0; }
    if (_notesCloseOnEnd && notesPane) {
      notesPane.removeEventListener?.("transitionend", _notesCloseOnEnd);
      notesPane.removeEventListener?.("transitioncancel", _notesCloseOnEnd);
      _notesCloseOnEnd = null;
    }
    if (col?.classList?.contains?.("is-notes-closing")) {
      col.classList.remove("is-notes-closing");
    }
    if (notesPane) {
      if (notesPane.classList?.contains?.("is-drag-dismissing")) {
        notesPane.classList.remove("is-drag-dismissing");
      }
      clearSheetDismissMotion(notesPane);
    }
    if (notesScrim) {
      if (notesScrim.classList?.contains?.("is-drag-dismissing")) {
        notesScrim.classList.remove("is-drag-dismissing");
      }
      clearSheetDismissMotion(notesScrim);
    }
  }
  function syncNotebookVisibility(opts = {}) {
    const col = $("#v-collie");
    if (!col || !notesPane) return;
    const immediate = !!opts.immediate, appEl = $("#app");
    const hasRightDrawer = isAnyRightDrawerOpen();
    const wideNotes = isWideNotesViewport(), drawerMode = !wideNotes;
    const blockedByDrawer = hasRightDrawer && !wideNotes;
    const blockedByPopover = hasTopRightOverlay();
    if (view !== "collie" && wideNotes) {
      stopNotebookTransition();
      sidePaneOverlay = ""; notesOpen = false;
      document.body?.classList?.toggle("collie-has-notes", false);
      if (sidebarAutoCollapsedByNotes && !isOverlaySidebarViewport()) {
        sidebarAutoCollapsedByNotes = false;
        if (sideCollapsed) setSideCollapsed(false, { skipPersist: true, immediate: true, fromNotebook: true });
      }
      return;
    }
    const prevMode = notesPane.getAttribute("data-side-mode") || sidePaneActiveMode;
    const drawerChanged = _lastNotesDrawerMode !== null && _lastNotesDrawerMode !== drawerMode;
    const wasHidden = notesPane.classList.contains("is-hidden"), hadNotes = col.classList.contains("has-notes");
    const wasNotesLeft = col.classList.contains("notes-left");
    let wantOpen = false, keepSlot = false;
    if (view === "collie" && !blockedByDrawer) {
      if (wideNotes) {
        sidePaneOverlay = "";
        const allowDrawerNotes = !hasRightDrawer || sideCollapsed || drawerLeftSlot !== "sidebar";
        keepSlot = sidePanePref !== "none" && allowDrawerNotes && (!opts.fromDrawer || !hasRightDrawer || notesOpen || hadNotes);
        wantOpen = keepSlot && !blockedByPopover;
        if (sidePanePref !== "none") sidePaneActiveMode = normalizeNotesTab(sidePanePref);
      } else {
        if (blockedByPopover) sidePaneOverlay = "";
        wantOpen = keepSlot = !!sidePaneOverlay;
        if (sidePaneOverlay) sidePaneActiveMode = normalizeNotesTab(sidePaneOverlay);
      }
    } else sidePaneOverlay = "";
    const notesLeft = view === "collie" && wideNotes && hasRightDrawer && keepSlot;
    const wantLeftNotes = notesLeft && keepSlot;
    const autoCollapseSide = wantLeftNotes && !sideCollapsed && !opts.fromSidebar && !isOverlaySidebarViewport();
    const autoRestoreSide = !wantLeftNotes && sidebarAutoCollapsedByNotes && !opts.fromSidebar && !isOverlaySidebarViewport();
    const stateUnchanged = (wasHidden === !wantOpen) && (hadNotes === keepSlot) && (wasNotesLeft === notesLeft), modeChanged = prevMode !== sidePaneActiveMode;
    if (stateUnchanged && !modeChanged && !drawerChanged && !wantOpen && !opts.force && !autoRestoreSide) {
      if (_lastNotesDrawerMode === null) _lastNotesDrawerMode = drawerMode;
      notesOpen = false;
      return;
    }
    const notesClassChanging = view === "collie" && !opts.skipScrollAnchor && !(opts.fromDrawer && opts.deferShift) && (wasNotesLeft !== notesLeft || hadNotes !== keepSlot);
    if (notesClassChanging && !opts.fromDrawer && !opts.fromSidebar && collieLayoutLock) cancelCollieLayoutLock();
    const notesSc = notesClassChanging && !collieInitialAnchor && !activeJump ? viewScroller("collie") : null;
    const notesScrollSnap = notesSc && notesSc.clientHeight > 0
      ? (((opts.fromDrawer || opts.fromSidebar) && collieLayoutLock?.snap) || captureColliePos(notesSc, { pinScreen: true }))
      : null;
    if (autoCollapseSide) {
      sidebarAutoCollapsedByNotes = true;
      setSideCollapsed(true, { skipPersist: true, immediate: !!opts.fromDrawer || immediate, fromNotebook: true, fromDrawer: !!opts.fromDrawer, deferShift: !!opts.deferShift, leftNotesDock: true });
    }
    if (autoRestoreSide) {
      sidebarAutoCollapsedByNotes = false;
      if ((opts.fromDrawer || opts.deferShift || immediate) && sideCollapsed) {
        setSideCollapsed(false, { skipPersist: true, immediate: true, fromNotebook: true, fromDrawer: !!opts.fromDrawer, deferShift: !!opts.deferShift });
      }
    }
    _lastNotesDrawerMode = drawerMode;
    if (!wantOpen) {
      if (typeof cancelNotesTopicRename === "function") cancelNotesTopicRename({ skipRender: true });
      if (typeof hideTopicMergeBar === "function") hideTopicMergeBar("notes");
    }
    const hideImmediate = immediate || (autoRestoreSide && !wantOpen);
    if (!wantOpen || hideImmediate || drawerChanged) stopNotebookTransition();
    const suppressAnim = hideImmediate && (!stateUnchanged || drawerChanged);
    if (suppressAnim) {
      col.classList.add("no-notes-anim");
      if (_noNotesAnimRAF && typeof cancelAnimationFrame === "function") { cancelAnimationFrame(_noNotesAnimRAF); _noNotesAnimRAF = 0; }
    }
    if (drawerChanged) {
      clearNotesPendingTimers();
      clearNotesDismissMotion(col);
      notesPane._pendingDismissMotion = null;
      notesPane.classList.remove("is-handoff-in", "is-return-in", "is-dragging", "is-sheet-spring");
      if (notesPane.style) notesPane.style.transform = "";
      if (notesScrim?.style) notesScrim.style.opacity = "";
      if (npBodyEl && !drawerMode && !notesExpanded) npBodyEl.scrollTop = 0;
    }
    const mode = normalizeNotesTab(sidePaneActiveMode);
    sidePaneActiveMode = mode;
    const sideChanged = autoCollapseSide || autoRestoreSide;
    const preSideW = (!sideChanged && typeof opts.sideW === "number" && opts.sideW >= 0)
      ? opts.sideW
      : (view === "collie" && !blockedByDrawer && keepSlot && wideNotes
          ? ((immediate || sideChanged) ? resolvedPostSideW(opts.sideW) : currentSideW())
          : -1);
    const dragMotion = notesPane._pendingDismissMotion || null;
    notesPane._pendingDismissMotion = null;
    const reducedMotion = vpReducedMotion();
    const slotSideSwapped = wideNotes && !drawerChanged && !wasHidden && wantOpen && (wasNotesLeft !== notesLeft);
    const leftHidingBySidebar = wideNotes && !drawerChanged && wasNotesLeft && !wasHidden && !wantOpen && !!opts.fromSidebar;
    const leftEnteringWithSideCollapse = wideNotes && !drawerChanged && wasHidden && wantOpen && notesLeft && (!!opts.fromSideCollapseRecall || (autoCollapseSide && !opts.fromDrawer));
    if (immediate || reducedMotion || drawerChanged || !wideNotes) clearNotesSlotMotion();
    notesOpen = wantOpen;
    if (wasNotesLeft !== notesLeft) col.classList.toggle("notes-left", notesLeft);
    if (hadNotes !== keepSlot) col.classList.toggle("has-notes", keepSlot);
    if (notesScrollSnap) {
      applyColliePos(notesSc, notesScrollSnap);
      syncCollieResizeBaseline();
    }
    if (keepSlot || wideNotes || immediate || reducedMotion) {
      if (col.classList.contains("is-notes-closing") || _notesClosingTimer || _notesCloseOnEnd) {
        clearNotesDismissMotion(col);
      }
    } else if ((hadNotes || !wasHidden) && !keepSlot && !wideNotes) {
      clearNotesDismissMotion(col);
      col.classList.add("is-notes-closing");
      if (dragMotion) {
        notesPane.classList.add("is-drag-dismissing");
        if (notesScrim) notesScrim.classList.add("is-drag-dismissing");
        applySheetDismissMotion(notesPane, notesScrim, dragMotion);
      }
      const closeMs = dragMotion ? dragMotion.durationMs : (vpWidth() <= 760 ? 200 : 195);
      const settleClose = (ev) => {
        if (ev && ev.target !== notesPane) return;
        if (ev && ev.propertyName && ev.propertyName !== "transform") return;
        clearNotesDismissMotion(col);
        clearSheetWillChange(notesPane);
        if (notesScrim) clearSheetWillChange(notesScrim);
      };
      _notesCloseOnEnd = settleClose;
      notesPane.addEventListener?.("transitionend", settleClose);
      _notesClosingTimer = setTimeout(settleClose, closeMs + 60);
    }
    const wantBodyNotes = keepSlot && wideNotes;
    if (document.body?.classList?.contains("collie-has-notes") !== wantBodyNotes) {
      document.body?.classList?.toggle("collie-has-notes", wantBodyNotes);
      if (toastHost?.children?.length > 0) syncToastTopOffset(toastHost);
    }
    const shiftMode = view === "collie" && !hasRightDrawer && keepSlot ? "notes" : "none";
    if (opts.deferShift) {
      _collieShiftMode = shiftMode;
      _collieShiftTarget = shiftMode === "notes" && wideNotes ? computeCollieShiftPx(280, preSideW) : 0;
    } else syncCollieLeftShift(shiftMode, { immediate: immediate || view !== "collie" || hasRightDrawer, sideW: preSideW });
    if (wasHidden !== !wantOpen) {
      const openSettleMs = opts.fromDrawerClose ? 430 : (wideNotes ? 380 : 370);
      notesPane._slideSettleAt = (!immediate && wantOpen) ? performance.now() + openSettleMs : 0;
      if (vpWidth() <= 760 || (!wantOpen && !wideNotes)) {
        if (immediate || reducedMotion) { clearSheetWillChange(notesPane); if (notesScrim) clearSheetWillChange(notesScrim); }
        else {
          const wcMs = !wantOpen ? ((dragMotion ? dragMotion.durationMs : (vpWidth() <= 760 ? 200 : 195)) + 60) : 300;
          promoteSheetWillChange(notesPane, "transform", wcMs);
          if (notesScrim) promoteSheetWillChange(notesScrim, "opacity", wcMs);
        }
      }
      notesPane.classList.toggle("is-handoff-in", !!(wantOpen && opts.fromDrawerClose && !immediate));
      notesPane.classList.toggle("is-hidden", !wantOpen);
      if (!wantOpen) { clearNotesPendingTimers(); clearNotebookColdHydrating(false); notesPane.classList.remove("is-return-in"); }
    } else if (!wantOpen) {
      notesPane._slideSettleAt = 0; clearNotesPendingTimers(); clearNotebookColdHydrating(false); notesPane.classList.remove("is-handoff-in", "is-return-in");
    }
    if (!immediate && !reducedMotion && !suppressAnim) {
      if (slotSideSwapped) {
        notesPane.classList.remove("is-handoff-in", "is-return-in");
        notesPane._slideSettleAt = performance.now() + 380;
        playNotesSlotMotion(notesLeft ? "to-left" : "to-right", { exitDx: !notesLeft ? computeLeftNotesExitDx(autoRestoreSide ? (SIDE_RAIL_W - expandedSideW()) : 0) : 0 });
      } else if (leftHidingBySidebar) {
        playNotesSlotMotion("hide-left", { exitDx: computeLeftNotesExitDx(typeof opts.sideExitDx === "number" ? opts.sideExitDx : (SIDE_RAIL_W - expandedSideW())) });
      } else if (leftEnteringWithSideCollapse) {
        notesPane.classList.remove("is-handoff-in");
        notesPane._slideSettleAt = performance.now() + 380;
        playNotesSlotMotion("enter-left", { delayed: true });
      } else if (wasHidden !== !wantOpen) {
        clearNotesSlotMotion();
      }
    }
    notesPane.setAttribute("data-side-mode", mode);
    notesPane.setAttribute("aria-label", mode === "pins" ? tx("notes.titlePins", "小本本 · 书签") : tx("notes.titleThreads", "小本本 · 话题"));
    if (!wantOpen) {
      const ae = document.activeElement;
      if (ae && notesPane.contains?.(ae) && typeof ae.blur === "function") ae.blur();
    }
    notesPane.setAttribute("aria-hidden", wantOpen ? "false" : "true");
    if ("inert" in notesPane) notesPane.inert = !wantOpen;
    if (drawerMode && wantOpen) {
      notesPane.setAttribute("role", "dialog");
      notesPane.setAttribute("aria-modal", "true");
    } else {
      notesPane.removeAttribute?.("role");
      notesPane.removeAttribute?.("aria-modal");
    }
    const tabMap = { threads: ["np-tab-threads", npTabThreadsBtn, npPanelThreadsEl], pins: ["np-tab-pins", npTabPinsBtn, npPanelPinsEl] };
    npSecTasksEl?.setAttribute("aria-labelledby", tabMap[mode][0]);
    for (const k of NOTES_TABS) {
      const [, btn, panel] = tabMap[k];
      const on = k === mode;
      if (btn) { btn.classList.toggle("on", on); btn.setAttribute("aria-selected", on ? "true" : "false"); btn.tabIndex = on ? 0 : -1; }
      if (panel) panel.hidden = !on;
    }
    const swapDone = opts.animateModeSwap && !opts.skipSwapFlip && modeChanged && !wasHidden && !immediate && wantOpen && gmNotes();
    if (notesBtn) {
      notesBtn.classList.toggle("on", wantOpen);
      notesBtn.classList.toggle("is-card-open", wantOpen);
      notesBtn.setAttribute("aria-pressed", wantOpen ? "true" : "false");
      notesBtn.setAttribute("aria-hidden", wantOpen ? "true" : "false");
      notesBtn.tabIndex = wantOpen ? -1 : 0;
      if (wantOpen && document.activeElement === notesBtn && typeof notesBtn.blur === "function") notesBtn.blur();
    }
    if (wantOpen) {
      if (immediate && wideNotes && isNotebookColdLoading()) {
        notesPane.classList.add("is-np-cold-hydrating");
        if (_nbColdHydrateTimer) clearTimeout(_nbColdHydrateTimer);
        _nbColdHydrateTimer = setTimeout(() => clearNotebookColdHydrating(true), 450);
      } else if (!immediate) {
        clearNotebookColdHydrating(false);
      }
      if (wideNotes && !col.hidden && !col.classList.contains("is-parked") && (_lastCollieTopH <= 0 || drawerChanged)) scheduleCollieLayoutBatch({ topHeight: true });
      renderNotebook({ noMorph: true, skipSyncExpanded: true });
      if (mode === "threads") renderCollieThreadsMenu();
      if (typeof renderNotebookPins === "function") renderNotebookPins();
      if (opts.animateModeSwap && modeChanged && !wasHidden && !immediate) {
        const incoming = tabMap[mode][2];
        for (const k of NOTES_TABS) if (k !== mode) tabMap[k][2]?.classList?.remove("is-mode-entering");
        if (incoming) {
          clearTimeout(_npModeAnimTimer);
          incoming.classList.remove("is-mode-entering"); void incoming.offsetWidth; incoming.classList.add("is-mode-entering");
          _npModeAnimTimer = setTimeout(() => { _npModeAnimTimer = 0; incoming.classList.remove("is-mode-entering"); }, 200);
        }
        if (swapDone) swapDone();
      }
    } else if (drawerChanged && typeof renderNotebookPins === "function") renderNotebookPins();
    syncNotebookExpanded();
    scheduleNotebookScrollEdge();
    if (hasRightDrawer) syncDrawerBackButtons();
    if (autoRestoreSide && sideCollapsed) {
      setSideCollapsed(false, { skipPersist: true, immediate, fromNotebook: true });
      if (notesScrollSnap) {
        applyColliePos(notesSc, notesScrollSnap);
        syncCollieResizeBaseline();
      }
    }
    if (!wantOpen && !wasHidden) flushPendingUnreadAnchor();
    if (suppressAnim) {
      if (typeof requestAnimationFrame === "function") {
        _noNotesAnimRAF = requestAnimationFrame(() => { _noNotesAnimRAF = requestAnimationFrame(() => { _noNotesAnimRAF = 0; col.classList.remove("no-notes-anim"); }); });
      } else col.classList.remove("no-notes-anim");
    }
  }
  function switchNotebookTab(nextTab) {
    const mode = normalizeNotesTab(nextTab);
    if (sidePaneActiveMode === mode && notesOpen) return;
    const shouldTransition = notesOpen && !notesPane?.classList?.contains("is-hidden");
    const run = () => {
      if (typeof cancelNotesTopicRename === "function") cancelNotesTopicRename({ skipRender: mode === "threads" });
      if (typeof hideTopicMergeBar === "function") hideTopicMergeBar("notes");
      sidePaneActiveMode = mode;
      if (isWideNotesViewport()) persistSidePanePref(mode);
      else sidePaneOverlay = mode;
      if (mode === "threads") {
        if (!notebookData) loadNotebook(false);
        const entries = allKnownEntries();
        renderCollieThreadsMenu(computeReplyThreads(entries), entries);
      }
      syncNotebookVisibility({ animateModeSwap: true, skipSwapFlip: true });
    };
    if (shouldTransition) runNotebookTransition(run, { resetScrollTop: true });
    else { run(); if (npBodyEl) npBodyEl.scrollTop = 0; scheduleNotebookScrollEdge(); }
  }
  let _notesDeferredRenderTimer = 0, _notesIdlePreRenderTimer = 0, _notesIdlePreRenderIdle = 0;
  function clearNotesIdlePreRender() {
    if (_notesIdlePreRenderTimer) { clearTimeout(_notesIdlePreRenderTimer); _notesIdlePreRenderTimer = 0; }
    if (_notesIdlePreRenderIdle && typeof cancelIdleCallback === "function") { cancelIdleCallback(_notesIdlePreRenderIdle); _notesIdlePreRenderIdle = 0; }
  }
  function scheduleNotesIdlePreRender() {
    clearNotesIdlePreRender();
    if (!notesPane || notesOpen || !notebookData || view !== "collie") return;
    const run = () => {
      clearNotesIdlePreRender();
      if (!notesOpen && notebookData && view === "collie") {
        renderNotebook({ noMorph: true });
        if (typeof renderCollieThreadsMenu === "function") renderCollieThreadsMenu();
        if (typeof renderNotebookPins === "function") renderNotebookPins();
      }
    };
    if (typeof requestIdleCallback === "function") _notesIdlePreRenderIdle = requestIdleCallback(run, { timeout: 220 });
    else _notesIdlePreRenderTimer = setTimeout(run, 120);
  }
  function loadNotebook(force = false) {
    if (_nbFetchPromise) {
      if (!force || (performance.now() - _nbFetchStartedAt) < 1200) return _nbFetchPromise;
    } else if (notebookFetching && !force) {
      return Promise.resolve();
    }
    const mySeq = ++_nbFetchSeq;
    const wasColdLoading = isNotebookColdLoading();
    notebookFetching = true;
    _nbInitialLoadArmed = false;
    _nbFetchStartedAt = performance.now();
    if (!notebookData) apiEtags.delete("notebook");
    const pinSeqBefore = _topicPinSeq;
    const p = (async () => {
      try {
        const r = await api("/api/super/notebook", { etagKey: "notebook" });
        if (mySeq !== _nbFetchSeq) return;
        if (r?._notModified) {
          _nbLastFetchedAt = performance.now();
          _nbLoadSettled = true;
          return;
        }
        if (r && typeof r === "object") {
          const prevData = notebookData;
          const prevBodySig = prevData ? notebookBodyFingerprint(prevData) : "";
          const nextBodySig = notebookBodyFingerprint(r);
          notebookData = r;
          _nbLastFetchedAt = performance.now();
          _nbLoadSettled = true;
          const bodyUnchanged = !!prevData && !wasColdLoading && !_lastNbColdLoading && nextBodySig === prevBodySig && !!_lastNotebookRenderKey;
          const canCheckPins = hasExplicitPinnedTopics(r) && _topicPinSeq === pinSeqBefore && !pinnedTopicsLocal.size && !_pinnedTopicsMigrating;
          const pinsUnchanged = !canCheckPins || (serverHasPinnedTopics && notebookPinnedTopicsSig(r.pinned_topics) === notebookPinnedTopicsSig(sup?.pinned_topics));
          if (bodyUnchanged && pinsUnchanged) return;
          const applyLoaded = () => {
            let pinsChanged = false;
            if (hasExplicitPinnedTopics(r) && _topicPinSeq === pinSeqBefore && !pinnedTopicsLocal.size && !_pinnedTopicsMigrating) {
              pinsChanged = reconcileNotebookPinnedTopics(r.pinned_topics, { skipRender: notesOpen }) === true;
            }
            if (notesOpen) {
              renderNotebook({ smooth: true, forceTasksRender: pinsChanged });
            }
          };
          if (notesOpen) {
            const remain = notesPane?._slideSettleAt ? (notesPane._slideSettleAt - performance.now()) : 0;
            if (remain > 16) {
              clearTimeout(_notesDeferredRenderTimer);
              _notesDeferredRenderTimer = setTimeout(() => { _notesDeferredRenderTimer = 0; if (notesOpen) applyLoaded(); }, Math.min(420, Math.ceil(remain)));
            } else applyLoaded();
          } else if (typeof isLayoutGliding === "function" && isLayoutGliding()) {
            clearTimeout(_notesDeferredRenderTimer);
            _notesDeferredRenderTimer = setTimeout(() => {
              _notesDeferredRenderTimer = 0;
              if (notesOpen) {
                const rem = notesPane?._slideSettleAt ? (notesPane._slideSettleAt - performance.now()) : 0;
                if (rem > 16) {
                  _notesDeferredRenderTimer = setTimeout(() => { _notesDeferredRenderTimer = 0; if (notesOpen) applyLoaded(); }, Math.min(420, Math.ceil(rem)));
                } else applyLoaded();
              } else {
                if (hasExplicitPinnedTopics(r) && _topicPinSeq === pinSeqBefore && !pinnedTopicsLocal.size && !_pinnedTopicsMigrating) {
                  reconcileNotebookPinnedTopics(r.pinned_topics);
                }
                scheduleNotesIdlePreRender();
              }
            }, 340);
          } else {
            if (hasExplicitPinnedTopics(r) && _topicPinSeq === pinSeqBefore && !pinnedTopicsLocal.size && !_pinnedTopicsMigrating) {
              reconcileNotebookPinnedTopics(r.pinned_topics);
            }
            scheduleNotesIdlePreRender();
          }
        }
      } catch {
        if (mySeq === _nbFetchSeq) {
          _nbLoadSettled = true;
          notebookFetching = false;
          _nbInitialLoadArmed = false;
          if (!notebookData && notesOpen && _lastNbColdLoading) {
            const remain = notesPane?._slideSettleAt ? (notesPane._slideSettleAt - performance.now()) : 0;
            if (remain > 16) {
              clearTimeout(_notesDeferredRenderTimer);
              _notesDeferredRenderTimer = setTimeout(() => { _notesDeferredRenderTimer = 0; if (notesOpen && !notebookData) renderNotebook({ smooth: true }); }, Math.min(420, Math.ceil(remain)));
            } else renderNotebook({ smooth: true });
          }
        }
      } finally {
        if (mySeq === _nbFetchSeq) {
          notebookFetching = false;
          _nbInitialLoadArmed = false;
          _nbFetchPromise = null;
        }
      }
    })();
    _nbFetchPromise = p;
    return p;
  }
  const NB_RECENT_FETCH_SKIP_MS = 3000;
  function isNotebookRecentlyFetched() {
    const lastAt = Math.max(_nbFetchStartedAt, _nbLastFetchedAt);
    return !!(notebookData && lastAt > 0 && (performance.now() - lastAt) < NB_RECENT_FETCH_SKIP_MS);
  }
  function resetNotebookCacheState() {
    if (notebookRefreshTimer) { clearTimeout(notebookRefreshTimer); notebookRefreshTimer = 0; }
    if (_notesDeferredRenderTimer) { clearTimeout(_notesDeferredRenderTimer); _notesDeferredRenderTimer = 0; }
    if (_notesIdlePreRenderTimer) { clearTimeout(_notesIdlePreRenderTimer); _notesIdlePreRenderTimer = 0; }
    if (_notesIdlePreRenderIdle && typeof cancelIdleCallback === "function") {
      try { cancelIdleCallback(_notesIdlePreRenderIdle); } catch {}
    }
    _notesIdlePreRenderIdle = 0;
    _nbFetchSeq++;
    notebookData = null;
    notebookFetching = false;
    notebookLastRefreshSig = "";
    notebookRefreshPendingSigChanged = false;
    _nbLoadSettled = false;
    _nbInitialLoadArmed = false;
    _nbFetchPromise = null;
    _nbFetchStartedAt = 0;
    _nbLastFetchedAt = 0;
    apiEtags.delete("notebook");
  }
  function scheduleNotebookRefresh(sig = "") {
    if (!notesOpen) return;
    if (sig && sig === notebookLastRefreshSig && notebookData) return;
    const isInitialSig = !notebookLastRefreshSig;
    const sigChanged = !isInitialSig && !!sig && sig !== notebookLastRefreshSig;
    if (sig) notebookLastRefreshSig = sig;
    if (isInitialSig && (notebookFetching || isNotebookRecentlyFetched())) return;
    if (sigChanged) notebookRefreshPendingSigChanged = true;
    if (notebookRefreshTimer) return;
    notebookRefreshTimer = setTimeout(() => {
      notebookRefreshTimer = 0;
      const hadSigChanged = notebookRefreshPendingSigChanged;
      notebookRefreshPendingSigChanged = false;
      if (view !== "collie" || !notesOpen) return;
      if (!hadSigChanged && isNotebookRecentlyFetched()) return;
      loadNotebook(false);
    }, 2500);
  }
  function openFromNotebook(fn) {
    const ret = captureNotesReturnTo();
    if (!isWideNotesViewport()) sidePaneOverlay = "";
    fn(ret);
  }
  notesBtn?.addEventListener("click", () => {
    if (view !== "collie") return;
    clearDrawerReturnStack({ syncHistory: true });
    if (notesOpen) {
      if (isWideNotesViewport()) persistSidePanePref("none");
      else sidePaneOverlay = "";
      syncNotebookVisibility();
      return;
    }
    closeAllColliePopovers();
    const targetMode = normalizeNotesTab(sidePaneActiveMode);
    if (isWideNotesViewport()) persistSidePanePref(targetMode);
    else sidePaneOverlay = targetMode;
    if (!notebookData) _nbInitialLoadArmed = true;
    const hadThread = !!activeThreadRoot, hadWorker = !!activeWorkerKey, hadFile = !!$("#app")?.classList?.contains("has-file");
    const keepRightDrawer = (hadThread || hadWorker || hadFile) && isWideNotesViewport();
    if (keepRightDrawer) setDrawerLeftSlot("notes");
    if (targetMode === "threads") { const entries = allKnownEntries(); renderCollieThreadsMenu(computeReplyThreads(entries), entries); }
    if ((hadThread || hadWorker || hadFile) && !keepRightDrawer) {
      if (hadThread) closeThreadDrawer({ rerender: true, dismissAll: true });
      if (hadWorker) closeWorkerDrawer({ dismissAll: true });
      if (hadFile) closeFilePane({ dismissAll: true });
    } else syncNotebookVisibility();
    loadNotebook(true);
  });
  const hideNotebookFromCard = (ev) => {
    ev?.stopPropagation?.();
    if (isWideNotesViewport()) persistSidePanePref("none");
    else sidePaneOverlay = "";
    syncNotebookVisibility();
  };
  $("#np-close")?.addEventListener("click", hideNotebookFromCard);
  npExpBtn?.addEventListener("click", (ev) => { ev.preventDefault(); ev.stopPropagation(); setNotesExpanded(!notesExpanded); });
  notesScrim?.addEventListener("click", hideNotebookFromCard);
  bindDrawerSheetDrag(
    notesPane,
    notesScrim,
    [$("#np-handle"), npHeadEl],
    () => notesOpen && !isWideNotesViewport(),
    () => { fileNavStack = []; clearDrawerReturnStack({ syncHistory: true }); hideNotebookFromCard(); },
    { scrollAreas: [$("#np-body")] },
  );
  for (const [k, btn] of [["threads", npTabThreadsBtn], ["pins", npTabPinsBtn]]) {
    btn?.addEventListener("click", (ev) => { ev.preventDefault(); ev.stopPropagation(); switchNotebookTab(k); });
  }
  npTabsEl?.addEventListener("keydown", (ev) => {
    if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(ev.key)) return;
    ev.preventDefault();
    const cur = NOTES_TABS.indexOf(normalizeNotesTab(sidePaneActiveMode));
    const nextTab = NOTES_TABS[ev.key === "Home" ? 0 : ev.key === "End" ? NOTES_TABS.length - 1 : (cur + (ev.key === "ArrowRight" ? 1 : -1) + NOTES_TABS.length) % NOTES_TABS.length];
    switchNotebookTab(nextTab);
    ({ threads: npTabThreadsBtn, pins: npTabPinsBtn })[nextTab]?.focus?.();
  });
  notesPane?.addEventListener("keydown", (ev) => {
    if ((ev.key !== "ArrowDown" && ev.key !== "ArrowUp") || ev.target?.matches?.("[role=tab], input, textarea")) return;
    const rowSel = ".th-pop-item, .np-pin-row, .np-plan-row, .np-file, .np-timer-btn";
    const rows = [...(notesPane.querySelectorAll?.(rowSel) || [])].filter((el) => el.offsetParent !== null);
    if (!rows.length) return;
    const i = rows.indexOf(ev.target?.closest?.(rowSel));
    const next = rows[ev.key === "ArrowDown" ? Math.min(rows.length - 1, i + 1) : Math.max(0, i < 0 ? 0 : i - 1)];
    if (next) { ev.preventDefault(); next.focus?.(); }
  });
  notesPane?.addEventListener("click", (ev) => {
    if (ev.target.closest("#np-close, #np-handle, #np-exp-btn, .topic-merge-hint, .th-inline-form, .np-pin-grp, [data-unpin], [data-goto-pin]")) return;
    const tabBtn = ev.target.closest("[data-np-tab]");
    if (tabBtn) { ev.preventDefault(); ev.stopPropagation(); switchNotebookTab(tabBtn.dataset.npTab); return; }
    if (ev.target.closest("#np-tabs, [data-th-pick], [data-th-rename], [data-th-pin], [data-th-continue], [data-th-worker], [data-th-standalone-worker], [data-th-inactive-toggle], [data-th-search]")) return;
    const foldBtn = ev.target.closest("[data-np-fold]");
    if (foldBtn) { ev.preventDefault(); ev.stopPropagation(); toggleNotebookRefFold(foldBtn.dataset.npFold); return; }
    const refMoreBtn = ev.target.closest("[data-np-ref-more]");
    if (refMoreBtn) { ev.preventDefault(); ev.stopPropagation(); toggleNotebookRefExpand(refMoreBtn.dataset.npRefMore); return; }
    const planBtn = ev.target.closest("[data-np-plan], [data-np-okr-obj], [data-np-okr-open]");
    if (planBtn) {
      ev.preventDefault(); ev.stopPropagation();
      const fp = planBtn.dataset.npFilePath || notebookData?.okr?.file_path || "";
      if (fp) {
        openFromNotebook((ret) => {
          const anchorTitle = String(planBtn.dataset.npAnchorTitle || "").trim(), anchorLine = Number(planBtn.dataset.npAnchorLine) || 0;
          const anchor = (anchorTitle || anchorLine > 0) ? { kind: String(planBtn.dataset.npAnchorKind || "").trim() || "item", title: anchorTitle, objective: String(planBtn.dataset.npAnchorObj || "").trim(), line: anchorLine } : null;
          const openOpts = {};
          if (ret) openOpts.returnTo = ret;
          if (anchor) openOpts.anchor = anchor;
          openFile(fp, Object.keys(openOpts).length ? openOpts : undefined);
        });
      }
      return;
    }
    const linkEl = ev.target.closest("[data-np-link]");
    if (linkEl) {
      ev.stopPropagation();
      return;
    }
    const fBtn = ev.target.closest("[data-np-file]");
    if (fBtn) {
      ev.preventDefault();
      const fp = fBtn.dataset.npFile;
      if (fp) {
        if (IMG_EXT.test(fp)) {
          const { items, index } = collectNotebookImageGallery(fp, fBtn.closest?.("#np-files-list") || $("#np-files-list"));
          if (items.length) openLightbox(items, index);
          return;
        }
        openFromNotebook((ret) => openFile(fp, ret ? { returnTo: ret } : undefined));
      }
      return;
    }
    const tmBtn = ev.target.closest("[data-np-timer]");
    if (tmBtn) {
      ev.preventDefault(); ev.stopPropagation();
      const tmId = String(tmBtn.dataset.npTimer || "").trim();
      if (!isWideNotesViewport()) {
        sidePaneOverlay = "";
        syncNotebookVisibility();
      }
      clearDrawerReturnStack({ syncHistory: false });
      pendingFocusTimerId = tmId;
      autoTab = "timers";
      store.set("autoTab", "timers");
      if (location.hash === "#/auto") openAuto();
      else {
        location.hash = "#/auto";
        if (view !== "auto") route();
      }
      return;
    }
    if (ev.target.closest("[data-np-expand]")) { ev.preventDefault(); ev.stopPropagation(); setNotesExpanded(true); return; }
    if (!isWideNotesViewport()) return;
    if (ev.target.closest("button, a, input, textarea, select, [role='button'], [role='tab'], .th-row-wrap, .np-pin-row")) return;
    const sel = window.getSelection?.();
    if (sel && !sel.isCollapsed && typeof notesPane.contains === "function" && notesPane.contains(sel.anchorNode)) return;
    ev.preventDefault();
    setNotesExpanded(!notesExpanded);
  });
  document.addEventListener("keydown", (ev) => {
    if (ev.key !== "Escape" || ev.defaultPrevented || ev.isComposing || ev.keyCode === 229) return;
    if (!notesOpen || superSearchOpen || document.querySelector("dialog[open]")) return;
    if (typeof isTopicRenameOrMergeActive === "function" && isTopicRenameOrMergeActive()) return;
    if (!isWideNotesViewport()) { sidePaneOverlay = ""; syncNotebookVisibility(); }
    else if (notesExpanded) setNotesExpanded(false);
  });
  npBodyEl?.addEventListener("scroll", scheduleNotebookScrollEdge, { passive: true });
  if (typeof ResizeObserver === "function") {
    const collieTopEl = $("#v-collie .collie-top");
    if (collieTopEl) new ResizeObserver((entries) => {
      if (isLayoutGliding()) return;
      syncCollieTopHeight(entries?.[0]?.borderBoxSize?.[0]?.blockSize || entries?.[0]?.contentRect?.height || 0);
    }).observe(collieTopEl);
    if (npBodyEl) {
      const npScrollRO = new ResizeObserver(() => {
        if (!isLayoutGliding() && !_npTrans && !_inNotebookTransition) scheduleNotebookScrollEdge();
      });
      npScrollRO.observe(npBodyEl);
      if (npSecTasksEl) npScrollRO.observe(npSecTasksEl);
      if (npRefEl) npScrollRO.observe(npRefEl);
    }
  }
  _onSideExpandCloseNotebook = (opts = {}) => {
    if (view !== "collie" || !isWideNotesViewport() || !isAnyRightDrawerOpen()) return;
    syncNotebookVisibility({ immediate: !!opts.immediate, fromSidebar: true, sideExitDx: opts.exitDx, skipScrollAnchor: !!opts.skipScrollAnchor });
  };
  _canRecallLeftNotes = () => sidePanePref !== "none";
  _onSideCollapseRecallNotebook = (opts = {}) => {
    if (view !== "collie" || !isWideNotesViewport() || !isAnyRightDrawerOpen()) return false;
    if (sidePanePref === "none") return false;
    setDrawerLeftSlot("notes");
    syncNotebookVisibility({ immediate: !!opts.immediate, fromSidebar: true, fromSideCollapseRecall: !opts.immediate, skipScrollAnchor: !!opts.skipScrollAnchor });
    return true;
  };
  let lastLayoutResizeW = innerWidth;
  window.addEventListener("resize", () => {
    const wChanged = innerWidth !== lastLayoutResizeW;
    const nbModeChanged = _lastNotesDrawerMode !== null && _lastNotesDrawerMode !== isNotesDrawerMode();
    lastLayoutResizeW = innerWidth;
    if (!wChanged && !nbModeChanged && !activeWorkerKey && (!pane || pane.hidden)) return;
    finishDrawerGlide(true); finishSideGlide(true);
    if (view === "collie" && (wChanged || nbModeChanged)) { stopNotebookTransition(); clearCollieShiftInline(); syncCollieTopHeight(); syncNotebookVisibility({ immediate: true }); }
    if (wChanged) {
      const histSyncNow = isDrawerHistorySyncEnabled();
      if (histSyncNow !== drawerHistorySyncActive) { drawerHistorySyncActive = histSyncNow; if (!histSyncNow) drawerHistoryGen++; }
      syncDrawerBackButtons();
    }
    const desktopMode = isDesktopDrawerViewport();
    if (!desktopMode) for (const el of [pane, tdDrawer, wdDrawer]) if (el?.style) el.style.width = "";
    if (pane && !pane.hidden) { if (desktopMode) setFileW(unifiedDrawerW()); syncFileWidenUI(); }
    if (activeWorkerKey) { if (wChanged) applyWorkerWidth(); if (curWdMode() === "screen") fitWdTerm(); }
  }, { passive: true });
