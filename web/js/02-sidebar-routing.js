  // ───────────────────────────── sidebar
  function formatSidebarTodo(todo) {
    if (!todo || typeof todo !== "object") return null;
    const total = Number(todo.total) || 0;
    if (total <= 0) return null;
    const done = Math.max(0, Math.min(total, Number(todo.done) || 0));
    const rawStep = Number(todo.step);
    const step = Number.isFinite(rawStep) && rawStep > 0 ? Math.min(total, rawStep) : done;
    const ratio = step > 0
      ? tx("worker.todoStepRatio", "第{step}/{total}步", { step, total })
      : tx("worker.todoSteps", "{done}/{total} 步", { done, total });
    const cur = String(todo.current || "").trim() || (done >= total ? tx("worker.todoAllDone", "全部步骤已完成") : "");
    const text = cur ? `${ratio} · ${cur}` : ratio;
    const html = cur ? `<span class="sub-todo-ratio">${esc(ratio)}</span> · ${esc(cur)}` : `<span class="sub-todo-ratio">${esc(ratio)}</span>`;
    return { text, html };
  }
  function itemSpec(v, workerThreadMap = null, allEntries = null, opts = null) {
    const isRealAgent = v.is_agent && v.name !== ROUTER;
    const supW = isRealAgent ? findWorkerForAgent(v) : null;
    const effKind = isRealAgent
      ? ((supW?.kind && !KIND_LABEL[supW.kind] && supW.kind !== v.kind) ? supW.kind : (v.kind || supW?.kind || ""))
      : (v.kind || "");
    const where = (state.machines || []).length > 1 ? machineName(v.machine) + " · " : "";
    const named = isRealAgent && !isWorker(v.name) && v.name && !autoName(v.name) && v.topic && v.topic !== v.name ? v.name + " · " : "";
    const engBadge = isRealAgent
      ? renderEngineModelBadge({
        kind: effKind,
        run: resolveWorkerRunTuple(v, supW, null),
        machine: v.machine ?? supW?.machine ?? "",
        omitIcon: true,
        className: "eng-meta-sm",
      })
      : { html: "", text: "", tip: "", engineName: "" };
    const locTail = `${where}${base(tilde(v.cwd))}`;
    const subParts = [engBadge.text, locTail].filter(Boolean);
    const sub = v.name === ROUTER ? tx("side.routerBlockedSub", "Collie 停在一个对话框上")
      : v.is_agent ? `${named}${subParts.join(" · ") || engBadge.engineName || ""}` : where + tilde(v.cwd);
    const label = v.is_agent ? title(v) : v.workspace_label || base(tilde(v.cwd));
    const workerLbl = isRealAgent ? agentLabelOf(v) : "";
    const hasAlias = !!(workerLbl && v.name && workerLbl !== v.name);
    const entries = isRealAgent ? (allEntries || chatEntries()) : null;
    const linked = isRealAgent ? ((workerThreadMap || computeWorkerThreadMap(null, entries)).get(v.name) || null) : null;
    const effStatus = effectiveAgentStatus(v);
    const isTerminalErr = effStatus === "error";
    const isAutoRetrying = effStatus === "retrying";
    const lastErr = isTerminalErr ? effectiveAgentLastError(v, supW) : "";
    const retryCount = isTerminalErr ? effectiveAgentRetryCount(v, supW) : 0;
    const hasStBadge = isTerminalErr;
    const stBadgeText = hasStBadge ? (STATUS_LABEL[effStatus] || effStatus) : "";
    const sum = isRealAgent ? agentTaskSummary(v, supW, linked, entries) : null;
    const sumText = sum && sum.short && !isRedundantWithLabel(sum.short, label) ? sum.short : "";
    const sumFull = sumText ? (sum.full || sumText) : "";
    const nameTip = hasAlias ? `${label} (${v.name})` : label;
    const nmTitle = sumFull ? `${nameTip} — ${sumFull}` : nameTip;
    const todoInfo = (isRealAgent && (effStatus === "working" || isAutoRetrying)) ? formatSidebarTodo(v.todo) : null;
    const tipMeta = isRealAgent ? [engBadge.tip, locTail].filter(Boolean).join(" · ") : sub;
    const isRunningLive = isRealAgent && !(opts && opts.inRecent) && (effStatus === "working" || effStatus === "blocked" || effStatus === "waiting" || effStatus === "starting" || effStatus === "retrying");
    const startedMs = isRunningLive ? liveCreatedMs(v) : 0;
    const ageText = startedMs ? formatCompactElapsed(startedMs) : "";
    const ageTip = startedMs ? tx("side.startedAtTip", "启动于 {time}", { time: fullTime(startedMs) }) : "";
    const endMs = (opts && opts.inRecent) ? (toValidTs(supW?.ended_at) || toValidTs(v.updated) || liveCreatedMs(v)) : 0;
    const timeText = endMs ? formatHHMM24(endMs) : "";
    const timeTip = endMs ? fullTime(endMs) : "";
    const timeIso = endMs ? new Date(endMs).toISOString() : "";
    const baseCardTitle = tipMeta && tipMeta !== sumFull ? `${nmTitle} · ${tipMeta}` : nmTitle;
    const baseCardWithState = lastErr ? `${baseCardTitle} · ${stBadgeText}: ${lastErr}` : todoInfo ? `${baseCardTitle} · ${todoInfo.text}` : baseCardTitle;
    const cardTitle = ageTip ? `${baseCardWithState} · ${ageTip}` : timeTip ? `${baseCardWithState} · ${timeTip}` : baseCardWithState;
    const herd = herdStateOf(v);
    const herdCls = herd ? ` is-${herd}` : "";
    let dotCls = isAutoRetrying ? "dot working" : `dot ${effStatus || ""}`;
    let statusTitle = isTerminalErr && lastErr
      ? `${STATUS_LABEL[effStatus] || effStatus}：${lastErr}`
      : (STATUS_LABEL[isAutoRetrying ? "working" : effStatus] || effStatus);
    let subHtml = null; // when set, the .sub line renders this rich inner HTML
    let subCls = sumText ? "sub item-sum" : "sub";
    let subText = sumText || sub;
    let subTitle = sumFull || (isRealAgent && !sumText ? tipMeta : "");
    if (isTerminalErr) {
      const errCue = retryCount > 0
        ? (retryCount === 1
          ? tx("side.errExhaustedSubOne", "已重试 1 次仍失败，点开查看")
          : tx("side.errExhaustedSub", "已重试 {n} 次仍失败，点开查看", { n: retryCount }))
        : tx("side.errInterruptedSub", "已中断，点开查看");
      subCls = "sub";
      subText = errCue;
      subHtml = `<span class="sub-danger">${esc(errCue)}</span>`;
      subTitle = lastErr || errCue;
    } else if (herd === "blocked") {
      statusTitle = blockedWorkerLabel(v, tx("side.herdBlockedCue", "等你确认"));
      const cue = esc(statusTitle);
      const rest = esc((sumText || sub).replace(/^等待确认[：:]\s*/, ""));
      subHtml = `<span class="sub-attn">${cue}</span> · ${rest}`;
      subCls = "sub item-sum";
    } else if (herd === "unread") {
      dotCls = "dot unread-done";
      statusTitle = tx("side.herdDoneUnreadTip", "刚完工未读");
      const cue = esc(tx("side.herdDoneUnreadCue", "刚完工"));
      subHtml = `<span class="sub-done-cue">${cue}</span> · ${esc(sumText || sub)}`;
      subCls = "sub item-sum";
    } else if (herd === "read-done") {
      dotCls = "dot read-done";
      statusTitle = tx("side.herdReadDoneTip", "已完成 · 已读");
    } else if (todoInfo) {
      subHtml = todoInfo.html;
      subCls = "sub item-sum is-todo";
      subTitle = todoInfo.text;
    } else if (isRealAgent && !sumText && engBadge.html) {
      const lead = named ? esc(named) : "";
      const tail = locTail ? `<span class="eng-sep" aria-hidden="true"> · </span>${esc(locTail)}` : "";
      subHtml = `${lead}${engBadge.html}${tail}`;
    }
    const line2Html = subHtml != null
      ? `<div class="${subCls}"${subTitle ? ` title="${esc(subTitle)}"` : ""}>${subHtml}</div>`
      : subTitle
        ? `<div class="${subCls}" title="${esc(subTitle)}">${esc(subText)}</div>`
        : `<div class="${subCls}">${esc(subText)}</div>`;
    const isCollieWorker = isCollieOwned(v) && v.name !== ROUTER;
    const itemCls = `item${sumText || isTerminalErr || todoInfo ? " has-sum" : ""}${ageText ? " has-age" : ""}${timeText ? " has-time" : ""}${herdCls}`;
    const href = `#/p/${encodeURIComponent(v.pane_id)}`;
    const workerAttr = isCollieWorker ? ` data-side-worker="${esc(v.name)}"` : "";
    const paneAttr = v.pane_id ? ` data-pane-id="${esc(v.pane_id)}"` : "";
    const ageHtml = ageText ? `<span class="item-age" title="${esc(ageTip)}">${esc(ageText)}</span>` : "";
    const timeHtml = !ageHtml && timeText ? `<time class="item-time" datetime="${esc(timeIso)}" title="${esc(timeTip)}">${esc(timeText)}</time>` : "";
    const nameInner = hasStBadge
      ? `<span class="nm" title="${esc(nmTitle)}">${esc(label)}</span><span class="item-st-badge is-${esc(effStatus)}">${esc(stBadgeText)}</span>${timeHtml}`
      : `<span class="nm" title="${esc(nmTitle)}">${esc(label)}</span>${ageHtml}${timeHtml}`;
    const glyphHtml = isRealAgent ? engineGlyph(effKind) : glyph(v);
    const glyphTitle = isRealAgent ? (engBadge.engineName || "") : "";
    const card = `<a class="${itemCls}" href="${href}"${workerAttr}${paneAttr} title="${esc(cardTitle)}">
      <span class="glyph"${glyphTitle ? ` title="${esc(glyphTitle)}"` : ""}>${glyphHtml}</span>
      <span class="body"><div class="name">${nameInner}</div>${line2Html}</span>
      <span class="${dotCls}" title="${esc(statusTitle)}" aria-hidden="true"></span></a>`;
    const html = `<li>${card}</li>`;
    return {
      key: "p:" + (v.pane_id || v.name || ""),
      sig: html,
      html,
      patch: {
        itemCls, href, cardTitle,
        sideWorker: isCollieWorker ? v.name : "",
        paneId: v.pane_id || "",
        isCollieWorker, hasStBadge, stBadgeText, label, nmTitle, sub, sumText, sumFull,
        ageText, ageTip, timeText, timeTip, timeIso,
        subCls, subText, subTitle,
        status: effStatus || "", statusTitle,
        dotCls, subHtml, glyphHtml, glyphTitle,
        linked: null, thTip: "", thAria: "",
        canClose: false, closeWorkerName: "", closeWsId: "", closeTip: "", closeAria: "",
      },
    };
  }
  function itemHTML(v, workerThreadMap = null, allEntries = null) {
    return itemSpec(v, workerThreadMap, allEntries).html;
  }

  // Custom alias first, then hostname; identity/routing always use m.id/m.name.
  const machineDisplay = (m) => (String(m?.alias || "").trim()) || (m?.name || "") || "";
  // Federated machines carry "hub · name" in m.name; local machines prefer alias.
  const machineName = (id) => {
    const m = (state.machines || []).find((x) => x.id === (id || ""));
    if (!m) return id || tx("common.localMachine", "本机");
    return m.hub ? (m.name || id) : (machineDisplay(m) || m.name || id);
  };
  const isCollieOwned = (v) => v.name === ROUTER || isWorker(v.name);

  function formatAutoNavSub(s) {
    const intSum = s?.integrations_summary || {};
    const peerSum = s?.peers_summary || null;
    const plugSum = s?.plugins_summary || null;
    const intErr = Math.max(0, Number(intSum.error) || 0) + Math.max(0, Number(plugSum?.error) || 0);
    const queuedCount = Math.max(0, Number(s?.queued) || 0);
    const peerPendingIn = Math.max(0, Number(peerSum?.pending_incoming) || 0);
    const peerConnected = peerSum && peerSum.enabled !== false && (Number(peerSum.active) || 0) > 0 ? 1 : 0;
    const okCount = Math.max(0, Number(intSum.connected) || 0) + peerConnected + Math.max(0, Number(plugSum?.running) || 0);
    const timersCount = typeof s?.timers_count === "number"
      ? Math.max(0, s.timers_count)
      : (s?.follow?.next ? 1 : 0);
    if (intErr > 0) {
      const text = tx("side.autoErrOnly", "{err} 接入异常", { err: intErr });
      const title = queuedCount > 0
        ? tx("side.autoErrQueuedTip", "{err} 个外部接入异常 · {n} 条消息排队中，点开检查", { err: intErr, n: queuedCount })
        : tx("side.autoErrTip", "{err} 个外部接入异常，点开检查接入状态", { err: intErr });
      return { text, err: true, title };
    }
    const peerText = peerPendingIn > 0
      ? tx("side.autoPeerReqOnly", "{n} 条狗友申请", { n: peerPendingIn })
      : "";
    const tipParts = [];
    if (okCount > 0) tipParts.push(tx("side.autoTipConnected", "已连通 {n} 项", { n: okCount }));
    if (timersCount > 0) tipParts.push(tx("side.autoTipTimers", "{n} 个定时", { n: timersCount }));
    const summaryTip = tipParts.join(" · ");
    if (queuedCount > 0) {
      const queuedSub = peerText || summaryTip;
      const title = queuedSub
        ? tx("side.autoQueuedTipSub", "自动化 · {n} 条消息排队中 · {sub}", { n: queuedCount, sub: queuedSub })
        : tx("side.autoQueuedTip", "自动化 · {n} 条消息排队中", { n: queuedCount });
      return { text: tx("side.autoQueued", "排队 {n}", { n: queuedCount }), err: false, queued: true, title };
    }
    if (peerPendingIn > 0) {
      return { text: peerText, err: false, title: tx("side.autoPeerReqTip", "收到 {n} 条狗友申请，点击去审批", { n: peerPendingIn }) };
    }
    const idleDetail = summaryTip || tx("side.autoTipIdle", "管理记忆、定时与接入");
    return { text: "", err: false, title: tx("side.autoTip", "自动化 · {text}", { text: idleDetail }) };
  }

  const RECENT_PLAN_A_N = 3;
  // "" for shells/router; else error|blocked|running|unread|read-done.
  // Auto-retrying workers stay calm ("running") in the sidebar until retries
  // exhaust and escalate into terminal "error".
  function herdStateOf(v) {
    if (!v || !v.is_agent || v.name === ROUTER) return "";
    const st = effectiveAgentStatus(v);
    if (st === "error") return "error";
    if (st === "blocked") return "blocked";
    if (st === "done") return "unread";
    if (st === "idle" || st === "gone") return "read-done";
    return "running";
  }

  let sideRenderedOnce = false;
  let _lastAppBadgeCount = -1;
  function syncDocTitleAndBadge(pendingCount, blockedCount) {
    const needYou = Math.max(0, (Number(pendingCount) || 0) + (Number(blockedCount) || 0));
    const baseDocTitle = window.__collieDemo ? tx("demo.title", "Collie 演示") : tx("app.title", "Collie");
    const wantDocTitle = needYou > 0 ? `(${needYou}) ${baseDocTitle}` : baseDocTitle;
    if (view !== "file" && document.title !== wantDocTitle) document.title = wantDocTitle;
    if (!window.__collieDemo && needYou !== _lastAppBadgeCount) {
      _lastAppBadgeCount = needYou;
      try {
        if (needYou > 0 && typeof navigator.setAppBadge === "function") {
          Promise.resolve(navigator.setAppBadge(needYou)).catch(() => {});
        } else if (needYou === 0 && typeof navigator.clearAppBadge === "function") {
          Promise.resolve(navigator.clearAppBadge()).catch(() => {});
        }
      } catch {}
    }
  }
  function syncNavPendingBadge(allEntries = null, blockedCount = null) {
    const pend = activePending();
    const bCount = blockedCount === null ? (state.agents || []).filter(isAgentPendingAskVisible).length : Math.max(0, Number(blockedCount) || 0);
    const totalPending = pend.length + bCount;
    syncDocTitleAndBadge(totalPending, 0);
    if (typeof syncNotebookPendingIndicators === "function") syncNotebookPendingIndicators(totalPending, bCount);
    const unreadCount = totalPending === 0 && view !== "collie" ? computeUnreadInfo(allEntries || chatEntries()).count : 0;
    const np = $("#nav-pending");
    if (!np) return;
    if (totalPending > 0) {
      np.hidden = false;
      np.classList.add("attn");
      np.classList.remove("unread");
      setText(np, totalPending > 99 ? "99+" : String(totalPending));
      const lbl = tx("side.pendingCount", "{n} 条待拍板", { n: totalPending });
      if (np.title !== lbl) { np.title = lbl; np.setAttribute("aria-label", lbl); }
    } else if (unreadCount > 0) {
      np.hidden = false;
      np.classList.remove("attn");
      np.classList.add("unread");
      setText(np, unreadCount > 99 ? "99+" : String(unreadCount));
      const lbl = tx("side.unreadCount", "{n} 条未读", { n: unreadCount });
      if (np.title !== lbl) { np.title = lbl; np.setAttribute("aria-label", lbl); }
    } else {
      np.hidden = true;
      np.classList.add("attn");
      np.classList.remove("unread");
      setText(np, "");
      if (np.title !== "") { np.title = ""; np.removeAttribute?.("aria-label"); }
    }
    const railCollieDot = $("#rail-collie-dot");
    if (railCollieDot) railCollieDot.hidden = !(totalPending > 0 || unreadCount > 0);
  }
  // Toggle active classes + unread badge in place without rebuilding list DOM.
  function syncSideActive(opts = {}) {
    const syncNavAct = (el, on) => {
      if (!el) return;
      if (el.classList?.contains?.("active") !== on) el.classList?.toggle?.("active", on);
      if (on) {
        if (el.getAttribute?.("aria-current") !== "page") el.setAttribute?.("aria-current", "page");
      } else if (!el.hasAttribute || el.hasAttribute("aria-current")) {
        el.removeAttribute?.("aria-current");
      }
    };
    syncNavAct($("#nav-collie"), view === "collie");
    syncNavAct($("#nav-auto"), view === "auto");
    syncNavAct($("#nav-devices"), view === "devices");
    syncNavAct($("#nav-prefs"), view === "prefs");
    syncNavAct($("#rail-collie"), view === "collie");
    syncNavAct($("#rail-auto"), view === "auto");
    syncNavAct($("#rail-devices"), view === "devices");
    syncNavAct($("#rail-prefs"), view === "prefs");
    const wantHref = view === "pane" && current
      ? "#/p/" + encodeURIComponent(current)
      : view === "ext" && extCur
        ? (extCur.startsWith("h:") ? "#/h/" + encodeURIComponent(extCur.slice(2)) : "#/x/" + encodeURIComponent(extCur))
        : "";
    const wantWorker = activeWorkerKey && view !== "pane" && view !== "ext" ? activeWorkerKey : "";
    let foundTarget = !wantHref;
    const sideEl = $(".side");
    if (sideEl && typeof sideEl.querySelectorAll === "function") {
      sideEl.querySelectorAll("a.item.active").forEach((a) => {
        const matchHref = !!(wantHref && a.getAttribute("href") === wantHref);
        const matchWorker = !!(wantWorker && (a.dataset.sideWorker === wantWorker || a.dataset.paneId === wantWorker));
        if (!matchHref && !matchWorker) a.classList.remove("active");
        else if (matchHref) foundTarget = true;
      });
      if (wantHref && !foundTarget) {
        const hit = sideEl.querySelector(`a.item[href="${CSS.escape(wantHref)}"]`);
        if (hit) {
          hit.classList.add("active");
          foundTarget = true;
        }
      }
      if (wantWorker) {
        const escW = CSS.escape(wantWorker);
        sideEl.querySelectorAll(`a.item[data-side-worker="${escW}"], a.item[data-pane-id="${escW}"]`).forEach((a) => {
          a.classList.add("active");
        });
      }
      sideEl.querySelectorAll(".sr-agent").forEach((b) => {
        const match = !!(
          (wantWorker && (b.dataset.railWorker === wantWorker || b.dataset.railPane === wantWorker)) ||
          (wantHref && b.getAttribute("href") === wantHref)
        );
        b.classList.toggle("active", match);
      });
      const wantThread = view === "collie" && activeThreadRoot ? activeThreadRoot : "";
      sideEl.querySelectorAll(".item-th-btn.active").forEach((b) => {
        if (!wantThread || b.dataset.agentThread !== wantThread) {
          b.classList.remove("active");
          b.setAttribute("aria-expanded", "false");
        }
      });
      if (wantThread) {
        sideEl.querySelectorAll(`.item-th-btn[data-agent-thread="${CSS.escape(wantThread)}"]`).forEach((b) => {
          b.classList.add("active");
          b.setAttribute("aria-expanded", "true");
        });
      }
    }
    if (!opts.skipBadge) syncNavPendingBadge(opts.allEntries || null);
    syncAnimPowerState();
    return foundTarget;
  }
  // ───────────────────────────── quick hub switcher
  let _hubSwitchSig = "", _hubSwitchPopTrigger = null, _hubSwitchPendingClose = null, _hubSwitchInFlight = null;
  let _hubSwitchPopWired = false, _hubSwitchTriggersWired = false;

  function parseSafeHubUrl(raw) {
    const s = String(raw || "").trim();
    if (!s) return "";
    let u;
    try { u = new URL(s); } catch { return ""; }
    if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.hostname || u.username || u.password) return "";
    const p = (u.pathname || "").replace(/\/+$/, "");
    return u.origin + (p && p !== "/" ? p : "");
  }
  function localHubMachine() {
    const ms = Array.isArray(localState?.machines) ? localState.machines : [];
    return ms.find((m) => m && m.local) || ms[0] || null;
  }
  function currentHubDisplayName() {
    const m = localHubMachine();
    return String(m?.alias || "").trim() || String(m?.name || "").trim() || String(location?.hostname || "").trim() || tx("common.localMachine", "本机");
  }
  function currentHubOnline() { return !offlineBootPending && !$("#conn")?.classList?.contains?.("off"); }
  function formatHubPwaShortName(alias) {
    const a = String(alias || "").replace(/[\x00-\x1f\x7f]/g, "").trim();
    if (!a || a.toLowerCase() === "collie") return "Collie";
    const low = a.toLowerCase();
    const full = (low.startsWith("collie · ") || low.startsWith("collie·") || low.startsWith("collie - ")) ? a : `Collie · ${a}`;
    const cs = Array.from(full);
    return cs.length <= 16 ? full : cs.slice(0, 15).join("").replace(/[ ·-]+$/, "") + "…";
  }
  function syncHubPwaMetaTitle() {
    const meta = document.querySelector?.('meta[name="apple-mobile-web-app-title"]');
    if (!meta) return;
    const next = formatHubPwaShortName(localHubMachine()?.alias || "");
    if (meta.getAttribute?.("content") !== next) meta.setAttribute?.("content", next);
  }
  function hubSwitchExtSVG() { return `<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M9.5 3.5h3v3M7 9l5.5-5.5M12.5 9.2v2.3a1 1 0 0 1-1 1h-7a1 1 0 0 1-1-1v-7a1 1 0 0 1 1-1h2.3"/></svg>`; }
  function isHubSwitchPopOpen(pop = $("#hub-switch-pop")) { return isPopoverOpen(pop); }
  function setHubPopOpen(pop, open) {
    if (!pop) return;
    const fn = open ? "showPopover" : "hidePopover";
    if (hasNativePopover && typeof pop[fn] === "function") {
      try { if (open !== isPopoverOpen(pop)) pop[fn](); return; } catch {}
    }
    pop.classList?.toggle(":popover-open", open);
  }
  function syncHubSwitchTriggerAria(open) {
    for (const btn of [$("#hub-switch-btn"), $("#rail-hub-btn")]) btn?.setAttribute("aria-expanded", open && btn === _hubSwitchPopTrigger ? "true" : "false");
  }
  function closeHubSwitchPop({ restoreFocus = false } = {}) {
    const prev = _hubSwitchPopTrigger;
    _hubSwitchPendingClose = null;
    setHubPopOpen($("#hub-switch-pop"), false);
    _hubSwitchPopTrigger = null;
    syncHubSwitchTriggerAria(false);
    if (restoreFocus && prev?.isConnected) { try { prev.focus({ preventScroll: true }); } catch { try { prev.focus(); } catch {} } }
  }
  function renderHubSwitchPopBody() {
    const pop = $("#hub-switch-pop");
    if (!pop) return;
    const curName = currentHubDisplayName(), curOn = currentHubOnline();
    const curUrl = parseSafeHubUrl(location?.origin) || String(location?.host || "");
    const extSvg = hubSwitchExtSVG(), chkSvg = `<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M3.5 8.5 6.5 11.5 12.5 4.8"/></svg>`;
    const curRow = `<li class="hsp-item is-cur"><button type="button" class="hsp-row" data-hub-current="1" aria-current="true"><span class="dot ${curOn ? "online" : "offline"}" aria-hidden="true"></span><span class="hsp-meta"><span class="hsp-name-line"><span class="hsp-name">${esc(curName)}</span></span>${curUrl ? `<span class="hsp-url">${esc(curUrl)}</span>` : ""}</span><span class="hsp-chk" aria-hidden="true">${chkSvg}</span></button></li>`;
    const otherRows = hubs.map((h) => {
      const on = !!remote.get(h.key)?.online, safeUrl = parseSafeHubUrl(h.url);
      const dispName = String(h.name || "").trim() || safeUrl || String(h.url || "");
      if (!safeUrl) return `<li class="hsp-item is-off"><button type="button" class="hsp-row" disabled><span class="dot offline" aria-hidden="true"></span><span class="hsp-meta"><span class="hsp-name-line"><span class="hsp-name">${esc(dispName)}</span><span class="hsp-tag">${esc(tx("hub.invalidUrl", "链接无效"))}</span></span></span></button></li>`;
      const openTip = tx("hub.openAria", "切换到 {name}", { name: dispName }), newTabTip = tx("hub.openNewTabAria", "新标签打开 {name}", { name: dispName });
      return `<li class="hsp-item${on ? "" : " is-off"}"><a class="hsp-row" href="${esc(safeUrl)}" data-hub-switch="${esc(h.key)}" title="${esc(openTip)}" aria-label="${esc(openTip)}"><span class="dot ${on ? "online" : "offline"}" aria-hidden="true"></span><span class="hsp-meta"><span class="hsp-name-line"><span class="hsp-name">${esc(dispName)}</span>${on ? "" : `<span class="hsp-tag">${esc(tx("dev.offline", "离线"))}</span>`}</span><span class="hsp-url">${esc(safeUrl)}</span></span></a><a class="hsp-ext" href="${esc(safeUrl)}" target="_blank" rel="noopener noreferrer" data-hub-switch="${esc(h.key)}" data-hub-newtab="1" title="${esc(newTabTip)}" aria-label="${esc(newTabTip)}">${extSvg}</a></li>`;
    }).join("");
    pop.innerHTML = `<div class="hsp-head"><span>${esc(tx("hub.switchTitle", "切换 Hub"))}</span><span class="hsp-count">${esc(tx("hub.count", "{n} 台", { n: 1 + hubs.length }))}</span></div><ul class="hsp-list" role="list">${curRow}${otherRows}</ul><div class="hsp-foot"><a class="hsp-manage" id="hsp-manage-link" href="#/devices"><span>${esc(tx("hub.manage", "管理 Hub"))}</span><span class="hsp-manage-chev" aria-hidden="true">›</span></a></div>`;
  }
  function positionHubSwitchPop(pop, trig) {
    if (!pop?.style) return;
    const s = pop.style;
    s.top = s.bottom = s.left = s.right = s.width = s.maxHeight = "";
    const vv = window.visualViewport;
    const vw = vv?.width > 0 ? vv.width : (innerWidth > 0 ? innerWidth : 1280);
    const vh = vv?.height > 0 ? vv.height : (innerHeight > 0 ? innerHeight : 800);
    const vtop = vv?.offsetTop > 0 ? vv.offsetTop : 0;
    const vbot = vtop + vh;
    const layH = innerHeight > 0 ? innerHeight : vbot;
    const r = trig?.getBoundingClientRect?.(), hasRect = !!(r && (r.width > 0 || r.height > 0));
    const clampH = (a) => `${Math.max(120, Math.min(380, Math.round(a)))}px`;
    if (narrow()) {
      s.left = "12px";
      s.width = `${Math.round(Math.max(200, vw - 24))}px`;
      const availAbove = hasRect ? (r.top - vtop) : 56;
      const above = hasRect && (vbot - r.bottom - 14 < 160) && availAbove >= vh * 0.55;
      const top = hasRect ? Math.max(Math.round(vtop + 10), Math.round(r.bottom + 6)) : Math.round(vtop + 56);
      if (above) { s.bottom = `${Math.max(12, Math.round(layH - r.top + 6))}px`; s.maxHeight = clampH(availAbove - 16); }
      else { s.top = `${top}px`; s.maxHeight = clampH(vbot - top - 12); }
      return;
    }
    const popW = Math.min(256, vw - 24);
    let left = 12, top = Math.round(vtop + 52);
    if (hasRect) {
      const isRail = trig?.id === "rail-hub-btn";
      const rail = isRail ? trig.closest?.(".side-rail, .side")?.getBoundingClientRect?.() : null;
      const anchorR = rail?.width > 0 && rail.right >= r.right ? rail.right : r.right;
      left = isRail && anchorR + 8 + popW <= vw - 12
        ? Math.round(anchorR + 8)
        : Math.max(10, Math.min(vw - popW - 10, Math.round(isRail ? r.left : r.right - popW)));
      top = Math.max(Math.round(vtop + 10), Math.min(Math.round(vbot - 148), Math.round(isRail ? r.top - 4 : r.bottom + 6)));
    }
    s.width = `${Math.round(popW)}px`; s.left = `${left}px`; s.top = `${top}px`; s.maxHeight = clampH(vbot - top - 12);
  }
  function navHub(win, url, replace = false) {
    const loc = (win || window).location;
    if (!loc) return;
    try {
      if (replace && typeof loc.replace === "function") loc.replace(url);
      else if (typeof loc.assign === "function") loc.assign(url);
      else loc.href = url;
    } catch { try { loc.href = url; } catch {} }
  }
  async function mintHubPairUrl(hub, safeUrl) {
    const tok = String(hub?.token || "").trim();
    if (!tok) return { url: safeUrl, paired: false, reason: "no-token" };
    if (location?.protocol === "https:" && safeUrl.startsWith("http://")) return { url: safeUrl, paired: false, reason: "mixed-content" };
    const t = timeoutSignal(3500);
    try {
      const res = await fetch(safeUrl + "/api/pair/new", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Authorization": "Bearer " + tok },
        credentials: "omit",
        body: JSON.stringify({ kind: "browser" }),
        signal: t.signal,
      });
      if (!res?.ok) return { url: safeUrl, paired: false, reason: "http-" + (res?.status || 0) };
      const code = String((await res.json().catch(() => null))?.code || "").trim();
      if (!/^[A-Za-z0-9_-]{4,64}$/.test(code)) return { url: safeUrl, paired: false, reason: "bad-code" };
      return { url: `${safeUrl}/?pair=${encodeURIComponent(code)}`, paired: true, code };
    } catch { return { url: safeUrl, paired: false, reason: "network" }; }
    finally { t.clear(); }
  }
  async function switchToHub(hub, { newTab = false, event = null, nativeLink = false } = {}) {
    const safeUrl = parseSafeHubUrl(hub?.url);
    if (!safeUrl) { event?.preventDefault?.(); toast(tx("hub.invalidUrl", "链接无效"), "attn"); return { ok: false, reason: "invalid-url", url: "" }; }
    const dispName = String(hub?.name || "").trim() || safeUrl, tok = String(hub?.token || "").trim();
    let sameOrigin = false;
    try { sameOrigin = new URL(safeUrl).origin === location?.origin; } catch {}
    closeHubSwitchPop();
    try { drawerShell().closeSidebarOverlay(); } catch {}
    if (sameOrigin || !tok) {
      if (!sameOrigin) toast(tx("hub.noTokenFallback", "未保存自动免登凭据，已直接打开 {name}", { name: dispName }), "attn");
      const mode = sameOrigin ? (nativeLink && newTab ? "native-direct" : "direct") : (nativeLink && newTab ? "no-token-native" : "no-token-fallback");
      if (nativeLink && newTab) return { ok: true, mode, url: safeUrl };
      event?.preventDefault?.();
      if (newTab) { try { window.open(safeUrl, "_blank", "noopener,noreferrer"); } catch {} } else navHub(window, safeUrl);
      return { ok: true, mode, url: safeUrl };
    }
    event?.preventDefault?.();
    const key = String(hub?.key || safeUrl) + (newTab ? ":tab" : ":cur");
    if (_hubSwitchInFlight === key) return { ok: false, reason: "in-flight", url: safeUrl };
    _hubSwitchInFlight = key;
    // Synchronously reserve blank tab during user gesture to avoid Safari/WebKit popup blocking.
    let reservedWin = null;
    if (newTab) {
      try { reservedWin = window.open("about:blank", "_blank"); } catch {}
      if (reservedWin) try { reservedWin.opener = null; } catch {}
    }
    try {
      const minted = await mintHubPairUrl(hub, safeUrl);
      if (!minted.paired) toast(tx("hub.pairFallback", "未能自动免登，已直接打开 {name}", { name: dispName }), "attn");
      if (newTab) {
        if (reservedWin && !reservedWin.closed) {
          try { reservedWin.opener = null; } catch {}
          navHub(reservedWin, minted.url, true);
          return { ok: true, mode: minted.paired ? "pair-newtab" : "fallback-newtab", url: minted.url };
        }
        if (!reservedWin) {
          toast(tx("hub.popupBlocked", "新标签页被拦截，正在当前页打开 {name}", { name: dispName }), "attn");
          navHub(window, minted.url);
          return { ok: true, mode: "popup-blocked-fallback", url: minted.url };
        }
        return { ok: false, reason: "tab-closed", url: minted.url };
      }
      navHub(window, minted.url);
      return { ok: true, mode: minted.paired ? "pair" : "fallback", url: minted.url };
    } finally { if (_hubSwitchInFlight === key) _hubSwitchInFlight = null; }
  }
  function handleHubSwitchClick(ev, linkEl) {
    if (!linkEl) return null;
    if (ev && (ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey || (typeof ev.button === "number" && ev.button !== 0))) {
      closeHubSwitchPop();
      return null;
    }
    const hub = hubs.find((h) => h && h.key === (linkEl.dataset?.hubSwitch || "")) || null;
    if (!hub) { ev?.preventDefault?.(); closeHubSwitchPop(); return null; }
    return switchToHub(hub, { newTab: linkEl.dataset?.hubNewtab === "1" || linkEl.getAttribute?.("target") === "_blank", event: ev, nativeLink: true });
  }
  function wireHubSwitchPop() {
    const pop = $("#hub-switch-pop");
    if (_hubSwitchPopWired || !pop) return;
    _hubSwitchPopWired = true;
    pop.addEventListener("toggle", (ev) => { const open = ev.newState === "open"; syncHubSwitchTriggerAria(open); if (!open) _hubSwitchPopTrigger = null; });
    pop.addEventListener("click", (ev) => {
      if (ev.target?.closest?.("#hsp-manage-link")) {
        closeHubSwitchPop();
        try { drawerShell().closeSidebarOverlay(); } catch {}
        if (location.hash === "#/devices") { ev.preventDefault?.(); if (view === "devices") openDevices(); else route(); if (narrow()) document.body?.classList?.add("show-main"); }
        return;
      }
      if (ev.target?.closest?.("[data-hub-current]")) { closeHubSwitchPop(); return; }
      const link = ev.target?.closest?.("a[data-hub-switch]");
      if (link) handleHubSwitchClick(ev, link);
    });
    pop.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape") { ev.preventDefault(); ev.stopPropagation(); closeHubSwitchPop({ restoreFocus: true }); return; }
      if (ev.key === "Tab") { closeHubSwitchPop(); return; }
      if (ev.key === "ArrowDown" || ev.key === "ArrowUp" || ev.key === "Home" || ev.key === "End") {
        const items = [...(pop.querySelectorAll?.(".hsp-row:not([disabled]), .hsp-ext, #hsp-manage-link") || [])];
        if (!items.length) return;
        const cur = items.indexOf(document.activeElement);
        const next = ev.key === "Home" ? 0 : ev.key === "End" ? items.length - 1 : cur < 0 ? 0 : (cur + (ev.key === "ArrowUp" ? -1 : 1) + items.length) % items.length;
        ev.preventDefault(); ev.stopPropagation();
        items[next]?.focus?.({ preventScroll: true });
      }
    });
    document.addEventListener("pointerup", (ev) => { if (_hubSwitchPendingClose && ev.target !== _hubSwitchPendingClose && !_hubSwitchPendingClose.contains?.(ev.target)) _hubSwitchPendingClose = null; });
    if (!hasNativePopover) {
      document.addEventListener("keydown", (ev) => { if (ev.key === "Escape" && isHubSwitchPopOpen(pop)) closeHubSwitchPop({ restoreFocus: true }); });
      document.addEventListener("click", (ev) => {
        if (!isHubSwitchPopOpen(pop) || pop.contains?.(ev.target) || (_hubSwitchPopTrigger && (ev.target === _hubSwitchPopTrigger || _hubSwitchPopTrigger.contains?.(ev.target)))) return;
        closeHubSwitchPop();
      });
    }
    const repositionHubSwitch = () => {
      if (!isHubSwitchPopOpen(pop)) return;
      const trig = _hubSwitchPopTrigger, r = trig?.getBoundingClientRect?.();
      if (!trig?.isConnected || !r || !(r.width > 0 || r.height > 0)) closeHubSwitchPop(); else positionHubSwitchPop(pop, trig);
    };
    window.addEventListener("resize", repositionHubSwitch);
    window.visualViewport?.addEventListener("resize", repositionHubSwitch);
    window.visualViewport?.addEventListener("scroll", repositionHubSwitch);
  }
  function openHubSwitchPop(triggerEl, { fromPointer = false } = {}) {
    if (!hubs.length) { closeHubSwitchPop(); return; }
    const pop = $("#hub-switch-pop");
    if (!pop || !triggerEl) return;
    wireHubSwitchPop();
    renderHubSwitchPopBody();
    _hubSwitchPopTrigger = triggerEl;
    positionHubSwitchPop(pop, triggerEl);
    setHubPopOpen(pop, true);
    syncHubSwitchTriggerAria(true);
    if (!fromPointer) pop.querySelector?.(".hsp-row:not([disabled])")?.focus?.({ preventScroll: true });
  }
  function wireHubSwitchTriggers() {
    const btns = [$("#hub-switch-btn"), $("#rail-hub-btn")].filter(Boolean);
    if (_hubSwitchTriggersWired || !btns.length) return;
    _hubSwitchTriggersWired = true;
    window.addEventListener("collie:lang", () => { renderHubSwitcher(); });
    for (const btn of btns) {
      btn.addEventListener("pointerdown", (ev) => {
        if (ev.isPrimary === false || (ev.pointerType === "mouse" && ev.button !== 0)) return;
        _hubSwitchPendingClose = isHubSwitchPopOpen() && _hubSwitchPopTrigger === btn ? btn : null;
      });
      btn.addEventListener("keydown", (ev) => { if (ev.key === "Enter" || ev.key === " ") _hubSwitchPendingClose = null; });
      btn.addEventListener("click", (ev) => {
        ev.stopPropagation();
        const wasPending = _hubSwitchPendingClose === btn;
        _hubSwitchPendingClose = null;
        if (wasPending || (isHubSwitchPopOpen() && _hubSwitchPopTrigger === btn)) closeHubSwitchPop();
        else openHubSwitchPop(btn, { fromPointer: ev.detail > 0 });
      });
    }
  }
  function renderHubSwitcher() {
    syncHubPwaMetaTitle();
    const btn = $("#hub-switch-btn"), railBtn = $("#rail-hub-btn");
    if (!btn && !railBtn) return;
    wireHubSwitchTriggers();
    const lang = window.CollieI18n?.getLang?.() || document.documentElement?.dataset?.lang || "";
    const curName = currentHubDisplayName(), curOn = currentHubOnline();
    const sig = `${lang}|${curName}|${curOn ? 1 : 0}|${hubs.map((h) => `${h.key}\0${h.name}\0${h.url}\0${remote.get(h.key)?.online ? 1 : 0}`).join("\x1f")}`;
    if (sig === _hubSwitchSig) return;
    _hubSwitchSig = sig;
    if (!hubs.length) { if (btn) btn.hidden = true; if (railBtn) railBtn.hidden = true; closeHubSwitchPop(); return; }
    const tip = tx("hub.switchBtnTitle", "切换 Hub（当前：{name}）", { name: curName }), st = curOn ? "online" : "offline";
    for (const [el, dot, cls] of [[btn, $("#hub-switch-dot"), `dot ${st}`], [railBtn, $("#rail-hub-dot"), `sr-hub-dot ${st}`]]) {
      if (!el) continue;
      el.hidden = false;
      if (dot && dot.className !== cls) dot.className = cls;
      if (el.title !== tip) { el.title = tip; el.setAttribute("aria-label", tip); }
    }
    const lbl = $("#hub-switch-lbl");
    if (btn && lbl) setText(lbl, curName);
    if (isHubSwitchPopOpen()) renderHubSwitchPopBody();
  }

  function renderSide() {
    sideRenderedOnce = true;
    const allEntries = chatEntries();
    const wtMap = computeWorkerThreadMap(null, allEntries);
    // Plan A: blocked rows pin to top of #live-list inside renderSessions().

    const machines = (state.machines || [{ id: "", name: tx("common.localMachine", "本机"), local: true, online: state.ok }]);
    const multi = machines.length > 1;

    renderSessions(wtMap, allEntries);
    patchKeyedList($("#shells"), (state.shells || []).map((s) => itemSpec(s, wtMap, allEntries)), 1);
    setText($("#shell-count"), (state.shells || []).length || "");
    $("#shell-group").hidden = false;

    const hydratingLocalState = !state.ok && !state.error && !!$(".side-scroll")?.classList?.contains("is-side-hydrating");
    const online = hydratingLocalState ? 1 : machines.filter((m) => m.local ? state.ok : m.online).length;
    setConnDotState(online > 0);
    const devStatusLong = !online
      ? tx("side.herdrUnavailable", "herdr 不可用")
      : multi
        ? tx("side.machinesOnline", "{online}/{total} 台电脑在线", { online, total: machines.length })
        : (state.agents.length ? tx("side.localOnlineAgents", "本机在线 · {n} 个 agent", { n: state.agents.length }) : tx("side.localOnline", "本机在线"));
    const devLabel = !online
      ? tx("side.devOffline", "离线")
      : multi
        ? tx("side.devNOnline", "{n} 在线", { n: online })
        : tx("side.devLocalOnline", "本机在线");
    setText($("#herdr-dev-noun"), tx("side.devNoun", "设备"));
    setText($("#herdr-dev-cnt"), devLabel);
    const herdrStatusEl = $("#herdr-status");
    if (herdrStatusEl && !state.ok && state.error) herdrStatusEl.title = state.error;
    const devTip = !state.ok && state.error ? tx("side.devTip", "设备与连接 · {text}", { text: state.error }) : tx("side.devTip", "设备与连接 · {text}", { text: devStatusLong });
    for (const el of [$("#nav-devices"), $("#rail-devices")]) {
      if (el && el.title !== devTip) el.title = devTip;
    }

    const r = sup.router || {};
    const active = sup.workers.filter((w) => !w.ended);
    const running = active.filter(workerBusy).length;
    const navStText = r.turn_kind === "background" && (r.status === "working" || r.status === "waiting" || r.status === "starting")
      ? tx("collie.head.background", "后台处理中")
      : collieStatus(r.status);
    syncNavCollieLabel();
    setText($("#nav-collie-sub"), navStText + (running ? tx("side.runningTasks", " · {n} 个任务在跑", { n: running }) : active.length ? tx("side.dispatchedTasks", " · 派出 {n} 个", { n: active.length }) : ""));
    const intErr = Math.max(0, Number(sup.integrations_summary?.error) || 0) + Math.max(0, Number(sup.plugins_summary?.error) || 0);
    const autoSub = formatAutoNavSub(sup);
    const autoSubEl = $("#nav-auto-sub");
    const hasAutoSub = !!autoSub.text;
    if (autoSubEl) {
      setText(autoSubEl, autoSub.text);
      if (autoSubEl.hidden !== !hasAutoSub) autoSubEl.hidden = !hasAutoSub;
      const subTitle = hasAutoSub ? autoSub.title : "";
      if (autoSubEl.title !== subTitle) autoSubEl.title = subTitle;
      const isErr = !!autoSub.err, isQueued = !!autoSub.queued;
      if (autoSubEl.classList.contains("is-err") !== isErr) autoSubEl.classList.toggle("is-err", isErr);
      if (autoSubEl.classList.contains("is-queued") !== isQueued) autoSubEl.classList.toggle("is-queued", isQueued);
      if (autoSubEl.classList.contains("follow")) autoSubEl.classList.remove("follow");
    }
    const autoRightEl = autoSubEl?.closest?.(".nav-auto-right") || $(".nav-auto-right");
    if (autoRightEl && autoRightEl.hidden !== !hasAutoSub) autoRightEl.hidden = !hasAutoSub;
    const autoTip = autoSub.title || tx("side.autoTitle", "自动化 · 接入与定时");
    for (const el of [$("#nav-auto"), $("#rail-auto")]) {
      if (el && el.title !== autoTip) el.title = autoTip;
    }
    const dotCls = "dot " + collieDot(r.status);
    if ($("#nav-collie-dot").className !== dotCls) $("#nav-collie-dot").className = dotCls;
    syncNavPendingBadge(allEntries);
    // Keep #nav-int-err hidden: error count lives once in #nav-auto-sub to avoid duplicate digits (#t23443).
    const nie = $("#nav-int-err");
    if (nie) {
      if (!nie.hidden) nie.hidden = true;
      setText(nie, "");
      if (nie.title) nie.title = "";
    }
    const hasAutoDot = intErr > 0 || (sup.queued || 0) > 0;
    const navAutoDot = $("#nav-auto-dot");
    if (navAutoDot && navAutoDot.hidden !== !hasAutoDot) navAutoDot.hidden = !hasAutoDot;
    const railAutoDot = $("#rail-auto-dot");
    if (railAutoDot && railAutoDot.hidden !== !hasAutoDot) railAutoDot.hidden = !hasAutoDot;
    const peerPending = Number(sup.peers_summary?.pending_incoming) || 0;
    const peerActive = Number(sup.peers_summary?.active) || 0;
    const peerTip = peerPending > 0 ? tx("side.palsTipReq", "狗友 · {n} 条狗友申请", { n: peerPending }) : peerActive > 0 ? tx("side.palsTipOnline", "狗友 · {n} 位在线", { n: peerActive }) : tx("side.pals", "狗友");
    for (const el of [$("#nav-peers"), $("#rail-peers")]) {
      if (el && el.title !== peerTip) el.title = peerTip;
    }
    const navPeersDot = $("#nav-peers-dot");
    if (navPeersDot && navPeersDot.hidden !== !(peerPending > 0)) navPeersDot.hidden = !(peerPending > 0);
    const railPeersDot = $("#rail-peers-dot");
    if (railPeersDot && railPeersDot.hidden !== !(peerPending > 0)) railPeersDot.hidden = !(peerPending > 0);
    // Keep #nav-queue hidden: queued count replaces #nav-auto-sub in place (#t17505).
    const navQueue = $("#nav-queue");
    if (navQueue) {
      if (!navQueue.hidden) navQueue.hidden = true;
      setText(navQueue, "");
    }
    const navAutoPills = nie?.closest?.(".nav-auto-pills") || navQueue?.closest?.(".nav-auto-pills") || $(".nav-auto-pills");
    if (navAutoPills && !navAutoPills.hidden) navAutoPills.hidden = true;
    if (typeof renderSidePluginPages === "function") renderSidePluginPages();
    if (typeof renderHubSwitcher === "function") renderHubSwitcher();
    syncSideActive({ skipBadge: true });
  }

  let navCur = typeof history.state?.collieIdx === "number" ? history.state.collieIdx : 0;
  let booted = false;
  // Saved reading position per history entry (collieIdx) and per logical route.
  const scrollByIdx = new Map();
  const scrollByRoute = new Map();
  const threadByIdx = new Map();
  let programmaticScrollUntil = 0;
  let programmaticScrollSeq = 0; // Main-chat intents. Scroll-event grace marks do not advance it.
  let collieSmoothScroll = null;
  let collieProgScrollExpect = null; // { top, atBottom } for delayed browser scroll events after scroller.scrollTop writes
  let collieRestoreRAF = 0;
  let superScrollRAF = 0;
  let activeCollieRestore = null;
  let collieLayoutLock = null;
  let activeJump = null;
  let superJumpHiding = false;
  let collieDeferredNewCount = 0;
  let collieLastST = 0;
  function clearCollieDeferredNew() { collieDeferredNewCount = 0; }
  function noteCollieDeferredNew(n = 1) {
    const add = Number(n) || 0;
    if (add > 0) collieDeferredNewCount += add;
  }
  const INITIAL_ANCHOR_MS = 2500;
  let collieInitialAnchor = null;
  let collieStickBottom = true;
  let collieForceBottomUntil = 0;
  let collieRevealScrollActive = false;

  const setCollieBottomStick = (on) => {
    collieStickBottom = !!on;
  };
  const markProgrammaticScroll = (ms = 90) => {
    programmaticScrollUntil = Math.max(programmaticScrollUntil, performance.now() + ms);
  };
  const noteCollieProgScrollPos = (sc, atBottom = false, knownTop = null) => {
    if (!sc) return;
    collieProgScrollExpect = {
      top: typeof knownTop === "number" ? knownTop : (typeof sc.scrollTop === "number" ? sc.scrollTop : 0),
      atBottom: !!atBottom,
    };
  };
  const isMatchingCollieProgScroll = (sc) => {
    if (!sc || !collieProgScrollExpect) return false;
    const curTop = typeof sc.scrollTop === "number" ? sc.scrollTop : 0;
    return Math.abs(curTop - collieProgScrollExpect.top) <= 4
      || (collieProgScrollExpect.atBottom && isCollieNearBottom(sc));
  };
  const consumeCollieProgrammaticScroll = (sc) => {
    if (!sc) return false;
    const now = performance.now();
    const curTop = typeof sc.scrollTop === "number" ? sc.scrollTop : 0;
    const motion = collieSmoothScroll;
    if (motion?.sc === sc && motion.seq === programmaticScrollSeq) {
      // A native smooth scroll emits intermediate positions along its trajectory.
      const maxTop = Math.max(0, sc.scrollHeight - sc.clientHeight);
      const end = Math.min(motion.top, maxTop);
      const prev = Math.min(motion.lastTop, maxTop);
      if (curTop >= Math.min(prev, end) - 1 && curTop <= Math.max(prev, end) + 1) {
        motion.lastTop = curTop;
        return true;
      }
      return false;
    }
    // WebKit can reset scrollTop to zero once after committing a prepend at the top edge.
    if (olderRecheckRAF && curTop === 0) return true;
    if (now < programmaticScrollUntil && curTop >= 0
      && (activeJump || superJumpHiding || skippedUnreadReturn?.returning || collieRevealScrollActive
        || olderRecheckRAF || superScrollRAF || collieRestoreRAF || collieInitialAnchor)) {
      if (!collieProgScrollExpect) return false;
      const maxTop = Math.max(0, sc.scrollHeight - sc.clientHeight);
      return Math.abs(curTop - Math.min(collieProgScrollExpect.top, maxTop)) <= 1;
    }
    const priorTop = ScrollController.readingPosition?.scrollTop;
    if (curTop >= 0 && priorTop > curTop
      && Math.abs(curTop - Math.max(0, sc.scrollHeight - sc.clientHeight)) <= 0.5) {
      // A shorter transcript or taller viewport can clamp before observers run.
      return true;
    }
    if (now < programmaticScrollUntil) {
      if (collieProgScrollExpect) {
        if (isMatchingCollieProgScroll(sc)) {
          collieProgScrollExpect = null;
          return true;
        }
        if (curTop >= 0 && (
          (collieProgScrollExpect.atBottom && !isCollieNearBottom(sc) && curTop < collieProgScrollExpect.top - AT_BOTTOM_PX)
          || (!collieProgScrollExpect.atBottom && Math.abs(curTop - collieProgScrollExpect.top) > 16)
        )) {
          // User actively scrolled away from the programmatic scroll target.
          collieProgScrollExpect = null;
          programmaticScrollUntil = 0;
          return false;
        }
      }
      return true;
    }
    if (collieProgScrollExpect && isMatchingCollieProgScroll(sc)) {
      collieProgScrollExpect = null;
      return true;
    }
    collieProgScrollExpect = null;
    return false;
  };

  // Main-chat scroll intents and the reading position shared by render and resize.
  function collieScroll() { return ScrollController; }
  const ScrollController = {
    get stickBottom() { return collieStickBottom; },
    set stickBottom(v) { collieStickBottom = !!v; },
    readingPosition: null,
    get forceBottomUntil() { return collieForceBottomUntil; },
    set forceBottomUntil(v) { collieForceBottomUntil = v; },
    get initialAnchor() { return collieInitialAnchor; },
    set initialAnchor(v) { collieInitialAnchor = v; },
    get restore() { return activeCollieRestore; },
    set restore(v) { activeCollieRestore = v; },
    get layoutLock() { return collieLayoutLock; },
    get activeJump() { return activeJump; },
    get revealActive() { return collieRevealScrollActive; },
    set revealActive(v) { collieRevealScrollActive = !!v; },
    get progSeq() { return programmaticScrollSeq; },
    get progUntil() { return programmaticScrollUntil; },
    get smoothScrolling() { return !!collieSmoothScroll || superJumpHiding || collieRevealScrollActive; },
    setBottomStick(on) { setCollieBottomStick(on); },
    isForceBottomActive(now = performance.now()) { return now < collieForceBottomUntil; },
    isStickyBottom(now = performance.now()) { return collieStickBottom || now < collieForceBottomUntil; },
    armBottomStick({ forceMs = 0, clearRestore = false, cancelReveal = false } = {}) {
      if (cancelReveal) this.cancelRevealScroll();
      setCollieBottomStick(true);
      collieForceBottomUntil = forceMs > 0 ? (performance.now() + forceMs) : 0;
      if (clearRestore) activeCollieRestore = null;
    },
    releaseBottomStick({ clearRestore = false, cancelRAF = false } = {}) {
      if (cancelRAF) this.cancelSuperRAF();
      setCollieBottomStick(false);
      collieForceBottomUntil = 0;
      if (clearRestore) activeCollieRestore = null;
    },
    clearForceBottom() { collieForceBottomUntil = 0; },
    activeRestore(now = performance.now()) {
      return (activeCollieRestore && now < activeCollieRestore.until) ? activeCollieRestore : null;
    },
    setRestore(snap, minHoldMs = 0) {
      activeCollieRestore = snap && minHoldMs > 0
        ? { ...snap, until: Math.max(snap.until || 0, performance.now() + minHoldMs) }
        : snap;
    },
    clearRestore({ onlyUnread = false } = {}) {
      if (!onlyUnread || activeCollieRestore?.unreadSep) activeCollieRestore = null;
    },
    isUnreadInitialAnchor() {
      return collieInitialAnchor?.mode === "unread" || collieInitialAnchor?.mode === "unread-auto";
    },
    isBottomInitialAnchor(now = performance.now()) {
      return !!(collieInitialAnchor
        && (collieInitialAnchor.mode === "bottom" || (collieInitialAnchor.mode === "unread-auto" && collieInitialAnchor.atBottom))
        && now <= collieInitialAnchor.until);
    },
    cancelInitialAnchor() { cancelInitialAnchor(); },
    cancelUnreadAnchor({ clearAllRestore = false } = {}) {
      if (clearAllRestore) {
        cancelInitialAnchor();
        activeCollieRestore = null;
        return;
      }
      if (this.isUnreadInitialAnchor()) cancelInitialAnchor();
      if (activeCollieRestore?.unreadSep) activeCollieRestore = null;
    },
    cancelRevealScroll() {
      if (collieRevealScrollActive) this.beginProgrammatic();
    },
    cancelSuperRAF() {
      if (typeof cancelAnimationFrame === "function") cancelAnimationFrame(superScrollRAF);
      superScrollRAF = 0;
    },
    cancelRestoreRAF() {
      if (typeof cancelAnimationFrame === "function") cancelAnimationFrame(collieRestoreRAF);
      collieRestoreRAF = 0;
    },
    scheduleFrame(fn) {
      if (typeof requestAnimationFrame !== "function") return 0;
      const seq = this.progSeq;
      let ran = false;
      const id = requestAnimationFrame(() => {
        ran = true;
        if (seq === this.progSeq && view === "collie") fn();
      });
      return ran ? 0 : id;
    },
    scheduleSuperRAF(fn) {
      this.cancelSuperRAF();
      if (typeof requestAnimationFrame !== "function") return false;
      superScrollRAF = this.scheduleFrame(() => {
        superScrollRAF = 0;
        fn();
      });
      return true;
    },
    scheduleRestoreRAF(fn) {
      this.cancelRestoreRAF();
      if (typeof requestAnimationFrame !== "function") return false;
      collieRestoreRAF = this.scheduleFrame(() => {
        collieRestoreRAF = 0;
        fn();
      });
      return true;
    },
    recheckPrepend(sc, snap) {
      cancelOlderRecheckRAF();
      olderRecheckRAF = this.scheduleFrame(() => {
        olderRecheckRAF = 0;
        if (collieTouchActive || activeJump || collieStickBottom || sc.clientHeight <= 0) return;
        this.restoreGeometry(sc, snap);
        collieLastST = sc.scrollTop;
        olderCommitTop = sc.scrollTop;
        updateSuperJump();
      });
    },
    cancelPendingRAFs() {
      this.cancelSuperRAF();
      this.cancelRestoreRAF();
    },
    consumeProgrammatic(sc) { return consumeCollieProgrammaticScroll(sc); },
    beginProgrammatic({ keepStopPosition = false } = {}) {
      const seq = ++programmaticScrollSeq;
      collieProgScrollExpect = null;
      this.stopSmoothScroll();
      this.cancelPendingRAFs();
      cancelOlderRecheckRAF();
      cancelActiveJump(false);
      this.revealActive = false;
      if (!keepStopPosition) collieProgScrollExpect = null;
      programmaticScrollUntil = 0;
      return seq;
    },
    stopSmoothScroll() {
      const motion = collieSmoothScroll;
      if (!motion) return;
      collieSmoothScroll = null;
      motion.finish?.();
      // An instant scroll to the current position aborts the browser's smooth scroll.
      const top = motion.sc.scrollTop;
      this.writeTop(motion.sc, top, { behavior: "instant", markMs: 0, knownTop: top });
    },
    writeTop(sc, top, { seq = this.progSeq, markMs = 90, behavior, atBottom = false, knownTop = null } = {}) {
      if (seq !== null && seq !== this.progSeq) return;
      markProgrammaticScroll(markMs);
      const nativeScroll = behavior && typeof sc.scrollTo === "function";
      let result;
      if (nativeScroll) result = sc.scrollTo({ top, behavior });
      else sc.scrollTop = top;
      if (seq !== null && (behavior !== "smooth" || !nativeScroll)) {
        noteCollieProgScrollPos(sc, atBottom, knownTop);
      }
      return result;
    },
    scrollSmooth(sc, top, { seq, markMs, isCanceled, keepProgrammatic }) {
      if (isCanceled()) return Promise.resolve();
      const motion = seq !== null && typeof sc.scrollTo === "function" ? { sc, seq, top, lastTop: sc.scrollTop } : null;
      const res = this.writeTop(sc, top, { seq, markMs, behavior: "smooth" });
      if (motion) {
        collieSmoothScroll = motion;
        collieProgScrollExpect = null;
      }
      if (Math.abs(sc.scrollTop - top) < 2 && !res?.then) {
        if (motion && collieSmoothScroll === motion) {
          collieSmoothScroll = null;
          noteCollieProgScrollPos(sc);
        }
        return Promise.resolve();
      }
      return new Promise((resolve, reject) => {
        let tid = 0, settled = false;
        const done = (error) => {
          if (settled) return;
          settled = true;
          clearTimeout(tid);
          sc.removeEventListener?.("scrollend", onEnd);
          sc.removeEventListener?.("scroll", onScroll);
          if (motion && collieSmoothScroll === motion) {
            collieSmoothScroll = null;
            noteCollieProgScrollPos(sc);
          }
          if (error) reject(error);
          else resolve();
        };
        const onEnd = () => done();
        const onScroll = () => {
          if (isCanceled()) { done(); return; }
          if (keepProgrammatic) markProgrammaticScroll(180);
          if (!res?.then) {
            clearTimeout(tid);
            tid = setTimeout(done, 110);
          }
        };
        if (motion) motion.finish = done;
        sc.addEventListener?.("scroll", onScroll, { passive: true });
        if (res?.then) res.then(onEnd, done);
        else {
          sc.addEventListener?.("scrollend", onEnd, { once: true });
          tid = setTimeout(done, 120);
        }
      });
    },
    snapToBottom(sc, markMs = 90, knownSH = -1, knownCH = -1) {
      const sh = knownSH >= 0 ? knownSH : sc.scrollHeight;
      const knownTop = knownSH >= 0 && knownCH >= 0 ? Math.max(0, sh - knownCH) : null;
      this.writeTop(sc, sh, { markMs, atBottom: true, knownTop });
    },
    captureReadingAnchor(sc) {
      const snap = this.readingPosition;
      // Media can resize before its load event or ResizeObserver has run.
      // Reuse the last applied offset while the reader is still at that position.
      if (snap?.anchorId && Math.abs(sc.scrollTop - snap.scrollTop) <= 0.5) return snap;
      return captureCollieAnchor(sc);
    },
    isAtTrackedBottom(sc) {
      const snap = this.readingPosition;
      return this.stickBottom && snap?.atBottom && Math.abs(sc.scrollTop - snap.scrollTop) <= 0.5;
    },
    rememberReadingPosition(sc, snap = null) {
      if (!sc || view !== "collie" || collieTouchActive) return;
      if (!snap && !anchorWin && this.stickBottom && isCollieNearBottom(sc) && !isCollieAutoScrollLocked()) {
        this.readingPosition = { atBottom: true, scrollTop: sc.scrollTop };
        return;
      }
      const anchor = snap?.anchorId && !snap.pinScreen && !snap.unreadSep ? snap : captureCollieAnchor(sc);
      this.readingPosition = anchor
        ? { ...anchor, atBottom: false, pinScreen: false, useFromBottom: false, scrollTop: sc.scrollTop }
        : null;
    },
    restoreGeometry(sc, snap, preRead = null) {
      if (!sc || !snap) return;
      const ch = preRead ? preRead.clientHeight : sc.clientHeight;
      if (ch <= 0) return;
      if (snap.atBottom) {
        const sh = preRead ? preRead.scrollHeight : sc.scrollHeight;
        const st = preRead ? preRead.scrollTop : sc.scrollTop;
        const top = Math.max(0, sh - ch);
        if (Math.abs(st - top) > 0.5) this.snapToBottom(sc, 120, sh, ch);
        if (view === "collie") this.readingPosition = { atBottom: true, scrollTop: preRead ? top : sc.scrollTop };
      } else {
        const placed = applyCollieAnchor(sc, snap);
        this.rememberReadingPosition(sc, placed ? snap : null);
        return placed;
      }
      return true;
    },
    canFollowContentBottom() {
      if (anchorWin || !this.isStickyBottom() || isMainOverlayBlocked()
        || (isDesktopThreadSideBySide() && !isDesktopMainFocused())
        || flashEntry.until > Date.now()) return false;
      return !isCollieAutoScrollLocked();
    },
    placeJumpTarget(sc, el, sourceId, targetId, seq, { markMs = 200, behavior, tolerance = 0 } = {}) {
      if (!el || seq !== this.progSeq) return 0;
      const top = measureJumpTargetTop(sc, el, sourceId, targetId);
      const drift = Math.abs(top - sc.scrollTop);
      if (drift > tolerance) this.writeTop(sc, top, { seq, markMs, behavior });
      return drift;
    },
    capturePrependAnchor(sc) {
      if (collieLayoutLock) return { ...collieLayoutLock.snap };
      return {
        scrollTop: sc.scrollTop,
        fromBottom: sc.scrollHeight - sc.scrollTop,
        ...captureCollieAnchor(sc),
        atBottom: false,
        useFromBottom: true,
      };
    },
    cancelLayoutLock() { cancelCollieLayoutLock(); },
    captureInPlaceSnap(sc, anchorId = "") {
      cancelCollieLayoutLock();
      cancelInitialAnchor();
      activeCollieRestore = null;
      unreadAnchorApplied = true;
      const snap = (anchorId ? captureEntryAnchor(sc, anchorId) : null) || captureColliePos(sc);
      if (snap) snap.atBottom = false;
      return snap;
    },
    prepareForJump({ flushParked = false } = {}) {
      cancelOlderTrimTimer();
      const seq = this.beginProgrammatic();
      if (skippedUnreadReturn?.returning) skippedUnreadReturn.returning = false;
      this.cancelAnchors();
      if (typeof cancelFoldRevealScroll === "function") cancelFoldRevealScroll(viewScroller("collie"));
      clearKbFlip();
      if (flushParked && typeof flushParkedSuperRows === "function") flushParkedSuperRows();
      this.releaseBottomStick();
      return seq;
    },
    cancelAnchors() {
      cancelCollieLayoutLock();
      cancelInitialAnchor();
      activeCollieRestore = null;
    },
    resetOnRouteLeave() {
      this.beginProgrammatic();
      this.cancelAnchors();
      this.readingPosition = null;
    },
    clearAutoOnUserGesture() {
      const hadScrollIntent = !!(activeJump || collieSmoothScroll || collieRevealScrollActive
        || superJumpHiding || skippedUnreadReturn?.returning);
      this.beginProgrammatic({ keepStopPosition: true });
      this.cancelAnchors();
      if (hadScrollIntent) this.releaseBottomStick();
      pendingUnreadAnchorOnVisible = false;
      pendingResumeAnchor = false;
    },
  };
  function routeKeyFor(v, id) {
    if (v === "collie") return "collie";
    if (v === "auto") return "auto:" + autoTab;
    if (v === "devices") return "devices";
    if (v === "prefs") return "prefs";
    if (v === "file") return "file:" + (id || "");
    if (v === "ext") return "ext:" + (id || "");
    if (v === "pane") return "pane:" + (id || "") + ":" + ($("#viewer")?.dataset.mode || curMode());
    return "";
  }
  function viewScroller(v = view) {
    if (v === "collie") return $("#super-thread")?.parentElement || null;
    if (v === "auto") return $("#auto-body");
    if (v === "devices") return $("#devices-body");
    if (v === "prefs") return $("#prefs-body");
    if (v === "file") return $("#rv-scroller");
    if (v === "ext") return $("#x-thread")?.parentElement || null;
    if (v === "pane") {
      const m = $("#viewer")?.dataset.mode || curMode();
      if (m === "screen") return $("#screen");
      if (m === "log") return $("#log");
      return scroller($("#thread"));
    }
    return null;
  }
  function extractCollieAnchorEl(box, hit) {
    if (!hit || !box || (typeof box.contains === "function" && !box.contains(hit))) return null;
    const direct = hit.closest?.(".msg[data-id], .event[data-id]");
    if (direct && (!box.contains || box.contains(direct))) return direct;
    const row = hit.closest?.(".say, .mine");
    if (row && (!box.contains || box.contains(row))) {
      return row.querySelector?.(".msg[data-id]") || null;
    }
    return null;
  }
  function neighborCollieAnchor(box, el, dir) {
    if (!box || !el) return null;
    let cur = el.closest?.(".say, .mine") || el;
    for (let steps = 0; steps < 6 && cur; steps++) {
      cur = dir < 0 ? cur.previousElementSibling : cur.nextElementSibling;
      if (!cur) return null;
      if (cur.matches?.(".msg[data-id], .event[data-id]")) return cur;
      if (cur.classList?.contains("say") || cur.classList?.contains("mine")) {
        const m = cur.querySelector?.(".msg[data-id]");
        if (m) return m;
      }
    }
    return null;
  }
  const COLLIE_ANCHOR_SKIP_CLS = [
    "msg-acts", "pin-eyebrow", "pin-ind", "src-badge", "re", "inplace-receipts",
    "reply-opts", "decision-wrap", "reply-receipt", "thumbs",
    "file-gallery-wrap", "file-gallery", "md-gallery", "att-video-wrap",
    "artifact-chips", "uf-toggle",
  ];
  function isStableCollieAnchorBlock(el) {
    if (!el || el.nodeType !== 1 || el.hidden) return false;
    const tag = el.tagName;
    if (tag === "SCRIPT" || tag === "STYLE") return false;
    const cl = el.classList;
    if (cl && typeof cl.contains === "function") {
      for (let i = 0; i < COLLIE_ANCHOR_SKIP_CLS.length; i++) {
        if (cl.contains(COLLIE_ANCHOR_SKIP_CLS[i])) return false;
      }
      if (cl.contains("rv-card") && cl.contains("is-pending")) return false;
    }
    return true;
  }
  function collieAnchorContainerOf(msgEl) {
    if (!msgEl || !msgEl.classList?.contains?.("msg")) return null;
    if (msgEl.classList.contains("is-user-fold")) {
      return msgEl.querySelector?.(":scope > .uf-body") || msgEl.querySelector?.(".uf-body") || msgEl;
    }
    return msgEl;
  }
  function pickCollieAnchorBlock(msgEl, sr, pr, efpHits) {
    const container = collieAnchorContainerOf(msgEl);
    if (!container || !container.children?.length) return null;
    const inUfBody = container !== msgEl;
    const edge = sr.top + 4;
    const validRect = (r, outer) => !!(r && r.height > 0 && r.bottom > edge && r.top < sr.bottom - 4
      && r.top >= outer.top - 4 && r.bottom <= outer.bottom + 4);
    const buildBlock = (blk, path, r) => ({
      blockEl: blk,
      blockPath: path,
      blockTag: blk.tagName || "",
      blockOffset: r.top - sr.top,
      blockScreenTop: r.top,
      inUfBody,
    });
    const kids = container.children;
    if (Array.isArray(efpHits) && efpHits.length) {
      for (let hi = 0; hi < efpHits.length; hi++) {
        let cur = efpHits[hi];
        if (!cur || cur === container || (typeof container.contains === "function" && !container.contains(cur))) continue;
        let hitLi = null;
        while (cur && cur.parentElement && cur.parentElement !== container) {
          if (!hitLi && cur.tagName === "LI") hitLi = cur;
          cur = cur.parentElement;
        }
        if (!cur || cur.parentElement !== container || !isStableCollieAnchorBlock(cur)) continue;
        if (typeof cur.getBoundingClientRect !== "function") continue;
        const cr = cur.getBoundingClientRect();
        if (!validRect(cr, pr)) continue;
        const ci = Array.prototype.indexOf.call(kids, cur);
        if (ci < 0) continue;
        if ((cur.tagName === "UL" || cur.tagName === "OL") && hitLi && hitLi.parentElement === cur
          && typeof hitLi.getBoundingClientRect === "function") {
          const lr = hitLi.getBoundingClientRect();
          if (validRect(lr, cr)) {
            const li = Array.prototype.indexOf.call(cur.children || [], hitLi);
            if (li >= 0) return buildBlock(hitLi, [ci, li], lr);
          }
        }
        return buildBlock(cur, [ci], cr);
      }
    }
    for (let ci = 0; ci < kids.length; ci++) {
      const ch = kids[ci];
      if (!isStableCollieAnchorBlock(ch) || typeof ch.getBoundingClientRect !== "function") continue;
      const cr = ch.getBoundingClientRect();
      if (!validRect(cr, pr)) continue;
      if ((ch.tagName === "UL" || ch.tagName === "OL") && cr.top < edge && ch.children?.length) {
        const lis = ch.children;
        for (let li = 0; li < lis.length; li++) {
          const item = lis[li];
          if (item.tagName !== "LI" || typeof item.getBoundingClientRect !== "function") continue;
          const lr = item.getBoundingClientRect();
          if (validRect(lr, cr)) return buildBlock(item, [ci, li], lr);
        }
      }
      return buildBlock(ch, [ci], cr);
    }
    return null;
  }
  function resolveCollieAnchorBlock(msgEl, snap) {
    if (!msgEl || !snap || typeof snap.blockOffset !== "number") return null;
    if (snap.blockEl && snap.blockEl.isConnected !== false && (!msgEl.contains || msgEl.contains(snap.blockEl))) {
      return snap.blockEl;
    }
    if (!Array.isArray(snap.blockPath) || !snap.blockPath.length) return null;
    const container = snap.inUfBody
      ? (msgEl.querySelector?.(":scope > .uf-body") || msgEl.querySelector?.(".uf-body") || msgEl)
      : msgEl;
    let cur = container;
    for (let i = 0; i < snap.blockPath.length; i++) {
      const idx = snap.blockPath[i];
      cur = cur?.children?.[idx] || null;
      if (!cur) return null;
    }
    if (snap.blockTag && cur.tagName && cur.tagName !== snap.blockTag) return null;
    return cur;
  }
  function captureCollieAnchor(sc) {
    const box = $("#super-thread");
    if (!box || !sc || sc.clientHeight <= 0) return null;
    const sr = sc.getBoundingClientRect();
    const edge = sr.top + 4;
    let pick = null;
    let pr = null;
    let pickHits = null;
    let msgRectReads = 0;
    const readMsgRect = (el) => { msgRectReads++; return el.getBoundingClientRect(); };
    const cachedNeighbors = new Map();

    // Hit-test viewport top so off-screen content-visibility:auto rows skip layout.
    const hasEfp = typeof document.elementsFromPoint === "function" || typeof document.elementFromPoint === "function";
    if (hasEfp && sr.width > 0 && sr.height > 0 && typeof box.getBoundingClientRect === "function") {
      const br = box.getBoundingClientRect();
      const left = Math.max(sr.left + 8, br.left + 8);
      const right = Math.min(sr.right - 8, br.right - 8);
      const probeX = right > left ? (left + right) * 0.5 : sr.left + sr.width * 0.5;
      const vw = typeof innerWidth === "number" ? innerWidth : 0;
      const vh = typeof innerHeight === "number" ? innerHeight : 0;
      if ((!vw || (probeX >= 0 && probeX < vw)) && sr.bottom > 0) {
        const offsets = [8, 36, 72];
        for (let oi = 0; oi < offsets.length && !pick; oi++) {
          const probeY = sr.top + offsets[oi];
          if (probeY >= sr.bottom - 2 || probeY < 0 || (vh && probeY >= vh)) continue;
          const hits = typeof document.elementsFromPoint === "function"
            ? document.elementsFromPoint(probeX, probeY)
            : [document.elementFromPoint(probeX, probeY)];
          for (let hi = 0; hi < hits.length; hi++) {
            const cand = extractCollieAnchorEl(box, hits[hi]);
            if (cand) { pick = cand; pickHits = hits; break; }
          }
        }
        if (pick) {
          pr = readMsgRect(pick);
          // If the probe stepped past a compact row sitting right at the top edge, walk back.
          for (let back = 0; back < 3 && pr.top > edge; back++) {
            const prev = neighborCollieAnchor(box, pick, -1);
            if (!prev) break;
            const prevR = readMsgRect(prev);
            if (prev.dataset?.id) cachedNeighbors.set(prev.dataset.id, prevR);
            if (prevR.bottom > edge) { pick = prev; pr = prevR; pickHits = null; }
            else break;
          }
          // If the hit element ended above the edge, advance to the first row crossing `edge`.
          for (let fwd = 0; fwd < 3 && pr.bottom <= edge; fwd++) {
            const next = neighborCollieAnchor(box, pick, 1);
            if (!next) break;
            pick = next;
            pr = readMsgRect(next);
            pickHits = null;
          }
          if (pr.bottom <= edge) {
            pick = null;
            pr = null;
          }
        }
      }
    }

    // Boundary fallback (e.g. non-browser test DOM or a tall non-message gap spanning the probe band).
    if (!pick) {
      const msgs = box.querySelectorAll(".msg[data-id], .event[data-id]");
      if (!msgs.length) return null;
      let lo = 0, hi = msgs.length - 1, pickIdx = msgs.length - 1;
      while (lo <= hi) {
        const mid = (lo + hi) >> 1;
        const mr = readMsgRect(msgs[mid]);
        if (mr.bottom > edge) {
          pickIdx = mid;
          hi = mid - 1;
        } else {
          lo = mid + 1;
        }
      }
      pick = msgs[pickIdx];
      pr = readMsgRect(pick);
    }

    let blockAnc = pick && pr ? pickCollieAnchorBlock(pick, sr, pr, pickHits) : null;
    if (pick && pr && pr.top < sr.top - 4) {
      const sliverCutoff = sr.top + Math.min(72, Math.max(36, sr.height * 0.18));
      if (!blockAnc || pr.bottom <= sliverCutoff) {
        const next = neighborCollieAnchor(box, pick, 1);
        if (next) {
          const nr = cachedNeighbors.get(next.dataset?.id) || readMsgRect(next);
          if (next.dataset?.id) cachedNeighbors.set(next.dataset.id, nr);
          if (nr.top >= sr.top - 4 && nr.top < sr.bottom - 24) {
            if (pick.dataset?.id) cachedNeighbors.set(pick.dataset.id, pr);
            pick = next;
            pr = nr;
            blockAnc = pickCollieAnchorBlock(pick, sr, pr, null);
          }
        }
      }
    }

    const anchorId = pick?.dataset.id || "";
    if (!anchorId || !pr) return null;

    const fallbacks = [];
    const fallbackIds = [anchorId];
    const seenFb = new Set([anchorId]);
    const pushFbId = (el) => {
      const id = el?.dataset?.id || "";
      if (!id || seenFb.has(id)) return "";
      seenFb.add(id);
      fallbackIds.push(id);
      return id;
    };
    const next1 = neighborCollieAnchor(box, pick, 1);
    const prev1 = neighborCollieAnchor(box, pick, -1);
    const next2 = next1 ? neighborCollieAnchor(box, next1, 1) : null;
    const prev2 = prev1 ? neighborCollieAnchor(box, prev1, -1) : null;
    for (const nb of [next1, prev1]) {
      if (!nb) continue;
      const id = pushFbId(nb);
      if (!id) continue;
      let nr = cachedNeighbors.get(id) || null;
      if (!nr && msgRectReads < 3) nr = readMsgRect(nb);
      if (nr) fallbacks.push({ id, offset: nr.top - sr.top, screenTop: nr.top });
    }
    pushFbId(next2);
    pushFbId(prev2);

    return {
      anchorId,
      anchorOffset: pr.top - sr.top,
      screenTop: pr.top,
      ...(blockAnc || null),
      ...(fallbacks.length ? { fallbacks } : null),
      fallbackIds,
    };
  }
  function applyCollieAnchor(sc, snap) {
    if (!sc || !snap) return false;
    const box = $("#super-thread");
    const applyDelta = (delta) => {
      if (Math.abs(delta) > 0.5) {
        const target = sc.scrollTop + delta;
        ScrollController.writeTop(sc, target, { markMs: 120 });
        return Math.abs(sc.scrollTop - target) <= 1;
      }
      return true;
    };
    if (snap.unreadSep && box) {
      const sep = $("#unread-sep", box);
      if (sep) {
        const sr = sc.getBoundingClientRect();
        const mr = sep.getBoundingClientRect();
        return applyDelta((mr.top - sr.top) - snap.anchorOffset);
      }
    }
    if (snap.inlineBoxId && box) {
      const iid = CSS.escape(snap.inlineBoxId);
      const inlineEl = box.querySelector?.(`form.reply-inline[data-inline-box="${iid}"]`);
      if (inlineEl && !inlineEl.hidden && typeof inlineEl.getBoundingClientRect === "function") {
        const sr = sc.getBoundingClientRect();
        const ir = inlineEl.getBoundingClientRect();
        if (ir && ir.height > 0) {
          const wantTop = (snap.pinScreen && typeof snap.inlineBoxScreenTop === "number")
            ? snap.inlineBoxScreenTop
            : (sr.top + snap.inlineBoxOffset);
          return applyDelta(ir.top - wantTop);
        }
      }
    }
    if (snap.anchorId && box) {
      const eid = CSS.escape(snap.anchorId);
      const el = box.querySelector(`.msg[data-id="${eid}"], .event[data-id="${eid}"]`);
      if (el) {
        const sr = sc.getBoundingClientRect();
        const blk = resolveCollieAnchorBlock(el, snap);
        if (blk && typeof blk.getBoundingClientRect === "function") {
          const br = blk.getBoundingClientRect();
          if (br && br.height > 0) {
            const wantTop = (snap.pinScreen && typeof snap.blockScreenTop === "number")
              ? snap.blockScreenTop
              : (sr.top + snap.blockOffset);
            return applyDelta(br.top - wantTop);
          }
        }
        const mr = el.getBoundingClientRect();
        const wantTop = (snap.pinScreen && typeof snap.screenTop === "number")
          ? snap.screenTop
          : (sr.top + snap.anchorOffset);
        return applyDelta(mr.top - wantTop);
      }
    }
    if (box && Array.isArray(snap.fallbacks) && snap.fallbacks.length) {
      const sr = sc.getBoundingClientRect();
      for (let i = 0; i < snap.fallbacks.length; i++) {
        const fb = snap.fallbacks[i];
        if (!fb?.id) continue;
        const fid = CSS.escape(fb.id);
        const fbEl = box.querySelector(`.msg[data-id="${fid}"], .event[data-id="${fid}"]`);
        if (!fbEl) continue;
        const mr = fbEl.getBoundingClientRect();
        const wantTop = (snap.pinScreen && typeof fb.screenTop === "number")
          ? fb.screenTop
          : (sr.top + fb.offset);
        return applyDelta(mr.top - wantTop);
      }
    }
    const fallback = (snap.useFromBottom && typeof snap.fromBottom === "number")
      ? Math.max(0, sc.scrollHeight - snap.fromBottom)
      : snap.scrollTop;
    if (Math.abs(sc.scrollTop - fallback) > 0.5) {
      ScrollController.writeTop(sc, fallback, { markMs: 120 });
    }
    return false;
  }
  function isCollieNearBottom(sc = viewScroller("collie")) {
    if (!sc || sc.clientHeight <= 0) return true;
    return (sc.scrollHeight - sc.scrollTop - sc.clientHeight) <= AT_BOTTOM_PX;
  }
  function findLastVisibleCollieRow(box) {
    const kids = box?.children;
    if (!kids || !kids.length) return null;
    for (let i = kids.length - 1; i >= 0; i--) {
      const cur = kids[i];
      if (!cur || cur.hidden) continue;
      if (cur.classList?.contains?.("say")) return cur;
      if (cur.classList?.contains?.("mine")) return null;
    }
    return null;
  }
  function findOverflowProtectedScrollTop(sc, box, preReadingTail = null, newTailEl = null, opts = null) {
    if (!sc || !box || sc.clientHeight <= 0) return null;
    if (typeof sc.getBoundingClientRect !== "function") return null;
    const ch = sc.clientHeight;
    const sh = sc.scrollHeight;
    const curTop = sc.scrollTop;
    const maxTop = Math.max(0, sh - ch);
    if (maxTop <= curTop + 2) return null;
    const sr = sc.getBoundingClientRect();
    const topPad = 20;
    const checkCandidate = (el, isExistingReading) => {
      if (!el || el.isConnected === false || typeof el.getBoundingClientRect !== "function") return null;
      const er = el.getBoundingClientRect();
      if (!er || er.height <= 0) return null;
      const elTop = curTop + (er.top - sr.top);
      if (elTop < curTop - 4) return null;
      const rawWant = Math.round(elTop - topPad);
      const wantTop = isExistingReading
        ? Math.max(curTop, Math.min(maxTop, rawWant))
        : Math.max(0, Math.min(maxTop, rawWant));
      const spanToBottom = sh - elTop;
      const overflows = er.height > ch - topPad - 16
        || (maxTop - wantTop > 16 && spanToBottom > ch - topPad + 16);
      if (overflows && maxTop > wantTop + 16) {
        return { el, wantTop, stayPut: Math.abs(wantTop - curTop) < 2, isExistingReading };
      }
      return null;
    };
    if (preReadingTail?.el && preReadingTail.el.isConnected !== false) {
      const hit = checkCandidate(preReadingTail.el, true);
      if (hit) return hit;
    }
    if (newTailEl && newTailEl.isConnected !== false) {
      const hit = checkCandidate(newTailEl, false);
      if (hit) return hit;
    }
    if (opts?.checkLastCollie) {
      const lastCollie = findLastVisibleCollieRow(box);
      if (lastCollie) {
        const hit = checkCandidate(lastCollie, true);
        if (hit) return hit;
      }
    }
    return null;
  }
  function captureEntryAnchor(sc, entryId, opts = null) {
    if (!sc || !entryId || sc.clientHeight <= 0) return null;
    const box = $("#super-thread");
    if (!box) return null;
    const eid = CSS.escape(entryId);
    const el = box.querySelector(`.msg[data-id="${eid}"], .event[data-id="${eid}"]`);
    if (!el) return null;
    const sr = sc.getBoundingClientRect();
    const mr = el.getBoundingClientRect();
    const inlineEl = opts?.inlineBoxEl
      || (openInlineDecisionId === entryId ? box.querySelector?.(`form.reply-inline[data-inline-box="${eid}"]`) : null);
    const ir = (inlineEl && !inlineEl.hidden && typeof inlineEl.getBoundingClientRect === "function")
      ? inlineEl.getBoundingClientRect()
      : null;
    const inlineVisible = !!(ir && ir.height > 0 && ir.bottom > sr.top && ir.top < sr.bottom);
    if (!inlineVisible && (mr.bottom <= sr.top || mr.top >= sr.bottom)) return null;
    return {
      atBottom: false,
      scrollTop: sc.scrollTop,
      anchorId: entryId,
      anchorOffset: mr.top - sr.top,
      ...(opts?.pinScreen ? { pinScreen: true, screenTop: mr.top } : null),
      ...(inlineVisible ? {
        inlineBoxId: entryId,
        inlineBoxOffset: ir.top - sr.top,
        ...(opts?.pinScreen ? { inlineBoxScreenTop: ir.top } : null),
      } : null),
    };
  }
  function captureColliePos(sc = viewScroller("collie"), opts = null) {
    if (!sc || sc.clientHeight <= 0) return null;
    const dist = sc.scrollHeight - sc.scrollTop - sc.clientHeight;
    const atBottom = !anchorWin && dist <= AT_BOTTOM_PX;
    const anc = !atBottom ? captureCollieAnchor(sc) : null;
    return {
      atBottom,
      scrollTop: sc.scrollTop,
      fromBottom: sc.scrollHeight - sc.scrollTop,
      ...(anc || { anchorId: "", anchorOffset: 0 }),
      ...(opts?.pinScreen && typeof anc?.screenTop === "number" ? { pinScreen: true, screenTop: anc.screenTop } : null),
    };
  }
  function applyColliePos(sc, snap) {
    return ScrollController.restoreGeometry(sc, snap);
  }
  let syncCollieResizeBaseline = () => {};
  let compensateCollieAsyncAnchor = () => false;
  let reanchorCollieOnViewportChange = () => {};
  let _inRenderSuper = false;
  let _collieStreamAnchorDepth = 0;
  function preserveCollieChromeAnchor(mutateFn) {
    if (_inRenderSuper) return mutateFn();
    const sc = view === "collie" ? viewScroller("collie") : null;
    if (!sc || sc.clientHeight <= 0 || isLayoutGliding() || isKbFlipActive() || vvTransitioning
      || collieScrolling || collieTouchActive || collieInitialAnchor || activeJump || ScrollController.smoothScrolling) {
      return mutateFn();
    }
    const snap = collieLayoutLock?.snap || ScrollController.activeRestore()
      || (ScrollController.canFollowContentBottom() && (isCollieNearBottom(sc) || ScrollController.isAtTrackedBottom(sc))
        ? { atBottom: true, scrollTop: sc.scrollTop }
        : { ...ScrollController.captureReadingAnchor(sc), pinScreen: true, scrollTop: sc.scrollTop });
    const res = mutateFn();
    ScrollController.restoreGeometry(sc, snap);
    updateSuperJump(snap.atBottom ? { dist: 0 } : undefined);
    syncCollieResizeBaseline();
    return res;
  }
  function withCollieStreamScrollAnchor(targetEl, mutateFn, opts = {}) {
    if (_inRenderSuper || _collieStreamAnchorDepth > 0 || opts.skipCollie) return mutateFn();
    const box = $("#super-thread");
    const inSuper = view === "collie" && box
      && (!targetEl || targetEl === box || box.contains?.(targetEl) || !!targetEl.closest?.("#super-thread"));
    const sc = inSuper ? box.parentElement : null;
    if (!sc || sc.clientHeight <= 0 || isLayoutGliding() || isKbFlipActive() || vvTransitioning
      || collieTouchActive || collieScrolling || ScrollController.smoothScrolling) {
      return mutateFn();
    }
    _collieStreamAnchorDepth++;
    try {
      if (collieInitialAnchor) {
        const r = mutateFn();
        applyInitialAnchor();
        return r;
      }
      if (activeJump) {
        const r = mutateFn();
        activeJump.scheduleRecheck?.();
        return r;
      }
      const restore = collieLayoutLock?.snap || ScrollController.activeRestore();
      const lock = getCollieScrollLock(box);
      const stick = !opts.skipStick && ScrollController.canFollowContentBottom()
        && (isCollieNearBottom(sc) || ScrollController.isAtTrackedBottom(sc) || ScrollController.isForceBottomActive());
      const snap = restore || (stick ? { atBottom: true } : null)
        || (lock?.reason === "inline" && lock.entryId && captureEntryAnchor(sc, lock.entryId, { pinScreen: true, inlineBoxEl: lock.boxEl }))
        || ScrollController.captureReadingAnchor(sc);
      const r = mutateFn();
      if (snap) {
        if (snap.atBottom && !restore) {
          const overflow = findOverflowProtectedScrollTop(sc, box, null, null, { checkLastCollie: true });
          if (overflow) {
            ScrollController.releaseBottomStick({ cancelRAF: true });
            if (!overflow.stayPut) ScrollController.writeTop(sc, overflow.wantTop, { markMs: 120 });
            ScrollController.rememberReadingPosition(sc);
            updateSuperJump();
            return r;
          }
        }
        ScrollController.restoreGeometry(sc, snap);
        if (snap.atBottom) captureViewScroll("collie", null, navCur);
        updateSuperJump(snap.atBottom ? { dist: 0 } : undefined);
      }
      return r;
    } finally {
      _collieStreamAnchorDepth--;
    }
  }
  function cancelCollieLayoutLock() {
    const lock = collieLayoutLock;
    if (!lock) return;
    collieLayoutLock = null;
    if (lock.raf && typeof cancelAnimationFrame === "function") cancelAnimationFrame(lock.raf);
    if (lock.timer) clearTimeout(lock.timer);
    if (lock.ro) try { lock.ro.disconnect(); } catch {}
    if (lock.app && lock.onEnd) lock.app.removeEventListener("transitionend", lock.onEnd);
  }
  function beginCollieLayoutLock(snap, opts = {}) {
    if (!snap || view !== "collie") return;
    cancelCollieLayoutLock();
    const sc = viewScroller("collie");
    if (!sc) return;
    const track = opts.trackTransition !== false;
    const dur = opts.duration || 460;
    const lock = { snap, raf: 0, timer: 0, ro: null, app: null, onEnd: null, until: performance.now() + dur };
    collieLayoutLock = lock;
    if (!opts.skipInitialApply) {
      applyColliePos(sc, snap);
      updateSuperJump();
    }
    const finish = () => {
      if (collieLayoutLock !== lock) return;
      cancelCollieLayoutLock();
      if (view === "collie") {
        ScrollController.restoreGeometry(sc, snap);
        captureViewScroll("collie", null, navCur);
        updateSuperJump();
      }
    };
    if (!track) {
      if (typeof requestAnimationFrame === "function") {
        let sync = true;
        lock.raf = requestAnimationFrame(() => {
          lock.raf = 0;
          if (collieLayoutLock !== lock) return;
          if (sync) { finish(); return; }
          if (_isGlideActive()) {
            if (view === "collie") applyColliePos(sc, snap);
            return;
          }
          finish();
        });
        sync = false;
      } else {
        finish();
      }
      return;
    }
    if (typeof ResizeObserver === "function") {
      lock.ro = new ResizeObserver(() => {
        if (collieLayoutLock !== lock || view !== "collie") return;
        applyColliePos(sc, snap);
        updateSuperJump();
      });
      try { lock.ro.observe(sc); } catch {}
    }
    const appEl = $("#app");
    if (appEl) {
      lock.app = appEl;
      lock.onEnd = (ev) => {
        if (ev.target !== appEl || ev.propertyName !== "grid-template-columns") return;
        if (collieLayoutLock !== lock) return;
        applyColliePos(sc, snap);
        updateSuperJump();
        if (typeof requestAnimationFrame === "function") {
          let sync = true;
          lock.raf = requestAnimationFrame(() => { if (sync) { finish(); return; } finish(); });
          sync = false;
        } else {
          finish();
        }
      };
      appEl.addEventListener("transitionend", lock.onEnd);
    }
    lock.timer = setTimeout(finish, dur + 40);
    if (typeof requestAnimationFrame === "function") {
      let frames = 0;
      const tick = () => {
        if (collieLayoutLock !== lock || view !== "collie") return;
        applyColliePos(sc, snap);
        updateSuperJump();
        frames++;
        if (performance.now() >= lock.until || frames >= 45) {
          finish();
          return;
        }
        let sync = true;
        lock.raf = requestAnimationFrame(() => {
          if (sync) { finish(); return; }
          tick();
        });
        sync = false;
      };
      let sync = true;
      lock.raf = requestAnimationFrame(() => {
        if (sync) { finish(); return; }
        tick();
      });
      sync = false;
    }
  }
  function captureViewScroll(v = view, id = (v === "ext" ? extCur : current), idx = navCur) {
    if (!v) return null;
    if (v === "pane" && ($("#viewer")?.dataset.mode || curMode()) === "screen" && term?.buffer?.active) {
      const routeKey = routeKeyFor(v, id);
      const buf = term.buffer.active;
      const snap = {
        routeKey,
        atBottom: (buf.baseY - buf.viewportY) <= 2,
        scrollTop: buf.viewportY,
        termLine: buf.viewportY,
        anchorId: "",
        anchorOffset: 0,
      };
      if (typeof idx === "number") scrollByIdx.set(idx, snap);
      if (routeKey) scrollByRoute.set(routeKey, snap);
      return snap;
    }
    const sc = viewScroller(v);
    if (!sc || sc.clientHeight <= 0) return null;
    const dist = sc.scrollHeight - sc.scrollTop - sc.clientHeight;
    const atBottom = dist <= AT_BOTTOM_PX;
    const routeKey = routeKeyFor(v, id);
    const snap = { routeKey, atBottom, scrollTop: sc.scrollTop, anchorId: "", anchorOffset: 0 };
    if (v === "collie") {
      snap.readCursorId = readCursorId || "";
      snap.wasUnreadAnchor = !!(collieInitialAnchor?.mode === "unread" || collieInitialAnchor?.mode === "unread-auto" || activeCollieRestore?.unreadSep);
      if (!atBottom) {
        const anc = captureCollieAnchor(sc);
        if (anc) {
          snap.anchorId = anc.anchorId;
          snap.anchorOffset = anc.anchorOffset;
          if (typeof anc.blockOffset === "number") {
            snap.blockPath = anc.blockPath;
            snap.blockTag = anc.blockTag;
            snap.blockOffset = anc.blockOffset;
            snap.blockScreenTop = anc.blockScreenTop;
            snap.inUfBody = !!anc.inUfBody;
          }
          if (anc.fallbacks) snap.fallbacks = anc.fallbacks;
          if (anc.fallbackIds) snap.fallbackIds = anc.fallbackIds;
        }
      }
    }
    if (typeof idx === "number") scrollByIdx.set(idx, snap);
    if (routeKey) scrollByRoute.set(routeKey, snap);
    return snap;
  }
  function restoreSimpleScroll(el, snap) {
    if (!el || !snap) return;
    const apply = () => {
      if (el.clientHeight <= 0) return;
      markProgrammaticScroll();
      el.scrollTop = snap.atBottom ? el.scrollHeight : snap.scrollTop;
    };
    apply();
    if (typeof requestAnimationFrame === "function") requestAnimationFrame(apply);
  }
  let scrollEndTimer = 0;
  function scheduleScrollSettleCapture(delayMs) {
    clearTimeout(scrollEndTimer);
    scrollEndTimer = setTimeout(() => {
      scrollEndTimer = 0;
      if (!booted || !view || performance.now() < programmaticScrollUntil) return;
      captureViewScroll(view, view === "ext" ? extCur : current, navCur);
    }, delayMs);
  }
  function captureOnScrollSettle(ev) {
    if (!booted || !view || performance.now() < programmaticScrollUntil) return;
    const sc = viewScroller(view);
    if (!sc || ev.target !== sc || sc.clientHeight <= 0) return;
    scheduleScrollSettleCapture(120);
  }
  if ("onscrollend" in window) {
    document.addEventListener("scroll", (ev) => {
      if (!scrollEndTimer) return;
      const sc = viewScroller(view);
      if (sc && ev.target === sc) { clearTimeout(scrollEndTimer); scrollEndTimer = 0; }
    }, { capture: true, passive: true });
    document.addEventListener("scrollend", captureOnScrollSettle, { capture: true, passive: true });
  } else {
    document.addEventListener("scroll", (ev) => {
      if (!booted || !view || performance.now() < programmaticScrollUntil) return;
      const sc = viewScroller(view);
      if (!sc || ev.target !== sc) return;
      scheduleScrollSettleCapture(140);
    }, { capture: true, passive: true });
  }

  function syncHistoryIndex() {
    if (typeof history.state?.collieIdx === "number") {
      navCur = history.state.collieIdx;
    } else {
      navCur = booted ? navCur + 1 : 0;
      history.replaceState({ ...(history.state || {}), collieIdx: navCur }, "");
    }
  }
  function replaceHash(hash) {
    history.replaceState({ ...(history.state || {}), collieIdx: navCur }, "", hash);
  }
  function fallbackHash() {
    if (!narrow()) return "#/collie";
    if (view === "pane") {
      const v = find(current);
      if (v && isCollieOwned(v)) return "#/collie";
    } else if (view === "ext" && extCur?.startsWith("h:")) {
      const h = hist.find((x) => x.id === extCur.slice(2));
      if (h && (h.name === ROUTER || getWorkerLookup().byName.has(h.name))) return "#/collie";
    }
    return "#/";
  }
  function goBack(replaceAtRoot = false) {
    if (navCur > 0) {
      history.back();
      return;
    }
    const dest = fallbackHash();
    if (location.hash === dest || (!location.hash && dest === "#/")) return;
    if (replaceAtRoot) { replaceHash(dest); route(); }
    else location.hash = dest;
  }
  document.addEventListener("click", (e) => {
    if (e.target.closest(".back")) { e.preventDefault(); goBack(); return; }
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const a = e.target.closest('a[href^="#/"]');
    if (a && a.getAttribute("href") === location.hash) e.preventDefault();
  });

  let collieMounted = false;
  let collieBgHydrated = false;
  let collieBgRAF = 0;
  let lastSuperFastSig = "";
  let paneOpenSeq = 0;
  let lastRenderedPaneId = "";
  function setCollieParked(parked) {
    const col = $("#v-collie");
    if (!col) return;
    if (parked) {
      if (typeof finishDrawerGlide === "function") finishDrawerGlide(true);
      if (typeof clearCollieInlineFocusHold === "function") clearCollieInlineFocusHold();
      if (typeof syncCollieInlineFocus === "function") syncCollieInlineFocus({ forceClear: true });
      if (typeof syncComposerFocusClass === "function") syncComposerFocusClass(false);
      clearSuperEnterMarks($("#super-thread"));
      clearSuperFlipMarks($("#super-thread"));
      gmIn(col, "");
      if (collieMounted || (!col.hidden && superBodyKey)) {
        collieMounted = true;
        if (!col.hidden && col.classList.contains("is-parked")) return;
        col.hidden = false;
        col.classList.add("is-parked");
        col.setAttribute("aria-hidden", "true");
      } else {
        if (col.hidden && !col.classList.contains("is-parked")) return;
        col.hidden = true;
        col.classList.remove("is-parked");
        col.removeAttribute("aria-hidden");
      }
    } else {
      const wasParked = col.classList.contains("is-parked");
      collieMounted = true;
      if ("inert" in col && col.inert) col.inert = false;
      if (!col.hidden && !wasParked) {
        if (typeof syncComposerFocusClass === "function") syncComposerFocusClass(document.activeElement === $("#super-input"));
        return;
      }
      col.hidden = false;
      col.classList.remove("is-parked");
      col.removeAttribute("aria-hidden");
      if (wasParked) syncHtmlCardsOnShow(col);
      if (wasParked && typeof isIOSWebKit === "function" && isIOSWebKit()) {
        // Force WebKit to refresh hit-test & compositor layer geometry when returning to #/collie.
        void col.offsetHeight;
        reconcileMobileViewportAfterReturn();
      }
      if (typeof syncComposerFocusClass === "function") syncComposerFocusClass(document.activeElement === $("#super-input"));
    }
  }
  function computeSuperFastSig(allEntries = null) {
    const entries = allEntries || chatEntries();
    const r = sup.router || {};
    const pend = activePending();
    return [
      entriesFingerprint(entries),
      r.status || "",
      r.replied ? 1 : 0,
      r.turn_kind || "",
      r.queued_chat ? 1 : 0,
      r.activity || "",
      r.alive ? 1 : 0,
      r.context || 0,
      r.handover ? 1 : 0,
      r.dreaming ? 1 : 0,
      r.pending ? 1 : 0,
      r.kind || "",
      r.model || "",
      r.effort || "",
      sup.paused ? 1 : 0,
      routerQueued() || 0,
      msgStatesFingerprint(sup.msg_states),
      workerStateFingerprint(),
      superThreadWorkerFingerprint(),
      pend.map((p) => `${p.id}:${pendingKindOf(p)}`).join(","),
      (state.agents || []).filter(isAgentPendingAskVisible).map((a) => a.pane_id || a.id || "").join(","),
      clapLocalFingerprint(),
      downvoteLocalFingerprint(),
      pendingChatDeleteSig(),
      delegateDecisionPrefSig(),
      thinkingPhrasePrefSig(),
      readCursorId || "",
      sessionUnreadMarkerId || "",
      olderShowRow ? 1 : 0,
      dismissedLocal.size ? [...dismissedLocal].join(",") : "",
      pickedReplyOpts.size ? [...pickedReplyOpts.entries()].map(([k, v]) => `${k}:${v.sending ? 1 : 0}:${v.state || "picked"}:${v.text}`).join(",") : "",
      openInlineDecisionId || "",
      superAsksGen,
      dayBounds(),
    ].join("|");
  }

  let pendingJumpEntry = null, pendingJumpOpts = null;

  var _collieLayoutRAF = 0;
  var _collieLayoutPending = { topHeight: false, unreadAnchor: null, focusInput: false, notebookScrollEdge: false };
  function cancelCollieLayoutBatch() {
    if (_collieLayoutRAF && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(_collieLayoutRAF);
    }
    _collieLayoutRAF = 0;
    _collieLayoutPending.topHeight = false;
    _collieLayoutPending.unreadAnchor = null;
    _collieLayoutPending.focusInput = false;
    _collieLayoutPending.notebookScrollEdge = false;
  }
  function flushCollieLayoutBatch() {
    const needTopH = _collieLayoutPending.topHeight;
    const pendingAnchor = _collieLayoutPending.unreadAnchor;
    const anchorJob = pendingAnchor?.seq === ScrollController.progSeq ? pendingAnchor : null;
    const needFocus = _collieLayoutPending.focusInput;
    const needNpEdge = _collieLayoutPending.notebookScrollEdge;
    _collieLayoutPending.topHeight = false;
    _collieLayoutPending.unreadAnchor = null;
    _collieLayoutPending.focusInput = false;
    _collieLayoutPending.notebookScrollEdge = false;

    // ── READ PHASE: gather all layout metrics before any DOM write ──
    let topH = 0;
    if (needTopH) {
      topH = Math.round($("#v-collie .collie-top")?.offsetHeight || 0);
    }
    let preRead = null;
    if (anchorJob && view === "collie" && anchorJob.scroller) {
      const sc = anchorJob.scroller;
      const box = anchorJob.box;
      const ch = sc.clientHeight;
      const sepEl = ch > 0 && sessionUnreadMarkerId ? $("#unread-sep", box) : null;
      const firstEl = ch > 0 && sessionUnreadMarkerId ? findUnreadRowEl(box, sessionUnreadMarkerId) : null;
      preRead = {
        clientHeight: ch,
        scrollHeight: ch > 0 ? sc.scrollHeight : 0,
        scrollTop: ch > 0 ? sc.scrollTop : 0,
        scRect: ch > 0 && typeof sc.getBoundingClientRect === "function" ? sc.getBoundingClientRect() : null,
        sepEl,
        firstEl,
        sepRect: (sepEl && firstEl && typeof sepEl.getBoundingClientRect === "function") ? sepEl.getBoundingClientRect() : null,
      };
    }
    const npEdgeMore = needNpEdge && typeof readNotebookScrollEdge === "function" ? readNotebookScrollEdge() : null;

    // ── WRITE PHASE: apply style & scroll updates without interleaved reads ──
    if (needTopH && topH > 0 && typeof syncCollieTopHeight === "function") {
      syncCollieTopHeight(topH);
    }
    if (npEdgeMore !== null && typeof writeNotebookScrollEdge === "function") {
      writeNotebookScrollEdge(npEdgeMore);
    }
    if (anchorJob?.seq === ScrollController.progSeq && view === "collie" && typeof applySuperUnreadAnchorScrollNow === "function") {
      applySuperUnreadAnchorScrollNow(anchorJob.scroller, anchorJob.box, anchorJob.allEntries, anchorJob.forceBottom, preRead);
    }
    if (needFocus && view === "collie" && shouldAutoFocusInput()
      && ($("#super-search")?.hidden ?? true)
      && !activeThreadRoot && !activeWorkerKey && !openInlineDecisionId
      && !document.querySelector?.("dialog[open]")
      && $("#login")?.hidden !== false) {
      const ae = document.activeElement;
      const inp = $("#super-input");
      if (inp && ae !== inp && !isEditableActiveElement(ae)) {
        inp.focus?.({ preventScroll: true });
      }
    }
  }
  function isEditableActiveElement(el) {
    if (!el || el === document.body || el === document.documentElement) return false;
    const tag = String(el.tagName || "").toUpperCase();
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
    if (el.isContentEditable) return true;
    const ce = el.getAttribute?.("contenteditable");
    return ce === "" || ce === "true" || ce === "plaintext-only";
  }
  function scheduleCollieLayoutBatch(job = {}) {
    if (job.topHeight) _collieLayoutPending.topHeight = true;
    if (job.unreadAnchor) _collieLayoutPending.unreadAnchor = { ...job.unreadAnchor, seq: ScrollController.progSeq };
    if (job.focusInput) _collieLayoutPending.focusInput = true;
    if (job.notebookScrollEdge) _collieLayoutPending.notebookScrollEdge = true;
    if (typeof requestAnimationFrame === "function") {
      if (!_collieLayoutRAF) {
        let fired = false;
        const id = requestAnimationFrame(() => {
          fired = true;
          _collieLayoutRAF = 0;
          flushCollieLayoutBatch();
        });
        if (!fired) _collieLayoutRAF = id;
      }
      return;
    }
    flushCollieLayoutBatch();
  }

  function route() {
    closePick();
    closeDirPick(false);
    if (chpOpen) closeCollieHeadPop();
    const prevView = view, prevId = view === "ext" ? extCur : current, prevIdx = navCur;
    const wasExistingIdx = typeof history.state?.collieIdx === "number";
    syncHistoryIndex();
    let h = location.hash;
    let next = null, id = null, autoHashTab = "", prefsHashTab = "";
    if (h.startsWith("#/w/")) {
      const wName = decodeURIComponent(h.slice(4)).trim();
      const livePane = wName ? paneOf(wName) : "";
      const supW = wName ? getWorkerLookup().byName.get(wName) : null;
      const pastH = !livePane && wName ? ((supW ? archiveForWorker(supW) : workerHist(wName, 0)) || (!supW?.session ? getHistIndex().byName.get(wName)?.[0]?.h : null) || null) : null;
      next = "collie";
      h = "#/collie";
      replaceHash(h);
      if (wName) {
        pendingOpenWorker = { worker: wName, paneId: livePane || "", histId: pastH?.id || "" };
      }
    } else if (h.startsWith("#/p/")) { next = "pane"; id = decodeURIComponent(h.slice(4)); }
    else if (h.startsWith("#/x/")) { next = "ext"; id = decodeURIComponent(h.slice(4)); }
    else if (h.startsWith("#/h/")) { next = "ext"; id = "h:" + decodeURIComponent(h.slice(4)); }
    else if (h === "#/file" || h.startsWith("#/file?")) { next = "file"; id = h.slice(6); }
    else if (h === "#/collie") next = "collie";
    else if (h === "#/auto" || h.startsWith("#/auto?")) { next = "auto"; autoHashTab = parseAutoHashTab(h); }
    else if (h === "#/devices") next = "devices";
    else if (h === "#/prefs" || h.startsWith("#/prefs?")) { next = "prefs"; prefsHashTab = typeof parsePrefsHashTab === "function" ? parsePrefsHashTab(h) : ""; }
    else if (!narrow()) {
      // Desktop has no empty home: reopen where you were on fresh launch, else Collie.
      let dest = "#/collie";
      if (!booted && !h) {
        const last = store.get("last", "#/collie");
        const ok = last.startsWith("#/p/") ? !!find(decodeURIComponent(last.slice(4))) : /^#\/(collie|auto|devices|prefs)$/.test(last);
        if (ok) dest = last;
      }
      replaceHash(dest);
      h = dest;
      if (h.startsWith("#/p/")) { next = "pane"; id = decodeURIComponent(h.slice(4)); }
      else next = h.slice(2);
    }
    if (next && next !== "file") store.set("last", next === "auto" ? "#/auto" : next === "prefs" ? "#/prefs" : h);
    if (next === view && id === (next === "ext" ? extCur : current)) {
      if (next === "auto" && autoHashTab && autoHashTab !== autoTab) {
        if (performance.now() >= programmaticScrollUntil) captureViewScroll("auto", null, navCur);
        autoTab = autoHashTab;
        store.set("autoTab", autoTab);
        openAuto(scrollByRoute.get("auto:" + autoTab) || null);
      } else if (next === "prefs" && prefsHashTab && typeof setPrefsTab === "function") {
        setPrefsTab(prefsHashTab);
      } else if (next === "collie" && pendingOpenWorker) {
        const wantWorker = pendingOpenWorker;
        pendingOpenWorker = null;
        openWorkerDrawer(wantWorker);
      } else if (next === "collie" && pendingOpenThread?.rootId) {
        const wantThread = pendingOpenThread;
        pendingOpenThread = null;
        openThreadDrawer(wantThread.rootId, wantThread.focusId || "", wantThread.focusId || "", wantThread.focusId ? undefined : { defaultBottom: true });
      } else if (next === "collie" && pendingJumpEntry) {
        const wantEntry = pendingJumpEntry;
        const wantOpts = pendingJumpOpts;
        pendingJumpEntry = null;
        pendingJumpOpts = null;
        jumpToEntry(wantEntry, wantOpts || undefined);
      }
      resetWideKeyboardInsetsOnRoute();
      return;
    }
    // Snapshot the departing view right before its DOM is hidden/parked.
    if (prevView && performance.now() >= programmaticScrollUntil) {
      captureViewScroll(prevView, prevId, prevIdx);
    }
    if (prevView === "file" && next !== "file" && typeof cancelPendingLazyFileOpen === "function") cancelPendingLazyFileOpen();
    if ($("#app").classList.contains("has-file") && (next === "file" || !isDesktopDrawerViewport())) closeFilePane({ immediate: next === "file" });
    else if ((next === "file" || !isDesktopDrawerViewport()) && typeof cancelPendingLazyFileOpen === "function") cancelPendingLazyFileOpen();
    if ((next !== prevView || id !== prevId) && !(next === "collie" && pendingOpenWorker)) {
      if (typeof cancelPendingLazyWorkerOpen === "function") cancelPendingLazyWorkerOpen();
      if (activeWorkerKey) closeWorkerDrawer({ immediate: true });
    }
    if (view === "ext" && (next !== "ext" || id !== extCur)) { closeExt(); extCur = null; }
    if (view === "pane" && (next !== "pane" || id !== current)) { detailPeekMode = ""; resetDetailSessionMode(); closeStream(); }
    if (view === "auto" && next !== "auto") { clearInterval(autoTimer); clearMemoryHighlights(); disconnectInboxObserver(); }
    if (view === "devices" && next !== "devices") { clearInterval(devTimer); devTimer = 0; disconnectDevAgentsObserver(); }
    if (view === "prefs" && next !== "prefs") { stopPhrasePreview(); }
    if (prevView === "collie" && next !== "collie") {
      if (replyTo?.mode === "supplement" && isSuperComposerEmpty()) setReply(null);
      if (activeThreadRoot) {
        threadByIdx.set(prevIdx, {
          rootId: activeThreadRoot,
          anchorId: activeThreadAnchor,
          scrollTop: $("#td-body")?.scrollTop || 0,
        });
      } else {
        threadByIdx.delete(prevIdx);
      }
    }
    if (next !== "collie") {
      cancelCollieLayoutBatch();
      if (collieBgRAF && typeof cancelAnimationFrame === "function") {
        cancelAnimationFrame(collieBgRAF);
        collieBgRAF = 0;
      }
      endCollieUserScroll(true);
      clearScrollReadTimer();
      ScrollController.resetOnRouteLeave();
      skippedUnreadReturn = null;
      jumpReturnOrigin = null;
      preservedUpdateUnreadMarkerId = "";
      pendingUnreadAnchorOnVisible = false;
      pendingResumeAnchor = false;
      pendingOpen = false;
      if (superSearchOpen) closeSuperSearchFn?.(false);
      else hideSearchPanel();
      closeCollieMenus();
      closeCollieThreadsPop({ sync: false });
      stopRouterHealthTick();
      drawerShell().closeAllForRouteLeave();
    }
    if (next !== "pane" || id !== current) disarmInterrupt("detail");
    view = next; current = next === "ext" ? null : id;
    // Opening a pane settles its unread-done / error cue across devices.
    if (next === "pane" && id) { restoreUnsent(id); markPaneSeen(id); }
    liveRevealTarget = next === "pane" || (next === "ext" && !id.startsWith("h:")) ? id : null;
    if (next === "auto" && autoHashTab) {
      autoTab = autoHashTab;
      store.set("autoTab", autoTab);
    }
    if (next === "prefs" && prefsHashTab && typeof prefsTab !== "undefined") {
      prefsTab = prefsHashTab;
      store.set("prefsTab", prefsTab);
    }
    const nextKey = routeKeyFor(next, id);
    const byIdx = wasExistingIdx ? scrollByIdx.get(navCur) : null;
    const saved = (byIdx && byIdx.routeKey === nextKey ? byIdx : null)
      || (next === "collie" || next === "auto" || next === "devices" || next === "prefs" || next === "file" ? scrollByRoute.get(nextKey) : null);

    document.body.classList.toggle("reading-file", next === "file");
    document.body.classList.toggle("show-main", !!next);
    ensureDockedSidebarInteractive();
    const colEl = $("#v-collie");
    const wasCollieParked = !!colEl?.classList?.contains("is-parked");
    // Sync notebook state before showing #v-collie to avoid layout flash.
    if (next === "collie") {
      if (typeof armNotebookColdLoad === "function") armNotebookColdLoad();
      syncNotebookVisibility({ immediate: true });
    }
    setCollieParked(next !== "collie");
    if (typeof messageActions !== "undefined") messageActions.syncView();
    syncDrawerScrimsForViewport({ force: next === "collie" && !drawerShell().isAnyRightOpen() });
    $("#v-auto").hidden = next !== "auto";
    $("#v-devices").hidden = next !== "devices";
    $("#v-prefs").hidden = next !== "prefs";
    $("#v-ext").hidden = next !== "ext";
    $("#detail").hidden = next !== "pane";
    $("#v-file").hidden = next !== "file";
    resetWideKeyboardInsetsOnRoute();
    if (prevView === "collie" && next !== "collie") syncNotebookVisibility({ immediate: true });
    if (!sideRenderedOnce || !syncSideActive()) {
      renderSide();
    }
    if (next === "collie") {
      if (_lastCollieTopH <= 0) scheduleCollieLayoutBatch({ topHeight: true });
      const wantWorker = pendingOpenWorker;
      pendingOpenWorker = null;
      const wantThread = pendingOpenThread;
      pendingOpenThread = null;
      const wantEntry = pendingJumpEntry;
      const wantEntryOpts = pendingJumpOpts;
      pendingJumpEntry = null;
      pendingJumpOpts = null;
      const savedThread = !wantThread && !wantEntry && wasExistingIdx ? threadByIdx.get(navCur) : null;
      const superEl = $("#super-thread");
      const sc = superEl?.parentElement || null;
      const needRebuild = !superBodyKey || (canPatchSuperDom(superEl) && !superEl?.firstElementChild);
      const allEntries = chatEntries();
      const unreadNow = computeUnreadInfo(allEntries, readCursorId);
      const curCursorN = entryIdNum(readCursorId);
      const savedCursorN = entryIdNum(saved?.readCursorId);
      const savedAnchorN = entryIdNum(saved?.anchorId);
      const preferUnreadAnchor = !saved || saved.atBottom
        || (!wasExistingIdx && shouldDockUnread(unreadNow))
        || (saved.wasUnreadAnchor && curCursorN > 0 && savedAnchorN > 0 && savedAnchorN <= curCursorN)
        || (savedCursorN > 0 && curCursorN > savedCursorN);
      const fastSig = wasCollieParked && !needRebuild ? computeSuperFastSig(allEntries) : "";
      const parkedUnchanged = wasCollieParked && !needRebuild && fastSig === lastSuperFastSig && !!sc && sc.clientHeight > 0;
      const canSkipSuperRender = parkedUnchanged && (
        !preferUnreadAnchor
        || (unreadNow.count === 0 && (sc.scrollHeight - sc.scrollTop - sc.clientHeight) <= AT_BOTTOM_PX)
      );
      if (canSkipSuperRender) {
        unreadAnchorApplied = true;
        if (preferUnreadAnchor) {
          ScrollController.setBottomStick(true);
          scrollByRoute.delete("collie");
          if (typeof navCur === "number") scrollByIdx.delete(navCur);
          ScrollController.clearRestore();
        }
        syncCollieResizeBaseline();
        updateSuperJump();
      } else if (!preferUnreadAnchor) {
        unreadAnchorApplied = true;
        renderSuper({ force: needRebuild, restore: saved });
      } else {
        scrollByRoute.delete("collie");
        if (typeof navCur === "number") scrollByIdx.delete(navCur);
        ScrollController.clearRestore();
        skippedUnreadReturn = null;
      jumpReturnOrigin = null;
        unreadAnchorApplied = false;
        sessionUnreadMarkerId = preservedUpdateUnreadMarkerId || "";
        renderSuper({ force: needRebuild, unreadAnchor: true });
      }
      if (!cachePreAuth) {
        if (collieBgHydrated && typeof requestAnimationFrame === "function") {
          if (collieBgRAF) cancelAnimationFrame(collieBgRAF);
          collieBgRAF = requestAnimationFrame(() => {
            collieBgRAF = 0;
            if (view !== "collie" || cachePreAuth) return;
            renderTarget(true);
            loadNotebook(false);
          });
        } else {
          collieBgHydrated = true;
          renderTarget(true);
          loadNotebook(false);
        }
      }
      if (wantWorker) {
        openWorkerDrawer(wantWorker);
      } else if (wantThread?.rootId) {
        openThreadDrawer(wantThread.rootId, wantThread.focusId || "", wantThread.focusId || "", wantThread.focusId ? undefined : { defaultBottom: true });
      } else if (wantEntry) {
        if (typeof requestAnimationFrame === "function") {
          ScrollController.scheduleFrame(() => jumpToEntry(wantEntry, wantEntryOpts || undefined));
        } else {
          jumpToEntry(wantEntry, wantEntryOpts || undefined);
        }
      } else if (savedThread?.rootId) {
        openThreadDrawer(savedThread.rootId, "", savedThread.anchorId || savedThread.rootId, {
          restoreScrollTop: savedThread.scrollTop,
          immediate: true,
          focusInput: false,
        });
      }
      if (shouldAutoFocusInput() && ($("#super-search")?.hidden ?? true) && !activeThreadRoot && !activeWorkerKey && !openInlineDecisionId && !wantEntry) {
        scheduleCollieLayoutBatch({ focusInput: true });
      }
    }
    if (!cachePreAuth) {
      if (next === "auto") openAuto(saved);
      if (next === "devices") openDevices(saved);
      if (next === "prefs") (typeof openPrefs === "function" ? openPrefs(saved) : renderPrefs(saved));
      if (next === "file") openWideFile(id, saved);
      if (next === "ext") openExt(id, saved);
      if (next === "pane") {
        $("#gone").hidden = true;
        const paneChanged = lastRenderedPaneId !== id;
        lastRenderedPaneId = id;
        if (paneChanged) clearDetailModel(true);
        if (prevView !== "pane" || prevId !== id) resetDetailSessionMode();
        syncDetailEntryPeek(id);
        applyMode();
        renderHead();
        const m = curMode();
        if (paneChanged) {
          $("#log").textContent = "";
          if (m === "chat") {
            resetChat();
            if (!threadCache.has("p:" + id)) $("#thread").innerHTML = SKELETON;
          } else if (m === "screen") {
            resetScreen();
          }
        }
        const seq = ++paneOpenSeq;
        const startPane = () => {
          if (seq !== paneOpenSeq || view !== "pane" || current !== id) return;
          if (!paneChanged && m === "screen") resetScreen();
          openStream(saved);
        };
        if (typeof requestAnimationFrame === "function") requestAnimationFrame(startPane);
        else startPane();
        if (shouldAutoFocusInput()) $("#input").focus({ preventScroll: true });
      }
    }
    syncQuotaContext();
    if (toastHost?.children?.length > 0) syncToastTopOffset(toastHost);
    if (prevView !== undefined && (prevView !== next || ((next === "pane" || next === "ext") && id !== prevId))) {
      const vEl = (v) => v ? $(v === "pane" ? "#detail" : "#v-" + v) : (narrow() ? $(".side") : 0);
      if (prevView !== next) gmIn(vEl(prevView), "");
      gmIn(vEl(next), "is-gm-in", 1);
    }
  }
  addEventListener("popstate", () => {
    if (handleDrawerPopState()) return;
    route();
  });
  addEventListener("hashchange", route);
  addEventListener("resize", () => { if (booted && !view && !narrow()) route(); });

