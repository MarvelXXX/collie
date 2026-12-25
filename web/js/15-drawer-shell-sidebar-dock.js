  // ───────────────────────────── Unified Three-in-One Right Drawer Shell (File / Thread / Dispatched Worker)
  const pane = $("#file-view");
  const fileScrim = $("#file-scrim");
  const fvWidenBtn = $("#fv-widen");
  let drawerWide = !!store.get("drawerWide", store.get("threadWide", false));
  let fileWide = drawerWide;
  let threadWide = drawerWide;
  let sidePaneOverlay = "";
  let notesOpen = false;
  const normalizeDrawerLeftSlot = (v) => (v === "sidebar" ? "sidebar" : "notes");
  let drawerLeftSlot = normalizeDrawerLeftSlot(store.get("drawerLeftSlot", "notes"));
  let sidebarAutoCollapsedByNotes = false;
  var _onSideExpandCloseNotebook = null;
  var _onSideCollapseRecallNotebook = null;
  var _canRecallLeftNotes = null;
  function setDrawerLeftSlot(next) {
    drawerLeftSlot = normalizeDrawerLeftSlot(next);
    store.set("drawerLeftSlot", drawerLeftSlot);
  }
  let _lastFileW = 0;
  let activeWorkerKey = null; // "" | workerName | paneId when #worker-drawer is open
  let wdPaneId = "";
  let wdWorkerName = "";
  let wdHistId = "";
  let wdArchiveOnly = false;
  function activeArchiveHistId() { return wdArchiveOnly ? wdHistId : ""; }
  let wdFromThread = "";
  let wdTaskTitle = "";
  let wdTaskNote = "";
  let wdScrollRestoreGen = 0;
  let wdScrollRestoreActive = false;
  let wdMode = "chat";
  let wdPeekMode = "";
  let wdComposerOpen = false;
  let wdWasLive = false;
  let wdLastLiveTitle = "";
  let wdLastLivePaneId = "";
  let workerWide = drawerWide;
  let _lastWorkerW = 0;
  let _lastDrawerW = 460;

  const SIDE_RAIL_W = 54;
  const NOTES_WIDE_MIN = 1280;
  const NOTES_WIDE_MQ = "(min-width: 1280px) and (hover: hover) and (pointer: fine)";
  const NOTES_CARD_W = 256;
  const NOTES_GUTTER_MIN = 56 / 3;
  const NOTES_GUTTER_MAX = 64;
  function computeLeftNotesGutter(stageW, colW = currentColW()) {
    return Math.max(NOTES_GUTTER_MIN, Math.min(NOTES_GUTTER_MAX, (stageW - NOTES_CARD_W - colW) / 3));
  }
  function leftNotesDockFootprint(stageW, colW = currentColW()) {
    return NOTES_CARD_W + computeLeftNotesGutter(stageW, colW);
  }
  const expandedSideW = () => Math.max(268, Math.min(300, 108 + vpWidth() * 0.16));
  const isOverlaySidebarViewport = () => getViewportSnap().overlaySide;
  const isDesktopDrawerViewport = () => getViewportSnap().desktopDrawer;
  const currentSideW = () => {
    const w = vpWidth();
    if (w <= 760) return 0;
    if (isOverlaySidebarViewport()) return SIDE_RAIL_W;
    if (w > 1000 && $("#app")?.classList?.contains("side-collapsed")) return SIDE_RAIL_W;
    return expandedSideW();
  };
  const resolvedPostSideW = (preSideW = -1) => {
    const w = vpWidth();
    if (w <= 760) return 0;
    if (isOverlaySidebarViewport()) return SIDE_RAIL_W;
    if (w > 1000 && $("#app")?.classList?.contains("side-collapsed")) return SIDE_RAIL_W;
    if (typeof preSideW === "number" && preSideW > SIDE_RAIL_W + 1) return preSideW;
    return expandedSideW();
  };
  const isLeftDockedNotesOpen = (colEl = $("#v-collie")) => !!(
    view === "collie" &&
    colEl?.classList?.contains("has-notes") &&
    colEl?.classList?.contains("notes-left") &&
    isWideNotesViewport()
  );
  const isAnyRightDrawerOpen = () => {
    const appEl = $("#app");
    return !!(
      activeThreadRoot || activeWorkerKey ||
      appEl?.classList?.contains("has-drawer") ||
      appEl?.classList?.contains("has-file") ||
      appEl?.classList?.contains("has-thread") ||
      appEl?.classList?.contains("has-worker")
    );
  };
  const drawerAvail = (overrideSideW) => {
    const sideW = (typeof overrideSideW === "number" && overrideSideW >= 0) ? overrideSideW : currentSideW();
    return Math.max(480, vpWidth() - sideW);
  };
  const drawerDefaultW = (overrideSideW) => {
    const avail = drawerAvail(overrideSideW);
    const std = Math.round(Math.min(540, Math.max(440, vpWidth() * 0.34)));
    return Math.max(360, Math.min(std, avail - 340));
  };
  const drawerWideW = (overrideSideW) => {
    const avail = drawerAvail(overrideSideW);
    const minMain = vpWidth() >= 1400 ? 340 : 320;
    const target = Math.round(avail * 0.50);
    const maxSafe = Math.max(480, avail - minMain);
    return Math.min(Math.max(540, target), maxSafe);
  };
  const drawerMaxW = (overrideSideW) => Math.max(420, drawerAvail(overrideSideW) - 340);
  const drawerNormalMaxW = (overrideSideW) => Math.max(
    drawerDefaultW(overrideSideW),
    Math.min(drawerMaxW(overrideSideW), drawerWideW(overrideSideW) - 160),
  );
  const drawerDragMaxW = () => {
    const avail = drawerAvail();
    return Math.max(drawerMaxW(), drawerWideW(), Math.min(Math.round(avail * 0.78), avail - 200));
  };
  const drawerGripWideCut = () => Math.max(drawerDefaultW() + 60, drawerWideW() - 48);
  const unifiedDrawerW = (overrideSideW) => (
    drawerWide
      ? drawerWideW(overrideSideW)
      : Math.max(360, Math.min(store.get("drawerW", 0) || drawerDefaultW(overrideSideW), drawerNormalMaxW(overrideSideW)))
  );
  const setUnifiedDrawerWide = (next, opts = null) => {
    drawerWide = !!next;
    fileWide = drawerWide;
    threadWide = drawerWide;
    workerWide = drawerWide;
    if (!drawerWide && opts?.fromToggle) {
      const saved = Number(store.get("drawerW", 0)) || 0;
      if (saved > drawerDefaultW() + 60) store.del("drawerW");
    }
    store.set("drawerWide", drawerWide);
    store.set("threadWide", drawerWide);
  };
  const setAppDrawerW = (px) => {
    const w = Math.round(px);
    _lastDrawerW = w;
    const appEl = $("#app");
    if (appEl?.style) appEl.style.setProperty("--drawer-w", w + "px");
  };
  const syncAppDrawerClasses = () => {
    const appEl = $("#app");
    if (!appEl) return;
    const hasF = appEl.classList.contains("has-file");
    const hasT = appEl.classList.contains("has-thread");
    const hasW = appEl.classList.contains("has-worker");
    appEl.classList.toggle("has-drawer", hasF || hasT || hasW);
    const wide = isDesktopDrawerViewport() && (
      (hasT && threadWide) || (hasF && fileWide) || (hasW && workerWide)
    );
    appEl.classList.toggle("drawer-wide", wide);
  };
  let _drawerGlideRAF = 0;
  let _drawerGlideFallbackTimer = 0;
  let _drawerGlideCleanup = null;
  let _drawerGlideState = null;
  let _drawerGlideGen = 0;
  const isLayoutGliding = () => !!(_drawerGlideState || _sideGlideCleanup);
  _isGlideActive = isLayoutGliding;
  const scrollerGutterW = (sc) => (sc ? Math.max(0, (sc.offsetWidth || 0) - (sc.clientWidth || 0)) : 0);

  let _parkedSuperRows = [];
  let _parkedSuperTimer = 0;
  let _parkedSuperGen = 0;
  let _parkedSuperScroller = null;
  let _parkedSuperOnScroll = null;
  function supportsCvHiddenParking() {
    return typeof CSS !== "undefined" && typeof CSS.supports === "function"
      && CSS.supports("content-visibility", "hidden")
      && CSS.supports("contain-intrinsic-block-size", "1px");
  }
  function cancelParkedSuperTimer() {
    if (_parkedSuperTimer) {
      if (typeof cancelIdleCallback === "function" && _parkedSuperTimer._isIdle) {
        cancelIdleCallback(_parkedSuperTimer.id);
      } else {
        clearTimeout(_parkedSuperTimer.id ?? _parkedSuperTimer);
      }
      _parkedSuperTimer = 0;
    }
  }
  function unbindParkedSuperScroll() {
    if (_parkedSuperScroller && _parkedSuperOnScroll) {
      _parkedSuperScroller.removeEventListener?.("scroll", _parkedSuperOnScroll);
      _parkedSuperScroller.removeEventListener?.("wheel", _parkedSuperOnScroll);
    }
    _parkedSuperScroller = null;
    _parkedSuperOnScroll = null;
  }
  function unparkSuperRowBatch(sc, rows) {
    if (!rows || !rows.length) return;
    const valid = rows.filter((el) => el && el.isConnected !== false && el.classList?.contains?.("is-layout-parked"));
    if (!valid.length) return;
    let shBefore = 0;
    let stBefore = 0;
    let anchorEl = null;
    let anchorTopBefore = 0;
    if (sc && sc.clientHeight > 0 && view === "collie") {
      shBefore = sc.scrollHeight;
      stBefore = sc.scrollTop;
      const superThread = $("#super-thread");
      const sr = sc.getBoundingClientRect?.();
      const readingPos = ScrollController.readingPosition;
      const readingId = readingPos?.anchorId || "";
      if (readingId && superThread && sr) {
        const cand = superThread.querySelector?.(`.msg[data-id="${CSS.escape(readingId)}"], .event[data-id="${CSS.escape(readingId)}"]`);
        const row = cand?.closest?.(".say, .mine") || cand;
        if (cand && (!row || !row.classList?.contains?.("is-layout-parked")) && typeof cand.getBoundingClientRect === "function") {
          const cr = cand.getBoundingClientRect();
          if (cr.height > 0 && cr.bottom > sr.top && cr.top < sr.bottom) {
            anchorEl = cand;
            anchorTopBefore = (typeof readingPos.anchorOffset === "number" && typeof readingPos.blockOffset !== "number")
              ? (sr.top + readingPos.anchorOffset)
              : cr.top;
          }
        }
      }
      const kids = !anchorEl ? superThread?.children : null;
      if (kids && kids.length && sr) {
        let lo = 0, hi = kids.length - 1;
        while (lo < hi) {
          const mid = (lo + hi) >> 1;
          const r = kids[mid]?.getBoundingClientRect?.();
          if (r && r.bottom < sr.top) lo = mid + 1;
          else hi = mid;
        }
        for (let i = lo; i < Math.min(kids.length, lo + 12); i++) {
          const c = kids[i];
          if (c && !c.classList?.contains?.("is-layout-parked") && typeof c.getBoundingClientRect === "function") {
            const r = c.getBoundingClientRect();
            if (r.height > 0 && r.bottom > sr.top && r.top < sr.bottom) {
              anchorEl = c;
              anchorTopBefore = r.top;
              break;
            }
          }
        }
      }
    }
    if (sc && sc.clientHeight > 0 && view === "collie") markProgrammaticScroll(120);
    const settleTheme = _parkedThemeDirty;
    for (let i = 0; i < valid.length; i++) {
      const el = valid[i];
      if (settleTheme) el.classList.add("is-theme-settle");
      el.classList.remove("is-layout-parked");
      if (el.style) el.style.containIntrinsicBlockSize = "";
    }
    if (settleTheme && valid.length) {
      void valid[0].offsetHeight;
      const clearSettle = () => {
        for (let i = 0; i < valid.length; i++) valid[i].classList?.remove?.("is-theme-settle");
      };
      if (typeof requestAnimationFrame === "function") requestAnimationFrame(clearSettle);
      else clearSettle();
    }
    if (sc && sc.clientHeight > 0 && view === "collie") {
      if (anchorEl && anchorEl.isConnected !== false) {
        const delta = anchorEl.getBoundingClientRect().top - anchorTopBefore;
        if (Math.abs(delta) > 0.5) {
          markProgrammaticScroll(80);
          sc.scrollTop = Math.max(0, Math.round(sc.scrollTop + delta));
        }
      } else {
        const delta = sc.scrollHeight - shBefore;
        if (Math.abs(delta) > 0.5) {
          const target = Math.max(0, Math.round(stBefore + delta));
          if (Math.abs(sc.scrollTop - target) > 0.5) {
            markProgrammaticScroll(80);
            sc.scrollTop = target;
          }
        }
      }
      if (ScrollController.readingPosition) {
        ScrollController.readingPosition.scrollTop = sc.scrollTop;
      }
    }
  }
  let _parkedScrollKeep = false;
  let _parkedThemeDirty = false;
  function unparkNearViewportRows(sc) {
    if (!_parkedSuperRows.length || !sc?.getBoundingClientRect) return;
    const sr = sc.getBoundingClientRect();
    if (!sr || sr.height <= 0) return;
    const buf = Math.max(600, Math.round(sr.height * 1.35));
    const topLim = sr.top - buf, botLim = sr.bottom + buf;
    const near = [], rest = [];
    for (let i = 0; i < _parkedSuperRows.length; i++) {
      const el = _parkedSuperRows[i];
      if (!el?.isConnected || !el.classList?.contains("is-layout-parked")) continue;
      const r = el.getBoundingClientRect?.();
      if (!r || (r.bottom >= topLim && r.top <= botLim)) near.push(el);
      else rest.push(el);
    }
    _parkedSuperRows = rest;
    if (near.length) unparkSuperRowBatch(sc, near);
    if (!_parkedSuperRows.length) { _parkedScrollKeep = false; _parkedThemeDirty = false; unbindParkedSuperScroll(); }
  }
  function scheduleScrollParkedUnpark(sc) {
    if (_parkedScrollKeep && _parkedSuperRows.length) {
      scheduleUnparkSuperRows(sc || _parkedSuperScroller || viewScroller("collie"));
    }
  }
  function flushParkedSuperRows() {
    _parkedSuperGen++;
    _parkedScrollKeep = false;
    cancelParkedSuperTimer();
    const sc = _parkedSuperScroller || (view === "collie" ? viewScroller("collie") : null);
    unbindParkedSuperScroll();
    if (!_parkedSuperRows.length) return;
    const rows = _parkedSuperRows;
    _parkedSuperRows = [];
    unparkSuperRowBatch(sc, rows);
    _parkedThemeDirty = false;
  }
  function parkOffscreenSuperRows(sc, opts = null) {
    if (!sc || view !== "collie" || superSearchOpen || !supportsCvHiddenParking()) return false;
    const superThread = $("#super-thread");
    const kids = superThread?.children;
    const minRows = Math.max(4, Number(opts?.minRows) || 24);
    if (!kids || kids.length <= minRows || typeof sc.getBoundingClientRect !== "function") return false;
    const sr = sc.getBoundingClientRect();
    if (!sr || sr.height <= 0) return false;
    _parkedSuperGen++;
    cancelParkedSuperTimer();
    const belowOnly = !!opts?.belowOnly;
    const keepDuringScroll = !!opts?.keepDuringScroll;
    if (!keepDuringScroll) _parkedScrollKeep = false;
    const buf = Math.max(600, Math.round(sr.height * 1.35));
    const topLim = sr.top - buf;
    const botLim = sr.bottom + buf;
    // Binary-search first child intersecting [topLim, botLim] (clean read before any DOM writes).
    let lo = 0, hi = kids.length - 1;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      const r = kids[mid]?.getBoundingClientRect?.();
      if (r && r.bottom < topLim) lo = mid + 1;
      else hi = mid;
    }
    let visStart = lo;
    let visEnd = lo;
    for (let i = lo; i < kids.length; i++) {
      const r = kids[i]?.getBoundingClientRect?.();
      visEnd = i;
      if (r && r.top > botLim) break;
    }
    visStart = belowOnly ? 0 : Math.max(0, visStart - 4);
    visEnd = Math.min(kids.length - 1, visEnd + 4);
    if (visStart === 0 && visEnd >= kids.length - 1) return false;

    const realDom = typeof Document === "function" && document instanceof Document;
    const toPark = [];
    const toUnpark = [];
    for (let i = 0; i < kids.length; i++) {
      const el = kids[i];
      if (!el?.classList || !el.style) continue;
      const isRow = el.classList.contains("say") || el.classList.contains("mine") || el.classList.contains("event");
      if (!isRow) continue;
      const inVis = i >= visStart && i <= visEnd;
      const already = el.classList.contains("is-layout-parked");
      if (inVis) {
        if (already) toUnpark.push(el);
      } else if (!already) {
        if (el.classList.contains("flash") || hasMountedHtmlCardIn(el)) continue;
        const padY = el.classList.contains("event")
          ? (el.classList.contains("error") ? 18 : 8)
          : (realDom
            ? (el.classList.contains("say") && el.classList.contains("cont") ? 23 : 0)
            : (el.classList.contains("mine") && !el.classList.contains("is-media-only") ? 20 : 0));
        const h = Math.max(1, Math.round((el.offsetHeight || 0) - padY));
        if (h > 0) toPark.push({ el, h, idx: i });
      }
    }
    if (!toPark.length && !toUnpark.length && !_parkedSuperRows.length) return false;
    // Pure write pass (0 interleaved layout reads).
    for (let i = 0; i < toUnpark.length; i++) {
      const el = toUnpark[i];
      el.classList.remove("is-layout-parked");
      el.style.containIntrinsicBlockSize = "";
    }
    for (let i = 0; i < toPark.length; i++) {
      const { el, h } = toPark[i];
      el.style.containIntrinsicBlockSize = h + "px";
      el.classList.add("is-layout-parked");
    }
    // Order parked list closest-to-viewport first so idle un-parking warms adjacent rows first.
    const nextParked = [];
    const midIdx = (visStart + visEnd) >> 1;
    for (let i = 0; i < kids.length; i++) {
      const el = kids[i];
      if (el?.classList?.contains?.("is-layout-parked")) {
        nextParked.push({ el, dist: Math.abs(i - midIdx) });
      }
    }
    nextParked.sort((a, b) => a.dist - b.dist);
    _parkedSuperRows = nextParked.map((x) => x.el);
    if (_parkedSuperRows.length) {
      if (keepDuringScroll) _parkedScrollKeep = true;
      if (_parkedSuperScroller !== sc) {
        unbindParkedSuperScroll();
        _parkedSuperScroller = sc;
        _parkedSuperOnScroll = (ev) => {
          if (ev?.type !== "wheel" && (isLayoutGliding() || performance.now() < programmaticScrollUntil)) return;
          if (!_parkedSuperRows.length) return;
          if (_parkedScrollKeep) {
            if (ev?.type === "wheel" ? (ev.deltaY > 0) : (collieScrollDir >= 0)) {
              unparkNearViewportRows(sc);
            }
            return;
          }
          flushParkedSuperRows();
        };
        sc.addEventListener?.("scroll", _parkedSuperOnScroll, { passive: true });
        sc.addEventListener?.("wheel", _parkedSuperOnScroll, { passive: true });
      }
    }
    return _parkedSuperRows.length > 0;
  }
  function scheduleUnparkSuperRows(sc) {
    if (!_parkedSuperRows.length) {
      unbindParkedSuperScroll();
      return;
    }
    cancelParkedSuperTimer();
    const gen = ++_parkedSuperGen;
    const stepUnpark = (deadline) => {
      _parkedSuperTimer = 0;
      if (_parkedSuperGen !== gen || !_parkedSuperRows.length) {
        if (!_parkedSuperRows.length) unbindParkedSuperScroll();
        return;
      }
      if (isLayoutGliding() || intModal?.open) return;
      if (deadline && !deadline.didTimeout && typeof deadline.timeRemaining === "function" && deadline.timeRemaining() < 8) {
        queueNext();
        return;
      }
      // Unpark one small bounded batch per idle frame to avoid long-task collisions.
      const chunk = _parkedSuperRows.splice(0, 6);
      if (chunk.length) unparkSuperRowBatch(sc, chunk);
      if (_parkedSuperRows.length) {
        queueNext();
      } else {
        _parkedScrollKeep = false;
        _parkedThemeDirty = false;
        unbindParkedSuperScroll();
      }
    };
    const queueNext = () => {
      if (typeof requestIdleCallback === "function") {
        _parkedSuperTimer = { id: requestIdleCallback(stepUnpark, { timeout: 450 }), _isIdle: true };
      } else {
        _parkedSuperTimer = { id: setTimeout(() => stepUnpark(null), 16), _isIdle: false };
      }
    };
    queueNext();
  }
  _themeSwitchParkFn = () => {
    if (view !== "collie") return null;
    const sc = viewScroller("collie");
    if (!sc || !parkOffscreenSuperRows(sc, { minRows: 12 })) return null;
    _parkedThemeDirty = true;
    return sc;
  };
  _themeSwitchUnparkFn = (sc) => { scheduleUnparkSuperRows(sc); };
  function captureVisibleSuperMineEls(sc) {
    const mineEls = [];
    const superThread = sc ? $("#super-thread") : null;
    const kids = superThread?.children;
    if (!kids || !kids.length || typeof superThread.getBoundingClientRect !== "function") return mineEls;
    const scRect = sc.getBoundingClientRect?.();
    const topLim = scRect ? scRect.top - 80 : -80;
    const botLim = scRect ? scRect.bottom + 80 : innerHeight + 80;
    const maxScan = Math.min(kids.length, 60);
    for (let i = kids.length - 1; i >= kids.length - maxScan; i--) {
      const ch = kids[i];
      if (!ch?.classList?.contains?.("mine") || !ch.style) continue;
      const r = ch.getBoundingClientRect?.();
      if (!r || r.height <= 0) continue;
      if (r.bottom >= topLim && r.top <= botLim) mineEls.push(ch);
    }
    if (!mineEls.length && kids.length > maxScan) {
      let lo = 0, hi = kids.length - maxScan - 1;
      while (lo < hi) {
        const mid = (lo + hi) >> 1;
        const r = kids[mid]?.getBoundingClientRect?.();
        if (r && r.bottom < topLim) lo = mid + 1;
        else hi = mid;
      }
      for (let i = Math.max(0, lo - 4); i < Math.min(kids.length - maxScan, lo + 40); i++) {
        const ch = kids[i];
        if (!ch?.classList?.contains?.("mine") || !ch.style) continue;
        const r = ch.getBoundingClientRect?.();
        if (!r || r.height <= 0) continue;
        if (r.bottom >= topLim && r.top <= botLim) mineEls.push(ch);
        else if (r.top > botLim) break;
      }
    }
    return mineEls;
  }
  // Pre-mutation read snapshot for desktop drawer open/close: gathers sideW, gutter, scroll
  // anchor, and visible right-aligned .mine bubbles BEFORE any DOM write (0 forced reflows).
  function captureDesktopDrawerMetrics(sc = null, opts = null) {
    const sideW = currentSideW();
    const gutter = sc ? scrollerGutterW(sc) : 0;
    let lockSnap = null;
    if (sc && !opts?.skipLockSnap) {
      if (opts?.anchorEntryId) {
        const entrySnap = captureEntryAnchor(sc, opts.anchorEntryId);
        if (entrySnap && entrySnap.anchorOffset >= -8) lockSnap = entrySnap;
      }
      if (!lockSnap) lockSnap = captureColliePos(sc, { pinScreen: true });
    }
    const mineEls = (sc && opts?.captureMine) ? captureVisibleSuperMineEls(sc) : [];
    return { sideW, gutter, lockSnap, mineEls };
  }
  function mainColWidthChangesForDrawer(drawerW, sideW, gutter = 0) {
    if (drawerW <= 0) return false;
    const wideNotesOpen = view === "collie" && $("#v-collie")?.classList?.contains("has-notes") && isWideNotesViewport() && (sideCollapsed || drawerLeftSlot !== "sidebar");
    const openSideW = wideNotesOpen ? SIDE_RAIL_W : sideW;
    const fullSideW = (wideNotesOpen && sidebarAutoCollapsedByNotes) ? expandedSideW() : sideW;
    const fullCanvas = Math.max(480, innerWidth - fullSideW);
    const openCanvas = Math.max(480, innerWidth - openSideW);
    const colW = currentColW();
    const openMainW = Math.max(320, openCanvas - drawerW);
    const dock = wideNotesOpen ? leftNotesDockFootprint(openMainW, colW) : 0;
    const fullT = threadMetrics(fullCanvas, colW, gutter);
    const openT = threadMetrics(Math.max(240, openMainW - dock), colW, gutter, wideNotesOpen ? NOTES_GUTTER_MIN : 20);
    return openT.effColW < fullT.effColW - 0.5;
  }
  function threadMetrics(mainW, colW, gutter = 0, minPad = 20) {
    const innerW = Math.max(240, mainW - gutter);
    const effColW = Math.min(colW, Math.max(240, innerW - minPad * 2));
    return { innerW, effColW, padLeft: (mainW - effColW) / 2 };
  }
  function composerMetrics(mainW, colW, minPad = 12) {
    const effCompW = Math.min(colW + 24, Math.max(240, mainW - minPad * 2));
    return { effCompW, padLeft: (mainW - effCompW) / 2 };
  }

  function cubicBezierY(t, x1, y1, x2, y2) {
    if (t <= 0) return 0;
    if (t >= 1) return 1;
    const cx = 3 * x1, bx = 3 * (x2 - x1) - cx, ax = 1 - cx - bx;
    const cy = 3 * y1, by = 3 * (y2 - y1) - cy, ay = 1 - cy - by;
    let u = t;
    for (let i = 0; i < 6; i++) {
      const x = ((ax * u + bx) * u + cx) * u - t;
      const dx = (3 * ax * u + 2 * bx) * u + cx;
      if (Math.abs(x) < 1e-6 || Math.abs(dx) < 1e-6) break;
      u = Math.min(1, Math.max(0, u - x / dx));
    }
    return Math.min(1, Math.max(0, ((ay * u + by) * u + cy) * u));
  }
  function easeOutSilk(t) { return cubicBezierY(t, 0.22, 1, 0.36, 1); }
  function easeOutDrawerResize(t) { return cubicBezierY(t, 0.28, 0.80, 0.28, 1); }
  function easeOutSheetClose(t) { return cubicBezierY(t, 0.32, 0.72, 0, 1); }
  function deferIdle(fn, timeout = 220) {
    return typeof requestIdleCallback === "function" ? requestIdleCallback(fn, { timeout }) : setTimeout(fn, 0);
  }
  function flushDeferredToastOffset() {
    if (_toastTopOffsetDeferred) {
      _toastTopOffsetDeferred = false;
      if (toastHost?.children?.length > 0) syncToastTopOffset(toastHost);
    }
  }
  function flushPostGlideRichSync() {
    if (_tablePending.size) {
      if (_tableBatchRAF && typeof cancelAnimationFrame === "function") { cancelAnimationFrame(_tableBatchRAF); _tableBatchRAF = 0; }
      const batch = [..._tablePending];
      _tablePending.clear();
      syncTablesBatch(batch);
    }
    if (_codePending.size) {
      if (_codeBatchRAF && typeof cancelAnimationFrame === "function") { cancelAnimationFrame(_codeBatchRAF); _codeBatchRAF = 0; }
      const batch = [..._codePending];
      _codePending.clear();
      syncCodeBlocksBatch(batch);
    }
    if (_codeHeightPending.size) {
      if (_codeHeightBatchRAF && typeof cancelAnimationFrame === "function") { cancelAnimationFrame(_codeHeightBatchRAF); _codeHeightBatchRAF = 0; }
      const batch = [..._codeHeightPending];
      _codeHeightPending.clear();
      syncCodeHeightFolds(batch);
    }
    if (_rvStagePending.size) {
      if (_rvStageRAF && typeof cancelAnimationFrame === "function") { cancelAnimationFrame(_rvStageRAF); _rvStageRAF = 0; }
      const batch = [..._rvStagePending];
      _rvStagePending.clear();
      for (const c of batch) if (c.isConnected) syncRichStageScroll(c);
    }
    if (_pendingHtmlCardHeights.size) {
      const entries = [..._pendingHtmlCardHeights.entries()];
      _pendingHtmlCardHeights.clear();
      for (const [rec, h] of entries) applyHtmlCardHeight(rec, h, { skipStick: true });
    }
    flushDeferredToastOffset();
  }
  function finishDrawerGlide(snapToEnd = true) {
    if (_drawerGlideRAF && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(_drawerGlideRAF);
      _drawerGlideRAF = 0;
    }
    if (_drawerGlideFallbackTimer) {
      clearTimeout(_drawerGlideFallbackTimer);
      _drawerGlideFallbackTimer = 0;
    }
    const fn = _drawerGlideCleanup;
    _drawerGlideCleanup = null;
    _drawerGlideState = null;
    if (fn) fn(snapToEnd);
  }
  function captureCollieVisualShift(wasAnyDrawer, prevOpenW = 0, overrideSideW, overrideGutter) {
    if (_drawerGlideState) {
      const st = _drawerGlideState;
      const thread = st.basePadLeft != null ? (st.basePadLeft + st.curChatX) : st.curChatX;
      const comp = st.baseCompPadLeft != null ? (st.baseCompPadLeft + st.curCompX) : (st.curCompX ?? thread);
      finishDrawerGlide(true);
      return { thread, comp, fromMidGlide: true };
    }
    if (wasAnyDrawer) {
      const sc = view === "collie" ? viewScroller("collie") : null;
      const sideW = (typeof overrideSideW === "number" && overrideSideW >= 0) ? overrideSideW : currentSideW();
      const canvas = Math.max(480, innerWidth - sideW);
      const gutter = typeof overrideGutter === "number" ? overrideGutter : scrollerGutterW(sc);
      const colW = currentColW();
      const openMainW = Math.max(320, canvas - (prevOpenW || _lastDrawerW || 0));
      const hasLeftDock = isLeftDockedNotesOpen();
      const dock = hasLeftDock ? leftNotesDockFootprint(openMainW, colW) : 0;
      const fromM = threadMetrics(Math.max(240, openMainW - dock), colW, gutter, hasLeftDock ? NOTES_GUTTER_MIN : 20);
      const fullM = threadMetrics(canvas, colW, gutter);
      const fromC = composerMetrics(Math.max(240, openMainW - dock), colW, hasLeftDock ? 16 : 12);
      const fullC = composerMetrics(canvas, colW);
      return {
        thread: (dock + fromM.padLeft) - fullM.padLeft,
        comp: (dock + fromC.padLeft) - fullC.padLeft,
        compCenter: (dock + (openMainW - dock) / 2) - (canvas / 2),
        dock,
        fromMidGlide: false,
      };
    }
    const cur = _collieShiftCur || 0;
    return { thread: cur, comp: cur, compCenter: cur, dock: 0, fromMidGlide: false };
  }
  function canRunDesktopDrawerGlide(appEl = $("#app")) {
    const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    return !reduced && isDesktopDrawerViewport() && typeof requestAnimationFrame === "function" && !!appEl;
  }
  function captureDrawerResizeSnapshot(drawerEl) {
    const sideW = currentSideW();
    const sc = view === "collie" ? viewScroller("collie") : null;
    const gutter = scrollerGutterW(sc);
    const pinSnap = (sc && drawerEl === tdDrawer && _threadMainPin?.entryId)
      ? captureEntryAnchor(sc, _threadMainPin.entryId)
      : null;
    const lockSnap = (pinSnap && pinSnap.anchorOffset >= -8)
      ? pinSnap
      : (sc ? (collieLayoutLock?.snap || captureColliePos(sc)) : null);
    const mineEls = captureVisibleSuperMineEls(sc);
    if (sc && view === "collie") parkOffscreenSuperRows(sc);
    let drawerScroller = null;
    let drawerAtBottom = false;
    if (drawerEl === wdDrawer && wdThreadEl && curWdMode() === "chat") {
      drawerScroller = wdThreadEl;
      drawerAtBottom = (wdThreadEl.scrollHeight - wdThreadEl.scrollTop - wdThreadEl.clientHeight) <= 24;
    } else if (drawerEl === tdDrawer) {
      const tb = $("#td-body");
      if (tb) {
        drawerScroller = tb;
        drawerAtBottom = (tb.scrollHeight - tb.scrollTop - tb.clientHeight) <= 24;
      }
    }
    return { sideW, gutter, lockSnap, mineEls, drawerScroller, drawerAtBottom };
  }
  function clearDrawerWidenSettle(drawerEl) {
    if (!drawerEl) return;
    if (drawerEl._widenSettleTimer) {
      clearTimeout(drawerEl._widenSettleTimer);
      drawerEl._widenSettleTimer = 0;
    }
    drawerEl.classList?.remove?.("is-widen-settle");
  }
  function preStageDesktopDrawer(appEl, kind, fromW = 0, toW = 0) {
    if (!canRunDesktopDrawerGlide(appEl)) return "";
    if (kind === "open") {
      appEl.style.setProperty("--drawer-stage-w", "0px");
      appEl.classList.add("is-drawer-opening");
      return "is-drawer-opening";
    }
    if (kind === "widen" && Math.max(0, toW - fromW) >= 1) {
      appEl.style.setProperty("--drawer-widen-delta", Math.round(toW - fromW) + "px");
      appEl.classList.add("is-drawer-widening");
      return "is-drawer-widening";
    }
    if (kind === "narrow" && Math.max(0, fromW - toW) >= 1) {
      appEl.classList.add("is-drawer-narrowing");
      return "is-drawer-narrowing";
    }
    return "";
  }
  function clearPreStagedDesktopDrawer(appEl, stageCls) {
    if (!appEl || !stageCls) return;
    appEl.classList.remove(stageCls);
    if (stageCls === "is-drawer-opening") appEl.style.removeProperty("--drawer-stage-w");
    else if (stageCls === "is-drawer-widening" || stageCls === "is-drawer-narrowing") {
      appEl.style.removeProperty("--drawer-widen-delta");
    }
  }
  function runDesktopDrawerGlide(cfg = {}) {
    const {
      kind, drawerEl, fromW = 0, toW = 0, startOffset = 0, targetShift = 0,
      lockSnap: passedSnap = null, resizeSnap = null,
      sideW: passedSideW = -1, gutter: passedGutter = -1, mineEls: passedMineEls = null,
      onDone = null, onPostGlide = null,
    } = cfg;
    const appEl = $("#app");
    const colEl = $("#v-collie");
    const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (reduced || !isDesktopDrawerViewport() || typeof requestAnimationFrame !== "function" || !appEl) {
      finishDrawerGlide(true);
      clearDrawerWidenSettle(drawerEl);
      clearCollieShiftInline();
      _collieShiftCur = kind === "close" ? targetShift : 0;
      if (onDone) onDone();
      if (onPostGlide) onPostGlide();
      if (_parkedSuperRows.length) flushParkedSuperRows();
      return false;
    }
    finishDrawerGlide(true);
    clearDrawerWidenSettle(drawerEl);
    const glideGen = ++_drawerGlideGen;
    clearCollieShiftInline();
    const isResizeGlide = kind === "widen" || kind === "narrow";
    if (isResizeGlide) {
      const deltaW = kind === "widen" ? Math.max(0, toW - fromW) : Math.max(0, fromW - toW);
      if (deltaW < 1) { if (onDone) onDone(); if (onPostGlide) onPostGlide(); return false; }
      const sc = view === "collie" ? viewScroller("collie") : null;
      const sideW = typeof resizeSnap?.sideW === "number" ? resizeSnap.sideW : (passedSideW >= 0 ? passedSideW : currentSideW());
      const gutter = typeof resizeSnap?.gutter === "number" ? resizeSnap.gutter : (passedGutter >= 0 ? passedGutter : scrollerGutterW(sc));
      const lockSnap = resizeSnap ? (resizeSnap.lockSnap || null) : (sc ? (passedSnap || collieLayoutLock?.snap || captureColliePos(sc)) : null);
      const mineEls = Array.isArray(resizeSnap?.mineEls) ? resizeSnap.mineEls : [];
      const drawerScroller = resizeSnap?.drawerScroller || null;
      const drawerAtBottom = !!resizeSnap?.drawerAtBottom;
      const stageCls = kind === "widen" ? "is-drawer-widening" : "is-drawer-narrowing";
      if (kind === "widen") {
        appEl.style.setProperty("--drawer-widen-delta", Math.round(deltaW) + "px");
      } else {
        appEl.style.removeProperty("--drawer-widen-delta");
      }
      appEl.classList.add(stageCls);
      const canvas = Math.max(480, innerWidth - sideW);
      const colW = currentColW();
      const hasLeftDock = isLeftDockedNotesOpen(colEl);
      const fromMainW = Math.max(320, canvas - fromW);
      const toMainW = Math.max(320, canvas - toW);
      const fromDock = hasLeftDock ? leftNotesDockFootprint(fromMainW, colW) : 0;
      const toDock = hasLeftDock ? leftNotesDockFootprint(toMainW, colW) : 0;
      const tPadMin = hasLeftDock ? NOTES_GUTTER_MIN : 20;
      const cPadMin = hasLeftDock ? 16 : 12;
      const fullT = threadMetrics(canvas, colW, gutter);
      const fromT = threadMetrics(Math.max(240, fromMainW - fromDock), colW, gutter, tPadMin);
      const toT = threadMetrics(Math.max(240, toMainW - toDock), colW, gutter, tPadMin);
      const fullC = composerMetrics(canvas, colW);
      const fromC = composerMetrics(Math.max(240, fromMainW - fromDock), colW, cPadMin);
      const toC = composerMetrics(Math.max(240, toMainW - toDock), colW, cPadMin);
      const basePadLeft = (toDock + toT.padLeft) - fullT.padLeft;
      const baseCompPadLeft = (toDock + toC.padLeft) - fullC.padLeft;
      const chatFrom = (fromDock + fromT.padLeft) - (toDock + toT.padLeft);
      const mineDeltaFrom = fromT.effColW - toT.effColW;
      const threadWidthChanged = Math.abs(mineDeltaFrom) >= 1;
      const compFrom = ((fromDock + fromMainW) - (toDock + toMainW)) / 2;
      const headFrom = fromMainW - toMainW;
      const notesFrom = hasLeftDock ? (fromDock - toDock) : 0;
      const resizeThreadEl = view === "collie" && sc?.style ? sc : null;
      const resizeProseEl = threadWidthChanged && view === "collie" && $("#super-thread")?.style ? $("#super-thread") : null;
      const resizeNotesEl = (Math.abs(notesFrom) >= 0.5 && view === "collie" && $("#notes-pane")?.style) ? $("#notes-pane") : null;
      const compEl = view === "collie" && $("#super-composer")?.style ? $("#super-composer") : null;
      const headActsEl = view === "collie" ? $("#v-collie .d-head-acts") : null;
      const compFromW = fromC.effCompW;
      const compToW = toC.effCompW;
      const compNeedsScale = !!compEl && Math.abs(compFromW - compToW) >= 0.5 && compToW > 0;
      if (compNeedsScale) compEl.style.transformOrigin = "50% 50%";
      if (resizeNotesEl) resizeNotesEl.style.transition = "none";

      const dur = 300;
      let t0 = 0;
      const state = {
        kind, drawerEl, fromW, toW, curW: fromW,
        curChatX: chatFrom, curCompX: compFrom,
        targetW: toW, basePadLeft, baseCompPadLeft,
      };
      _drawerGlideState = state;
      const applyResizeFrame = (e) => {
        const inv = 1 - e;
        const cx = chatFrom * inv;
        const cpx = compFrom * inv;
        const curW = fromW + (toW - fromW) * e;
        const hx = headFrom * inv;
        state.curW = curW;
        state.curChatX = cx;
        state.curCompX = cpx;
        if (drawerEl?.style) {
          drawerEl.style.transform = "";
          drawerEl.style.clipPath = "";
          drawerEl.style.width = curW.toFixed(2) + "px";
        }
        if (headActsEl?.style) {
          headActsEl.style.transform = `translate3d(${hx.toFixed(2)}px, 0, 0)`;
        }
        if (resizeThreadEl && Math.abs(chatFrom) >= 0.25) {
          resizeThreadEl.style.transform = `translate3d(${cx.toFixed(2)}px, 0, 0)`;
        }
        if (resizeNotesEl) {
          resizeNotesEl.style.transform = `translate3d(${(notesFrom * inv).toFixed(2)}px, 0, 0)`;
        }
        if (threadWidthChanged && mineEls.length) {
          const mx = mineDeltaFrom * inv;
          const mtr = `translate3d(${mx.toFixed(2)}px, 0, 0)`;
          for (const m of mineEls) m.style.transform = mtr;
        }
        if (resizeProseEl) {
          const op = Math.min(1, 0.9 + 0.1 * Math.min(1, e * 1.45));
          resizeProseEl.style.opacity = op.toFixed(3);
        }
        if (compEl) {
          if (compNeedsScale) {
            const csx = (compFromW + (compToW - compFromW) * e) / compToW;
            compEl.style.transform = `translate3d(${cpx.toFixed(2)}px, 0, 0) scaleX(${csx.toFixed(4)})`;
          } else {
            compEl.style.transform = `translate3d(${cpx.toFixed(2)}px, 0, 0)`;
          }
        }
      };
      _drawerGlideCleanup = (snap) => {
        appEl.classList.remove(stageCls);
        appEl.style.removeProperty("--drawer-widen-delta");
        if (drawerEl?.style) {
          drawerEl.style.clipPath = "";
          drawerEl.style.transform = "";
          drawerEl.style.width = "";
        }
        if (headActsEl?.style) headActsEl.style.transform = "";
        if (resizeThreadEl) resizeThreadEl.style.transform = "";
        if (resizeNotesEl) {
          resizeNotesEl.style.transform = "";
          resizeNotesEl.style.transition = "";
        }
        for (const m of mineEls) m.style.transform = "";
        if (resizeProseEl) resizeProseEl.style.opacity = "";
        if (compEl) {
          compEl.style.transform = "";
          compEl.style.transformOrigin = "";
        }
        if (snap && drawerAtBottom && drawerScroller) {
          markProgrammaticScroll(80);
          drawerScroller.scrollTop = drawerScroller.scrollHeight;
        }
        _collieShiftCur = 0;
        if (snap && onDone) onDone();
        if (collieLayoutLock && (!lockSnap || collieLayoutLock.snap === lockSnap)) {
          cancelCollieLayoutLock();
        }
        flushDeferredToastOffset();
        const runDeferredTail = () => {
          if (_drawerGlideGen !== glideGen || _drawerGlideState) return;
          if (snap && onPostGlide) onPostGlide();
          flushPostGlideRichSync();
          if (view === "collie" && sc) {
            scheduleUnparkSuperRows(sc);
            captureViewScroll("collie", null, navCur);
            updateSuperJump();
          }
          syncCollieResizeBaseline();
          if (activeWorkerKey && curWdMode() === "screen") fitWdTerm();
        };
        if (typeof requestAnimationFrame === "function") {
          requestAnimationFrame(() => {
            if (_drawerGlideGen !== glideGen || _drawerGlideState) return;
            deferIdle(runDeferredTail);
          });
        } else {
          runDeferredTail();
        }
      };

      applyResizeFrame(0);
      if (threadWidthChanged && view === "collie" && sc && lockSnap) {
        if (!lockSnap.atBottom) ScrollController.releaseBottomStick({ cancelRAF: true });
        applyColliePos(sc, lockSnap);
      }
      let sync = true;
      const step = (now) => {
        if (sync) { finishDrawerGlide(true); return; }
        if (!t0) t0 = now - 12;
        const p = Math.min(1, Math.max(0, (now - t0) / dur));
        if (p >= 1) { finishDrawerGlide(true); return; }
        applyResizeFrame(easeOutDrawerResize(p));
        _drawerGlideRAF = requestAnimationFrame(step);
      };
      _drawerGlideRAF = requestAnimationFrame(step);
      sync = false;
      if (!_drawerGlideState) return false;
      _drawerGlideFallbackTimer = setTimeout(() => {
        if (_drawerGlideState === state) finishDrawerGlide(true);
      }, dur + 90);
      return true;
    }

    if (kind === "open") {
      appEl.style.setProperty("--drawer-stage-w", "0px");
      appEl.classList.add("is-drawer-opening");
    }
    const toSideW = resolvedPostSideW(passedSideW);
    const fromSideW = passedSideW >= 0 ? passedSideW : toSideW;
    const fromCanvas = Math.max(480, innerWidth - fromSideW);
    const canvas = Math.max(480, innerWidth - toSideW);
    const sc = view === "collie" ? viewScroller("collie") : null;
    const gutter = passedGutter >= 0 ? passedGutter : scrollerGutterW(sc);
    const colW = currentColW();
    const lockSnap = sc ? (passedSnap || collieLayoutLock?.snap || captureColliePos(sc)) : null;
    const superThreadEl = view === "collie" ? $("#super-thread") : null;
    const superWorkingEl = view === "collie" ? $("#super-working") : null;
    const threadEls = view === "collie"
      ? [superThreadEl, superWorkingEl].filter((e) => e?.style)
      : [];
    const compEl = view === "collie" && $("#super-composer")?.style ? $("#super-composer") : null;
    const headActsEl = view === "collie" ? $("#v-collie .d-head-acts") : null;
    const sideEl = $(".side");
    const canGlideSide = !!(sideEl && innerWidth > 1000 && !isOverlaySidebarViewport() && Math.abs(fromSideW - toSideW) > 1);
    const sideGlideDir = canGlideSide ? (toSideW < fromSideW ? "close" : "open") : "";
    const sideAnimW = sideGlideDir === "close" ? fromSideW : (sideGlideDir === "open" ? toSideW : 0);
    const sideDeltaW = sideGlideDir ? Math.max(0, sideAnimW - SIDE_RAIL_W) : 0;
    const sideFullEl = sideGlideDir ? sideEl.querySelector?.(".side-full") : null;
    const sideRailEl = sideGlideDir ? sideEl.querySelector?.(".side-rail") : null;
    const headTitleEl = (sideGlideDir && view === "collie") ? $("#v-collie .d-head .d-title") : null;
    const startThreadOff = (startOffset && typeof startOffset === "object") ? (startOffset.thread || 0) : (typeof startOffset === "number" ? startOffset : 0);
    const startCompOff = (startOffset && typeof startOffset === "object") ? (startOffset.comp ?? startThreadOff) : startThreadOff;
    const startCompCenter = (startOffset && typeof startOffset === "object" && typeof startOffset.compCenter === "number") ? startOffset.compCenter : null;
    const startFromMidGlide = !!(startOffset && typeof startOffset === "object" && startOffset.fromMidGlide);
    const hasExplicitStart = (startOffset && typeof startOffset === "object") || typeof startOffset === "number";
    let chatFrom = 0, chatTo = 0, compFrom = 0, compTo = 0, drawerFrom = 0, drawerTo = 0;
    let compFromW = 0, compToW = 0, compNeedsScale = false;
    let closeMineEls = [];
    let closeMineDelta = 0;
    let stageCls = "";
    let fadeDrawer = false;
    let moveDrawer = false;
    let basePadLeft = null;
    let baseCompPadLeft = null;
    let useColCap = false;
    let threadWidthChanged = false;
    const applyColCap = (capColW, capCompW) => {
      if (!colEl?.style || view !== "collie") return;
      useColCap = true;
      const capStr = (Math.round(capColW * 100) / 100) + "px";
      const compStr = (Math.round(capCompW * 100) / 100) + "px";
      colEl.style.setProperty("--drawer-col-cap", capStr);
      colEl.style.setProperty("--drawer-comp-w", compStr);
      if (superThreadEl?.style) superThreadEl.style.setProperty("--drawer-col-cap", capStr);
      if (superWorkingEl?.style) superWorkingEl.style.setProperty("--drawer-col-cap", capStr);
      if (compEl?.style) compEl.style.setProperty("--drawer-comp-w", compStr);
      colEl.classList.add("has-drawer-col-cap");
    };
    const clearColCap = () => {
      if (!useColCap || !colEl?.style) return;
      useColCap = false;
      colEl.classList.remove("has-drawer-col-cap");
      colEl.style.removeProperty("--drawer-col-cap");
      colEl.style.removeProperty("--drawer-comp-w");
      if (superThreadEl?.style) superThreadEl.style.removeProperty("--drawer-col-cap");
      if (superWorkingEl?.style) superWorkingEl.style.removeProperty("--drawer-col-cap");
      if (compEl?.style) compEl.style.removeProperty("--drawer-comp-w");
    };
    if (kind === "open") {
      stageCls = "is-drawer-opening";
      moveDrawer = true;
      const effToW = (toSideW !== fromSideW && _lastDrawerW > 0) ? _lastDrawerW : toW;
      appEl.style.setProperty("--drawer-stage-w", "0px");
      appEl.classList.add(stageCls);
      if (drawerEl?.style) drawerEl.style.width = Math.round(effToW) + "px";
      if (view === "collie" && typeof syncCollieTopThreadClearance === "function") syncCollieTopThreadClearance(effToW);
      const targetMainW = Math.max(320, canvas - effToW);
      const hasLeftDock = isLeftDockedNotesOpen(colEl);
      const dock = hasLeftDock ? leftNotesDockFootprint(targetMainW, colW) : 0;
      const tPadMin = hasLeftDock ? NOTES_GUTTER_MIN : 20;
      const cPadMin = hasLeftDock ? 16 : 12;
      const availCanvas = Math.max(240, canvas - dock);
      const fromT = threadMetrics(fromCanvas, colW, gutter);
      const startT = threadMetrics(canvas, colW, gutter);
      const targetT = threadMetrics(Math.max(240, targetMainW - dock), colW, gutter, tPadMin);
      const fromC = composerMetrics(fromCanvas, colW);
      const startC = composerMetrics(canvas, colW);
      const targetC = composerMetrics(Math.max(240, targetMainW - dock), colW, cPadMin);
      const colWidthShrank = targetT.effColW < fromT.effColW - 0.5;
      const needCap = colWidthShrank || targetC.effCompW < fromC.effCompW - 0.5;
      threadWidthChanged = colWidthShrank;
      const startVisThreadX = fromSideW + fromT.padLeft + startThreadOff;
      const startVisCompX = fromSideW + fromC.padLeft + startCompOff;
      if (needCap) {
        applyColCap(targetT.effColW, targetC.effCompW);
        const capTPadLeft = dock + threadMetrics(availCanvas, targetT.effColW, gutter, tPadMin).padLeft;
        const capCPadLeft = dock + Math.max(cPadMin, (availCanvas - targetC.effCompW) / 2);
        basePadLeft = capTPadLeft - startT.padLeft;
        baseCompPadLeft = capCPadLeft - startC.padLeft;
        chatFrom = startVisThreadX - (toSideW + capTPadLeft);
        chatTo = (dock + targetT.padLeft) - capTPadLeft;
        compFrom = startVisCompX - (toSideW + capCPadLeft);
        compTo = (dock + targetC.padLeft) - capCPadLeft;
      } else {
        basePadLeft = 0;
        baseCompPadLeft = 0;
        const baseTPadLeft = hasLeftDock ? (dock + threadMetrics(availCanvas, colW, gutter, tPadMin).padLeft) : startT.padLeft;
        const baseCPadLeft = hasLeftDock ? (dock + composerMetrics(availCanvas, colW, cPadMin).padLeft) : startC.padLeft;
        chatFrom = startVisThreadX - (toSideW + baseTPadLeft);
        chatTo = (dock + targetT.padLeft) - baseTPadLeft;
        compFrom = startVisCompX - (toSideW + baseCPadLeft);
        compTo = (dock + targetC.padLeft) - baseCPadLeft;
      }
      drawerFrom = effToW;
      drawerTo = 0;
    } else if (kind === "close") {
      fadeDrawer = true;
      moveDrawer = true;
      const startDock = (startOffset && typeof startOffset === "object" && typeof startOffset.dock === "number") ? startOffset.dock : 0;
      const startMainW = Math.max(320, fromCanvas - fromW);
      const startAvailW = Math.max(240, startMainW - startDock);
      const startT = threadMetrics(startAvailW, colW, gutter, startDock > 0 ? NOTES_GUTTER_MIN : 20);
      const targetT = threadMetrics(canvas, colW, gutter);
      const startC = composerMetrics(startAvailW, colW, startDock > 0 ? 16 : 12);
      const targetC = composerMetrics(canvas, colW);
      const sideDelta = fromSideW - toSideW;
      let effStartT, effStartC, effStartCompCenter;
      if (hasExplicitStart && sideDelta === 0) {
        effStartT = startThreadOff;
        effStartC = startCompOff;
        effStartCompCenter = startCompCenter;
      } else if (startFromMidGlide) {
        effStartT = startThreadOff + sideDelta;
        effStartC = startCompOff + sideDelta;
        effStartCompCenter = startCompCenter != null ? (startCompCenter + sideDelta) : null;
      } else {
        effStartT = (fromSideW + startDock + startT.padLeft) - (toSideW + targetT.padLeft);
        effStartC = (fromSideW + startDock + startC.padLeft) - (toSideW + targetC.padLeft);
        effStartCompCenter = (fromSideW + startDock + startAvailW / 2) - (toSideW + canvas / 2);
      }
      const widthGrew = startT.effColW < targetT.effColW - 0.5;
      threadWidthChanged = widthGrew;
      basePadLeft = 0;
      baseCompPadLeft = 0;
      chatFrom = effStartT;
      chatTo = targetShift;
      if (widthGrew && !startFromMidGlide) {
        closeMineDelta = startT.effColW - targetT.effColW;
        closeMineEls = Array.isArray(passedMineEls) ? passedMineEls : [];
      }
      if (!startFromMidGlide && compEl && Math.abs(startC.effCompW - targetC.effCompW) >= 0.5 && targetC.effCompW > 0) {
        compNeedsScale = true;
        compFromW = startC.effCompW;
        compToW = targetC.effCompW;
        compEl.style.transformOrigin = "50% 50%";
        compFrom = effStartCompCenter != null ? effStartCompCenter : ((startMainW - canvas) / 2);
        compTo = targetShift;
      } else {
        compFrom = effStartC;
        compTo = targetShift;
      }
      drawerFrom = 0;
      drawerTo = Math.max(0, fromW);
    } else {
      if (onDone) onDone();
      if (onPostGlide) onPostGlide();
      return false;
    }

    const dur = 240;
    let t0 = 0;
    const state = {
      kind, drawerEl, fromW, toW,
      curChatX: chatFrom, curCompX: compFrom, curDrawerX: drawerFrom,
      targetW: toW, basePadLeft, baseCompPadLeft,
    };
    _drawerGlideState = state;
    const applyFrame = (cx, cpx, dx, op, eVal = 0) => {
      state.curChatX = cx;
      state.curCompX = cpx;
      state.curDrawerX = dx;
      if (threadEls.length) {
        const ctr = `translate3d(${cx.toFixed(2)}px, 0, 0)`;
        for (const el of threadEls) el.style.transform = ctr;
      }
      if (closeMineEls.length && closeMineDelta) {
        const mx = closeMineDelta * (1 - eVal);
        const mtr = `translate3d(${mx.toFixed(2)}px, 0, 0)`;
        for (let i = 0; i < closeMineEls.length; i++) closeMineEls[i].style.transform = mtr;
      }
      if (compEl) {
        if (compNeedsScale) {
          const csx = (compFromW + (compToW - compFromW) * eVal) / compToW;
          compEl.style.transform = `translate3d(${cpx.toFixed(2)}px, 0, 0) scaleX(${csx.toFixed(4)})`;
        } else {
          compEl.style.transform = `translate3d(${cpx.toFixed(2)}px, 0, 0)`;
        }
      }
      if (headActsEl?.style) {
        if (stageCls === "is-drawer-opening") headActsEl.style.transform = `translate3d(${dx.toFixed(2)}px, 0, 0)`;
        else if (fadeDrawer) headActsEl.style.transform = `translate3d(${(dx - fromW).toFixed(2)}px, 0, 0)`;
      }
      if (drawerEl?.style && moveDrawer) {
        drawerEl.style.transform = `translate3d(${dx.toFixed(2)}px, 0, 0)`;
        if (fadeDrawer) drawerEl.style.opacity = op.toFixed(3);
      }
      if (sideGlideDir) {
        const sx = sideGlideDir === "close" ? (-sideDeltaW * eVal) : (-sideDeltaW * (1 - eVal));
        const counterX = (-sx).toFixed(2);
        sideEl.style.transform = `translate3d(${sx.toFixed(2)}px, 0, 0)`;
        if (sideFullEl?.style) {
          sideFullEl.style.transform = `translate3d(${counterX}px, 0, 0)`;
          const fullOp = sideGlideDir === "close" ? Math.max(0, 1 - eVal * 2.15) : Math.min(1, 0.2 + eVal * 1.55);
          sideFullEl.style.opacity = fullOp.toFixed(3);
        }
        if (sideRailEl?.style) {
          sideRailEl.style.transform = `translate3d(${counterX}px, 0, 0)`;
          const railOp = sideGlideDir === "close" ? Math.min(1, 0.38 + eVal * 1.35) : Math.max(0, 1 - eVal * 2.2);
          sideRailEl.style.opacity = railOp.toFixed(3);
        }
        if (headTitleEl?.style) {
          const hOff = sideGlideDir === "close" ? Math.max(0, sideDeltaW + sx) : sx;
          headTitleEl.style.transform = `translate3d(${hOff.toFixed(2)}px, 0, 0)`;
        }
      }
    };
    _drawerGlideCleanup = (snap) => {
      colEl?.classList?.remove("is-collie-gliding");
      clearColCap();
      if (sideGlideDir === "close") {
        sideEl.classList.remove("is-side-closing");
        sideEl.style.transform = "";
        sideEl.style.removeProperty("--side-anim-w");
      } else if (sideGlideDir === "open") {
        appEl.classList.remove("is-side-opening");
        sideEl.style.transform = "";
        sideEl.style.removeProperty("--side-anim-w");
      }
      if (sideFullEl?.style) { sideFullEl.style.transform = ""; sideFullEl.style.opacity = ""; }
      if (sideRailEl?.style) { sideRailEl.style.transform = ""; sideRailEl.style.opacity = ""; }
      if (headTitleEl?.style) headTitleEl.style.transform = "";
      if (stageCls) {
        appEl.classList.remove(stageCls);
        appEl.style.removeProperty("--drawer-stage-w");
        if (typeof syncCollieTopThreadClearance === "function") syncCollieTopThreadClearance(0);
      }
      if (headActsEl?.style) headActsEl.style.transform = "";
      if (drawerEl?.style) {
        drawerEl.style.transform = "";
        if (stageCls) drawerEl.style.width = "";
        if (fadeDrawer) drawerEl.style.opacity = "";
      }
      for (const el of threadEls) el.style.transform = "";
      for (let i = 0; i < closeMineEls.length; i++) closeMineEls[i].style.transform = "";
      if (compEl) {
        compEl.style.transform = "";
        if (compNeedsScale) compEl.style.transformOrigin = "";
      }
      _collieShiftCur = kind === "close" ? targetShift : 0;
      if (snap && onDone) onDone();
      if (snap && threadWidthChanged && view === "collie" && sc && lockSnap) {
        markProgrammaticScroll(120);
        applyColliePos(sc, lockSnap);
      }
      if (collieLayoutLock && (!lockSnap || collieLayoutLock.snap === lockSnap)) {
        cancelCollieLayoutLock();
      }
      flushDeferredToastOffset();
      const runDeferredTail = () => {
        if (_drawerGlideGen !== glideGen || _drawerGlideState) return;
        if (snap && onPostGlide) onPostGlide();
        flushPostGlideRichSync();
        if (view === "collie" && sc) {
          scheduleUnparkSuperRows(sc);
          captureViewScroll("collie", null, navCur);
          updateSuperJump();
        }
        syncCollieResizeBaseline();
        if (activeWorkerKey && curWdMode() === "screen") fitWdTerm();
      };
      if (typeof requestAnimationFrame === "function") {
        requestAnimationFrame(() => {
          if (_drawerGlideGen !== glideGen || _drawerGlideState) return;
          deferIdle(runDeferredTail);
        });
      } else {
        runDeferredTail();
      }
    };

    if (sideGlideDir === "close") {
      sideEl.style.setProperty("--side-anim-w", sideAnimW + "px");
      sideEl.classList.add("is-side-closing");
    } else if (sideGlideDir === "open") {
      sideEl.style.setProperty("--side-anim-w", sideAnimW + "px");
      appEl.classList.add("is-side-opening");
    }
    if (threadEls.length) colEl?.classList?.add("is-collie-gliding");
    applyFrame(chatFrom, compFrom, drawerFrom, 1, 0);
    if (threadWidthChanged && view === "collie" && sc && lockSnap) {
      applyColliePos(sc, lockSnap);
    }
    const isCloseGlide = kind === "close";
    let sync = true;
    const step = (now) => {
      if (sync) {
        finishDrawerGlide(true);
        return;
      }
      if (!t0) t0 = now - (isCloseGlide ? 8 : 16.67);
      const p = Math.min(1, Math.max(0, (now - t0) / dur));
      const e = isCloseGlide ? easeOutSheetClose(p) : easeOutSilk(p);
      const cx = chatFrom + (chatTo - chatFrom) * e;
      const cpx = compFrom + (compTo - compFrom) * e;
      const dx = drawerFrom + (drawerTo - drawerFrom) * e;
      const op = fadeDrawer ? Math.max(0, 1 - Math.pow(p, 1.15)) : 1;
      if (p >= 1) {
        finishDrawerGlide(true);
        return;
      }
      applyFrame(cx, cpx, dx, op, e);
      _drawerGlideRAF = requestAnimationFrame(step);
    };
    _drawerGlideRAF = requestAnimationFrame(step);
    sync = false;
    if (!_drawerGlideState) return false;
    _drawerGlideFallbackTimer = setTimeout(() => {
      if (_drawerGlideState === state) finishDrawerGlide(true);
    }, dur + 90);
    return true;
  }

  function clearSheetWillChange(el) {
    if (!el) return;
    clearTimeout(el._wcTimer);
    el._wcTimer = 0;
    if (el._wcOnEnd) {
      el.removeEventListener("transitionend", el._wcOnEnd);
      el.removeEventListener("transitioncancel", el._wcOnEnd);
      el._wcOnEnd = null;
    }
    if (el.style) el.style.willChange = "";
  }
  function promoteSheetWillChange(el, prop = "transform", settleMs = 0) {
    if (!el?.style) return;
    clearTimeout(el._wcTimer);
    el._wcTimer = 0;
    if (el._wcOnEnd) {
      el.removeEventListener("transitionend", el._wcOnEnd);
      el.removeEventListener("transitioncancel", el._wcOnEnd);
      el._wcOnEnd = null;
    }
    const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (reduced) {
      el.style.willChange = "";
      return;
    }
    el.style.willChange = prop;
    if (settleMs > 0) {
      const done = (ev) => {
        if (ev && ev.target !== el) return;
        if (ev && ev.propertyName && ev.propertyName !== prop) return;
        clearSheetWillChange(el);
      };
      el._wcOnEnd = done;
      el.addEventListener("transitionend", done);
      el.addEventListener("transitioncancel", done);
      el._wcTimer = setTimeout(done, settleMs);
    }
  }

  const DRAWER_HISTORY_MAX_W = 1000;
  const isDrawerHistorySyncEnabled = () => innerWidth <= DRAWER_HISTORY_MAX_W;
  const DRAWER_RETURN_LABELS = {
    notes: "小本本",
    thread: "话题",
    worker: "任务",
  };
  const DRAWER_KIND_RANK = { notes: 0, thread: 1, worker: 2 };
  let drawerReturnStack = [];
  let drawerHistoryGen = 0;
  let drawerHistorySyncActive = isDrawerHistorySyncEnabled();
  let _pendingDrawerUnwind = 0;
  let _pendingDrawerUnwindTimer = 0;
  let _notesReturnAnimTimer = 0;

  function isGenericThreadTitle(raw) {
    const s = cleanTopicText(raw);
    return !s || s === "话题线" || s === "Thread" || s === tx("drawer.threadTitle", "话题线");
  }
  function resolveReturnThreadTitle(entry) {
    if (!entry || entry.kind !== "thread") return "";
    const explicit = cleanTopicText(entry.title);
    if (explicit && !isGenericThreadTitle(explicit)) return explicit;
    const eid = String(entry.entryId || "").trim();
    const aid = String(entry.anchorId || eid).trim();
    if (!eid && !aid) return "";
    const entries = allKnownEntries();
    const info = entries.length ? computeReplyThreads(entries) : null;
    const th = info ? resolveThread(info, eid, aid) : null;
    if (th) {
      const liveTitle = cleanTopicText(th.title) || cleanTopicText(th.topic);
      if (liveTitle && !isGenericThreadTitle(liveTitle)) return liveTitle;
    }
    const srvHit = Array.isArray(sup?.topics)
      ? sup.topics.find((x) => x && (x.root_id === eid || x.latest_id === eid || (aid && (x.root_id === aid || x.latest_id === aid))))
      : null;
    const srvTitle = cleanTopicText(srvHit?.topic) || cleanTopicText(srvHit?.title);
    if (srvTitle && !isGenericThreadTitle(srvTitle)) return srvTitle;
    return "";
  }
  function drawerReturnMeta(entry) {
    const kind = DRAWER_KIND_RANK[entry?.kind] !== undefined ? entry.kind : "notes";
    const label = kind === "thread"
      ? (resolveReturnThreadTitle(entry) || tx("drawer.returnThread", DRAWER_RETURN_LABELS.thread))
      : kind === "worker"
        ? tx("drawer.returnWorker", DRAWER_RETURN_LABELS.worker)
        : tx("drawer.returnNotes", DRAWER_RETURN_LABELS.notes);
    const ariaLabel = tx("drawer.returnTo", "返回{label}", { label });
    return { kind, label, ariaLabel, title: ariaLabel };
  }
  function peekDrawerReturn() {
    return drawerReturnStack.length ? drawerReturnStack[drawerReturnStack.length - 1] : null;
  }
  function captureNotesReturnTo() {
    if (!notesOpen || isWideNotesViewport()) return null;
    return {
      kind: "notes",
      tab: normalizeNotesTab(sidePaneActiveMode),
      scrollTop: npBodyEl ? Math.max(0, Math.round(npBodyEl.scrollTop || 0)) : 0,
    };
  }
  function captureThreadReturnTo() {
    if (!activeThreadRoot) return null;
    const anchorId = activeThreadAnchor || activeThreadRoot;
    const page = captureThreadPage();
    let title = resolveReturnThreadTitle({ kind: "thread", entryId: activeThreadRoot, anchorId });
    if (!title) {
      const domTitle = cleanTopicText($("#td-title")?.textContent);
      if (domTitle && !isGenericThreadTitle(domTitle)) title = domTitle;
    }
    return {
      kind: "thread",
      entryId: activeThreadRoot,
      anchorId,
      ...(page ? { page } : {}),
      scrollTop: tdBodyEl ? Math.max(0, Math.round(tdBodyEl.scrollTop || 0)) : 0,
      ...(title ? { title } : {}),
    };
  }
  function captureWorkerReturnTo() {
    if (!activeWorkerKey) return null;
    return {
      kind: "worker",
      key: activeWorkerKey,
      worker: wdWorkerName || "",
      paneId: wdPaneId || "",
      histId: wdHistId || "",
      ...(wdArchiveOnly ? { archiveOnly: true } : {}),
      fromThreadRoot: wdFromThread || "",
      title: wdTaskTitle || "",
      note: wdTaskNote || "",
      scrollTop: wdThreadEl ? Math.max(0, Math.round(wdThreadEl.scrollTop || 0)) : 0,
    };
  }
  function totalDrawerReturnDepth() {
    return drawerReturnStack.length + (isDrawerHistorySyncEnabled() ? fileNavStack.length : 0);
  }
  function popFileNavStack(opts = {}) {
    if (!fileNavStack.length) return false;
    const fromHistory = !!opts.fromHistory;
    const targetFileDepth = typeof opts.targetDepth === "number"
      ? Math.max(0, Math.min(opts.targetDepth - drawerReturnStack.length, fileNavStack.length - 1))
      : fileNavStack.length - 1;
    let entry = null;
    while (fileNavStack.length > targetFileDepth) {
      entry = fileNavStack.pop();
    }
    if (!entry) return false;
    if (!fromHistory && isDrawerHistorySyncEnabled()) {
      unwindDrawerHistoryTo(totalDrawerReturnDepth());
    }
    openFile(entry.reqPath || entry.path, {
      restoringFileNav: true,
      preserveReturnStack: true,
      machine: entry.machine || "",
      restoreScrollTop: Math.max(0, Number(entry.scrollTop) || 0),
      restoreScrollLeft: Math.max(0, Number(entry.scrollLeft) || 0),
      restoreCsvMode: entry.csvMode || "",
      restoreCsvPage: Math.max(0, Number(entry.csvPage) || 0),
    });
    return true;
  }
  function syncDrawerBackButtons() {
    const top = peekDrawerReturn();
    const meta = top ? drawerReturnMeta(top) : null;
    const activeKind = activeThreadRoot ? "thread"
      : activeWorkerKey ? "worker"
      : ($("#app")?.classList?.contains("has-file") ? "file" : "");
    for (const [kind, btnId, lblId] of [
      ["file", "#fv-return", "#fv-return-label"],
      ["thread", "#td-return", "#td-return-label"],
      ["worker", "#wd-return", "#wd-return-label"],
    ]) {
      const btn = $(btnId);
      if (!btn) continue;
      if (kind === "file" && activeKind === "file" && fileNavStack.length > 0) {
        const prev = fileNavStack[fileNavStack.length - 1];
        const prevName = prev?.name || cleanAttachName(prev?.path || prev?.reqPath || "");
        const aria = prevName ? tx("file.navBackTo", "返回 {name}", { name: prevName }) : tx("file.navBack", "返回上一个文件");
        if (btn.hidden) btn.hidden = false;
        btn.classList?.add("is-file-nav");
        btn.parentElement?.classList?.add("has-back");
        btn.dataset.returnKind = "file";
        btn.setAttribute("aria-label", aria);
        btn.title = aria;
        const lbl = $(lblId);
        if (lbl) lbl.textContent = prevName || tx("common.back", "返回");
        continue;
      }
      if (kind === "file") btn.classList?.remove("is-file-nav");
      const redundantNotesBack = meta?.kind === "notes" && notesOpen && isWideNotesViewport();
      const show = !!(meta && !redundantNotesBack && activeKind === kind && meta.kind !== kind);
      if (btn.hidden !== !show) btn.hidden = !show;
      btn.parentElement?.classList?.toggle("has-back", show);
      if (show) {
        btn.dataset.returnKind = meta.kind;
        btn.setAttribute("aria-label", meta.ariaLabel);
        btn.title = meta.title;
        const lbl = $(lblId);
        if (lbl) lbl.textContent = meta.label;
      } else {
        delete btn.dataset.returnKind;
      }
    }
  }
  function currentDrawerHistoryDepth() {
    if (!drawerHistoryGen) return 0;
    const st = history.state;
    if (st && st.collieDrawerGen === drawerHistoryGen) {
      return Math.max(0, Number(st.collieDrawerDepth) || 0);
    }
    return 0;
  }
  function pushDrawerHistoryDepth(depth) {
    if (depth <= 0 || typeof history?.pushState !== "function") return;
    if (!isDrawerHistorySyncEnabled()) return;
    if (!drawerHistoryGen || depth === 1) drawerHistoryGen++;
    try {
      const base = history.state && typeof history.state === "object" ? history.state : {};
      const nextState = { ...base, collieIdx: navCur, collieDrawerGen: drawerHistoryGen, collieDrawerDepth: depth };
      if (base.collieDrawerGen === drawerHistoryGen && Number(base.collieDrawerDepth) === depth) {
        history.replaceState(nextState, "", location.href);
      } else {
        history.pushState(nextState, "", location.href);
      }
    } catch {}
  }
  function unwindDrawerHistoryTo(targetDepth) {
    const curDepth = currentDrawerHistoryDepth();
    const delta = curDepth - Math.max(0, targetDepth);
    if (delta <= 0) return;
    _pendingDrawerUnwind++;
    clearTimeout(_pendingDrawerUnwindTimer);
    _pendingDrawerUnwindTimer = setTimeout(() => { _pendingDrawerUnwind = 0; _pendingDrawerUnwindTimer = 0; }, 160);
    try {
      if (delta === 1 && typeof history.back === "function") history.back();
      else if (typeof history.go === "function") history.go(-delta);
      else if (typeof history.back === "function") history.back();
    } catch {
      _pendingDrawerUnwind = Math.max(0, _pendingDrawerUnwind - 1);
    }
  }
  function clearDrawerReturnStack(opts = {}) {
    const hadStack = drawerReturnStack.length > 0;
    drawerReturnStack = [];
    if (opts.syncHistory) {
      unwindDrawerHistoryTo(0);
    } else if (hadStack || currentDrawerHistoryDepth() > 0) {
      drawerHistoryGen++;
    }
    syncDrawerBackButtons();
  }
  function trimDrawerReturnToKind(keepKind) {
    const prevLen = drawerReturnStack.length;
    drawerReturnStack = drawerReturnStack.filter((e) => e.kind === keepKind);
    if (drawerReturnStack.length < prevLen && isDrawerHistorySyncEnabled()) {
      unwindDrawerHistoryTo(drawerReturnStack.length);
    }
    syncDrawerBackButtons();
  }
  function pushDrawerReturn(entry) {
    if (!entry) return false;
    const rank = DRAWER_KIND_RANK[entry.kind];
    if (rank === undefined) return false;
    drawerReturnStack = drawerReturnStack
      .filter((e) => (DRAWER_KIND_RANK[e.kind] ?? -1) < rank)
      .concat([entry]);
    pushDrawerHistoryDepth(drawerReturnStack.length);
    return true;
  }
  function applyDrawerReturnOnOpen(opts = {}) {
    if (opts.restoring) return;
    if (opts.returnTo) {
      pushDrawerReturn(opts.returnTo);
    } else if (!opts.preserveReturnStack) {
      if (drawerReturnStack.length) clearDrawerReturnStack({ syncHistory: false });
    }
  }
  function holdScrimImmediate(scrimEl) {
    if (!scrimEl) return;
    scrimEl.classList.add("is-scrim-hold");
    const release = () => scrimEl.classList.remove("is-scrim-hold");
    if (typeof requestAnimationFrame === "function") {
      requestAnimationFrame(() => requestAnimationFrame(release));
    } else {
      release();
    }
  }
  function clearMobileSheetSwap(drawerEl) {
    if (!drawerEl) return;
    clearTimeout(drawerEl._sdSwapTimer);
    drawerEl._sdSwapTimer = 0;
    drawerEl.classList.remove("is-drill-in", "is-return-in");
  }
  function playMobileSheetSwap(drawerEl, dir) {
    if (!drawerEl || isDesktopDrawerViewport()) return;
    const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (reduced) return;
    const cls = dir === "return" ? "is-return-in" : "is-drill-in";
    clearMobileSheetSwap(drawerEl);
    drawerEl.classList.add(cls);
    drawerEl._sdSwapTimer = setTimeout(() => {
      drawerEl._sdSwapTimer = 0;
      drawerEl.classList.remove(cls);
    }, 220);
  }
  function restoreDrawerReturnEntry(entry) {
    if (!entry) return false;
    if (entry.kind === "notes") {
      const targetTab = normalizeNotesTab(entry.tab);
      sidePaneActiveMode = targetTab;
      DrawerShell.setNotesOverlay(targetTab);
      if (targetTab === "threads") {
        const entries = allKnownEntries();
        renderCollieThreadsMenu(computeReplyThreads(entries), entries);
      }
      holdScrimImmediate(notesScrim);
      clearMobileSheetSwap(notesPane);
      const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
      if (!reduced && notesPane) {
        notesPane.classList.add("is-return-in");
        clearTimeout(_notesReturnAnimTimer);
        _notesReturnAnimTimer = setTimeout(() => {
          _notesReturnAnimTimer = 0;
          notesPane.classList.remove("is-return-in");
        }, 220);
      }
      syncNotebookVisibility({ immediate: reduced });
      const targetScrollTop = Math.max(0, Number(entry.scrollTop) || 0);
      const restoreScroll = () => {
        if (npBodyEl && notesOpen) npBodyEl.scrollTop = targetScrollTop;
      };
      if (typeof requestAnimationFrame === "function") requestAnimationFrame(restoreScroll);
      else restoreScroll();
      syncDrawerBackButtons();
      return true;
    }
    if (entry.kind === "thread" && entry.entryId) {
      openThreadDrawer(entry.entryId, "", entry.anchorId || entry.entryId, {
        restoring: true,
        restorePage: entry.page,
        restoreScrollTop: Math.max(0, Number(entry.scrollTop) || 0),
      });
      return !!activeThreadRoot;
    }
    if (entry.kind === "worker") {
      openWorkerDrawer({
        worker: entry.worker || "",
        paneId: entry.paneId || "",
        histId: entry.histId || "",
        archiveOnly: !!entry.archiveOnly,
        fromThreadRoot: entry.fromThreadRoot || "",
        title: entry.title || "",
        note: entry.note || "",
        restoring: true,
        restoreScrollTop: Math.max(0, Number(entry.scrollTop) || 0),
      });
      return !!activeWorkerKey;
    }
    return false;
  }
  function popDrawerReturnStack(opts = {}) {
    if (!drawerReturnStack.length) return false;
    const fromHistory = !!opts.fromHistory;
    const targetDepth = typeof opts.targetDepth === "number"
      ? Math.max(0, Math.min(opts.targetDepth, drawerReturnStack.length - 1))
      : drawerReturnStack.length - 1;
    let entry = null;
    while (drawerReturnStack.length > targetDepth) {
      entry = drawerReturnStack.pop();
    }
    const appEl = $("#app");
    if (entry?.kind === "notes" && isWideNotesViewport() && !opts.immediate) {
      const targetTab = normalizeNotesTab(entry.tab);
      sidePaneActiveMode = targetTab;
      if (sidePanePref !== targetTab) sidePanePref = targetTab;
      if (targetTab === "threads") {
        const entries = allKnownEntries();
        renderCollieThreadsMenu(computeReplyThreads(entries), entries);
      }
      const hadFile = !!appEl?.classList?.contains("has-file");
      const hadThread = !!activeThreadRoot;
      const hadWorker = !!activeWorkerKey;
      if (!fromHistory && isDrawerHistorySyncEnabled()) unwindDrawerHistoryTo(drawerReturnStack.length);
      if (hadWorker) closeWorkerDrawer({ skipReturnPop: true });
      else if (hadThread) closeThreadDrawer({ skipReturnPop: true });
      else if (hadFile) closeFilePane({ skipReturnPop: true });
      else syncNotebookVisibility({ immediate: false });
      const targetScrollTop = Math.max(0, Number(entry.scrollTop) || 0);
      const restoreScroll = () => {
        if (npBodyEl && notesOpen) npBodyEl.scrollTop = targetScrollTop;
      };
      restoreScroll();
      if (typeof requestAnimationFrame === "function") requestAnimationFrame(restoreScroll);
      syncDrawerBackButtons();
      return true;
    }
    DrawerShell.closeRightDrawersForSwitch();
    if (!fromHistory && isDrawerHistorySyncEnabled()) unwindDrawerHistoryTo(drawerReturnStack.length);
    while (entry) {
      if (restoreDrawerReturnEntry(entry)) return true;
      entry = drawerReturnStack.pop() || null;
      if (!fromHistory && entry && isDrawerHistorySyncEnabled()) unwindDrawerHistoryTo(drawerReturnStack.length);
    }
    syncAppDrawerClasses();
    syncNotebookVisibility({ immediate: true });
    syncDrawerBackButtons();
    return false;
  }
  function handleDrawerPopState() {
    if (_pendingDrawerUnwind > 0) {
      _pendingDrawerUnwind--;
      if (_pendingDrawerUnwind === 0) {
        clearTimeout(_pendingDrawerUnwindTimer);
        _pendingDrawerUnwindTimer = 0;
      }
      return view === "collie" && location.hash === "#/collie";
    }
    const totalDepth = totalDrawerReturnDepth();
    // Wide viewports never created synthetic drawer history entries, so let
    // the popstate fall through to the normal hash router (desktop Back).
    if (!isDrawerHistorySyncEnabled() || totalDepth <= 0) return false;
    if (view === "collie" && location.hash !== "#/collie") {
      fileNavStack = [];
      clearDrawerReturnStack({ syncHistory: false });
      return false;
    }
    const targetDepth = currentDrawerHistoryDepth();
    if (targetDepth < totalDepth) {
      if (fileNavStack.length > 0 && targetDepth >= drawerReturnStack.length) {
        popFileNavStack({ fromHistory: true, targetDepth });
        return true;
      }
      fileNavStack = [];
      if (drawerReturnStack.length > 0) {
        popDrawerReturnStack({ fromHistory: true, targetDepth });
      } else {
        syncDrawerBackButtons();
      }
      return true;
    }
    return false;
  }
  for (const id of ["#fv-return", "#td-return", "#wd-return"]) {
    $(id)?.addEventListener("click", (e) => {
      e.preventDefault();
      e.stopPropagation();
      if (id === "#fv-return" && popFileNavStack()) return;
      popDrawerReturnStack();
    });
  }

  function computeSheetDismissPhysics(releaseVel, currentOffset, totalDist) {
    const MIN_MS = 90;
    const MAX_MS = 210;
    const BASE_MS = 200;
    const total = Math.max(120, Number(totalDist) || 600);
    const offset = Math.max(0, Math.min(total, Number(currentOffset) || 0));
    const remainingPx = Math.max(0, total - offset);
    const velocity = Math.max(0, Number(releaseVel) || 0);
    // Uniform-acceleration exit kinematics: s(t) = v*t + 0.5*a*t^2 with a = 2*total / BASE_MS^2.
    // Preserves ~200ms from rest over full travel, shortens naturally with remainingPx^0.5 when
    // dragged past halfway, and shortens further for fast flicks, clamped safely to [90, 210]ms.
    const accel = (2 * total) / (BASE_MS * BASE_MS);
    const rawMs = remainingPx <= 1
      ? MIN_MS
      : (-velocity + Math.sqrt(velocity * velocity + 2 * accel * remainingPx)) / accel;
    const durationMs = Math.round(Math.max(MIN_MS, Math.min(MAX_MS, rawMs)));
    // Match CSS cubic-bezier initial slope y'(0) = alpha = v * T / remainingPx via degree-elevated
    // quadratic Bezier y(t) = alpha*t + (1 - alpha)*t^2 (strictly monotonic with 0 overshoot on [0, 2]).
    const alpha = remainingPx > 1
      ? Math.max(0, Math.min(2, (velocity * durationMs) / remainingPx))
      : (velocity > 0.2 ? 1 : 0);
    const y1 = Math.max(0, Math.min(0.667, alpha / 3));
    const y2 = Math.max(0.333, Math.min(1, (1 + alpha) / 3));
    const fmt = (n) => String(Number(n.toFixed(3)));
    const timingFn = `cubic-bezier(.33, ${fmt(y1)}, .67, ${fmt(y2)})`;
    return { durationMs, remainingPx, velocity, alpha, timingFn };
  }
  function applySheetDismissMotion(el, scrimEl, motion) {
    if (!motion || typeof motion.durationMs !== "number") return;
    const durStr = `${motion.durationMs}ms`;
    const ease = motion.timingFn || "cubic-bezier(.36, 0, .66, 1)";
    for (const node of [el, scrimEl]) {
      if (!node?.style) continue;
      // .notepane.is-hidden transitions (transform, visibility 0ms linear dur); keep visibility at 0ms.
      const isNotePane = !!node.classList?.contains("notepane");
      node.style.transitionDuration = isNotePane ? `${durStr}, 0ms` : durStr;
      node.style.transitionTimingFunction = isNotePane ? `${ease}, linear` : ease;
      node.style.setProperty?.("--sheet-dismiss-dur", durStr);
      node.style.setProperty?.("--sheet-dismiss-ease", ease);
    }
  }
  function clearSheetDismissMotion(el, scrimEl = null) {
    for (const node of [el, scrimEl]) {
      if (!node?.style) continue;
      node.style.transitionDuration = "";
      node.style.transitionTimingFunction = "";
      node.style.removeProperty?.("--sheet-dismiss-dur");
      node.style.removeProperty?.("--sheet-dismiss-ease");
    }
  }
  function clearOverlaySheetClose(drawerEl, scrimEl = null) {
    if (drawerEl) {
      if (drawerEl._sdHideTimer) {
        clearTimeout(drawerEl._sdHideTimer);
        drawerEl._sdHideTimer = 0;
      }
      if (drawerEl._sdCloseOnEnd) {
        drawerEl.removeEventListener?.("transitionend", drawerEl._sdCloseOnEnd);
        drawerEl.removeEventListener?.("transitioncancel", drawerEl._sdCloseOnEnd);
        drawerEl.removeEventListener?.("animationend", drawerEl._sdCloseOnEnd);
        drawerEl.removeEventListener?.("animationcancel", drawerEl._sdCloseOnEnd);
        drawerEl._sdCloseOnEnd = null;
      }
      const wasClosing = !!drawerEl.classList?.contains("is-sheet-closing") || !!drawerEl.classList?.contains("is-drag-dismissing");
      drawerEl.classList?.remove("is-sheet-closing", "is-drag-dismissing");
      clearSheetDismissMotion(drawerEl);
      if (wasClosing && !isAnyMobileSheetAnimating()) {
        flushDeferredSheetUpdates();
        if (!isLayoutGliding()) flushPostGlideRichSync();
      }
    }
    if (scrimEl) {
      scrimEl.classList?.remove("is-scrim-closing", "is-drag-dismissing");
      clearSheetDismissMotion(scrimEl);
    }
  }
  function playOverlaySheetClose(drawerEl, scrimEl, onHide, motion = null) {
    if (!drawerEl) {
      if (onHide) onHide();
      return 0;
    }
    if (drawerEl._sdHideTimer) {
      clearTimeout(drawerEl._sdHideTimer);
      drawerEl._sdHideTimer = 0;
    }
    if (drawerEl._sdCloseOnEnd) {
      drawerEl.removeEventListener?.("transitionend", drawerEl._sdCloseOnEnd);
      drawerEl.removeEventListener?.("transitioncancel", drawerEl._sdCloseOnEnd);
      drawerEl._sdCloseOnEnd = null;
    }
    clearSheetDismissMotion(drawerEl, scrimEl);
    drawerEl.classList?.add("is-sheet-closing");
    if (scrimEl) scrimEl.classList?.add("is-scrim-closing");
    const hasMotion = !!(motion && typeof motion.durationMs === "number");
    if (hasMotion) {
      drawerEl.classList?.add("is-drag-dismissing");
      if (scrimEl) scrimEl.classList?.add("is-drag-dismissing");
      applySheetDismissMotion(drawerEl, scrimEl, motion);
    } else {
      drawerEl.classList?.remove("is-drag-dismissing");
      if (scrimEl) scrimEl.classList?.remove("is-drag-dismissing");
    }
    let settled = false;
    const done = (ev) => {
      if (settled) return;
      if (ev && ev.target !== drawerEl) return;
      if (ev && ev.propertyName && ev.propertyName !== "transform") return;
      settled = true;
      clearOverlaySheetClose(drawerEl, scrimEl);
      if (onHide) onHide();
    };
    drawerEl._sdCloseOnEnd = done;
    drawerEl.addEventListener?.("transitionend", done);
    const fallbackMs = hasMotion ? motion.durationMs + 70 : (innerWidth <= 760 ? 270 : 265);
    drawerEl._sdHideTimer = setTimeout(done, fallbackMs);
    return drawerEl._sdHideTimer;
  }
  function clearMobileSheetOpen(el, opts = null) {
    if (!el) return;
    if (el._sdPrepRAF1 && typeof cancelAnimationFrame === "function") cancelAnimationFrame(el._sdPrepRAF1);
    if (el._sdPrepRAF2 && typeof cancelAnimationFrame === "function") cancelAnimationFrame(el._sdPrepRAF2);
    el._sdPrepRAF1 = 0;
    el._sdPrepRAF2 = 0;
    el._onPrepFrame = null;
    clearTimeout(el._sdOpenTimer);
    el._sdOpenTimer = 0;
    el._slideSettleAt = 0;
    if (el._sdOpenOnRun) {
      el.removeEventListener?.("transitionrun", el._sdOpenOnRun);
      el._sdOpenOnRun = null;
    }
    if (el._sdOpenOnEnd) {
      el.removeEventListener?.("transitionend", el._sdOpenOnEnd);
      el.removeEventListener?.("transitioncancel", el._sdOpenOnEnd);
      el.removeEventListener?.("animationend", el._sdOpenOnEnd);
      el.removeEventListener?.("animationcancel", el._sdOpenOnEnd);
      el._sdOpenOnEnd = null;
    }
    const wasOpening = !!el.classList?.contains("is-sheet-opening") || !!el.classList?.contains("is-sheet-prep");
    el.classList?.remove("is-sheet-prep", "is-sheet-opening", "is-scrim-prep", "is-scrim-opening");
    if (wasOpening && !isAnyMobileSheetAnimating()) {
      const flush = () => {
        if (!isAnyMobileSheetAnimating()) {
          flushDeferredSheetUpdates();
          if (!isLayoutGliding()) flushPostGlideRichSync();
        }
      };
      if (opts?.deferFlush) setTimeout(flush, 24);
      else flush();
    }
  }
  function playMobileSheetOpen(drawerEl, scrimEl, opts = null) {
    if (!drawerEl) return;
    const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    const resume = !!opts?.resume;
    clearMobileSheetOpen(drawerEl);
    clearOverlaySheetClose(drawerEl, scrimEl);
    if (scrimEl) clearMobileSheetOpen(scrimEl);
    if (reduced) {
      clearSheetWillChange(drawerEl);
      if (scrimEl) clearSheetWillChange(scrimEl);
      const cb = drawerEl._onSlideSettled;
      drawerEl._onSlideSettled = null;
      if (cb) cb();
      if (drawerEl === wdDrawer) flushWdPendingLive();
      return;
    }
    const mobile = innerWidth <= 760;
    const durMs = mobile ? 340 : 270;
    const scrimDurMs = mobile ? 320 : 250;
    drawerEl._slideSettleAt = performance.now() + durMs + (resume ? 30 : 60);
    promoteSheetWillChange(drawerEl, "transform", 0);
    if (resume) {
      drawerEl.classList?.add("is-sheet-opening");
    } else {
      drawerEl.classList?.add("is-sheet-opening", "is-sheet-prep");
    }
    if (scrimEl) {
      promoteSheetWillChange(scrimEl, "opacity", 0);
      if (resume) scrimEl.classList?.add("is-scrim-opening");
      else scrimEl.classList?.add("is-scrim-opening", "is-scrim-prep");
    }
    let drawerOpenStarted = !resume;
    const onDrawerRun = (ev) => {
      if (ev && ev.target !== drawerEl) return;
      if (ev && ev.propertyName && ev.propertyName !== "transform") return;
      drawerOpenStarted = true;
    };
    const doneDrawer = (ev) => {
      if (ev && ev.target !== drawerEl) return;
      if (ev && drawerEl.classList?.contains("is-sheet-prep")) return;
      if (ev && ev.type === "transitioncancel" && !drawerOpenStarted) return;
      if (ev && ev.propertyName && ev.propertyName !== "transform") return;
      const cb = drawerEl._onSlideSettled;
      drawerEl._onSlideSettled = null;
      clearMobileSheetOpen(drawerEl, { deferFlush: !!cb });
      clearSheetWillChange(drawerEl);
      if (cb) cb();
      if (drawerEl === wdDrawer) flushWdPendingLive();
    };
    drawerEl._sdOpenOnRun = onDrawerRun;
    drawerEl._sdOpenOnEnd = doneDrawer;
    drawerEl.addEventListener?.("transitionrun", onDrawerRun);
    drawerEl.addEventListener?.("transitionend", doneDrawer);
    drawerEl.addEventListener?.("transitioncancel", doneDrawer);
    drawerEl.addEventListener?.("animationend", doneDrawer);
    drawerEl.addEventListener?.("animationcancel", doneDrawer);
    drawerEl._sdOpenTimer = setTimeout(doneDrawer, durMs + 120);
    if (scrimEl) {
      let scrimOpenStarted = !resume;
      const onScrimRun = (ev) => {
        if (ev && ev.target !== scrimEl) return;
        if (ev && ev.propertyName && ev.propertyName !== "opacity") return;
        scrimOpenStarted = true;
      };
      const doneScrim = (ev) => {
        if (ev && ev.target !== scrimEl) return;
        if (ev && scrimEl.classList?.contains("is-scrim-prep")) return;
        if (ev && ev.type === "transitioncancel" && !scrimOpenStarted) return;
        if (ev && ev.propertyName && ev.propertyName !== "opacity") return;
        clearMobileSheetOpen(scrimEl);
        clearSheetWillChange(scrimEl);
      };
      scrimEl._sdOpenOnRun = onScrimRun;
      scrimEl._sdOpenOnEnd = doneScrim;
      scrimEl.addEventListener?.("transitionrun", onScrimRun);
      scrimEl.addEventListener?.("transitionend", doneScrim);
      scrimEl.addEventListener?.("transitioncancel", doneScrim);
      scrimEl.addEventListener?.("animationend", doneScrim);
      scrimEl.addEventListener?.("animationcancel", doneScrim);
      scrimEl._sdOpenTimer = setTimeout(doneScrim, scrimDurMs + 130);
    }
    if (resume) {
      if (typeof requestAnimationFrame === "function") {
        drawerEl._sdPrepRAF1 = requestAnimationFrame(() => {
          drawerEl._sdPrepRAF1 = 0;
          const prepFn = drawerEl._onPrepFrame;
          drawerEl._onPrepFrame = null;
          if (prepFn) prepFn();
        });
      } else {
        const prepFn = drawerEl._onPrepFrame;
        drawerEl._onPrepFrame = null;
        if (prepFn) prepFn();
      }
      return;
    }
    let lateYielded = false;
    const releasePrep = () => {
      drawerEl._sdPrepRAF1 = 0;
      drawerEl._sdPrepRAF2 = 0;
      if (!drawerEl.classList?.contains("is-sheet-prep")) return;
      const latePrep = drawerEl._onPrepFrame;
      drawerEl._onPrepFrame = null;
      if (latePrep) {
        latePrep();
        // A fast local transcript landed between rAF #1 and rAF #2: give WebKit/Blink
        // one clean offscreen paint with the newly mounted content before starting slide.
        if (!lateYielded && typeof requestAnimationFrame === "function") {
          lateYielded = true;
          drawerEl._sdPrepRAF2 = requestAnimationFrame(releasePrep);
          return;
        }
      }
      if (drawerEl === wdDrawer && wdThreadEl && wdThreadEl._trackedAtBottom !== false && !wdThreadEl._restore && wdThreadEl.querySelector?.(":scope > .turn")) {
        pinWdThreadBottomOnce(wdThreadEl);
      }
      drawerEl._slideSettleAt = performance.now() + durMs + 30;
      drawerEl.classList.remove("is-sheet-prep");
      if (scrimEl) scrimEl.classList?.remove("is-scrim-prep");
    };
    if (typeof requestAnimationFrame === "function") {
      drawerEl._sdPrepRAF1 = requestAnimationFrame(() => {
        drawerEl._sdPrepRAF1 = 0;
        if (!drawerEl.classList?.contains("is-sheet-prep")) return;
        const prepFn = drawerEl._onPrepFrame;
        drawerEl._onPrepFrame = null;
        if (prepFn) prepFn();
        drawerEl._sdPrepRAF2 = requestAnimationFrame(releasePrep);
      });
    } else {
      const prepFn = drawerEl._onPrepFrame;
      drawerEl._onPrepFrame = null;
      if (prepFn) prepFn();
      releasePrep();
    }
  }
  const resetDrawerMotion = (el, opts = {}) => {
    if (!el) return;
    if (!opts.fromDragReset && typeof el._cancelSheetDrag === "function") el._cancelSheetDrag();
    clearTimeout(el._sdAnimTimer);
    el._sdAnimTimer = 0;
    if (el._sdAnimOnEnd) {
      el.removeEventListener?.("animationend", el._sdAnimOnEnd);
      el.removeEventListener?.("animationcancel", el._sdAnimOnEnd);
      el._sdAnimOnEnd = null;
    }
    el._pendingDismissMotion = null;
    clearMobileSheetOpen(el);
    clearOverlaySheetClose(el);
    clearMobileSheetSwap(el);
    el.classList.remove("is-closing", "is-css-closing", "is-closing-wide", "is-sheet-closing", "is-entering", "is-switching", "is-dragging", "is-sheet-spring", "is-drag-dismissing", "is-drag-closed");
    el.style?.removeProperty?.("--drawer-close-w");
    clearSheetDismissMotion(el);
    el.style.transform = "";
    el.style.opacity = "";
    if (!opts.keepWillChange) clearSheetWillChange(el);
  };
  const playDrawerTransition = (el, wasDrawerOpen) => {
    if (!el || !isDesktopDrawerViewport()) return;
    resetDrawerMotion(el);
    const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (reduced) return;
    const cls = wasDrawerOpen ? "is-switching" : "is-entering";
    const animName = wasDrawerOpen ? "sd-swap" : "sd-enter";
    el.classList.add(cls);
    const clear = (ev) => {
      if (ev && ev.animationName && ev.animationName !== animName) return;
      clearTimeout(el._sdAnimTimer);
      el._sdAnimTimer = 0;
      if (el._sdAnimOnEnd) {
        el.removeEventListener?.("animationend", el._sdAnimOnEnd);
        el.removeEventListener?.("animationcancel", el._sdAnimOnEnd);
        el._sdAnimOnEnd = null;
      }
      el.classList.remove(cls);
    };
    el._sdAnimOnEnd = clear;
    el.addEventListener?.("animationend", clear);
    el.addEventListener?.("animationcancel", clear);
    el._sdAnimTimer = setTimeout(clear, 230);
  };
  function playDesktopDrawerClose(drawerEl, onHide) {
    if (!drawerEl) {
      if (onHide) onHide();
      return 0;
    }
    drawerEl.classList?.add("is-css-closing");
    if (drawerEl._sdHideTimer) {
      clearTimeout(drawerEl._sdHideTimer);
      drawerEl._sdHideTimer = 0;
    }
    if (drawerEl._sdCloseOnEnd) {
      drawerEl.removeEventListener?.("transitionend", drawerEl._sdCloseOnEnd);
      drawerEl.removeEventListener?.("transitioncancel", drawerEl._sdCloseOnEnd);
      drawerEl.removeEventListener?.("animationend", drawerEl._sdCloseOnEnd);
      drawerEl.removeEventListener?.("animationcancel", drawerEl._sdCloseOnEnd);
      drawerEl._sdCloseOnEnd = null;
    }
    let settled = false;
    const done = (ev) => {
      if (settled) return;
      if (ev && ev.target !== drawerEl) return;
      if (ev && ev.animationName && ev.animationName !== "sd-close") return;
      settled = true;
      if (drawerEl._sdHideTimer) {
        clearTimeout(drawerEl._sdHideTimer);
        drawerEl._sdHideTimer = 0;
      }
      if (drawerEl._sdCloseOnEnd) {
        drawerEl.removeEventListener?.("animationend", drawerEl._sdCloseOnEnd);
        drawerEl.removeEventListener?.("animationcancel", drawerEl._sdCloseOnEnd);
        drawerEl._sdCloseOnEnd = null;
      }
      if (onHide) onHide();
    };
    drawerEl._sdCloseOnEnd = done;
    drawerEl.addEventListener?.("animationend", done);
    drawerEl.addEventListener?.("animationcancel", done);
    drawerEl._sdHideTimer = setTimeout(done, 190);
    return drawerEl._sdHideTimer;
  }
  const setFileW = (w) => {
    const px = Math.round(w);
    _lastFileW = px;
    if (pane) {
      pane.style.setProperty("--file-w", px + "px");
      pane.style.setProperty("--drawer-w", px + "px");
    }
    setAppDrawerW(px);
  };
  // The widest the panel may be: unified with #thread-drawer and #worker-drawer (#t12811).
  const fileMax = () => drawerDragMaxW();
  let paneTimer = 0;
  function syncFileWidenUI() {
    if (!fvWidenBtn) return;
    const on = !!(drawerWide && isDesktopDrawerViewport() && !pane?.hidden);
    fvWidenBtn.setAttribute("aria-pressed", on ? "true" : "false");
    const lbl = on ? tx("drawer.restoreWidth", "还原宽度") : tx("drawer.widen", "拓宽抽屉");
    fvWidenBtn.title = lbl;
    fvWidenBtn.setAttribute("aria-label", lbl);
    syncAppDrawerClasses();
  }
  function showFilePane(opts = {}) {
    const appEl = $("#app");
    const hadFile = !!appEl?.classList?.contains("has-file");
    const wasAnyDrawer = isAnyRightDrawerOpen();
    const desktopMode = isDesktopDrawerViewport();
    const closingNotesOverlay = !isWideNotesViewport() && notesOpen;
    const prevOpenW = wasAnyDrawer ? (_drawerGlideState ? _drawerGlideState.targetW : _lastDrawerW) : 0;
    const sc = desktopMode && view === "collie" ? viewScroller("collie") : null;
    const preM = desktopMode ? captureDesktopDrawerMetrics(sc) : null;
    const preSideW = preM ? preM.sideW : -1;
    const preGutter = preM ? preM.gutter : -1;
    const lockSnap = preM ? preM.lockSnap : null;
    const prevVisualShift = desktopMode ? captureCollieVisualShift(wasAnyDrawer, prevOpenW, preSideW, preGutter) : 0;
    const baseW = desktopMode ? unifiedDrawerW(preSideW) : unifiedDrawerW();
    if (desktopMode && !hadFile && !wasAnyDrawer && !opts.immediate && sc && mainColWidthChangesForDrawer(baseW, preSideW, preGutter)) {
      parkOffscreenSuperRows(sc);
    }
    applyDrawerReturnOnOpen(opts);
    if (activeThreadRoot) closeThreadDrawer({ immediate: true, rerender: false, switching: true });
    if (activeWorkerKey) closeWorkerDrawer({ immediate: true, switching: true });
    if (closingNotesOverlay) {
      DrawerShell.clearNotesOverlay({ force: true, sync: true, immediate: true });
    }
    const closingSideOverlay = !desktopMode && sideOverlayOpen && isOverlaySidebarViewport();
    if (closingSideOverlay) DrawerShell.setSidebarOverlay(false);
    clearTimeout(paneTimer);
    paneTimer = 0;
    if (pane) pane._sdHideTimer = 0;
    const wasClosingOverlay = !desktopMode && !hadFile && !!pane && !pane.hidden;
    resetDrawerMotion(pane, { keepWillChange: wasClosingOverlay });
    if (desktopMode) {
      setFileW(baseW);
    } else {
      if (pane?.style) pane.style.width = "";
      clearCollieShiftInline();
    }
    const mobileSwap = !desktopMode && (!!opts.returnTo || !!opts.restoring || closingNotesOverlay || wasAnyDrawer);
    if (!desktopMode && rootVHSyncTimer) syncRootVHNow();
    else if (!desktopMode && rootVHSyncPending) syncRootVHNow(true);
    const wasHidden = !!pane.hidden;
    if (wasHidden) pane.hidden = false;
    if ("inert" in pane) pane.inert = false;
    pane.setAttribute("aria-hidden", "false");
    if (fileScrim) {
      clearMobileSheetOpen(fileScrim);
      fileScrim.classList.remove("is-dragging", "is-scrim-closing", "is-drag-dismissing");
      clearSheetDismissMotion(fileScrim);
      fileScrim.style.opacity = "";
      if (desktopMode) {
        fileScrim.hidden = true;
      } else {
        if (mobileSwap || closingSideOverlay) holdScrimImmediate(fileScrim);
        fileScrim.hidden = false;
      }
    }
    if (!desktopMode && !hadFile && !opts.immediate) {
      if (wasHidden && !mobileSwap) {
        playMobileSheetOpen(pane, closingSideOverlay ? null : fileScrim);
      } else if (!wasHidden && !mobileSwap) {
        playMobileSheetOpen(pane, closingSideOverlay ? null : fileScrim, { resume: true });
      } else {
        promoteSheetWillChange(pane, "transform", 340);
        if (fileScrim) promoteSheetWillChange(fileScrim, "opacity", 340);
      }
    }
    let preStaged = "";
    const fileStageKind = (!hadFile && desktopMode && !opts.immediate)
      ? (!wasAnyDrawer ? "open" : (baseW > prevOpenW + 1 ? "widen" : (baseW < prevOpenW - 1 ? "narrow" : "")))
      : "";
    if (fileStageKind) {
      preStaged = preStageDesktopDrawer(appEl, fileStageKind, wasAnyDrawer ? prevOpenW : 0, baseW);
    }
    appEl?.classList?.add("has-file");
    syncFileWidenUI();
    syncDrawerBackButtons();
    if (!closingNotesOverlay) {
      syncNotebookVisibility({ immediate: wasAnyDrawer || !!opts.immediate, deferShift: !hadFile && !opts.immediate && desktopMode, sideW: preSideW, fromDrawer: true });
    }
    let glided = false;
    if (mobileSwap && !hadFile && !opts.immediate) {
      playMobileSheetSwap(pane, opts.restoring ? "return" : "drill");
    } else if (!hadFile && desktopMode && !opts.immediate) {
      if (!wasAnyDrawer) {
        glided = runDesktopDrawerGlide({ kind: "open", drawerEl: pane, fromW: 0, toW: baseW, startOffset: prevVisualShift, lockSnap, sideW: preSideW, gutter: preGutter });
        if (!glided) playDrawerTransition(pane, false);
      } else {
        if (baseW > prevOpenW + 1) glided = runDesktopDrawerGlide({ kind: "widen", drawerEl: pane, fromW: prevOpenW, toW: baseW, lockSnap, sideW: preSideW, gutter: preGutter });
        else if (baseW < prevOpenW - 1) glided = runDesktopDrawerGlide({ kind: "narrow", drawerEl: pane, fromW: prevOpenW, toW: baseW, lockSnap, sideW: preSideW, gutter: preGutter });
        playDrawerTransition(pane, true);
      }
    }
    if (!glided && preStaged) clearPreStagedDesktopDrawer(appEl, preStaged);
    if (!glided && _parkedSuperRows.length) scheduleUnparkSuperRows(sc);
    if (desktopMode && lockSnap && view === "collie") {
      beginCollieLayoutLock(lockSnap, { trackTransition: false, duration: 240, skipInitialApply: glided });
    }
  }
  function closeFilePane(opts = {}) {
    if (typeof cancelPendingLazyFileOpen === "function") cancelPendingLazyFileOpen();
    const appEl = $("#app");
    const hadFile = !!appEl?.classList?.contains("has-file");
    const wasOpen = hadFile || (!!pane && !pane.hidden);
    const switching = !!opts.switching;
    const desktopMode = isDesktopDrawerViewport();
    const dismissAll = !!opts.dismissAll;
    if (!opts.immediate && !switching && !hadFile && pane && !pane.hidden && (pane.classList?.contains("is-closing") || pane.classList?.contains("is-sheet-closing"))) {
      return;
    }
    const hadFileNav = fileNavStack.length > 0;
    fileNavStack = [];
    fvCur = null;
    fvLastReqPath = "";
    fvLastMachine = "";
    if (!switching && !opts.immediate && !dismissAll && !opts.skipReturnPop && hadFile && drawerReturnStack.length > 0) {
      if (popDrawerReturnStack()) return;
    }
    if (!switching && (dismissAll || opts.immediate)) {
      if (dismissAll) DrawerShell.clearNotesOverlay();
      clearDrawerReturnStack({ syncHistory: dismissAll });
    } else if (!switching && hadFileNav && isDrawerHistorySyncEnabled()) {
      unwindDrawerHistoryTo(drawerReturnStack.length);
    }
    const ae = document.activeElement;
    if (ae && pane?.contains?.(ae) && typeof ae.blur === "function") ae.blur();
    const sc = desktopMode && wasOpen && !switching && view === "collie" ? viewScroller("collie") : null;
    const closingW = _lastFileW || _lastDrawerW || 520;
    const preM = desktopMode && !switching && hadFile ? captureDesktopDrawerMetrics(sc, { captureMine: true }) : null;
    const preSideW = preM ? preM.sideW : -1;
    const preGutter = preM ? preM.gutter : -1;
    const lockSnap = preM ? preM.lockSnap : (sc ? (collieLayoutLock?.snap || captureColliePos(sc)) : null);
    const startOffset = desktopMode && !switching && hadFile ? captureCollieVisualShift(true, closingW, preSideW, preGutter) : 0;
    if (switching || opts.immediate) finishDrawerGlide(true);
    fileSeq++;
    clearTimeout(paneTimer);
    paneTimer = 0;
    if (pane) pane._sdHideTimer = 0;
    const dragMotion = pane?._pendingDismissMotion || null;
    if (pane) pane._pendingDismissMotion = null;
    const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    const desktopCloseAnim = !opts.immediate && !switching && !reduced && hadFile && desktopMode && pane && !pane.hidden;
    const overlayCloseAnim = !opts.immediate && !switching && !reduced && !desktopMode && wasOpen && pane && !pane.hidden;
    if (desktopCloseAnim && sc && mainColWidthChangesForDrawer(closingW, preSideW, preGutter)) {
      parkOffscreenSuperRows(sc);
    }
    if (desktopCloseAnim) {
      resetDrawerMotion(pane);
      pane.style.setProperty("--drawer-close-w", closingW + "px");
      pane.classList.add("is-closing");
      if (appEl?.classList?.contains("drawer-wide")) pane.classList.add("is-closing-wide");
    } else if (overlayCloseAnim) {
      resetDrawerMotion(pane, { keepWillChange: true });
      pane.classList.add("is-sheet-closing");
      promoteSheetWillChange(pane, "transform", 0);
    } else {
      resetDrawerMotion(pane);
    }
    if (fileScrim) {
      clearMobileSheetOpen(fileScrim);
      fileScrim.classList.remove("is-dragging", "is-scrim-closing", "is-drag-dismissing");
      clearSheetDismissMotion(fileScrim);
      fileScrim.style.opacity = "";
      if (overlayCloseAnim) {
        fileScrim.classList.add("is-scrim-closing");
        promoteSheetWillChange(fileScrim, "opacity", 0);
      } else clearSheetWillChange(fileScrim);
      if (desktopMode) fileScrim.hidden = true;
    }
    appEl?.classList?.remove("has-file");
    if (!switching) syncAppDrawerClasses();
    syncFileWidenUI();
    if (!switching) syncDrawerBackButtons();
    if (!switching) ensureDockedSidebarInteractive();
    pane?.setAttribute?.("aria-hidden", "true");
    if (!switching) syncNotebookVisibility({ immediate: !!opts.immediate, deferShift: desktopCloseAnim, fromDrawerClose: desktopCloseAnim, fromDrawer: true, sideW: preSideW });
    let userScrolled = false;
    const onUserScroll = () => { if (performance.now() >= programmaticScrollUntil) userScrolled = true; };
    if (sc && lockSnap) sc.addEventListener("scroll", onUserScroll, { passive: true });
    let glided = false;
    const postCloseRender = () => {
      if (appEl?.classList?.contains("has-file")) return;
      if (desktopMode && !switching && view === "collie") {
        const useRestore = lockSnap && !userScrolled ? { restore: lockSnap, once: true } : undefined;
        renderSuper(useRestore);
      }
    };
    const hideNow = () => {
      paneTimer = 0;
      if (pane) pane._sdHideTimer = 0;
      if (sc) sc.removeEventListener("scroll", onUserScroll);
      if (appEl?.classList?.contains("has-file")) return;
      resetDrawerMotion(pane);
      if (pane) {
        pane.hidden = true;
        if ("inert" in pane) pane.inert = true;
        if (pane.style) pane.style.width = "";
      }
      if (fileScrim) {
        fileScrim.classList.remove("is-dragging", "is-scrim-prep", "is-scrim-opening", "is-scrim-closing", "is-scrim-hold", "is-drag-dismissing");
        clearSheetDismissMotion(fileScrim);
        clearSheetWillChange(fileScrim);
        fileScrim.style.opacity = "";
        fileScrim.hidden = true;
      }
      if (fileUrl) URL.revokeObjectURL(fileUrl), fileUrl = "";
      if (!glided && desktopMode && !switching && view === "collie") {
        postCloseRender();
      } else if (!desktopMode && !switching) {
        reconcileMobileViewportAfterReturn();
        flushPendingUnreadAnchor();
      }
    };
    if (opts.immediate || switching || reduced) {
      hideNow();
    } else if (desktopCloseAnim) {
      const targetShift = view === "collie" && $("#v-collie")?.classList?.contains("has-notes") && isWideNotesViewport()
        ? computeCollieShiftPx(280, resolvedPostSideW(preSideW)) : 0;
      glided = runDesktopDrawerGlide({
        kind: "close", drawerEl: pane, fromW: closingW, toW: 0, startOffset, targetShift, lockSnap,
        sideW: preSideW, gutter: preGutter, mineEls: preM?.mineEls || [],
        onDone: hideNow, onPostGlide: postCloseRender,
      });
      if (!glided) paneTimer = playDesktopDrawerClose(pane, hideNow);
    } else if (overlayCloseAnim) {
      paneTimer = playOverlaySheetClose(pane, fileScrim, hideNow, dragMotion);
    } else {
      hideNow();
    }
    if (!desktopMode && !switching) {
      if (isKbFlipActive()) clearKbFlip({ flushVH: true });
      reconcileMobileViewportAfterReturn();
    }
    if (desktopMode && lockSnap && view === "collie") {
      beginCollieLayoutLock(lockSnap, { trackTransition: false, duration: 240, skipInitialApply: glided });
    }
  }
  pane?.addEventListener("click", (e) => {
    if (e.target.closest("[data-fv-nav-back]")) {
      e.preventDefault();
      popFileNavStack();
      return;
    }
    if (e.target.closest("[data-fv-close]")) closeFilePane({ dismissAll: true });
  });
  fileScrim?.addEventListener("click", () => closeFilePane({ dismissAll: true }));
  fvWidenBtn?.addEventListener("click", (e) => {
    if (!isDesktopDrawerViewport() || pane?.hidden) return;
    if (e?.detail > 0 && typeof fvWidenBtn.blur === "function") fvWidenBtn.blur();
    const midW = (_drawerGlideState?.drawerEl === pane && _drawerGlideState?.curW > 0) ? _drawerGlideState.curW : 0;
    finishDrawerGlide(true);
    const prevW = midW || _lastFileW || _lastDrawerW || drawerDefaultW();
    const resizeSnap = captureDrawerResizeSnapshot(pane);
    const lockSnap = resizeSnap.lockSnap;
    const appEl = $("#app");
    setUnifiedDrawerWide(!drawerWide, { fromToggle: true });
    const nextW = unifiedDrawerW(resizeSnap.sideW);
    const stageKind = nextW > prevW + 1 ? "widen" : (nextW < prevW - 1 ? "narrow" : "");
    const preStaged = stageKind ? preStageDesktopDrawer(appEl, stageKind, prevW, nextW) : "";
    setFileW(nextW);
    syncFileWidenUI();
    let glided = false;
    if (stageKind) glided = runDesktopDrawerGlide({ kind: stageKind, drawerEl: pane, fromW: prevW, toW: nextW, lockSnap, resizeSnap });
    if (!glided && preStaged) clearPreStagedDesktopDrawer(appEl, preStaged);
    if (!glided && _parkedSuperRows.length) scheduleUnparkSuperRows(viewScroller("collie"));
    if (lockSnap && view === "collie") beginCollieLayoutLock(lockSnap, { trackTransition: false, duration: 300, skipInitialApply: glided });
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || e.defaultPrevented || !$("#app")?.classList?.contains("has-file") || pane?.hidden) return;
    if (e.isComposing || e.keyCode === 229) return;
    if (superSearchOpen || document.querySelector("dialog[open]") || pickOpen || dirCtx) return;
    e.preventDefault();
    closeFilePane({ dismissAll: true });
  });
  $("#fv-grip")?.addEventListener("pointerdown", (e) => {
    if (!isDesktopDrawerViewport()) return;
    e.preventDefault();
    finishDrawerGlide(true);
    const grip = e.currentTarget;
    grip.setPointerCapture(e.pointerId);
    document.body.classList.add("dragging");
    const sc = view === "collie" ? viewScroller("collie") : null;
    const dragSnap = sc ? captureColliePos(sc) : null;
    const max = fileMax();
    const startX = e.clientX;
    let moved = false;
    const move = (ev) => {
      if (!moved && Math.abs(ev.clientX - startX) < 2) return;
      moved = true;
      const nextW = Math.max(360, Math.min(Math.round(innerWidth - ev.clientX), max));
      if (nextW === _lastFileW) return;
      setFileW(nextW);
      if (dragSnap && sc && view === "collie") applyColliePos(sc, dragSnap);
    };
    let ended = false;
    const up = () => {
      if (ended) return;
      ended = true;
      grip.removeEventListener("pointermove", move);
      grip.removeEventListener("pointerup", up);
      grip.removeEventListener("pointercancel", up);
      grip.removeEventListener("lostpointercapture", up);
      document.body.classList.remove("dragging");
      if (moved) {
        const finalW = _lastFileW || drawerDefaultW();
        if (finalW >= drawerGripWideCut()) {
          setUnifiedDrawerWide(true);
        } else {
          setUnifiedDrawerWide(false);
          store.set("drawerW", finalW);
        }
        syncFileWidenUI();
      }
      if (dragSnap && sc && view === "collie") applyColliePos(sc, dragSnap);
    };
    grip.addEventListener("pointermove", move);
    grip.addEventListener("pointerup", up, { once: true });
    grip.addEventListener("pointercancel", up, { once: true });
    grip.addEventListener("lostpointercapture", up, { once: true });
  });

  function bindDrawerSheetDrag(drawerEl, scrimEl, zones, isOpenFn, closeFn, opts = null) {
    if (!drawerEl) return;
    const zoneList = Array.isArray(zones) ? zones.filter(Boolean) : [];
    const opt = opts && typeof opts === "object" ? opts : {};
    const isSheetMode = typeof opt.isSheetMode === "function" ? opt.isSheetMode : () => innerWidth <= 760;
    const isDialog = !!opt.isDialog;
    const slideOutOnDismiss = !!opt.slideOutOnDismiss;
    const stopTouchProp = !!opt.stopTouchPropagation;
    const fadeRatio = typeof opt.fadeRatio === "number" ? opt.fadeRatio : 0.5;
    const fadeMin = typeof opt.fadeMin === "number" ? opt.fadeMin : 240;
    const thresholdRatio = typeof opt.thresholdRatio === "number" ? opt.thresholdRatio : 0.16;
    const thresholdMin = typeof opt.thresholdMin === "number" ? opt.thresholdMin : 78;
    const thresholdMax = typeof opt.thresholdMax === "number" ? opt.thresholdMax : 96;
    const ignoreContentSel = opt.ignoreContentSelector
      || 'input, textarea, select, [contenteditable="true"], [contenteditable=""], [data-no-sheet-pull], .xterm, iframe';
    const scrollAreas = (Array.isArray(opt.scrollAreas) ? opt.scrollAreas : (opt.scrollArea ? [opt.scrollArea] : [])).filter(Boolean);
    const AXIS_RATIO = 1.3;
    const LONG_PRESS_MS = 320;
    let skipClickUntil = 0;
    const cancelers = drawerEl._sheetDragCancelers || (drawerEl._sheetDragCancelers = []);
    drawerEl._cancelSheetDrag = () => {
      for (const fn of cancelers) fn();
    };
    const isReducedMotion = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    const computeMetrics = () => {
      const h = drawerEl.offsetHeight || 600;
      return {
        h,
        fadeDist: Math.max(fadeMin, h * fadeRatio),
        threshold: Math.min(thresholdMax, Math.max(thresholdMin, h * thresholdRatio)),
      };
    };
    const hasActiveTextSelection = () => {
      try {
        const sel = typeof window.getSelection === "function" ? window.getSelection() : null;
        return !!(sel && !sel.isCollapsed && String(sel).trim().length > 0);
      } catch {
        return false;
      }
    };
    const isInsideDirectZone = (target) => {
      if (!target) return false;
      for (let i = 0; i < zoneList.length; i++) {
        const z = zoneList[i];
        if (z && (target === z || (typeof z.contains === "function" && z.contains(target)))) return true;
      }
      return false;
    };
    let springTimer = 0, springOnEnd = null;
    const clearSpringBack = () => {
      if (springTimer) { clearTimeout(springTimer); springTimer = 0; }
      if (springOnEnd) {
        drawerEl.removeEventListener?.("transitionend", springOnEnd);
        drawerEl.removeEventListener?.("transitioncancel", springOnEnd);
        springOnEnd = null;
      }
      drawerEl.classList.remove("is-sheet-spring");
      if (scrimEl) scrimEl.classList.remove("is-sheet-spring");
    };
    const armSpringBack = () => {
      clearSpringBack();
      if (isReducedMotion()) return;
      drawerEl.classList.add("is-sheet-spring");
      if (scrimEl) scrimEl.classList.add("is-sheet-spring");
      const done = (ev) => {
        if (ev && ev.target !== drawerEl) return;
        if (ev && ev.propertyName && ev.propertyName !== "transform") return;
        clearSpringBack();
      };
      springOnEnd = done;
      drawerEl.addEventListener?.("transitionend", done);
      drawerEl.addEventListener?.("transitioncancel", done);
      springTimer = setTimeout(done, 340);
    };
    let dismissing = false, dismissTimer = 0, dismissOnEnd = null, dragClosedTimer = 0;
    const clearDismissState = (keepDragClosed = false) => {
      if (dismissTimer) { clearTimeout(dismissTimer); dismissTimer = 0; }
      if (!keepDragClosed && dragClosedTimer) { clearTimeout(dragClosedTimer); dragClosedTimer = 0; }
      if (dismissOnEnd) {
        drawerEl.removeEventListener?.("transitionend", dismissOnEnd);
        drawerEl.removeEventListener?.("transitioncancel", dismissOnEnd);
        dismissOnEnd = null;
      }
      dismissing = false;
      drawerEl._pendingDismissMotion = null;
      if (keepDragClosed && isDialog) drawerEl.classList.add("is-drag-closed");
      else drawerEl.classList.remove("is-drag-closed");
      drawerEl.classList.remove("is-dragging", "is-sheet-spring", "is-drag-dismissing");
      clearSheetDismissMotion(drawerEl, scrimEl);
      drawerEl.style.transform = "";
      if (isDialog) drawerEl.style?.removeProperty?.("--sheet-backdrop-opacity");
      clearSheetWillChange(drawerEl);
      if (scrimEl) {
        scrimEl.classList.remove("is-dragging", "is-sheet-spring", "is-drag-dismissing");
        scrimEl.style.opacity = "";
        clearSheetWillChange(scrimEl);
      }
    };
    const dismissWithSlideOut = (releaseVel = 0, currentOffset = 0, totalDist = 0) => {
      clearSpringBack();
      if (isReducedMotion()) {
        clearDismissState();
        closeFn();
        return;
      }
      if (dismissTimer) { clearTimeout(dismissTimer); dismissTimer = 0; }
      if (dismissOnEnd) {
        drawerEl.removeEventListener?.("transitionend", dismissOnEnd);
        drawerEl.removeEventListener?.("transitioncancel", dismissOnEnd);
        dismissOnEnd = null;
      }
      const motion = computeSheetDismissPhysics(releaseVel, currentOffset, totalDist);
      const armDismissEnd = (onDone) => {
        let settled = false;
        const onEnd = (ev) => {
          if (settled || (ev && ev.target !== drawerEl) || (ev?.propertyName && ev.propertyName !== "transform")) return;
          settled = true;
          onDone();
        };
        dismissOnEnd = onEnd;
        drawerEl.addEventListener?.("transitionend", onEnd);
        drawerEl.addEventListener?.("transitioncancel", onEnd);
        dismissTimer = setTimeout(onEnd, motion.durationMs + 70);
      };
      const startMotion = () => {
        dismissing = true;
        drawerEl.classList.add("is-drag-dismissing");
        promoteSheetWillChange(drawerEl, "transform", 0);
        if (scrimEl) {
          scrimEl.classList.add("is-drag-dismissing");
          promoteSheetWillChange(scrimEl, "opacity", 0);
        }
        applySheetDismissMotion(drawerEl, scrimEl, motion);
      };
      drawerEl.classList.remove("is-dragging", "is-sheet-spring");
      drawerEl.style.transform = "";
      if (scrimEl) {
        scrimEl.classList.remove("is-dragging", "is-sheet-spring");
        scrimEl.style.opacity = "";
      }
      if (!slideOutOnDismiss) {
        drawerEl._pendingDismissMotion = motion;
        closeFn();
        if (drawerEl._pendingDismissMotion === motion) {
          drawerEl._pendingDismissMotion = null;
          startMotion();
          armDismissEnd(() => clearDismissState());
        }
        return;
      }
      if (!scrimEl && isDialog) drawerEl.style?.setProperty?.("--sheet-backdrop-opacity", "0");
      startMotion();
      armDismissEnd(() => {
        clearDismissState(true);
        closeFn();
        if (isDialog) {
          const releaseClosed = () => {
            if (dragClosedTimer) { clearTimeout(dragClosedTimer); dragClosedTimer = 0; }
            drawerEl.classList.remove("is-drag-closed");
          };
          if (typeof requestAnimationFrame === "function") requestAnimationFrame(releaseClosed);
          dragClosedTimer = setTimeout(releaseClosed, 48);
        }
      });
    };
    const applyDragStyles = (firstFrame, offset, fadeDist) => {
      if (firstFrame) {
        clearSpringBack();
        clearMobileSheetOpen(drawerEl);
        clearMobileSheetSwap(drawerEl);
        promoteSheetWillChange(drawerEl, "transform", 0);
        drawerEl.classList.add("is-dragging");
        if (scrimEl) {
          clearMobileSheetOpen(scrimEl);
          promoteSheetWillChange(scrimEl, "opacity", 0);
          scrimEl.classList.add("is-dragging");
        }
      }
      drawerEl.style.transform = `translate3d(0, ${offset}px, 0)`;
      const ratio = Math.min(1, offset / fadeDist);
      const alpha = Math.max(0, 1 - ratio);
      if (scrimEl) {
        scrimEl.style.opacity = String(alpha);
      } else if (isDialog) {
        drawerEl.style?.setProperty?.("--sheet-backdrop-opacity", String(alpha));
      }
    };
    const clearDragStyles = (hadApplied, keepWillChangeForSettle, springBack) => {
      drawerEl.classList.remove("is-dragging");
      if (scrimEl) scrimEl.classList.remove("is-dragging");
      if (springBack && hadApplied) armSpringBack();
      else clearSpringBack();
      drawerEl.style.transform = "";
      if (isDialog) drawerEl.style?.removeProperty?.("--sheet-backdrop-opacity");
      if (scrimEl) scrimEl.style.opacity = "";
      if (hadApplied) {
        if (keepWillChangeForSettle) {
          promoteSheetWillChange(drawerEl, "transform", 320);
          if (scrimEl) promoteSheetWillChange(scrimEl, "opacity", 320);
        } else {
          clearSheetWillChange(drawerEl);
          if (scrimEl) clearSheetWillChange(scrimEl);
        }
      }
    };
    const createVel = () => {
      let prevY = 0, prevT = 0, smooth = 0, lastMoveT = 0;
      return {
        reset(y, t) { prevY = y; prevT = t; smooth = 0; lastMoveT = t; },
        sample(y, t) {
          const dt = t - prevT;
          if (dt >= 4) {
            const inst = (y - prevY) / dt;
            smooth = prevT === lastMoveT && smooth === 0 ? inst : (smooth * 0.35 + inst * 0.65);
            prevY = y;
            prevT = t;
          }
          lastMoveT = t;
        },
        release(totalDy, startT, nowT) {
          if (nowT - lastMoveT > 110) return 0;
          const avg = totalDy / Math.max(1, nowT - startT);
          return Math.max(smooth, avg);
        },
      };
    };
    cancelers.push(() => {
      clearSpringBack();
      if (dismissing || drawerEl.classList?.contains("is-drag-dismissing") || drawerEl.classList?.contains("is-drag-closed")) {
        clearDismissState();
      }
    });
    if (isDialog) {
      drawerEl.addEventListener("close", () => {
        clearSpringBack();
        if (!dismissing) clearDismissState();
        else drawerEl.classList.remove("is-drag-closed");
      });
    }
    drawerEl.addEventListener("click", (e) => {
      if (performance.now() < skipClickUntil) {
        e.preventDefault();
        e.stopPropagation();
      }
    }, true);
    const handleBtn = opt.handleClickCloses !== false ? zoneList[0] : null;
    handleBtn?.addEventListener("click", () => {
      if (performance.now() < skipClickUntil) return;
      closeFn();
    });

    // 1) Direct drag zones (top grabber pill & header bar): PointerEvents + touch PTR guard.
    for (const zone of zoneList) {
      if (!zone) continue;
      let startY = 0, startX = 0, startT = 0, lastY = 0, pid = null;
      let dragging = false, appliedDrag = false, pendingDy = 0, rafId = 0;
      let cachedH = 600, cachedFadeDist = 300, cachedThreshold = 96;
      let winBound = false, lastMoveEv = null;
      const vel = createVel();
      const cancelFrame = () => {
        if (rafId && typeof cancelAnimationFrame === "function") cancelAnimationFrame(rafId);
        rafId = 0;
      };
      const flushFrame = () => {
        rafId = 0;
        if (!dragging) return;
        const first = !appliedDrag;
        if (first) appliedDrag = true;
        applyDragStyles(first, pendingDy, cachedFadeDist);
      };
      const scheduleFrame = () => {
        if (rafId) return;
        if (typeof requestAnimationFrame === "function") {
          rafId = requestAnimationFrame(flushFrame);
        } else {
          flushFrame();
        }
      };
      const onMove = (e) => {
        if (e === lastMoveEv || pid !== e.pointerId) return;
        lastMoveEv = e;
        const dy = e.clientY - startY, dx = e.clientX - startX;
        const now = performance.now();
        lastY = e.clientY;
        if (!dragging) {
          if (Math.abs(dx) > 10 && Math.abs(dy) <= Math.abs(dx) * AXIS_RATIO) { resetDrag(false, false); return; }
          if (dy <= 8) return;
          dragging = true;
          vel.reset(startY, startT);
          try { zone.setPointerCapture(e.pointerId); } catch {}
        }
        vel.sample(e.clientY, now);
        pendingDy = Math.max(0, dy);
        scheduleFrame();
      };
      const onWinUp = (e) => finish(e, false);
      const onWinCancel = (e) => finish(e, true);
      const onAbort = () => {
        if (pid !== null || dragging || appliedDrag) resetDrag(false, false);
      };
      const onVisChange = () => {
        if (document.hidden) onAbort();
      };
      const unbindWin = () => {
        if (!winBound) return;
        winBound = false;
        window.removeEventListener?.("pointermove", onMove);
        window.removeEventListener?.("pointerup", onWinUp);
        window.removeEventListener?.("pointercancel", onWinCancel);
        window.removeEventListener?.("blur", onAbort);
        document.removeEventListener?.("visibilitychange", onVisChange);
      };
      const bindWin = () => {
        if (winBound) return;
        winBound = true;
        window.addEventListener?.("pointermove", onMove);
        window.addEventListener?.("pointerup", onWinUp);
        window.addEventListener?.("pointercancel", onWinCancel);
        window.addEventListener?.("blur", onAbort);
        document.addEventListener?.("visibilitychange", onVisChange);
      };
      const resetDrag = (keepWillChangeForSettle = false, springBack = false) => {
        unbindWin();
        cancelFrame();
        pid = null;
        lastMoveEv = null;
        dragging = false;
        const hadApplied = appliedDrag;
        appliedDrag = false;
        clearDragStyles(hadApplied, keepWillChangeForSettle, springBack);
      };
      const finish = (e, cancelled) => {
        if (pid === null || (e && typeof e.pointerId === "number" && pid !== e.pointerId)) return;
        const wasDragging = dragging;
        const dy = Math.max(0, lastY - startY);
        const now = performance.now();
        const vy = wasDragging ? vel.release(dy, startT, now) : 0;
        const shouldClose = wasDragging && !cancelled && (dy >= cachedThreshold || (dy > 40 && vy > 0.45));
        if (wasDragging) skipClickUntil = now + 80;
        if (shouldClose) {
          unbindWin();
          cancelFrame();
          pid = null;
          lastMoveEv = null;
          dragging = false;
          appliedDrag = false;
          dismissWithSlideOut(vy, dy, cachedH);
          return;
        }
        resetDrag(wasDragging, wasDragging && !shouldClose);
      };
      cancelers.push(() => {
        if (pid !== null || dragging || appliedDrag || drawerEl.classList?.contains("is-dragging")) {
          resetDrag(false, false);
        }
      });
      let tStartX = 0, tStartY = 0, tTracking = false;
      zone.addEventListener("touchstart", (e) => {
        tTracking = false;
        if (dismissing || !isSheetMode() || !isOpenFn() || !e.touches || e.touches.length !== 1) return;
        if (e.target?.closest?.("button:not(.sd-handle):not(.np-handle), a, input, textarea, select, [popover]")) return;
        tStartX = e.touches[0].clientX;
        tStartY = e.touches[0].clientY;
        tTracking = true;
      }, { passive: true });
      zone.addEventListener("touchmove", (e) => {
        if (!tTracking || dismissing || !isSheetMode() || !isOpenFn() || !e.touches || e.touches.length !== 1) return;
        const dy = e.touches[0].clientY - tStartY;
        const dx = e.touches[0].clientX - tStartX;
        // Block CriOS / Safari native pull-to-refresh on the very first downward drag frame.
        if (dy > 0 && Math.abs(dy) >= Math.abs(dx) && e.cancelable) {
          e.preventDefault();
        }
      }, { passive: false });
      zone.addEventListener("touchend", () => { tTracking = false; }, { passive: true });
      zone.addEventListener("touchcancel", () => { tTracking = false; }, { passive: true });
      zone.addEventListener("pointerdown", (e) => {
        if (dismissing || !isSheetMode() || !isOpenFn()) return;
        if (e.pointerType === "mouse" && e.button !== 0) return;
        if (e.target.closest("button:not(.sd-handle):not(.np-handle), a, input, textarea, select, [popover]")) return;
        cancelFrame();
        clearSpringBack();
        pid = e.pointerId;
        lastMoveEv = null;
        startY = lastY = e.clientY;
        startX = e.clientX;
        startT = performance.now();
        vel.reset(startY, startT);
        dragging = false;
        appliedDrag = false;
        pendingDy = 0;
        // Cache layout height once on pointerdown: zero layout reads during pointermove or release.
        const m = computeMetrics();
        cachedH = m.h;
        cachedFadeDist = m.fadeDist;
        cachedThreshold = m.threshold;
        bindWin();
      });
      zone.addEventListener("pointermove", onMove);
      zone.addEventListener("pointerup", (e) => finish(e, false));
      zone.addEventListener("pointercancel", (e) => finish(e, true));
      zone.addEventListener("lostpointercapture", (e) => {
        if (pid === null || (e && typeof e.pointerId === "number" && pid !== e.pointerId)) return;
        // Capture dropped mid-drag (e.g. iOS Safari edge/home-bar gesture hijack without pointerup):
        // never leave .is-dragging or an invisible opacity:0 scrim blocking #v-collie.
        finish(e, false);
      });
    }

    for (const area of scrollAreas) {
      if (!area) continue;
      let state = "idle"; // "idle" | "armed" | "dragging" | "rejected"
      let startX = 0, startY = 0, startT = 0, dragOriginY = 0, lastY = 0;
      let appliedDrag = false, pendingDy = 0, rafId = 0;
      let cachedH = 600, cachedFadeDist = 300, cachedThreshold = 96;
      let trackedScrollers = [];
      let winBound = false;
      const vel = createVel();
      const cancelFrame = () => {
        if (rafId && typeof cancelAnimationFrame === "function") cancelAnimationFrame(rafId);
        rafId = 0;
      };
      const flushTouchFrame = () => {
        rafId = 0;
        if (state !== "dragging") return;
        const first = !appliedDrag;
        if (first) appliedDrag = true;
        applyDragStyles(first, pendingDy, cachedFadeDist);
      };
      const scheduleTouchFrame = () => {
        if (rafId) return;
        if (typeof requestAnimationFrame === "function") {
          rafId = requestAnimationFrame(flushTouchFrame);
        } else {
          flushTouchFrame();
        }
      };
      const onTouchAbort = () => {
        if (state === "dragging" || appliedDrag) resetTouchDrag(false, false);
        else { unbindTouchWin(); state = "idle"; trackedScrollers = []; }
      };
      const onTouchVisChange = () => {
        if (document.hidden) onTouchAbort();
      };
      const unbindTouchWin = () => {
        if (!winBound) return;
        winBound = false;
        window.removeEventListener?.("blur", onTouchAbort);
        document.removeEventListener?.("visibilitychange", onTouchVisChange);
      };
      const bindTouchWin = () => {
        if (winBound) return;
        winBound = true;
        window.addEventListener?.("blur", onTouchAbort);
        document.addEventListener?.("visibilitychange", onTouchVisChange);
      };
      const resetTouchDrag = (keepWillChangeForSettle = false, springBack = false) => {
        unbindTouchWin();
        cancelFrame();
        state = "idle";
        trackedScrollers = [];
        const hadApplied = appliedDrag;
        appliedDrag = false;
        pendingDy = 0;
        clearDragStyles(hadApplied, keepWillChangeForSettle, springBack);
      };
      const rejectTouch = () => {
        unbindTouchWin();
        cancelFrame();
        state = "rejected";
        trackedScrollers = [];
      };
      const collectScrollAncestors = (target) => {
        const list = [];
        let cur = target;
        let sawArea = false;
        for (let depth = 0; cur && depth < 24; depth++) {
          if (typeof cur.scrollTop === "number") {
            if (cur.scrollTop > 0.5) return null;
            list.push(cur);
          }
          if (cur === area) { sawArea = true; break; }
          cur = cur.parentElement;
        }
        if (!sawArea && typeof area.scrollTop === "number") {
          if (area.scrollTop > 0.5) return null;
          list.push(area);
        }
        return list;
      };
      cancelers.push(() => {
        if (state === "armed" || state === "dragging" || appliedDrag) {
          resetTouchDrag(false, false);
        } else {
          state = "idle";
          trackedScrollers = [];
        }
      });
      area.addEventListener("touchstart", (e) => {
        if (state === "dragging" || appliedDrag) resetTouchDrag(false, false);
        state = "idle";
        trackedScrollers = [];
        if (dismissing || !isSheetMode() || !isOpenFn()) return;
        if (!e.touches || e.touches.length !== 1 || e._collieSheetPullClaimed) return;
        const tgt = e.target;
        if (isInsideDirectZone(tgt)) return;
        if (typeof opt.canPullContent === "function" && !opt.canPullContent(tgt)) return;
        if (tgt?.closest?.(ignoreContentSel)) return;
        if (hasActiveTextSelection()) return;
        const scrollers = collectScrollAncestors(tgt);
        if (!scrollers) return;
        const m = computeMetrics();
        cachedH = m.h;
        cachedFadeDist = m.fadeDist;
        cachedThreshold = m.threshold;
        const t = e.touches[0];
        startX = t.clientX;
        startY = lastY = dragOriginY = t.clientY;
        startT = performance.now();
        vel.reset(startY, startT);
        pendingDy = 0;
        appliedDrag = false;
        trackedScrollers = scrollers;
        state = "armed";
        bindTouchWin();
      }, { passive: true });
      area.addEventListener("touchmove", (e) => {
        if (state !== "armed" && state !== "dragging") return;
        if (!e.touches || e.touches.length !== 1) {
          if (state === "dragging") resetTouchDrag(true, true);
          else rejectTouch();
          return;
        }
        const t = e.touches[0];
        const cx = t.clientX, cy = t.clientY;
        const dx = cx - startX, dy = cy - startY;
        const absDx = Math.abs(dx), absDy = Math.abs(dy);
        const now = performance.now();
        if (state === "armed") {
          if (dy < -3) { rejectTouch(); return; }
          if (absDx > 5 && absDy <= absDx * AXIS_RATIO) { rejectTouch(); return; }
          for (let i = 0; i < trackedScrollers.length; i++) {
            if (trackedScrollers[i].scrollTop > 0.5) { rejectTouch(); return; }
          }
          if (dy <= 3) return;
          if (absDy <= absDx * AXIS_RATIO) {
            if (absDx > 4) rejectTouch();
            return;
          }
          if ((now - startT) > LONG_PRESS_MS || hasActiveTextSelection()) {
            rejectTouch();
            return;
          }
          if (e.cancelable) e.preventDefault();
          if (stopTouchProp) e.stopPropagation();
          if (dy < 8) return;
          state = "dragging";
          trackedScrollers = [];
          dragOriginY = startY + 8;
          lastY = cy;
          vel.reset(dragOriginY, startT);
          vel.sample(cy, now);
          e._collieSheetPullClaimed = true;
          pendingDy = Math.max(0, cy - dragOriginY);
          scheduleTouchFrame();
          return;
        }
        if (e.cancelable) e.preventDefault();
        if (stopTouchProp) e.stopPropagation();
        e._collieSheetPullClaimed = true;
        lastY = cy;
        vel.sample(cy, now);
        pendingDy = Math.max(0, cy - dragOriginY);
        scheduleTouchFrame();
      }, { passive: false });
      const finishTouch = (cancelled) => {
        if (state !== "armed" && state !== "dragging") {
          state = "idle";
          trackedScrollers = [];
          return;
        }
        const wasDragging = state === "dragging";
        const moved = Math.max(0, lastY - dragOriginY);
        const now = performance.now();
        const vy = wasDragging ? vel.release(moved, startT, now) : 0;
        const shouldClose = wasDragging && !cancelled && (moved >= cachedThreshold || (moved > 36 && vy > 0.45));
        if (wasDragging) skipClickUntil = now + 140;
        if (shouldClose) {
          unbindTouchWin();
          cancelFrame();
          state = "idle";
          trackedScrollers = [];
          appliedDrag = false;
          pendingDy = 0;
          dismissWithSlideOut(vy, moved, cachedH);
          return;
        }
        resetTouchDrag(wasDragging, wasDragging && !shouldClose);
      };
      area.addEventListener("touchend", () => finishTouch(false), { passive: true });
      area.addEventListener("touchcancel", () => finishTouch(true), { passive: true });
    }

    // 3) Right-sliding touch drawers (761-1000px + pointer: coarse): horizontal right-swipe dismiss (pure translate3d(dx, 0, 0)).
    const allowRightSwipe = opt.allowRightSwipe !== undefined ? !!opt.allowRightSwipe : (!isDialog && !opt.isSheetMode);
    if (allowRightSwipe) {
      const isRightSwipeMode = () => isOverlaySidebarViewport() && isCoarsePrimary();
      let rState = "idle"; // "idle" | "armed" | "dragging" | "rejected"
      let rStartX = 0, rStartY = 0, rStartT = 0, rOriginX = 0, rLastX = 0;
      let rApplied = false, rPendingDx = 0, rRafId = 0;
      let rTotalW = 460, rFadeDist = 280, rThreshold = 96;
      let rTrackedHScrollers = [];
      let rWinBound = false;
      const rVel = createVel();
      const cancelRFrame = () => {
        if (rRafId && typeof cancelAnimationFrame === "function") cancelAnimationFrame(rRafId);
        rRafId = 0;
      };
      const applyRightDragStyles = (firstFrame, offset) => {
        if (firstFrame) {
          clearSpringBack();
          clearMobileSheetOpen(drawerEl);
          clearMobileSheetSwap(drawerEl);
          promoteSheetWillChange(drawerEl, "transform", 0);
          drawerEl.classList.add("is-dragging");
          if (scrimEl) {
            clearMobileSheetOpen(scrimEl);
            promoteSheetWillChange(scrimEl, "opacity", 0);
            scrimEl.classList.add("is-dragging");
          }
        }
        drawerEl.style.transform = `translate3d(${offset}px, 0, 0)`;
        const ratio = Math.min(1, offset / rFadeDist);
        const alpha = Math.max(0, 1 - ratio);
        if (scrimEl) scrimEl.style.opacity = String(alpha);
      };
      const flushRFrame = () => {
        rRafId = 0;
        if (rState !== "dragging") return;
        const first = !rApplied;
        if (first) rApplied = true;
        applyRightDragStyles(first, rPendingDx);
      };
      const scheduleRFrame = () => {
        if (rRafId) return;
        if (typeof requestAnimationFrame === "function") rRafId = requestAnimationFrame(flushRFrame);
        else flushRFrame();
      };
      const onRAbort = () => {
        if (rState === "dragging" || rApplied) resetRightDrag(false, false);
        else { unbindRWin(); rState = "idle"; rTrackedHScrollers = []; }
      };
      const onRVisChange = () => { if (document.hidden) onRAbort(); };
      const unbindRWin = () => {
        if (!rWinBound) return;
        rWinBound = false;
        window.removeEventListener?.("blur", onRAbort);
        document.removeEventListener?.("visibilitychange", onRVisChange);
      };
      const bindRWin = () => {
        if (rWinBound) return;
        rWinBound = true;
        window.addEventListener?.("blur", onRAbort);
        document.addEventListener?.("visibilitychange", onRVisChange);
      };
      const resetRightDrag = (keepWillChangeForSettle = false, springBack = false) => {
        unbindRWin();
        cancelRFrame();
        rState = "idle";
        rTrackedHScrollers = [];
        const hadApplied = rApplied;
        rApplied = false;
        rPendingDx = 0;
        clearDragStyles(hadApplied, keepWillChangeForSettle, springBack);
      };
      const rejectRight = () => {
        unbindRWin();
        cancelRFrame();
        rState = "rejected";
        rTrackedHScrollers = [];
      };
      const collectHScrollAncestors = (target) => {
        const list = [];
        let cur = target;
        for (let depth = 0; cur && depth < 24; depth++) {
          if (typeof cur.scrollLeft === "number") {
            if (cur.scrollLeft > 0.5) return null;
            list.push(cur);
          }
          if (cur === drawerEl) break;
          cur = cur.parentElement;
        }
        return list;
      };
      cancelers.push(() => {
        if (rState === "armed" || rState === "dragging" || rApplied) {
          resetRightDrag(false, false);
        } else {
          rState = "idle";
          rTrackedHScrollers = [];
        }
      });
      drawerEl.addEventListener("touchstart", (e) => {
        if (rState === "dragging" || rApplied) resetRightDrag(false, false);
        rState = "idle";
        rTrackedHScrollers = [];
        if (dismissing || !isRightSwipeMode() || !isOpenFn()) return;
        if (!e.touches || e.touches.length !== 1 || e._collieSheetPullClaimed) return;
        const tgt = e.target;
        if (tgt?.closest?.(ignoreContentSel)) return;
        if (hasActiveTextSelection()) return;
        const hScrollers = collectHScrollAncestors(tgt);
        if (!hScrollers) return;
        const w = drawerEl.offsetWidth || 460;
        rTotalW = w;
        rFadeDist = Math.max(200, w * 0.6);
        rThreshold = Math.min(110, Math.max(72, w * 0.24));
        const t = e.touches[0];
        rStartX = rLastX = rOriginX = t.clientX;
        rStartY = t.clientY;
        rStartT = performance.now();
        rVel.reset(rStartX, rStartT);
        rPendingDx = 0;
        rApplied = false;
        rTrackedHScrollers = hScrollers;
        rState = "armed";
        bindRWin();
      }, { passive: true });
      drawerEl.addEventListener("touchmove", (e) => {
        if (rState !== "armed" && rState !== "dragging") return;
        if (!e.touches || e.touches.length !== 1) {
          if (rState === "dragging") resetRightDrag(true, true);
          else rejectRight();
          return;
        }
        const t = e.touches[0];
        const cx = t.clientX, cy = t.clientY;
        const dx = cx - rStartX, dy = cy - rStartY;
        const absDx = Math.abs(dx), absDy = Math.abs(dy);
        const now = performance.now();
        if (rState === "armed") {
          if (dx < -3) { rejectRight(); return; }
          if (absDy > 5 && absDx <= absDy * AXIS_RATIO) { rejectRight(); return; }
          for (let i = 0; i < rTrackedHScrollers.length; i++) {
            if (rTrackedHScrollers[i].scrollLeft > 0.5) { rejectRight(); return; }
          }
          if (dx <= 3) return;
          if (absDx <= absDy * AXIS_RATIO) {
            if (absDy > 4) rejectRight();
            return;
          }
          if ((now - rStartT) > LONG_PRESS_MS || hasActiveTextSelection()) {
            rejectRight();
            return;
          }
          if (e.cancelable) e.preventDefault();
          if (dx < 8) return;
          rState = "dragging";
          rTrackedHScrollers = [];
          rOriginX = rStartX + 8;
          rLastX = cx;
          rVel.reset(rOriginX, rStartT);
          rVel.sample(cx, now);
          e._collieSheetPullClaimed = true;
          rPendingDx = Math.max(0, cx - rOriginX);
          scheduleRFrame();
          return;
        }
        if (e.cancelable) e.preventDefault();
        e._collieSheetPullClaimed = true;
        rLastX = cx;
        rVel.sample(cx, now);
        rPendingDx = Math.max(0, cx - rOriginX);
        scheduleRFrame();
      }, { passive: false });
      const finishRightTouch = (cancelled) => {
        if (rState !== "armed" && rState !== "dragging") {
          rState = "idle";
          rTrackedHScrollers = [];
          return;
        }
        const wasDragging = rState === "dragging";
        const moved = Math.max(0, rLastX - rOriginX);
        const now = performance.now();
        const vx = wasDragging ? rVel.release(moved, rStartT, now) : 0;
        const shouldClose = wasDragging && !cancelled && (moved >= rThreshold || (moved > 36 && vx > 0.45));
        if (wasDragging) skipClickUntil = now + 140;
        if (shouldClose) {
          unbindRWin();
          cancelRFrame();
          rState = "idle";
          rTrackedHScrollers = [];
          rApplied = false;
          rPendingDx = 0;
          dismissWithSlideOut(vx, moved, rTotalW);
          return;
        }
        resetRightDrag(wasDragging, wasDragging && !shouldClose);
      };
      drawerEl.addEventListener("touchend", () => finishRightTouch(false), { passive: true });
      drawerEl.addEventListener("touchcancel", () => finishRightTouch(true), { passive: true });
    }
  }
  bindDrawerSheetDrag(
    pane,
    fileScrim,
    [$("#fv-handle"), pane?.querySelector(".fv-head")],
    () => !!pane && !pane.hidden,
    () => {
      DrawerShell.clearNotesOverlay();
      closeFilePane({ dismissAll: true });
    },
    { scrollAreas: [$("#fv-body")] },
  );

  // ───────────────────────────── Desktop & iPad landscape docked sidebar + tablet portrait (761-1000px) GPU overlay
  let sideCollapsed = !!store.get("sideCollapsed", false);
  let sideOverlayOpen = false, lastSideOverlayMode = null, _sideGlideRAF = 0, _sideGlideFallbackTimer = 0, _sideGlideCleanup = null, _sideGlideGen = 0;
  function syncSideToggleAria(collapsed) {
    for (const tb of [$("#side-toggle-btn"), $("#side-collapse-btn"), $("#side-expand-btn")]) {
      if (!tb) continue;
      tb.setAttribute("aria-pressed", collapsed ? "true" : "false");
      tb.setAttribute("aria-expanded", collapsed ? "false" : "true");
    }
    if (typeof syncCollieHeadTasksTrigger === "function") syncCollieHeadTasksTrigger();
  }
  function isTopbarSidebarCollapsed() {
    if (narrow()) return false;
    if (isOverlaySidebarViewport()) return !sideOverlayOpen;
    return !!sideCollapsed;
  }
  function expandSidebarToWorkers(opts = {}) {
    const lg = $("#live-group");
    if (lg && !lg.open) {
      lg.open = true;
      store.set("liveGroupOpen", true);
    }
    setSideCollapsed(false);
    const sideScrollEl = $(".side-scroll");
    if (sideScrollEl) sideScrollEl.scrollTop = 0;
    else lg?.scrollIntoView?.({ block: "nearest" });
    const liveListEl = $("#live-list");
    const focusTarget = opts.fromKeyboard
      ? (liveListEl?.querySelector?.("a.item, button") || lg?.querySelector?.("summary") || liveListEl)
      : (liveListEl || lg);
    focusTarget?.focus?.({ preventScroll: true });
  }
  function setSideOverlayOpen(next, opts = {}) {
    const appEl = $("#app"), sf = $("#side-full") || $(".side .side-full");
    const ov = isOverlaySidebarViewport(), want = ov && !!next;
    if (!appEl) return;
    sideOverlayOpen = want;
    if (sf) {
      if (ov && !want && opts.restoreFocus && sf.contains?.(document.activeElement)) $("#side-expand-btn")?.focus?.({ preventScroll: true });
      const shouldInert = ov && !want;
      sf.inert = shouldInert;
      if (!shouldInert) sf.removeAttribute?.("inert");
      const setA = (k, v) => (v == null ? sf.removeAttribute?.(k) : sf.setAttribute?.(k, v));
      setA("aria-hidden", shouldInert ? "true" : null);
      setA("role", ov && want ? "dialog" : null);
      setA("aria-modal", ov && want ? "true" : null);
      setA("aria-label", ov && want ? tx("side.primaryNav", "主导航") : null);
    }
    appEl.classList.toggle("side-overlay-open", want);
    if (want && booted && !document.hidden) setTimeout(() => { if (booted && !document.hidden && sideOverlayOpen) loadExternal({ minIntervalMs: 12000 }); }, 0);
    if (!want && typeof closeSidePluginsPop === "function") closeSidePluginsPop();
    if (!want && typeof closeHubSwitchPop === "function") closeHubSwitchPop();
    if (ov) syncSideToggleAria(!want);
  }
  function isDockedSidebarStaleLocked(appEl) {
    if (!appEl || isOverlaySidebarViewport()) return false;
    const sf = $("#side-full") || $(".side .side-full");
    const sideEl = $(".side");
    return !!(
      sideOverlayOpen
      || appEl.classList.contains("side-overlay-open")
      || sf?.inert
      || sf?.hasAttribute?.("inert")
      || sf?.getAttribute?.("aria-hidden") === "true"
      || sf?.getAttribute?.("role") === "dialog"
      || (!_sideGlideCleanup && !_drawerGlideState && (sideEl?.classList?.contains("is-side-closing") || appEl.classList.contains("is-side-closing") || appEl.classList.contains("is-side-opening")))
    );
  }
  let _lastScrimNarrow = null;
  function syncDrawerScrimsForViewport(opts = {}) {
    const appEl = $("#app");
    if (!appEl) return;
    const isNowNarrow = narrow();
    const crossed760 = _lastScrimNarrow !== null && _lastScrimNarrow !== isNowNarrow;
    _lastScrimNarrow = isNowNarrow;
    if (crossed760) {
      for (const el of [pane, $("#thread-drawer"), $("#worker-drawer"), $("#notes-pane")]) {
        if (el && typeof el._cancelSheetDrag === "function") el._cancelSheetDrag();
      }
    }
    const desktopMode = isDesktopDrawerViewport();
    const forceHeal = !!opts.force;
    const pairs = [
      [fileScrim, pane, "has-file", false],
      [$("#thread-scrim"), $("#thread-drawer"), "has-thread", !!activeThreadRoot],
      [$("#worker-scrim"), $("#worker-drawer"), "has-worker", !!activeWorkerKey],
    ];
    for (const [sc, dr, cls, isActive] of pairs) {
      const open = appEl.classList.contains(cls);
      const isClosing = !!(
        dr && (
          dr._sdHideTimer
          || dr.classList?.contains("is-closing")
          || dr.classList?.contains("is-sheet-closing")
          || (_drawerGlideState?.kind === "close" && _drawerGlideState?.drawerEl === dr)
        )
      );
      if (!open && !isActive && dr && (forceHeal || !isClosing)) {
        if (dr._sdHideTimer) {
          clearTimeout(dr._sdHideTimer);
          dr._sdHideTimer = 0;
        }
        if (!dr.hidden || dr.classList?.contains("is-dragging") || dr.classList?.contains("is-sheet-opening") || dr.classList?.contains("is-sheet-prep") || dr.classList?.contains("is-sheet-closing") || dr.style?.transform) {
          resetDrawerMotion(dr);
          dr.hidden = true;
          if ("inert" in dr) dr.inert = true;
          dr.setAttribute?.("aria-hidden", "true");
        }
      }
      if (!sc) continue;
      if (desktopMode) {
        if (!sc.hidden) sc.hidden = true;
        sc.classList?.remove("is-dragging", "is-scrim-prep", "is-scrim-opening", "is-scrim-closing", "is-scrim-hold", "is-drag-dismissing");
        clearSheetDismissMotion(sc);
        if (sc.style?.opacity) sc.style.opacity = "";
      } else if (open) {
        if (sc.hidden) sc.hidden = false;
      } else if (!dr || dr.hidden || forceHeal) {
        clearMobileSheetOpen(sc);
        clearSheetWillChange(sc);
        sc.classList?.remove("is-dragging", "is-scrim-closing", "is-scrim-hold", "is-drag-dismissing");
        clearSheetDismissMotion(sc);
        if (sc.style?.opacity) sc.style.opacity = "";
        if (!sc.hidden) sc.hidden = true;
      }
    }
    const colEl = $("#v-collie");
    const npEl = $("#notes-pane");
    const nsEl = $("#notes-scrim");
    if (npEl && !colEl?.classList?.contains("has-notes") && npEl.classList?.contains("is-hidden")) {
      if (npEl.classList?.contains("is-dragging") || npEl.classList?.contains("is-drag-dismissing") || npEl.style?.transform) {
        npEl._cancelSheetDrag?.();
        npEl.classList.remove("is-dragging", "is-drag-dismissing");
        clearSheetDismissMotion(npEl);
        npEl.style.transform = "";
      }
      if (nsEl && (nsEl.classList?.contains("is-dragging") || nsEl.classList?.contains("is-drag-dismissing") || nsEl.style?.opacity)) {
        nsEl.classList.remove("is-dragging", "is-drag-dismissing");
        clearSheetDismissMotion(nsEl);
        nsEl.style.opacity = "";
      }
    }
    const wdDr = $("#worker-drawer");
    const stalePops = [...(wdDr?.hidden ? [$("#wd-more-menu"), $("#wd-topic-menu")] : []), ...($("#thread-drawer")?.hidden ? [$("#td-topic-switch-pop")] : [])];
    for (const wdPop of stalePops) {
      if (wdPop && (wdPop.matches?.(":popover-open") || wdPop.classList?.contains("is-open"))) {
        try {
          releasePopoverClosePin(wdPop);
          wdPop._skipClosePin = true;
          wdPop.hidePopover?.();
        } catch {}
        finally {
          wdPop._skipClosePin = false;
          wdPop.classList?.remove("is-open");
        }
      }
    }
    if (view === "collie" && colEl && !document.hidden) {
      if ("inert" in colEl && colEl.inert) colEl.inert = false;
      if (colEl.hidden || colEl.classList?.contains("is-parked")) setCollieParked(false);
    }
  }
  function ensureDockedSidebarInteractive() {
    const appEl = $("#app");
    if (!appEl || !isDockedSidebarStaleLocked(appEl)) return;
    syncSideOverlayMode();
  }
  function syncSideOverlayMode() {
    const appEl = $("#app");
    if (!appEl) return;
    const nextOv = isOverlaySidebarViewport();
    const modeChanged = lastSideOverlayMode !== null && lastSideOverlayMode !== nextOv;
    lastSideOverlayMode = nextOv;
    if (nextOv) {
      finishSideGlide(true);
      setSideOverlayOpen(sideOverlayOpen, { immediate: true });
    } else {
      if (isDockedSidebarStaleLocked(appEl)) {
        setSideOverlayOpen(false, { immediate: true });
        if (!_sideGlideCleanup) {
          $(".side")?.classList?.remove("is-side-closing");
          appEl.classList.remove("is-side-closing", "is-side-opening");
          appEl.style?.removeProperty?.("--side-anim-w");
        }
      }
      syncSideToggleAria(sideCollapsed);
    }
    syncDrawerScrimsForViewport();
    if (view === "collie") syncNotebookVisibility({ immediate: true });
    if (modeChanged && view === "collie") {
      syncCollieTopHeight();
      reanchorCollieOnViewportChange(true);
    }
  }
  function finishSideGlide(snap = true) {
    if (_sideGlideRAF && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(_sideGlideRAF);
      _sideGlideRAF = 0;
    }
    if (_sideGlideFallbackTimer) {
      clearTimeout(_sideGlideFallbackTimer);
      _sideGlideFallbackTimer = 0;
    }
    const fn = _sideGlideCleanup;
    _sideGlideCleanup = null;
    if (fn) fn(snap);
  }
  function setSideCollapsed(next, opts = {}) {
    const want = !!next;
    const appEl = $("#app");
    const sideEl = $(".side");
    const col = $("#v-collie");
    if (!appEl) return;
    if (isOverlaySidebarViewport() && !opts.skipPersist) {
      setSideOverlayOpen(!want, opts);
      return;
    }
    const isManualDesktopSideToggle = !opts.fromNotebook && !opts.skipPersist && !isOverlaySidebarViewport();
    const wideDrawerActive = view === "collie" && isAnyRightDrawerOpen() && isWideNotesViewport();
    const hadLeftDockedNotes = isLeftDockedNotesOpen(col);
    if (!opts.fromNotebook && (!want || !opts.skipPersist)) {
      sidebarAutoCollapsedByNotes = false;
    }
    if (isManualDesktopSideToggle && wideDrawerActive && !want) {
      setDrawerLeftSlot("sidebar");
    }
    const prevCollapsed = appEl.classList.contains("side-collapsed");
    sideCollapsed = want;
    if (!opts.skipPersist) store.set("sideCollapsed", want);
    if (!isOverlaySidebarViewport()) {
      syncSideToggleAria(want);
    }
    if (prevCollapsed === want && !opts.force) return;
    if (!want && !opts.skipPersist && booted && !document.hidden) setTimeout(() => { if (booted && !document.hidden && !sideCollapsed) loadExternal({ minIntervalMs: 12000 }); }, 0);
    if (typeof closeSidePluginsPop === "function") closeSidePluginsPop();
    if (typeof closeHubSwitchPop === "function") closeHubSwitchPop();

    finishSideGlide(true);
    finishDrawerGlide(true);
    const glideGen = ++_sideGlideGen;
    const reduced = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
    const canGlide = !opts.immediate && !reduced && innerWidth > 1000 && !isOverlaySidebarViewport() && typeof requestAnimationFrame === "function" && !!sideEl;
    const measuredSideW = (canGlide && want) ? sideEl?.getBoundingClientRect?.().width : 0;
    const sideW = (typeof measuredSideW === "number" && measuredSideW > SIDE_RAIL_W + 40 && measuredSideW <= 340)
      ? measuredSideW
      : expandedSideW();
    const sc = view === "collie" ? viewScroller("collie") : null;
    const skipDrawerImmediateMeasure = !canGlide && !!opts.fromNotebook && !!opts.fromDrawer && !!opts.deferShift;
    if (isManualDesktopSideToggle && collieLayoutLock) cancelCollieLayoutLock();
    const lockSnap = !skipDrawerImmediateMeasure && sc && sc.clientHeight > 0 && !collieInitialAnchor && !activeJump
      ? ((!isManualDesktopSideToggle && collieLayoutLock?.snap) || captureColliePos(sc, { pinScreen: true }))
      : null;
    const willHideLeftNotes = isManualDesktopSideToggle && wideDrawerActive && !want && (notesOpen || hadLeftDockedNotes) && typeof _onSideExpandCloseNotebook === "function";
    const willRecallLeftNotes = isManualDesktopSideToggle && wideDrawerActive && want && typeof _canRecallLeftNotes === "function" && _canRecallLeftNotes() && typeof _onSideCollapseRecallNotebook === "function";
    const nextLeftNotesDocked = !!(want && (willRecallLeftNotes || opts.leftNotesDock));
    const rightDrawerOpen = isAnyRightDrawerOpen() && isDesktopDrawerViewport();
    const fromDrawerW = rightDrawerOpen ? (_lastDrawerW || drawerDefaultW(want ? sideW : SIDE_RAIL_W)) : 0;
    const toDrawerW = rightDrawerOpen ? (want ? fromDrawerW : unifiedDrawerW(sideW)) : 0;
    const drawerW = fromDrawerW;
    const hasNotes = view === "collie" && !drawerW && isWideNotesViewport() && !!col?.classList?.contains("has-notes");
    // Compute pre/post notes shift mathematically from known sideW / SIDE_RAIL_W (zero offsetWidth reflow).
    const prevNotesShift = hasNotes ? computeCollieShiftPx(280, want ? sideW : SIDE_RAIL_W) : 0;
    const nextNotesShift = hasNotes ? computeCollieShiftPx(280, want ? SIDE_RAIL_W : sideW) : 0;

    if (!canGlide) {
      appEl.classList.toggle("side-collapsed", want);
      document.body?.classList?.toggle("side-collapsed", want);
      if (willHideLeftNotes) {
        _onSideExpandCloseNotebook({ immediate: true, exitDx: SIDE_RAIL_W - sideW, skipScrollAnchor: true });
      } else if (willRecallLeftNotes) {
        _onSideCollapseRecallNotebook({ immediate: true, skipScrollAnchor: true });
      }
      if (pane && !pane.hidden && isDesktopDrawerViewport()) { setFileW(unifiedDrawerW()); syncFileWidenUI(); }
      if (activeThreadRoot) applyThreadWidth();
      if (activeWorkerKey) applyWorkerWidth();
      if (view === "collie") {
        if (skipDrawerImmediateMeasure) {
          if (toastHost?.children?.length > 0) syncToastTopOffset(toastHost);
        } else {
          syncCollieTopHeight();
          if (lockSnap) {
            applyColliePos(sc, lockSnap);
            syncCollieResizeBaseline();
          }
        }
      }
      if (hasNotes) _collieShiftCur = nextNotesShift;
      if (_parkedSuperRows.length && !opts.fromNotebook) flushParkedSuperRows();
      return;
    }

    const measuredAppW = appEl?.getBoundingClientRect?.().width;
    const layoutW = (typeof measuredAppW === "number" && measuredAppW >= 320 && Math.abs(measuredAppW - innerWidth) <= 64)
      ? measuredAppW
      : innerWidth;
    const gutter = scrollerGutterW(sc);
    const colW = currentColW();
    const sideFromMainW = Math.max(320, layoutW - (want ? sideW : SIDE_RAIL_W) - fromDrawerW);
    const sideToMainW = Math.max(320, layoutW - (want ? SIDE_RAIL_W : sideW) - toDrawerW);
    const prevDock = hadLeftDockedNotes ? leftNotesDockFootprint(sideFromMainW, colW) : 0;
    const nextDock = nextLeftNotesDocked ? leftNotesDockFootprint(sideToMainW, colW) : 0;
    const sideFromAvailW = Math.max(240, sideFromMainW - prevDock);
    const sideToAvailW = Math.max(240, sideToMainW - nextDock);
    const fromTPadMin = hadLeftDockedNotes ? NOTES_GUTTER_MIN : 20;
    const toTPadMin = nextLeftNotesDocked ? NOTES_GUTTER_MIN : 20;
    const fromCPadMin = hadLeftDockedNotes ? 16 : 12;
    const toCPadMin = nextLeftNotesDocked ? 16 : 12;
    const sideColChanges = view === "collie" && !!sc && (
      Math.abs(
        threadMetrics(sideFromAvailW, colW, gutter, fromTPadMin).effColW -
        threadMetrics(sideToAvailW, colW, gutter, toTPadMin).effColW
      ) >= 0.5
    );
    if (sideColChanges) parkOffscreenSuperRows(sc);
    const stageCollieClose = want && view === "collie" && !!sc?.style && !nextLeftNotesDocked;
    const planAExpand = !want && view === "collie" && !!sc?.style;
    const threadEls = view === "collie"
      ? ((stageCollieClose || planAExpand) ? [sc] : [$("#super-thread"), $("#super-working")].filter((e) => e?.style))
      : [];
    const compEl = view === "collie" && $("#super-composer")?.style ? $("#super-composer") : null;
    const activeViewEl = $(".view:not([hidden]):not(.is-parked)") || col;
    const headPushEls = [
      activeViewEl?.querySelector?.(".d-head .d-title"),
    ].filter((e) => e?.style);
    const sideFullEl = sideEl.querySelector?.(".side-full");
    const sideRailEl = sideEl.querySelector?.(".side-rail");
    clearCollieShiftInline();

    let isOpening = false;
    sideEl.style.setProperty("--side-anim-w", sideW + "px");
    if (want) {
      sideEl.classList.add("is-side-closing");
      if (stageCollieClose) {
        appEl.style.setProperty("--side-anim-w", sideW + "px");
        appEl.classList.add("is-side-closing");
      }
    } else {
      isOpening = true;
      appEl.classList.add("is-side-opening");
    }
    appEl.classList.toggle("side-collapsed", want);
    document.body?.classList?.toggle("side-collapsed", want);
    if (willHideLeftNotes) {
      _onSideExpandCloseNotebook({ immediate: false, exitDx: SIDE_RAIL_W - sideW, skipScrollAnchor: true });
    } else if (willRecallLeftNotes) {
      _onSideCollapseRecallNotebook({ immediate: false, skipScrollAnchor: true });
    }
    if (!want && rightDrawerOpen && Math.abs(toDrawerW - fromDrawerW) >= 1) {
      if (pane && !pane.hidden) setFileW(toDrawerW);
      if (activeThreadRoot) setThreadW(toDrawerW);
      if (activeWorkerKey) setWorkerW(toDrawerW);
    }

    const deltaW = Math.max(0, sideW - SIDE_RAIL_W);
    let sideFrom = 0, sideTo = 0, chatFrom = 0, chatTo = 0, compFrom = 0, compTo = 0;
    if (want) {
      sideFrom = 0;
      sideTo = -deltaW;
      const fromM = threadMetrics(sideFromAvailW, colW, gutter, fromTPadMin);
      const toM = threadMetrics(sideToAvailW, colW, gutter, toTPadMin);
      const fromC = composerMetrics(sideFromAvailW, colW, fromCPadMin);
      const toC = composerMetrics(sideToAvailW, colW, toCPadMin);
      if (stageCollieClose) {
        chatFrom = 0;
        chatTo = (SIDE_RAIL_W + toM.padLeft + nextNotesShift) - (sideW + fromM.padLeft + prevNotesShift);
        compFrom = prevNotesShift;
        compTo = (SIDE_RAIL_W + toC.padLeft + nextNotesShift) - (sideW + fromC.padLeft);
      } else {
        chatFrom = (sideW + prevDock + fromM.padLeft + prevNotesShift) - (SIDE_RAIL_W + nextDock + toM.padLeft);
        chatTo = nextNotesShift;
        compFrom = (sideW + prevDock + fromC.padLeft + prevNotesShift) - (SIDE_RAIL_W + nextDock + toC.padLeft);
        compTo = nextNotesShift;
      }
    } else {
      sideFrom = -deltaW;
      sideTo = 0;
      const fromCenter = SIDE_RAIL_W + prevDock + sideFromAvailW / 2 + prevNotesShift;
      const toCenter = sideW + sideToAvailW / 2 + nextNotesShift;
      const expandDelta = fromCenter - toCenter;
      chatFrom = planAExpand ? expandDelta : (nextNotesShift + expandDelta);
      chatTo = planAExpand ? 0 : nextNotesShift;
      compFrom = planAExpand ? expandDelta : (nextNotesShift + expandDelta);
      compTo = planAExpand ? 0 : nextNotesShift;
    }

    const dur = 240;
    let t0 = 0;
    const formatNotesCompTr = (dx) => {
      if (Math.abs(dx) < 0.005) return "translate3d(var(--notes-shift, 0px), 0, 0)";
      const sign = dx >= 0 ? "+" : "-";
      return `translate3d(calc(var(--notes-shift, 0px) ${sign} ${Math.abs(dx).toFixed(2)}px), 0, 0)`;
    };
    const applyFrame = (sx, cx, cpx, prog) => {
      const counterX = (-sx).toFixed(2);
      sideEl.style.transform = `translate3d(${sx.toFixed(2)}px, 0, 0)`;
      if (sideFullEl?.style) {
        sideFullEl.style.transform = `translate3d(${counterX}px, 0, 0)`;
        const fullOp = want ? Math.max(0, 1 - prog * 2.15) : Math.min(1, 0.2 + prog * 1.55);
        sideFullEl.style.opacity = fullOp.toFixed(3);
      }
      if (sideRailEl?.style) {
        sideRailEl.style.transform = `translate3d(${counterX}px, 0, 0)`;
        const railOp = want ? Math.min(1, 0.38 + prog * 1.35) : Math.max(0, 1 - prog * 2.2);
        sideRailEl.style.opacity = railOp.toFixed(3);
      }
      const headOffset = (stageCollieClose || !want) ? sx : Math.max(0, deltaW + sx);
      if (headPushEls.length) {
        const htr = `translate3d(${headOffset.toFixed(2)}px, 0, 0)`;
        for (const el of headPushEls) el.style.transform = htr;
      }
      if (threadEls.length) {
        const ctr = `translate3d(${cx.toFixed(2)}px, 0, 0)`;
        for (const el of threadEls) el.style.transform = ctr;
      }
      if (compEl) {
        compEl.style.transform = (planAExpand && hasNotes)
          ? formatNotesCompTr(cpx)
          : `translate3d(${cpx.toFixed(2)}px, 0, 0)`;
      }
    };
    _sideGlideCleanup = () => {
      // P0-B Stage 1 (sync in final rAF): geometry handoff ONLY — zero extra layout reads or rich DOM flushes.
      sideEl.classList.remove("is-side-closing");
      sideEl.style.transform = "";
      sideEl.style.removeProperty("--side-anim-w");
      if (stageCollieClose) {
        appEl.classList.remove("is-side-closing");
        appEl.style.removeProperty("--side-anim-w");
      }
      if (sideFullEl?.style) { sideFullEl.style.transform = ""; sideFullEl.style.opacity = ""; }
      if (sideRailEl?.style) { sideRailEl.style.transform = ""; sideRailEl.style.opacity = ""; }
      for (const el of headPushEls) el.style.transform = "";
      if (isOpening) appEl.classList.remove("is-side-opening");
      for (const el of threadEls) el.style.transform = "";
      if (compEl) compEl.style.transform = "";
      _collieShiftCur = hasNotes ? nextNotesShift : 0;
      if ((!planAExpand || sideColChanges) && view === "collie" && sc && lockSnap) {
        markProgrammaticScroll(120);
        applyColliePos(sc, lockSnap);
        syncCollieResizeBaseline();
      }
      // P0-B Stage 2 (deferred post-frame + idle, guarded by _sideGlideGen against rapid re-toggles).
      const runDeferredTail = () => {
        if (_sideGlideGen !== glideGen || _sideGlideCleanup) return;
        if (view === "collie") {
          syncCollieTopHeight();
          flushPostGlideRichSync();
          if (sc) {
            scheduleUnparkSuperRows(sc);
            updateSuperJump();
          }
          syncCollieResizeBaseline();
        } else {
          flushPostGlideRichSync();
        }
        if (pane && !pane.hidden && isDesktopDrawerViewport()) { setFileW(unifiedDrawerW()); syncFileWidenUI(); }
        if (activeThreadRoot) applyThreadWidth();
        if (activeWorkerKey) { applyWorkerWidth(); if (curWdMode() === "screen") fitWdTerm(); }
      };
      if (typeof requestAnimationFrame === "function") {
        requestAnimationFrame(() => {
          if (_sideGlideGen !== glideGen || _sideGlideCleanup) return;
          requestAnimationFrame(() => {
            if (_sideGlideGen !== glideGen || _sideGlideCleanup) return;
            deferIdle(runDeferredTail);
          });
        });
      } else {
        deferIdle(runDeferredTail);
      }
    };
    applyFrame(sideFrom, chatFrom, compFrom, 0);
    if ((planAExpand || stageCollieClose || nextLeftNotesDocked || sideColChanges) && sc && lockSnap) {
      markProgrammaticScroll(120);
      applyColliePos(sc, lockSnap);
    }
    let sync = true;
    const step = (now) => {
      if (sync) { finishSideGlide(true); return; }
      if (!t0) t0 = now - 16.67;
      const p = Math.min(1, Math.max(0, (now - t0) / dur));
      if (p >= 1) { finishSideGlide(true); return; }
      const e = easeOutSilk(p);
      applyFrame(
        sideFrom + (sideTo - sideFrom) * e,
        chatFrom + (chatTo - chatFrom) * e,
        compFrom + (compTo - compFrom) * e,
        e,
      );
      _sideGlideRAF = requestAnimationFrame(step);
    };
    _sideGlideRAF = requestAnimationFrame(step);
    sync = false;
    if (_sideGlideCleanup) {
      _sideGlideFallbackTimer = setTimeout(() => finishSideGlide(true), dur + 90);
    }
  }
  // Lightweight state-machine facade for right drawers (file/thread/worker),
  // notes side-card overlay, and desktop/iPad sidebar overlay/collapse transitions.
  // Backing lexical bindings stay live-synced for diagnostics and contract tests.
  function drawerShell() { return DrawerShell; }
  const DrawerShell = {
    isOverlaySidebar() { return isOverlaySidebarViewport(); },
    isDesktopViewport() { return isDesktopDrawerViewport(); },
    isGliding() { return isLayoutGliding(); },
    isAnyRightOpen() { return isAnyRightDrawerOpen(); },
    activeRightKind() {
      return activeThreadRoot ? "thread"
        : activeWorkerKey ? "worker"
        : ($("#app")?.classList?.contains("has-file") ? "file" : "");
    },
    get sidebarOverlayOpen() { return sideOverlayOpen; },
    get sidebarCollapsed() { return sideCollapsed; },
    setSidebarOverlay(open, opts = {}) { setSideOverlayOpen(open, opts); },
    closeSidebarOverlay(opts = {}) { if (sideOverlayOpen) setSideOverlayOpen(false, opts); },
    setSidebarCollapsed(collapsed, opts = {}) { setSideCollapsed(collapsed, opts); },
    toggleSidebar() {
      if (isOverlaySidebarViewport()) setSideOverlayOpen(!sideOverlayOpen);
      else setSideCollapsed(!sideCollapsed);
    },
    syncSidebarMode() { syncSideOverlayMode(); },
    get notesOpen() { return notesOpen; },
    set notesOpen(v) { notesOpen = !!v; },
    get notesOverlay() { return sidePaneOverlay; },
    set notesOverlay(v) { sidePaneOverlay = v || ""; },
    isNotesOpen() { return notesOpen; },
    clearNotesOverlay({ sync = false, immediate = false, force = false } = {}) {
      if (!force && typeof isWideNotesViewport === "function" && isWideNotesViewport()) return false;
      sidePaneOverlay = "";
      if (sync && typeof syncNotebookVisibility === "function") {
        syncNotebookVisibility(immediate ? { immediate: true } : undefined);
      }
      return true;
    },
    setNotesOverlay(tab, { sync = false, immediate = false } = {}) {
      sidePaneOverlay = tab || "";
      if (sync && typeof syncNotebookVisibility === "function") {
        syncNotebookVisibility(immediate ? { immediate: true } : undefined);
      }
    },
    get workerKey() { return activeWorkerKey; },
    get workerPaneId() { return wdPaneId; },
    get workerName() { return wdWorkerName; },
    get workerMode() { return wdMode; },
    isWorkerOpen() { return !!activeWorkerKey; },
    hasLiveWorkerPane() { return !!(activeWorkerKey && wdPaneId); },
    matchesWorker({ worker = "", paneId = "", wsId = "" } = {}) {
      if (!activeWorkerKey || wdArchiveOnly) return false;
      if (worker && (activeWorkerKey === worker || wdWorkerName === worker)) return true;
      if (paneId && (activeWorkerKey === paneId || wdPaneId === paneId)) return true;
      if (wsId && wdPaneId && typeof find === "function" && !find(wdPaneId)) return true;
      return false;
    },
    setWorkerTarget({ key, worker = "", paneId = "", histId = "", archiveOnly = false, fromThread = "", title = "", note = "", mode = "" } = {}) {
      activeWorkerKey = key ?? null;
      wdWorkerName = worker;
      wdArchiveOnly = !!archiveOnly;
      wdPaneId = paneId || "";
      wdHistId = histId;
      wdFromThread = fromThread;
      wdTaskTitle = title;
      wdTaskNote = note;
      wdMode = mode || "chat";
      wdPeekMode = "";
      wdComposerOpen = false;
    },
    setWorkerPaneId(paneId) { if ((wdPaneId = paneId || "") && wdDrawer && !wdDrawer.hidden) restoreUnsent(wdPaneId); },
    clearWorkerTarget() {
      activeWorkerKey = null;
      wdPaneId = "";
      wdWorkerName = "";
      wdHistId = "";
      wdArchiveOnly = false;
      wdFromThread = "";
      wdTaskTitle = "";
      wdTaskNote = "";
      wdMode = "chat";
      wdPeekMode = "";
      wdComposerOpen = false;
    },
    switchWorkerMode(nextM, { apply = true } = {}) {
      if (!nextM) return;
      if (prefs.devMode()) {
        wdPeekMode = "";
        wdMode = nextM;
      } else {
        wdPeekMode = nextM === "screen" ? "screen" : "";
      }
      if (apply) {
        applyWdModeUI();
        openWorkerDrawerStream();
      }
    },
    setWide(next, opts = null) { setUnifiedDrawerWide(next, opts); },
    isMainOverlayBlocked() {
      if (document.hidden) return true;
      if (view !== "collie") return false;
      const desk = isDesktopDrawerViewport();
      const wide = typeof isWideNotesViewport === "function" ? isWideNotesViewport() : true;
      return (!wide && notesOpen) || (!desk && !!(activeThreadRoot || activeWorkerKey || !$("#file-view")?.hidden));
    },
    isMainObscuredForRead(allowSide = false) {
      return view !== "collie" || !!collieLayoutLock || this.isMainOverlayBlocked()
        || (typeof document.hasFocus === "function" && !document.hasFocus())
        || (!allowSide && !!(activeThreadRoot || activeWorkerKey || !$("#file-view")?.hidden));
    },
    dismissOverlaysForJump() {
      if (activeWorkerKey && typeof closeWorkerDrawer === "function") {
        closeWorkerDrawer({ immediate: true });
      }
      if (activeThreadRoot && !isDesktopDrawerViewport() && typeof closeThreadDrawer === "function") {
        closeThreadDrawer({ dismissAll: true, immediate: true });
      }
      if (!isDesktopDrawerViewport() && ($("#app")?.classList?.contains("has-file") || (!!$("#file-view") && !$("#file-view").hidden)) && typeof closeFilePane === "function") {
        closeFilePane({ immediate: true });
      }
      if (notesOpen) {
        this.clearNotesOverlay({ sync: true });
      }
    },
    closeRightDrawersForSwitch() {
      const appEl = $("#app");
      if (appEl?.classList?.contains("has-file")) closeFilePane({ immediate: true, switching: true });
      cancelPendingLazyThreadOpen();
      if (activeThreadRoot) closeThreadDrawer({ immediate: true, rerender: false, switching: true });
      if (activeWorkerKey) closeWorkerDrawer({ immediate: true, switching: true });
    },
    closeAllForRouteLeave() {
      clearDrawerReturnStack({ syncHistory: false });
      cancelPendingLazyThreadOpen();
      if (activeThreadRoot) closeThreadDrawer({ rerender: false, immediate: true });
      if (activeWorkerKey) closeWorkerDrawer({ immediate: true });
    },
    syncBackButtons() { syncDrawerBackButtons(); },
  };
  $("#side-scrim")?.addEventListener("click", () => { DrawerShell.closeSidebarOverlay(); });
  ($("#side-full") || $(".side .side-full"))?.addEventListener("click", (e) => {
    if (sideOverlayOpen && isOverlaySidebarViewport() && e.target?.closest?.("a[href], #nav-peers")) DrawerShell.setSidebarOverlay(false);
  });
  document.addEventListener("click", (e) => {
    if (!e.target?.closest?.("[data-toggle-side]")) return;
    e.preventDefault();
    if (innerWidth <= 760) {
      if (location.hash !== "#/collie") location.hash = "#/collie";
      else if (view !== "collie") route();
    } else DrawerShell.toggleSidebar();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && sideOverlayOpen && !e.isComposing && e.keyCode !== 229) {
      const pop = [$("#quota-popover"), $("#wd-more-menu"), $("#wd-topic-menu"), $("#td-topic-switch-pop")].some((el) => { try { return el?.matches?.(":popover-open") || el?.classList?.contains?.("is-open"); } catch { return false; } });
      if (superSearchOpen || document.querySelector("dialog[open]") || pickOpen || dirCtx || pop) return;
      e.preventDefault(); e.stopImmediatePropagation?.();
      DrawerShell.setSidebarOverlay(false, { restoreFocus: true });
      return;
    }
    if (e.key !== "\\" || !(e.metaKey || e.ctrlKey) || e.altKey || e.shiftKey || innerWidth <= 760 || document.querySelector("dialog[open]")) return;
    e.preventDefault();
    DrawerShell.toggleSidebar();
  }, true);
  const sideOverlayMQLs = [];
  if (typeof matchMedia === "function") {
    for (const q of ["(max-width: 1000px)", "(max-width: 760px)", DESKTOP_DRAWER_MQ, NOTES_WIDE_MQ]) {
      try {
        const mql = matchMedia(q);
        if (!mql) continue;
        sideOverlayMQLs.push(mql);
        if (typeof mql.addEventListener === "function") mql.addEventListener("change", syncSideOverlayMode);
        else if (typeof mql.addListener === "function") mql.addListener(syncSideOverlayMode);
      } catch {}
    }
  }
  let lastSideOverlayResizeW = innerWidth;
  addEventListener("resize", () => {
    if (innerWidth === lastSideOverlayResizeW) return;
    lastSideOverlayResizeW = innerWidth;
    syncSideOverlayMode();
  }, { passive: true });
  if (sideCollapsed) setSideCollapsed(true, { immediate: true, force: true, skipPersist: true });
  syncSideOverlayMode();

