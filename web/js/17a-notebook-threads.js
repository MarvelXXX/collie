  // ───────────────────────────── natural reply-chain thread drawer
  var thPopSig = "";
  var _lastThPopLayoutSig = "";
  let inactiveThreadsOpen = store.get("notesInactiveThreadsOpen", false) === true;
  function invalidateCollieThreadsMenu(opts) {
    if (!opts?.keepDomSig) thPopSig = "";
    _thPopInputSig = "";
  }
  function openThreadFromAnywhere(rootId, focusId = "") {
    if (!rootId) return;
    if (view === "collie") {
      openThreadDrawer(rootId, focusId, focusId);
      return;
    }
    pendingOpenThread = { rootId, focusId };
    if (location.hash === "#/collie") {
      route();
    } else {
      location.hash = "#/collie";
      if (view !== "collie") route();
    }
  }

  let _lastMarkedGen = -1, _lastMarkedRoot = null, _lastSideMarkedKey = "";
  function syncActiveThreadMarks(threadInfo, opts = {}) {
    const curRoot = activeThreadRoot || "";
    const box = $("#super-thread");
    if (box && (_lastMarkedGen !== superDomGen || _lastMarkedRoot !== curRoot)) {
      const hadPrevRoot = !!_lastMarkedRoot;
      _lastMarkedGen = superDomGen;
      _lastMarkedRoot = curRoot;
      if (hadPrevRoot) {
        for (const el of box.querySelectorAll(".in-active-thread")) {
          if (!curRoot || el.dataset.threadRoot !== curRoot) el.classList.remove("in-active-thread");
        }
        for (const btn of box.querySelectorAll(".re[data-open-thread].active, .focus-btn.active")) {
          if (!curRoot || btn.dataset.openThread !== curRoot) {
            btn.classList.remove("active");
            btn.setAttribute("aria-expanded", "false");
          }
        }
      }
      if (curRoot) {
        const escRoot = CSS.escape(curRoot);
        for (const el of box.querySelectorAll(`.say[data-thread-root="${escRoot}"], .mine[data-thread-root="${escRoot}"]`)) {
          el.classList.add("in-active-thread");
        }
        for (const btn of box.querySelectorAll(`.re[data-open-thread="${escRoot}"], .focus-btn[data-open-thread="${escRoot}"]`)) {
          btn.classList.add("active");
          btn.setAttribute("aria-expanded", "true");
        }
      }
    }
    const sideKey = view === "collie" ? curRoot : "";
    if (_lastSideMarkedKey !== sideKey) {
      _lastSideMarkedKey = sideKey;
      for (const btn of document.querySelectorAll(".item-th-btn.active")) {
        if (!sideKey || btn.dataset.agentThread !== sideKey) {
          btn.classList.remove("active");
          btn.setAttribute("aria-expanded", "false");
        }
      }
      if (sideKey) {
        const escSide = CSS.escape(sideKey);
        for (const btn of document.querySelectorAll(`.item-th-btn[data-agent-thread="${escSide}"]`)) {
          btn.classList.add("active");
          btn.setAttribute("aria-expanded", "true");
        }
      }
    }
    if (thPopList && !opts.skipMenu) {
      const entries = allKnownEntries();
      renderCollieThreadsMenu(threadInfo || computeReplyThreads(entries), entries);
    }
    if (typeof syncNotebookActiveArtifactMarks === "function") syncNotebookActiveArtifactMarks();
  }
  function closeCollieThreadsPop() {
    // Threads now live inside #notes-pane's in-card 话题 tab; no standalone dropdown popover exists.
  }
  var _thPopInputSig = "";
  let _nextTopicRecentExpireAt = 0;
  function validWaitingTimerTime(raw) {
    if (typeof raw !== "string") return "";
    const s = raw.trim();
    if (!s) return "";
    const ms = Date.parse(s);
    return Number.isFinite(ms) && ms > 0 ? s : "";
  }
  var _nbTopicStuckRows = 0, _nbTopicPendingRows = 0, _nbTopicUnreadRows = 0, nbRenameState = null;
  function syncNotebookPendingIndicators(unifiedTotalOverride = null, blockedCountOverride = null) {
    const total = unifiedTotalOverride === null ? unifiedPendingCount() : Math.max(0, Number(unifiedTotalOverride) || 0);
    const stuckAgents = blockedCountOverride === null
      ? (state.agents || []).filter((a) => isAgentPendingAskVisible(a) || (!a.ended && a.status === "error")).length
      : Math.max(0, Number(blockedCountOverride) || 0);
    const action = blockedCountOverride === null
      ? unifiedActionPendingCount()
      : Math.max(0, Number(blockedCountOverride) || 0) + activePending().length;
    const stuckCount = Math.max(_nbTopicStuckRows, stuckAgents);
    const hasStuck = stuckCount > 0;
    const hasPending = _nbTopicPendingRows > 0 || action > 0;
    const hasAttention = hasStuck || hasPending || _nbTopicUnreadRows > 0;
    const unreadOnly = !hasStuck && !hasPending && _nbTopicUnreadRows > 0;
    const nbBtn = $("#open-notes-btn");
    for (const dot of [$("#collie-threads-dot"), $("#open-notes-dot")]) {
      if (!dot) continue;
      if (dot.hidden !== !hasAttention) dot.hidden = !hasAttention;
      setElCls(dot, "is-stuck", hasStuck);
      setElCls(dot, "is-unread-only", unreadOnly);
    }
    if (nbBtn) {
      setElCls(nbBtn, "has-stuck", hasStuck);
      setElCls(nbBtn, "has-pending", hasPending || hasStuck);
      setElCls(nbBtn, "has-unread", _nbTopicUnreadRows > 0);
      if (total > 0) {
        const nextCnt = String(total);
        if (nbBtn.dataset.pendingCount !== nextCnt) nbBtn.dataset.pendingCount = nextCnt;
      } else if ("pendingCount" in nbBtn.dataset) delete nbBtn.dataset.pendingCount;
      const baseLabel = tx("collie.notes", "小本本");
      const nextAria = hasStuck
        ? tx("notes.btnStuckCountAria", "{label}（{n} 项卡住）", { label: baseLabel, n: stuckCount })
        : hasPending
          ? tx("notes.btnPendingCountAria", "{label}（{n} 条待拍板）", { label: baseLabel, n: Math.max(total, _nbTopicPendingRows) })
          : _nbTopicUnreadRows > 0
            ? tx("notes.btnUnreadAria", "{label}（有未读话题）", { label: baseLabel })
            : baseLabel;
      setElAttr(nbBtn, "aria-label", nextAria);
    }
  }
  function collectNotebookTopicRows(now = Date.now(), pre = null) {
    const recentMs = 30 * 60 * 1000;
    const topics = pre?.topics || sup.topics || [];
    const workerByName = pre?.workerByName || getWorkerLookup().byName;
    const agentByName = pre?.agentByName || getAgentByName();
    const resolveTopicActiveWorkers = (names) => {
      if (!Array.isArray(names) || !names.length) return [];
      const out = [];
      for (const rawName of names) {
        const name = String(rawName || "").trim();
        if (!name) continue;
        const w = workerByName.get(name);
        const a = agentByName.get(name);
        const status = a ? effectiveAgentStatus(a) : (w ? workerStatus(w) : "working");
        const label = w?.label || a?.label || "";
        out.push({ name, label, status, ended: false });
      }
      return out;
    };
    const pendingById = pre?.pendingById || new Map(activePending().map((p) => [p.id, pendingKindOf(p)]));
    const supPendingIds = new Set((sup.pending || []).map((p) => p?.id).filter(Boolean));
    const entriesForPending = pendingSays.length ? chatEntries() : sup.entries;
    const isTopicPendingIdOpen = (id) => {
      if (!id || isPendingChatDelete(id)) return false;
      if (supPendingIds.has(id)) return pendingById.has(id);
      return !optimisticallyResolved(id, entriesForPending);
    };
    const routerHealthKey = pre?.routerHealthKey ?? (isHubDisconnected() ? "offline" : String(sup.router?.health || ""));
    const allRows = [];
    const pinSet = serverPinnedTopicKeySet();
    const empty = new Map();
    let nextExpireAt = 0;
    for (const topic of topics) {
      if (!topic?.root_id || isPendingChatDelete(topic.latest_id || topic.root_id)) continue;
      const th = topicThread(topic, empty);
      const isClosed = !!topic.closed;
      const unread = !isClosed && isTopicVisuallyUnread(th, topic);
      let pendingKind = isClosed ? "" : (topic.pending_kind || ""), pendingTargetId = isClosed ? "" : (topic.focus_id || "");
      if (!isClosed && (topic.stuck || !pendingTargetId || !isTopicPendingIdOpen(pendingTargetId))) {
        // Select the next published decision if this one was just resolved locally.
        pendingKind = pendingTargetId = "";
        for (const id of topic.pending_ids || []) {
          if (!isTopicPendingIdOpen(id)) continue;
          const kind = pendingById.get(id) || topic.pending_kind || "check";
          if (pendingKind === "opt" && kind !== "opt") continue;
          pendingKind = kind;
          pendingTargetId = id;
        }
      }
      const pending = !!pendingKind;
      const isPinned = isTopicRowPinned(th, topic, pinSet);
      const hasBlockedWorker = !!topic.stuck;
      const activeWorkers = resolveTopicActiveWorkers(topic.active_workers);
      const hasActiveWorker = activeWorkers.length > 0;
      const hasQuiescentWorker = hasActiveWorker && !activeWorkers.some((w) => isWorkerRunningStatus(w));
      const hasCollieBusy = !!topic.router_busy;
      const waitingTimerNextRun = validWaitingTimerTime(topic.waiting_timer_next_run);
      const hasWaitingTimer = !!topic.has_waiting_timer && !!waitingTimerNextRun;
      const hasTopic = th.totalCount >= 2 || !!th.topic;
      const inProgress = hasActiveWorker || pending || (hasCollieBusy && hasTopic) || hasWaitingTimer;
      const progress = topic.progress;
      const isStub = th.totalCount < 3 && !inProgress && !progress;
      if (isStub && !unread && !th.topic && !isPinned) continue;
      const latestAt = toValidTs(th.latest?.at);
      const recent = !isClosed && !isStub && latestAt > 0 && now - latestAt <= recentMs;
      if (recent) {
        const expiry = latestAt + recentMs;
        nextExpireAt = Math.min(nextExpireAt || expiry, expiry);
      }
      const tier = hasBlockedWorker ? 0 : pending ? 1 : hasActiveWorker || hasCollieBusy ? 2
        : unread && !isStub ? 3 : unread ? 3.5 : hasWaitingTimer ? 4
          : progress && progress.done < progress.total ? 5 : recent ? 5.5 : progress ? 6 : isStub ? 8 : 7;
      allRows.push({ th, tier, isClosed, isPinned, isStub, pending, pendingKind, unread, hasCollieBusy,
        hasBlockedWorker, hasActiveWorker, hasQuiescentWorker, activeWorkers, hasWaitingTimer, waitingTimerNextRun, latestAt,
        isRecentlyActive: recent, inProgress, progress,
        urgentTargetId: (hasBlockedWorker ? topic.focus_id : pendingTargetId) || th.latest.id || th.rootId,
      });
    }
    // A legacy pin can outlive the message window. Resolve it when opened.
    const coveredPins = new Set(allRows.flatMap((r) => topicCandidatePinKeys(r.th)));
    for (const pin of computeEffectivePinnedTopicsRecords()) {
      const keys = extractPinnedTopicKeys(pin);
      if (keys.some((key) => coveredPins.has(key))) continue;
      const title = cleanTopicText(extractPinnedTopicDisplay(pin));
      if (!title) continue;
      const th = { rootId: pin.root_id || "", topic: title, topicKey: normalizeTopicKey(title),
        title, fullTitle: title, latest: { id: pin.root_id || "" }, _pinKey: keys[0] };
      allRows.push({ th, tier: 7, isPinned: true, pinnedFallback: true });
    }
    allRows.sort((a, b) => Number(b.isPinned && !b.isClosed) - Number(a.isPinned && !a.isClosed)
      || Number(a.isClosed) - Number(b.isClosed)
      || a.tier - b.tier
      || (b.latestAt || 0) - (a.latestAt || 0)
      || entryIdNum(b.th.latest?.id) - entryIdNum(a.th.latest?.id));
    const isActive = (r) => r.isPinned || r.inProgress || r.progress || r.unread || r.isRecentlyActive;
    const isActiveOpen = (r) => !r.isClosed && isActive(r);
    const activeRows = allRows.filter(isActiveOpen);
    const inactiveRows = allRows.filter((r) => !isActiveOpen(r));
    const pinnedActive = activeRows.filter((r) => r.isPinned);
    const unpinnedActive = activeRows.filter((r) => !r.isPinned);
    const shownActive = [...pinnedActive, ...unpinnedActive.slice(0, 20)];
    const shownInactive = inactiveRows.slice(0, Math.max(0, 30 - Math.min(20, shownActive.length)));
    return { allRows, activeRows, inactiveRows, shownActive, shownInactive, routerHealthKey, nextExpireAt };
  }
  function notebookTopicRowVisual(r, routerHealthKey = "") {
    const th = r?.th || {}, stuck = !!r?.hasBlockedWorker, pending = !!r?.pending, unread = !!r?.unread;
    const hasCollieBusy = !!r?.hasCollieBusy, hasActiveWorker = !!r?.hasActiveWorker, hasWaitingTimer = !!r?.hasWaitingTimer;
    const collieBusyTone = hasCollieBusy ? (routerHealthKey === "stuck" ? "stuck" : routerHealthKey === "slow" ? "slow" : "busy") : "";
    const dotCls = r?.isClosed ? "is-idle" : stuck ? "is-stuck" : pending ? "is-attn"
      : hasCollieBusy ? (collieBusyTone === "stuck" ? "is-collie-stuck" : collieBusyTone === "slow" ? "is-collie-slow" : "is-collie-busy")
      : hasActiveWorker ? (r?.hasQuiescentWorker ? "is-worker is-quiescent" : "is-worker") : unread ? "is-unread" : hasWaitingTimer ? "is-waiting" : r?.inProgress ? "" : "is-idle";
    const urgentCue = notebookUrgentCue(stuck, r?.pendingKind);
    const unreadCueActive = !!(unread && !r?.inProgress && !pending && !stuck && !hasCollieBusy);
    const waitingCueActive = !!(hasWaitingTimer && !stuck && !pending && !hasCollieBusy && !hasActiveWorker);
    const collieCue = (hasCollieBusy && !urgentCue) ? (collieBusyTone === "stuck" ? { kind: "collie-stuck", label: tx("notes.collieStuckCue", "疑似卡住") } : collieBusyTone === "slow" ? { kind: "collie-slow", label: tx("notes.collieSlowCue", "耗时较久") } : null) : null;
    const cue = urgentCue || collieCue || (unreadCueActive ? { kind: "unread", label: tx("notes.unreadCue", "未读") } : null);
    const cleanRowTopic = cleanNotebookTitle(th.topic || (th._pinKey ? th.title : "")), dispTitle = cleanNotebookTitle(th.title) || cleanTopicText(th.title) || tx("drawer.threadTitle", "话题线");
    return { dotCls, collieBusyTone, urgentCue, unreadCueActive, waitingCueActive, cue, cleanRowTopic, dispTitle };
  }
  function renderCollieThreadsMenu(threadInfo, allEntries) {
    if (!thPopList) return;
    const now = Date.now();
    const topics = sup.topics || [];
    const { byName: workerByName } = getWorkerLookup();
    const agentByName = getAgentByName();
    const pendingById = new Map(activePending().map((p) => [p.id, pendingKindOf(p)]));
    const localPendingResKey = [
      dismissedLocal.size ? [...dismissedLocal].join(",") : "",
      pickedReplyOpts.size ? [...pickedReplyOpts.keys()].join(",") : "",
      pendingSays.length ? String(pendingSays[pendingSays.length - 1]?._localId || pendingSays.length) : "",
    ].join(";");
    const pendingKey = [...pendingById].map(([id, kind]) => id + ":" + kind).join(",") + "|" + localPendingResKey;
    const activeWorkersKey = topics.map((t) => (t?.active_workers || []).map((n) => {
      const w = workerByName.get(n);
      const a = agentByName.get(n);
      return `${n}:${w?.label || a?.label || ""}:${a ? effectiveAgentStatus(a) : (w ? workerStatus(w) : "")}`;
    }).join(",")).join(";");
    const routerHealthKey = isHubDisconnected() ? "offline" : String(sup.router?.health || "");
    const rowsKey = [topicRenderKey(), pendingKey, activeWorkersKey, pendingChatDeleteSig(), pinnedTopicsFingerprint(),
      readCursorId, serverReadCursorId, _sessionReadGen, activeThreadRoot, curLang(), identityProfile.rev, routerHealthKey].join("|");
    if (_nextTopicRecentExpireAt && now > _nextTopicRecentExpireAt) invalidateCollieThreadsMenu({ keepDomSig: true });
    const nbColdLoading = isNotebookColdLoading();
    const input = rowsKey + "|" + dayBounds() + "|" + nbColdLoading + "|" + (sup.earlier ? 1 : 0);
    if (input === _thPopInputSig) return;
    _thPopInputSig = input;

    const { allRows, activeRows, inactiveRows, shownActive, shownInactive, nextExpireAt } = collectNotebookTopicRows(now, { topics, workerByName, agentByName, pendingById, routerHealthKey });
    _nextTopicRecentExpireAt = nextExpireAt;
    const thCntEl = $("#np-threads-cnt");
    const nextThCnt = activeRows.length > 0 ? String(activeRows.length) : "";
    const stuckRowsCount = activeRows.filter((r) => r.hasBlockedWorker).length;
    const pendingRowsCount = activeRows.filter((r) => r.pending).length;
    const unreadRowsCount = activeRows.filter((r) => r.unread).length;
    _hasAnyTopicUnread = unreadRowsCount > 0;
    _nbTopicStuckRows = stuckRowsCount;
    _nbTopicPendingRows = pendingRowsCount;
    _nbTopicUnreadRows = unreadRowsCount;
    const rowSigOf = ({ th, ...row }) => [th.rootId, th.title, th.fullTitle, th.topic, th.preview, th.latest, row];
    // Stable DOM signature: intentionally excludes notesExpanded so CSS 0fr -> 1fr runs without DOM rebuild.
    const sig = JSON.stringify([
      curLang(),
      identityProfile.rev,
      routerHealthKey,
      dayBounds(),
      activeThreadRoot || "",
      allRows.length,
      activeRows.length,
      nbColdLoading ? 1 : 0,
      sup.earlier ? 1 : 0,
      shownActive.map(rowSigOf),
      shownInactive.map(rowSigOf),
    ]);
    if (sig === thPopSig) {
      if (thCntEl && thCntEl.textContent !== nextThCnt) thCntEl.textContent = nextThCnt;
      syncNotebookPendingIndicators();
      syncNotebookExpanded();
      return;
    }
    if (nbRenameState) {
      if (nbRenameState.input && nbRenameState.input.isConnected === false) {
        nbRenameState = null;
      } else {
        if (thCntEl && thCntEl.textContent !== nextThCnt) thCntEl.textContent = nextThCnt;
        syncNotebookPendingIndicators();
        syncNotebookExpanded();
        return;
      }
    }
    // Only take a FLIP layout snapshot when row count / preview / worker-sub geometry actually changed;
    // pure badge/dot/active state flips keep identical list height and avoid two forced style recalcs.
    const layoutSig = `${allRows.length > 0 ? 1 : 0}|${nbColdLoading ? 1 : 0}|${shownActive.length}|${shownInactive.length}|${shownActive.map((r) => `${((r.hasBlockedWorker || r.pending) && r.th?.preview) || (!r.isClosed && r.progress?.current) ? 1 : 0}:${r.activeWorkers?.length ? 1 : 0}`).join(",")}`;
    const geometryChanged = !!thPopSig && layoutSig !== _lastThPopLayoutSig;
    const done = geometryChanged && sidePaneActiveMode === "threads" && gmNotes();
    _lastThPopLayoutSig = layoutSig;
    if (thCntEl && thCntEl.textContent !== nextThCnt) thCntEl.textContent = nextThCnt;
    syncNotebookPendingIndicators();
    thPopSig = sig;
    if (!allRows.length) {
      _npHasExtraThreads = false;
      const earlierBtnHtml = !nbColdLoading && sup.earlier
        ? `<div class="np-fold np-fold-more" style="--stagger: 50ms"><div class="np-fold-inner"><button type="button" class="np-th-search-more is-solo" data-th-search><svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.2 4.2"/></svg><span>${esc(tx("notes.searchHistoryTopicsEllipsis", "搜索历史话题…"))}</span></button></div></div>`
        : "";
      thPopList.innerHTML = (nbColdLoading
        ? '<div class="np-skel-row" aria-hidden="true"><span class="np-skel-bar" style="--skel-w:74%"></span></div>'
        : `<div class="np-empty" role="status">${esc(tx("notes.emptyThreads", "暂无多轮话题线"))}</div>`) + earlierBtnHtml;
      _npDomGen++;
      syncNotebookExpanded();
      if (done) done();
      return;
    }
    const renderRow = (r, foldPreview) => {
      const { th, isClosed, isPinned, isStub, pending, pendingKind, urgentTargetId, unread,
        hasActiveWorker, activeWorkers, hasBlockedWorker, hasCollieBusy, hasWaitingTimer, waitingTimerNextRun,
        inProgress, pinnedFallback, progress } = r;
      const isAct = !!th.rootId && activeThreadRoot === th.rootId, stuck = !!hasBlockedWorker;
      const waitingNextText = hasWaitingTimer && waitingTimerNextRun ? when(waitingTimerNextRun) : "";
      const vis = notebookTopicRowVisual(r, routerHealthKey);
      const { dotCls, collieBusyTone, urgentCue, unreadCueActive, waitingCueActive, cleanRowTopic, dispTitle } = vis;
      const idName = identityDisplayName();
      const cue = vis.cue || (waitingCueActive
        ? { kind: "waiting", label: waitingNextText ? tx("notes.waitingAtCue", "等待 {time}", { time: waitingNextText }) : tx("notes.waitingCue", "等待中") }
        : null);
      const srPrefix = urgentCue
        ? urgentCue.prefix
        : hasCollieBusy
          ? (collieBusyTone === "stuck"
            ? tx("notes.collieStuckPrefix", "{name} 疑似卡住，", { name: idName })
            : collieBusyTone === "slow"
              ? tx("notes.collieSlowPrefix", "{name} 耗时较久，", { name: idName })
              : tx("notes.collieBusyPrefix", "{name} 处理中，", { name: idName }))
          : unreadCueActive
            ? tx("notes.unreadPrefix", "未读，")
            : waitingCueActive
              ? (waitingNextText
                ? tx("notes.waitingAtPrefix", "等待定时 {time}，", { time: waitingNextText })
                : tx("notes.waitingPrefix", "等待定时，"))
              : "";
      const hasProgress = !!(progress && progress.total > 0);
      const taskRingState = (hasActiveWorker || hasCollieBusy || (progress?.doing || 0) > 0) ? "active" : "idle";
      const showProgressRing = !!(hasProgress && !isClosed && !stuck && !pending && !unreadCueActive && collieBusyTone !== "stuck");
      const leadHtml = showProgressRing
        ? `<span class="th-pop-dot np-task-compact-dot${dotCls ? " " + dotCls : ""}" aria-hidden="true"></span>${taskRingSVG(progress.done || 0, progress.doing || 0, progress.total, taskRingState, hasActiveWorker)}${srPrefix ? `<span class="visually-hidden">${esc(srPrefix)}</span>` : ""}`
        : `<span class="th-pop-dot${dotCls ? " " + dotCls : ""}" aria-hidden="true"></span>${srPrefix ? `<span class="visually-hidden">${esc(srPrefix)}</span>` : ""}`;
      const dispFullTitle = cleanNotebookTitle(th.fullTitle) || dispTitle;
      const stepStatText = hasProgress ? `${progress.done}/${progress.total}` : "";
      const rowAt = toValidTs(r.latestAt) || toValidTs(th.latest?.at);
      const crossDayDate = formatSubtleDayLabel(rowAt, { hideToday: true });
      const fullDateTip = rowAt ? fullTime(rowAt) : "";
      const dateHtml = crossDayDate
        ? `<time class="th-pop-date" datetime="${esc(new Date(rowAt).toISOString())}" title="${esc(fullDateTip)}">${esc(crossDayDate)}</time>`
        : "";
      const tail = [
        cue ? `<span class="th-pop-cue is-${cue.kind}" aria-hidden="true">${esc(cue.label)}</span>` : "",
        stepStatText ? `<span class="th-pop-cue is-stat" aria-hidden="true">${esc(stepStatText)}</span>` : dateHtml,
      ].filter(Boolean);
      const cueHtml = tail.length > 1 ? `<span class="th-tail">${tail.join("")}</span>` : (tail[0] || "");
      let workerSubHtml = "";
      const primaryActiveWorker = (Array.isArray(activeWorkers) && activeWorkers.length > 0)
        ? (activeWorkers.find(isWorkerStuckStatus) || activeWorkers.find(isWorkerRunningStatus) || activeWorkers[0])
        : null;
      if (primaryActiveWorker?.name) {
        const pw = primaryActiveWorker;
        const extraWorkers = Math.max(0, activeWorkers.length - 1);
        const wkLabel = cleanNotebookTitle(pw.label);
        const wkDisp = wkLabel || stripNotebookInternalPrefix(pw.name) || pw.name;
        const wkBase = wkLabel && wkLabel !== pw.name ? `${wkLabel} (${pw.name})` : wkDisp;
        const wkExtraTip = extraWorkers > 0 ? ` (+${extraWorkers})` : "";
        const wkStuck = isWorkerStuckStatus(pw), wkState = workerStateLabel(pw);
        const wkTitle = `${wkBase}${wkExtraTip}${wkState ? ` · ${wkState}` : ""} · ${tx("notes.workerRunDetailsTitle", "点击查看后台任务只读运行详情")}`;
        const moreWkHtml = extraWorkers > 0 ? `<span class="th-wk-sub-more" aria-hidden="true">+${extraWorkers}</span>` : "";
        workerSubHtml = `<button type="button" class="th-wk-sub" data-th-worker="${esc(pw.name)}" data-np-title="${esc(dispTitle)}" title="${esc(wkTitle)}"><span class="th-pop-dot is-worker${wkStuck ? " is-stuck" : isWorkerQuiescentStatus(pw) ? " is-quiescent" : ""}" aria-hidden="true"></span><span class="th-wk-sub-txt">${esc(wkDisp)}</span>${moreWkHtml}</button>`;
      }
      const showPreview = (stuck || pending) && !!th.preview;
      const progCurrent = (!showPreview && !isClosed && progress?.current) ? String(progress.current).trim() : "";
      const previewInner = showPreview
        ? `<div class="th-pop-preview" title="${esc(th.preview)}">${esc(th.preview)}</div>`
        : progCurrent
          ? `<div class="th-pop-preview is-progress" title="${esc(progCurrent)}">${esc(progCurrent)}</div>`
          : "";
      const previewHtml = previewInner ? (foldPreview ? `<div class="np-fold" style="--stagger: 35ms"><div class="np-fold-inner">${previewInner}</div></div>` : previewInner) : "";

      const canPin = !!cleanRowTopic;
      const pinKey = canPin ? normalizePinnedTopicKey(cleanRowTopic) : "";
      const pinTip = isPinned ? tx("notes.unpinTopicTitle", "取消置顶话题") : tx("notes.pinTopicTitle", "置顶此话题防沉底");
      const pinAria = isPinned ? tx("notes.unpinTopic", "取消置顶话题") : tx("notes.pinTopic", "置顶话题");
      const pinBtnHtml = canPin
        ? `<button type="button" class="th-pin-btn${isPinned ? " is-pinned" : ""}" data-th-pin="${esc(pinKey)}" data-th-pin-root="${esc(th.rootId || "")}" data-th-pin-topic="${esc(cleanRowTopic)}" data-th-pin-title="${esc(dispTitle)}" aria-pressed="${isPinned ? "true" : "false"}" title="${esc(pinTip)}" aria-label="${esc(pinAria)}">${isPinned ? ICON_TOPIC_PIN_FILLED : ICON_TOPIC_PIN}</button>`
        : "";
      const canRename = !globalThis.__collieDemo && (!!cleanRowTopic || /^e\d+$/.test(th.rootId || ""));
      const renameLbl = cleanRowTopic ? tx("topic.renameTitle", "重命名话题") : tx("topic.nameTitle", "命名此话题");
      const renameBtnHtml = canRename
        ? `<button type="button" class="th-rename-btn" data-th-rename="1" data-th-rename-root="${esc(th.rootId || "")}" data-th-rename-topic="${esc(cleanRowTopic)}" data-th-rename-title="${esc(dispTitle)}" title="${esc(renameLbl)}" aria-label="${esc(renameLbl)}">${ICON_EDIT_MINI}</button>`
        : "";
      // Alignment polish: place subtle pinned thumbtack AFTER the title so ALL topic titles align on the exact same left edge.
      const pinMarkHtml = isPinned ? `<span class="th-pin-mark" aria-hidden="true">${ICON_TOPIC_PIN_FILLED}</span>` : "";

      const cls = `th-pop-item${isAct ? " active" : ""}${stuck ? " is-stuck" : ""}${pending ? ` is-pending is-pending-${pendingKind}` : ""}${hasCollieBusy && !pending && !stuck ? " is-collie-busy" : ""}${unread && !pending && !stuck ? " is-unread" : ""}${waitingCueActive && !unread ? " is-waiting" : ""}${(!isClosed && (isPinned || inProgress || progress || unread)) ? " is-active" : " is-inactive"}${progress ? " has-task" : ""}`;
      const rowAttrs = `data-th-pick="${esc(th.rootId)}"${progress?.task_id ? ` data-np-task="${esc(progress.task_id)}"` : ""}`;
      const rowMetaAttrs = `${th.rootId ? ` data-th-latest="${esc(entryKey(th.latest))}" data-th-focus="${esc(urgentTargetId || entryKey(th.latest))}"` : ""}${stuck ? ' data-th-stuck="1"' : ""}${pending ? ` data-th-pending="1" data-th-pending-kind="${pendingKind}"` : ""}${hasCollieBusy ? ' data-th-collie-busy="1"' : ""}${hasWaitingTimer ? ' data-th-waiting="1"' : ""}${waitingTimerNextRun ? ` data-th-waiting-next="${esc(waitingTimerNextRun)}"` : ""}${unread ? ' data-th-unread="1"' : ""}${inProgress ? ' data-th-active="1"' : ""}${isStub ? ' data-th-stub="1"' : ""}${isClosed ? ' data-th-closed="1"' : ""}${isPinned ? ' data-th-pinned="1"' : ""}${pinnedFallback ? ' data-th-pinned-fallback="1"' : ""}${cleanRowTopic ? ` data-th-topic="${esc(cleanRowTopic)}"` : ""}`;
      const baseRowTitleTip = (pinnedFallback && !th.rootId)
        ? tx("notes.pinnedFallbackTip", "{title} · 点击查找历史对话", { title: dispTitle })
        : dispFullTitle;
      const rowTitleTip = crossDayDate && fullDateTip ? `${baseRowTitleTip} · ${fullDateTip}` : baseRowTitleTip;

      return `<div class="th-card${progress ? " has-task" : ""}${isPinned ? " is-pinned" : ""}${workerSubHtml ? " has-worker-sub" : ""}" role="listitem">
        <div class="th-row-wrap${isAct ? " is-active" : ""}${isPinned ? " is-pinned" : ""}${!canPin ? " no-pin" : ""}${canRename ? " has-rename" : ""}">
          <button type="button" class="${cls}" ${rowAttrs}${rowMetaAttrs} title="${esc(rowTitleTip)}">
            <div class="th-pop-main${cueHtml ? " has-cue" : ""}">${leadHtml}<div class="th-title-box"><div class="th-pop-title">${esc(dispTitle)}</div>${pinMarkHtml}</div>${cueHtml}</div>
            ${previewHtml}
          </button>
          ${renameBtnHtml}
          ${pinBtnHtml}
        </div>
        ${workerSubHtml}
      </div>`;
    };
    const primaryActive = shownActive.slice(0, THREADS_COMPACT_ACTIVE);
    const extraActive = shownActive.slice(THREADS_COMPACT_ACTIVE);
    const hiddenTotal = extraActive.length + shownInactive.length;
    const moreLabel = extraActive.length > 0
      ? `+${extraActive.length}`
      : shownInactive.length > 0
        ? tx("notes.moreHistory", "+{n} 历史", { n: shownInactive.length })
        : "";
    const moreTitle = extraActive.length > 0
      ? (inactiveRows.length > 0
        ? tx("notes.moreThreadsActiveWithHistTitle", "展开查看全部 {active} 条活跃话题（另有 {hist} 条历史）", { active: activeRows.length, hist: inactiveRows.length })
        : tx("notes.moreThreadsActiveTitle", "展开查看全部 {n} 条活跃话题", { n: activeRows.length }))
      : shownInactive.length > 0
        ? tx("notes.moreThreadsAllTitle", "展开查看全部 {all} 条话题（含 {hist} 条历史）", { all: allRows.length, hist: inactiveRows.length })
        : "";
    _npHasExtraThreads = hiddenTotal > 0;
    if (npThreadsMoreEl && moreLabel) {
      npThreadsMoreEl.textContent = moreLabel;
      npThreadsMoreEl.title = moreTitle;
    }
    const isQuietActiveRow = (r) => !r.isPinned && r.tier >= 5;
    const calmSplitIdx = shownActive.findIndex(isQuietActiveRow);
    const hasCalmSplit = calmSplitIdx > 0;
    const calmSepHtml = '<div class="np-th-calm-sep" role="separator" aria-hidden="true"></div>';
    const renderActiveSlice = (slice, startOffset) => {
      let html = "";
      for (let i = 0; i < slice.length; i++) {
        if (hasCalmSplit && startOffset + i === calmSplitIdx) html += calmSepHtml;
        html += renderRow(slice[i], true);
      }
      return html;
    };
    const activeRowsHtml = shownActive.length
      ? renderActiveSlice(primaryActive, 0) +
        (extraActive.length
          ? `<div class="np-fold np-fold-more" style="--stagger: 40ms"><div class="np-fold-inner"><div class="np-th-sublist">${renderActiveSlice(extraActive, THREADS_COMPACT_ACTIVE)}</div></div></div>`
          : "")
      : `<div class="np-empty" role="status">${esc(tx("notes.emptyActiveThreads", "暂无活跃话题"))}</div>`;
    const histLabel = curLang() === "zh" ? "历史话题" : tx("notes.historyThreads", "历史话题");
    const searchHistLabel = tx("notes.searchHistoryTopics", "搜索历史话题");
    const searchIconSvg = '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.2 4.2"/></svg>';
    const hasMoreHistory = shownInactive.length < inactiveRows.length || !!sup.earlier;
    const moreHistBtnHtml = hasMoreHistory
      ? `<button type="button" class="np-th-search-more" data-th-search>${searchIconSvg}<span>${esc(tx("notes.searchMoreHistory", "搜索更早话题…"))}</span></button>`
      : "";
    const inactiveSecHtml = shownInactive.length
      ? `<div class="np-fold np-fold-more np-th-inactive-fold" style="--stagger: 50ms"><div class="np-fold-inner"><div class="np-th-sec-inactive${shownActive.length === 0 ? " is-solo" : ""}${inactiveThreadsOpen ? " is-open" : ""}"><div class="np-th-subhead"><button type="button" class="np-th-inactive-toggle" data-th-inactive-toggle aria-expanded="${inactiveThreadsOpen ? "true" : "false"}" aria-controls="np-th-inactive-list"><span class="np-th-inactive-label"><svg class="np-th-chev" viewBox="0 0 12 12" aria-hidden="true"><path d="M4.5 2.5L8 6l-3.5 3.5"/></svg><span class="np-sec-title" id="np-h-th-inactive">${esc(histLabel)}</span></span><span class="np-sub">${inactiveRows.length}</span></button><button type="button" class="np-th-search-btn" data-th-search title="${esc(searchHistLabel)}" aria-label="${esc(searchHistLabel)}">${searchIconSvg}</button></div><div class="np-th-inactive-body" id="np-th-inactive-list"${inactiveThreadsOpen ? "" : ' aria-hidden="true" inert'}><div class="np-th-inactive-body-inner"><div class="np-th-sublist">${shownInactive.map((r) => renderRow(r, false)).join("")}</div>${moreHistBtnHtml}</div></div></div></div></div>`
      : (sup.earlier
        ? `<div class="np-fold np-fold-more" style="--stagger: 50ms"><div class="np-fold-inner"><button type="button" class="np-th-search-more is-solo" data-th-search>${searchIconSvg}<span>${esc(tx("notes.searchHistoryTopicsEllipsis", "搜索历史话题…"))}</span></button></div></div>`
        : "");
    thPopList.innerHTML = activeRowsHtml + inactiveSecHtml;
    _npDomGen++;
    syncNotebookExpanded();
    if (done) done();
  }
  thPopList?.addEventListener("click", (e) => {
    if (e.target.closest(".th-inline-form")) return;
    const searchHistBtn = e.target.closest("[data-th-search]");
    if (searchHistBtn) {
      e.preventDefault();
      e.stopPropagation();
      if (typeof openSuperSearchForTopics === "function") openSuperSearchForTopics();
      return;
    }
    const renameBtn = e.target.closest("[data-th-rename]");
    if (renameBtn) {
      e.preventDefault();
      e.stopPropagation();
      startNotesTopicRename(renameBtn);
      return;
    }
    const pinBtn = e.target.closest("[data-th-pin]");
    if (pinBtn) {
      e.preventDefault();
      e.stopPropagation();
      toggleTopicPin(pinBtn.dataset.thPin, pinBtn.dataset.thPinRoot || "", pinBtn.dataset.thPinTopic || "", pinBtn.dataset.thPinTitle || "");
      return;
    }
    const toggleBtn = e.target.closest("[data-th-inactive-toggle]");
    if (toggleBtn) {
      e.preventDefault();
      e.stopPropagation();
      const willOpen = !inactiveThreadsOpen;
      const sec = toggleBtn.closest?.(".np-th-sec-inactive");
      const mutate = () => {
        inactiveThreadsOpen = willOpen;
        store.set("notesInactiveThreadsOpen", inactiveThreadsOpen);
        if (sec) sec.classList?.toggle("is-open", inactiveThreadsOpen);
        toggleBtn.setAttribute?.("aria-expanded", inactiveThreadsOpen ? "true" : "false");
        const body = sec?.querySelector?.(".np-th-inactive-body");
        if (body) {
          if ("inert" in body) body.inert = !inactiveThreadsOpen;
          body.setAttribute?.("aria-hidden", inactiveThreadsOpen ? "false" : "true");
        }
      };
      if (typeof runNotebookTransition === "function") {
        const inner = sec?.querySelector?.(".np-th-inactive-body-inner") || null;
        runNotebookTransition(mutate, {
          isCollapse: !willOpen,
          revealEl: willOpen ? inner : null,
          revealCls: "is-np-reveal",
        });
      } else {
        mutate();
        if (typeof scheduleNotebookScrollEdge === "function") scheduleNotebookScrollEdge();
      }
      return;
    }
    const wkSubBtn = e.target.closest("[data-th-worker]");
    if (wkSubBtn) {
      e.preventDefault();
      e.stopPropagation();
      const worker = wkSubBtn.dataset.thWorker || "";
      if (worker) {
        const taskTitle = wkSubBtn.dataset.npTitle || "";
        openFromNotebook((ret) => openWorkerDrawer({ worker, title: taskTitle, ...(ret ? { returnTo: ret } : {}) }));
      }
      return;
    }
    const item = e.target.closest("[data-th-pick]");
    if (!item) return;
    e.stopPropagation();
    const rootId = item.dataset.thPick;
    const rawRowTopic = item.dataset.thTopic || "";
    const rowTopic = cleanTopicText(typeof extractPinnedTopicDisplay === "function" ? extractPinnedTopicDisplay(rawRowTopic) : rawRowTopic);
    if (!rootId) {
      openPinnedFallbackTopic(rowTopic);
      return;
    }
    const latestId = item.dataset.thLatest || "";
    const focusId = item.dataset.thFocus || "";
    const urgentTone = item.dataset.thStuck === "1" ? "stuck" : (item.dataset.thPending === "1" ? "attn" : "");
    const urgentKind = item.dataset.thStuck === "1" ? "stuck" : (item.dataset.thPendingKind || "");
    const urgentTargetId = urgentTone && focusId ? focusId : "";
    const coexist = isWideNotesViewport();
    const ret = coexist ? null : captureNotesReturnTo();
    if (!coexist) DrawerShell.clearNotesOverlay();
    openThreadDrawer(rootId, "", latestId || "", {
      defaultBottom: true,
      ...(ret ? { returnTo: ret } : {}),
      ...(urgentTargetId ? { urgentTargetId } : {}),
      ...(urgentTone ? { urgentTone } : {}),
      ...(urgentKind ? { urgentKind } : {}),
      ...(rowTopic ? { fallbackTopic: rowTopic } : {}),
      ...(coexist ? { focusInput: false } : {}),
    });
  });


  var tdDrawer = $("#thread-drawer");
  var tdBodyEl = $("#td-body");
  function escRegex(s) {
    return String(s).replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  }
  var _workerThreadMapCache;
  function computeWorkerThreadMap() {
    const key = topicRenderKey();
    if (_workerThreadMapCache?.key === key) return _workerThreadMapCache.map;
    const out = new Map();
    for (const t of [...(sup.topics || []), ...(sup.threads || [])]) {
      const latestAt = toValidTs(t.latest_at);
      for (const name of t.workers || []) {
        const link = t.worker_links?.[name];
        const cand = {
          rootId: t.root_id, focusId: link?.entry_id || t.latest_id || t.root_id,
          title: t.title || t.topic, topic: t.topic || "", list: [],
          topicMatch: !!link?.topic_match, totalCount: t.total_count, latestAt,
          lastMentionAt: toValidTs(link?.mention_at) || latestAt, structured: link ? !!link.structured : true,
        };
        if (!out.has(name)) out.set(name, []);
        out.get(name).push(cand);
      }
    }
    for (const [name, threads] of out) {
      threads.sort((a, b) => Number(b.topicMatch) - Number(a.topicMatch)
        || b.lastMentionAt - a.lastMentionAt || Number(b.structured) - Number(a.structured)
        || Number(b.totalCount >= 3) - Number(a.totalCount >= 3) || b.latestAt - a.latestAt
        || a.rootId.localeCompare(b.rootId));
      out.set(name, { ...threads[0], threads });
    }
    _workerThreadMapCache = { key, map: out };
    return out;
  }

  function _tdOpen(m, a, guarded = true) {
    if (guarded) {
      if (typeof cancelPendingLazyWorkerOpen === "function") cancelPendingLazyWorkerOpen();
      if (typeof cancelPendingLazyFileOpen === "function") cancelPendingLazyFileOpen();
    }
    return runLazyThreadAction(m, a, { guarded });
  }
  function _tdCall(m, a, d) { const x = mountAppThreadIfRegistered(); return x ? x[m](...a) : d; }
  function openThreadDrawer(...a) { return _tdOpen("openThreadDrawer", a); }
  function openTopicByTitle(...a) { return _tdOpen("openTopicByTitle", a); }
  function openPinnedFallbackTopic(...a) { return _tdOpen("openPinnedFallbackTopic", a); }
  function openTopicFromSearch(...a) { return _tdOpen("openTopicFromSearch", a); }
  function startNotesTopicRename(...a) { return _tdOpen("startNotesTopicRename", a); }
  function toggleTopicPin(...a) { return _tdOpen("toggleTopicPin", a, false); }
  function closeThreadDrawer(...a) { cancelPendingLazyThreadOpen(); return _tdCall("closeThreadDrawer", a); }
  function renderThreadDrawer(...a) { return _tdCall("renderThreadDrawer", a); }
  function syncThreadDrawer(...a) { return _tdCall("syncThreadDrawer", a); }
  function refreshThreadWorkingLive(...a) { return _tdCall("refreshThreadWorkingLive", a); }
  function reconcileThreadDrawerAfterTopicRevision(...a) { return _tdCall("reconcileThreadDrawerAfterTopicRevision", a); }
  function isTopicRenameOrMergeActive() { return !!_tdCall("isTopicRenameOrMergeActive", [], false); }
  function hideTopicMergeBar(...a) { return _tdCall("hideTopicMergeBar", a); }
  function cancelNotesTopicRename(...a) { return _tdCall("cancelNotesTopicRename", a); }
  function setThreadW(...a) { return _threadApi ? _threadApi.setThreadW(...a) : undefined; }
  function applyThreadWidth(...a) { return _threadApi ? _threadApi.applyThreadWidth(...a) : undefined; }
  function setThreadWide(...a) { return _tdCall("setThreadWide", a); }
  function syncThreadComposerHint(...a) { return _tdCall("syncThreadComposerHint", a); }
  function syncThreadSendBtn(...a) { return _tdCall("syncThreadSendBtn", a); }
  function setThreadDraft(...a) { return _tdCall("setThreadDraft", a); }
  function migrateThreadDraft(...a) { return _tdCall("migrateThreadDraft", a); }
  function growThreadInput(...a) { return _tdCall("growThreadInput", a); }
  function updateThreadTargetBanner(...a) { return _tdCall("updateThreadTargetBanner", a); }
  function activeThreadTopic() { return _tdCall("activeThreadTopic", [], null); }
  function captureThreadPage() { return _tdCall("captureThreadPage", [], null); }
  function extractThreadWorkers(...a) { return _tdCall("extractThreadWorkers", a, []); }
  function renderThreadWorkers(...a) { return _tdCall("renderThreadWorkers", a); }
  function focusNodeInDrawer(...a) { return _tdCall("focusNodeInDrawer", a); }
  function locateFromDrawer(...a) { return _tdCall("locateFromDrawer", a); }
