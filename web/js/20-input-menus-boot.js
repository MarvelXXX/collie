  // ───────────────────────────── input
  const SEQ = {
    "\r": "enter", "\x7f": "backspace", "\b": "backspace", "\t": "tab", "\x1b": "esc",
    "\x1b[A": "up", "\x1b[B": "down", "\x1b[C": "right", "\x1b[D": "left", "\x1b[Z": "shift+tab",
    "\x1b[H": "home", "\x1b[F": "end", "\x1b[3~": "delete", "\x1b[5~": "pageup", "\x1b[6~": "pagedown",
    "\x1bOA": "up", "\x1bOB": "down", "\x1bOC": "right", "\x1bOD": "left",
  };
  function typeIntoSpecificPane(paneId, data) {
    if (!paneId) return;
    if (SEQ[data]) return sendToTargetPane(paneId, "keys", { keys: [SEQ[data]] });
    if (data.length === 1 && data.charCodeAt(0) < 27) return sendToTargetPane(paneId, "keys", { keys: ["ctrl+" + String.fromCharCode(data.charCodeAt(0) + 96)] });
    sendToTargetPane(paneId, "text", { text: data });
  }
  function typeIntoPane(data) {
    if (!current) return;
    typeIntoSpecificPane(current, data);
  }
  // Keystrokes go out one request at a time, in order; text typed while one
  // is on its way rides along in the next.
  let sendChain = Promise.resolve(), sendTail = null, sendN = 0;
  const sendStop = new Set(), sendUnsent = new Map();
  const paneInp = (p) => wdDrawer && !wdDrawer.hidden && wdPaneId === p ? $("#wd-input") || globalThis.wdInputEl : p === current ? $("#input") : null;
  function restoreUnsent(p) {
    const t = sendUnsent.get(p), el = t && paneInp(p);
    if (el) { sendUnsent.delete(p); el.value += t; grow(el); }
  }
  const keepUnsent = (p, t, el = t && paneInp(p)) => el ? (el.value += t, grow(el)) : t && sendUnsent.set(p, (sendUnsent.get(p) || "") + t);
  function sendToTargetPane(paneId, kind, body) {
    if (!paneId) return;
    const url = paneURL(paneId, kind);
    if (kind === "text" && sendTail?.url === url && !sendTail.started) {
      sendTail.body.text += body.text;
      return sendTail.done;
    }
    const op = { url, body, started: false }, save = () => kind === "text" && keepUnsent(paneId, op.body.text);
    sendN++;
    op.done = sendChain = sendChain.then(() => {
      op.started = true;
      if (sendTail === op) sendTail = null;
      return sendStop.has(paneId) ? save() : api(url, { body: op.body });
    }).catch((e) => {
      if (e.status === 409) { sendStop.add(paneId); save(); }
      toast(e.message);
    }).finally(() => { if (!--sendN) sendStop.clear(); });
    sendTail = kind === "text" ? op : null;
    return op.done;
  }
  function sendToPane(kind, body) {
    return sendToTargetPane(current, kind, body);
  }
  function hasRenderedAskCard(scope) {
    const box = scope === "wd" ? $("#wd-live") : $("#live");
    if (!box || box.hidden) return false;
    return typeof box.querySelector === "function"
      ? !!box.querySelector(".ask")
      : String(box.innerHTML || "").includes('class="ask"');
  }
  function makeBlockedSendError(scope, paneId) {
    if (hasRenderedAskCard(scope)) {
      return new Error(tx("detail.blockedSendErr", "agent 正在等你确认，先处理上面的确认卡片"));
    }
    const err = new Error(tx("detail.blockedTermErr", "agent 正在终端等待交互，请先在终端处理"));
    const alreadyScreen = scope === "wd" ? curWdMode() === "screen" : curMode() === "screen";
    if (!alreadyScreen) {
      err.toastOpts = {
        key: "blocked-term:" + (paneId || scope),
        paneId: paneId || "",
        action: {
          label: tx("collie.askViewTerm", "查看终端"),
          onClick: () => {
            if (scope === "wd") {
              if (typeof DrawerShell?.switchWorkerMode === "function") DrawerShell.switchWorkerMode("screen");
            } else if (current && !isShell()) {
              setMode("screen");
            }
          },
        },
      };
    }
    return err;
  }
  async function sendMessageToPane(paneId, text, scope) {
    if (!paneId) return;
    let v = find(paneId);
    if (!v) {
      try { setLocalState(await api("/api/state")); renderSide(); } catch {}
      v = find(paneId) || { pane_id: paneId, is_agent: false };
    }
    if (!text.trim()) { sendToTargetPane(paneId, "keys", { keys: ["enter"] }); return; }
    try {
      if (v.is_agent) await api(`/api/agents/${encodeURIComponent(paneId)}/prompt`, { body: { text } });
      else await api(paneURL(paneId, "text"), { body: { text, enter: true } });
    } catch (err) {
      if (err.message.includes("blocked")) {
        throw makeBlockedSendError(scope || ((wdDrawer && !wdDrawer.hidden && wdPaneId === paneId) ? "wd" : "detail"), paneId);
      }
      throw new Error(err.message);
    }
  }
  const sendKeys = (keys) => sendToPane("keys", { keys });
  const sendText = (text) => sendToPane("text", { text });

  $("#keys").addEventListener("click", (e) => {
    const b = e.target.closest("button");
    if (!b || !current) return;
    if (b.dataset.k) sendKeys([b.dataset.k]); else if (b.dataset.t) sendText(b.dataset.t);
  });
  $("#keys").addEventListener("mousedown", (e) => e.preventDefault());

  let _taMeasureMirror = null;
  function applyNoCollapseTextareaHeight(el, maxH) {
    if (!el) return;
    if (typeof document?.createElement === "function" && typeof getComputedStyle === "function" && el.offsetWidth > 0 && typeof document.body?.appendChild === "function") {
      let m = _taMeasureMirror;
      if (!m || !m.isConnected) {
        m = _taMeasureMirror = document.createElement("textarea");
        m.setAttribute("aria-hidden", "true");
        m.tabIndex = -1;
        m.readOnly = true;
        m.style.cssText = "position:fixed;top:-9999px;left:-9999px;visibility:hidden;pointer-events:none;overflow:hidden;height:0;min-height:0;max-height:none;resize:none";
        Object.assign(m.style, { contain: "layout style" });
        document.body.appendChild(m);
      }
      const cs = getComputedStyle(el), ms = m.style;
      ms.width = el.offsetWidth + "px";
      for (const k of "boxSizing,fontFamily,fontSize,fontWeight,fontStyle,letterSpacing,paddingTop,paddingRight,paddingBottom,paddingLeft,borderTopWidth,borderRightWidth,borderBottomWidth,borderLeftWidth,borderStyle,lineHeight,textIndent,wordBreak,overflowWrap,whiteSpace".split(",")) ms[k] = cs[k];
      m.value = el.value;
      const borderExtra = cs.boxSizing === "border-box"
        ? (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.borderBottomWidth) || 0)
        : 0;
      const minH = parseFloat(cs.minHeight) || 0;
      const cssMaxH = parseFloat(cs.maxHeight);
      const effMaxH = (Number.isFinite(cssMaxH) && cssMaxH > 0) ? Math.min(maxH, cssMaxH) : maxH;
      const measured = Math.ceil(m.scrollHeight + borderExtra);
      const target = Math.max(minH, Math.min(measured, effMaxH));
      const next = target + "px";
      if (el.style.height !== next) el.style.height = next;
      return;
    }
    el.style.height = "auto";
    el.style.height = Math.min(el.scrollHeight, maxH) + "px";
  }
  function grow(el) {
    if (!el) return;
    if (!el.value || (el.closest?.(".cbox") && typeof CSS !== "undefined" && CSS.supports?.("field-sizing", "content"))) {
      if (el.style.height) el.style.height = "";
      return;
    }
    const kbOpen = !!$("#app")?.classList?.contains?.("is-kb-open");
    const maxH = kbOpen && typeof innerHeight === "number" && innerHeight > 0
      ? Math.min(120, Math.max(56, Math.round(innerHeight * 0.26)))
      : innerHeight * 0.4;
    applyNoCollapseTextareaHeight(el, maxH);
  }
  // Upload files to target machine; paths travel in the message.
  const fmtSize = (n) => n < 1024 ? n + " B" : n < 1 << 20 ? Math.round(n / 1024) + " KB" : (n / 1048576).toFixed(1) + " MB";
  const MAX_UPLOAD_BYTES = 25 * 1024 * 1024;
  const FILE_SVG = '<svg class="fi-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/></svg>';
  const IMG_SVG = '<svg class="fi-ico" viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="2.5"/><circle cx="8.5" cy="9.5" r="1.5"/><path d="M21 15l-4.5-4.5L7 20"/></svg>';
  const VIDEO_SVG = '<svg class="fi-ico" viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="5" width="18" height="14" rx="2.5"/><path d="M10 9.5l5 2.5-5 2.5z"/></svg>';
  const EXT_MIME = { jpg: "image/jpeg", svg: "image/svg+xml", ico: "image/x-icon", tif: "image/tiff" };
  for (const e of ["png", "jpeg", "gif", "webp", "bmp", "avif", "heic", "heif", "tiff"]) EXT_MIME[e] = "image/" + e;
  const MIME_EXT = { "image/jpg": ".jpg", "image/jpeg": ".jpg", "image/svg+xml": ".svg" };
  for (const e of ["png", "gif", "webp", "bmp", "avif"]) MIME_EXT["image/" + e] = "." + e;
  const extOf = (name) => {
    const m = String(name || "").match(/\.([a-z0-9]{1,8})$/i);
    return m ? m[1].toLowerCase() : "";
  };
  const stemOf = (name) => String(name || "").replace(/\.[^.]+$/, "").toLowerCase();
  const guessMime = (file) => (file?.type || file?._itemType || "").toLowerCase() || EXT_MIME[extOf(file?.name)] || "";
  const isImageFile = (file) => guessMime(file).startsWith("image/");
  const isUnpreviewableImage = (mime) => /^image\/(heic|heif|tiff|x-adobe-dng|vnd\.adobe\.photoshop)$/i.test(mime || "");
  const isHashCacheName = (name) => /^(?:[0-9a-f]{24,64}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|wx_camera_\d+)(?:_[a-z0-9]+)?\.[a-z0-9]{1,8}$/i.test(String(name || "").trim());
  const shortFileName = (name, max = 24) => {
    const s = String(name || tx("up.file", "文件"));
    if (s.length <= max) return s;
    const dot = s.lastIndexOf(".");
    const ext = dot > 0 && s.length - dot <= 8 ? s.slice(dot) : "";
    const stem = ext ? s.slice(0, dot) : s;
    const keep = Math.max(8, max - ext.length - 1);
    const head = Math.ceil(keep * 0.65), tail = keep - head;
    return stem.slice(0, head) + "…" + (tail > 0 ? stem.slice(-tail) : "") + ext;
  };
  const swapExtForMime = (name, mime) => {
    const ext = MIME_EXT[(mime || "").toLowerCase()];
    const base = String(name || "").trim();
    if (!ext) return base || tx("up.pastedImgPng", "粘贴的图片.png");
    if (!base || /^image\.[a-z0-9]+$/i.test(base) || isHashCacheName(base)) return tx("up.pastedImg", "粘贴的图片") + ext;
    if (/\.[a-z0-9]{1,8}$/i.test(base)) return base.replace(/\.[a-z0-9]{1,8}$/i, ext);
    return base + ext;
  };
  function sniffImageMime(buf) {
    if (!buf || buf.byteLength < 4) return "";
    const b = new Uint8Array(buf, 0, Math.min(buf.byteLength, 32));
    if (b.length >= 8 && b[0] === 0x89 && b[1] === 0x50 && b[2] === 0x4e && b[3] === 0x47 && b[4] === 0x0d && b[5] === 0x0a && b[6] === 0x1a && b[7] === 0x0a) return "image/png";
    if (b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return "image/jpeg";
    if (b[0] === 0x47 && b[1] === 0x49 && b[2] === 0x46 && b[3] === 0x38) return "image/gif";
    if (b.length >= 12 && b[0] === 0x52 && b[1] === 0x49 && b[2] === 0x46 && b[3] === 0x46 && b[8] === 0x57 && b[9] === 0x45 && b[10] === 0x42 && b[11] === 0x50) return "image/webp";
    if (b[0] === 0x42 && b[1] === 0x4d) return "image/bmp";
    if ((b[0] === 0x49 && b[1] === 0x49 && b[2] === 0x2a && b[3] === 0x00) || (b[0] === 0x4d && b[1] === 0x4d && b[2] === 0x00 && b[3] === 0x2a)) return "image/tiff";
    return "";
  }
  async function maybeTranscodeToPng(blob, mime) {
    if (!blob || !/^image\/(tiff|bmp)$/i.test(mime || "")) return null;
    if (typeof document === "undefined" || typeof document.createElement !== "function") return null;
    try {
      const canvas = document.createElement("canvas");
      const ctx = canvas?.getContext?.("2d");
      if (!ctx) return null;
      if (typeof createImageBitmap === "function") {
        const bmp = await createImageBitmap(blob);
        canvas.width = bmp.width;
        canvas.height = bmp.height;
        ctx.drawImage(bmp, 0, 0);
        bmp.close?.();
      } else if (typeof URL?.createObjectURL === "function" && typeof Image === "function") {
        const url = URL.createObjectURL(blob);
        try {
          const img = await new Promise((resolve, reject) => {
            const im = new Image();
            im.onload = () => resolve(im);
            im.onerror = reject;
            im.src = url;
          });
          canvas.width = img.naturalWidth || img.width;
          canvas.height = img.naturalHeight || img.height;
          ctx.drawImage(img, 0, 0);
        } finally {
          URL.revokeObjectURL(url);
        }
      } else {
        return null;
      }
      if (!canvas.width || !canvas.height) return null;
      const pngBlob = await new Promise((resolve) => canvas.toBlob?.(resolve, "image/png"));
      if (!pngBlob || !pngBlob.size) return null;
      return pngBlob;
    } catch {
      return null;
    }
  }
  function decodeDataImageUri(uri) {
    const m = String(uri || "").match(/^data:(image\/[a-z0-9.+-]+)((?:;[^,]*)*),([\s\S]+)$/i);
    if (!m) return null;
    const mime = m[1].toLowerCase();
    const isB64 = /;base64$/i.test(m[2] || "");
    const raw = m[3];
    try {
      let bytes;
      if (isB64) {
        const bin = atob(raw.replace(/\s+/g, ""));
        bytes = new Uint8Array(bin.length);
        for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      } else {
        const str = decodeURIComponent(raw);
        bytes = typeof TextEncoder === "function"
          ? new TextEncoder().encode(str)
          : Uint8Array.from(str, (c) => c.charCodeAt(0) & 0xff);
      }
      if (!bytes.byteLength) return null;
      const sniffed = sniffImageMime(bytes.buffer) || (mime === "image/svg+xml" ? mime : "");
      const finalMime = sniffed || mime;
      const ext = MIME_EXT[finalMime] || ".png";
      const name = tx("up.pastedImg", "粘贴的图片") + ext;
      const blob = typeof Blob === "function" ? new Blob([bytes], { type: finalMime }) : { name, size: bytes.byteLength, type: finalMime, _bytes: bytes };
      return { blob, name, type: finalMime, size: bytes.byteLength, sniffed };
    } catch {
      return null;
    }
  }
  function extractHtmlDataImages(html) {
    if (!html || !/data:image\//i.test(html)) return [];
    const out = [], seen = new Set();
    const re = /<img\b[^>]*?\bsrc\s*=\s*(?:"([^"]+)"|'([^']+)')/gi;
    let m;
    while ((m = re.exec(html))) {
      const src = (m[1] || m[2] || "").replace(/&amp;/g, "&").trim();
      if (!/^data:image\//i.test(src) || seen.has(src)) continue;
      seen.add(src);
      const dec = decodeDataImageUri(src);
      if (dec) out.push(dec);
      if (out.length >= 10) break;
    }
    return out;
  }
  const isSyntheticClipImg = (f) => {
    if (!f || !isImageFile(f)) return false;
    const n = String(f.name || "").trim();
    return !n
      || /^(?:image|picture|clipboard|paste|粘贴的图片)(?:[ _-]?\d+)?\.(?:png|jpe?g|webp|gif|bmp|tiff?)$/i.test(n);
  };
  function collectTransferFiles(dt) {
    if (!dt) return [];
    const out = [], seenObj = new Set(), itemKeys = new Set();
    const keyOf = (f) => `${f.name || ""}\0${f.size ?? ""}\0${f.type || f._itemType || ""}\0${f.lastModified ?? ""}`;
    if (dt.items && dt.items.length) {
      for (const item of [...dt.items]) {
        if (item?.kind !== "file") continue;
        try {
          const f = item.getAsFile?.();
          if (f && !seenObj.has(f)) {
            if (!f.type && item.type) {
              try { f._itemType = item.type; } catch {}
            }
            seenObj.add(f);
            itemKeys.add(keyOf(f));
            out.push(f);
          }
        } catch {}
      }
    }
    for (const f of [...(dt.files || [])]) {
      if (!f || seenObj.has(f)) continue;
      if (itemKeys.size && itemKeys.has(keyOf(f))) continue;
      seenObj.add(f);
      out.push(f);
    }
    return out;
  }
  function buildTransferEntries(rawFiles, htmlImgs, source) {
    const htmlCands = (htmlImgs || []).slice(0, 1).map((h) => ({ prebuilt: { ...h, fromHtml: true } }));
    if (!rawFiles.length) {
      return (htmlImgs || []).map((h) => ({ candidates: [{ prebuilt: { ...h, fromHtml: true } }] }));
    }
    if (rawFiles.length === 1) {
      const f = rawFiles[0];
      const extra = (source === "paste" || source === "drop") && isImageFile(f) ? htmlCands : [];
      return [{ candidates: [{ file: f }, ...extra] }];
    }
    if (source === "paste") {
      const imgFiles = rawFiles.filter(isImageFile);
      const otherFiles = rawFiles.filter((f) => !isImageFile(f));
      if (imgFiles.length >= 2) {
        const nonSynth = imgFiles.filter((f) => !isSyntheticClipImg(f));
        const sameStem = new Set(imgFiles.map((f) => stemOf(f.name)).filter(Boolean)).size <= 1;
        const hasHashCache = imgFiles.some((f) => isHashCacheName(f.name));
        if (nonSynth.length <= 1 || sameStem || (hasHashCache && imgFiles.length <= 3)) {
          return [
            { candidates: [...imgFiles.map((f) => ({ file: f })), ...htmlCands] },
            ...otherFiles.map((f) => ({ candidates: [{ file: f }] })),
          ];
        }
      }
    }
    return rawFiles.map((f) => ({ candidates: [{ file: f }, ...(source === "paste" && isImageFile(f) ? htmlCands : [])] }));
  }
  function startReadCandidate(cand, source) {
    if (cand.prebuilt) {
      return Promise.resolve({ ok: true, ...cand.prebuilt, synthetic: true });
    }
    const file = cand.file;
    const mime = guessMime(file) || String(file?._itemType || "").toLowerCase();
    const img = isImageFile(file) || mime.startsWith("image/");
    if ((file?.size || 0) > MAX_UPLOAD_BYTES) {
      return Promise.resolve({ ok: false, reason: "too-large", file });
    }
    const readViaFileReader = () => (typeof FileReader === "function" && typeof Blob === "function" && file instanceof Blob)
      ? new Promise((resolve, reject) => {
        const fr = new FileReader();
        fr.onload = () => resolve(fr.result);
        fr.onerror = () => reject(fr.error || new Error("read-error"));
        fr.readAsArrayBuffer(file);
      })
      : null;
    let bufPromise = null;
    try {
      if (typeof file?.arrayBuffer === "function") {
        bufPromise = Promise.resolve(file.arrayBuffer()).catch((err) => {
          const frp = readViaFileReader();
          if (frp) return frp;
          throw err;
        });
      } else {
        bufPromise = readViaFileReader();
      }
    } catch (err) {
      return Promise.resolve({ ok: false, reason: "unreadable", err, file });
    }
    if (!bufPromise) {
      if ((file?.size || 0) === 0 && (img || source === "paste")) {
        return Promise.resolve({ ok: false, reason: "unreadable", file });
      }
      return Promise.resolve({
        ok: true,
        blob: file,
        name: file?.name || (img ? tx("up.pastedImgPng", "粘贴的图片.png") : tx("up.file", "文件")),
        type: mime,
        size: file?.size || 0,
        sniffed: img ? mime : "",
        synthetic: isSyntheticClipImg(file),
        file,
      });
    }
    return bufPromise.then(async (buf) => {
      const byteLen = buf?.byteLength || 0;
      if (byteLen > MAX_UPLOAD_BYTES) return { ok: false, reason: "too-large", file };
      if (byteLen === 0 && ((file?.size || 0) > 0 || img || source === "paste")) {
        return { ok: false, reason: "unreadable", file };
      }
      const sniffed = sniffImageMime(buf) || (mime === "image/svg+xml" && byteLen > 0 ? mime : "");
      let finalMime = sniffed || mime || "application/octet-stream";
      let blob = typeof Blob === "function" ? new Blob([buf], { type: finalMime }) : file;
      let finalSize = byteLen;
      let finalName = file?.name || (finalMime.startsWith("image/") ? tx("up.pastedImg", "粘贴的图片") + (MIME_EXT[finalMime] || ".png") : tx("up.file", "文件"));
      if (/^image\/(tiff|bmp)$/i.test(finalMime)) {
        const pngBlob = await maybeTranscodeToPng(blob, finalMime);
        if (pngBlob) {
          blob = pngBlob;
          finalMime = "image/png";
          finalSize = pngBlob.size;
          finalName = swapExtForMime(finalName, "image/png");
        }
      }
      return {
        ok: true,
        blob,
        name: finalName,
        type: finalMime,
        size: finalSize,
        sniffed: sniffed || (finalMime === "image/png" ? "image/png" : ""),
        synthetic: isSyntheticClipImg(file),
        file,
      };
    }, (err) => ({ ok: false, reason: "unreadable", err, file }));
  }
  const CLIP_IMG_TYPES = ["image/png", "image/jpeg", "image/webp", "image/gif"];
  async function readClipboardBitmapFallback(baseName) {
    if (typeof navigator === "undefined" || typeof navigator.clipboard?.read !== "function") return null;
    if (window.isSecureContext === false) return null;
    try {
      const items = await navigator.clipboard.read();
      for (const item of items || []) {
        const types = Array.isArray(item?.types) ? item.types : [];
        const imgTypes = [
          ...CLIP_IMG_TYPES.filter((t) => types.includes(t)),
          ...types.filter((t) => typeof t === "string" && t.startsWith("image/") && !CLIP_IMG_TYPES.includes(t)),
        ];
        if (typeof item?.getType !== "function") continue;
        for (const match of imgTypes) {
          try {
            const raw = await item.getType(match);
            if (!raw) continue;
            const buf = typeof raw.arrayBuffer === "function" ? await raw.arrayBuffer() : null;
            const byteLen = buf ? buf.byteLength : (raw.size || 0);
            if (!byteLen || byteLen > MAX_UPLOAD_BYTES) continue;
            const sniffed = buf ? sniffImageMime(buf) : "";
            let finalMime = sniffed || raw.type || match;
            let blob = buf && typeof Blob === "function" ? new Blob([buf], { type: finalMime }) : raw;
            let finalSize = byteLen;
            if (/^image\/(tiff|bmp)$/i.test(finalMime)) {
              const pngBlob = await maybeTranscodeToPng(blob, finalMime);
              if (pngBlob) {
                blob = pngBlob;
                finalMime = "image/png";
                finalSize = pngBlob.size;
              }
            }
            return {
              ok: true,
              blob,
              name: swapExtForMime(baseName || tx("up.pastedImgPng", "粘贴的图片.png"), finalMime),
              type: finalMime,
              size: finalSize,
              sniffed: sniffed || finalMime,
              synthetic: true,
            };
          } catch {}
        }
        if (types.includes("text/html")) {
          try {
            const htmlBlob = await item.getType("text/html");
            const htmlStr = typeof htmlBlob?.text === "function" ? await htmlBlob.text() : "";
            const htmlImgs = extractHtmlDataImages(htmlStr);
            if (htmlImgs.length) {
              const h = htmlImgs[0];
              return { ok: true, ...h, name: swapExtForMime(baseName || h.name, h.type), synthetic: true };
            }
          } catch {}
        }
      }
    } catch {}
    return null;
  }
  function readFailInfo(source, isImg) {
    if (source === "paste") {
      if (isImg && typeof window !== "undefined" && window.isSecureContext === false) {
        return {
          msg: tx("up.staleHttpImg", "剪贴板里的图片已失效（当前为非加密 HTTP，浏览器禁止读取剪贴板位图；请改用本机地址/HTTPS，或直接拖入/选择文件）"),
        tag: tx("up.staleTag", "已失效"),
        };
      }
      return {
        msg: isImg
          ? tx("up.staleImg", "剪贴板里的图片已失效，请重新复制或直接拖入/选择文件")
          : tx("up.staleFile", "剪贴板里的文件已失效，请重新复制或直接拖入/选择文件"),
        tag: tx("up.staleTag", "已失效"),
      };
    }
    return {
      msg: isImg
          ? tx("up.unreadableImg", "无法读取这张图片，可能已被移动或权限受限，请重新选择")
          : tx("up.unreadableFile", "无法读取这个文件，可能已被移动或权限受限，请重新选择"),
        tag: tx("up.readFailTag", "读取失败"),
    };
  }
  function isMachineOnline(id) {
    const mid = String(id || "").trim();
    if (!mid) return true;
    const ms = state.machines || [];
    if (!ms.length) return true;
    const m = ms.find((x) => x.id === mid);
    if (!m) return false;
    return m.local ? !!state.ok : !!m.online;
  }
  function machineOfflineLabel(id) {
    const mid = String(id || "").trim();
    const m = (state.machines || []).find((x) => x.id === mid);
    return (m ? machineDisplay(m) : mid) || mid;
  }
  function isOfflineMachineUploadResp(res) {
    if (!res || res.status !== 503) return false;
    const d = res.data || {};
    if (d.code === "machine_offline") return true;
    const err = String(d.error || "");
    return /未连上\s*Hub|这台电脑现在不在线|machine.*not connected|node offline/i.test(err);
  }
  function friendlyUploadError(err, status, serverErr, hub, serverData = null) {
    const mk = (msg, tag = tx("up.failTag", "失败"), retryable = true) => ({ msg, tag, retryable });
    const raw = String(serverErr || err?.message || "").trim();
    const hasCJK = /[\u4e00-\u9fff]/.test(raw);
    if (status === 413) return mk(tx("up.tooBig", "文件太大了（最多 25 MB）"), tx("up.tooBigTag", "过大"), false);
    if (status === 401 || status === 403) {
      return mk(
        hub ? tx("up.hubAuthLost", "{hub} 登录已失效，请在「设备」里重新连接", { hub: hub.name }) : tx("up.authLost", "登录已失效，请刷新页面后重试"),
        tx("up.failTag", "失败"),
        false,
      );
    }
    if (status === 503 && (serverData?.code === "machine_offline" || /未连上\s*Hub|这台电脑现在不在线/i.test(raw))) {
      const mName = machineOfflineLabel(serverData?.machine || "");
      if (mName) return mk(tx("up.machineOffline", "所选执行机器 {machine} 未连上 Hub（可切换机器或检查该机 collie node）", { machine: mName }));
    }
    if (hasCJK) return mk(raw);
    if (status === 408 || status === 504) return mk(tx("up.timeout", "上传超时，请点重试"), tx("up.timeoutTag", "超时"));
    if (status === 502 || status === 503) return mk(tx("up.unavailable", "服务正在重启或暂时不可用，请稍后重试"));
    if (status >= 500) return mk(tx("up.serverErr", "服务暂时出错了，请稍后重试"));
    if (status >= 400) return mk(tx("up.rejected", "上传请求被拒绝，请重试"));
    if (typeof navigator !== "undefined" && navigator.onLine === false) return mk(tx("up.offline", "网络已断开，连上网络后点重试"), tx("up.offlineTag", "断网"));
    if (err?.name === "AbortError" || /timeout|timed out/i.test(raw)) return mk(tx("up.timeout", "上传超时，请点重试"), tx("up.timeoutTag", "超时"));
    if (/failed to fetch|load failed|networkerror|network request failed|fetch failed|err_|net::/i.test(raw)) return mk(tx("up.netInterrupted", "网络中断或服务正在重启，请点重试"));
    return mk(tx("up.failed", "上传失败，请稍后重试"));
  }
  const fileErrHint = (files) => files.some((f) => f.err && f.retryable && f.blob)
    ? tx("up.pendingRetry", "有附件没传上去，点重试或移除后再发")
    : tx("up.pendingRemove", "有附件没传上去，移除后再发");

  const hasDragFiles = (dt) => {
    const t = dt?.types;
    if (!t) return false;
    return typeof t.includes === "function" ? t.includes("Files") : Array.from(t).includes("Files");
  };
  function seedUploadedThumbs(files) {
    for (const f of files || []) {
      if (f?.path && f.isImage && f.blob && !f.thumbFailed && !isUnpreviewableImage(f.mime) && !thumbs.has(f.path)) {
        try {
          const u = URL.createObjectURL(f.blob);
          thumbs.set(f.path, u);
          thumbMeta.set(f.path, { size: f.size || 0, machine: f.machine || "", path: f.path });
          invalidateMdCacheForImage(f.path);
          for (const el of document.querySelectorAll(".thumb[data-img] img:not([src])")) {
            if (el.parentElement?.dataset?.img === f.path) {
              applyThumbSrc(el, u, f.path);
              el.parentElement.classList.remove("broken");
            }
          }
        } catch {}
      }
    }
  }

  let fileChipSeq = 0;
  function xhrUploadOnce(url, blob, { hub = null, onProgress = null, onUploadLoad = null, setAbort = null } = {}) {
    return new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      let done = false;
      const finish = (fn, val) => {
        if (done) return;
        done = true;
        setAbort?.(null);
        fn(val);
      };
      setAbort?.({
        abort() {
          if (done) return;
          try { xhr.abort(); } catch {}
          const err = new Error("aborted");
          err.name = "AbortError";
          err.aborted = true;
          finish(reject, err);
        },
      });
      xhr.open("POST", url, true);
      xhr.withCredentials = !hub;
      if (hub) xhr.setRequestHeader("Authorization", "Bearer " + hub.token);
      if (xhr.upload) {
        xhr.upload.onprogress = (ev) => {
          if (done || !onProgress) return;
          onProgress(ev);
        };
        xhr.upload.onload = () => {
          if (done || !onUploadLoad) return;
          onUploadLoad();
        };
      }
      xhr.onload = () => {
        const status = xhr.status || 0;
        if (status === 0) {
          finish(reject, new TypeError("NetworkError"));
          return;
        }
        let data = {};
        if (xhr.responseText) {
          try { data = JSON.parse(xhr.responseText); } catch {}
        }
        finish(resolve, {
          ok: status >= 200 && status < 300,
          status,
          statusText: xhr.statusText || "",
          headers: { get: (k) => (typeof xhr.getResponseHeader === "function" ? xhr.getResponseHeader(k) : null) },
          data,
        });
      };
      xhr.onerror = () => finish(reject, new TypeError("NetworkError"));
      xhr.ontimeout = () => {
        const err = new Error("timeout");
        err.name = "AbortError";
        finish(reject, err);
      };
      xhr.onabort = () => {
        const err = new Error("aborted");
        err.name = "AbortError";
        err.aborted = true;
        finish(reject, err);
      };
      try {
        xhr.send(blob);
      } catch (err) {
        finish(reject, err);
      }
    });
  }
  async function authUpload(up, blob, opts = {}) {
    if (typeof XMLHttpRequest !== "function") {
      const ctrl = typeof AbortController === "function" ? new AbortController() : null;
      opts.setAbort?.(ctrl);
      const init = {
        method: "POST",
        body: blob,
        credentials: up.hub ? "omit" : "same-origin",
        headers: up.hub ? { Authorization: "Bearer " + up.hub.token } : {},
      };
      if (ctrl) init.signal = ctrl.signal;
      try {
        const res = await authFetch(up.url, init, !!up.hub);
        const data = await res.json().catch(() => ({}));
        return { ok: !!res.ok, status: res.status || 0, statusText: res.statusText || "", data };
      } finally {
        opts.setAbort?.(null);
      }
    }
    let res = await xhrUploadOnce(up.url, blob, { ...opts, hub: up.hub });
    if (!up.hub && res.status === 401 && !opts.isAborted?.()) {
      if (!isLocalAuth401(res, res.data)) {
        const err = new Error(res.data?.error || tx("common.networkLost", "网络连接中断，请检查服务是否在线后重试"));
        err.status = 401;
        err.transient = true;
        err.nonLocalAuth = true;
        throw err;
      }
      const st = await restoreSessionState();
      if (st === "ok") {
        opts.onReset?.();
        res = await xhrUploadOnce(up.url, blob, { ...opts, hub: up.hub });
        if (res.status === 401 && !isLocalAuth401(res, res.data)) {
          const err = new Error(res.data?.error || tx("common.networkLost", "网络连接中断，请检查服务是否在线后重试"));
          err.status = 401;
          err.transient = true;
          err.nonLocalAuth = true;
          throw err;
        }
      } else if (st === "transient") {
        setConnDotState(false);
        scheduleSessionAutoRecover();
        const err = new Error(tx("common.networkLost", "网络连接中断，请检查服务是否在线后重试"));
        err.transient = true;
        err.status = 503;
        throw err;
      }
    }
    if (!up.hub && ((res.status === 401 && isLocalAuth401(res, res.data)) || (res.status === 403 && isLocalAuth403(res, res.data)))) {
      clearSnapCache();
    }
    return res;
  }

  function parseSafePastedHttpUrl(rawHref) {
    const cleaned = String(rawHref || "").replace(/[\u0000-\u001f\u007f]+/g, "").trim();
    if (!/^https?:\/\/[^\/\s]/i.test(cleaned)) return null;
    let parsed;
    try {
      parsed = new URL(cleaned);
    } catch {
      return null;
    }
    if ((parsed.protocol !== "http:" && parsed.protocol !== "https:") || !parsed.hostname) return null;
    return { raw: cleaned, parsed };
  }
  function encodeMarkdownUrl(url) {
    const s = String(url || "").replace(/[\s<>"]/g, (ch) => (ch === " " ? "%20" : encodeURIComponent(ch)));
    const openStack = [];
    const bad = new Set();
    for (let i = 0; i < s.length; i++) {
      const ch = s[i];
      if (ch === "(") openStack.push(i);
      else if (ch === ")") {
        if (openStack.length) openStack.pop();
        else bad.add(i);
      }
    }
    for (let i = 0; i < openStack.length; i++) bad.add(openStack[i]);
    if (!bad.size) return s;
    let out = "";
    for (let i = 0; i < s.length; i++) {
      out += bad.has(i) ? (s[i] === "(" ? "%28" : "%29") : s[i];
    }
    return out;
  }
  function stripPastedZeroWidth(s) {
    let out = String(s || "").replace(/[\u200B\u200C\u2060\uFEFF]/g, "");
    if (!out.includes("\u200D")) return out;
    const cps = [...out];
    const kept = [];
    const isEmojiCp = (cp) => {
      const v = cp ? cp.codePointAt(0) : 0;
      return v >= 0x2600 && (v <= 0x27BF || v >= 0x1F000 || v === 0xFE0F);
    };
    for (let i = 0; i < cps.length; i++) {
      if (cps[i] === "\u200D" && !(isEmojiCp(cps[i - 1]) && isEmojiCp(cps[i + 1]))) continue;
      kept.push(cps[i]);
    }
    return kept.join("");
  }
  function isLabelEquivalentToUrl(label, rawHref, parsedUrl) {
    const l = String(label || "").trim();
    const h = String(rawHref || "").trim();
    if (!l || !h) return false;
    if (l === h) return true;
    const stripSlash = (x) => x.replace(/\/+$/, "");
    if (stripSlash(l) === stripSlash(h)) return true;
    if (parsedUrl) {
      try {
        const lu = new URL(l);
        if (lu.href === parsedUrl.href || stripSlash(lu.href) === stripSlash(parsedUrl.href)) return true;
      } catch {}
    }
    return false;
  }
  function extractPastedRichLinks(html, plain) {
    const rawHtml = String(html || "");
    if (!rawHtml || !/<a\b/i.test(rawHtml) || typeof DOMParser !== "function") return null;
    let doc;
    try {
      doc = new DOMParser().parseFromString(rawHtml, "text/html");
    } catch {
      return null;
    }
    if (!doc || !doc.body) return null;

    const skipTags = new Set(["IMG", "SVG", "SCRIPT", "STYLE", "NOSCRIPT", "TEMPLATE", "HEAD", "META", "LINK", "TITLE", "IFRAME", "OBJECT", "EMBED"]);
    const blockTags = new Set(["BODY", "P", "DIV", "LI", "UL", "OL", "BLOCKQUOTE", "H1", "H2", "H3", "H4", "H5", "H6", "TR", "TABLE", "THEAD", "TBODY", "TFOOT", "SECTION", "ARTICLE", "HEADER", "FOOTER", "MAIN", "NAV", "ASIDE", "PRE", "HR", "DT", "DD", "DL", "FIGURE", "FIGCAPTION"]);
    const cellTags = new Set(["TD", "TH"]);

    const nextNonCommentSibling = (node) => {
      const parent = node?.parentNode;
      const kids = parent?.childNodes;
      if (!kids || !kids.length) return null;
      let found = false;
      for (let i = 0; i < kids.length; i++) {
        if (!found) {
          if (kids[i] === node) found = true;
          continue;
        }
        if (kids[i]?.nodeType !== 8) return kids[i];
      }
      return null;
    };

    const extractAnchorRawText = (anchorEl) => {
      let buf = "";
      const walkInner = (node) => {
        if (!node) return;
        if (node.nodeType === 3) {
          buf += node.nodeValue || "";
          return;
        }
        if (node.nodeType !== 1) return;
        const tag = String(node.tagName || "").toUpperCase();
        if (skipTags.has(tag)) return;
        if (tag === "BR") {
          buf += " ";
          return;
        }
        const isBlk = blockTags.has(tag);
        if (isBlk && buf && !/[\s\u00A0]$/.test(buf)) buf += " ";
        const kids = node.childNodes || [];
        for (let i = 0; i < kids.length; i++) walkInner(kids[i]);
        if (isBlk && buf && !/[\s\u00A0]$/.test(buf)) buf += " ";
      };
      const kids = anchorEl.childNodes || [];
      for (let i = 0; i < kids.length; i++) walkInner(kids[i]);
      return buf;
    };

    let out = "";
    let pendingBreak = false;
    let pendingCellTab = false;
    let afterLinkTrailSpace = false;
    const validLinks = [];

    const flushSeparators = () => {
      if (pendingBreak && out) {
        out += "\n";
        pendingBreak = false;
        pendingCellTab = false;
        afterLinkTrailSpace = false;
      } else if (pendingCellTab && out && !out.endsWith("\n")) {
        out += "\t";
        pendingCellTab = false;
        afterLinkTrailSpace = false;
      }
    };

    const walk = (node, inPre) => {
      if (!node) return;
      if (node.nodeType === 3) {
        let text = String(node.nodeValue || "").replace(/\r\n?/g, "\n");
        if (!text) return;
        if (inPre) {
          flushSeparators();
          out += text;
          afterLinkTrailSpace = false;
          return;
        }
        text = text.replace(/\u00A0/g, " ").replace(/[\u200B\uFEFF]/g, "");
        if (!text) return;
        const parentTag = String(node.parentNode?.tagName || "").toUpperCase();
        const nextSib = nextNonCommentSibling(node);
        const nextTag = nextSib?.nodeType === 1 ? String(nextSib.tagName || "").toUpperCase() : "";
        const atBlockStart = !out || out.endsWith("\n") || pendingBreak;
        const atBlockEnd = blockTags.has(nextTag) || (!nextSib && blockTags.has(parentTag));
        if (/^[\t\n ]+$/.test(text) && text.includes("\n")) {
          if (atBlockStart || atBlockEnd) return;
          text = " ";
        } else if (text.includes("\n")) {
          if (atBlockStart) text = text.replace(/^\n[\t ]*/, "");
          if (atBlockEnd) text = text.replace(/\n[\t ]*$/, "");
          if (!text) return;
        }
        if (afterLinkTrailSpace && text.startsWith(" ")) {
          text = text.slice(1);
          afterLinkTrailSpace = false;
          if (!text) return;
        }
        flushSeparators();
        out += text;
        afterLinkTrailSpace = false;
        return;
      }
      if (node.nodeType !== 1) return;
      const tag = String(node.tagName || "").toUpperCase();
      if (skipTags.has(tag)) return;
      if (tag === "BR") {
        flushSeparators();
        out += "\n";
        pendingBreak = false;
        afterLinkTrailSpace = false;
        return;
      }
      if (tag === "A" && !inPre) {
        const cleanedText = stripPastedZeroWidth(extractAnchorRawText(node)).replace(/[\u00A0\r\n\t ]+/g, " ");
        const label = cleanedText.trim();
        if (!label) return;
        const lead = cleanedText.startsWith(" ") ? " " : "";
        const trail = cleanedText.endsWith(" ") && cleanedText.length > 1 ? " " : "";
        const urlInfo = parseSafePastedHttpUrl(node.getAttribute?.("href") || "");
        flushSeparators();
        if (lead && !out.endsWith(" ") && !out.endsWith("\n")) out += lead;
        if (!urlInfo) {
          out += label;
        } else {
          const encodedHref = encodeMarkdownUrl(urlInfo.raw);
          validLinks.push({ raw: urlInfo.raw, encoded: encodedHref, parsedHref: urlInfo.parsed.href, parsed: urlInfo.parsed });
          if (isLabelEquivalentToUrl(label, urlInfo.raw, urlInfo.parsed)) {
            out += encodedHref;
          } else {
            const escapedLabel = label.replace(/([\[\]])/g, "\\$1");
            out += `[${escapedLabel}](${encodedHref})`;
          }
        }
        if (trail) {
          out += trail;
          afterLinkTrailSpace = true;
        } else {
          afterLinkTrailSpace = false;
        }
        return;
      }
      const isPre = inPre || tag === "PRE";
      const isBlock = blockTags.has(tag) && node !== doc.body;
      const isCell = cellTags.has(tag);
      if (isBlock && out && !out.endsWith("\n")) pendingBreak = true;
      const kids = node.childNodes || [];
      for (let i = 0; i < kids.length; i++) walk(kids[i], isPre);
      if (isBlock && out && !out.endsWith("\n")) pendingBreak = true;
      else if (isCell && out && !out.endsWith("\n")) pendingCellTab = true;
    };

    const rootKids = doc.body.childNodes || [];
    for (let i = 0; i < rootKids.length; i++) walk(rootKids[i], false);

    if (!validLinks.length || !out) return null;
    const plainStr = String(plain || "");
    if (plainStr) {
      const urlCharRe = /[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=-]/;
      const isInPlain = (item) => {
        if (plainStr.includes(item.raw) || plainStr.includes(item.encoded) || (item.parsedHref && plainStr.includes(item.parsedHref))) return true;
        if (item.raw.endsWith("/") && item.parsed.pathname === "/" && !item.parsed.search && !item.parsed.hash) {
          const noTrail = item.raw.slice(0, -1);
          let idx = plainStr.indexOf(noTrail);
          while (idx >= 0) {
            const nextCh = plainStr[idx + noTrail.length] || "";
            if (!nextCh || !urlCharRe.test(nextCh)) return true;
            idx = plainStr.indexOf(noTrail, idx + 1);
          }
        }
        return false;
      };
      if (validLinks.every(isInPlain)) return null;
    }
    return out;
  }
  function insertPastedText(ta, text) {
    if (!ta || ta.readOnly || ta.disabled) return false;
    const converted = String(text ?? "");
    const before = String(ta.value ?? "");
    const start = typeof ta.selectionStart === "number" ? ta.selectionStart : before.length;
    const end = typeof ta.selectionEnd === "number" ? ta.selectionEnd : start;
    const expected = before.slice(0, start) + converted + before.slice(end);
    if (typeof document !== "undefined" && typeof document.execCommand === "function") {
      try {
        if (document.activeElement !== ta && typeof ta.focus === "function") {
          ta.focus({ preventScroll: true });
        }
        if (!document.activeElement || document.activeElement === ta) {
          const ok = document.execCommand("insertText", false, converted);
          if (ok && String(ta.value ?? "") === expected) return true;
        }
      } catch {}
    }
    if (typeof ta.setRangeText === "function") {
      ta.setRangeText(converted, start, end, "end");
    } else {
      ta.value = expected;
      const caret = start + converted.length;
      try { ta.setSelectionRange?.(caret, caret); } catch {}
    }
    try {
      ta.dispatchEvent?.(new Event("input", { bubbles: true }));
    } catch {}
    return true;
  }
  function replaceUserMarkdownLinks(escaped, keep) {
    if (!escaped || !escaped.includes("](")) return escaped;
    let out = "";
    const n = escaped.length;
    for (let i = 0; i < n; ) {
      if (escaped[i] === "[") {
        let j = i + 1;
        let closeBracket = -1;
        while (j < n) {
          const ch = escaped[j];
          if (ch === "\n" || ch === "\r" || ch === "\u0001") break;
          if (ch === "\\" && j + 1 < n && (escaped[j + 1] === "[" || escaped[j + 1] === "]")) {
            j += 2;
            continue;
          }
          if (ch === "[") break;
          if (ch === "]") {
            closeBracket = j;
            break;
          }
          j++;
        }
        if (closeBracket > i + 1 && closeBracket + 1 < n && escaped[closeBracket + 1] === "(") {
          let k = closeBracket + 2;
          let depth = 1;
          let closeParen = -1;
          while (k < n) {
            const ch = escaped[k];
            if (ch === "\n" || ch === "\r" || ch === " " || ch === "\t" || ch === "\u0001") break;
            if (ch === "(") depth++;
            else if (ch === ")") {
              depth--;
              if (depth === 0) {
                closeParen = k;
                break;
              }
            }
            k++;
          }
          if (closeParen > closeBracket + 2) {
            const rawUrlEsc = escaped.slice(closeBracket + 2, closeParen);
            const rawUrl = unesc(rawUrlEsc).replace(/[\u0000-\u001f\u007f]+/g, "").trim();
            if (/^#(e\d+)$/.test(rawUrl) && !(i > 0 && escaped[i - 1] === "!")) {
              const rawLabelEsc = escaped.slice(i + 1, closeBracket);
              const labelRaw = unesc(rawLabelEsc).replace(/\\([\[\]])/g, "$1").trim();
              if (labelRaw && labelRaw.length <= 40) {
                out += keep(renderInlineCitePill(labelRaw, rawUrl.slice(1)));
                i = closeParen + 1;
                continue;
              }
            }
            const urlInfo = (!/[\s<>"]/.test(rawUrl) ? parseSafePastedHttpUrl(rawUrl) : null);
            if (urlInfo && !isNonUrlLocalHost(urlInfo.parsed.hostname)) {
              const rawLabelEsc = escaped.slice(i + 1, closeBracket);
              const labelRaw = unesc(rawLabelEsc).replace(/\\([\[\]])/g, "$1");
              if (labelRaw.trim()) {
                if (isLabelEquivalentToUrl(labelRaw, urlInfo.raw, urlInfo.parsed)) {
                  const ent = parseGitEntityUrl(urlInfo.raw);
                  if (ent) {
                    out += keep(renderGitEntityPill(urlInfo.raw, ent));
                    i = closeParen + 1;
                    continue;
                  }
                }
                const eu = esc(urlInfo.raw);
                out += keep(`<a class="url" href="${eu}" target="_blank" rel="noopener noreferrer" title="${eu}">${esc(labelRaw)}</a>`);
                i = closeParen + 1;
                continue;
              }
            }
          }
        }
      }
      out += escaped[i];
      i++;
    }
    return out;
  }

  function bindFiles(form, machine, opts = {}) {
    const box = $(".files", form), picker = $('input[type="file"]', form);
    if (!box || !picker) return;
    form._files = [];
    const iconFor = (f) => (f.isImage ? IMG_SVG : VIDEO_EXT.test(f.name || "") || (f.mime || "").startsWith("video/") ? VIDEO_SVG : FILE_SVG);
    const uploadLabelOf = (f) => {
      if (f.err) return f.errTag || tx("up.failTag", "失败");
      if (f.path) return fmtSize(f.size);
      if (f.phase === "processing") return tx("up.processing", "处理中…");
      if (f.determinate) return `${f.pct}%`;
      return tx("up.uploading", "上传中");
    };
    const uploadTipOf = (f) => {
      if (f.err) return f.err;
      if (f.path) return f.path;
      if (f.phase === "processing") return tx("up.processingTip", "已传完，正在等待服务端保存…");
      if (f.determinate) return tx("up.uploadingPct", "上传中 {pct}%", { pct: f.pct });
      return tx("up.uploadingEllipsis", "上传中…");
    };
    const progressScaleOf = (f) => {
      if (f.phase === "processing") return 1;
      if (!f.determinate) return 0;
      return Math.max(0, Math.min(1, Math.round((f.progress || 0) * 1000) / 1000));
    };
    const draw = () => {
      box.hidden = !form._files.length;
      box.innerHTML = form._files.map((f, i) => {
        const busy = !f.err && !f.path;
        const isProc = busy && f.phase === "processing";
        const cls = f.err ? "err" : busy ? (isProc ? "busy is-proc" : "busy") : "";
        const tip = uploadTipOf(f);
        const status = uploadLabelOf(f);
        const media = (f.thumb && !f.thumbFailed)
          ? `<img class="fi-thumb" src="${f.thumb}" alt="" data-fi="${i}">`
          : iconFor(f);
        const retryBtn = (f.err && f.retryable && f.blob)
          ? `<button type="button" class="retry" data-retry="${i}" title="${esc(tx("up.retryTitle", "重新上传"))}" aria-label="${esc(tx("up.retryAria", "重新上传 {name}", { name: f.name }))}">${esc(tx("common.retry", "重试"))}</button>`
          : "";
        const rmTitle = busy ? tx("up.cancelTitle", "取消上传") : tx("common.remove", "移除");
        const rmAria = busy
          ? tx("up.cancelAria", "取消上传 {name}", { name: f.name })
          : tx("up.removeAria", "移除 {name}", { name: f.name });
        let progHtml = "";
        if (busy) {
          const det = !!f.determinate;
          const scale = progressScaleOf(f);
          const pCls = isProc ? "fi-prog is-proc" : det ? "fi-prog" : "fi-prog is-indet";
          const ariaNow = (det || isProc) ? ` aria-valuenow="${isProc ? 100 : f.pct}"` : "";
          const fillStyle = (det || isProc) ? ` style="transform:scaleX(${scale})"` : "";
          progHtml = `<span class="${pCls}" role="progressbar" aria-valuemin="0" aria-valuemax="100"${ariaNow} aria-label="${esc(tip)}"><span class="fi-prog-fill"${fillStyle}></span></span>`;
          f._paintKey = `${f.phase}|${det ? 1 : 0}|${scale}|${status}`;
        } else {
          f._paintKey = "";
        }
        return `<span class="file${cls ? " " + cls : ""}" data-fid="${esc(f.id)}" title="${esc(tip)}">${media}<span class="fn">${esc(f.name)}</span><span class="fs">${esc(status)}</span>${retryBtn}<button type="button" class="rm" data-rm="${i}" title="${esc(rmTitle)}" aria-label="${esc(rmAria)}">×</button>${progHtml}</span>`;
      }).join("");
      opts.onChange?.(form._files);
    };
    const patchProgress = (f) => {
      if (f.removed || !f.uploading || !form._files.includes(f)) return;
      const label = uploadLabelOf(f);
      const scale = progressScaleOf(f);
      const phase = f.phase;
      const det = !!f.determinate;
      const paintKey = `${phase}|${det ? 1 : 0}|${scale}|${label}`;
      if (f._paintKey === paintKey) return;
      f._paintKey = paintKey;
      const chip = box.querySelector?.(`.file[data-fid="${f.id}"]`);
      if (chip && chip.dataset?.fid === f.id) {
        const tip = uploadTipOf(f);
        chip.title = tip;
        chip.classList?.toggle?.("is-proc", phase === "processing");
        const fsEl = chip.querySelector?.(".fs");
        if (fsEl && fsEl.textContent !== label) fsEl.textContent = label;
        const progEl = chip.querySelector?.(".fi-prog");
        if (progEl) {
          progEl.classList?.toggle?.("is-indet", !det && phase !== "processing");
          progEl.classList?.toggle?.("is-proc", phase === "processing");
          progEl.setAttribute?.("aria-label", tip);
          if (det || phase === "processing") {
            progEl.setAttribute?.("aria-valuenow", String(phase === "processing" ? 100 : f.pct));
          } else {
            progEl.removeAttribute?.("aria-valuenow");
          }
        }
        const fillEl = chip.querySelector?.(".fi-prog-fill");
        if (fillEl?.style) {
          if (det || phase === "processing") fillEl.style.transform = `scaleX(${scale})`;
          else fillEl.style.transform = "";
        }
        return;
      }
      draw();
    };
    let lastOfflineFallbackToastAt = 0;
    const notifyOfflineFallback = (offlineId) => {
      const now = Date.now();
      if (now - lastOfflineFallbackToastAt < 1800) return;
      lastOfflineFallbackToastAt = now;
      toast(tx("up.offlineFallbackHub", "{machine} 当前离线，附件已暂存到 Hub 本机", { machine: machineOfflineLabel(offlineId) }));
    };
    const uploadEntry = async (f) => {
      if (f.removed || !f.blob) return;
      f.uploading = true;
      f.phase = "uploading";
      f.progress = 0;
      f.pct = 0;
      f.determinate = false;
      f._paintKey = "";
      f.err = "";
      f.errTag = "";
      f.retryable = false;
      if (form._files.includes(f)) draw();
      let m = machine() || "";
      let fellBackFrom = "";
      if (opts.fallbackToHubOnOffline && m && !isMachineOnline(m)) {
        fellBackFrom = m;
        m = "";
      }
      let activeAbort = null;
      const setAbort = (handle) => {
        activeAbort = handle;
        f.abort = handle;
      };
      const sendTo = async (targetMach) => {
        f.machine = targetMach || "";
        const up = routeReq(`/api/uploads?name=${encodeURIComponent(f.name)}${targetMach ? "&machine=" + encodeURIComponent(targetMach) : ""}`);
        const res = await authUpload(up, f.blob, {
          setAbort,
          isAborted: () => !!f.removed,
          onReset: () => {
            if (f.removed) return;
            f.phase = "uploading";
            f.progress = 0;
            f.pct = 0;
            f.determinate = false;
            patchProgress(f);
          },
          onProgress: (ev) => {
            if (f.removed) return;
            const loaded = Number(ev?.loaded) || 0;
            const total = (ev?.lengthComputable && ev.total > 0)
              ? Number(ev.total)
              : (f.size > 0 && loaded <= f.size * 1.1 ? f.size : 0);
            if (total > 0) {
              const raw = Math.max(0, Math.min(1, loaded / total));
              f.determinate = true;
              if (raw >= 1) {
                f.progress = 1;
                f.pct = 99;
                f.phase = "processing";
              } else {
                f.progress = raw;
                f.pct = Math.min(99, Math.max(0, Math.round(raw * 100)));
                f.phase = "uploading";
              }
            } else {
              f.determinate = false;
              f.phase = "uploading";
            }
            patchProgress(f);
          },
          onUploadLoad: () => {
            if (f.removed || f.path || f.err) return;
            f.determinate = true;
            f.progress = 1;
            f.pct = 99;
            f.phase = "processing";
            patchProgress(f);
          },
        });
        return { up, res };
      };
      try {
        let { up, res } = await sendTo(m);
        if (f.removed) return;
        if (opts.fallbackToHubOnOffline && m && !res.ok && isOfflineMachineUploadResp(res)) {
          fellBackFrom = m;
          m = "";
          ({ up, res } = await sendTo(""));
          if (f.removed) return;
        }
        if (res.status === 401 && !up.hub) {
          const info = friendlyUploadError(null, 401, res.data?.error || res.statusText, up.hub, res.data);
          f.err = info.msg;
          f.errTag = info.tag;
          f.retryable = false;
          f.phase = "error";
          showLogin();
          return;
        }
        const d = res.data || {};
        if (!res.ok) {
          const info = friendlyUploadError(null, res.status, d.error || res.statusText, up.hub, d);
          if (!f.removed) {
            f.err = info.msg;
            f.errTag = info.tag;
            f.retryable = info.retryable && !!f.blob;
            f.phase = "error";
            toast(`${shortFileName(f.name)}：${f.err}`, "attn");
          }
          return;
        }
        if (!f.removed) {
          f.path = d.path;
          f.progress = 1;
          f.pct = 100;
          f.phase = "done";
          if (typeof d.size === "number" && d.size > 0) f.size = d.size;
          if (f.path && Number(d.w) > 0 && Number(d.h) > 0 && !thumbDims.has(f.path)) {
            thumbDims.set(f.path, { w: Number(d.w), h: Number(d.h) });
          }
          if (f.isImage && f.path && f.blob && !thumbs.get(f.path)) {
            try {
              thumbs.set(f.path, URL.createObjectURL(f.blob));
            } catch {}
          }
          if (fellBackFrom) notifyOfflineFallback(fellBackFrom);
        }
      } catch (err) {
        if (f.removed || err?.aborted) return;
        const info = friendlyUploadError(err, 0, "", false);
        f.err = info.msg;
        f.errTag = info.tag;
        f.retryable = info.retryable && !!f.blob;
        f.phase = "error";
        toast(`${shortFileName(f.name)}：${f.err}`, "attn");
      } finally {
        if (f.abort === activeAbort) f.abort = null;
        f.uploading = false;
        if (!f.removed && form._files.includes(f)) draw();
      }
    };
    const addEntries = (entries, source = "pick") => {
      let pasteClipReadUsed = false;
      for (const entry of entries) {
        const cands = entry.candidates || [];
        if (!cands.length) continue;
        // Read transient clipboard/drop file handles synchronously.
        const attempts = cands.map((c) => startReadCandidate(c, source));
        const primary = cands.find((c) => c.file && !isSyntheticClipImg(c.file))?.file
          || cands[0].file
          || cands[0].prebuilt;
        const primaryMime = guessMime(primary) || String(primary?._itemType || "").toLowerCase();
        const f = {
          id: "fi" + (++fileChipSeq),
          name: primary?.name || (isImageFile(primary) || primaryMime.startsWith("image/") ? tx("up.pastedImgPng", "粘贴的图片.png") : tx("up.file", "文件")),
          size: primary?.size || 0,
          isImage: isImageFile(primary) || primaryMime.startsWith("image/"),
          thumb: "",
          thumbFailed: false,
          blob: null,
          mime: primaryMime,
          machine: "",
          path: "",
          err: "",
          errTag: "",
          retryable: false,
          uploading: true,
          phase: "preparing",
          progress: 0,
          pct: 0,
          determinate: false,
          _paintKey: "",
          removed: false,
          abort: null,
        };
        f.done = (async () => {
          const results = await Promise.all(attempts);
          if (f.removed) return;
          // 1) Prefer readable clipboardData file items first.
          const goodFile = results.filter((r) => r.ok && !r.fromHtml);
          let winner = goodFile.find((r) => !r.synthetic && r.sniffed)
            || goodFile.find((r) => r.sniffed)
            || goodFile.find((r) => !r.synthetic && !isUnpreviewableImage(r.type))
            || goodFile[0];
          const tooBig = !winner && results.some((r) => r.reason === "too-large");
          // 2) Fallback to navigator.clipboard.read() bitmap.
          if (!winner && !tooBig && source === "paste" && f.isImage && !pasteClipReadUsed) {
            pasteClipReadUsed = true;
            winner = await readClipboardBitmapFallback(f.name);
            if (f.removed) return;
          }
          // 3) Final fallback: text/html data:image/ embedded bitmap.
          if (!winner && !tooBig) {
            winner = results.find((r) => r.ok && r.fromHtml) || null;
          }
          if (!winner) {
            const info = tooBig
              ? { msg: tx("up.tooBig", "文件太大了（最多 25 MB）"), tag: tx("up.tooBigTag", "过大") }
              : readFailInfo(source, f.isImage);
            f.err = info.msg;
            f.errTag = info.tag;
            f.retryable = false;
            f.uploading = false;
            toast(`${shortFileName(f.name)}：${f.err}`, "attn");
            draw();
            return;
          }
          f.blob = winner.blob;
          f.size = winner.size;
          f.mime = winner.type;
          f.isImage = (winner.type || "").startsWith("image/") || f.isImage;
          if (winner.synthetic && results.length > 1) {
            f.name = swapExtForMime(f.name, winner.type);
          } else if (winner.name) {
            f.name = winner.name;
          }
          if (f.isImage && !f.thumbFailed && !isUnpreviewableImage(f.mime)) {
            try { f.thumb = URL.createObjectURL(f.blob); } catch { f.thumb = ""; }
          }
          draw();
          await uploadEntry(f);
        })();
        form._files.push(f);
      }
      draw();
    };
    const add = (list, source = "pick") => addEntries(list.map((file) => ({ candidates: [{ file }] })), source);
    $(".attach", form)?.addEventListener("click", (ev) => {
      ev?.preventDefault?.();
      try { picker.value = ""; } catch {}
      if (typeof picker.showPicker === "function") {
        try { picker.showPicker(); return; } catch {}
      }
      picker.click();
    });
    picker.addEventListener("change", () => {
      add([...picker.files], "pick");
      picker.value = "";
      if (document.activeElement === picker) picker.blur?.();
      reconcileMobileViewportAfterReturn({ afterExternalReturn: true });
    });
    picker.addEventListener("cancel", () => {
      if (document.activeElement === picker) picker.blur?.();
      reconcileMobileViewportAfterReturn({ afterExternalReturn: true });
    });
    box.addEventListener("error", (e) => {
      const img = e.target;
      if (!img || img.tagName !== "IMG") return;
      const idx = +(img.dataset?.fi ?? -1);
      const f = form._files[idx];
      if (f) {
        if (f.thumb) { try { URL.revokeObjectURL(f.thumb); } catch {} f.thumb = ""; }
        f.thumbFailed = true;
        draw();
      } else {
        const wrap = document.createElement("span");
        wrap.innerHTML = IMG_SVG;
        if (wrap.firstElementChild) img.replaceWith(wrap.firstElementChild);
      }
    }, true);
    box.addEventListener("click", (e) => {
      const retryBtn = e.target.closest?.("[data-retry]");
      if (retryBtn) {
        const f = form._files[+retryBtn.dataset.retry];
        if (!f || !f.blob || f.uploading) return;
        f.done = uploadEntry(f);
        return;
      }
      const rmBtn = e.target.closest?.("[data-rm]");
      if (!rmBtn) return;
      const [f] = form._files.splice(+rmBtn.dataset.rm, 1);
      if (f) {
        f.removed = true;
        try { f.abort?.abort(); } catch {}
        if (f.thumb) { try { URL.revokeObjectURL(f.thumb); } catch {} f.thumb = ""; }
        f.blob = null;
      }
      draw();
    });
    const ta = opts.input || $("textarea", form);
    const handlePaste = (e) => {
      const dt = e.clipboardData;
      const rawFiles = collectTransferFiles(dt);
      const html = dt?.getData?.("text/html") || "";
      const plain = dt?.getData?.("text/plain") || "";
      const htmlImgs = extractHtmlDataImages(html);
      if (rawFiles.length) {
        e.preventDefault();
        addEntries(buildTransferEntries(rawFiles, htmlImgs, "paste"), "paste");
        return;
      }
      if (!plain.trim() && htmlImgs.length) {
        e.preventDefault();
        addEntries(buildTransferEntries([], htmlImgs, "paste"), "paste");
        return;
      }
      if (!plain.trim() && /<img\b[^>]*\bsrc\s*=/i.test(html)) {
        e.preventDefault();
        readClipboardBitmapFallback(tx("up.pastedImgPng", "粘贴的图片.png")).then((rec) => {
          if (rec?.ok) addEntries([{ candidates: [{ prebuilt: rec }] }], "paste");
          else toast(tx("up.pasteStaleToast", "剪贴板里的图片已失效或受限，请重新复制或直接拖入/选择文件"), "attn");
        });
        return;
      }
      const richText = extractPastedRichLinks(html, plain);
      if (richText !== null && insertPastedText(ta, richText)) {
        e.preventDefault();
        form._syncComposerUI?.();
        return;
      }
      if (plain.trim()) {
        Promise.resolve().then(() => { if (ta && ta.isConnected !== false) form._syncComposerUI?.(); });
      }
    };
    form._handlePaste = handlePaste;
    ta?.addEventListener("paste", handlePaste);
    form.addEventListener("dragover", (e) => { if (hasDragFiles(e.dataTransfer)) { e.preventDefault(); form.classList.add("drop"); } });
    form.addEventListener("dragleave", (e) => { if (!e.relatedTarget || !form.contains?.(e.relatedTarget)) form.classList.remove("drop"); });
    form.addEventListener("drop", (e) => {
      form.classList.remove("drop");
      const dt = e.dataTransfer;
      const rawFiles = collectTransferFiles(dt);
      const html = dt?.getData?.("text/html") || "";
      const htmlImgs = extractHtmlDataImages(html);
      if (!rawFiles.length && !htmlImgs.length) return;
      e.preventDefault();
      addEntries(buildTransferEntries(rawFiles, htmlImgs, "drop"), "drop");
    });
    form._takeFiles = () => { const taken = form._files; form._files = []; draw(); return taken; };
    form._restoreFiles = (files) => { if (!files?.length) return; form._files = [...files, ...form._files]; draw(); };
    form._revokeFiles = (files) => {
      (files || []).forEach((f) => {
        if (f.thumb) { try { URL.revokeObjectURL(f.thumb); } catch {} f.thumb = ""; }
        f.blob = null;
      });
    };
    form._clearFiles = () => {
      form._files.forEach((f) => { f.removed = true; try { f.abort?.abort(); } catch {} });
      form._revokeFiles(form._files);
      form._files = [];
      draw();
    };
  }
  function formatWithFiles(files, text) {
    if (!files?.length) return text;
    return (text.trim() ? text.trim() + "\n\n" : "") + "附件：\n" + files.map((f) => f.path).join("\n");
  }
  async function withFiles(files, text) {
    if (!files?.length) return text;
    await Promise.all(files.map((f) => f.done));
    if (files.some((f) => f.err)) throw new Error(fileErrHint(files));
    const ready = files.filter((f) => f.path);
    if (ready.length !== files.length) throw new Error(tx("up.failed", "上传失败，请稍后重试"));
    return formatWithFiles(ready, text);
  }
  // Images a Collie message points at (a screenshot a worker took) show
  // under it, so you need not open each one.
  const IMG_PATH = /(?:^|[\s(（`"'：:，、,;；>])((?:~|\/)[^\s`"'()（）<>，、,;；]*\.(?:png|jpe?g|gif|webp|svg))(?=$|[\s)）`"'，。、,;；!?！？])/gim;
  function isLocalDiskPathToken(p) {
    const s = String(p || "").trim();
    if (!s) return false;
    if (s.charAt(0) === "~") return true;
    if (s.charAt(0) === "/") return !s.startsWith("//") && s.slice(1).includes("/");
    return false;
  }
  function extractImagePaths(t) {
    const clean = stripFencedBlocks(String(t || ""), " ")
      .replace(/!\[[^\]\n]*\]\([^)\n]+\)/g, " ")
      .replace(/https?:\/\/[^\s<>()]+/gi, " ");
    return [...new Set([...clean.matchAll(IMG_PATH)].map((m) => m[1]))]
      .filter(isLocalDiskPathToken)
      .slice(0, 24);
  }
  function imagesIn(t) {
    const ps = extractImagePaths(t);
    return ps.length ? renderMdGallery(ps.map((p) => ({ path: p, alt: "" }))) : "";
  }
  function explicitImagePathSet(files) {
    if (!Array.isArray(files) || !files.length) return null;
    let set = null;
    for (const raw of files) {
      const p = String(raw || "").trim();
      if (!p || /^https?:\/\//i.test(p) || /\/\.collie\/router\/(?:memory|dreams)\//i.test(p)) continue;
      const name = p.split("/").pop() || p;
      if (!IMG_EXT.test(name)) continue;
      if (!set) set = new Set();
      set.add(p.toLowerCase());
    }
    return set;
  }
  function renderCollieBody(t, files = null, peerNote = false) {
    if (peerNote) {
      const clean = String(t ?? "").replace(
        /^(\*\*[^\n]+\*\*\s*发来(?:协查|协助|交接|知会|回信|回执))（#[^）\n]+）\s*·\s*(\*仅留便签)/,
        "$1 · $2"
      );
      return md(clean);
    }
    const excludePathImages = explicitImagePathSet(files);
    return md(t, excludePathImages ? { includePathImages: true, excludePathImages } : { includePathImages: true });
  }
  // Markdown as one plain line, for quotes: no marks, list dashes or breaks.
  const plainLine = (t) => (t || "").split("\n").map((l) => l.replace(/^\s*(?:[-*+]|\d+\.|#+|>)\s+/, "").replace(/^\[!(?:NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*/i, "").replace(/<\/?(?:details(?:\s+open(?:\s*=\s*(?:"(?:open)?"|'(?:open)?'|open))?)?|summary)>/gi, " ").replace(/(?<!\\)<br[ \t]*(?:\/[ \t]*)?>/gi, " ").replace(/^\[[ xX~*!]\]\s+/, "").trim()).filter(Boolean).join(" ")
    .replace(/\\([!"#$%&'()*+,\-.\/:;<=>?@\[\\\]^_`{|}~])/g, "$1")
    .replace(/<kbd>([^<\n]{1,64})<\/kbd>/gi, "$1")
    .replace(/(?<!!)\[!(?:ok|warn|danger|info):([^\[\]\n]{1,48})\]/gi, (_, lbl) => lbl.trim())
    .replace(MD_MARK_RE, "$1")
    .replace(/\*\*|__|~~|`/g, "").replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/[ \t]{2,}/g, " ");
  // A user message's attachments: images as thumbnails, other files by name
  // (not server paths).
  const linkUserFiles = (escaped) => {
    const stash = [];
    const keep = (h) => `\u0001${stash.push(h) - 1}\u0001`;
    let out = replaceUserMarkdownLinks(String(escaped || "").replace(/[\u0000\u0001]/g, ""), keep)
      .replace(URL_RE, (m) => {
        const hit = linkifyUrlMatch(m);
        return hit ? keep(hit.anchor) + hit.suffix : m;
      })
      .replace(FILE_LINE_RE, (m) => {
        const fref = parseFileLineRef(unesc(m));
        return fref ? keep(renderFileLinePill(fref)) : m;
      })
      .replace(FILE_RE, (full, pre, p) => {
        const rawP = unesc(p);
        if (isNonLinkLocalPath(rawP)) return full;
        return `${pre}${keep(renderInlineFilePathLink(rawP, p, false))}`;
      });
    while (out.includes("\u0001")) out = out.replace(/\u0001(\d+)\u0001/g, (_, n) => stash[+n]);
    return out;
  };
  function splitUserAttachmentBlock(raw) {
    let t = String(raw || "");
    let suffix = "";
    const pickCut = t.indexOf("\n\n[The human picked");
    if (pickCut >= 0) {
      suffix = t.slice(pickCut);
      t = t.slice(0, pickCut);
    }
    const looksLikePath = (line) => /^(?:\/|~\/|\.\.?\/|[A-Za-z]:\\)/.test(line);
    let body = t;
    let paths = [];
    const mlIdx = t.lastIndexOf("附件：\n");
    const mlAltIdx = t.lastIndexOf("附件:\n");
    const blockIdx = Math.max(mlIdx, mlAltIdx);
    if (blockIdx >= 0 && (blockIdx === 0 || t[blockIdx - 1] === "\n")) {
      const after = t.slice(blockIdx + 4);
      const cand = after.split("\n").map((p) => p.trim()).filter(Boolean);
      if (cand.length > 0 && cand.every((line) => !line.startsWith("[The human picked"))) {
        body = t.slice(0, blockIdx).trimEnd();
        paths = cand;
      }
    } else {
      const m = t.match(/(?:^|\n)附件[：:][ \t]*((?:\/|~\/)[^\n]*(?:\n(?:\/|~\/)[^\n]*)*)\s*$/);
      if (m && m[1]) {
        const cand = m[1].split("\n").map((p) => p.trim()).filter((line) => line && looksLikePath(line));
        if (cand.length > 0) {
          body = t.slice(0, m.index).trimEnd();
          paths = cand;
        }
      }
    }
    return { body, paths, suffix };
  }
  function parseUserParts(raw) {
    const split = splitUserAttachmentBlock(raw);
    let bodyRaw = split.body;
    const imgs = [];
    const videos = [];
    const files = [];
    const seen = new Set();
    const pushUnique = (rawPath) => {
      const p = String(rawPath || "").trim();
      if (!p) return;
      const k = p.toLowerCase();
      if (seen.has(k)) return;
      seen.add(k);
      if (IMG_EXT.test(p)) imgs.push(p);
      else if (VIDEO_EXT.test(p)) videos.push(p);
      else files.push(p);
    };
    if (bodyRaw.includes("[image:")) {
      bodyRaw = bodyRaw.replace(IMG_TOKEN, (_, p) => {
        if (p) pushUnique(p);
        return "";
      }).replace(/^\n+|\n+$/g, "");
    }
    for (const p of split.paths) pushUnique(p);
    const textHtml = bodyRaw ? linkUserFiles(esc(bodyRaw)) : "";
    const attHtml = files.length
      ? `<div class="att">${files.map((p) => renderUserFileChipHtml(p)).join("")}</div>`
      : "";
    const videoHtml = videos.length
      ? renderVideoGroupHtml(videos, "mine-videos")
      : "";
    return {
      imgs,
      videos,
      files,
      bodyRaw,
      textHtml,
      attHtml,
      videoHtml,
      hasBubbleContent: !!textHtml,
      hasAttachments: !!(imgs.length || videos.length || files.length),
    };
  }
  function renderUserMedia(imgs) {
    if (!imgs.length) return "";
    const isSingle = imgs.length === 1;
    const gridCls = isSingle ? "is-single"
      : (imgs.length === 2 || imgs.length === 4) ? "is-grid-2"
      : "is-grid-3";
    if (isSingle) {
      return `<div class="mine-media ${gridCls}" data-count="1"><span class="thumbs">${thumbBtn(imgs[0], { single: true })}</span></div>`;
    }
    const items = imgs.map((p) => ({ path: p }));
    const { html, layoutSig, width } = buildJustifiedRowsHtml(items, (it, _idx, aspect) => {
      const p = it.path;
      const clampedCls = aspect?.clamped ? " is-clamped" : "";
      const pendAttr = aspect && !aspect.known ? ' data-ar-pending="1"' : "";
      const tileStyle = aspect ? ` style="--tile-ar:${Number(aspect.ar.toFixed(6))}"` : "";
      return `<button type="button" class="thumb${clampedCls}" data-img="${esc(p)}" aria-label="${esc(tx("file.viewImgTip", "查看大图 {name}", { name: p.split("/").pop() || tx("lb.image", "图片") }))}"${pendAttr}${tileStyle}><img alt="" decoding="async" draggable="false"${thumbImgAttrs(p)}></button>`;
    }, "mine", "span");
    return `<div class="mine-media ${gridCls}" data-count="${imgs.length}" data-justified="1" data-gal-kind="mine" data-gal-w="${width}" data-gal-layout="${esc(layoutSig)}"><span class="thumbs">${html}</span></div>`;
  }
  function renderUserAttachments(parts) {
    if (!parts) return "";
    return renderUserMedia(parts.imgs) + (parts.videoHtml || "") + (parts.attHtml || "");
  }
  function userText(t) {
    const parts = parseUserParts(t);
    const imgsHtml = parts.imgs.length ? `<span class="thumbs">${parts.imgs.map((p) => thumbBtn(p)).join("")}</span>` : "";
    return (parts.textHtml || "") + imgsHtml + (parts.videoHtml || "") + (parts.attHtml || "");
  }

  function noteIMECompositionStart(el) {
    const tracker = trackIME(el);
    if (tracker) tracker.composing = true;
    return tracker;
  }
  function noteIMECompositionUpdate(el) {
    const tracker = trackIME(el);
    if (tracker) tracker.composing = true;
    return tracker;
  }
  function noteIMECompositionEnd(el, ev) {
    const tracker = trackIME(el);
    if (!tracker) return null;
    tracker.composing = false;
    tracker.lastCompositionEndAt = Date.now();
    tracker.lastCompositionEndTs = (typeof ev?.timeStamp === "number" && ev.timeStamp > 0) ? ev.timeStamp : null;
    return tracker;
  }
  function trackIME(el) {
    if (!el) return null;
    if (el._imeTracker) return el._imeTracker;
    const tracker = { composing: false, lastCompositionEndAt: 0, lastCompositionEndTs: null };
    el._imeTracker = tracker;
    el.addEventListener("compositionstart", () => { tracker.composing = true; });
    el.addEventListener("compositionupdate", () => { tracker.composing = true; });
    el.addEventListener("compositionend", (ev) => {
      tracker.composing = false;
      tracker.lastCompositionEndAt = Date.now();
      tracker.lastCompositionEndTs = (typeof ev?.timeStamp === "number" && ev.timeStamp > 0) ? ev.timeStamp : null;
    });
    el.addEventListener("blur", () => { tracker.composing = false; });
    return tracker;
  }
  function isIMEComposing(e, tracker) {
    return !!(e?.isComposing || e?.key === "Process" || e?.keyCode === 229 || e?.which === 229 || tracker?.composing);
  }
  function isPostCompositionSafariEnter(e, tracker) {
    if (!tracker) return false;
    if (e?.key !== "Enter" || e.shiftKey || e.metaKey || e.ctrlKey || e.altKey) return false;
    const windowMs = 80;
    if (tracker.lastCompositionEndTs !== null && typeof e?.timeStamp === "number" && e.timeStamp > 0) {
      return Math.abs(e.timeStamp - tracker.lastCompositionEndTs) < windowMs;
    }
    if (tracker.lastCompositionEndAt > 0) {
      const delta = Date.now() - tracker.lastCompositionEndAt;
      return delta >= -10 && delta < windowMs;
    }
    return false;
  }

  function bindComposer(form, input, send, machine, opts = {}) {
    if (!form || !input) return null;
    const growFn = opts.grow || grow;
    const btn = opts.sendBtn || $(".send", form);
    let sending = false;
    const hasUploading = () => !!(form._files || []).some((f) => f.uploading || (!f.path && !f.err));
    const syncBtn = () => {
      if (opts.syncSendBtn) opts.syncSendBtn(sending);
      else if (btn) btn.disabled = sending || btn.dataset?.onbGated === "1" || input.dataset?.onbGated === "1";
      if (btn) btn.classList?.toggle?.("is-wait-upload", !sending && !String(input.value || "").trim() && hasUploading());
    };
    const syncAfterTextChange = () => {
      growFn(input);
      syncBtn();
      opts.onDraftChange?.(input.value);
      if (opts.routerTyping) pulseSuperTyping({ hasDraft: !!String(input.value || "").trim(), uploading: hasUploading() });
    };
    form._syncComposerUI = syncAfterTextChange;
    if (machine) {
      bindFiles(form, machine, {
        input,
        fallbackToHubOnOffline: !!opts.fallbackToHubOnOffline,
        onChange: (files) => {
          syncBtn();
          opts.onFilesChange?.(files);
          if (opts.routerTyping) pulseSuperTyping({ hasDraft: !!String(input.value || "").trim(), uploading: hasUploading() });
        },
      });
    }
    const ime = trackIME(input);
    if (btn) {
      // Keep textarea focused & soft keyboard open on Send tap.
      btn.addEventListener("mousedown", (e) => {
        if (document.activeElement === input) e.preventDefault();
      });
      let sendTouch = null;
      btn.addEventListener("touchstart", (e) => {
        if (document.activeElement !== input || e.touches?.length !== 1) {
          sendTouch = null;
          return;
        }
        const t = e.touches[0];
        sendTouch = { id: t.identifier, x: t.clientX, y: t.clientY, moved: false };
      }, { passive: true });
      btn.addEventListener("touchmove", (e) => {
        if (!sendTouch || sendTouch.moved) return;
        const t = [...(e.touches || [])].find((x) => x.identifier === sendTouch.id);
        if (!t || Math.hypot(t.clientX - sendTouch.x, t.clientY - sendTouch.y) > 14) {
          sendTouch.moved = true;
        }
      }, { passive: true });
      btn.addEventListener("touchcancel", () => { sendTouch = null; }, { passive: true });
      btn.addEventListener("touchend", (e) => {
        const st = sendTouch;
        sendTouch = null;
        if (!st || st.moved || e.defaultPrevented || document.activeElement !== input) return;
        const t = [...(e.changedTouches || [])].find((x) => x.identifier === st.id);
        if (t && typeof btn.getBoundingClientRect === "function") {
          const r = btn.getBoundingClientRect();
          if (r.width > 0 && r.height > 0
            && (t.clientX < r.left - 12 || t.clientX > r.right + 12 || t.clientY < r.top - 12 || t.clientY > r.bottom + 12)) {
            return;
          }
        }
        // Prevent touchend default to keep iOS keyboard open.
        e.preventDefault();
        if (sending || btn.disabled) return;
        if (typeof form.requestSubmit === "function") form.requestSubmit();
        else form.dispatchEvent(new Event("submit", { cancelable: true }));
      }, { passive: false });
    }
    input.addEventListener("input", syncAfterTextChange);
    input.addEventListener("compositionend", syncAfterTextChange);
    if (opts.routerTyping) {
      input.addEventListener("blur", () => {
        if (typeof flushMainComposerDraft === "function") flushMainComposerDraft();
        if (!String(input.value || "").trim() && !hasUploading()) pulseSuperTyping({ hasDraft: false, uploading: false });
      });
    }
    input.addEventListener("keydown", (e) => {
      if (e.defaultPrevented) return;
      if (input.id === "super-input" && typeof handleSuperCiteSuggestKeydown === "function" && handleSuperCiteSuggestKeydown(e, ime)) return;
      if (e.key !== "Enter" || e.shiftKey) return;
      if (isIMEComposing(e, ime)) return;
      if (isPostCompositionSafariEnter(e, ime)) {
        e.preventDefault();
        return;
      }
      const mod = e.metaKey || e.ctrlKey;
      // "mod": Enter makes a new line and ⌘/Ctrl+Enter sends.
      if (prefs.sendKey() === "mod" ? mod : !mod) {
        e.preventDefault();
        if (e.repeat || sending || btn?.disabled) return;
        form.requestSubmit();
      }
    });
    form.addEventListener("submit", async (e) => {
      e.preventDefault();
      if (sending) return;
      const curFiles = form._files || [];
      if (curFiles.some((f) => f.err)) {
        toast(fileErrHint(curFiles), "attn");
        return;
      }
      const draft = input.value;
      if (!draft.trim() && curFiles.some((f) => f.uploading || (!f.path && !f.err))) {
        toast(tx("up.waitUploading", "附件还在上传中，请稍候完成再发送"), "attn");
        return;
      }
      if (!opts.allowEmpty && !draft.trim() && !curFiles.length) return;
      const keepFocusOnSend = !!opts.keepFocusOnSend && (
        document.activeElement === input || (!!btn && document.activeElement === btn)
      );
      let ctx;
      if (opts.beforeSend) {
        ctx = opts.beforeSend();
        if (ctx === false) return;
      }
      if (keepFocusOnSend && document.activeElement !== input) {
        input.focus?.({ preventScroll: true });
      }
      sending = true;
      syncBtn();
      const files = form._takeFiles ? form._takeFiles() : [];
      ime.composing = false;
      if (input.id === "super-input" || input.id === "td-input" || input.id === "wd-input") resetCompositionGuard();
      input.value = "";
      growFn(input);
      opts.onDraftChange?.("", ctx);
      if (keepFocusOnSend && document.activeElement !== input) {
        input.focus?.({ preventScroll: true });
      }
      try {
        const text = !files.length
          ? (opts.trim ? draft.trim() : draft)
          : files.every((f) => f.path && !f.uploading && !f.err)
            ? formatWithFiles(files, draft)
            : await withFiles(files, draft);
        seedUploadedThumbs(files);
        await send(text, ctx);
        form._revokeFiles?.(files);
      } catch (err) {
        const shouldRestoreHere = opts.onDraftRestore ? opts.onDraftRestore(draft, files, ctx) : true;
        if (shouldRestoreHere !== false) {
          if (draft) {
            input.value = input.value ? draft + "\n" + input.value : draft;
            growFn(input);
            opts.onDraftChange?.(input.value, ctx);
          }
          form._restoreFiles?.(files);
        }
        opts.onError?.(ctx);
        toast(err.message, "attn", err?.toastOpts || null);
      } finally {
        sending = false;
        syncBtn();
      }
    });
    syncBtn();
    return { isSending: () => sending, syncBtn };
  }

  bindComposer($("#composer"), $("#input"), (text) => sendMessageToPane(current, text, "detail"), () => (current || "").includes("@") ? current.slice(current.lastIndexOf("@") + 1) : "", { allowEmpty: true });

  // ───────────────────────────── menus
  document.addEventListener("click", (e) => {
    const opener = e.target.closest("[data-menu]");
    const clickedMoreInterrupt = !!e.target.closest?.('#more-menu [data-act="interrupt"]');
    const armingMoreInterrupt = !!(clickedMoreInterrupt && current && !isInterruptArmed("detail", current));
    const prevCollieMenuOpen = collieMenuOpen;
    $$(".menu").forEach((m) => {
      if ((!opener || m.id !== opener.dataset.menu) && !(armingMoreInterrupt && m.id === "more-menu")) {
        if (!m.hidden) m.hidden = true;
      }
    });
    if (!clickedMoreInterrupt && $("#more-menu")?.hidden) disarmInterrupt("detail");
    if (opener) {
      const m = $("#" + opener.dataset.menu);
      const willOpen = opener.dataset.menu === "collie-menu" ? !collieMenuOpen : !!m?.hidden;
      closeCollieThreadsPop({ sync: false });
      if (opener.dataset.menu === "collie-menu" && willOpen && superSearchOpen) {
        closeSuperSearchFn?.(false);
      }
      if (m && m.hidden !== !willOpen) m.hidden = !willOpen;
      if (m?.id === "more-menu" && m.hidden) disarmInterrupt("detail");
      collieMenuOpen = opener.dataset.menu === "collie-menu" ? willOpen : false;
    } else {
      collieMenuOpen = false;
    }
    if (prevCollieMenuOpen !== collieMenuOpen) syncNotebookVisibility();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      if (collieMenuOpen) {
        closeCollieMenus();
        syncNotebookVisibility();
      }
      const moreMenu = $("#more-menu");
      if (moreMenu && !moreMenu.hidden) {
        moreMenu.hidden = true;
        disarmInterrupt("detail");
      }
    }
  });

  const closingSessionKeys = new Set();
  function removeClosedFromStateSlice(s, matchFn) {
    if (!s) return s;
    const agents = Array.isArray(s.agents) ? s.agents.filter((a) => !matchFn(a)) : [];
    const shells = Array.isArray(s.shells) ? s.shells.filter((a) => !matchFn(a)) : [];
    if (agents.length === (s.agents || []).length && shells.length === (s.shells || []).length) return s;
    return { ...s, agents, shells };
  }
  async function closeLiveSession(opts = {}) {
    const paneHint = String(opts.paneId || opts.pane?.pane_id || "").trim();
    const v = opts.pane || (paneHint ? find(paneHint) : null) || null;
    const workerHint = String(opts.worker || "").trim();
    const byName = getWorkerLookup().byName;
    const supW = opts.supW
      || (v && !v.hub ? findWorkerForAgent(v) : null)
      || (workerHint ? byName.get(workerHint) : null)
      || null;
    const managedWorker = !!(supW && !supW.ended && (!v || !v.hub));
    const workerName = managedWorker ? (supW.name || workerHint) : "";
    const wsId = String(v?.workspace_id || opts.workspaceId || (managedWorker ? (supW?.workspace_id || "") : "")).trim();
    if (!managedWorker && !wsId) return false;
    const key = managedWorker ? ("w:" + workerName) : ("ws:" + wsId);
    if (closingSessionKeys.has(key)) return false;

    const displayName = v
      ? (v.is_agent ? title(v) : (v.workspace_label || wsId || base(tilde(v.cwd))))
      : (workerDisplayName(supW) || workerName || wsId);
    const confirmMsg = managedWorker
      ? tx("worker.stopSessionConfirm", "停止任务「{name}」并关闭会话？里面的后台进程会被结束。", { name: displayName })
      : tx("detail.closeWsConfirm", "关闭会话「{name}」？里面的后台进程会被结束。", { name: displayName });
    if (!confirm(confirmMsg)) return false;

    closingSessionKeys.add(key);
    try {
      if (managedWorker) {
        await api("/api/super/stop", { method: "POST", body: { worker: workerName } });
      } else {
        await api(`/api/workspaces/${encodeURIComponent(wsId)}/close`, { method: "POST", body: {} });
      }
      const targetPaneId = v?.pane_id || paneHint || supW?.pane_id || "";
      const matchClosed = (a) => {
        if (!a) return false;
        if (wsId && a.workspace_id && a.workspace_id === wsId) return true;
        if (targetPaneId && a.pane_id && a.pane_id === targetPaneId) return true;
        if (managedWorker && workerName && !a.hub && a.name === workerName) return true;
        return false;
      };
      if (v?.hub && remote.has(v.hub)) {
        const r = remote.get(v.hub);
        if (r?.state) r.state = removeClosedFromStateSlice(r.state, matchClosed);
        state = mergedState();
      } else {
        const nextLocal = removeClosedFromStateSlice(localState, matchClosed);
        if (nextLocal !== localState) setLocalState(nextLocal);
        state = removeClosedFromStateSlice(state, matchClosed);
      }
      if (managedWorker && workerName && Array.isArray(sup?.workers)) {
        let changedSup = false;
        const nextWorkers = sup.workers.map((x) => {
          if (x && x.name === workerName && !x.ended) {
            changedSup = true;
            const stX = workerStatus(x);
            const aborted = !x.report_at || isBlockedReportText(x.last_report)
              || ["starting", "blocked", "waiting", "retrying", "error", "failed"].includes(stX);
            return { ...x, ended: true, stopped: true, ...(aborted ? { aborted: true } : {}), status: "gone", pane_id: "", workspace_id: "" };
          }
          return x;
        });
        if (changedSup) {
          sup = { ...sup, workers: nextWorkers };
        }
      }
      renderSide();
      if (managedWorker && view === "collie") renderSuper();
      const drawerMatches = DrawerShell.matchesWorker({ worker: workerName, paneId: targetPaneId, wsId });
      if (drawerMatches) {
        closeWdMoreMenu({ immediate: true });
        closeWdTopicMenu({ immediate: true });
        closeWorkerDrawer();
      }
      const detailMatches = view === "pane" && current && (
        (targetPaneId && current === targetPaneId) ||
        (wsId && !find(current))
      );
      if (detailMatches) {
        if (store.get("last") === location.hash) store.set("last", "#/collie");
        goBack(true);
      }
      toast(managedWorker
        ? tx("worker.stoppedToast", "已停止任务「{name}」", { name: displayName })
        : tx("detail.closedToast", "已关闭会话「{name}」", { name: displayName }));
      return true;
    } catch (err) {
      toast(err.message, "attn");
      return false;
    } finally {
      closingSessionKeys.delete(key);
    }
  }

  document.addEventListener("click", async (e) => {
    const btn = e.target.closest("[data-act]");
    const act = btn?.dataset.act;
    if (!act) return;
    const v = find(current);
    try {
      if (act === "interrupt") {
        const sent = triggerArmedInterrupt("detail", btn, current, () => sendKeys(["ctrl+c"]), { replaceText: true });
        if (!sent) {
          const m = btn.closest?.(".menu");
          if (m) m.hidden = false;
        }
      }
      if (act === "copy" && v) { await copy(v.pane_id); toast(tx("common.copiedText", "已复制 {text}", { text: v.pane_id })); }
      if (act === "shell-here" && v) {
        const r = await api("/api/agents", { body: { kind: "shell", cwd: v.cwd, machine: v.machine || "" } });
        location.hash = "#/p/" + encodeURIComponent(r.pane_id);
      }
      if (act === "close" && v) {
        await closeLiveSession({ pane: v });
      }
      if (act === "router-open") {
        openRouterSession();
      }
      if (act === "router-restart") {
        if (!confirm(tx("collie.restartConfirm", "重启 Collie？它会读自己的记忆恢复上下文，排队的消息不会丢。"))) return;
        await api("/api/super/router/restart", { method: "POST", body: {} });
        toast(tx("collie.restarting", "Collie 正在重启"));
      }
      if (act === "router-restart-apply") {
        if (btn.disabled || sup.router?.handover || chpOptimisticHandover) return;
        btn.disabled = true;
        btn.setAttribute("aria-busy", "true");
        let handedOver = false;
        try {
          const res = await api("/api/super/router/restart", { method: "POST", body: { handover: true } });
          if (res && res.mode === "handover") {
            handedOver = true;
            if (typeof res.pct === "number" && sup.router) sup.router.context = res.pct;
            chpStartOptimisticHandover();
            chpSig = "";
            chpPopSig = "";
            renderCollieHead();
            renderRouterPendingBars();
          } else {
            toast(tx("collie.restartingApply", "Collie 正在重启应用新设置"));
          }
          api("/api/super").then((d) => applyLiveSuper(d)).catch(() => {});
        } catch (err) {
          toast(pendingApplyHandoverErrText(err && err.code, err), "attn");
          api("/api/super").then((d) => applyLiveSuper(d)).catch(() => {});
        } finally {
          if (!handedOver) {
            btn.disabled = false;
            btn.removeAttribute("aria-busy");
          }
        }
      }
      if (act === "login-retry") {
        if (btn.dataset.busy === "1") return;
        btn.dataset.busy = "1";
        btn.disabled = true;
        const retryLabel = btn.querySelector(".ask-login-retry-label");
        const retryIdleLabel = retryLabel ? retryLabel.textContent : "";
        if (retryLabel) retryLabel.textContent = tx("collie.askLoginRetryBusy", "正在重启，重连中…");
        try {
          await api("/api/super/router/restart", { method: "POST", body: {} });
          toast(tx("collie.askLoginRetryDone", "已触发重启：卡住的登录进程将被结束并重拉，新进程读取最新登录态"));
          api("/api/super").then((d) => {
            sup = normSup(d);
            renderSide();
            renderRouterPendingBars();
            if (view === "collie") renderSuper();
          }).catch(() => {});
          const retryCard = btn.closest(".ask, .ask-card, .router-auth-note");
          if (retryCard) retryCard.dataset.loginRetried = "1";
        } catch (err) {
          toast(err.message, "attn");
          if (retryLabel) retryLabel.textContent = retryIdleLabel;
          btn.dataset.busy = "";
          btn.disabled = false;
        }
        return;
      }
      if (act === "region-retry") {
        if (btn.dataset.busy === "1") return;
        btn.dataset.busy = "1";
        btn.disabled = true;
        const retryLabel = btn.querySelector(".ask-login-retry-label");
        const retryIdleLabel = retryLabel ? retryLabel.textContent : "";
        if (retryLabel) retryLabel.textContent = tx("collie.regionNotice.retryBusy", "正在重试…");
        try {
          await api("/api/super/router/restart", { method: "POST", body: {} });
          toast(tx("collie.regionNotice.retryDone", "已触发重试，排队中的消息将重新投递"));
          api("/api/super").then((d) => {
            sup = normSup(d);
            renderSide();
            renderRouterPendingBars();
            if (view === "collie") renderSuper();
          }).catch(() => {});
          const retryCard = btn.closest(".ask, .ask-card, .router-auth-note");
          if (retryCard) retryCard.dataset.loginRetried = "1";
        } catch (err) {
          toast(err.message, "attn");
          if (retryLabel) retryLabel.textContent = retryIdleLabel;
          btn.dataset.busy = "";
          btn.disabled = false;
        }
        return;
      }
      if (act === "open-engine-pop") {
        onbOpenHeadPop();
        return;
      }
      if (act === "copy-cli-cmd") {
        const cmd = btn.dataset.cmd || "";
        if (!cmd) return;
        const ok = await copyText(cmd);
        reportCopy(btn, ok);
        return;
      }
      if (act === "logout") {
        await doLogout();
      }
      if (act === "test-notify") {
        sendTestNotification();
      }
      if (act === "pause") {
        const cur = ((await fetchSettingsCached()) || {}).settings || {};
        const res = await api("/api/super/settings", { body: { settings: { ...cur, paused: !cur.paused } } });
        cacheSettingsData(res, true);
        toast(cur.paused ? tx("collie.resumedToast", "已恢复投递") : tx("collie.pausedToast", "已暂停投递"));
      }
      if (act === "auto") location.hash = "#/prefs";
      if (act === "open-prefs") location.hash = "#/prefs";
      if (act === "open-mobile-connect") openMobileConnectSheet?.();
      if (act === "quota") openQuotaPopover();
    } catch (err) { toast(err.message, "attn"); }
  });

  // ───────────────────────────── launcher
  const sheet = $("#launch");
  const cwdInput = $("#l-cwd");
  const nameInput = $("#l-name");
  const launchModeSeg = $("#launch-mode-seg");
  const launchTabAgent = $("#launch-tab-agent");
  const launchTabShell = $("#launch-tab-shell");
  let nameTouched = false;
  let launchMode = "agent";

  function syncLaunchModeTabs() {
    const isShell = launchMode === "shell";
    if (launchTabAgent) {
      launchTabAgent.setAttribute("aria-selected", isShell ? "false" : "true");
      launchTabAgent.tabIndex = isShell ? -1 : 0;
    }
    if (launchTabShell) {
      launchTabShell.setAttribute("aria-selected", isShell ? "true" : "false");
      launchTabShell.tabIndex = isShell ? 0 : -1;
    }
    const noteEl = $("#launch-note");
    if (noteEl) noteEl.hidden = isShell;
  }
  function setLaunchMode(nextMode) {
    const target = nextMode === "shell" ? "shell" : "agent";
    const changed = launchMode !== target;
    launchMode = target;
    syncLaunchModeTabs();
    markKinds();
    suggestName();
    if (changed) {
      const lb = sheet?.querySelector?.(".sheet-body");
      if (lb) lb.scrollTop = 0;
    }
  }
  launchModeSeg?.addEventListener("click", (e) => {
    const b = e.target?.closest?.("[data-launch-mode]");
    if (!b) return;
    setLaunchMode(b.dataset.launchMode);
  });
  launchModeSeg?.addEventListener("keydown", (e) => {
    if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) return;
    e.preventDefault();
    let next = launchMode;
    if (e.key === "Home") next = "agent";
    else if (e.key === "End") next = "shell";
    else next = launchMode === "agent" ? "shell" : "agent";
    setLaunchMode(next);
    (next === "shell" ? launchTabShell : launchTabAgent)?.focus?.();
  });

  function suggestName() {
    if (!nameTouched) nameInput.value = "";
    // A terminal needs only a computer and a folder.
    const shell = launchMode === "shell";
    $$("#launch .agent-only").forEach((f) => f.hidden = shell);
    const noteEl = $("#launch-note");
    if (noteEl) noteEl.hidden = shell;
    const goBtn = $("#launch-go");
    const selectedAgent = $("input[name=kind]:checked");
    const hasValidAgent = !!(selectedAgent && !selectedAgent.disabled && !selectedAgent.closest?.(".kind-card")?.hidden);
    if (goBtn) {
      goBtn.textContent = shell ? tx("common.open", "打开") : tx("common.start", "启动");
      goBtn.disabled = !shell && !hasValidAgent;
    }
    if (!shell && hasValidAgent) fillLaunchModels();
  }
  // Empty model/effort defers to agent defaults.
  let launchSeq = 0;
  async function fillLaunchModels() {
    const seq = ++launchSeq, kind = $("input[name=kind]:checked")?.value;
    if (!kind) return;
    const mSel = $("#l-model");
    const keep = { model: mSel.value, effort: $("#l-effort").value, key: mSel._key };
    const info = await modelsFor(kind, pickMachine);
    if (seq !== launchSeq) return;
    const same = keep.key === kind + "@" + pickMachine;
    mSel._key = kind + "@" + pickMachine;
    const list = info.models || [];
    const def = defaultModelName(info);
    mSel.innerHTML = `<option value="" data-short="${esc(def ? tx("collie.defaultModelShort", "默认 · {name}", { name: def }) : tx("common.defaultModel", "默认模型"))}" data-sub="${esc(def ? tx("collie.nowModel", "现在是 {name}", { name: def }) : tx("collie.agentOwnSettingShort", "agent 自己的设置"))}">${esc(def ? tx("collie.defaultWithVal", "默认（{val}）", { val: def }) : tx("common.default", "默认"))}</option>` +
      list.map((m) => {
        const disp = friendlyCatalogModelName(m) || m.id;
        return `<option value="${esc(m.id)}" data-sub="${esc(disp && disp !== m.id ? m.id : "")}">${esc(disp)}</option>`;
      }).join("");
    mSel.value = same && list.some((m) => m.id === keep.model) ? keep.model : "";
    fillLaunchEfforts(info, same ? keep.effort : "");
    syncPick(mSel);
  }
  function fillLaunchEfforts(info, want) {
    const kind = $("input[name=kind]:checked")?.value || "";
    const model = $("#l-model").value;
    const eSel = $("#l-effort");
    const effs = effortsFor(info, kind, model);
    const defE = effs.includes(info.default_effort) ? info.default_effort : "";
    eSel.innerHTML = `<option value="" data-short="${esc(tx("effort.chipPrefix", "思考 · {v}", { v: EFFORT_LABEL[defE] || defE || tx("common.default", "默认") }))}">${esc(tx("collie.defaultWithVal", "默认（{val}）", { val: EFFORT_LABEL[defE] || defE || tx("effort.agentOwn", "agent 自己定") }))}</option>` +
        effs.map((e) => `<option value="${esc(e)}" data-short="${esc(tx("effort.chipPrefix", "思考 · {v}", { v: EFFORT_LABEL[e] || e }))}">${esc(EFFORT_LABEL[e] || e)}</option>`).join("");
    eSel.value = effs.includes(want) ? want : "";
    const hide = effs.length === 0;
    eSel.hidden = hide;
    eSel.disabled = hide;
    if (hide && pickOpen === eSel) closePick();
    syncPick(eSel);
  }
  $("#l-model").addEventListener("change", async () => {
    const kind = $("input[name=kind]:checked")?.value || "";
    if (!kind) return;
    fillLaunchEfforts(await modelsFor(kind, pickMachine), $("#l-effort").value);
  });
  let pickMachine = "";
  const recentKey = () => dirRecentKey(pickMachine);
  const launchDirCtrl = enhanceDirInput(cwdInput, { getMachine: () => pickMachine });
  function renderMachinePick() {
    const ms = (state.machines || []).filter((m) => m.local ? state.ok : m.online);
    $("#l-machine-field").hidden = ms.length < 2;
    if (!ms.some((m) => m.id === pickMachine)) pickMachine = ms[0]?.id || "";
    $("#l-machines").innerHTML = ms.map((m) => {
      const alias = String(m.alias || "").trim();
      const raw = String(m.name || "").trim();
      const rawDiffers = alias && raw && raw !== alias;
      // Secondary line: raw hostname when an alias is set, otherwise the
      // "hub" marker for this hub's own machine.
      const sub = rawDiffers ? raw : (m.local ? "hub" : "");
      return `<button type="button" class="${m.id === pickMachine ? "on" : ""}" data-m="${esc(m.id)}" title="${esc(rawDiffers ? tx("dev.renameRawTitle", "自定义名 · 原始名称：{name}（点击修改）", { name: raw }) : machineDisplay(m))}">
      <span class="dot online"></span>${esc(machineDisplay(m))}${sub ? `<small>${esc(sub)}</small>` : ""}</button>`;
    }).join("");
    markKinds();
  }
  let launchPluginsSeq = 0;
  let launchKindUserPicked = false;
  function hydrateLaunchKindIcons() {
    $("#kinds")?.querySelectorAll?.(".kind-ico[data-glyph]").forEach((el) => {
      if (!el.firstElementChild) el.innerHTML = engineGlyph(el.dataset.glyph);
    });
  }
  hydrateLaunchKindIcons();
  function renderLaunchPluginCards() {
    const kindsBox = $("#kinds");
    if (!kindsBox) return;
    hydrateLaunchKindIcons();
    const prevChecked = $("input[name=kind]:checked")?.value || "";
    kindsBox.querySelectorAll(".plugin-kind-card").forEach((el) => el.remove());
    const plugins = standalonePluginsFor(pickMachine);
    for (const p of plugins) {
      const lbl = document.createElement("label");
      lbl.className = "kind-card plugin-kind-card";
      lbl.dataset.pluginKind = p.id;
      const proto = String(p.protocol || "acp").toUpperCase();
      lbl.title = p.installed
        ? `${p.label || p.id} · ${proto} (${p.command})`
        : tx("launch.missingTitle", "这台电脑上没装 {agent}", { agent: p.label || p.id });
      lbl.innerHTML = `<input type="radio" name="kind" value="${esc(p.id)}"${prevChecked === p.id ? " checked" : ""}><span class="kind-ico" aria-hidden="true">${pluginGlyph(p)}</span><b>${esc(p.label || p.id)}</b><small data-cmd="${esc(p.id)}">${esc(p.id)}</small>`;
      kindsBox.appendChild(lbl);
    }
    markKinds();
  }
  async function refreshLaunchPlugins(machine) {
    const seq = ++launchPluginsSeq;
    await loadAgentPlugins(machine || "", true);
    if (seq !== launchPluginsSeq || machine !== pickMachine) return;
    renderLaunchPluginCards();
    if (!launchKindUserPicked && launchMode !== "shell") {
      const wanted = store.get("kind", "claude");
      const radio = $$("input[name=kind]").find((r) => r.value === wanted && !r.disabled && !r.closest?.(".kind-card")?.hidden);
      if (radio) radio.checked = true;
    }
    markKinds();
    suggestName();
  }
  // Hide agents not installed on the selected computer so only usable options appear.
  function markKinds() {
    const have = (state.machines || []).find((m) => m.id === pickMachine)?.agents;
    const plugins = standalonePluginsFor(pickMachine);
    const pluginMap = new Map(plugins.map((p) => [p.id, p]));
    const ovMap = (latestSettingsBase && latestSettingsBase.engine_overrides) || {};
    let installedCount = 0;
    for (const r of $$("input[name=kind]")) {
      const k = r.value === "antigravity" ? "agy" : r.value;
      const card = r.closest(".kind-card"), small = card?.querySelector?.("small");
      if (small) small.dataset.cmd ||= small.textContent;
      const plug = pluginMap.get(r.value);
      if (plug) {
        const missing = !plug.installed;
        r.disabled = missing;
        if (card) {
          card.hidden = missing;
          card.classList.toggle("missing", missing);
          card.title = missing
            ? tx("launch.missingTitle", "这台电脑上没装 {agent}", { agent: plug.label || plug.id })
            : `${plug.label || plug.id} · ${String(plug.protocol || "acp").toUpperCase()} (${plug.command})`;
        }
        if (small) small.textContent = missing ? tx("launch.missingTag", "没装") : small.dataset.cmd;
        if (!missing) installedCount++;
        continue;
      }
      const fileOv = builtinFileOverrideFor(k, pickMachine);
      const settingsOv = ovMap[k] && ovMap[k].command ? ovMap[k] : null;
      const hasOverrideInstalled = (fileOv && fileOv.installed) || !!settingsOv;
      const missing = (k === "windows-codex" && !Array.isArray(have)) || (Array.isArray(have) && k in AGENT_LABEL && !have.includes(k) && !hasOverrideInstalled);
      r.disabled = missing;
      if (card) {
        card.hidden = missing;
        card.classList.toggle("missing", missing);
      }
      const overrideCmd = settingsOv?.command || (fileOv?.command || "");
      const overrideCmdShort = overrideCmd ? (overrideCmd.split(/[\\/]/).filter(Boolean).pop() || overrideCmd) : "";
      if (card) {
        card.title = missing
          ? tx("launch.missingTitle", "这台电脑上没装 {agent}", { agent: AGENT_LABEL[k] })
          : (overrideCmd ? `${AGENT_LABEL[k] || k} (${overrideCmd})` : "");
      }
      if (small) small.textContent = missing ? tx("launch.missingTag", "没装") : (overrideCmdShort || small.dataset.cmd);
      if (!missing) installedCount++;
    }
    const emptyEl = $("#launch-kinds-empty");
    if (emptyEl) emptyEl.hidden = installedCount > 0;
    const curChecked = $("input[name=kind]:checked");
    if (!curChecked || curChecked.disabled || curChecked.closest?.(".kind-card")?.hidden) {
      if (curChecked) curChecked.checked = false;
      const first = $$("input[name=kind]").find((r) => !r.disabled && !r.closest?.(".kind-card")?.hidden);
      if (first) {
        first.checked = true;
        if (launchMode !== "shell") first.dispatchEvent(new Event("change", { bubbles: true }));
      }
    }
  }
  function resetDir() {
    const recent = store.get(recentKey(), []);
    cwdInput.value = recent[0] || "~";
    launchDirCtrl?.refresh();
  }
  $("#l-machines").addEventListener("click", (e) => {
    const b = e.target.closest("[data-m]");
    if (!b) return;
    pickMachine = b.dataset.m;
    store.set("machine", pickMachine);
    renderMachinePick();
    renderLaunchPluginCards();
    resetDir();
    suggestName();
    refreshLaunchPlugins(pickMachine);
  });
  function openLauncher(opts = {}) {
    const mode = opts && typeof opts === "object" ? opts.mode : "";
    launchMode = mode === "shell" ? "shell" : "agent";
    nameTouched = false;
    launchKindUserPicked = launchMode === "shell";
    $("#launch-error").textContent = "";
    $("#l-prompt").value = "";
    pickMachine = store.get("machine", "");
    renderMachinePick();
    renderLaunchPluginCards();
    const recent = store.get(recentKey(), []);
    cwdInput.value = recent[0] || "~";
    const radios = $$("input[name=kind]");
    const savedKind = store.get("kind", "claude");
    const prefer = savedKind && savedKind !== "shell"
      ? radios.find((r) => r.value === savedKind && !r.disabled && !r.closest?.(".kind-card")?.hidden)
      : null;
    const pick = prefer || radios.find((r) => !r.disabled && !r.closest?.(".kind-card")?.hidden);
    if (pick) pick.checked = true;
    syncLaunchModeTabs();
    markKinds();
    suggestName();
    refreshLaunchPlugins(pickMachine);
    launchDirCtrl?.close();
    sheet.showModal();
    const lb = sheet?.querySelector?.(".sheet-body");
    if (lb) lb.scrollTop = 0;
    if (prefs.notify() && "Notification" in window && Notification.permission === "default") Notification.requestPermission();
  }
  sheet.addEventListener("cancel", (e) => {
    if (dirCtx && sheet.contains(dirCtx.input)) {
      e.preventDefault();
      closeDirPick(!narrow());
      return;
    }
    if (pickOpen && sheet.contains(pickOpen)) {
      e.preventDefault();
      closePick(true);
    }
  });
  sheet.addEventListener("close", () => { closePick(); launchDirCtrl?.close(); });
  bindDrawerSheetDrag(
    sheet,
    null,
    [sheet.querySelector(".sheet-head")],
    () => !!sheet?.open && !pickOpen && !dirCtx,
    () => { if (sheet?.open) sheet.close("cancel"); },
    {
      scrollAreas: [sheet.querySelector(".sheet-body")],
      isDialog: true,
      handleClickCloses: false,
      slideOutOnDismiss: true,
      fadeRatio: 0.65,
      fadeMin: 200,
    },
  );
  $("#kinds").addEventListener("change", (e) => {
    if (e.target && e.target.matches && e.target.matches("input[name=kind]")) {
      if (e.isTrusted) launchKindUserPicked = true;
      suggestName();
    }
  });
  nameInput.addEventListener("input", () => { nameTouched = true; });
  $("#launch-form").addEventListener("submit", async (e) => {
    if (e.submitter?.value !== "go") return;
    e.preventDefault();
    launchDirCtrl?.close();
    const shell = launchMode === "shell";
    const checkedRadio = $("input[name=kind]:checked");
    const kind = shell ? "shell" : (checkedRadio && !checkedRadio.disabled ? checkedRadio.value : "");
    if (!kind) return;
    const body = shell ? { kind, cwd: cwdInput.value.trim(), machine: pickMachine }
      : { kind, name: nameInput.value.trim(), cwd: cwdInput.value.trim(), prompt: $("#l-prompt").value, machine: pickMachine,
          model: $("#l-model").value, effort: $("#l-effort").disabled ? "" : $("#l-effort").value };
    const go = $("#launch-go");
    go.disabled = true; go.textContent = shell ? tx("common.opening", "打开中…") : tx("common.starting", "启动中…");
    $("#launch-error").textContent = "";
    try {
      const r = await api("/api/agents", { body });
      if (!shell) store.set("kind", body.kind);
      recordRecentDir(pickMachine, body.cwd);
      sheet.close();
      if (r.warning) toast(r.warning, "attn");
      location.hash = "#/p/" + encodeURIComponent(r.pane_id);
    } catch (err) { $("#launch-error").textContent = err.message; }
    finally { go.disabled = false; go.textContent = shell ? tx("common.open", "打开") : tx("common.start", "启动"); }
  });

  const KB_FLIP_MIN_DELTA = 100;
  const KB_FLIP_MAX_DELTA = 360;
  const KB_FLIP_MS = 240;
  const KB_FLIP_TRANSITION = `transform ${KB_FLIP_MS}ms cubic-bezier(0.32, 0.72, 0, 1)`;
  // Cubic-bezier(0.32, 0.72, 0, 1) evaluator for iOS keyboard glide.
  function easeKbFlip(x) {
    if (x <= 0) return 0;
    if (x >= 1) return 1;
    let t = x;
    for (let i = 0; i < 5; i++) {
      const mt = 1 - t;
      const cx = 3 * mt * mt * t * 0.32 + 3 * mt * t * t * 0 + t * t * t;
      const dx = 3 * mt * mt * 0.32 + 6 * mt * t * (0 - 0.32) + 3 * t * t * (1 - 0);
      if (Math.abs(dx) < 1e-6) break;
      t = Math.min(1, Math.max(0, t - (cx - x) / dx));
    }
    const mt = 1 - t;
    return 3 * mt * mt * t * 0.72 + 3 * mt * t * t * 1 + t * t * t;
  }
  var lastVH = "";
  let lastVWNum = 0, lastVTop = "", setVHRAF = 0, setVHPinRAF = 0;
  let lastNarrow = null, lastBaseH = 0, lastSideLockH = "";
  var lastVHNum = 0, lastFH = 0, narrowBaseH = 0;
  var lastKI = -1, lastKT = -1, lastKbBottom = "", lastIsKbOpen = false;
  var lastBlurAt = 0, kbBlurCheckTimer = 0, kbBlurResetTimer = 0, kbBlurFollowupTimer = 0;
  var kbUnfocusedHealTimer = 0, mobileReturnHealTimer1 = 0, mobileReturnHealTimer2 = 0;
  var staleVVUntilNextFocus = false;
  let rootVHSyncTimer = 0, rootVHStale = false, vvLastHeightTickAt = 0, vvLastShrankAt = 0, vvSettleTimer = 0, vvCapTimer = 0;
  function clearKbFlip(opts = {}) {
    if (kbFlipRAF && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(kbFlipRAF);
    }
    kbFlipRAF = 0;
    if (kbFlipTimer) {
      clearTimeout(kbFlipTimer);
      kbFlipTimer = 0;
    }
    if (kbFlipPrimary && kbFlipOnEnd) {
      kbFlipPrimary.removeEventListener?.("transitionend", kbFlipOnEnd);
      kbFlipPrimary.removeEventListener?.("transitioncancel", kbFlipOnEnd);
    }
    const sc = kbFlipScroller;
    const hadMargin = kbFlipScrollerMargin;
    const pinTop = kbFlipScrollerPinTop;
    const prevEls = kbFlipEls;
    kbFlipPrimary = null;
    kbFlipOnEnd = null;
    kbFlipDir = 0;
    kbFlipFocusedEl = null;
    kbFlipScroller = null;
    kbFlipScrollerStartY = 0;
    kbFlipScrollerTargetY = 0;
    kbFlipScrollerCurY = 0;
    kbFlipScrollerPinTop = -1;
    kbFlipScrollerMargin = false;
    kbFlipBars = [];
    kbFlipBarStartY = 0;
    kbFlipBarCurY = 0;
    kbFlipEls = [];
    for (const el of prevEls) {
      if (!el?.style) continue;
      el.style.transition = "";
      el.style.transform = "";
      el.style.willChange = "";
    }
    if (sc?.style && hadMargin) {
      sc.style.marginBottom = "";
      if (!opts.deferPin && pinTop >= 0 && sc.isConnected) {
        markProgrammaticScroll(140);
        sc.scrollTop = pinTop;
        if (view === "collie" && sc === viewScroller("collie")) syncCollieResizeBaseline();
      }
    }
    $("#app")?.classList?.remove("kb-flip-open");
    if (opts.flushVH) {
      if (rootVHSyncPending) syncRootVHNow(true);
      if (deferredViewportMask && !vvTransitioning) {
        const pending = deferredViewportMask;
        deferredViewportMask = 0;
        scheduleLiveUpdates(pending);
      }
      ensureInlineVisibleAfterViewportSettle();
    }
  }
  function startKbFlipTransition(rafNow) {
    kbFlipRAF = 0;
    if (!kbFlipEls.length) {
      clearKbFlip({ flushVH: true });
      return;
    }
    if (kbFlipScroller) {
      let t0 = 0;
      const step = (now) => {
        kbFlipRAF = 0;
        if (!kbFlipEls.length) return;
        const ts = typeof now === "number" && now > 0 ? now : performance.now();
        if (!t0) t0 = ts - 16.67;
        const p = Math.min(1, Math.max(0, (ts - t0) / KB_FLIP_MS));
        if (p >= 1) {
          clearKbFlip({ flushVH: true });
          return;
        }
        const e = easeKbFlip(p);
        kbFlipBarCurY = kbFlipBarStartY * (1 - e);
        const barTr = `translate3d(0, ${kbFlipBarCurY.toFixed(2)}px, 0)`;
        for (const el of kbFlipBars) {
          if (el?.style && el.isConnected) el.style.transform = barTr;
        }
        if (kbFlipScroller?.style && kbFlipScroller.isConnected) {
          kbFlipScrollerCurY = kbFlipScrollerStartY + (kbFlipScrollerTargetY - kbFlipScrollerStartY) * e;
          kbFlipScroller.style.transform = `translate3d(0, ${kbFlipScrollerCurY.toFixed(2)}px, 0)`;
        }
        kbFlipRAF = requestAnimationFrame(step);
      };
      step(typeof rafNow === "number" && rafNow > 0 ? rafNow : performance.now());
      return;
    }
    for (const el of kbFlipEls) {
      if (!el?.style || !el.isConnected) continue;
      el.style.transition = KB_FLIP_TRANSITION;
      el.style.transform = "translate3d(0, 0, 0)";
    }
    kbFlipPrimary = kbFlipEls.find((e) => e?.isConnected) || null;
    if (kbFlipPrimary) {
      kbFlipOnEnd = (ev) => {
        if (ev && ev.target !== kbFlipPrimary) return;
        if (ev && ev.propertyName && ev.propertyName !== "transform") return;
        clearKbFlip({ flushVH: true });
      };
      kbFlipPrimary.addEventListener?.("transitionend", kbFlipOnEnd);
      kbFlipPrimary.addEventListener?.("transitioncancel", kbFlipOnEnd);
    }
    if (kbFlipTimer) clearTimeout(kbFlipTimer);
    kbFlipTimer = setTimeout(() => clearKbFlip({ flushVH: true }), KB_FLIP_MS + 70);
  }
  function readKbFlipPlan(deltaH, pinInfo) {
    if (document.activeElement?.id === "recent-find-input") return null;
    const deltaPx = Math.min(Math.abs(deltaH), KB_FLIP_MAX_DELTA);
    const dir = deltaH > 0 ? 1 : -1;
    const bars = [];
    let scroller = null;
    const pushVis = (arr, el) => {
      if (el && el.style && !el.hidden && el.offsetParent) arr.push(el);
    };
    if (activeThreadRoot) {
      if (tdDrawer?.classList?.contains("is-sheet-opening")) return null;
      pushVis(bars, $("#td-composer"));
      scroller = $("#td-body");
    } else if (activeWorkerKey) {
      if (wdDrawer?.classList?.contains("is-sheet-opening")) return null;
      const wdComp = $("#wd-composer");
      if (wdComp && !wdComp.hidden) pushVis(bars, wdComp);
      else pushVis(bars, $("#wd-peek-foot"));
    } else if (view === "collie") {
      pushVis(bars, $("#super-composer"));
      scroller = $("#super-thread")?.parentElement || null;
    } else if (view === "ext") {
      pushVis(bars, $("#x-composer"));
      pushVis(bars, $("#v-ext")?.querySelector?.(".ext-bar"));
      scroller = $("#x-thread")?.parentElement || null;
    } else if (view === "pane") {
      pushVis(bars, $("#composer"));
      const keysEl = $("#keys");
      if (keysEl && curMode() === "screen") pushVis(bars, keysEl);
    }
    let contentShiftPx = 0;
    let pinScrollTop = -1;
    let barStartY = dir > 0 ? -deltaPx : deltaPx;
    const midOpenReversal = dir > 0 && kbFlipDir < 0 && kbFlipScrollerMargin && scroller && scroller === kbFlipScroller;
    if (scroller && scroller.style && scroller.offsetParent) {
      if (midOpenReversal) {
        // Mid-open dismiss: reverse smoothly from current visual Y.
        contentShiftPx = Math.min(Math.abs(kbFlipScrollerCurY), deltaPx);
        barStartY = Math.min(0, -deltaPx + kbFlipBarCurY);
      } else if (dir > 0) {
        // Keyboard dismiss: compute scrollTop clamp delta without mutating it.
        const oldSH = scroller.scrollHeight;
        const oldCH = scroller.clientHeight;
        const oldST = scroller.scrollTop;
        const newMaxST = Math.max(0, oldSH - (oldCH + deltaH));
        const clampedST = Math.min(oldST, newMaxST);
        contentShiftPx = Math.min(Math.max(0, oldST - clampedST), deltaPx);
      } else if (pinInfo.has(scroller)) {
        // Hold pre-shrink height, GPU-glide up, then commit scrollTop.
        const { sh: oldSH, ch: oldCH, st: oldST } = pinInfo.get(scroller);
        let contentH = oldSH;
        if (oldSH <= oldCH + 1) {
          let childBottom = 0;
          for (const ch of scroller.children || []) {
            if (!ch || ch.hidden || !ch.offsetHeight) continue;
            childBottom = Math.max(childBottom, (ch.offsetTop || 0) + ch.offsetHeight);
          }
          if (childBottom > 0) contentH = childBottom;
        }
        const newCH = Math.max(0, oldCH - Math.abs(deltaH));
        const newMaxST = Math.max(0, contentH - newCH);
        contentShiftPx = Math.min(Math.max(0, newMaxST - oldST), deltaPx);
        pinScrollTop = newMaxST;
      }
    }
    if (contentShiftPx < 2) {
      scroller = null;
      contentShiftPx = 0;
      pinScrollTop = -1;
    }
    if (!bars.length && !scroller) return null;
    return { dir, deltaPx, barStartY, bars, scroller, contentShiftPx, pinScrollTop };
  }
  function beginKbFlip(plan) {
    clearKbFlip({ deferPin: true });
    if (!plan) return;
    const { dir, deltaPx, barStartY, bars, scroller, contentShiftPx, pinScrollTop } = plan;
    kbFlipDir = dir;
    kbFlipFocusedEl = document.activeElement || null;
    const startY = typeof barStartY === "number" ? barStartY : (dir > 0 ? -deltaPx : deltaPx);
    kbFlipBarStartY = startY;
    kbFlipBarCurY = startY;
    kbFlipBars = bars.slice();
    if (dir < 0) $("#app")?.classList?.add("kb-flip-open");
    for (const el of bars) {
      el.style.willChange = "transform";
      el.style.transition = "none";
      el.style.transform = `translate3d(0, ${startY}px, 0)`;
      kbFlipEls.push(el);
    }
    if (scroller && contentShiftPx >= 2) {
      kbFlipScroller = scroller;
      scroller.style.transition = "none";
      if (dir > 0) {
        kbFlipScrollerStartY = -contentShiftPx;
        kbFlipScrollerTargetY = 0;
        kbFlipScrollerCurY = -contentShiftPx;
        scroller.style.transform = `translate3d(0, ${-contentShiftPx}px, 0)`;
        kbFlipScrollerMargin = false;
        kbFlipScrollerPinTop = -1;
      } else {
        kbFlipScrollerStartY = 0;
        kbFlipScrollerTargetY = -contentShiftPx;
        kbFlipScrollerCurY = 0;
        scroller.style.marginBottom = `${-contentShiftPx}px`;
        scroller.style.transform = "translate3d(0, 0px, 0)";
        kbFlipScrollerMargin = true;
        kbFlipScrollerPinTop = pinScrollTop;
      }
      kbFlipEls.push(scroller);
    }
    kbFlipTimer = setTimeout(() => clearKbFlip({ flushVH: true }), KB_FLIP_MS + 110);
    if (typeof requestAnimationFrame === "function") {
      kbFlipRAF = requestAnimationFrame(startKbFlipTransition);
    } else {
      clearKbFlip({ flushVH: true });
    }
  }
  function hasViewportOverlayOpen() {
    return !!(
      activeThreadRoot || activeWorkerKey || notesOpen || superSearchOpen
      || pickOpen || dirCtx
      || ($("#file-view") && !$("#file-view").hidden)
      || ($("#lightbox") && $("#lightbox").open)
      || document.querySelector("dialog[open]")
    );
  }
  function hasWideRootVHOverlayOpen() {
    return !!(superSearchOpen || pickOpen || dirCtx || $("#lightbox")?.open || document.querySelector("dialog[open]"));
  }
  const isIPadTouchDevice = () => {
    const plat = typeof navigator !== "undefined" ? String(navigator.platform || "") : "";
    const ua = typeof navigator !== "undefined" ? String(navigator.userAgent || "") : "";
    const mtp = typeof navigator !== "undefined" ? Number(navigator.maxTouchPoints || 0) : 0;
    if (/iPad|iPhone|iPod/i.test(plat) || /iPad|iPhone|iPod/i.test(ua)) return true;
    return /Mac/i.test(plat) && mtp > 1;
  };
  // Resolve real drawable viewport height in narrow mode.
  // Never inflate from screen.height or a stale baseline: when iOS PWA WebKit
  // leaves both innerHeight and visualViewport.height shrunk after keyboard
  // dismiss, stretching #app beyond the real viewport clips content and hides
  // the bottom composer past the viewport edge.
  function resolveNarrowFullHeight(winH, vvH, zoomed = false) {
    return Math.max(winH > 0 ? winH : 0, (!zoomed && vvH > 0) ? vvH : 0);
  }
  const isTabletTouchLockEligible = () => isCoarsePrimary() || isIPadTouchDevice();
  function isKeyboardEditableEl(el) {
    if (!el) return false;
    const tag = String(el.tagName || "").toUpperCase();
    const nonKbType = /^(file|checkbox|radio|button|submit|reset|image|range|color|hidden)$/i;
    if (tag === "TEXTAREA") return !el.disabled && !el.readOnly;
    if (tag === "INPUT") {
      const type = String(el.type || el.getAttribute?.("type") || "text").trim();
      return !nonKbType.test(type) && !el.disabled && !el.readOnly;
    }
    if (el.isContentEditable) return true;
    if (typeof el.matches === "function") {
      if (el.matches("textarea, [contenteditable]")) return !el.disabled && !el.readOnly;
      if (el.matches("input")) {
        const type = String(el.type || el.getAttribute?.("type") || "text").trim();
        return !nonKbType.test(type) && !el.disabled && !el.readOnly;
      }
    }
    return false;
  }
  function isEditableFocused() {
    return isKeyboardEditableEl(document.activeElement);
  }
  function applyWideKeyboardInsets(kbTop, kbInset) {
    for (const sel of [".main", "#v-collie", "#file-view", "#thread-drawer", "#worker-drawer", "#notes-pane", "#super-search"]) {
      const st = $(sel)?.style;
      if (typeof st?.setProperty !== "function") continue;
      if (st.getPropertyValue?.("--kb-top") !== kbTop) st.setProperty("--kb-top", kbTop);
      if (st.getPropertyValue?.("--kb-inset") !== kbInset) st.setProperty("--kb-inset", kbInset);
    }
  }
  function cancelUnfocusedViewportHeal() {
    if (kbUnfocusedHealTimer) { clearTimeout(kbUnfocusedHealTimer); kbUnfocusedHealTimer = 0; }
  }
  function cancelMobileReturnHealTimers() {
    if (mobileReturnHealTimer1) { clearTimeout(mobileReturnHealTimer1); mobileReturnHealTimer1 = 0; }
    if (mobileReturnHealTimer2) { clearTimeout(mobileReturnHealTimer2); mobileReturnHealTimer2 = 0; }
  }
  function forceResetStuckViewport(opts = {}) {
    if (isEditableFocused()) return false;
    const appEl = $("#app");
    const isN = narrow();
    const v = window.visualViewport;
    const vvH = (v && typeof v.height === "number" && v.height > 0) ? Math.round(v.height) : 0;
    const vvTop = v ? Math.max(0, Math.round(v.offsetTop || 0)) : 0;
    const zoomed = !!(v && typeof v.scale === "number" && v.scale > 1.02);
    if (zoomed) return false;
    const curScrollY = window.scrollY || 0;
    const curScrollX = window.scrollX || 0;
    const scheduleJumpSync = () => {
      if (view !== "collie" || opts.skipJump) return;
      if (typeof requestAnimationFrame === "function") {
        requestAnimationFrame(() => { if (view === "collie") updateSuperJump(); });
      } else {
        updateSuperJump();
      }
    };
    if (isN) {
      const winH = (typeof innerHeight === "number" && innerHeight > 0) ? Math.round(innerHeight) : 0;
      const fhNow = resolveNarrowFullHeight(winH, vvH, zoomed) || lastVHNum;
      const appHeightNum = appEl?.style?.height ? parseFloat(appEl.style.height) : 0;
      const vvGap = (vvH > 0 && fhNow > 0) ? (fhNow - vvH) : 0;
      // Narrow iOS form accessory bar / bottom toolbar (24px < gap <= 100px):
      // respect real visualViewport.height instead of pulling #app back to fh.
      const narrowAccessoryBar = vvGap > 24 && vvGap <= 100;
      const targetH = narrowAccessoryBar ? vvH : fhNow;
      const targetKbBottom = narrowAccessoryBar ? (vvGap + "px") : "0px";
      const vvStuck = vvGap > 100;
      const appStuck = targetH > 0 && (
        (lastVHNum > 0 && (narrowAccessoryBar ? Math.abs(lastVHNum - targetH) > 2 : Math.abs(lastVHNum - targetH) > 24))
        || (appHeightNum > 0 && (narrowAccessoryBar ? Math.abs(appHeightNum - targetH) > 2 : Math.abs(appHeightNum - targetH) > 24))
      );
      const vtopStuck = !!(lastVTop && lastVTop !== "0px");
      const wideInsetStuck = (lastKI > 0) || (lastKT > 0);
      const kbBottomStuck = !!(lastKbBottom && lastKbBottom !== targetKbBottom);
      const needsReset = !!(vvStuck || appStuck || vtopStuck || wideInsetStuck || kbBottomStuck || lastIsKbOpen || vvTop > 2);
      if (!needsReset) return false;
      if (isKbFlipActive()) clearKbFlip();
      if (vvStuck || vvTop > 2) staleVVUntilNextFocus = true;
      if (wideInsetStuck) {
        lastKI = 0;
        lastKT = 0;
        applyWideKeyboardInsets("0px", "0px");
      }
      if (targetH > 0) {
        if (appEl?.style) {
          appEl.style.height = targetH + "px";
          appEl.style.setProperty("--vtop", "0px");
        }
        lastVH = targetH + "px";
        lastVHNum = targetH;
        lastFH = fhNow;
        narrowBaseH = fhNow;
        lastVTop = "0px";
        lastKbBottom = targetKbBottom;
        rootVHStale = false;
        syncMobileOverlayInsets("0px", targetKbBottom);
        setRootVH(lastVH);
      }
      if (lastIsKbOpen) {
        lastIsKbOpen = false;
        appEl?.classList?.remove?.("is-kb-open");
      }
      try { window.scrollTo?.(0, 0); } catch {}
      scheduleJumpSync();
      activeJump?.scheduleRecheck?.();
      return true;
    }
    const winH = (typeof innerHeight === "number" && innerHeight > 0) ? Math.round(innerHeight) : 0;
    const mightBeStuck = (lastKI > 0) || (lastKT > 0) || lastIsKbOpen || (vvH > 0 && winH > 0 && vvH < winH - 40);
    if (!mightBeStuck) return false;
    const rawAppH = (appEl && !appEl.hidden && !appEl.style?.height && typeof appEl.clientHeight === "number" && appEl.clientHeight > 0)
      ? Math.round(appEl.clientHeight) : 0;
    const appHNow = rawAppH > 0 ? rawAppH : winH;
    const vvStuck = vvH > 0 && appHNow > 0 && vvH < appHNow - 40;
    if ((lastKI > 0) || (lastKT > 0) || vvStuck || lastIsKbOpen) {
      if (vvStuck || vvTop > 2) staleVVUntilNextFocus = true;
      lastKI = 0;
      lastKT = 0;
      applyWideKeyboardInsets("0px", "0px");
      if (lastIsKbOpen) {
        lastIsKbOpen = false;
        appEl?.classList?.remove?.("is-kb-open");
      }
      if (curScrollY > 0) {
        try { window.scrollTo?.(0, 0); } catch {}
      }
      scheduleJumpSync();
      activeJump?.scheduleRecheck?.();
      return true;
    }
    return false;
  }
  function scheduleUnfocusedViewportHeal(delayMs = 450) {
    cancelUnfocusedViewportHeal();
    kbUnfocusedHealTimer = setTimeout(() => {
      kbUnfocusedHealTimer = 0;
      if (!isEditableFocused()) forceResetStuckViewport();
    }, delayMs);
  }
  function resetWideKeyboardInsetsOnRoute() {
    if (isEditableFocused()) {
      const ae = document.activeElement;
      const aeView = ae?.closest?.(".view");
      const aeInHiddenSide = narrow() && !!document.body?.classList?.contains?.("show-main") && !!ae?.closest?.(".side");
      if ((aeView && (aeView.hidden || aeView.classList?.contains?.("is-parked"))) || aeInHiddenSide) {
        ae.blur?.();
      } else {
        return;
      }
    }
    if (narrow()) {
      forceResetStuckViewport({ skipJump: true });
      return;
    }
    if ((lastKI > 0) || (lastKT > 0)) {
      staleVVUntilNextFocus = true;
      lastKI = 0;
      lastKT = 0;
      applyWideKeyboardInsets("0px", "0px");
      const appEl = $("#app");
      if (lastIsKbOpen) {
        lastIsKbOpen = false;
        appEl?.classList?.remove?.("is-kb-open");
      }
      if ((window.scrollY || 0) > 0) {
        try { window.scrollTo?.(0, 0); } catch {}
      }
    }
  }
  function syncMobileOverlayInsets(vtop, kbBottom) {
    for (const sel of ["#login", "#super-search", "#toasts"]) {
      const st = $(sel)?.style;
      if (typeof st?.setProperty === "function" && st.getPropertyValue?.("--vtop") !== vtop) {
        st.setProperty("--vtop", vtop);
      }
    }
    const kbTargets = [dirPop, pickPop, $("#quota-popover")];
    if (typeof document?.querySelectorAll === "function") {
      for (const dlg of document.querySelectorAll("dialog")) {
        kbTargets.push(dlg);
        const dst = dlg?.style;
        if (typeof dst?.setProperty === "function" && dst.getPropertyValue?.("--vtop") !== vtop) {
          dst.setProperty("--vtop", vtop);
        }
      }
    }
    for (const el of kbTargets) {
      const st = el?.style;
      if (typeof st?.setProperty === "function" && st.getPropertyValue?.("--kb-bottom") !== kbBottom) {
        st.setProperty("--kb-bottom", kbBottom);
      }
    }
  }
  function applyWideBaseHeight(h) {
    for (const sel of [".side", "#side-full"]) {
      const st = $(sel)?.style;
      if (typeof st?.setProperty !== "function") continue;
      if (h) {
        if (st.getPropertyValue?.("--side-full-h") !== h) st.setProperty("--side-full-h", h);
      } else if (st.getPropertyValue?.("--side-full-h")) {
        st.removeProperty?.("--side-full-h");
      }
    }
  }
  function setVHProp(el, v) {
    const st = el?.style;
    if (typeof st?.setProperty === "function" && st.getPropertyValue?.("--vh") !== v) st.setProperty("--vh", v);
  }
  function syncElVH(el, v = lastVH) {
    const val = v || (typeof window !== "undefined" && window.innerHeight > 0 ? window.innerHeight + "px" : "");
    if (el && val) setVHProp(el, val);
  }
  function syncVHConsumers(v) {
    if (!v) return;
    for (const sel of [
      "#super-input", "#input", "#x-input", "#wd-input", "#td-input",
      "#file-view", "#thread-drawer", "#worker-drawer", "#notes-pane",
      "#super-search", "#super-search-card", "#super-search-list",
      "#login", "#quota-popover", "#collie-head-pop", "#side-plugins-pop", "#hub-switch-pop", "#pending-list", "#cite-suggest",
      "#wd-topic-menu", "#wd-more-menu", "#td-topic-switch-pop",
    ]) setVHProp($(sel), v);
    setVHProp(pickPop, v);
    setVHProp(dirPop, v);
    const lb = $("#lightbox");
    if (lb) {
      setVHProp(lb, v);
      setVHProp($(".lb-img", lb), v);
      setVHProp($(".lb-svg", lb), v);
    }
    if (typeof document?.querySelectorAll === "function") {
      for (const dlg of document.querySelectorAll("dialog")) setVHProp(dlg, v);
    }
    if ($("#file-view") && !$("#file-view").hidden) {
      setVHProp($("#file-view")?.querySelector?.(".att-video-el"), v);
      setVHProp($("#file-view")?.querySelector?.(".fv-html-sandbox"), v);
    }
    if ($("#worker-drawer") && !$("#worker-drawer").hidden) {
      syncStartupBriefVH($("#wd-thread"), lastVH || v);
    }
    if (view === "pane") {
      syncStartupBriefVH($("#thread"), lastVH || v);
    }
    if (document.body?.classList?.contains("reading-file")) {
      setVHProp($(".rv-video .att-video-el"), v);
      setVHProp($(".rv-container.is-csv .csv-stage"), v);
      setVHProp($("#rv-body .fv-html-sandbox"), v);
    }
  }
  const setRootVH = (v, opts = {}) => {
    if (!opts.consumersOnly) setVHProp(document.documentElement, v);
    syncVHConsumers(v);
  };
  function syncRootVHNow(force = false) {
    if (rootVHSyncTimer) { clearTimeout(rootVHSyncTimer); rootVHSyncTimer = 0; }
    if (!lastVH) return;
    const isN = narrow();
    if (!force && isN && isKbFlipActive() && !hasViewportOverlayOpen()) {
      rootVHSyncPending = true;
      return;
    }
    rootVHSyncPending = false;
    if (isN) {
      const writeRoot = rootVHStale || (force && !lastIsKbOpen);
      rootVHStale = false;
      setRootVH(lastVH, { consumersOnly: !writeRoot });
      return;
    }
    rootVHStale = false;
    setRootVH((!hasWideRootVHOverlayOpen() && lastBaseH > 0) ? (lastBaseH + "px") : lastVH);
  }
  let commentKbSettleTimer1 = 0, commentKbSettleTimer2 = 0;
  function cancelCommentKeyboardSettle() {
    if (commentKbSettleTimer1) { clearTimeout(commentKbSettleTimer1); commentKbSettleTimer1 = 0; }
    if (commentKbSettleTimer2) { clearTimeout(commentKbSettleTimer2); commentKbSettleTimer2 = 0; }
  }
  function scheduleCommentKeyboardSettle() {
    cancelCommentKeyboardSettle();
    const run = () => {
      setVH();
      ensureInlineVisibleAfterViewportSettle(true);
    };
    commentKbSettleTimer1 = setTimeout(() => { commentKbSettleTimer1 = 0; run(); }, 160);
    commentKbSettleTimer2 = setTimeout(() => { commentKbSettleTimer2 = 0; run(); }, 340);
  }
  function ensureInlineVisibleAfterViewportSettle(force = false) {
    const recentShrink = !!(vvLastShrankAt && performance.now() - vvLastShrankAt <= 1500);
    const kbNow = !!(lastIsKbOpen || lastKI > 0 || lastKT > 0);
    if (!force && !recentShrink) return;
    if (openInlineDecisionId) {
      let cur = getActiveInlineFocus();
      if (!cur && lastInlineFocusMeta?.id === openInlineDecisionId) {
        const d = !!lastInlineFocusMeta.inDrawer, sc = inlineScroller(d);
        if (sc?.isConnected) cur = { entryId: openInlineDecisionId, inDrawer: d, scroller: sc };
      }
      if (cur && cur.entryId === openInlineDecisionId && cur.scroller?.isConnected && (recentShrink || kbNow)) {
        ensureInlineCardVisible(cur.scroller, cur.entryId, { inDrawer: cur.inDrawer, instant: true });
      }
      return;
    }
    if (view === "collie" && replyTo?.entry && (recentShrink || kbNow || narrow())) {
      const ae = document.activeElement;
      const reDraftVisible = !$("#re-draft")?.hidden;
      if (ae?.id === "super-input" || reDraftVisible) {
        const sc = viewScroller("collie");
        if (sc?.isConnected) ensureReplyTargetVisible(sc, replyTo.entry, { instant: true });
      }
    }
  }
  function endViewportTransition() {
    if (vvSettleTimer) { clearTimeout(vvSettleTimer); vvSettleTimer = 0; }
    if (vvCapTimer) { clearTimeout(vvCapTimer); vvCapTimer = 0; }
    vvTransitioning = false;
    syncRootVHNow();
    if (deferredViewportMask && !isKbFlipActive()) {
      const pending = deferredViewportMask;
      deferredViewportMask = 0;
      scheduleLiveUpdates(pending);
    }
    ensureInlineVisibleAfterViewportSettle();
  }
  function noteViewportHeightTick() {
    const now = performance.now();
    const rapidBurst = vvLastHeightTickAt > 0 && (now - vvLastHeightTickAt) <= 120;
    vvLastHeightTickAt = now;
    if (rapidBurst) {
      vvTransitioning = true;
      if (!vvCapTimer) {
        vvCapTimer = setTimeout(() => {
          vvCapTimer = 0;
          if (vvTransitioning) endViewportTransition();
        }, 380);
      }
    }
    if (vvSettleTimer) clearTimeout(vvSettleTimer);
    vvSettleTimer = setTimeout(() => {
      vvSettleTimer = 0;
      if (vvTransitioning) endViewportTransition();
      else {
        syncRootVHNow();
        ensureInlineVisibleAfterViewportSettle();
      }
    }, 130);
  }
  let orientSettleUntil = 0, orientSyncRAF = 0, orientSyncTimer1 = 0, orientSyncTimer2 = 0;
  function setVH() {
    refreshViewportSnap();
    const v = window.visualViewport, isN = narrow();
    const appEl = $("#app");
    const nextVHNum = Math.round(v ? v.height : innerHeight);
    const nextVWNum = Math.round((v && typeof v.width === "number" && v.width > 0) ? v.width : innerWidth);
    const nextVTopNum = v ? Math.max(0, Math.round(v.offsetTop)) : 0;
    const rawWinH = (typeof innerHeight === "number" && innerHeight > 0) ? Math.round(innerHeight) : 0;
    const zoomed = !!(v && typeof v.scale === "number" && v.scale > 1.02);
    const widthChanged = !!lastVH && lastVWNum > 0 && Math.abs(nextVWNum - lastVWNum) > 2;
    const modeChg = lastNarrow !== null && lastNarrow !== isN;
    const anyEditable = isEditableFocused();
    const settlingOrientNarrow = isN && orientSettleUntil > 0 && performance.now() < orientSettleUntil && !anyEditable;
    const fh = isN
      ? (resolveNarrowFullHeight(rawWinH, nextVHNum, zoomed) || nextVHNum)
      : (rawWinH > 0 ? rawWinH : nextVHNum);

    const rawAppH = (!isN && !modeChg && appEl && !appEl.hidden && !appEl.style?.height
      && typeof appEl.clientHeight === "number" && appEl.clientHeight > 0)
      ? Math.round(appEl.clientHeight)
      : 0;
    const appH = !isN ? (rawAppH > 0 ? rawAppH : fh) : fh;
    const coarsePrimary = !isN && isCoarsePrimary();
    const tabletTouch = !isN && isTabletTouchLockEligible();
    const editable = !isN && anyEditable;
    let effVHNum = nextVHNum;
    let effVTopNum = nextVTopNum;
    const narrowVVGap = (isN && !zoomed && fh > 0 && nextVHNum > 0) ? (fh - nextVHNum) : 0;
    const narrowAccessoryBar = narrowVVGap > 24 && narrowVVGap <= 100;
    if (!lastVH && isN && !zoomed && !anyEditable && narrowVVGap > 100) {
      staleVVUntilNextFocus = true;
    }
    if (staleVVUntilNextFocus) {
      const recovered = anyEditable || widthChanged || modeChg || ((isN ? (nextVHNum >= fh - 24) : (nextVHNum >= appH - 20)) && nextVTopNum <= 2);
      if (recovered) {
        staleVVUntilNextFocus = false;
      } else if (narrowAccessoryBar) {
        effVHNum = nextVHNum;
        effVTopNum = nextVTopNum <= 2 ? nextVTopNum : 0;
      } else {
        effVHNum = isN ? fh : appH;
        effVTopNum = 0;
      }
    }
    let nextBaseH = 0;
    let nextNarrowBaseH = 0;
    let nextSideLockH = "";
    if (!isN) {
      const maxCurH = Math.max(fh, appH, effVHNum);
      const settlingOrient = orientSettleUntil > 0 && performance.now() < orientSettleUntil && !editable && !lastKI;
      if (!lastBaseH || widthChanged || modeChg || settlingOrient) {
        nextBaseH = maxCurH;
      } else if (maxCurH >= lastBaseH) {
        nextBaseH = maxCurH;
      } else {
        const drop = lastBaseH - Math.min(fh, appH);
        const keepLock = (coarsePrimary && (editable || drop >= 100 || lastKI > 0 || lastVHNum < lastBaseH))
          || (tabletTouch && (editable || drop >= 100 || lastKI > 0 || lastVHNum < lastBaseH));
        nextBaseH = keepLock ? lastBaseH : maxCurH;
      }
      const kbActive = !zoomed && (Math.min(effVHNum, appH) < nextBaseH || effVTopNum > 0);
      const alwaysLockBase = coarsePrimary || (tabletTouch && typeof matchMedia === "function" && matchMedia("(hover: none)").matches);
      nextSideLockH = (alwaysLockBase || (tabletTouch && kbActive)) ? (nextBaseH + "px") : "";
    } else {
      const maxCurH = Math.max(fh, effVHNum);
      if (!narrowBaseH || widthChanged || modeChg || settlingOrientNarrow) {
        nextNarrowBaseH = maxCurH;
      } else if (maxCurH >= narrowBaseH) {
        nextNarrowBaseH = maxCurH;
      } else {
        const drop = narrowBaseH - maxCurH;
        const keepBase = anyEditable || (lastIsKbOpen && drop >= 100);
        nextNarrowBaseH = keepBase ? narrowBaseH : maxCurH;
      }
    }

    let visH = (!isN && !zoomed) ? Math.min(effVHNum, appH) : effVHNum;
    // Clamp anomalous keyboard insets.
    if (!isN && !zoomed && appH >= 360) {
      const minVisH = Math.min(200, Math.round(appH * 0.35));
      if (visH < minVisH) visH = minVisH;
    }
    const wideDismissGuard = !isN && !zoomed && !editable && !!kbBlurResetTimer && !widthChanged && !modeChg;
    if (wideDismissGuard && lastVHNum > 0 && visH < lastVHNum) {
      visH = Math.min(appH, lastVHNum);
    }
    const maxPan = !isN ? Math.max(0, appH - visH) : 0;
    let kt = (!isN && !zoomed) ? Math.min(effVTopNum, maxPan) : 0;
    if (wideDismissGuard && kt > lastKT) {
      kt = lastKT;
    }
    let ki = (!isN && !zoomed) ? Math.max(0, appH - visH - kt) : 0;
    // iPadOS wide PWA: appH (layout viewport) can recover before visualViewport.height
    // does when the keyboard dismisses. visH is held at lastVHNum above, so the raw
    // inset would spike by the whole desync distance and squeeze #v-collie to half
    // screen for a frame or two. The inset may recover downward during the guard
    // window, but must never grow back up until the guard ends or focus returns.
    if (wideDismissGuard && lastKI >= 0 && ki > lastKI) ki = lastKI;
    if (isN && !zoomed && !anyEditable && !widthChanged && !modeChg && lastBlurAt > 0 && fh - nextVHNum > 100 && lastVHNum > 0 && visH < lastVHNum) {
      visH = Math.min(fh, lastVHNum);
    }
    const kbBottomNum = (isN && !zoomed) ? Math.max(0, fh - visH - effVTopNum) : 0;
    const nextKbBottom = kbBottomNum + "px";
    const nextIsKbOpen = !zoomed && (isN
      ? (fh - visH > 100 || (nextNarrowBaseH > 0 && nextNarrowBaseH - visH > 100))
      : (ki > 40 || kt > 40 || (nextBaseH > 0 && appH < nextBaseH - 80)));
    narrowBaseH = nextNarrowBaseH;
    const nextVH = visH + "px";
    let nextVTop = effVTopNum + "px";
    const vhChanged = nextVH !== lastVH, vtopChanged = nextVTop !== lastVTop;
    const kbChg = ki !== lastKI || kt !== lastKT;
    const kbBottomChg = nextKbBottom !== lastKbBottom;
    const kbOpenChg = nextIsKbOpen !== lastIsKbOpen;
    const baseChg = nextBaseH !== lastBaseH, lockChg = nextSideLockH !== lastSideLockH;
    if (!isN) ensureDockedSidebarInteractive();
    const needWideDismissScrollReset = wideDismissGuard && !kt && (window.scrollY || 0) > 0;
    if (!vhChanged && !vtopChanged && !widthChanged && !modeChg && !kbChg && !kbBottomChg && !kbOpenChg && !baseChg && !lockChg && !needWideDismissScrollReset) return;
    const root = document.documentElement.style;
    const isInitial = !lastVH, prevVHNum = lastVHNum, deltaH = isInitial ? 0 : (visH - prevVHNum);
    const kbGrew = !isN && !isInitial && (ki > lastKI || kt > lastKT);
    const vhShrank = !isInitial && (deltaH < 0 || kbGrew);
    const wantKbFlip = vhChanged && !isInitial && !widthChanged
      && isN && !prefersReducedMotion() && !document.hidden
      && !vvTransitioning && !activeJump && Math.abs(deltaH) >= KB_FLIP_MIN_DELTA;

    // 1) Read phase (strictly before any DOM/style writes — zero forced synchronous reflow).
    let screenPinned = false, wdScreenPinned = false, kbFlipPlan = null, activeInline = null, activeReplyTarget = null;
    const pinTargets = [], pinInfo = new Map();
    const curScrollY = (!isN && !isInitial && !kt && (!ki || wideDismissGuard)) ? (window.scrollY || 0) : 0;
    const curNarrowScrollY = (isN && !isInitial && !anyEditable && !nextIsKbOpen && visH >= fh - 100) ? (window.scrollY || 0) : 0;
    const curAppScrollTop = (!isN && appEl) ? (appEl.scrollTop || 0) : 0;
    if (curNarrowScrollY > 0) nextVTop = "0px";
    const colSc = view === "collie" ? viewScroller("collie") : null;
    if ((vhChanged || widthChanged || kbGrew) && !isInitial) {
      if (vhShrank && !widthChanged) {
        activeInline = getActiveInlineFocus();
        if (!activeInline && openInlineDecisionId && lastInlineFocusMeta?.id === openInlineDecisionId) {
          const d = !!lastInlineFocusMeta.inDrawer, sc = inlineScroller(d);
          if (isVoidInlineFocus(document.activeElement, sc)) {
            activeInline = { inp: null, entryId: openInlineDecisionId, inDrawer: d, scroller: sc };
          }
        }
        if (!activeInline && view === "collie" && replyTo?.entry && colSc?.isConnected
          && (document.activeElement?.id === "super-input" || !$("#re-draft")?.hidden)) {
          activeReplyTarget = { entryId: replyTo.entry, scroller: colSc };
        }
      }
      screenPinned = view === "pane" && curMode() === "screen" && !!term?.buffer?.active && screenNearBottom();
      wdScreenPinned = !!activeWorkerKey && curWdMode() === "screen" && !!wdTerm?.buffer?.active && wdScreenNearBottom();
      if (vhShrank) {
        for (const el of document.querySelectorAll(".viewer, #log, #td-body, #wd-thread, #wd-log")) {
          if (!el.offsetParent || (activeInline && activeInline.scroller === el) || (activeReplyTarget && activeReplyTarget.scroller === el)) continue;
          if (el === colSc && (!collieStickBottom || activeJump || isCollieAutoScrollLocked())) continue;
          const sh = el.scrollHeight, ch = el.clientHeight, st = el.scrollTop;
          if (sh - st - ch <= AT_BOTTOM_PX || (widthChanged && el === colSc && collieStickBottom && !activeJump && !isCollieAutoScrollLocked())) {
            pinTargets.push({ el, sh });
            pinInfo.set(el, { sh, ch, st });
          }
        }
      } else if (widthChanged && colSc && colSc.offsetParent && collieStickBottom && !activeJump && !isCollieAutoScrollLocked() && !(activeInline && activeInline.scroller === colSc)) {
        // Keep bottom-pinned chat glued across orientation change.
        pinTargets.push({ el: colSc, sh: colSc.scrollHeight });
      }
      if (wantKbFlip) {
        kbFlipPlan = readKbFlipPlan(deltaH, pinInfo);
        if (kbFlipPlan && kbFlipPlan.dir < 0 && kbFlipPlan.scroller) {
          for (let i = pinTargets.length - 1; i >= 0; i--) {
            if (pinTargets[i].el === kbFlipPlan.scroller) pinTargets.splice(i, 1);
          }
        }
      }
    }

    // 2) Write phase (style mutations only; zero post-write layout reads).
    const hadWideInsets = (lastKI > 0) || (lastKT > 0);
    if (vhChanged || widthChanged || modeChg) clearKbFlip({ deferPin: true });
    lastNarrow = isN; lastVWNum = nextVWNum; lastFH = fh; lastBaseH = nextBaseH; lastSideLockH = nextSideLockH; lastKI = ki; lastKT = kt;
    lastKbBottom = nextKbBottom;
    if (kbOpenChg) {
      lastIsKbOpen = nextIsKbOpen;
      appEl?.classList?.toggle?.("is-kb-open", nextIsKbOpen);
    }
    if (vhShrank && !widthChanged) vvLastShrankAt = performance.now();
    if (vhChanged) {
      lastVH = nextVH; lastVHNum = visH;
    }
    if (vtopChanged || curNarrowScrollY > 0) lastVTop = nextVTop;

    if (isN) {
      if (modeChg || hadWideInsets) {
        applyWideKeyboardInsets("0px", "0px");
        if (modeChg) applyWideBaseHeight("");
      }
      if (vhChanged || modeChg || widthChanged) {
        if (appEl?.style) appEl.style.height = nextVH;
        if (isInitial || modeChg || widthChanged || hasViewportOverlayOpen()) {
          if (rootVHSyncTimer) { clearTimeout(rootVHSyncTimer); rootVHSyncTimer = 0; }
          rootVHSyncPending = false;
          const consumersOnly = !isInitial && !widthChanged && !modeChg && nextIsKbOpen;
          if (!consumersOnly) rootVHStale = false;
          setRootVH(nextVH, { consumersOnly });
        } else {
          if ((kbOpenChg && !nextIsKbOpen) || (!nextIsKbOpen && Math.abs(deltaH) > 24)) {
            rootVHStale = true;
          }
          rootVHSyncPending = true;
          if (rootVHSyncTimer) clearTimeout(rootVHSyncTimer);
          rootVHSyncTimer = setTimeout(syncRootVHNow, 140);
        }
        if (!isInitial && vhChanged) noteViewportHeightTick();
      }
      if (vtopChanged || modeChg || curNarrowScrollY > 0) {
        if (appEl?.style) appEl.style.setProperty("--vtop", nextVTop);
        else root.setProperty("--vtop", nextVTop);
      }
      if (vtopChanged || kbBottomChg || modeChg || isInitial || curNarrowScrollY > 0) {
        syncMobileOverlayInsets(nextVTop, nextKbBottom);
      }
      if (curNarrowScrollY > 0) {
        try { window.scrollTo?.(0, 0); } catch {}
      }
    } else {
      if (appEl?.style) {
        if (appEl.style.height) appEl.style.height = "";
        if (appEl.style.getPropertyValue?.("--vtop")) appEl.style.removeProperty?.("--vtop");
      }
      if (modeChg || kbBottomChg) syncMobileOverlayInsets("0px", "0px");
      if (lockChg || modeChg || isInitial) applyWideBaseHeight(nextSideLockH);
      if (kbChg || modeChg || isInitial) {
        applyWideKeyboardInsets(kt + "px", ki + "px");
        if (hadWideInsets && ki === 0 && kt === 0 && view === "collie") {
          if (typeof requestAnimationFrame === "function") {
            requestAnimationFrame(() => { if (view === "collie") updateSuperJump(); });
          } else {
            updateSuperJump();
          }
        }
      }
      const ov = hasWideRootVHOverlayOpen();
      if (isInitial || baseChg || modeChg || ov) {
        if (rootVHSyncTimer) { clearTimeout(rootVHSyncTimer); rootVHSyncTimer = 0; }
        rootVHSyncPending = false;
        setRootVH(ov ? nextVH : (nextBaseH + "px"));
      }
      if (vhChanged) {
        if (activeWorkerKey) syncStartupBriefVH($("#wd-thread"), nextVH);
        if (view === "pane") syncStartupBriefVH($("#thread"), nextVH);
      }
      if (!isInitial && vhChanged) noteViewportHeightTick();
      if (curAppScrollTop > 0 && appEl) appEl.scrollTop = 0;
      if (curScrollY > 0) {
        try { window.scrollTo?.(0, 0); } catch {}
      }
    }
    if (kbFlipPlan) beginKbFlip(kbFlipPlan);

    // Watchdog for stuck keyboard splits when focus is gone.
    if (!zoomed && !anyEditable && ((isN && (fh - visH > 100 || nextIsKbOpen)) || (!isN && (ki > 40 || kt > 40)))) {
      if (!kbBlurResetTimer) scheduleUnfocusedViewportHeal(600);
    } else {
      cancelUnfocusedViewportHeal();
    }
    if (!isInitial && (vhChanged || vtopChanged || kbChg || curNarrowScrollY > 0)) {
      activeJump?.scheduleRecheck?.();
    }

    // 3) Post-layout pin phase (deferred to next clean frame; zero forced reflow).
    if (pinTargets.length || screenPinned || wdScreenPinned || (vhShrank && (activeInline || activeReplyTarget))) {
      const applyPin = () => {
        setVHPinRAF = 0;
        if (pinTargets.length) {
          markProgrammaticScroll(140);
          for (const { el } of pinTargets) {
            if (!el.isConnected) continue;
            const sh = el.scrollHeight;
            if (sh - el.scrollTop - el.clientHeight > 1) el.scrollTop = sh;
          }
        }
        if (screenPinned) { fitTerm(); term?.scrollToBottom?.(); }
        if (wdScreenPinned) { fitWdTerm(); wdTerm?.scrollToBottom?.(); }
        if (vhShrank && activeInline && openInlineDecisionId === activeInline.entryId) {
          if (!isInlineInputEl(document.activeElement) && isVoidInlineFocus(document.activeElement, activeInline.scroller)) {
            focusInlineDecisionInput(activeInline.entryId, { inDrawer: activeInline.inDrawer });
          }
          if (activeInline.scroller?.isConnected) {
            ensureInlineCardVisible(activeInline.scroller, activeInline.entryId, { inDrawer: activeInline.inDrawer, instant: true });
          }
        }
        if (vhShrank && activeReplyTarget && replyTo?.entry === activeReplyTarget.entryId && activeReplyTarget.scroller?.isConnected) {
          ensureReplyTargetVisible(activeReplyTarget.scroller, activeReplyTarget.entryId, { instant: true });
        }
      };
      if (typeof requestAnimationFrame === "function") {
        if (setVHPinRAF) cancelAnimationFrame(setVHPinRAF);
        setVHPinRAF = requestAnimationFrame(applyPin);
      } else {
        applyPin();
      }
    }
  }
  function scheduleSetVH() {
    if (setVHRAF) return;
    if (typeof requestAnimationFrame === "function") {
      setVHRAF = requestAnimationFrame(() => { setVHRAF = 0; setVH(); });
    } else {
      setVH();
    }
  }
  function reconcileMobileViewportAfterReturn() {
    const opts = arguments[0] && typeof arguments[0] === "object" ? arguments[0] : null;
    if (isEditableFocused()) return;
    const healed = forceResetStuckViewport();
    if (narrow() && ((window.scrollY || 0) > 0 || (window.scrollX || 0) > 0 || opts?.afterExternalReturn)) {
      try { window.scrollTo?.(0, 0); } catch {}
    }
    scheduleSetVH();
    if (healed || opts?.afterExternalReturn) {
      cancelMobileReturnHealTimers();
      mobileReturnHealTimer1 = setTimeout(() => {
        mobileReturnHealTimer1 = 0;
        if (!isEditableFocused()) { forceResetStuckViewport(); scheduleSetVH(); }
      }, 180);
      mobileReturnHealTimer2 = setTimeout(() => {
        mobileReturnHealTimer2 = 0;
        if (!isEditableFocused()) { forceResetStuckViewport(); scheduleSetVH(); }
      }, 450);
    }
  }
  function cancelKbBlurWatchdogs() {
    if (kbBlurCheckTimer) { clearTimeout(kbBlurCheckTimer); kbBlurCheckTimer = 0; }
    if (kbBlurResetTimer) { clearTimeout(kbBlurResetTimer); kbBlurResetTimer = 0; }
    if (kbBlurFollowupTimer) { clearTimeout(kbBlurFollowupTimer); kbBlurFollowupTimer = 0; }
  }
  document.addEventListener("focusin", (e) => {
    const t = e.target;
    if (!isKeyboardEditableEl(t)) return;
    lastBlurAt = 0;
    const hadStaleVV = staleVVUntilNextFocus;
    staleVVUntilNextFocus = false;
    const hadWideDismissGuard = !narrow() && !!kbBlurResetTimer;
    cancelKbBlurWatchdogs();
    cancelUnfocusedViewportHeal();
    cancelMobileReturnHealTimers();
    if (activeJump && t.id !== "super-search-input") {
      cancelActiveJump();
    }
    if (hadWideDismissGuard || hadStaleVV) scheduleSetVH();
    if (isInlineInputEl(t) || (t.id === "super-input" && replyTo?.entry)) {
      scheduleCommentKeyboardSettle();
    }
    if (!isKbFlipActive()) return;
    if (kbFlipDir > 0 || t !== kbFlipFocusedEl) clearKbFlip({ flushVH: true });
  }, true);
  document.addEventListener("focusout", (e) => {
    const t = e.target;
    if (!isKeyboardEditableEl(t)) return;
    lastBlurAt = performance.now();
    cancelCommentKeyboardSettle();
    cancelKbBlurWatchdogs();
    cancelUnfocusedViewportHeal();
    const runCheck = () => {
      kbBlurCheckTimer = 0;
      if (isEditableFocused()) return;
      if (narrow()) {
        try { window.scrollTo?.(0, 0); } catch {}
        scheduleSetVH();
      } else {
        scheduleSetVH();
      }
    };
    const runForceReset = () => {
      kbBlurResetTimer = 0;
      if (isEditableFocused()) return;
      forceResetStuckViewport();
      scheduleSetVH();
    };
    const runFollowupReset = () => {
      kbBlurFollowupTimer = 0;
      if (isEditableFocused()) return;
      forceResetStuckViewport();
    };
    kbBlurCheckTimer = setTimeout(runCheck, narrow() ? 120 : 160);
    kbBlurResetTimer = setTimeout(runForceReset, 380);
    kbBlurFollowupTimer = setTimeout(runFollowupReset, 750);
  }, true);
  // Heal silent iOS visualViewport restore on next tap.
  document.addEventListener("touchend", () => {
    if (isEditableFocused() || isKbFlipActive()) return;
    const v = window.visualViewport;
    if (narrow()) {
      const winH = (typeof innerHeight === "number" && innerHeight > 0) ? Math.round(innerHeight) : 0;
      const vvH = (v && typeof v.height === "number" && v.height > 0) ? Math.round(v.height) : 0;
      const zoomed = !!(v && typeof v.scale === "number" && v.scale > 1.02);
      if (zoomed) return;
      const fhNow = resolveNarrowFullHeight(winH, vvH, zoomed);
      if (fhNow > 0 && lastVHNum > 0 && (
        (fhNow - lastVHNum > 24 && (!vvH || vvH >= fhNow - 24))
        || (fhNow - lastVHNum > 100 && (!kbBlurResetTimer || vvH >= fhNow - 100))
      )) {
        forceResetStuckViewport();
        scheduleSetVH();
      }
    } else if (lastKI > 40 || lastKT > 40) {
      const vvH = (v && typeof v.height === "number" && v.height > 0) ? Math.round(v.height) : 0;
      const fhNow = (typeof innerHeight === "number" && innerHeight > 0) ? Math.round(innerHeight) : 0;
      if (!vvH || (fhNow > 0 && vvH >= fhNow - 20)) {
        forceResetStuckViewport();
        scheduleSetVH();
      }
    }
  }, { passive: true });
  if (isIOSCriOS()) {
    let criTouchX = 0, criTouchY = 0, criGuard = false, criScroller = null;
    const findVerticalScroller = (node) => {
      let cur = node;
      while (cur && cur !== document.body && cur !== document.documentElement) {
        if (cur.scrollHeight > cur.clientHeight + 1) {
          const ov = typeof getComputedStyle === "function" ? getComputedStyle(cur).overflowY : "";
          if (ov === "auto" || ov === "scroll" || ov === "overlay") return cur;
        }
        cur = cur.parentElement;
      }
      return null;
    };
    document.addEventListener("touchstart", (e) => {
      criGuard = false;
      criScroller = null;
      if (!e.touches || e.touches.length !== 1) return;
      const t = e.target;
      criTouchX = e.touches[0].clientX;
      criTouchY = e.touches[0].clientY;
      if (t?.closest?.(".collie-top, .d-head, .composer, .side-head")) {
        criGuard = true;
        return;
      }
      criScroller = findVerticalScroller(t);
      if (criScroller && criScroller.scrollTop <= 0) criGuard = true;
    }, { passive: true });
    document.addEventListener("touchmove", (e) => {
      if (!criGuard || !e.touches || e.touches.length !== 1) return;
      if (criScroller && criScroller.scrollTop > 0) { criGuard = false; return; }
      const dy = e.touches[0].clientY - criTouchY;
      const dx = e.touches[0].clientX - criTouchX;
      if (dy < -2) { criGuard = false; return; }
      if (dy > 4 && Math.abs(dy) >= Math.abs(dx) && e.cancelable) {
        e.preventDefault();
      }
    }, { passive: false });
    document.addEventListener("touchend", () => { criGuard = false; criScroller = null; }, { passive: true });
    document.addEventListener("touchcancel", () => { criGuard = false; criScroller = null; }, { passive: true });
  }
  function scheduleOrientationReconcile() {
    orientSettleUntil = performance.now() + 600;
    syncSideOverlayMode();
    scheduleSetVH();
    if (view === "collie") reanchorCollieOnViewportChange(true);
    if (orientSyncRAF && typeof cancelAnimationFrame === "function") cancelAnimationFrame(orientSyncRAF);
    if (orientSyncTimer1) clearTimeout(orientSyncTimer1);
    if (orientSyncTimer2) clearTimeout(orientSyncTimer2);
    const reconcile = () => {
      syncSideOverlayMode();
      scheduleSetVH();
    };
    if (typeof requestAnimationFrame === "function") {
      orientSyncRAF = requestAnimationFrame(() => { orientSyncRAF = 0; reconcile(); });
    }
    orientSyncTimer1 = setTimeout(() => { orientSyncTimer1 = 0; reconcile(); }, 180);
    orientSyncTimer2 = setTimeout(() => { orientSyncTimer2 = 0; reconcile(); }, 420);
  }
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      if (isKbFlipActive()) clearKbFlip();
    } else {
      syncSideOverlayMode();
      syncDrawerScrimsForViewport({ force: true });
      reconcileMobileViewportAfterReturn({ afterExternalReturn: true });
      scheduleSetVH();
    }
  });
  window.visualViewport?.addEventListener("resize", scheduleSetVH);
  window.visualViewport?.addEventListener("scroll", scheduleSetVH);
  addEventListener("resize", scheduleSetVH);
  addEventListener("orientationchange", scheduleOrientationReconcile);
  addEventListener("pageshow", () => {
    syncSideOverlayMode();
    syncDrawerScrimsForViewport({ force: true });
    reconcileMobileViewportAfterReturn({ afterExternalReturn: true });
    scheduleSetVH();
  });
  addEventListener("focus", () => {
    if (!isEditableFocused()) reconcileMobileViewportAfterReturn({ afterExternalReturn: true });
  });
  setVH();

  // ───────────────────────────── boot
  function stripLarkJumpParams() {
    if (!location.search) return;
    const q = new URLSearchParams(location.search);
    let dirty = false;
    for (const k of ["lk_mobile_jump_to_browser", "lk_jump_to_browser"]) {
      if (q.has(k)) { q.delete(k); dirty = true; }
    }
    if (!dirty) return;
    const rest = q.toString();
    history.replaceState(history.state, "", location.pathname + (rest ? "?" + rest : "") + location.hash);
  }
  function capturePeerInviteFromURL() {
    let found = "";
    let nextSearch = location.search;
    let nextHash = location.hash;
    let dirty = false;
    if (location.search) {
      const q = new URLSearchParams(location.search);
      if (q.has("peer_invite")) {
        found = String(q.get("peer_invite") || "").trim();
        q.delete("peer_invite");
        const rest = q.toString();
        nextSearch = rest ? "?" + rest : "";
        dirty = true;
      }
    }
    if (!found && location.hash) {
      const m = /^#(?:\/)?peer_invite=(.+)$/i.exec(location.hash);
      if (m) {
        try { found = decodeURIComponent(m[1]).trim(); } catch { found = m[1].trim(); }
        nextHash = "";
        dirty = true;
      }
    }
    if (dirty) {
      history.replaceState(history.state, "", location.pathname + nextSearch + nextHash);
    }
    if (found) {
      const norm = extractPeerInviteCode(found);
      found = isCanonicalPeerInvite(norm) ? norm : found;
      pendingPeerInvite = found;
    }
    return found;
  }
  addEventListener("hashchange", () => {
    const inv = capturePeerInviteFromURL();
    if (inv && booted && !isLoginVisible()) {
      pendingPeerInvite = "";
      openPeerModal("add", { sub: "scan", inviteRaw: inv, refresh: true });
    }
  });
  var _sideHydrateRevealTimer = 0;
  function clearSideHydrating() {
    if (_sideHydrateRevealTimer) { clearTimeout(_sideHydrateRevealTimer); _sideHydrateRevealTimer = 0; }
    const sc = $(".side-scroll");
    if (sc?.classList) sc.classList.remove("is-side-hydrating", "is-side-reveal");
  }
  async function boot() {
    clearSideHydrating();
    if (typeof clearNotebookColdHydrating === "function") clearNotebookColdHydrating(false);
    stripLarkJumpParams();
    capturePeerInviteFromURL();
    const q = new URLSearchParams(location.search);
    const t = q.get("t"), code = q.get("pair");
    const hasAuthParam = !!(t || code);

    // SWR instant paint from cached local snapshot.
    let paintedFromCache = false;
    if (!hasAuthParam && !liveSuperSynced && !sup.entries.length) {
      const snap = readSnapCache();
      if (snap?.sup) {
        cachePreAuth = true;
        hydratedFromCache = true;
        userScrolledSinceCacheHydrate = false;
        collieUserGestureSinceHydrate = false;
        sup = normSup(snap.sup, { skipSpill: true, hydrating: true });
        if (snap.state) setLocalState(snap.state);
        cachedUnreadFirstId = computeUnreadInfo(sup.entries, readCursorId).firstUnreadId || "";
        syncCollieNotifyWatermark(sup.entries, false);
        $("#login").hidden = true;
        $("#app").hidden = false;
        const recentEl = $("#recent-list");
        const savedRecentH = Number(store.get("recentListH", 0)) || 0;
        if (recentEl?.style && savedRecentH > 0 && savedRecentH <= 600) {
          recentEl.style.minHeight = `${Math.round(savedRecentH)}px`;
        }
        setMode(mode);
        booted = false;
        view = undefined;
        route();
        booted = true;
        paintedFromCache = true;
      }
    }

    if (hasAuthParam) {
      const isAccountSwitch = !!(code || (t && t.trim() !== authBackup.get()));
      if (isAccountSwitch) clearSnapCache();
      let authRedirect = "";
      try { authRedirect = (code ? await pair(code) : await login(t)) || ""; }
      catch (err) {
        if (code) {
          loginPairFailed = true;
          $("#login-error").textContent = err.message;
        }
      }
      q.delete("t"); q.delete("pair");
      const rest = q.toString();
      history.replaceState(history.state, "", location.pathname + (rest ? "?" + rest : "") + location.hash);
      if (maybeRedirectToDefaultPlugin(authRedirect)) return;
    }

    try { await api("/api/session", { timeout: 8000 }); } catch (err) {
      cachePreAuth = false;
      if (isLoginVisible()) return; // genuine 401/403 already switched to #login
      offlineBootPending = true;
      setConnDotState(false);
      if (!paintedFromCache) {
        showBootOfflineOverlay(err?.message);
      }
      scheduleBootRetry();
      return;
    }
    cancelBootRetry();
    cancelSessionAutoRecover();
    cancelLoginSelfHeal();
    hideBootOfflineOverlay();
    cachePreAuth = false;
    if (paintedFromCache) {
      try { if (typeof observeThumbs === "function") observeThumbs($("#super-thread")); } catch {}
      try { if (typeof observeVideos === "function") observeVideos($("#super-thread")); } catch {}
    }
    offlineBootPending = false;
    loginPairFailed = false;
    $("#login-error").textContent = "";
    syncLoginTip();

    const seqBeforeFetch = loginSeq;
    let stateSettled = false;
    let liveSt = null;
    const bootAutoTab = parseAutoHashTab(location.hash);
    if (bootAutoTab) { autoTab = bootAutoTab; store.set("autoTab", autoTab); }
    if (location.hash === "#/auto" || location.hash.startsWith("#/auto?") || (!location.hash && !narrow() && store.get("last", "#/collie") === "#/auto")) {
      if (autoTab === "integrations") warmAutoIntegrations();
      else if (autoTab === "settings") fetchSettingsCached().catch(() => null);
    } else if (location.hash === "#/prefs" || location.hash.startsWith("#/prefs?") || (!location.hash && !narrow() && store.get("last", "#/collie") === "#/prefs")) {
      fetchSettingsCached().catch(() => null);
    }
    apiEtags.delete("super");
    apiEtags.delete("state");
    const superP = api("/api/super", { etagKey: "super" }).then((r) => (r && !r._notModified ? r : null)).catch(() => null);
    loadAgentPlugins("").then((rec) => {
      if ((rec?.plugins || []).length) {
        renderSide();
        renderTarget();
      }
    }).catch(() => {});
    const stateP = api("/api/state", { etagKey: "state" }).then((v) => {
      stateSettled = true;
      liveSt = (v && !v._notModified) ? v : null;
      return liveSt;
    }).catch(() => {
      stateSettled = true;
      return null;
    });
    const liveSup = await superP;
    if (loginSeq !== seqBeforeFetch) return;
    if (liveSup?.plugins_summary) {
      if ((liveSup.plugins_summary.total || 0) > 0 && !pluginsPayload) {
        fetchAutoPlugins();
      } else if (!liveSup.plugins_summary.total && typeof clearSidePluginsCache === "function") {
        clearSidePluginsCache();
      }
    }
    if (!stateSettled) {
      await Promise.race([stateP, new Promise((r) => setTimeout(r, 40))]);
      if (loginSeq !== seqBeforeFetch) return;
    }

    if (paintedFromCache) {
      clearSideHydrating();
      if (typeof clearNotebookColdHydrating === "function") clearNotebookColdHydrating(false);
      if (liveSup) {
        applyLiveSuper(liveSup, { fromCacheReconcile: true, allowNotify: false, liveState: liveSt });
      } else if (liveSt) {
        setLocalState(liveSt);
        renderSide();
        if (view === "collie") renderSuper({ noEnterAnim: true });
        scheduleSnapCacheWrite();
      }
      if (!stateSettled) {
        stateP.then((lateSt) => {
          if (!lateSt || loginSeq !== seqBeforeFetch) return;
          setLocalState(lateSt);
          scheduleLiveUpdates(LIVE_SIDE | LIVE_UPDATE_ENTRY | (view === "pane" ? LIVE_HEAD : 0) | (view === "collie" ? LIVE_SUPER : 0));
          scheduleSnapCacheWrite();
        });
      }
      connect();
      initQuotaIfLoaded();
      loadHubs();
      checkUpdates();
      if (view === "collie") {
        collieBgHydrated = true;
        renderTarget(true);
        loadNotebook(false);
      } else if (view) {
        view = undefined;
        route();
      }
    } else {
      if (liveSup) {
        applyLiveSuper(liveSup, { skipRender: true, allowNotify: false, liveState: liveSt });
      } else if (liveSt) {
        setLocalState(liveSt);
        scheduleSnapCacheWrite();
      }
      if (!stateSettled) {
        stateP.then((lateSt) => {
          if (!lateSt || loginSeq !== seqBeforeFetch) return;
          setLocalState(lateSt);
          scheduleLiveUpdates(LIVE_SIDE | LIVE_UPDATE_ENTRY | (view === "pane" ? LIVE_HEAD : 0) | (view === "collie" ? LIVE_SUPER : 0));
          scheduleSnapCacheWrite();
        });
      }
      loadHubs();
      checkUpdates();
      const sideScrollEl = $(".side-scroll");
      if (sideScrollEl && (!stateSettled || (!ext.length && !hist.length))) {
        sideScrollEl.classList.add("is-side-hydrating");
      } else {
        clearSideHydrating();
      }
      $("#login").hidden = true;
      $("#app").hidden = false;
      setMode(mode);
      connect();
      initQuotaIfLoaded();
      booted = false;
      view = undefined;
      route();
      booted = true;
    }
    scheduleAutoWarmup();
    const extBootP = loadExternal();
    clearInterval(extTimer);
    const histBootP = loadHistory();
    Promise.allSettled([extBootP, histBootP]).then(() => {
      if (loginSeq !== seqBeforeFetch) return;
      const settleRecentH = () => {
        if (loginSeq !== seqBeforeFetch) return;
        const rl = $("#recent-list");
        if (!rl) return;
        if (rl.style?.minHeight) rl.style.minHeight = "";
        if (!narrow() && rl.offsetHeight > 0 && rl.offsetHeight <= 600) {
          store.set("recentListH", Math.round(rl.offsetHeight));
        }
      };
      if (typeof requestAnimationFrame === "function") requestAnimationFrame(settleRecentH);
      else settleRecentH();
    });
    if ($(".side-scroll")?.classList?.contains("is-side-hydrating")) {
      if (_sideHydrateRevealTimer) { clearTimeout(_sideHydrateRevealTimer); _sideHydrateRevealTimer = 0; }
      const finishSideHydration = () => {
        if (_sideHydrateRevealTimer) { clearTimeout(_sideHydrateRevealTimer); _sideHydrateRevealTimer = 0; }
        if (loginSeq !== seqBeforeFetch) return;
        const sc = $(".side-scroll");
        if (!sc || !sc.classList?.contains("is-side-hydrating")) return;
        try { renderSide(); } catch {}
        sc.classList.remove("is-side-hydrating");
        if (gmLive()) {
          sc.classList.add("is-side-reveal");
          setTimeout(() => { sc.classList?.remove("is-side-reveal"); }, 220);
        }
      };
      _sideHydrateRevealTimer = setTimeout(finishSideHydration, 450);
      Promise.allSettled([stateP, extBootP, histBootP]).then(() => {
        if (loginSeq !== seqBeforeFetch) return;
        if (typeof requestAnimationFrame === "function") requestAnimationFrame(finishSideHydration);
        else finishSideHydration();
      });
    }
    // Load custom identity, UI preferences (if not already delivered via /api/super), & peer avatars asynchronously.
    loadIdentity();
    if (typeof loadUIPrefs === "function" && !uiPrefsSynced) loadUIPrefs();
    loadPeerAvatarMap();
    // Poll external sessions / history only while visible and the sidebar (or ext view) is actually open.
    const isExtPollVisible = () => {
      if (view === "ext") return true;
      const w = vpWidth();
      if (w <= 760) return !document.body?.classList?.contains("show-main");
      if (isOverlaySidebarViewport()) return !!sideOverlayOpen;
      return !sideCollapsed && !$("#app")?.classList?.contains("side-collapsed");
    };
    let tick = 0;
    extTimer = setInterval(() => {
      if (isLoginVisible() || document.hidden || !isExtPollVisible()) return;
      loadExternal();
      if (++tick % 3 === 0) loadHistory();
    }, 12000);
    offerLocalApp();
    if (pendingPeerInvite) {
      const rawInv = pendingPeerInvite;
      pendingPeerInvite = "";
      openPeerModal("add", { sub: "scan", inviteRaw: rawInv, refresh: true });
    }
  }

  var quotaLoadPromise = null, quotaScriptPromise = null, quotaOpenSeq = 0, quotaInited = false, quotaPendingEvent = null;
  function qLitePick(snap, ctx, reqKind) {
    if (reqKind && !ctx?.kind) return null;
    if (snap.trigger && (!ctx?.source || ctx.source === "router")) return snap.trigger;
    const as = snap.agents || [], ag = (ctx?.kind && as.find((a) => a?.status === "ok" && a.kind === ctx.kind)) || as.find((a) => a?.status === "ok");
    let min = 101;
    for (const p of ag?.pools || []) for (const w of p.windows || []) min = Math.min(min, w.over ? 0 : Math.max(0, Math.round(w.remaining_pct ?? 101)));
    return min > 100 ? null : { min, level: !min ? "exhausted" : min < 20 ? "low" : "normal", kind: ag.kind || "", fallback: !!(ctx?.kind && ag.kind !== ctx.kind) };
  }
  function renderQuotaTriggersLite() {
    if (quotaInited && window.__collieQuota?.syncTriggers) return;
    const snap = quotaPendingEvent, rt = sup?.router;
    const sum = snap ? qLitePick(snap, resolveActiveQuotaContext())
      : (rt?.error?.code === "quota" ? { min: 0, level: "exhausted", kind: rt.quota_kind || rt.kind || "" } : null);
    const dSum = snap && composerDispatchBarEnabled() ? (snap.dispatch_trigger || qLitePick(snap, resolveDispatchQuotaContext(), 1)) : null;
    const show = !!sum, lv = sum?.level || "", fb = !!sum?.fallback, pct = show ? `${sum.min}%` : "";
    const tip = `${tx("quota.title", "")}${show ? ` · ${sum.kind ? sum.kind + " " : ""}${pct}` : ""}`;
    const setLv = (el, on, l) => { el.classList.toggle("is-low", on && l === "low"); el.classList.toggle("is-exhausted", on && l === "exhausted"); };
    const set = (el, on, l, txt, t) => { if (!el) return; el.hidden = !on; setLv(el, on, l); if (txt !== null) el.textContent = on ? txt : ""; el.title = on ? t : ""; };
    for (const id of ["#nav-quota", "#rail-quota"]) {
      const btn = $(id), ring = $(id + "-ring");
      if (!btn) continue;
      btn.hidden = !show; btn.title = tip; btn.setAttribute("aria-label", tip); btn.classList.toggle("is-quota-fallback", fb);
      if (ring) {
        const v = show ? String(sum.min) : "0";
        ring.classList.toggle("is-unknown", !show); ring.classList.toggle("is-fallback", show && fb); setLv(ring, show && !fb, lv);
        ring.setAttribute("value", v); ring.style.setProperty("--q-val", v);
      }
    }
    const dVis = !!(dSum && !dSum.fallback && dSum.scope !== "fallback"), dp = dVis ? `${dSum.min}%` : "", aVis = !dVis && show && !fb && sum.scope !== "all" && (lv === "low" || lv === "exhausted");
    set($("#t-quota"), dVis, dSum?.level, dp, dp);
    set($("#super-quota-alert"), aVis, lv, null, tip);
    const cTxt = $("#super-quota-alert-text");
    if (cTxt) cTxt.textContent = aVis ? tx(lv === "exhausted" ? "quota.composerExhausted" : "quota.composerLow", "", { pct }) : "";
    const chp = $("#chp-quota-sub");
    if (chp) { chp.textContent = show ? pct : tx("common.view", ""); setLv(chp, !fb, lv); chp.classList.toggle("is-fallback", fb); }
  }
  function initQuotaIfLoaded() {
    if (!window.__collieQuota?.init) return false;
    window.__collieQuota?.init?.({ api, toast, getContext: resolveActiveQuotaContext, getDispatchContext: resolveDispatchQuotaContext, deferRender: !!quotaPendingEvent });
    quotaInited = true;
    if (quotaPendingEvent) { const ev = quotaPendingEvent; quotaPendingEvent = null; try { window.__collieQuota?.onEvent?.(ev); } catch {} }
    return true;
  }
  function handleQuotaSSEEvent(parsed) {
    const q = window.__collieQuota;
    if (quotaInited && q?.onEvent) { q.onEvent(parsed); return; }
    quotaPendingEvent = parsed;
    if (q?.onEvent && isQuotaStyleReady()) { initQuotaIfLoaded(); return; }
    renderQuotaTriggersLite();
  }
  const findQuotaLink = () => document.querySelector?.('link[rel="stylesheet"][data-quota-css], link[rel="stylesheet"][href*="quota.css"]');
  const isQuotaStyleReady = () => { const el = findQuotaLink(); return !!(el && (el.dataset?.loaded === "1" || el.sheet)); };
  function loadQuotaStyle(url) {
    const existing = findQuotaLink();
    if (existing && (existing.dataset?.loaded === "1" || existing.sheet)) return Promise.resolve();
    return new Promise((resolve, reject) => {
      const link = existing || document.createElement("link");
      if (!existing) { link.rel = "stylesheet"; link.href = url; if (link.dataset) link.dataset.quotaCss = "1"; }
      link.addEventListener("load", () => { if (link.dataset) link.dataset.loaded = "1"; resolve(); }, { once: true });
      link.addEventListener("error", () => { try { link.remove?.(); } catch {} reject(0); }, { once: true });
      if (!existing) {
        const customLink = document.querySelector?.('link[rel="stylesheet"][href*="custom.css"]');
        if (customLink?.parentNode) customLink.parentNode.insertBefore(link, customLink);
        else (document.head || document.documentElement).appendChild(link);
      }
    });
  }
  function loadQuotaScript(url) {
    if (window.__collieQuota?.open) return Promise.resolve(window.__collieQuota);
    if (quotaScriptPromise) return quotaScriptPromise;
    const sp = new Promise((resolve, reject) => {
      const s = document.createElement("script");
      s.src = url; s.async = true;
      const fail = () => { try { s.remove?.(); } catch {} reject(0); };
      s.addEventListener("load", () => (window.__collieQuota?.open ? resolve(window.__collieQuota) : fail()), { once: true });
      s.addEventListener("error", fail, { once: true });
      (document.head || document.body || document.documentElement).appendChild(s);
    }).finally(() => { if (quotaScriptPromise === sp) quotaScriptPromise = null; });
    return (quotaScriptPromise = sp);
  }
  function ensureQuotaLoaded() {
    if (window.__collieQuota?.open && isQuotaStyleReady()) { if (!quotaInited) initQuotaIfLoaded(); return Promise.resolve(window.__collieQuota); }
    if (quotaLoadPromise) return quotaLoadPromise;
    const p = Promise.all([loadQuotaStyle(versionedLazyAssetUrl("quota.css", "css")), loadQuotaScript(versionedLazyAssetUrl("quota.js", "js"))])
      .then(([, apiObj]) => {
        const q = apiObj || window.__collieQuota;
        if (!q?.open || !isQuotaStyleReady()) throw 0;
        if (!quotaInited) initQuotaIfLoaded();
        return q;
      }).finally(() => { if (quotaLoadPromise === p) quotaLoadPromise = null; });
    return (quotaLoadPromise = p);
  }
  function openQuotaPopover(triggerEl) {
    if (window.__collieQuota?.open && isQuotaStyleReady()) { if (!quotaInited) initQuotaIfLoaded(); window.__collieQuota.open(triggerEl); return Promise.resolve(true); }
    const seq = ++quotaOpenSeq;
    return ensureQuotaLoaded().then(() => (seq === quotaOpenSeq ? (window.__collieQuota?.open?.(triggerEl), true) : false))
      .catch(() => { if (seq === quotaOpenSeq) toast(tx("common.quotaLoadFailed", ""), "attn"); return false; });
  }
  for (const qSel of ["#nav-quota", "#rail-quota", "#t-quota", "#super-quota-alert"]) {
    $(qSel)?.addEventListener("click", (e) => {
      if (quotaInited && window.__collieQuota?.open && isQuotaStyleReady()) return;
      e.preventDefault();
      openQuotaPopover(e.currentTarget);
    });
  }

  var shareCardLoadPromise = null;
  var shareCardScriptPromise = null;
  var shareCardOpenSeq = 0;
  function shareCardAssetUrl(fileName, refSel, refFile) {
    return lazyAssetUrl(fileName, refSel, refFile);
  }
  function isShareCardStyleReady() {
    const existing = document.querySelector?.('link[rel="stylesheet"][data-share-card-css], link[rel="stylesheet"][href*="share-card.css"]');
    return !!(existing && (existing.dataset?.loaded === "1" || existing.sheet));
  }
  function loadShareCardStyle(url) {
    const existing = document.querySelector?.('link[rel="stylesheet"][data-share-card-css], link[rel="stylesheet"][href*="share-card.css"]');
    if (existing && (existing.dataset?.loaded === "1" || existing.sheet)) return Promise.resolve();
    return new Promise((resolve, reject) => {
      const link = existing || document.createElement("link");
      if (!existing) {
        link.rel = "stylesheet";
        link.href = url;
        if (link.dataset) link.dataset.shareCardCss = "1";
      }
      link.addEventListener("load", () => { if (link.dataset) link.dataset.loaded = "1"; resolve(); }, { once: true });
      link.addEventListener("error", () => {
        try { link.remove?.(); } catch {}
        reject(new Error("share-card.css failed"));
      }, { once: true });
      if (!existing) {
        const customLink = document.querySelector?.('link[rel="stylesheet"][href*="custom.css"]');
        if (customLink?.parentNode) customLink.parentNode.insertBefore(link, customLink);
        else (document.head || document.documentElement).appendChild(link);
      }
    });
  }
  function loadShareCardScript(url) {
    if (window.__collieShareCard?.open) return Promise.resolve(window.__collieShareCard);
    if (shareCardScriptPromise) return shareCardScriptPromise;
    const sp = new Promise((resolve, reject) => {
      const script = document.createElement("script");
      script.src = url;
      script.async = true;
      script.addEventListener("load", () => {
        if (window.__collieShareCard?.open) resolve(window.__collieShareCard);
        else {
          try { script.remove?.(); } catch {}
          reject(new Error("share-card.js unavailable"));
        }
      }, { once: true });
      script.addEventListener("error", () => {
        try { script.remove?.(); } catch {}
        reject(new Error("share-card.js failed"));
      }, { once: true });
      (document.head || document.body || document.documentElement).appendChild(script);
    }).finally(() => {
      if (shareCardScriptPromise === sp) shareCardScriptPromise = null;
    });
    shareCardScriptPromise = sp;
    return sp;
  }
  function ensureShareCardLoaded() {
    if (window.__collieShareCard?.open && isShareCardStyleReady()) {
      window.__collieShareCard?.init?.({ getContext: resolveShareCardContext, toast });
      return Promise.resolve(window.__collieShareCard);
    }
    if (shareCardLoadPromise) return shareCardLoadPromise;
    const cssUrl = shareCardAssetUrl("share-card.css", 'link[rel="stylesheet"][href*="app.css"]', "app.css");
    const jsUrl = shareCardAssetUrl("share-card.js", 'script[src*="app.js"]', "app.js");
    const p = Promise.all([loadShareCardStyle(cssUrl), loadShareCardScript(jsUrl)])
      .then(([, apiObj]) => {
        const sc = apiObj || window.__collieShareCard;
        if (!sc?.open) throw new Error("share-card unavailable");
        if (!isShareCardStyleReady()) throw new Error("share-card.css failed");
        sc.init?.({ getContext: resolveShareCardContext, toast });
        return sc;
      })
      .finally(() => {
        if (shareCardLoadPromise === p) shareCardLoadPromise = null;
      });
    shareCardLoadPromise = p;
    return p;
  }
  function openShareCardForEntry(entryId) {
    const id = String(entryId || "");
    const opts = arguments[1] && typeof arguments[1] === "object" ? arguments[1] : null;
    const sc = window.__collieShareCard;
    if (sc?.open && isShareCardStyleReady()) {
      sc.init?.({ getContext: resolveShareCardContext, toast });
      sc.open(id, opts);
      return Promise.resolve(true);
    }
    const seq = ++shareCardOpenSeq;
    return ensureShareCardLoaded().then(() => {
      if (seq !== shareCardOpenSeq) return false;
      window.__collieShareCard?.open?.(id, opts);
      return true;
    }).catch(() => {
      if (seq === shareCardOpenSeq) {
        toast(tx("share.loadFailed", "分享卡组件加载失败，请重试"), "attn");
      }
      return false;
    });
  }

  var _panelsApi = null;
  var _panelsLoadPromise = null;
  var _panelsActionSeq = 0;
  function buildAppPanelsHost() {
    return {
      fn: {
        $, $$, AGENT_LABEL, agyRejectsEffort, ago, allKnownWorkers, anchorPopover, api,
        applyAutoBodyMode, applyComposerDispatchBarPref, applyDelegateDecisionPref, applyLook, archiveForWorker, AT_BOTTOM_PX,
        authFetch, autoCache, base, bindDrawerSheetDrag, builtinFileOverrideFor, cacheSettingsData,
        canApplyQueuedAutoUpdate, cancelQueuedUpdate, canTransitionDisplay, checkUpdates,
        chpCancelSettingsRefresh, chpHandleLiveRouter, chpSyncSettingsBase, cleanUpdateError,
        clearPopoverAnchorStyles, closeDirPick, closePick, COAT_GROUPS, COATS, collieAvatarImgHTML,
        composerDispatchBarEnabled, computeInboxSig, computeSettingsPlgSig, computeSettingsSig, computeTimersSig, copy, copyText,
        curLang, currentHubDisplayName, daySepLabel, defaultModelName, DELEGATE_DECISION_MAX_RUNES,
        delegateDecisionCustomLabel, delegateDecisionDefaultLabel, delegateDecisionEnabled,
        delegateDecisionPrefSig, devRename, drawNextShuffledIdx, EFFORT_LABEL, effectiveAgentLastError,
        effortsFor, ENGINE_OVERRIDE_ROWS, enhanceDirInput, esc, extractPeerInviteCode,
        extractPeerNameFromEventText, fetchAutoPlugins, fetchSettingsCached, fetchSuperPeers,
        filteredInboxTriggers, flashCopyButtonOk, flushPhraseCustomHubSync, FONTS, friendlyCatalogModelName,
        friendlyModelDisplay, fullTime, getAgentByName, gmIn, gmKeyed, gmLive, gmSw, grow,
        guardPopoverClosePin, handleHubSwitchClick, hasDistinctThinkingPhrases, hhmm, hubSwitchExtSVG,
        hydrateRichContent, identityDisplayName, identityErrorText, identityPreviewImgHTML, identityProfile,
        INBOX_PAGE_SIZE, inboxExpanded, inboxTextId, inspectCustomThinkingPhrases, INT_ICONS, intModal, isCanonicalPeerInvite,
        isIMEComposing, isLoginVisible, isOld, isPeerThreadId, isPopoverOpen, isPostCompositionSafariEnter,
        isWorkerAborted, jumpToEntry, kb, KIND_LABEL, loadAgentPlugins, loadAuto, loadExternal, loadHistory,
        loadHubs, loadLarkStatus, loadNotebook, loadRecommendedRoutines, loadUIPrefs, localDayKey, locInt,
        machineDisplay, markProgrammaticScroll, md, memDoneState, memFileCache, memImportFile,
        modelInfoResolved, modelsFor, narrow, newCode, normalizeAutoTab, normalizePeerInviteFrag,
        normalizePrefsTab, normalizeProactiveIntervalJS, normalizeThinkingPhrasePack,
        normalizeThinkingPhraseRaw, normModelKind, normSup, notifyEnvState, openAuto, openFile,
        openWorkerFromAnywhere, openWorkerFromLink, pad2, pairing, paneOf, parkOffscreenSuperRows,
        parsePeerThreadId, parseSafeHubUrl, parseSafePluginProxyUrl, patchHubSettings, patchPeerCardAvatar,
        patchSettingsPluginsInPlace, PEER_INVITE_V1_PREFIX, PEER_INVITE_V2_PREFIX, peerAvatarImgHTML,
        peerEventKindBadge, PI_THINKING_SUFFIX_RE, ping, pinPopoverForClose, plgSig, pluginCanOpenWeb,
        pluginCatalogByMachine, pluginCleanSummary, pluginGlyphKey, pluginIconSVG, pluginKindLabel,
        pluginLabelOf, pluginOpenWebHref, pluginSourceTypeLabel, pluginStateLabel, prefersPeerReducedMotion,
        prefersReducedMotion, prefs, processAvatarFile, RECOMMENDED_ROUTINE_DEFAULTS, RECOMMENDED_ROUTINE_TOTAL,
        recommendedBaseSnapshot, recommendedRoutinesFrom, releasePopoverClosePin, remote,
        renderCollieHead, renderRouterPendingBars, renderSide, renderSidePluginPages, renderSuper, renderTarget,
        renderUpdateEntry, repaintPeerAvatarSurfaces, replaceHash, requestHubUpdate, resetSuperWorkingPhraseDeck,
        resetUpdateFlow, resolveThinkingPhrasePool, restoreSimpleScroll, route, ROUTER, runeCount,
        saveIdentityPatch, schedulePhraseCustomHubSync, scheduleUnparkSuperRows, seedPeerAvatarData,
        selectCoatPref, setLocalState, setMode, setText, shouldShowPeerSubject, showLogin,
        SOURCE_LABEL, SOURCE_ZH, standalonePluginsFor, STATUS_LABEL, store, stripThreadMarkdownLine,
        superWorkingPoolSig, supportsNativeAnchorPositioning, supportsTopLayerExit, syncCoatPickerUI,
        syncDevModeUI, syncDispatchBarSwitchUI, syncPendingUpdateFromServer, syncPick, syncPrefsTabsUI,
        syncThreadComposerHint, syncUIPrefsPatch, THINKING_PHRASE_MAX_LINES, THINKING_PHRASE_MAX_RUNES,
        THINKING_PHRASE_PACKS, tilde, tildeForMachine, timeoutSignal, timerForm, timerModal, timerRunsOpen,
        title, toast, trackIME, triggerBlobDownload, tx, UPDATE_REQ_OPTS, updateFlow,
        updateQueuedLabel, updateQueuedNoteText, validateDelegateDecisionLabel, viewScroller,
        waitForNodesReconnect, when, workerDisplayName, workerLabelOf, workerStatus,
      },
      s: {
        get view() { return view; }, set view(v) { view = v; },
        get booted() { return booted; },
        get state() { return state; }, set state(v) { state = v; },
        get sup() { return sup; }, set sup(v) { sup = v; },
        get hubs() { return hubs; }, set hubs(v) { hubs = v; },
        get autoTab() { return autoTab; }, set autoTab(v) { autoTab = v; },
        get prefsTab() { return prefsTab; }, set prefsTab(v) { prefsTab = v; },
        get devTimer() { return devTimer; }, set devTimer(v) { devTimer = v; },
        get devAddr() { return devAddr; }, set devAddr(v) { devAddr = v; },
        get devPayload() { return devPayload; }, set devPayload(v) { devPayload = v; },
        get devHubAddOpen() { return devHubAddOpen; }, set devHubAddOpen(v) { devHubAddOpen = v; },
        get devAutoUpdate() { return devAutoUpdate; }, set devAutoUpdate(v) { devAutoUpdate = v; },
        get versionInfo() { return versionInfo; }, set versionInfo(v) { versionInfo = v; },
        get versionRetries() { return versionRetries; }, set versionRetries(v) { versionRetries = v; },
        get lastVersionCheckAt() { return lastVersionCheckAt; }, set lastVersionCheckAt(v) { lastVersionCheckAt = v; },
        get hubRestartWaitInFlight() { return hubRestartWaitInFlight; },
        get mode() { return mode; }, set mode(v) { mode = v; },
        get superWorkingTurnActive() { return superWorkingTurnActive; }, set superWorkingTurnActive(v) { superWorkingTurnActive = v; },
        get uiPrefsSynced() { return uiPrefsSynced; }, set uiPrefsSynced(v) { uiPrefsSynced = v; },
        get phraseCustomSyncTimer() { return phraseCustomSyncTimer; }, set phraseCustomSyncTimer(v) { phraseCustomSyncTimer = v; },
        get phraseCustomPendingVal() { return phraseCustomPendingVal; }, set phraseCustomPendingVal(v) { phraseCustomPendingVal = v; },
        get intPayload() { return intPayload; }, set intPayload(v) { intPayload = v; },
        get peersPayload() { return peersPayload; }, set peersPayload(v) { peersPayload = v; },
        get pluginsPayload() { return pluginsPayload; }, set pluginsPayload(v) { pluginsPayload = v; },
        get pluginsFetchGen() { return pluginsFetchGen; }, set pluginsFetchGen(v) { pluginsFetchGen = v; },
        get pluginsFetchPromise() { return pluginsFetchPromise; }, set pluginsFetchPromise(v) { pluginsFetchPromise = v; },
        get intModalKind() { return intModalKind; }, set intModalKind(v) { intModalKind = v; },
        get intModalDraft() { return intModalDraft; }, set intModalDraft(v) { intModalDraft = v; },
        get inboxThread() { return inboxThread; }, set inboxThread(v) { inboxThread = v; },
        get inboxLoadSeq() { return inboxLoadSeq; }, set inboxLoadSeq(v) { inboxLoadSeq = v; },
        get inboxRoutesOpen() { return inboxRoutesOpen; }, set inboxRoutesOpen(v) { inboxRoutesOpen = v; },
        get inboxPeerNames() { return inboxPeerNames; }, set inboxPeerNames(v) { inboxPeerNames = v; },
        get inboxRenderLimit() { return inboxRenderLimit; }, set inboxRenderLimit(v) { inboxRenderLimit = v; },
        get memEditing() { return memEditing; }, set memEditing(v) { memEditing = v; },
        get memData() { return memData; }, set memData(v) { memData = v; },
        get memQuery() { return memQuery; }, set memQuery(v) { memQuery = v; },
        get memPreSearchOpen() { return memPreSearchOpen; }, set memPreSearchOpen(v) { memPreSearchOpen = v; },
        get memSearchRemote() { return memSearchRemote; }, set memSearchRemote(v) { memSearchRemote = v; },
        get pickOpen() { return pickOpen; },
        get dirCtx() { return dirCtx; },
        get superPeersCache() { return superPeersCache; }, set superPeersCache(v) { superPeersCache = v; },
        get pendingJumpEntry() { return pendingJumpEntry; }, set pendingJumpEntry(v) { pendingJumpEntry = v; },
        get chpEngines() { return chpEngines; }, set chpEngines(v) { chpEngines = v; },
        get chpEnginesLoaded() { return chpEnginesLoaded; }, set chpEnginesLoaded(v) { chpEnginesLoaded = v; },
        get chpPendingModelName() { return chpPendingModelName; }, set chpPendingModelName(v) { chpPendingModelName = v; },
        get chpPopSig() { return chpPopSig; }, set chpPopSig(v) { chpPopSig = v; },
        get recommendedBase() { return recommendedBase; }, set recommendedBase(v) { recommendedBase = v; },
        get recommendedFoldOpen() { return recommendedFoldOpen; }, set recommendedFoldOpen(v) { recommendedFoldOpen = v; },
        get latestSettingsBase() { return latestSettingsBase; }, set latestSettingsBase(v) { latestSettingsBase = v; },
        get openSuperSearchWithQueryFn() { return openSuperSearchWithQueryFn; },
      },
    };
  }
  function mountAppPanelsIfRegistered() {
    if (_panelsApi) return _panelsApi;
    if (typeof window.__collieRegisterPanels === "function") {
      _panelsApi = window.__collieRegisterPanels(buildAppPanelsHost());
    }
    return _panelsApi;
  }
  function isAppPanelsLoaded() {
    return !!mountAppPanelsIfRegistered();
  }
  function loadLazyScriptBundle(fileName, mountFn) {
    const jsUrl = lazyAssetUrl(fileName, 'script[src*="app.js"]', "app.js");
    return new Promise((resolve, reject) => {
      const script = document.createElement("script");
      script.src = jsUrl;
      script.async = true;
      script.addEventListener("load", () => {
        let apiObj = null;
        try {
          apiObj = mountFn();
        } catch (err) {
          try { script.remove?.(); } catch {}
          reject(err);
          return;
        }
        if (apiObj) resolve(apiObj);
        else {
          try { script.remove?.(); } catch {}
          reject(new Error(`${fileName} unavailable`));
        }
      }, { once: true });
      script.addEventListener("error", () => {
        try { script.remove?.(); } catch {}
        reject(new Error(`${fileName} failed`));
      }, { once: true });
      (document.head || document.body || document.documentElement).appendChild(script);
    });
  }
  function ensureAppPanelsLoaded() {
    if (mountAppPanelsIfRegistered()) return Promise.resolve(_panelsApi);
    if (_panelsLoadPromise) return _panelsLoadPromise;
    const p = loadLazyScriptBundle("app-panels.js", mountAppPanelsIfRegistered).finally(() => {
      if (_panelsLoadPromise === p) _panelsLoadPromise = null;
    });
    _panelsLoadPromise = p;
    return p;
  }
  function yieldLazyOpenFrame() {
    if (typeof document === "undefined" || document.hidden) return Promise.resolve();
    if (typeof Document !== "function" || !(document instanceof Document)) return Promise.resolve();
    if (typeof requestAnimationFrame === "function") {
      return new Promise((resolve) => requestAnimationFrame(() => resolve()));
    }
    if (typeof scheduler !== "undefined" && typeof scheduler.yield === "function") {
      return scheduler.yield();
    }
    return new Promise((resolve) => setTimeout(resolve, 0));
  }
  function runLazyPanelAction(methodName, args, opts = {}) {
    if (typeof cancelParkedSuperTimer === "function") cancelParkedSuperTimer();
    const apiObj = mountAppPanelsIfRegistered();
    if (apiObj && typeof apiObj[methodName] === "function") {
      return apiObj[methodName](...args);
    }
    const seq = ++_panelsActionSeq;
    return ensureAppPanelsLoaded().then((loaded) => yieldLazyOpenFrame().then(() => {
      if (opts.guarded && seq !== _panelsActionSeq) return false;
      return loaded?.[methodName]?.(...args);
    })).catch(() => {
      if (!opts.silent && (!opts.guarded || seq === _panelsActionSeq)) {
        toast(tx("common.panelLoadFailed", "面板组件加载失败，请重试"), "attn");
      }
      return false;
    });
  }

  var _threadApi = null;
  var _threadLoadPromise = null;
  var _threadActionSeq = 0;
  function cancelPendingLazyThreadOpen() {
    _threadActionSeq++;
  }
  function buildAppThreadHost() {
    return {
      fn: {
        $, $$, AT_BOTTOM_PX, DrawerShell, ICON_SHARE, IMG_EXT, PAW_SVG_INNER,
        STATUS_LABEL, SUPER_JUMP_DIST, SUPER_JUMP_DIST_MOBILE, SUPER_WK_FADE_MS, ScrollController, TD_CACHE_MAX, _topicPinSettledSeq, activeCardPendingIdSet, activePending,
        allKnownEntries, anchorPopover, api, applyClapBtnState, applyColliePos, applyCopyOpenBtnState, applyDrawerReturnOnOpen,
        applyGroundingHintBtnState, applyNoCollapseTextareaHeight, applySingleTopicPinToCommittedFallback,
        applySingleTopicPinToServerList, archiveForWorker, beginCollieLayoutLock,
        bindComposer, bindCompositionGuard, bindDrawerSheetDrag, blockedWorkerLabel, canLoadOlder,
        canPatchSuperDom, cancelInitialAnchor, captureCollieAnchor, captureColliePos, captureCollieVisualShift,
        captureDesktopDrawerMetrics, captureDrawerResizeSnapshot, captureInlineInputFocus,
        captureNotesReturnTo, captureThreadReturnTo, carryRichVisualState, cleanLabel,
        cleanSelectionQuoteText, cleanTimerQuotePreview, cleanTopicText, clearDrawerReturnStack,
        clearKbFlip, clearMobileSheetOpen, clearPopoverAnchorStyles, clearPreStagedDesktopDrawer, clearSheetDismissMotion,
        clearSheetWillChange, closeFilePane, closeWorkerDrawer, collectNotebookTopicRows,
        collieAvatarImgHTML, collieRowAvatarHTML, computeCollieShiftPx, computeMsgStateContext,
        computeReplyThreads, computeSuperAttachedSpawns, computeUnreadInfo, curLang, dayBounds,
        dismissPending, disposeHtmlCardsIn, drawerDefaultW, drawerDragMaxW, drawerGripWideCut,
        effectiveAgentLastError, effectiveClaps, engineDisplayName, ensureDockedSidebarInteractive,
        ensureInlineCardVisible, entryGroundingSig, entryIdNum, entryKey, entryPendingNow, esc,
        extractGoalFromTask, extractPinnedTopicDisplay, find, finishDrawerGlide, flushParkedSuperRows,
        flushPendingUnreadAnchor, formatExcerptQuotes, formatQuoteSnippet, formatSlowTypingMeta,
        formatStuckTypingText, formatSubtleDayLabel, fullTime, getActiveInlineFocus,
        getAgentByName, getWorkerLookup, handleQuickOptionClick, hasDistinctThinkingPhrases, hhmm,
        holdScrimImmediate, hydrateRichContent, hydrateRichNodes, identityDisplayName, identityProfile,
        invalidateCollieThreadsMenu, invalidateEntryCaches, isAnyRightDrawerOpen, isCollieNearBottom,
        isCopyOpenUsed, isDesktopDrawerViewport, isDesktopThreadSideBySide, isHubDisconnected,
        isKbFlipActive, isLayoutGliding, isOverlaySidebarViewport, isPendingChatDelete, isPopoverOpen, isPureCheckEntry,
        isSilentAckEntering, isStructuredExternalQuote, isSuperComposerEmpty, isTimerQuote, isTopicRowPinned,
        isTopicUnread, isUserRecentlyActive, isWideNotesViewport, isWindowUnfocused, isWorkerAborted,
        jumpToEntry, mainColWidthChangesForDrawer, markPinnedTopicsMigrated, markProgrammaticScroll,
        markTopicRead, mergeTdEntries, msgStateSlotSig, narrow, nearBottom, normalizePinnedTopicKey, normalizeTopicKey, notebookTopicRowVisual,
        observeRichVisuals, openFile, openLightbox, openWorkerDrawer, openWorkerFromLink, parkOffscreenSuperRows, parseSuperNode,
        patchDecisionWrapInPlace, patchMsgWorkersInPlace,
        patchUserBelowStateBarInPlace, patchUserLeftPawSlotInPlace, pickedReplyOpts, pinPopoverForClose, pinnedTopicsLocal,
        plainLine, playDesktopDrawerClose, playDrawerTransition, playMobileSheetOpen, playMobileSheetSwap,
        playOverlaySheetClose, popDrawerReturnStack, preStageDesktopDrawer, prefersReducedMotion, prefs,
        promoteSheetWillChange, promotedPendingKeys, quoteWhoLabel, readDraftMapFromStore,
        reconcileMobileViewportAfterReturn, releasePopoverClosePin, renderAttachedWorkersHtml, renderCollieBody, renderCollieThreadsMenu,
        renderCopyOpenBtnHtml, renderEngineModelBadge, renderEntryArtifacts, renderExternalQuoteHtml,
        renderGroundingHintBtnHtml, renderRouterStuckActionsHTML, renderSourceBadgeHtml, renderSuper,
        renderUserBelowStateBarHtml, renderUserLeftPawSlotHtml, replyOptsMarkup, replyOptsSig,
        resetDrawerMotion, resolvedPostSideW, resolveAttachedWorkerInfos, resolveCopyOpenTarget, resolveCurrentThinkingPhrase,
        resolveEffectiveWorkerStatus, resolveEntryMicroState, resolveQuoteEntryTopic, resolveRouterHealthInfo,
        resolveThinkingPhrasePool, resolveThread, resolveWorkerRunTuple, restoreInlineInputFocus, rollCounterSlot,
        runDesktopDrawerGlide, scheduleRouterHealthTick, scheduleSuperWorkingRotate, scheduleUnparkSuperRows,
        sendSuper, sepTime, setAppDrawerW, setReply, setSuperJumpVisible, setUnifiedDrawerWide, shouldAutoFocusInput,
        smartScrollCollie, stickyRenderedQuotes, stopRouterHealthTick, stopSuperWorkingRotate, store,
        syncActiveThreadMarks, syncAppDrawerClasses, syncDrawerBackButtons, syncNotebookVisibility,
        syncPinnedTopicsFallbackFromState, syncReplyDraftTopic, syncRootVHNow, targetNow, taskRingSVG, tdBodyEl,
        tdDrawer, tdRootFetchTried, thPopList, thinkingPhrasePrefSig, threadCleanText, threadSnippet,
        threadWhoLabel, toValidTs, toast, topicCandidatePinKeys, trackIME, triggerRouterNudge, tx,
        unifiedDrawerW, userText, viewScroller, when, workerHist, writeDraftMapToStore,
      },
      s: {
        get _drawerGlideState() { return _drawerGlideState; },
        get _lastDrawerW() { return _lastDrawerW; },
        get _lastMarkedRoot() { return _lastMarkedRoot; }, set _lastMarkedRoot(v) { _lastMarkedRoot = v; },
        get _parkedSuperRows() { return _parkedSuperRows; },
        get _superPatchTpl() { return _superPatchTpl; },
        get _threadMainPin() { return _threadMainPin; }, set _threadMainPin(v) { _threadMainPin = v; },
        get _topicInfoCache() { return _topicInfoCache; }, set _topicInfoCache(v) { _topicInfoCache = v; },
        get _topicPinAppliedSeq() { return _topicPinAppliedSeq; }, set _topicPinAppliedSeq(v) { _topicPinAppliedSeq = v; },
        get _topicPinSeq() { return _topicPinSeq; }, set _topicPinSeq(v) { _topicPinSeq = v; },
        get _topicRenderKeyCache() { return _topicRenderKeyCache; }, set _topicRenderKeyCache(v) { _topicRenderKeyCache = v; },
        get activeThreadAnchor() { return activeThreadAnchor; }, set activeThreadAnchor(v) { activeThreadAnchor = v; },
        get activeThreadRoot() { return activeThreadRoot; }, set activeThreadRoot(v) { activeThreadRoot = v; },
        get activeWorkerKey() { return activeWorkerKey; },
        get anchorWin() { return anchorWin; },
        get closeSuperSearchFn() { return closeSuperSearchFn; },
        get collieLayoutLock() { return collieLayoutLock; },
        get dirCtx() { return dirCtx; },
        get drawerReplyExcerpt() { return drawerReplyExcerpt; }, set drawerReplyExcerpt(v) { drawerReplyExcerpt = v; },
        get drawerReplyTarget() { return drawerReplyTarget; }, set drawerReplyTarget(v) { drawerReplyTarget = v; },
        get drawerReturnStack() { return drawerReturnStack; },
        get drawerWide() { return drawerWide; },
        get hydratedFromCache() { return hydratedFromCache; },
        get liveSuperSynced() { return liveSuperSynced; },
        get nbRenameState() { return nbRenameState; }, set nbRenameState(v) { nbRenameState = v; },
        get notebookData() { return notebookData; },
        get notesOpen() { return notesOpen; },
        get openInlineDecisionId() { return openInlineDecisionId; },
        get peerAvatarVersion() { return peerAvatarVersion; },
        get pendingSays() { return pendingSays; },
        get pendingTopicRenameAnchor() { return pendingTopicRenameAnchor; }, set pendingTopicRenameAnchor(v) { pendingTopicRenameAnchor = v; },
        get pickOpen() { return pickOpen; },
        get replyTo() { return replyTo; },
        get rootVHSyncPending() { return rootVHSyncPending; },
        get rootVHSyncTimer() { return rootVHSyncTimer; },
        get routerNudgeInFlight() { return routerNudgeInFlight; },
        get serverHasPinnedTopics() { return serverHasPinnedTopics; }, set serverHasPinnedTopics(v) { serverHasPinnedTopics = v; },
        get sessionUnreadMarkerId() { return sessionUnreadMarkerId; },
        get sideOverlayOpen() { return sideOverlayOpen; },
        get sup() { return sup; },
        get superBusyShown() { return superBusyShown; },
        get superSearchOpen() { return superSearchOpen; },
        get superWorkingRotateTimer() { return superWorkingRotateTimer; },
        get superWorkingTurnActive() { return superWorkingTurnActive; },
        get tdDraftRoot() { return tdDraftRoot; }, set tdDraftRoot(v) { tdDraftRoot = v; },
        get tdEntries() { return tdEntries; }, set tdEntries(v) { tdEntries = v; },
        get tdForceScroll() { return tdForceScroll; }, set tdForceScroll(v) { tdForceScroll = v; },
        get tdLastCount() { return tdLastCount; }, set tdLastCount(v) { tdLastCount = v; },
        get tdLastSig() { return tdLastSig; }, set tdLastSig(v) { tdLastSig = v; },
        get tdOpenFocus() { return tdOpenFocus; }, set tdOpenFocus(v) { tdOpenFocus = v; },
        get threadWide() { return threadWide; },
        get unreadSepDirty() { return unreadSepDirty; },
        get updateReloadPassiveReadPaused() { return updateReloadPassiveReadPaused; },
        get view() { return view; },
      },
    };
  }
  function mountAppThreadIfRegistered() {
    if (_threadApi) return _threadApi;
    if (typeof window.__collieRegisterThread === "function") {
      _threadApi = window.__collieRegisterThread(buildAppThreadHost());
    }
    return _threadApi;
  }
  function isAppThreadLoaded() {
    return !!mountAppThreadIfRegistered();
  }
  function ensureAppThreadLoaded() {
    if (mountAppThreadIfRegistered()) return Promise.resolve(_threadApi);
    if (_threadLoadPromise) return _threadLoadPromise;
    const p = loadLazyScriptBundle("app-thread.js", mountAppThreadIfRegistered).finally(() => {
      if (_threadLoadPromise === p) _threadLoadPromise = null;
    });
    _threadLoadPromise = p;
    return p;
  }
  function runLazyThreadAction(methodName, args, opts = {}) {
    if (typeof cancelParkedSuperTimer === "function") cancelParkedSuperTimer();
    const apiObj = mountAppThreadIfRegistered();
    if (apiObj && typeof apiObj[methodName] === "function") {
      return apiObj[methodName](...args);
    }
    const seq = ++_threadActionSeq;
    return ensureAppThreadLoaded().then((loaded) => yieldLazyOpenFrame().then(() => {
      if (opts.guarded && seq !== _threadActionSeq) return false;
      return loaded?.[methodName]?.(...args);
    })).catch(() => {
      if (!opts.silent && (!opts.guarded || seq === _threadActionSeq)) {
        toast(tx("common.threadLoadFailed", "话题抽屉加载失败，请重试"), "attn");
      }
      return false;
    });
  }

  var _workerApi = null;
  var _workerLoadPromise = null;
  var _workerActionSeq = 0;
  function cancelPendingLazyWorkerOpen() {
    _workerActionSeq++;
  }
  function buildAppWorkerHost() {
    return {
      fn: {
        $, DrawerShell, SKELETON, TERM_MAX_ROWS, TERM_MIN_ROWS, TERM_SCROLLBACK, agentLabelOf,
        allKnownEntries, anchorPopover, api, applyColliePos, applyDrawerReturnOnOpen, applyPatch,
        archiveForWorker, armThreadBottomPin, askHTML, beginCollieLayoutLock, bindComposer,
        bindDrawerSheetDrag, bindTermScrollUX, bindTermUX, bindThreadScrollPinAbort,
        blockedWorkerLabel, cancelBriefAutoCollapse, cancelPendingLazyThreadOpen,
        cancelThreadScrollPin, cancelThreadStreamPacer, captureColliePos, captureCollieVisualShift,
        captureDesktopDrawerMetrics, captureDrawerResizeSnapshot, captureWdSkelOpacity, cleanLabel,
        cleanLog, cleanTopicText, clearDrawerReturnStack, clearEarlierLoadTimers, clearKbFlip,
        clearMobileSheetOpen, clearPopoverAnchorStyles, clearPreStagedDesktopDrawer,
        clearSheetDismissMotion, clearSheetWillChange, clearStartupFallback,
        clearThreadEarlierCache, clearWdContentReveal, clearWdSkelVeil, clearWdSwitchFade,
        closeCollieMenus, closeDirPick, closeFilePane, closeLiveSession, closePick,
        closeThreadDrawer, collectTransferFiles, computeCollieShiftPx, computeReplyThreads,
        computeScreenDelta, computeWorkerThreadMap, copyText, curLang, curWdMode, darkMQ,
        disarmInterrupt, drawThread, drawerDefaultW, drawerDragMaxW, drawerGripWideCut,
        earlierCursor, effectiveAgentLastError, effectiveAgentRetryCount,
        ensureDockedSidebarInteractive, ensureXterm, entryKey, esClosedState, esc,
        extractCleanIntent, extractHtmlDataImages, extractWorkerTargetFromEl, find,
        findCachedPrefixOverlap, findWorkerForPane, finishDrawerGlide, firstCleanThreadLine,
        flushPendingUnreadAnchor, flushThreadStreamPacer, formatRunModelDisplay,
        formatWorkerRetryStatusLabel, getHistIndex, getThreadEarlierCache, getWorkerLookup,
        hasModelCatalog, histName, holdScrimImmediate, hubOf, hydrateRichContent, isActiveWorker,
        isAgentPendingAskVisible, isAnyRightDrawerOpen, isApiErrorAssistantMsg,
        isDesktopDrawerViewport, isDirtyHistTitle, isKbFlipActive, isLayoutGliding, isLoginVisible,
        isMatureLiveWorker, isOverlaySidebarViewport, isWideNotesViewport, isWorker,
        isWorkerAborted, keepThread, keepThreadEarlier, keepThreadPlan, loadHistory, machineName,
        mainColWidthChangesForDrawer, markPaneSeen, markProgrammaticScroll, md, mdCache,
        modelInfoResolved, modelsFor, mountOrPatchAskBox, nearBottom, normModelKind,
        normTranscriptKind, normalizeAskSilencedStatus, normalizeEffortValue, openES,
        openSafeExternalUrl, openThreadDrawer, openThreadFromAnywhere, paneOf, paneURL,
        parkOffscreenSuperRows, parseCreatedMs, parseSafeExternalUrl, peekDrawerReturn,
        pinPopoverForClose, playDesktopDrawerClose, playDrawerTransition, playMobileSheetOpen,
        playMobileSheetSwap, playOverlaySheetClose, pluginLabelOf, popDrawerReturnStack,
        preStageDesktopDrawer, prefs, promoteSheetWillChange, reconcileMobileViewportAfterReturn,
        recordStartupLog, releasePopoverClosePin, renderEngineModelBadge, renderPendingBar,
        renderPlainShellFallback, renderSide, renderStartupPlaceholder, renderWorkerTaskBriefHtml,
        resetDrawerMotion, resetEarlier, resolveEffectiveWorkerStatus, resolveReturnThreadTitle,
        resolveStartupLogAlert, resolveThread, resolveThreadLiveContext, resolveWorkerRunTuple,
        resolvedPostSideW, route, runDesktopDrawerGlide, scheduleStartupFallback,
        scheduleUnparkSuperRows, scroller, seen, sendMessageToPane, sendToTargetPane,
        setAppDrawerW, setHTML, setSideOverlayOpen, setText, setUnifiedDrawerWide,
        splitLiveTailMeta, stick, stopStreamBottomFollow, stopTlLiveTicker, store,
        submitAskFreeform, syncAppDrawerClasses, syncDrawerBackButtons, syncExpandedPrompts,
        syncNotebookVisibility, syncQuotaContext, syncRootVHNow, syncScreenOverflowX,
        syncSideActive, syncStartupStatus, syncStartupTask, syncSuperAskFromLive,
        syncTlLiveWhisper, termCursorBlink, termFrameWraps, termTheme, threadCache, threadMsgs,
        threadPlanCache, tilde, title, toast, transcriptKey, triggerArmedInterrupt,
        triggerWdContentReveal, triggerWdSwitchFade, trimDrawerReturnToKind, tx,
        typeIntoSpecificPane, unifiedDrawerW, updateTermFrameWraps, viewScroller, wdDrawer,
        wdModelEl, wdMoreState, wdThreadEl, when, workerHist, workerLabelOf, workerMsgsRawSig,
      },
      s: {
        get _drawerGlideState() { return _drawerGlideState; },
        get _lastDrawerW() { return _lastDrawerW; },
        get _lastWorkerW() { return _lastWorkerW; }, set _lastWorkerW(v) { _lastWorkerW = v; },
        get _parkedSuperRows() { return _parkedSuperRows; },
        get activeThreadRoot() { return activeThreadRoot; },
        get activeWorkerKey() { return activeWorkerKey; },
        get closeSuperSearchFn() { return closeSuperSearchFn; },
        get closeTermLinkMenu() { return closeTermLinkMenu; },
        get collieLayoutLock() { return collieLayoutLock; },
        get collieMenuOpen() { return collieMenuOpen; },
        get dirCtx() { return dirCtx; },
        get drawerReturnStack() { return drawerReturnStack; },
        get drawerWide() { return drawerWide; },
        get hist() { return hist; },
        get hubs() { return hubs; },
        get notesOpen() { return notesOpen; },
        get pendingOpen() { return pendingOpen; }, set pendingOpen(v) { pendingOpen = v; },
        get pendingOpenWorker() { return pendingOpenWorker; }, set pendingOpenWorker(v) { pendingOpenWorker = v; },
        get pickOpen() { return pickOpen; },
        get preXtermWdFrame() { return preXtermWdFrame; }, set preXtermWdFrame(v) { preXtermWdFrame = v; },
        get rootVHSyncPending() { return rootVHSyncPending; },
        get rootVHSyncTimer() { return rootVHSyncTimer; },
        get showRaw() { return showRaw; }, set showRaw(v) { showRaw = v; },
        get sideOverlayOpen() { return sideOverlayOpen; },
        get sideRenderedOnce() { return sideRenderedOnce; },
        get state() { return state; },
        get sup() { return sup; },
        get superSearchOpen() { return superSearchOpen; },
        get view() { return view; },
        get wdArchiveOnly() { return wdArchiveOnly; },
        get wdComposerOpen() { return wdComposerOpen; }, set wdComposerOpen(v) { wdComposerOpen = v; },
        get wdFromThread() { return wdFromThread; }, set wdFromThread(v) { wdFromThread = v; },
        get wdHistId() { return wdHistId; }, set wdHistId(v) { wdHistId = v; },
        get wdLastLive() { return wdLastLive; }, set wdLastLive(v) { wdLastLive = v; },
        get wdLastLivePaneId() { return wdLastLivePaneId; }, set wdLastLivePaneId(v) { wdLastLivePaneId = v; },
        get wdLastLiveTitle() { return wdLastLiveTitle; }, set wdLastLiveTitle(v) { wdLastLiveTitle = v; },
        get wdMode() { return wdMode; },
        get wdPaneId() { return wdPaneId; },
        get wdPeekMode() { return wdPeekMode; }, set wdPeekMode(v) { wdPeekMode = v; },
        get wdScrollRestoreActive() { return wdScrollRestoreActive; }, set wdScrollRestoreActive(v) { wdScrollRestoreActive = v; },
        get wdScrollRestoreGen() { return wdScrollRestoreGen; }, set wdScrollRestoreGen(v) { wdScrollRestoreGen = v; },
        get wdStream() { return wdStream; }, set wdStream(v) { wdStream = v; },
        get wdStreamRetryAttempt() { return wdStreamRetryAttempt; }, set wdStreamRetryAttempt(v) { wdStreamRetryAttempt = v; },
        get wdStreamRetryTimer() { return wdStreamRetryTimer; }, set wdStreamRetryTimer(v) { wdStreamRetryTimer = v; },
        get wdTaskNote() { return wdTaskNote; }, set wdTaskNote(v) { wdTaskNote = v; },
        get wdTaskTitle() { return wdTaskTitle; }, set wdTaskTitle(v) { wdTaskTitle = v; },
        get wdTerm() { return wdTerm; }, set wdTerm(v) { wdTerm = v; },
        get wdWasLive() { return wdWasLive; }, set wdWasLive(v) { wdWasLive = v; },
        get wdWorkerName() { return wdWorkerName; },
      },
    };
  }
  function mountAppWorkerIfRegistered() {
    if (_workerApi) return _workerApi;
    if (typeof window.__collieRegisterWorker === "function") {
      _workerApi = window.__collieRegisterWorker(buildAppWorkerHost());
    }
    return _workerApi;
  }
  function isAppWorkerLoaded() {
    return !!mountAppWorkerIfRegistered();
  }
  function ensureAppWorkerLoaded() {
    if (mountAppWorkerIfRegistered()) return Promise.resolve(_workerApi);
    if (_workerLoadPromise) return _workerLoadPromise;
    const p = loadLazyScriptBundle("app-worker.js", mountAppWorkerIfRegistered).finally(() => {
      if (_workerLoadPromise === p) _workerLoadPromise = null;
    });
    _workerLoadPromise = p;
    return p;
  }
  function runLazyWorkerAction(methodName, args, opts = {}) {
    if (typeof cancelParkedSuperTimer === "function") cancelParkedSuperTimer();
    const apiObj = mountAppWorkerIfRegistered();
    if (apiObj && typeof apiObj[methodName] === "function") {
      return apiObj[methodName](...args);
    }
    const seq = ++_workerActionSeq;
    return ensureAppWorkerLoaded().then((loaded) => yieldLazyOpenFrame().then(() => {
      if (opts.guarded && seq !== _workerActionSeq) return false;
      return loaded?.[methodName]?.(...args);
    })).catch(() => {
      if (!opts.silent && (!opts.guarded || seq === _workerActionSeq)) {
        toast(tx("common.workerLoadFailed", "任务抽屉加载失败，请重试"), "attn");
      }
      return false;
    });
  }

  var _viewerApi = null;
  var _viewerLoadPromise = null;
  var _viewerFileActionSeq = 0;
  var _viewerLightboxActionSeq = 0;
  function cancelPendingLazyFileOpen() {
    _viewerFileActionSeq++;
  }
  function cancelPendingLazyLightboxOpen() {
    _viewerLightboxActionSeq++;
  }
  function cancelPendingLazyViewerOpen() {
    _viewerFileActionSeq++;
    _viewerLightboxActionSeq++;
  }
  function buildAppViewerHost() {
    return {
      fn: {
        $, CSV_EXT, CSV_MAX_PARSE_ROWS, CSV_NUM_RE, CSV_PAGE_SIZE, FILE_COPY_MAX, FILE_DL_MAX, HL_MAX_BYTES, HL_MAX_LINES,
        HTML_EXT, HTML_SANDBOX_ATTR, IMG_EXT, IMG_TYPE, MD_EXT, TSV_EXT, VIDEO_EXT, applyThumbSrc,
        authFetch, baseFileName, bindVideoSource, buildFileOpenCandidates,
        buildSandboxedCardSrcdoc, cleanAttachName, clearFileGalleryImgFailed, clearThumbRetry,
        closeFilePane, collectNotebookImageGallery, currentDrawerHistoryDepth, currentVisualTheme,
        detectCodeLang, esc, evictThumbsLRU, fetchHtmlFileCandidates, fileContextMachine,
        fileRelContextFromOpts, fileRelQuerySuffix, fileTries, findFile, findFileCandidates,
        fmtSize, goBack, highlightCode, htmlFileURL, hubOf, hydrateRichContent, imgMime,
        isDrawerHistorySyncEnabled, isStandaloneMode, lbTabProtected, lightbox, machineName,
        markProgrammaticScroll, md, narrow, openSandboxedHtmlWindow, parseDelimitedTable,
        probeVideoFileCandidates, pushDrawerHistoryDepth, restoreSimpleScroll, routeReq, scroller,
        seen, serializeSvgForExport, showFilePane, showLogin, supportsTopLayerExit,
        syncActiveFileMarks, syncElVH, thumbDims, thumbMeta, thumbs, toast, totalDrawerReturnDepth,
        triggerBlobDownload, tx, viewScroller, wideFileHash,
      },
      s: {
        get drawerHistoryGen() { return drawerHistoryGen; }, set drawerHistoryGen(v) { drawerHistoryGen = v; },
        get drawerReturnStack() { return drawerReturnStack; },
        get fileNavStack() { return fileNavStack; }, set fileNavStack(v) { fileNavStack = v; },
        get fileSeq() { return fileSeq; }, set fileSeq(v) { fileSeq = v; },
        get fileUrl() { return fileUrl; }, set fileUrl(v) { fileUrl = v; },
        get fvCur() { return fvCur; }, set fvCur(v) { fvCur = v; },
        get fvLastMachine() { return fvLastMachine; }, set fvLastMachine(v) { fvLastMachine = v; },
        get fvLastReqPath() { return fvLastReqPath; }, set fvLastReqPath(v) { fvLastReqPath = v; },
        get lbTempUrl() { return lbTempUrl; }, set lbTempUrl(v) { lbTempUrl = v; },
        get navCur() { return navCur; },
        get rvCur() { return rvCur; }, set rvCur(v) { rvCur = v; },
        get state() { return state; },
        get view() { return view; },
        get wideFileUrl() { return wideFileUrl; }, set wideFileUrl(v) { wideFileUrl = v; },
        get wideSeq() { return wideSeq; }, set wideSeq(v) { wideSeq = v; },
      },
    };
  }
  function mountAppViewerIfRegistered() {
    if (_viewerApi) return _viewerApi;
    if (typeof window.__collieRegisterViewer === "function") {
      _viewerApi = window.__collieRegisterViewer(buildAppViewerHost());
    }
    return _viewerApi;
  }
  function isAppViewerLoaded() {
    return !!mountAppViewerIfRegistered();
  }
  function ensureAppViewerLoaded() {
    if (mountAppViewerIfRegistered()) return Promise.resolve(_viewerApi);
    if (_viewerLoadPromise) return _viewerLoadPromise;
    const p = loadLazyScriptBundle("app-viewer.js", mountAppViewerIfRegistered).finally(() => {
      if (_viewerLoadPromise === p) _viewerLoadPromise = null;
    });
    _viewerLoadPromise = p;
    return p;
  }
  function runLazyViewerAction(methodName, args, opts = {}) {
    if (typeof cancelParkedSuperTimer === "function") cancelParkedSuperTimer();
    const apiObj = mountAppViewerIfRegistered();
    if (apiObj && typeof apiObj[methodName] === "function") {
      return apiObj[methodName](...args);
    }
    const isLb = opts.channel === "lightbox";
    const seq = isLb ? ++_viewerLightboxActionSeq : ++_viewerFileActionSeq;
    const isCurrent = () => (isLb ? seq === _viewerLightboxActionSeq : seq === _viewerFileActionSeq);
    return ensureAppViewerLoaded().then((loaded) => yieldLazyOpenFrame().then(() => {
      if (opts.guarded && !isCurrent()) return false;
      return loaded?.[methodName]?.(...args);
    })).catch(() => {
      if (!opts.silent && (!opts.guarded || isCurrent())) {
        toast(tx("common.viewerLoadFailed", "预览组件加载失败，请重试"), "attn");
      }
      return false;
    });
  }

  function resolveShareCardContext(entryId) {
    const id = String(entryId || "").trim();
    if (!id) return null;
    const all = allKnownEntries();
    const target = all.find((x) => x?.id === id) || findChatEntryById(id);
    if (!target) return null;
    const visible = all.filter((e) => e && (e.role === "user" || e.role === "collie") && !isHiddenSuperEntry(e));
    const thInfo = computeReplyThreads(all);
    const rootId = thInfo?.allMsgToRoot?.get(entryKey(target)) || "";
    const thread = rootId ? (thInfo.allThreads.get(rootId) || null) : null;
    const topic = String(thread?.title || target.topic || "").trim()
      || (target.text ? threadTitleFromText(threadEntryPlainText(target), "") : "");
    return {
      target,
      entries: visible,
      thread,
      topic,
      assistantName: identityDisplayName(),
      userLabel: tx("share.userSelf", "我"),
    };
  }

  async function offerLocalApp() {
    const local = ["127.0.0.1", "localhost", "[::1]"].includes(location.hostname);
    if (local || !matchMedia("(pointer: fine)").matches || store.get("local-app-off", false)) return;
    let r;
    try { r = await api("/api/local-app"); } catch { return; }
    if (!r.url) return;
    $("#local-app").hidden = false;
    $("#local-app-open").title = r.url;
    $("#local-app-open").onclick = async (e) => {
      e.preventDefault();
      try {
        // A one-time code signs the new address in, like scanning a QR code.
        const p = await api("/api/pair/new", { body: { kind: "browser" } });
        location.href = `${r.url}/?pair=${encodeURIComponent(p.code)}${location.hash}`;
      } catch (err) { toast(err.message, "attn"); }
    };
    $("#local-app-x").onclick = () => { store.set("local-app-off", true); $("#local-app").hidden = true; };
  }
  function refreshAllForLang() {
    rebuildTimeFormatters();
    // Invalidate cached DOM signatures for immediate repaint.
    superBodyKey = "";
    pendingBarSig = "";
    pendingListSig = "";
    tdLastSig = "";
    _lastJumpUiKey = "";
    _thPopInputSig = "";
    _lastNotebookRenderKey = "";
    const clearCache = (sel) => {
      const el = $(sel);
      if (!el) return;
      el._html = "";
      el._sig = "";
      el._dataSigAll = "";
      el._turnDataSigs = null;
      el._prefsSig = "";
      el._memSig = "";
      el._timersSig = "";
      el._inboxSig = "";
      el._intSig = "";
      el._pluginsSig = "";
      el._settingsSig = "";
      el._settingsPlgSig = "";
      el._devSig = "";
    };
    for (const sel of ["#super-thread", "#crew", "#live-list", "#recent-list", "#shells", "#pending-bar", "#pending-list", "#collie-pending-bar", "#peer-req-bar", "#router-status", "#router-model", "#prefs-body", "#auto-body", "#devices-body", "#thread", "#wd-thread", "#x-thread", "#td-list", "#np-tasks-list", "#np-files-list", "#np-timers-list", "#np-plans-list", "#np-plans-groups", "#np-pins-list", "#collie-threads-list"]) {
      clearCache(sel);
    }
    $$("select").forEach((s) => { s._html = ""; });
    try { renderSide(); } catch {}
    try { renderUpdateEntry(); } catch {}
    try { renderRouterPendingBars(); } catch {}
    try { renderSuper({ force: true }); } catch {}
    try { renderTarget(true); } catch {}
    try { renderExt(); } catch {}
    try { syncThreadComposerHint(); } catch {}
    try { renderNotebook(); } catch {}
    try { syncDrawerBackButtons(); } catch {}
    if (activeWorkerKey) try { syncWorkerDrawerMeta({ skipThreadRedraw: true }); } catch {}
    try {
      if (window.__collieQuota?.onLangChange) window.__collieQuota.onLangChange();
      else renderQuotaTriggersLite();
    } catch {}
    try { window.__collieShareCard?.onLangChange?.(); } catch {}
    try { $$("select").forEach((s) => syncPick(s)); } catch {}
    if (view === "prefs") {
      try { renderPrefs(); } catch {}
    } else if (view === "auto") {
      try {
        const body = $("#auto-body");
        if (body) body._tabRendered = false;
        if (!renderAutoTabFromCache(body, autoTab)) loadAuto();
      } catch {}
    } else if (view === "devices") {
      try { loadDevices(); } catch {}
    } else if (view === "pane" && current) {
      try { $("#d-model")._key = ""; renderHead(); $("#thread")?._redraw?.(); } catch {}
    } else if (view === "ext" && extCur) {
      try { renderExtHead(false); } catch {}
    }
    if (intModal?.open && intModalKind) {
      try {
        if (intModalKind === "peers") renderPeerModal();
        else if (intModalKind === "plugin") renderPluginModal();
        else if (intModalKind === "plugin-install") renderPluginInstallModal();
        else if (intModalDraft) {
          const item = (intPayload?.integrations || []).find((x) => x.kind === intModalKind) || { kind: intModalKind };
          renderIntModal(item);
        }
      } catch {}
    }
    if (activeThreadRoot) {
      try { syncThreadDrawer(); } catch {}
    }
    if (activeWorkerKey) {
      try {
        if (wdModelEl) wdModelEl._key = "";
        syncWorkerDrawerMeta({ skipThreadRedraw: true });
        if (wdThreadEl?._redraw) wdThreadEl._redraw();
      } catch {}
    }
    if (sheet?.open) {
      try { suggestName(); } catch {}
    }
    if (timerModal?.open) {
      try { const tf = timerForm || $("#timer-form"); if (tf) syncTimerForm(tf); } catch {}
    }
    try { window.__collieRefreshSearchLang?.(); } catch {}
    try { syncSuperCiteSuggestLang(); } catch {}
  }
  if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
    const _scrollRevealTimers = new WeakMap();
    const _scrollArmRAF = new WeakMap();
    let _userScrollIntentAt = 0;
    let _scrollPointerDown = false;
    const _markScrollIntent = () => {
      _userScrollIntentAt = typeof performance !== "undefined" ? performance.now() : Date.now();
    };
    const _armScrolling = (el) => {
      if (!el || el.nodeType !== 1 || !el.classList) return;
      const pendRaf = _scrollArmRAF.get(el);
      if (pendRaf) {
        if (typeof cancelAnimationFrame === "function") cancelAnimationFrame(pendRaf);
        _scrollArmRAF.delete(el);
      }
      if (el.scrollHeight <= el.clientHeight + 1 && el.scrollWidth <= el.clientWidth + 1) return;
      if (!el.classList.contains("is-scrolling")) el.classList.add("is-scrolling");
      const prev = _scrollRevealTimers.get(el);
      if (prev) clearTimeout(prev);
      _scrollRevealTimers.set(el, setTimeout(() => {
        _scrollRevealTimers.delete(el);
        el.classList.remove("is-scrolling");
      }, 240));
    };
    const _resolveCollieViewer = (target) => {
      const node = target && target.nodeType === 1 ? target : target?.parentElement;
      if (!node) return null;
      const matched = typeof node.closest === "function" ? node.closest("#v-collie .viewer.chatbg") : null;
      if (matched) return matched;
      for (let cur = node, depth = 0; cur && depth < 16; cur = cur.parentElement, depth++) {
        if (cur.classList?.contains("viewer") && cur.classList?.contains("chatbg")) {
          const parent = cur.parentElement;
          if (!parent || !parent.id || parent.id === "v-collie") return cur;
          return null;
        }
      }
      return null;
    };
    const _scrollKeys = new Set(["PageUp", "PageDown", "Home", "End", "ArrowUp", "ArrowDown", " "]);
    document.addEventListener("wheel", (ev) => {
      _markScrollIntent();
      const collieViewer = _resolveCollieViewer(ev && ev.target);
      if (collieViewer) _armScrolling(collieViewer);
    }, { capture: true, passive: true });
    document.addEventListener("touchstart", _markScrollIntent, { capture: true, passive: true });
    document.addEventListener("touchmove", _markScrollIntent, { capture: true, passive: true });
    document.addEventListener("pointerdown", () => { _scrollPointerDown = true; _markScrollIntent(); }, { capture: true, passive: true });
    document.addEventListener("pointerup", () => { _scrollPointerDown = false; }, { capture: true, passive: true });
    document.addEventListener("pointercancel", () => { _scrollPointerDown = false; }, { capture: true, passive: true });
    document.addEventListener("keydown", (ev) => {
      if (!ev || !_scrollKeys.has(ev.key)) return;
      const t = ev.target;
      const tag = String(t?.tagName || "").toUpperCase();
      if (tag === "INPUT" || tag === "TEXTAREA" || t?.isContentEditable) return;
      _markScrollIntent();
    }, { capture: true, passive: true });
    document.addEventListener("scroll", (ev) => {
      const now = typeof performance !== "undefined" ? performance.now() : Date.now();
      if (typeof isLayoutGliding === "function" && isLayoutGliding()) return;
      const el = ev && ev.target;
      if (!el || el.nodeType !== 1 || !el.classList) return;
      const isProg = now < programmaticScrollUntil;
      if (isProg) return;
      const active = el.classList.contains("is-scrolling");
      if (!active && !_scrollPointerDown && (now - _userScrollIntentAt) > 1400) return;
      if (el.scrollHeight <= el.clientHeight + 1 && el.scrollWidth <= el.clientWidth + 1) return;
      if (!active && _resolveCollieViewer(el) === el && typeof requestAnimationFrame === "function") {
        if (!_scrollArmRAF.has(el)) {
          _scrollArmRAF.set(el, requestAnimationFrame(() => {
            _scrollArmRAF.delete(el);
            if (typeof isLayoutGliding === "function" && isLayoutGliding()) return;
            const tNow = typeof performance !== "undefined" ? performance.now() : Date.now();
            if (tNow < programmaticScrollUntil) return;
            _armScrolling(el);
          }));
        }
        return;
      }
      _armScrolling(el);
    }, { capture: true, passive: true });
  }
  function initSelectionQuoteReply() {
    if (typeof document === "undefined" || typeof window === "undefined" || typeof document.addEventListener !== "function") return;
    const pop = $("#sel-quote-pop");
    const popBtn = $("#sel-quote-btn");
    const popShareBtn = $("#sel-share-btn");
    const mainBar = $("#sel-quote-bar");
    const mainBarText = $("#sel-quote-bar-text");
    const mainBarBtn = $("#sel-quote-bar-btn");
    const mainBarShareBtn = $("#sel-quote-bar-share");
    const tdBar = $("#td-sel-quote-bar");
    const tdBarText = $("#td-sel-quote-bar-text");
    const tdBarBtn = $("#td-sel-quote-bar-btn");
    const tdBarShareBtn = $("#td-sel-quote-bar-share");
    if (!pop && !mainBar && !tdBar) return;

    const popBtns = [popBtn, popShareBtn].filter(Boolean);
    const mainBarBtns = [mainBarBtn, mainBarShareBtn].filter(Boolean);
    const tdBarBtns = [tdBarBtn, tdBarShareBtn].filter(Boolean);
    const noFG = typeof HTMLElement === "undefined" || !("focusGroup" in HTMLElement.prototype);
    const isShareEl = (el) => !!(el && (el === popShareBtn || el === mainBarShareBtn || el === tdBarShareBtn));

    const SEL_EXCLUDE_SEL = [
      "input", "textarea", "select", "button", "[contenteditable]",
      ".xterm", "#screen", "#log",
      ".composer", ".td-foot", ".super-search", "dialog",
      ".sel-quote-pop", ".sel-quote-bar",
      ".msg-acts", ".re", ".re-draft", ".src-badge", ".pin-ind",
      ".msg-workers", ".msg-artifacts", ".grounding-meta", ".grounding-btn", ".td-grounding-btn",
      ".decision-wrap", ".reply-opts", ".reply-receipt", ".reply-receipt-wrap", ".reply-inline",
      ".inplace-receipts", ".mine-state-bar", ".mine-reply-row", ".silent-ack-slot",
      ".td-node-top", ".td-node-acts", ".td-branch-ref", ".td-branch-break", ".td-rail", ".td-older", ".td-page-status",
      ".md-code-bar", ".md-code-fold-btn", ".md-float-acts", ".md-table-acts", ".rv-head", ".rv-foot", ".uf-toggle", ".ri-quote",
      ".att", ".thumbs", ".mine-media", ".mine-videos",
    ].join(", ");

    let activeTarget = null;
    let pendingTarget = null;
    let pendingTargetUntil = 0;
    let lastOutsidePressAt = 0;
    let lastAppliedAt = 0;
    let lastAppliedKey = "";
    let touchCollapseTimer = 0;
    let dismissedKey = "";
    let isPointerDown = false;
    let touchTimer = 0;
    let evalRAF = 0;
    const nowTs = () => (typeof performance !== "undefined" && typeof performance.now === "function" ? performance.now() : Date.now());
    const clearTouchCollapseTimer = () => {
      if (touchCollapseTimer) { clearTimeout(touchCollapseTimer); touchCollapseTimer = 0; }
    };
    const clearPendingTarget = () => {
      pendingTarget = null;
      pendingTargetUntil = 0;
    };
    const getLockedTarget = () => activeTarget || (pendingTarget && nowTs() <= pendingTargetUntil ? pendingTarget : resolveSelectionTarget());
    const captureSnap = (t) => {
      if (!t || t.shareSnapshot) return t?.shareSnapshot || null;
      let frag = null;
      try { frag = t.range?.cloneContents?.() || null; } catch {}
      return (t.shareSnapshot = { frag, rawText: String(t.rawText || t.excerpt || ""), anc: t.range?.commonAncestorContainer || null, start: t.range?.startContainer || null });
    };
    const lockPendingTarget = (ttlMs = 800, withSnap = false) => {
      const t = getLockedTarget();
      if (t) {
        if (withSnap) captureSnap(t);
        pendingTarget = t;
        pendingTargetUntil = nowTs() + ttlMs;
      }
      return t;
    };

    const isTouchMode = () => {
      if (typeof window.matchMedia !== "function") return false;
      if (window.matchMedia("(pointer: coarse)").matches) return true;
      return window.matchMedia("(hover: none)").matches && (!window.matchMedia("(pointer: none)").matches || (typeof navigator !== "undefined" && (navigator.maxTouchPoints || 0) > 0));
    };
    const setOpenState = (container, btns, open, roving = false) => {
      if (!container) return;
      const want = !!open;
      const wantAria = want ? "false" : "true";
      const curOpen = !!container.classList?.contains?.("is-open");
      const curAria = container.getAttribute?.("aria-hidden");
      const hasInert = "inert" in container;
      const inertMatch = !hasInert || !!container.inert === !want;
      let btnsOk = true;
      for (let i = 0; i < btns.length; i++) {
        const wantTab = !want ? "-1" : (roving && noFG ? (i ? "-1" : "0") : "0");
        if (btns[i]?.getAttribute?.("tabindex") !== wantTab) { btnsOk = false; break; }
      }
      if (curOpen === want && curAria === wantAria && inertMatch && btnsOk) return;
      if (curOpen !== want) container.classList?.toggle?.("is-open", want);
      if (curAria !== wantAria) container.setAttribute?.("aria-hidden", wantAria);
      if (hasInert && !!container.inert !== !want) container.inert = !want;
      btns.forEach((b, i) => {
        const wantTab = !want ? "-1" : (roving && noFG ? (i ? "-1" : "0") : "0");
        if (b?.getAttribute?.("tabindex") !== wantTab) b.setAttribute?.("tabindex", wantTab);
      });
    };
    const isAnyOpen = () => !!(pop?.classList?.contains("is-open") || mainBar?.classList?.contains("is-open") || tdBar?.classList?.contains("is-open"));
    const hideDesktopPop = () => setOpenState(pop, popBtns, false, true);
    const hideTouchBars = () => { setOpenState(mainBar, mainBarBtns, false); setOpenState(tdBar, tdBarBtns, false); };
    const hideAll = () => { clearTouchCollapseTimer(); activeTarget = null; hideDesktopPop(); hideTouchBars(); };
    hideAll();

    if (pop && popBtns.length > 1 && noFG) {
      const setPopTab = (k) => popBtns.forEach((b, i) => b.setAttribute?.("tabindex", i === k ? "0" : "-1"));
      pop.addEventListener?.("focusin", (e) => {
        const i = pop.classList?.contains("is-open") ? popBtns.indexOf(e?.target) : -1;
        if (i >= 0) setPopTab(i);
      });
      pop.addEventListener?.("keydown", (e) => {
        const i = pop.classList?.contains("is-open") ? popBtns.indexOf(document.activeElement) : -1;
        if (i < 0) return;
        const d = e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
        const n = d ? (i + (typeof getComputedStyle === "function" && getComputedStyle(pop)?.direction === "rtl" ? -d : d) + popBtns.length) % popBtns.length : (e.key === "Home" ? 0 : e.key === "End" ? popBtns.length - 1 : -1);
        if (n < 0) return;
        e.preventDefault?.();
        setPopTab(n);
        popBtns[n]?.focus?.({ preventScroll: true });
      });
    }

    const nodeToElement = (node) => {
      if (!node) return null;
      return node.nodeType === 1 ? node : (node.parentElement || null);
    };
    const effectiveRangeBoundaryNode = (range, isEnd) => {
      let node = isEnd ? range.endContainer : range.startContainer;
      const offset = isEnd ? range.endOffset : range.startOffset;
      if (!node) return null;
      if (!isEnd) {
        if (node.nodeType === 1 && offset < (node.childNodes?.length || 0)) {
          return node.childNodes[offset];
        }
        return node;
      }
      if (offset === 0) {
        let cur = node;
        while (cur && cur !== range.commonAncestorContainer) {
          if (cur.previousSibling) {
            cur = cur.previousSibling;
            while (cur.lastChild) cur = cur.lastChild;
            return cur;
          }
          cur = cur.parentNode;
        }
        return node;
      }
      if (node.nodeType === 1 && offset > 0 && offset <= (node.childNodes?.length || 0)) {
        let cur = node.childNodes[offset - 1];
        while (cur && cur.lastChild) cur = cur.lastChild;
        return cur || node;
      }
      return node;
    };
    const getSelectionRect = (range) => {
      const r = range.getBoundingClientRect?.();
      if (r && (r.width > 0 || r.height > 0)) return r;
      const rects = range.getClientRects?.();
      if (rects && rects.length) {
        for (let i = 0; i < rects.length; i++) {
          if (rects[i].width > 0 || rects[i].height > 0) return rects[i];
        }
      }
      return null;
    };
    const lookupEntryById = (entryId) => {
      if (!entryId) return null;
      if (typeof findChatEntryById === "function") {
        const hit = findChatEntryById(entryId);
        if (hit && hit.id) return hit;
      }
      if (typeof allKnownEntries === "function") {
        const all = allKnownEntries();
        for (let i = all.length - 1; i >= 0; i--) {
          if (all[i]?.id === entryId) return all[i];
        }
      }
      return null;
    };
    const resolveSelectionTarget = () => {
      if (typeof window.getSelection !== "function") return null;
      if (typeof isLoginVisible === "function" && isLoginVisible()) return null;
      if (superSearchOpen || document.querySelector?.("dialog[open]")) return null;
      const ae = document.activeElement;
      if (ae && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA")) {
        if (typeof ae.selectionStart === "number" && typeof ae.selectionEnd === "number" && ae.selectionStart !== ae.selectionEnd) {
          return null;
        }
      } else if (ae && ae.isContentEditable) {
        const curSel = window.getSelection();
        if (curSel?.anchorNode && ae.contains?.(curSel.anchorNode)) return null;
      }
      const sel = window.getSelection();
      if (!sel || sel.isCollapsed || !sel.rangeCount) return null;
      const rawText = String(sel.toString() ?? "");
      const excerpt = cleanSelectionQuoteText(rawText);
      if (Array.from(excerpt).length < 2) return null;
      let range = null;
      try { range = sel.getRangeAt(0); } catch { return null; }
      if (!range) return null;
      const startEl = nodeToElement(effectiveRangeBoundaryNode(range, false));
      const endEl = nodeToElement(effectiveRangeBoundaryNode(range, true));
      if (!startEl || !endEl) return null;
      if (startEl.closest?.(SEL_EXCLUDE_SEL) || endEl.closest?.(SEL_EXCLUDE_SEL)) return null;
      if (range.startOffset > 0 && nodeToElement(range.startContainer)?.closest?.(SEL_EXCLUDE_SEL)) return null;
      if (range.endOffset > 0 && nodeToElement(range.endContainer)?.closest?.(SEL_EXCLUDE_SEL)) return null;

      let stableRange = range;
      try { if (typeof range.cloneRange === "function") stableRange = range.cloneRange(); } catch {}
      const buildTarget = (scope, entryId, scrollEl) => {
        const entry = lookupEntryById(entryId);
        if (!entry || !entry.id || (entry.role !== "user" && entry.role !== "collie")) return null;
        return {
          scope,
          entryId: entry.id,
          entry,
          excerpt,
          rawText,
          shareSnapshot: null,
          topic: typeof resolveQuoteEntryTopic === "function" ? resolveQuoteEntryTopic(entry) : "",
          range: stableRange,
          scrollEl,
          key: `${scope}|${entry.id}|${excerpt}`,
        };
      };

      // 1) Main chat messages inside #super-thread
      const sMsg = startEl.closest?.("#super-thread .msg[data-id]");
      const eMsg = endEl.closest?.("#super-thread .msg[data-id]");
      if (sMsg || eMsg) {
        if (!sMsg || !eMsg || sMsg !== eMsg || sMsg.classList?.contains("is-media-only")) return null;
        if (view !== "collie" || $("#v-collie")?.hidden) return null;
        if (typeof isDesktopDrawerViewport === "function" && !isDesktopDrawerViewport()
          && !!(activeThreadRoot || activeWorkerKey || $("#app")?.classList?.contains("has-file"))) return null;
        return buildTarget("main", String(sMsg.dataset?.id || "").trim(), sMsg.closest?.(".viewer.chatbg") || $("#v-collie .viewer.chatbg"));
      }

      // 2) Thread drawer messages inside #td-list
      const sTd = startEl.closest?.("#td-list .td-node[data-entry-id] .td-text");
      const eTd = endEl.closest?.("#td-list .td-node[data-entry-id] .td-text");
      if (sTd || eTd) {
        if (!sTd || !eTd || sTd !== eTd || !activeThreadRoot || !tdDrawer || tdDrawer.hidden) return null;
        return buildTarget("drawer", String(sTd.closest?.(".td-node[data-entry-id]")?.dataset?.entryId || "").trim(), $("#td-body"));
      }

      return null;
    };

    const showForTarget = (target) => {
      if (!target) {
        hideAll();
        return;
      }
      if (dismissedKey && dismissedKey === target.key) {
        hideAll();
        return;
      }
      clearTouchCollapseTimer();
      clearPendingTarget();
      lastOutsidePressAt = 0;
      lastAppliedAt = 0;
      lastAppliedKey = "";
      activeTarget = target;
      if (isTouchMode()) {
        hideDesktopPop();
        if (target.scope === "drawer" && tdBar) {
          setOpenState(mainBar, mainBarBtns, false);
          if (tdBarText) tdBarText.textContent = formatExcerptQuotes(target.excerpt);
          setOpenState(tdBar, tdBarBtns, true);
        } else if (mainBar) {
          setOpenState(tdBar, tdBarBtns, false);
          if (mainBarText) mainBarText.textContent = formatExcerptQuotes(target.excerpt);
          setOpenState(mainBar, mainBarBtns, true);
        }
        return;
      }
      hideTouchBars();
      if (!pop) return;
      const rect = getSelectionRect(target.range);
      if (!rect) {
        hideAll();
        return;
      }
      const scRect = target.scrollEl?.getBoundingClientRect?.() || null;
      if (scRect && (rect.bottom < scRect.top + 2 || rect.top > scRect.bottom - 2)) {
        hideAll();
        return;
      }
      const vw = window.innerWidth || document.documentElement?.clientWidth || 1280;
      const vh = window.innerHeight || document.documentElement?.clientHeight || 800;
      const popW = pop.offsetWidth || 176;
      const popH = pop.offsetHeight || 36;
      const pad = 12;
      const gap = 8;
      const minTop = Math.max(pad, scRect ? Math.round(scRect.top) + 6 : pad);
      const maxTop = Math.max(pad, vh - popH - pad);
      let top = rect.top - popH - gap;
      let placement = "top";
      if (top < minTop) {
        top = rect.bottom + gap;
        placement = "bottom";
      }
      top = Math.max(pad, Math.min(top, maxTop));
      let left = rect.left + rect.width / 2 - popW / 2;
      left = Math.max(pad, Math.min(left, vw - popW - pad));
      pop.style.left = `${Math.round(left)}px`;
      pop.style.top = `${Math.round(top)}px`;
      if (pop.dataset) pop.dataset.placement = placement;
      setOpenState(pop, popBtns, true, true);
    };

    const evaluateNow = () => {
      const target = resolveSelectionTarget();
      if (!target) {
        if (dismissedKey) {
          const sel = window.getSelection?.();
          if (!sel || sel.isCollapsed) dismissedKey = "";
        }
        hideAll();
        return;
      }
      if (dismissedKey && dismissedKey !== target.key) dismissedKey = "";
      showForTarget(target);
    };
    const scheduleEval = () => {
      if (evalRAF && typeof cancelAnimationFrame === "function") cancelAnimationFrame(evalRAF);
      if (typeof requestAnimationFrame === "function") {
        evalRAF = requestAnimationFrame(() => {
          evalRAF = 0;
          evaluateNow();
        });
      } else {
        evaluateNow();
      }
    };

    const applySelectionAction = (target, opts = {}) => {
      const now = nowTs();
      const isShare = opts.action === "share";
      const t = target || getLockedTarget();
      const applyKey = t ? `${isShare ? "s" : "q"}|${t.key || ""}` : "";
      if (opts.dedupe && lastAppliedAt && now - lastAppliedAt < 450 && (!applyKey || !lastAppliedKey || applyKey === lastAppliedKey)) {
        return false;
      }
      const snap = isShare && t ? captureSnap(t) : null;
      clearTimeout(touchTimer);
      touchTimer = 0;
      clearTouchCollapseTimer();
      dismissedKey = "";
      clearPendingTarget();
      hideAll();
      try { window.getSelection?.()?.removeAllRanges?.(); } catch {}
      if (!t || !t.entry) return false;
      if (isShare) {
        if (!snap || (!snap.frag && !snap.rawText.trim())) return false;
        lastAppliedAt = now;
        lastAppliedKey = applyKey;
        openShareCardForEntry(t.entry.id, { selectionSnapshot: snap });
        return true;
      }
      lastAppliedAt = now;
      lastAppliedKey = applyKey;
      if (t.scope === "drawer" && activeThreadRoot && tdDrawer && !tdDrawer.hidden) {
        drawerReplyTarget = t.entry.id;
        drawerReplyExcerpt = t.excerpt;
        const info = computeReplyThreads(allKnownEntries());
        const th = resolveThread(info, activeThreadRoot, activeThreadAnchor);
        if (th) updateThreadTargetBanner(th, info.byId);
        $("#td-input")?.focus?.({ preventScroll: true });
        return true;
      }
      if (typeof canOpenInlineQuoteComment === "function" && canOpenInlineQuoteComment(t.entry)) {
        return openInlineQuoteComment(t.entry, t.excerpt, { topic: t.topic });
      }
      if (narrow() && openInlineDecisionId) {
        openInlineDecisionId = null;
        lastInlineFocusMeta = null;
        clearCollieInlineFocusHold();
        syncCollieInlineFocus({ forceClear: true });
      }
      if (replyTo?.mode === "supplement" && replyTo.entry !== t.entry.id) {
        const inp = $("#super-input");
        if (inp) {
          setInlineDraft(replyTo.entry, inp.value);
          inp.value = "";
          grow(inp);
        }
      }
      setReply(t.entry, { mode: "quote", excerptText: t.excerpt, topic: t.topic, focus: true });
      return true;
    };

    const bindActionBtn = (btn, opts = {}) => {
      if (!btn) return;
      const isShare = opts.action === "share";
      const ignoreBtnChild = (ev) => !!(opts.barOnly && ev?.target && (ev.target.tagName === "BUTTON" || ev.target.closest?.("button")));
      let lockedTarget = null;
      let touchStartPt = null;
      const capturePress = (ev) => {
        if (ignoreBtnChild(ev)) return;
        ev.preventDefault?.();
        ev.stopPropagation?.();
        clearTouchCollapseTimer();
        const t = lockPendingTarget(800, isShare);
        if (t) lockedTarget = t;
      };
      btn.addEventListener("touchstart", (ev) => {
        if (ignoreBtnChild(ev)) return;
        const pt = ev.touches?.[0] || ev.changedTouches?.[0] || null;
        touchStartPt = pt ? { x: pt.clientX, y: pt.clientY } : null;
        capturePress(ev);
      }, { passive: false });
      btn.addEventListener("touchend", (ev) => {
        if (ignoreBtnChild(ev)) return;
        ev.preventDefault?.();
        ev.stopPropagation?.();
        const endPt = ev.changedTouches?.[0] || ev.touches?.[0] || null;
        const startPt = touchStartPt;
        touchStartPt = null;
        if (startPt && endPt && Math.hypot(endPt.clientX - startPt.clientX, endPt.clientY - startPt.clientY) > 28) {
          lockedTarget = null;
          return;
        }
        const t = lockedTarget || getLockedTarget();
        lockedTarget = null;
        if (t) applySelectionAction(t, { action: opts.action, dedupe: true });
      }, { passive: false });
      btn.addEventListener("touchcancel", () => { touchStartPt = null; lockedTarget = null; }, { passive: true });
      btn.addEventListener("pointerdown", capturePress);
      btn.addEventListener("mousedown", capturePress);
      btn.addEventListener("click", (ev) => {
        if (ignoreBtnChild(ev)) return;
        ev.preventDefault?.();
        ev.stopPropagation?.();
        const t = lockedTarget || getLockedTarget();
        lockedTarget = null;
        applySelectionAction(t, { action: opts.action, dedupe: true });
      });
    };
    [...popBtns, ...mainBarBtns, ...tdBarBtns].forEach((b) => bindActionBtn(b, { action: isShareEl(b) ? "share" : "quote" }));
    bindActionBtn(mainBar, { barOnly: true });
    bindActionBtn(tdBar, { barOnly: true });

    const onDocPressStart = (ev) => {
      if (ev.target?.closest?.(".sel-quote-pop, .sel-quote-bar")) {
        clearTouchCollapseTimer();
        lockPendingTarget(800, isShareEl(ev.target) || isShareEl(ev.target?.closest?.("button")));
        return;
      }
      lastOutsidePressAt = nowTs();
      clearPendingTarget();
      if (ev.type === "pointerdown") {
        isPointerDown = true;
        dismissedKey = "";
        if (!isTouchMode()) hideDesktopPop();
      }
    };
    document.addEventListener("touchstart", onDocPressStart, { capture: true, passive: true });
    document.addEventListener("pointerdown", onDocPressStart, { capture: true });
    document.addEventListener("pointerup", (ev) => {
      if (ev.target?.closest?.(".sel-quote-pop, .sel-quote-bar")) return;
      isPointerDown = false;
      if (!isTouchMode()) scheduleEval();
    }, { capture: true });
    document.addEventListener("pointercancel", () => {
      isPointerDown = false;
    }, { capture: true });
    document.addEventListener("mouseup", (ev) => {
      if (ev.target?.closest?.(".sel-quote-pop, .sel-quote-bar")) return;
      isPointerDown = false;
      if (!isTouchMode()) scheduleEval();
    }, { capture: true });
    document.addEventListener("keyup", (ev) => {
      if (!ev || ev.key === "Escape") return;
      const aeTag = document.activeElement?.tagName;
      if ((aeTag === "INPUT" || aeTag === "TEXTAREA") && !isAnyOpen() && !activeTarget && !pendingTarget) return;
      if (isTouchMode()) return;
      if (ev.key === "Shift" || ev.key.startsWith("Arrow") || ev.key === "Home" || ev.key === "End" || ((ev.metaKey || ev.ctrlKey) && String(ev.key).toLowerCase() === "a")) {
        scheduleEval();
      }
    });
    document.addEventListener("keydown", (ev) => {
      if (!ev || ev.key !== "Escape" || ev.isComposing || ev.keyCode === 229) return;
      if (!isAnyOpen()) return;
      dismissedKey = activeTarget?.key || pendingTarget?.key || "";
      clearPendingTarget();
      hideAll();
      ev.preventDefault();
    });
    document.addEventListener("selectionchange", () => {
      if (!isAnyOpen() && !activeTarget && !pendingTarget) {
        const aeTag = document.activeElement?.tagName;
        if (aeTag === "INPUT" || aeTag === "TEXTAREA") {
          if (touchTimer) { clearTimeout(touchTimer); touchTimer = 0; }
          if (evalRAF && typeof cancelAnimationFrame === "function") { cancelAnimationFrame(evalRAF); evalRAF = 0; }
          if (dismissedKey) dismissedKey = "";
          return;
        }
        const sel = window.getSelection?.();
        if (!sel || sel.isCollapsed) {
          if (touchTimer) { clearTimeout(touchTimer); touchTimer = 0; }
          if (evalRAF && typeof cancelAnimationFrame === "function") { cancelAnimationFrame(evalRAF); evalRAF = 0; }
          if (dismissedKey) dismissedKey = "";
          return;
        }
      }
      if (isTouchMode()) {
        clearTimeout(touchTimer);
        touchTimer = 0;
        const sel = window.getSelection?.();
        if (!sel || sel.isCollapsed) {
          dismissedKey = "";
          const now = nowTs();
          if (pendingTarget && now <= pendingTargetUntil) {
            activeTarget = null;
            return;
          }
          if (activeTarget && isAnyOpen() && (!lastOutsidePressAt || now - lastOutsidePressAt > 400)) {
            pendingTarget = activeTarget;
            pendingTargetUntil = now + 350;
            activeTarget = null;
            clearTouchCollapseTimer();
            touchCollapseTimer = setTimeout(() => {
              touchCollapseTimer = 0;
              if (!activeTarget) {
                clearPendingTarget();
                hideTouchBars();
              }
            }, 220);
            return;
          }
          clearTouchCollapseTimer();
          clearPendingTarget();
          hideTouchBars();
          activeTarget = null;
          return;
        }
        clearTouchCollapseTimer();
        touchTimer = setTimeout(() => {
          touchTimer = 0;
          evaluateNow();
        }, 110);
        return;
      }
      if (isPointerDown) return;
      scheduleEval();
    });
    document.addEventListener("scroll", () => {
      if (pop?.classList?.contains("is-open")) {
        hideDesktopPop();
        activeTarget = null;
      }
    }, { capture: true, passive: true });
    window.addEventListener("resize", () => {
      if (pop?.classList?.contains("is-open")) {
        hideDesktopPop();
        activeTarget = null;
      }
    }, { passive: true });
    window.addEventListener("hashchange", () => {
      clearPendingTarget();
      hideAll();
    });
  }

  // ───────────────────────────── Inline cite input & # quick autocomplete
  const CITE_LABEL_MAX_UNITS = 1200;
  const CITE_LABEL_CLAUSE_MIN_UNITS = 600;
  const CITE_SUGGEST_MAX_ITEMS = 7;
  const ICON_CITE_SUGGEST_ARROW = `<svg class="cs-ico" viewBox="0 0 16 16" aria-hidden="true"><path d="M11.2 11.2 4.8 4.8"/><path d="M9.6 4.8H4.8v4.8"/></svg>`;
  const CITE_GENERIC_TOPICS = new Set(["话题线", "thread", "collie"]);

  function sanitizeCiteLabel(raw) {
    let s = String(raw ?? "")
      .replace(/[\r\n\t]+/g, " ")
      .replace(/[\u0000-\u001F\u007F-\u009F\u200B-\u200F\u202A-\u202E\u2066-\u2069\uFEFF]+/g, "")
      .replace(/```[\s\S]*?```/g, " ")
      .replace(/\[image:[^\]]*\]/gi, " ")
      .replace(/!\[([^\]\n]*)\]\([^)\n]*\)/g, "$1")
      .replace(/\[([^\]\n]+)\]\([^)\n]*\)/g, "$1")
      .replace(/^\s*(?:[#>*•]+|[-+*]\s+|\d+[.)]\s+)+/, "")
      .replace(/\\([!"#$%&'()*+,\-.\/:;<=>?@\[\\\]^_`{|}~])/g, "$1")
      .replace(/(\*\*|__|~~)/g, "")
      .replace(/`+/g, "")
      .replace(/[\[\]()\\]+/g, " ")
      .replace(/\s+/g, " ")
      .trim();
    s = s.replace(/^[\s,，、：:；;·•—–。！？!?]+/, "")
      .replace(/[\s,，、：:；;·•\-—–。！？!?]+$/, "")
      .trim();
    return s;
  }

  function clipCiteLabel(raw, maxUnits = CITE_LABEL_MAX_UNITS) {
    const str = sanitizeCiteLabel(raw);
    if (!str) return "";
    const enforceMaxLen = (v) => {
      const chars = Array.from(v);
      return chars.length <= 36 ? v : chars.slice(0, 35).join("").trimEnd() + "…";
    };
    if (threadTitleVisualUnits(str) <= maxUnits) return enforceMaxLen(str);
    let accU = 0;
    let bestBreak = "";
    let offset = 0;
    for (const ch of str) {
      const cu = threadTitleCharUnits(ch);
      if (accU >= CITE_LABEL_CLAUSE_MIN_UNITS && accU <= maxUnits && /[，,、：:；;—–·|]/.test(ch)) {
        bestBreak = str.slice(0, offset);
      }
      if (accU + cu > maxUnits) break;
      accU += cu;
      offset += ch.length;
    }
    if (bestBreak) {
      const cleanBreak = sanitizeCiteLabel(bestBreak);
      if (cleanBreak && threadTitleVisualUnits(cleanBreak) >= CITE_LABEL_CLAUSE_MIN_UNITS) {
        return enforceMaxLen(cleanBreak);
      }
    }
    const budget = Math.max(400, maxUnits - 100);
    let u = 0;
    let cutIdx = 0;
    for (const ch of str) {
      const cu = threadTitleCharUnits(ch);
      if (u + cu > budget) break;
      u += cu;
      cutIdx += ch.length;
    }
    let clipped = str.slice(0, cutIdx);
    const nextCh = str.slice(cutIdx, cutIdx + 1);
    if (/[A-Za-z0-9]/.test(nextCh) && /[A-Za-z0-9]$/.test(clipped)) {
      const ws = clipped.lastIndexOf(" ");
      if (ws > 0 && ws >= clipped.length - 10 && threadTitleVisualUnits(clipped.slice(0, ws)) >= 500) {
        clipped = clipped.slice(0, ws);
      }
    }
    clipped = clipped.replace(/[\s,，、：:；;·•\-—–]+$/, "").trim();
    const base = clipped || str.slice(0, Math.max(1, cutIdx)).trim();
    return enforceMaxLen(base.length < str.length ? base + "…" : base);
  }

  function isUsableCiteTopic(topic) {
    const clean = sanitizeCiteLabel(typeof cleanTopicText === "function" ? cleanTopicText(topic) : topic);
    if (!clean) return "";
    if (CITE_GENERIC_TOPICS.has(clean.toLowerCase())) return "";
    return clean;
  }

  function buildEntryCiteTopicMap(entries) {
    const map = new Map();
    const list = Array.isArray(entries) ? entries : [];
    if (Array.isArray(sup?.topics)) {
      for (const t of sup.topics) {
        const tp = isUsableCiteTopic(t?.topic || t?.title);
        if (!tp) continue;
        if (Array.isArray(t.entry_ids)) {
          for (const eid of t.entry_ids) if (eid && !map.has(eid)) map.set(eid, tp);
        }
        if (t.root_id && !map.has(t.root_id)) map.set(t.root_id, tp);
        if (t.latest_id && !map.has(t.latest_id)) map.set(t.latest_id, tp);
      }
    }
    if (list.length && typeof computeReplyThreads === "function") {
      try {
        const info = computeReplyThreads(list);
        if (info?.allMsgToRoot && info?.allThreads) {
          for (const e of list) {
            if (!e?.id || map.has(e.id)) continue;
            const rootId = info.allMsgToRoot.get(e.id);
            const th = rootId ? info.allThreads.get(rootId) : null;
            const tp = isUsableCiteTopic(th?.topic);
            if (tp) map.set(e.id, tp);
          }
        }
      } catch {}
    }
    for (const e of list) {
      if (!e?.id) continue;
      const direct = isUsableCiteTopic(e.topic);
      if (direct) map.set(e.id, direct);
    }
    return map;
  }

  function buildCiteShortLabel(entry, opts = null) {
    const e = entry || {};
    const directTopic = isUsableCiteTopic(opts?.topic ?? e.topic);
    if (directTopic) {
      const clipped = clipCiteLabel(directTopic);
      if (clipped) return clipped;
    }
    if (e.id && opts?.topicMap instanceof Map) {
      const mapped = isUsableCiteTopic(opts.topicMap.get(e.id));
      if (mapped) {
        const clipped = clipCiteLabel(mapped);
        if (clipped) return clipped;
      }
    } else if (e.id && opts?.resolveTopic !== false && typeof allKnownEntries === "function") {
      const mapped = isUsableCiteTopic(buildEntryCiteTopicMap(allKnownEntries()).get(e.id));
      if (mapped) {
        const clipped = clipCiteLabel(mapped);
        if (clipped) return clipped;
      }
    }

    const rawText = String(e.text || "");
    const plain = typeof threadEntryPlainText === "function" ? threadEntryPlainText(e) : rawText;
    const lines = typeof cleanThreadLines === "function" ? cleanThreadLines(plain) : [sanitizeCiteLabel(plain)].filter(Boolean);
    if (lines.length) {
      let lineIdx = 0;
      while (lineIdx < lines.length - 1 && typeof isThreadAckPhrase === "function" && isThreadAckPhrase(stripLeadingThreadAck(lines[lineIdx]))) {
        lineIdx++;
      }
      let lead = typeof stripLeadingThreadAck === "function" ? stripLeadingThreadAck(lines[lineIdx]) : lines[lineIdx];
      if (!sanitizeCiteLabel(lead)) lead = lines[lineIdx];
      const clause = typeof extractThreadTitleClause === "function" ? (extractThreadTitleClause(lead) || lead) : lead;
      const clipped = clipCiteLabel(clause);
      if (clipped) return clipped;
    }
    const rawClipped = clipCiteLabel(plain);
    if (rawClipped) return rawClipped;

    if (/\[image:[^\]]+\]/i.test(rawText)) {
      return clipCiteLabel(tx("collie.imageMsg", "图片消息")) || "图片消息";
    }
    if (e.role === "user" && typeof splitUserAttachmentBlock === "function") {
      const split = splitUserAttachmentBlock(rawText);
      if (split.paths?.length) {
        const hasImg = split.paths.some((p) => typeof IMG_EXT !== "undefined" && IMG_EXT.test(p));
        const fb = hasImg ? tx("collie.imageMsg", "图片消息") : tx("collie.attachMsg", "附件消息");
        return clipCiteLabel(fb) || "附件消息";
      }
    }
    if (/^[ \t]{0,3}(?:`{3,}|~{3,})/m.test(rawText)) {
      return clipCiteLabel(tx("collie.codeSnippet", "代码片段")) || "代码片段";
    }
    if (Array.isArray(e.options) && e.options.some((o) => typeof o === "string" && o.trim())) {
      return clipCiteLabel(tx("collie.citeFallbackPending", "待拍板消息")) || "待拍板消息";
    }
    return clipCiteLabel(tx("collie.citeFallbackMsg", "历史消息")) || "历史消息";
  }

  function insertCiteTokenIntoValue(value, start, end, label, entryId, opts = null) {
    const text = String(value ?? "");
    const eid = String(entryId || "").trim();
    const safeLabel = sanitizeCiteLabel(label) || clipCiteLabel(tx("collie.citeFallbackMsg", "历史消息")) || "历史消息";
    const s = Math.max(0, Math.min(text.length, typeof start === "number" ? start : text.length));
    const e = Math.max(s, Math.min(text.length, typeof end === "number" ? end : s));
    const before = text.slice(0, s);
    const after = text.slice(e);
    const needLeadSpace = !opts?.fromHashTrigger && before.length > 0 && !/[\s\u00A0\u3000(\[{（【「『“‘：，、；]$/.test(before);
    const lead = needLeadSpace ? " " : "";
    const token = `[${safeLabel}](#${eid})`;
    const hasTrailSpace = /^[ \t]/.test(after);
    const trail = hasTrailSpace ? "" : " ";
    const nextValue = before + lead + token + trail + after;
    const caret = before.length + lead.length + token.length + 1;
    return { value: nextValue, caret, token };
  }

  function extractHashCiteTrigger(value, caretPos, selectionEnd = caretPos) {
    const text = String(value ?? "");
    const start = typeof caretPos === "number" ? caretPos : text.length;
    const end = typeof selectionEnd === "number" ? selectionEnd : start;
    if (start !== end || start <= 0 || start > text.length) return null;
    const before = text.slice(0, start);
    const m = before.match(/(?:^|[\s\u00A0\u3000])#([^\s\u00A0\u3000]*)$/);
    if (!m) return null;
    const query = m[1] || "";
    if (query.startsWith("#")) return null;
    const hashStart = start - query.length - 1;
    return { start: hashStart, end: start, query };
  }

  function rankCiteCandidates(entries, query, opts = null) {
    const list = Array.isArray(entries) ? entries : [];
    const limit = Math.max(1, Math.min(8, Number(opts?.limit) || CITE_SUGGEST_MAX_ITEMS));
    const q = String(query ?? "").trim().toLowerCase();
    const compactQ = q.replace(/[\s#\-_:/]+/g, "");
    const topicMap = opts?.topicMap instanceof Map ? opts.topicMap : buildEntryCiteTopicMap(list);
    const seen = new Set();
    const dedup = [];
    for (let i = list.length - 1; i >= 0; i--) {
      const e = list[i];
      if (!e || !e.id || !/^e\d+$/.test(String(e.id))) continue;
      if (e.role !== "collie" && e.role !== "user") continue;
      if (seen.has(e.id)) continue;
      if (typeof isHiddenSuperEntry === "function" && isHiddenSuperEntry(e)) continue;
      seen.add(e.id);
      dedup.push({ entry: e, recency: i });
    }

    const scored = [];
    for (let idx = 0; idx < dedup.length; idx++) {
      const { entry: e, recency } = dedup[idx];
      const topic = topicMap.get(e.id) || "";
      const label = buildCiteShortLabel(e, { topic, topicMap, resolveTopic: false });
      const rawPlain = typeof threadEntryPlainText === "function" ? threadEntryPlainText(e) : String(e.text || "");
      const summary = citeEntrySummary(rawPlain);
      const isPending = typeof opts?.isPending === "function" ? !!opts.isPending(e) : isCiteTargetOpenPending(e, e.id);
      const when = e.at ? sepTime(e.at) : "";
      let score = 0;
      if (!q) {
        score = 10;
      } else {
        const idLow = String(e.id).toLowerCase();
        const topicLow = topic.toLowerCase();
        const labelLow = label.toLowerCase();
        const bodyLow = String(rawPlain || "").toLowerCase();
        const compactTopic = topicLow ? topicLow.replace(/[\s#\-_:/`*]+/g, "") : "";
        const compactLabel = labelLow.replace(/[\s#\-_:/`*]+/g, "");
        const compactBody = bodyLow.replace(/[\s#\-_:/`*]+/g, "");
        if (idLow === q || (/^\d+$/.test(q) && idLow === "e" + q)) score = 120;
        else if ((topicLow && topicLow.startsWith(q)) || labelLow.startsWith(q)) score = 100;
        else if ((topicLow && topicLow.includes(q)) || labelLow.includes(q)) score = 80;
        else if (idLow.startsWith(q) || (/^\d+$/.test(q) && idLow.startsWith("e" + q))) score = 70;
        else if (compactQ.length >= 2 && ((compactTopic && compactTopic.includes(compactQ)) || compactLabel.includes(compactQ))) score = 65;
        else if (bodyLow.startsWith(q)) score = 50;
        else if (bodyLow.includes(q)) score = 40;
        else if (compactQ.length >= 2 && compactBody.includes(compactQ)) score = 35;
        if (!score) continue;
        if (isPending) score += 6;
      }
      const normLbl = typeof normalizeThreadCompareText === "function" ? normalizeThreadCompareText(label) : label.toLowerCase();
      const normSum = typeof normalizeThreadCompareText === "function" ? normalizeThreadCompareText(summary) : summary.toLowerCase();
      const redundant = !summary || (normLbl && normSum && (normSum === normLbl || (normLbl.includes(normSum) && normSum.length <= normLbl.length)));
      const displaySummary = redundant
        ? (e.role === "user" ? tx("common.you", "你") : (typeof identityDisplayName === "function" ? identityDisplayName() : "Collie"))
        : summary;
      scored.push({
        id: e.id,
        entry: e,
        topic,
        label,
        summary: displaySummary,
        when,
        isPending,
        score,
        recency,
      });
    }
    scored.sort((a, b) => (b.score - a.score) || (b.recency - a.recency));
    return scored.slice(0, limit);
  }

  const citeSuggestState = {
    open: false,
    items: [],
    activeIdx: 0,
    trigger: null,
    dismissedHashPos: -1,
    pointerInside: false,
    pointerInsideUntil: 0,
    bound: false,
    activeMenuKind: "",
  };

  function isCompetingSlashMenuOpen(input) {
    if (citeSuggestState.activeMenuKind && citeSuggestState.activeMenuKind !== "cite") return true;
    const val = String(input?.value || "");
    const caret = typeof input?.selectionStart === "number" ? input.selectionStart : val.length;
    if (/^\/[^\s]*$/.test(val.slice(0, caret))) return true;
    if (typeof document !== "undefined" && typeof document.querySelectorAll === "function") {
      try {
        const nodes = document.querySelectorAll('#slash-menu:not([hidden]), .slash-menu:not([hidden]), [data-composer-menu="slash"]:not([hidden])');
        for (const n of nodes || []) {
          if (n && !n.hidden && n.getAttribute?.("aria-hidden") !== "true") return true;
        }
      } catch {}
    }
    return false;
  }

  function notifyComposerMenuState(kind, open) {
    if (open) {
      citeSuggestState.activeMenuKind = kind || "";
      if (kind !== "cite") closeSuperCiteSuggest();
    } else if (!kind || citeSuggestState.activeMenuKind === kind) {
      citeSuggestState.activeMenuKind = "";
    }
  }

  function isSuperCiteSuggestOpen() {
    return !!citeSuggestState.open && citeSuggestState.items.length > 0;
  }

  function closeSuperCiteSuggest(opts = null) {
    const wasOpen = citeSuggestState.open;
    if (opts?.dismissAt != null) citeSuggestState.dismissedHashPos = opts.dismissAt;
    if (opts?.clearDismiss) citeSuggestState.dismissedHashPos = -1;
    if (!wasOpen) {
      citeSuggestState.trigger = null;
      if (citeSuggestState.activeMenuKind === "cite") citeSuggestState.activeMenuKind = "";
      const pop = $("#cite-suggest");
      if (pop && (!pop.hidden || pop.childNodes?.length)) {
        if (!pop.hidden) pop.hidden = true;
        if (pop.childNodes?.length) pop.replaceChildren?.();
      }
      const inp = $("#super-input");
      if (inp) {
        if (inp.getAttribute?.("aria-expanded") === "true") inp.setAttribute?.("aria-expanded", "false");
        if (inp.getAttribute?.("aria-activedescendant") != null) inp.removeAttribute?.("aria-activedescendant");
      }
      return false;
    }
    citeSuggestState.open = false;
    citeSuggestState.items = [];
    citeSuggestState.activeIdx = 0;
    citeSuggestState.trigger = null;
    if (citeSuggestState.activeMenuKind === "cite") citeSuggestState.activeMenuKind = "";
    const pop = $("#cite-suggest");
    if (pop) {
      if (!pop.hidden) pop.hidden = true;
      if (pop.childNodes?.length) pop.replaceChildren?.();
    }
    const inp = $("#super-input");
    if (inp) {
      if (inp.getAttribute?.("aria-expanded") !== "false") inp.setAttribute?.("aria-expanded", "false");
      if (inp.getAttribute?.("aria-activedescendant") != null) inp.removeAttribute?.("aria-activedescendant");
    }
    return true;
  }

  function updateCiteSuggestActiveDOM(opts = null) {
    const pop = $("#cite-suggest");
    const inp = $("#super-input");
    if (!pop || !citeSuggestState.open) return;
    const shouldScroll = !!opts?.scroll;
    const btns = pop.querySelectorAll?.(".cite-suggest-item") || [];
    let activeId = "";
    for (let i = 0; i < btns.length; i++) {
      const on = i === citeSuggestState.activeIdx;
      btns[i].classList?.toggle?.("is-active", on);
      btns[i].setAttribute?.("aria-selected", on ? "true" : "false");
      if (on) {
        activeId = btns[i].id || "";
        if (shouldScroll) btns[i].scrollIntoView?.({ block: "nearest" });
      }
    }
    if (inp) {
      if (activeId) inp.setAttribute?.("aria-activedescendant", activeId);
      else inp.removeAttribute?.("aria-activedescendant");
    }
  }

  function renderSuperCiteSuggest() {
    const pop = $("#cite-suggest");
    const inp = $("#super-input");
    if (!pop) return;
    if (!citeSuggestState.open || !citeSuggestState.items.length) {
      closeSuperCiteSuggest();
      return;
    }
    const ariaLbl = tx("collie.citeSuggestAria", "引用历史消息");
    if (pop.getAttribute?.("aria-label") !== ariaLbl) pop.setAttribute?.("aria-label", ariaLbl);
    const html = citeSuggestState.items.map((item, i) => {
      const on = i === citeSuggestState.activeIdx;
      const optId = `cite-suggest-opt-${i}`;
      const dot = item.isPending ? `<span class="cite-pending-dot" aria-hidden="true"></span>` : "";
      const sum = item.summary ? `<span class="cs-sum">${esc(item.summary)}</span>` : "";
      const when = item.when ? `<span class="cs-time">${esc(item.when)}</span>` : "";
      return `<button type="button" role="option" id="${optId}" class="cite-suggest-item${on ? " is-active" : ""}" data-cite-idx="${i}" data-cite-id="${esc(item.id)}" aria-selected="${on ? "true" : "false"}" tabindex="-1">${ICON_CITE_SUGGEST_ARROW}<span class="cs-lbl">${esc(item.label)}</span>${dot}${sum}${when}</button>`;
    }).join("");
    pop.innerHTML = html;
    syncElVH(pop);
    pop.hidden = false;
    if (inp) {
      inp.setAttribute?.("aria-controls", "cite-suggest");
      inp.setAttribute?.("aria-autocomplete", "list");
      inp.setAttribute?.("aria-expanded", "true");
      inp.setAttribute?.("aria-activedescendant", `cite-suggest-opt-${citeSuggestState.activeIdx}`);
    }
  }

  function applySuperInputCiteValue(inp, nextVal, nextCaret) {
    if (!inp) return;
    inp.value = nextVal;
    inp.focus?.({ preventScroll: true });
    if (typeof inp.setSelectionRange === "function") {
      try { inp.setSelectionRange(nextCaret, nextCaret); } catch {}
    } else {
      inp.selectionStart = nextCaret;
      inp.selectionEnd = nextCaret;
    }
    grow(inp);
    if (replyTo?.mode === "supplement" && replyTo.entry) {
      setInlineDraft(replyTo.entry, inp.value);
    }
    try {
      const form = $("#super-composer");
      const hasUp = !!(form?._files || []).some((f) => f && !f.removed && (f.uploading || (!f.path && !f.err)));
      pulseSuperTyping({ hasDraft: !!String(inp.value || "").trim(), uploading: hasUp });
    } catch {}
    try {
      if (typeof Event === "function" && typeof inp.dispatchEvent === "function") {
        inp.dispatchEvent(new Event("input", { bubbles: true }));
      }
    } catch {}
  }

  function insertEntryCiteIntoSuperInput(entry, opts = null) {
    const inp = $("#super-input");
    if (!inp || !entry || !entry.id) return false;
    closeSuperCiteSuggest({ clearDismiss: true });
    const label = opts?.label || buildCiteShortLabel(entry);
    const val = String(inp.value || "");
    const hasStart = typeof inp.selectionStart === "number" && Number.isFinite(inp.selectionStart);
    const hasEnd = typeof inp.selectionEnd === "number" && Number.isFinite(inp.selectionEnd);
    const start = hasStart ? inp.selectionStart : val.length;
    const end = hasEnd ? inp.selectionEnd : start;
    const res = insertCiteTokenIntoValue(val, start, end, label, entry.id, { fromHashTrigger: false });
    applySuperInputCiteValue(inp, res.value, res.caret);
    return true;
  }

  function pickSuperCiteSuggestItem(idx) {
    const inp = $("#super-input");
    const item = citeSuggestState.items[idx];
    if (!inp || !item) return false;
    const val = String(inp.value || "");
    const liveTrigger = extractHashCiteTrigger(
      val,
      typeof inp.selectionStart === "number" ? inp.selectionStart : val.length,
      typeof inp.selectionEnd === "number" ? inp.selectionEnd : (typeof inp.selectionStart === "number" ? inp.selectionStart : val.length),
    );
    const trig = liveTrigger || citeSuggestState.trigger;
    closeSuperCiteSuggest({ clearDismiss: true });
    if (!trig) return false;
    const res = insertCiteTokenIntoValue(val, trig.start, trig.end, item.label, item.id, { fromHashTrigger: true });
    applySuperInputCiteValue(inp, res.value, res.caret);
    return true;
  }

  function syncSuperCiteSuggest(opts = null) {
    const inp = $("#super-input");
    if (!inp) return false;
    const closeCite = () => {
      if (citeSuggestState.open || citeSuggestState.dismissedHashPos !== -1) closeSuperCiteSuggest({ clearDismiss: true });
      return false;
    };
    if (view !== "collie") return closeCite();
    const ime = inp._imeTracker;
    if (!opts?.force && (ime?.composing || superComposing)) {
      return isSuperCiteSuggestOpen();
    }
    const val = String(inp.value || "");
    if (!val.includes("#")) return closeCite();
    const caretStart = typeof inp.selectionStart === "number" ? inp.selectionStart : val.length;
    const caretEnd = typeof inp.selectionEnd === "number" ? inp.selectionEnd : caretStart;
    const trig = extractHashCiteTrigger(val, caretStart, caretEnd);
    if (!trig) return closeCite();
    if (isCompetingSlashMenuOpen(inp)) {
      if (citeSuggestState.open) closeSuperCiteSuggest();
      return false;
    }
    if (citeSuggestState.dismissedHashPos === trig.start) {
      if (citeSuggestState.open) closeSuperCiteSuggest();
      return false;
    }
    citeSuggestState.dismissedHashPos = -1;
    const entries = typeof allKnownEntries === "function" ? allKnownEntries() : [];
    const items = rankCiteCandidates(entries, trig.query, { limit: CITE_SUGGEST_MAX_ITEMS });
    if (!items.length) {
      closeSuperCiteSuggest();
      return false;
    }
    const prevId = citeSuggestState.open && citeSuggestState.items[citeSuggestState.activeIdx]?.id;
    const keepIdx = prevId ? items.findIndex((x) => x.id === prevId) : -1;
    citeSuggestState.open = true;
    citeSuggestState.trigger = trig;
    citeSuggestState.items = items;
    citeSuggestState.activeIdx = keepIdx >= 0 ? keepIdx : 0;
    citeSuggestState.activeMenuKind = "cite";
    if (pendingOpen) {
      pendingOpen = false;
      renderPendingBar({ skipJump: true });
    }
    try {
      if (typeof CustomEvent === "function" && typeof document?.dispatchEvent === "function") {
        document.dispatchEvent(new CustomEvent("collie:composer-menu-open", { detail: { kind: "cite" } }));
      }
    } catch {}
    renderSuperCiteSuggest();
    return true;
  }

  function syncSuperCiteSuggestLang() {
    if (isSuperCiteSuggestOpen()) syncSuperCiteSuggest({ force: true });
  }

  function handleSuperCiteSuggestKeydown(e, ime) {
    if (!isSuperCiteSuggestOpen()) return false;
    if (isIMEComposing(e, ime)) return false;
    if (isPostCompositionSafariEnter(e, ime)) {
      e.preventDefault();
      return true;
    }
    const key = e.key;
    if (key === "ArrowDown") {
      e.preventDefault();
      e.stopPropagation();
      citeSuggestState.activeIdx = (citeSuggestState.activeIdx + 1) % citeSuggestState.items.length;
      updateCiteSuggestActiveDOM({ scroll: true });
      return true;
    }
    if (key === "ArrowUp") {
      e.preventDefault();
      e.stopPropagation();
      citeSuggestState.activeIdx = (citeSuggestState.activeIdx - 1 + citeSuggestState.items.length) % citeSuggestState.items.length;
      updateCiteSuggestActiveDOM({ scroll: true });
      return true;
    }
    if ((key === "Enter" && !e.shiftKey && !e.metaKey && !e.ctrlKey && !e.altKey) || (key === "Tab" && !e.metaKey && !e.ctrlKey && !e.altKey)) {
      e.preventDefault();
      e.stopPropagation();
      e.stopImmediatePropagation?.();
      pickSuperCiteSuggestItem(citeSuggestState.activeIdx);
      return true;
    }
    if (key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      e.stopImmediatePropagation?.();
      closeSuperCiteSuggest({ dismissAt: citeSuggestState.trigger ? citeSuggestState.trigger.start : -1 });
      return true;
    }
    return false;
  }

  function initSuperCiteSuggest() {
    if (citeSuggestState.bound) return;
    citeSuggestState.bound = true;
    const inp = $("#super-input");
    const pop = $("#cite-suggest");
    if (pop) pop.hidden = true;
    if (!inp || !pop) return;

    const ime = trackIME(inp);
    inp.addEventListener("input", (ev) => {
      if (ev?.isComposing || ime?.composing || superComposing) return;
      syncSuperCiteSuggest();
    });
    inp.addEventListener("compositionend", () => {
      syncSuperCiteSuggest({ force: true });
    });
    inp.addEventListener("click", () => {
      if (!ime?.composing && !superComposing) syncSuperCiteSuggest();
    });
    inp.addEventListener("keyup", (ev) => {
      if (!ev || ime?.composing || ev.isComposing || ev.keyCode === 229) return;
      if (ev.key === "ArrowLeft" || ev.key === "ArrowRight" || ev.key === "Home" || ev.key === "End") {
        syncSuperCiteSuggest();
      }
    });
    inp.addEventListener("blur", (ev) => {
      if (!isSuperCiteSuggestOpen()) return;
      const now = typeof performance !== "undefined" ? performance.now() : Date.now();
      if (citeSuggestState.pointerInside || now < citeSuggestState.pointerInsideUntil) return;
      const rel = ev?.relatedTarget;
      if (rel && pop.contains?.(rel)) return;
      closeSuperCiteSuggest({ clearDismiss: true });
    });

    pop.addEventListener("mousedown", (ev) => {
      if (ev.target?.closest?.(".cite-suggest-item")) {
        ev.preventDefault();
      }
    });
    pop.addEventListener("pointerdown", () => {
      const now = typeof performance !== "undefined" ? performance.now() : Date.now();
      citeSuggestState.pointerInside = true;
      citeSuggestState.pointerInsideUntil = now + 450;
    });
    pop.addEventListener("click", (ev) => {
      const btn = ev.target?.closest?.(".cite-suggest-item[data-cite-idx]");
      citeSuggestState.pointerInside = false;
      citeSuggestState.pointerInsideUntil = 0;
      if (!btn) return;
      ev.preventDefault();
      ev.stopPropagation();
      const idx = Number(btn.dataset.citeIdx);
      if (Number.isInteger(idx) && idx >= 0) pickSuperCiteSuggestItem(idx);
    });
    pop.addEventListener("pointermove", (ev) => {
      if (ev?.pointerType === "touch") return;
      const btn = ev.target?.closest?.(".cite-suggest-item[data-cite-idx]");
      if (!btn) return;
      const idx = Number(btn.dataset.citeIdx);
      if (Number.isInteger(idx) && idx >= 0 && idx < citeSuggestState.items.length && idx !== citeSuggestState.activeIdx) {
        citeSuggestState.activeIdx = idx;
        updateCiteSuggestActiveDOM({ scroll: false });
      }
    });

    document.addEventListener("pointerup", (ev) => {
      if (citeSuggestState.pointerInside && pop.contains?.(ev?.target)) {
        const now = typeof performance !== "undefined" ? performance.now() : Date.now();
        citeSuggestState.pointerInsideUntil = now + 350;
      }
      citeSuggestState.pointerInside = false;
    }, { capture: true, passive: true });
    document.addEventListener("pointercancel", () => {
      citeSuggestState.pointerInside = false;
      citeSuggestState.pointerInsideUntil = 0;
    }, { capture: true, passive: true });
    document.addEventListener("pointerdown", (ev) => {
      if (!isSuperCiteSuggestOpen()) return;
      const t = ev.target;
      if (pop.contains?.(t) || t === inp || inp.contains?.(t)) return;
      citeSuggestState.pointerInside = false;
      citeSuggestState.pointerInsideUntil = 0;
      closeSuperCiteSuggest({ clearDismiss: true });
    }, { capture: true });
    document.addEventListener("collie:composer-menu-open", (ev) => {
      const kind = ev?.detail?.kind || "";
      if (kind && kind !== "cite") notifyComposerMenuState(kind, true);
    });
    document.addEventListener("collie:composer-menu-close", (ev) => {
      const kind = ev?.detail?.kind || "";
      notifyComposerMenuState(kind, false);
    });
    window.addEventListener("hashchange", () => closeSuperCiteSuggest({ clearDismiss: true }));
    window.__collieComposerMenus = {
      notifyOpen: (kind) => notifyComposerMenuState(kind, true),
      notifyClose: (kind) => notifyComposerMenuState(kind, false),
      closeCite: () => closeSuperCiteSuggest(),
      isCiteOpen: () => isSuperCiteSuggestOpen(),
    };
  }

  function isEditablePasteTarget(el) {
    if (!el || el === document.body || el === document.documentElement) return false;
    const node = el.nodeType === 1 ? el : el.parentElement;
    if (!node) return false;
    if (node.isContentEditable) return true;
    const tag = String(node.tagName || "").toUpperCase();
    if (tag === "INPUT" || tag === "TEXTAREA") return true;
    const ce = node.getAttribute?.("contenteditable");
    if (ce === "" || ce === "true" || ce === "plaintext-only") return true;
    if (node.closest?.('input, textarea, [contenteditable=""], [contenteditable="true"], [contenteditable="plaintext-only"], [data-inline-input]')) return true;
    return false;
  }

  function hasBlockingModalForGlobalPaste() {
    if (isLoginVisible() || $("#app")?.hidden) return true;
    if (superSearchOpen || ($("#super-search") && !$("#super-search").hidden)) return true;
    if (pickOpen || dirCtx) return true;
    if ($("#lightbox")?.open) return true;
    if (document.querySelector?.("dialog[open]")) return true;
    for (const d of document.querySelectorAll?.("dialog") || []) {
      if (d?.open) return true;
    }
    for (const sel of ["#launch", "#int-modal", "#timer-modal", "#mem-import-modal", "#mobile-connect-sheet"]) {
      if ($(sel)?.open) return true;
    }
    for (const m of document.querySelectorAll?.('[aria-modal="true"]') || []) {
      if (m && !m.hidden && m.getAttribute?.("aria-hidden") !== "true") return true;
    }
    for (const ren of document.querySelectorAll?.(".pm-rename-input, .dev-rename-input, [data-rename-input], [data-topic-rename-input]") || []) {
      if (ren && !ren.hidden && !ren.closest?.("[hidden]")) return true;
    }
    if (typeof devRename !== "undefined" && devRename?.key) return true;
    if (activeWorkerKey && $("#worker-drawer") && !$("#worker-drawer").hidden) return true;
    if ($("#file-view") && !$("#file-view").hidden) return true;
    if (notesOpen && typeof isWideNotesViewport === "function" && !isWideNotesViewport()) return true;
    return false;
  }

  function findOpenInlineInputForGlobalPaste() {
    const isUsableInline = (inp) => {
      if (!inp || inp.disabled || inp.readOnly || inp.isConnected === false) return false;
      const box = inp.closest?.("[data-inline-box]");
      if (box?.hidden) return false;
      return true;
    };
    const drawerEl = $("#thread-drawer");
    const drawerOpen = !!(activeThreadRoot && drawerEl && !drawerEl.hidden && !drawerEl.inert);
    if (openInlineDecisionId) {
      const escId = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(openInlineDecisionId) : openInlineDecisionId;
      if (drawerOpen) {
        const dInp = $("#td-list")?.querySelector?.(`[data-inline-input="${escId}"]`);
        if (isUsableInline(dInp)) return { kind: "inline", el: dInp, id: openInlineDecisionId, inDrawer: true };
      }
      const mInp = $("#super-thread")?.querySelector?.(`[data-inline-input="${escId}"]`);
      if (isUsableInline(mInp)) return { kind: "inline", el: mInp, id: openInlineDecisionId, inDrawer: false };
    }
    const scopes = drawerOpen ? [$("#td-list"), $("#super-thread")] : [$("#super-thread")];
    for (const sc of scopes) {
      const boxes = sc?.querySelectorAll?.("form.reply-inline[data-inline-box]") || [];
      for (const box of boxes) {
        if (box.hidden) continue;
        const inp = box.querySelector?.("[data-inline-input]");
        if (isUsableInline(inp)) {
          return { kind: "inline", el: inp, id: inp.dataset?.inlineInput || box.dataset?.inlineBox || "", inDrawer: sc === $("#td-list") };
        }
      }
    }
    return null;
  }

  function resolveGlobalPasteTarget() {
    if (view !== "collie") return null;
    if (hasBlockingModalForGlobalPaste()) return null;

    const inlineHit = findOpenInlineInputForGlobalPaste();
    if (inlineHit) return inlineHit;

    const drawerEl = $("#thread-drawer");
    const tdInp = $("#td-input");
    if (activeThreadRoot && drawerEl && !drawerEl.hidden && !drawerEl.inert && tdInp && !tdInp.disabled && !tdInp.readOnly) {
      return { kind: "thread", el: tdInp, form: $("#td-composer") };
    }

    const vCollie = $("#v-collie");
    const superInp = $("#super-input");
    if (superInp && !superInp.disabled && !superInp.readOnly && !vCollie?.hidden && !vCollie?.classList?.contains?.("is-parked")) {
      return { kind: "main", el: superInp, form: $("#super-composer") };
    }
    return null;
  }

  function handleGlobalUnfocusedPaste(ev) {
    if (!ev || ev.defaultPrevented) return;
    if (isEditablePasteTarget(document.activeElement) || isEditablePasteTarget(ev.target)) return;
    const dt = ev.clipboardData;
    if (!dt) return;
    const rawFiles = collectTransferFiles(dt);
    if (rawFiles.length) return;
    const plain = dt.getData?.("text/plain") || "";
    const html = dt.getData?.("text/html") || "";
    if (!plain.trim()) return;
    const hit = resolveGlobalPasteTarget();
    if (!hit || !hit.el) return;

    const richText = extractPastedRichLinks(html, plain);
    const textToInsert = richText !== null ? richText : plain;
    ev.preventDefault();

    const ta = hit.el;
    if (hit.kind === "inline" && hit.id) {
      focusInlineDecisionInput(hit.id, { inDrawer: hit.inDrawer });
    } else {
      trackIME(ta);
      bindCompositionGuard(ta);
      ta.focus?.({ preventScroll: true });
      const valLen = String(ta.value || "").length;
      if (valLen > 0 && (typeof ta.selectionStart !== "number" || (ta.selectionStart === 0 && ta.selectionEnd === 0))) {
        try { ta.setSelectionRange?.(valLen, valLen); } catch {}
      }
    }

    if (!insertPastedText(ta, textToInsert)) return;

    if (hit.kind === "inline") {
      syncInlineInputState(ta, { scrollIntoView: true });
    } else if (hit.form?._syncComposerUI) {
      hit.form._syncComposerUI();
    } else if (hit.kind === "thread") {
      growThreadInput();
      syncThreadSendBtn();
      if (activeThreadRoot) setThreadDraft(activeThreadRoot, ta.value);
    } else {
      grow(ta);
      if (replyTo?.mode === "supplement" && replyTo.entry) setInlineDraft(replyTo.entry, ta.value);
      else setMainComposerDraft(ta.value);
    }
  }

  function hydrateMainComposerDraft() {
    const saved = getMainComposerDraft();
    const superInp = $("#super-input");
    if (!superInp || superInp.value || !saved) return;
    superInp.value = saved;
    $("#super-composer")?._syncComposerUI?.();
  }

  document.addEventListener("paste", handleGlobalUnfocusedPaste);
  hydrateMainComposerDraft();
  initSuperCiteSuggest();
  initSelectionQuoteReply();
  window.CollieI18n?.onChange?.(() => refreshAllForLang());
  boot();
