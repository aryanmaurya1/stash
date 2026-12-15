(() => {
  const $ = (s, root = document) => root.querySelector(s);
  const $$ = (s, root = document) => [...root.querySelectorAll(s)];
  const qs = new URLSearchParams(location.search);
  const state = {
    type: qs.get("type") || "",
    tag: qs.get("tag") || "",
    sort: qs.get("sort") || "newest",
    page: Math.max(1, parseInt(qs.get("page") || "1", 10) || 1),
  };
  const XHR = { "X-Requested-With": "stash" };
  const rawCache = new WeakMap();
  const secretTimers = new Map(); // pre element -> intervalId

  const ICO = {
    eye: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z"/><circle cx="12" cy="12" r="3"/></svg>`,
    eyeOff: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19m-6.72-1.07a3 3 0 1 1-4.24-4.24"/><line x1="1" y1="1" x2="23" y2="23"/></svg>`,
    copy: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>`,
    check: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12"/></svg>`,
    trash: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="3 6 5 6 21 6"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/></svg>`,
  };

  const fmtSize = (n) =>
    n < 1024
      ? n + " B"
      : n < 1048576
      ? (n / 1024).toFixed(1) + " KB"
      : n < 1073741824
      ? (n / 1048576).toFixed(1) + " MB"
      : (n / 1073741824).toFixed(2) + " GB";

  let toastTimer;
  function notify(msg) {
    const el = $("#toast");
    if (!el) return;
    el.textContent = msg;
    el.classList.add("show");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove("show"), 2200);
  }

  async function copyText(text) {
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      const t = document.createElement("textarea");
      t.value = text;
      document.body.append(t);
      t.select();
      document.execCommand("copy");
      t.remove();
    }
  }

  // ---- URL & Feed Refresh ----
  function url(partial) {
    const p = new URLSearchParams();
    if (state.type) p.set("type", state.type);
    const q = $("#q").value.trim();
    if (q) p.set("q", q);
    if (state.tag) p.set("tag", state.tag);
    if (state.sort && state.sort !== "newest") p.set("sort", state.sort);
    if (state.page > 1 && partial !== "tabs" && partial !== "tags") p.set("page", String(state.page));
    if (partial) p.set("partial", String(partial));
    const s = p.toString();
    return s ? "/?" + s : "/";
  }

  function clearAllSecretTimers() {
    for (const [, id] of secretTimers) clearInterval(id);
    secretTimers.clear();
  }

  async function refresh() {
    const [r, tabs, tags] = await Promise.all([
      fetch(url("1"), { headers: XHR }),
      fetch(url("tabs"), { headers: XHR }),
      fetch(url("tags"), { headers: XHR }),
    ]);
    if (r.status === 401 || tabs.status === 401) {
      location.href = "/login";
      return;
    }
    clearAllSecretTimers();
    $("#feed").innerHTML = await r.text();
    if (tabs.ok) $("#tabs").innerHTML = await tabs.text();
    if (tags.ok && $("#tagBar")) $("#tagBar").innerHTML = await tags.text();
    history.replaceState(null, "", url(false));
    enhanceFeed();
  }

  async function fetchRaw(card, burn = false) {
    const isSecret = card.dataset.type === "secret";
    const isBurn = card.dataset.burn === "1";
    if (!isSecret && !isBurn && rawCache.has(card)) return rawCache.get(card);
    const endpoint = `/items/${card.dataset.id}/body${burn ? "?burn=1" : ""}`;
    const r = await fetch(endpoint, { headers: XHR });
    if (r.status === 401) {
      location.href = "/login";
      return null;
    }
    if (!r.ok) return null;
    const txt = await r.text();
    if (!isSecret && !isBurn) rawCache.set(card, txt);
    return txt;
  }

  // ---- Compact Density Mode ----
  const densityBtn = $("#densityBtn");
  function applyDensity(compact) {
    document.body.classList.toggle("compact", compact);
    if (!compact) {
      $$("#feed .card.item.compact-open").forEach((c) => c.classList.remove("compact-open"));
    }
    if (densityBtn) densityBtn.classList.toggle("on", compact);
  }
  applyDensity(localStorage.getItem("stash_compact") === "1");
  if (densityBtn) {
    densityBtn.addEventListener("click", () => {
      const next = !document.body.classList.contains("compact");
      localStorage.setItem("stash_compact", next ? "1" : "0");
      applyDensity(next);
      if (!next) enhanceCollapsibles();
    });
  }

  // ---- Mobile Collapsible Composer ----
  const composerCard = $("#composerCard");
  function openMobileComposer() {
    if (composerCard) composerCard.classList.add("mobile-open");
  }
  if ($("#mobileComposeOpen")) {
    $("#mobileComposeOpen").addEventListener("click", () => {
      openMobileComposer();
      ($("#type").value === "file" ? $("#titleInput") : $("#body")).focus();
    });
  }
  if ($("#mobileComposeClose")) {
    $("#mobileComposeClose").addEventListener("click", () => {
      composerCard.classList.remove("mobile-open");
    });
  }

  // ---- Textarea Ergonomics (Auto-resize + Tab Indentation) ----
  function autoGrow(ta) {
    ta.style.height = "auto";
    ta.style.height = Math.min(440, Math.max(120, ta.scrollHeight + 2)) + "px";
  }

  function enableCodeTextarea(ta) {
    if (!ta) return;
    ta.addEventListener("input", () => autoGrow(ta));
    ta.addEventListener("keydown", (e) => {
      if (e.key === "Tab" && !e.ctrlKey && !e.metaKey && !e.altKey) {
        e.preventDefault();
        const start = ta.selectionStart;
        const end = ta.selectionEnd;
        const val = ta.value;
        if (start === end && !e.shiftKey) {
          ta.value = val.slice(0, start) + "  " + val.slice(end);
          ta.selectionStart = ta.selectionEnd = start + 2;
        } else {
          const lineStart = val.lastIndexOf("\n", start - 1) + 1;
          const block = val.slice(lineStart, end);
          const lines = block.split("\n");
          const edited = e.shiftKey
            ? lines.map((l) => (l.startsWith("  ") ? l.slice(2) : l.startsWith("\t") ? l.slice(1) : l)).join("\n")
            : lines.map((l) => "  " + l).join("\n");
          ta.value = val.slice(0, lineStart) + edited + val.slice(end);
          ta.selectionStart = lineStart;
          ta.selectionEnd = lineStart + edited.length;
        }
        autoGrow(ta);
      }
    });
  }
  enableCodeTextarea($("#body"));

  // ---- Markdown Live Preview Helper ----
  async function renderServerMarkdown(markdownText, targetEl) {
    targetEl.textContent = "Rendering preview…";
    const body = new URLSearchParams({ body: markdownText });
    const r = await fetch("/markdown", { method: "POST", headers: XHR, body });
    if (r.status === 401) {
      location.href = "/login";
      return;
    }
    if (!r.ok) {
      targetEl.textContent = "Preview unavailable.";
      return;
    }
    targetEl.innerHTML = await r.text();
    enhanceCodeFences(targetEl);
  }

  // Composer Write / Preview tabs for Notes
  let composerMdMode = "write";
  function setComposerMdMode(mode) {
    composerMdMode = mode;
    $$("#noteModeBar .md-tab").forEach((b) => b.classList.toggle("on", b.dataset.mdMode === mode));
    const isFile = $("#type").value === "file";
    const isNote = $("#type").value === "note";
    if (isFile || !isNote) {
      $("#composerMdPreview").hidden = true;
      $("#body").hidden = isFile;
      return;
    }
    if (mode === "preview") {
      $("#body").hidden = true;
      $("#composerMdPreview").hidden = false;
      renderServerMarkdown($("#body").value, $("#composerMdPreview"));
    } else {
      $("#composerMdPreview").hidden = true;
      $("#body").hidden = false;
    }
  }
  if ($("#noteModeBar")) {
    $("#noteModeBar").addEventListener("click", (e) => {
      const btn = e.target.closest(".md-tab");
      if (btn) setComposerMdMode(btn.dataset.mdMode);
    });
  }

  // ---- File / Folder / Clipboard Paste Staging ----
  // sel = { folder: "name" | null, entries: [{ file, path, customName, thumbURL }] }
  let sel = { folder: null, entries: [] };

  function revokeStagedThumbs() {
    for (const en of sel.entries) {
      if (en.thumbURL) URL.revokeObjectURL(en.thumbURL);
    }
  }

  function renderSel() {
    const ul = $("#sel");
    ul.textContent = "";
    const n = sel.entries.length;
    const total = sel.entries.reduce((s, e) => s + e.file.size, 0);

    if (n && sel.folder) {
      const li = document.createElement("li");
      li.className = "sel-item";
      li.textContent = `📁 ${sel.folder}/ — ${n} file${n > 1 ? "s" : ""}, ${fmtSize(total)} (uploaded as ${sel.folder}.zip)`;
      ul.append(li);
    } else if (n) {
      sel.entries.slice(0, 6).forEach((en) => {
        const li = document.createElement("li");
        li.className = "sel-item";
        if (en.thumbURL) {
          const img = document.createElement("img");
          img.className = "sel-thumb";
          img.src = en.thumbURL;
          img.alt = "Preview";
          li.append(img);
        }
        const info = document.createElement("div");
        info.className = "sel-info";
        const nameIn = document.createElement("input");
        nameIn.type = "text";
        nameIn.className = "sel-rename";
        nameIn.value = en.customName || en.file.name;
        nameIn.ariaLabel = "Filename";
        nameIn.addEventListener("input", () => {
          en.customName = nameIn.value.trim() || en.file.name;
          en.path = en.customName;
        });
        const meta = document.createElement("span");
        meta.className = "muted hint";
        meta.textContent = fmtSize(en.file.size);
        info.append(nameIn, meta);
        li.append(info);
        ul.append(li);
      });
      if (n > 6) {
        const more = document.createElement("li");
        more.className = "muted hint";
        more.textContent = `… +${n - 6} more files (${fmtSize(total)} total)`;
        ul.append(more);
      }
    }

    $("#clear").hidden = !n;
    $("#drop").classList.toggle("has", !!n);
    const showBundle = !sel.folder && n > 1;
    $("#bundleOpt").hidden = !showBundle;
    if (!showBundle) {
      $("#bundle").checked = false;
      $("#bundleName").value = "";
      $("#bundleName").hidden = true;
    }
  }

  function makeEntry(f, relPath) {
    const isImg = f.type && f.type.startsWith("image/");
    return {
      file: f,
      path: relPath || f.name,
      customName: f.name,
      thumbURL: isImg ? URL.createObjectURL(f) : "",
    };
  }

  function setFiles(list) {
    revokeStagedThumbs();
    sel = { folder: null, entries: [...list].map((f) => makeEntry(f, f.name)) };
    renderSel();
  }

  function setFolder(name, entries) {
    revokeStagedThumbs();
    sel = { folder: name, entries: entries.map((e) => ({ file: e.file, path: e.path, customName: e.file.name, thumbURL: "" })) };
    renderSel();
  }

  function switchComposerType(val) {
    $("#type").value = val;
    syncForm();
    openMobileComposer();
  }

  $("#bundle").onchange = (e) => {
    $("#bundleName").hidden = !e.target.checked;
    if (e.target.checked) $("#bundleName").focus();
  };

  $("#pickFiles").onclick = () => $("#fileInput").click();
  $("#pickFolder").onclick = () => $("#dirInput").click();
  $("#clear").onclick = () => {
    revokeStagedThumbs();
    sel = { folder: null, entries: [] };
    $("#fileInput").value = "";
    $("#dirInput").value = "";
    renderSel();
  };
  $("#fileInput").onchange = (e) => setFiles(e.target.files);
  $("#dirInput").onchange = (e) => {
    const fs = [...e.target.files];
    if (!fs.length) return;
    setFolder(
      fs[0].webkitRelativePath.split("/")[0],
      fs.map((f) => ({ file: f, path: f.webkitRelativePath }))
    );
  };

  // ---- Local & Global Drag-and-Drop ----
  const drop = $("#drop");
  const globalDrop = $("#globalDrop");
  const readAll = (reader) =>
    new Promise((res, rej) => {
      const out = [];
      (function next() {
        reader.readEntries((b) => (b.length ? (out.push(...b), next()) : res(out)), rej);
      })();
    });

  async function walkEntry(entry, prefix, out) {
    if (entry.isFile) {
      const file = await new Promise((res, rej) => entry.file(res, rej));
      out.push({ file, path: prefix + entry.name });
    } else if (entry.isDirectory) {
      for (const c of await readAll(entry.createReader())) {
        await walkEntry(c, prefix + entry.name + "/", out);
      }
    }
  }

  async function handleDataTransferDrop(dt) {
    if (!dt) return;
    const entries = [...(dt.items || [])]
      .map((i) => i.webkitGetAsEntry && i.webkitGetAsEntry())
      .filter(Boolean);
    switchComposerType("file");
    if (entries.length === 1 && entries[0].isDirectory) {
      const out = [];
      await walkEntry(entries[0], "", out);
      setFolder(entries[0].name, out);
    } else if (entries.length) {
      const out = [];
      for (const it of entries) await walkEntry(it, "", out);
      setFiles(out.map((o) => o.file));
    } else if (dt.files && dt.files.length) {
      setFiles(dt.files);
    }
  }

  ["dragenter", "dragover"].forEach((ev) =>
    drop.addEventListener(ev, (e) => {
      e.preventDefault();
      drop.classList.add("over");
    })
  );
  ["dragleave", "drop"].forEach((ev) =>
    drop.addEventListener(ev, (e) => {
      e.preventDefault();
      drop.classList.remove("over");
    })
  );
  drop.addEventListener("drop", (e) => handleDataTransferDrop(e.dataTransfer));

  let dragDepth = 0;
  const hasFilesDrag = (e) => e.dataTransfer && [...(e.dataTransfer.types || [])].includes("Files");
  window.addEventListener("dragenter", (e) => {
    if (!hasFilesDrag(e)) return;
    dragDepth++;
    if (globalDrop) globalDrop.hidden = false;
  });
  window.addEventListener("dragover", (e) => {
    if (!hasFilesDrag(e)) return;
    e.preventDefault();
  });
  window.addEventListener("dragleave", (e) => {
    if (!hasFilesDrag(e)) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0 && globalDrop) globalDrop.hidden = true;
  });
  window.addEventListener("drop", async (e) => {
    if (!hasFilesDrag(e)) return;
    e.preventDefault();
    dragDepth = 0;
    if (globalDrop) globalDrop.hidden = true;
    if (!drop.contains(e.target)) {
      await handleDataTransferDrop(e.dataTransfer);
      notify("Staged dropped file(s)");
    }
  });

  // ---- Clipboard Paste Upload (Ctrl+V Images & Files) ----
  function makePasteFilename(file) {
    if (file.name && file.name !== "image.png" && file.name !== "blob") return file.name;
    const now = new Date();
    const pad = (v) => String(v).padStart(2, "0");
    const stamp = `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}`;
    const ext = (file.type && file.type.split("/")[1] || "png").replace(/[^a-z0-9]/gi, "");
    return `paste-${stamp}.${ext || "bin"}`;
  }

  document.addEventListener("paste", (e) => {
    const cd = e.clipboardData;
    if (!cd) return;
    const files = [];
    for (const item of [...(cd.items || [])]) {
      if (item.kind === "file") {
        const f = item.getAsFile();
        if (f) files.push(f);
      }
    }
    if (!files.length) return;
    e.preventDefault();
    const renamed = files.map((f) => new File([f], makePasteFilename(f), { type: f.type }));
    switchComposerType("file");
    setFiles(renamed);
    notify("Pasted image staged — press Save to encrypt");
  });

  // ---- Composer Mode Sync ----
  const HINTS = {
    snippet: ["Plain text · encrypted at rest", "Paste text, a command, a key, or Ctrl+V an image…"],
    note: ["Markdown & checklists · encrypted at rest", "Write a Markdown note (supports - [ ] tasks)…"],
    file: ["Files, folders & pasted images · encrypted", ""],
    secret: ["Masked & auto-hidden · encrypted at rest", "Paste a password, API key, token…"],
  };

  function syncForm() {
    const val = $("#type").value;
    const isFile = val === "file";
    const isNote = val === "note";
    $("#drop").hidden = !isFile;
    if ($("#noteModeBar")) $("#noteModeBar").hidden = !isNote;
    if (!isNote) composerMdMode = "write";
    setComposerMdMode(composerMdMode);
    const [hint, ph] = HINTS[val] || HINTS.snippet;
    if ($("#typeHint")) $("#typeHint").textContent = hint;
    if (ph) $("#body").placeholder = ph;
    $$("#typeSeg .seg-btn").forEach((b) => {
      const on = b.dataset.val === val;
      b.classList.toggle("on", on);
      b.setAttribute("aria-selected", on ? "true" : "false");
    });
  }
  if ($("#typeSeg")) {
    $("#typeSeg").addEventListener("click", (e) => {
      const btn = e.target.closest(".seg-btn");
      if (!btn) return;
      if ($("#msg")) $("#msg").hidden = true;
      $("#type").value = btn.dataset.val;
      syncForm();
    });
  }
  $("#type").addEventListener("change", syncForm);
  syncForm();

  // ---- Upload XHR with Progress & Cancel ----
  let activeXHR = null;
  function postItem(fd, onprog) {
    return new Promise((resolve) => {
      const x = new XMLHttpRequest();
      activeXHR = x;
      x.open("POST", "/items");
      x.setRequestHeader("X-Requested-With", "stash");
      x.upload.onprogress = (e) => e.lengthComputable && onprog(e.loaded, e.total);
      x.onload = () => {
        activeXHR = null;
        resolve({ ok: x.status < 300, status: x.status, text: x.responseText });
      };
      x.onerror = () => {
        activeXHR = null;
        resolve({ ok: false, status: 0, text: "Network error" });
      };
      x.onabort = () => {
        activeXHR = null;
        resolve({ ok: false, aborted: true, text: "Upload cancelled" });
      };
      x.send(fd);
    });
  }

  if ($("#cancelUpload")) {
    $("#cancelUpload").addEventListener("click", () => {
      if (activeXHR) activeXHR.abort();
    });
  }

  $("#add").addEventListener("submit", async (e) => {
    e.preventDefault();
    const saveBtn = $("#saveBtn");
    if (saveBtn.disabled) return;
    const msg = $("#msg");
    msg.hidden = true;

    const form = e.target;
    const maxBytes = parseInt(form.dataset.maxBytes || "0", 10) || 104857600;
    const maxMB = form.dataset.maxMb || "100";
    const title = form.title.value;
    const type = $("#type").value;
    const tags = $("#tagsInput").value;
    const ttl = $("#ttlSelect").value;
    const burn = $("#burnCheck").checked ? "1" : "";

    const appendMeta = (fd) => {
      if (tags) fd.set("tags", tags);
      if (ttl && ttl !== "never") fd.set("ttl", ttl);
      if (burn) fd.set("burn", "1");
    };

    const jobs = [];
    if (type === "file") {
      if (!sel.entries.length) {
        msg.textContent = "Choose, drop, or paste a file/folder first.";
        msg.hidden = false;
        return;
      }
      const totalBytes = sel.entries.reduce((s, en) => s + en.file.size, 0);
      if (sel.folder || (sel.entries.length > 1 && $("#bundle").checked)) {
        if (totalBytes > maxBytes) {
          msg.textContent = `Selection (${fmtSize(totalBytes)}) exceeds the ${maxMB} MB upload limit.`;
          msg.hidden = false;
          return;
        }
        const name = sel.folder || $("#bundleName").value.trim().replace(/\.zip$/i, "");
        if (!name) {
          msg.textContent = "Enter a bundle name.";
          msg.hidden = false;
          $("#bundleName").focus();
          return;
        }
        const fd = new FormData();
        fd.set("type", "folder");
        fd.set("title", title);
        fd.set("name", name);
        appendMeta(fd);
        for (const en of sel.entries) {
          const fname = en.customName || en.file.name;
          fd.append("paths", sel.folder ? en.path : fname);
          fd.append("files", en.file, fname);
        }
        jobs.push(fd);
      } else {
        for (const en of sel.entries) {
          if (en.file.size > maxBytes) {
            msg.textContent = `${en.customName || en.file.name} (${fmtSize(en.file.size)}) exceeds the ${maxMB} MB limit.`;
            msg.hidden = false;
            return;
          }
          const fd = new FormData();
          fd.set("type", "file");
          fd.set("title", sel.entries.length === 1 ? title : "");
          appendMeta(fd);
          fd.set("file", en.file, en.customName || en.file.name);
          jobs.push(fd);
        }
      }
    } else {
      if (!$("#body").value.trim()) {
        msg.textContent = "Enter some text before saving.";
        msg.hidden = false;
        setComposerMdMode("write");
        $("#body").focus();
        return;
      }
      const fd = new FormData(form);
      appendMeta(fd);
      jobs.push(fd);
    }

    const uploadBox = $("#uploadBox");
    const prog = $("#prog");
    const progText = $("#progText");
    saveBtn.disabled = true;
    saveBtn.textContent = "Encrypting & saving…";
    uploadBox.hidden = false;
    prog.value = 0;

    for (let i = 0; i < jobs.length; i++) {
      const r = await postItem(jobs[i], (loaded, total) => {
        const frac = total > 0 ? loaded / total : 0;
        const overall = (i + frac) / jobs.length;
        prog.value = overall;
        const pct = Math.round(overall * 100);
        progText.textContent =
          jobs.length > 1
            ? `Uploading ${i + 1}/${jobs.length} · ${pct}%`
            : `Uploading · ${pct}% (${fmtSize(loaded)} / ${fmtSize(total)})`;
      });
      if (r.status === 401) {
        location.href = "/login";
        return;
      }
      if (!r.ok) {
        msg.textContent = r.aborted ? "Upload cancelled." : r.text.trim() || "Failed to save";
        msg.hidden = false;
        uploadBox.hidden = true;
        saveBtn.disabled = false;
        saveBtn.textContent = "Save to stash";
        if (i > 0) refresh();
        return;
      }
    }

    uploadBox.hidden = true;
    saveBtn.disabled = false;
    saveBtn.textContent = "Save to stash";
    $("#body").value = "";
    $("#body").style.height = "";
    form.title.value = "";
    $("#burnCheck").checked = false;
    $("#ttlSelect").value = "never";
    setComposerMdMode("write");
    $("#clear").onclick();
    if (composerCard) composerCard.classList.remove("mobile-open");
    notify("Saved to stash");
    state.page = 1;
    refresh();
  });

  // ---- Search, Sort, Type & Tag Filters ----
  let searchTimer;
  function syncSearchClear() {
    const hasQ = $("#q").value.length > 0;
    if ($("#clearQ")) $("#clearQ").hidden = !hasQ;
    if ($("#searchKbd")) $("#searchKbd").hidden = hasQ;
  }
  $("#q").addEventListener("input", () => {
    syncSearchClear();
    state.page = 1;
    clearTimeout(searchTimer);
    searchTimer = setTimeout(refresh, 180);
  });
  if ($("#clearQ")) {
    $("#clearQ").addEventListener("click", () => {
      $("#q").value = "";
      syncSearchClear();
      state.page = 1;
      refresh();
      $("#q").focus();
    });
  }

  if ($("#sortSel")) {
    $("#sortSel").addEventListener("change", (e) => {
      state.sort = e.target.value;
      state.page = 1;
      refresh();
    });
  }

  $("#tabs").addEventListener("click", (e) => {
    const a = e.target.closest("a.chip");
    if (!a) return;
    e.preventDefault();
    state.type = a.dataset.type;
    state.page = 1;
    refresh();
  });

  document.addEventListener("click", (e) => {
    const tagBtn = e.target.closest(".tag-pill[data-tag]");
    if (tagBtn) {
      const clicked = tagBtn.dataset.tag || "";
      state.tag = state.tag === clicked ? "" : clicked;
      state.page = 1;
      refresh();
      return;
    }
    // Reset any armed delete button if clicking elsewhere
    $$(".btn.del.confirming").forEach((b) => {
      if (!b.contains(e.target)) resetDeleteBtn(b);
    });
  });

  // ---- Secret Auto-Re-Masking (30s Timer + Tab Visibility Hide) ----
  function maskSecretElement(card, pre, revealBtn) {
    if (!pre || pre.dataset.masked === "1") return;
    if (secretTimers.has(pre)) {
      clearInterval(secretTimers.get(pre));
      secretTimers.delete(pre);
    }
    pre.textContent = "••••••••••••••••";
    pre.dataset.masked = "1";
    const timerEl = card.querySelector(".secret-timer");
    if (timerEl) timerEl.hidden = true;
    if (revealBtn) {
      revealBtn.innerHTML = ICO.eye;
      revealBtn.title = revealBtn.ariaLabel = "Reveal";
      revealBtn.classList.remove("on");
    }
  }

  function startSecretAutoMask(card, pre, revealBtn) {
    if (secretTimers.has(pre)) clearInterval(secretTimers.get(pre));
    let left = 30;
    const timerEl = card.querySelector(".secret-timer");
    if (timerEl) {
      timerEl.textContent = `Auto-hides in ${left}s`;
      timerEl.hidden = false;
    }
    const iv = setInterval(() => {
      left--;
      if (left <= 0 || !document.body.contains(pre)) {
        maskSecretElement(card, pre, revealBtn);
      } else if (timerEl) {
        timerEl.textContent = `Auto-hides in ${left}s`;
      }
    }, 1000);
    secretTimers.set(pre, iv);
  }

  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) return;
    $$(".item[data-type='secret']").forEach((card) => {
      const pre = card.querySelector(".secret-val");
      const btn = card.querySelector(".reveal");
      maskSecretElement(card, pre, btn);
    });
  });

  // ---- Inline Two-Step Delete Confirmation ----
  const delTimers = new WeakMap();
  function resetDeleteBtn(btn) {
    if (!btn) return;
    clearTimeout(delTimers.get(btn));
    btn.classList.remove("confirming");
    btn.innerHTML = ICO.trash;
    btn.title = btn.ariaLabel = "Delete";
  }

  function armDeleteBtn(btn) {
    btn.classList.add("confirming");
    btn.textContent = "Confirm?";
    btn.title = btn.ariaLabel = "Click again to permanently delete";
    clearTimeout(delTimers.get(btn));
    delTimers.set(
      btn,
      setTimeout(() => resetDeleteBtn(btn), 3500)
    );
  }

  // ---- Feed Enhancement: Collapsibles, Code Fence Copy, Task Lists, Search Highlight ----
  function enhanceCollapsibles(root = $("#feed")) {
    if (!root) return;
    if (document.body.classList.contains("compact") && root === $("#feed")) {
      // Collapsed compact cards hide their body; opened cards render in full without height clamping.
      $$(".collapsible", root).forEach((wrap) => {
        const existingBtn = wrap.parentElement.querySelector(":scope > .expand-btn");
        if (existingBtn) existingBtn.remove();
        wrap.classList.remove("is-collapsed");
      });
      return;
    }
    const threshold = 235;
    $$(".collapsible", root).forEach((wrap) => {
      const existingBtn = wrap.parentElement.querySelector(":scope > .expand-btn");
      if (existingBtn) existingBtn.remove();
      wrap.classList.remove("is-collapsed");
      const content = wrap.firstElementChild;
      if (!content) return;
      if (content.scrollHeight > threshold + 40) {
        wrap.classList.add("is-collapsed");
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "expand-btn";
        btn.textContent = "Show more";
        btn.addEventListener("click", () => {
          const collapsed = wrap.classList.toggle("is-collapsed");
          btn.textContent = collapsed ? "Show more" : "Show less";
        });
        wrap.after(btn);
      }
    });
  }

  function enhanceCodeFences(root = $("#feed")) {
    if (!root) return;
    $$(".md pre", root).forEach((pre) => {
      if (pre.parentElement && pre.parentElement.classList.contains("md-pre-wrap")) return;
      const wrap = document.createElement("div");
      wrap.className = "md-pre-wrap";
      pre.replaceWith(wrap);
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "md-copy-btn";
      btn.textContent = "Copy";
      btn.addEventListener("click", async () => {
        await copyText(pre.textContent);
        btn.textContent = "Copied!";
        notify("Copied code block");
        setTimeout(() => (btn.textContent = "Copy"), 1500);
      });
      wrap.append(pre, btn);
    });
  }

  function enhanceTaskCheckboxes() {
    $$("#feed .item[data-type='note'][data-burn='0']").forEach((card) => {
      const boxes = $$(".note.md input[type='checkbox']", card);
      boxes.forEach((chk, idx) => {
        chk.disabled = false;
        chk.classList.add("md-task-chk");
        chk.dataset.taskIdx = String(idx);
        chk.addEventListener("change", async () => {
          chk.disabled = true;
          const body = new URLSearchParams({ index: String(idx) });
          const r = await fetch(`/items/${card.dataset.id}/toggle-task`, {
            method: "POST",
            headers: XHR,
            body,
          });
          chk.disabled = false;
          if (r.status === 401) {
            location.href = "/login";
            return;
          }
          if (!r.ok) {
            chk.checked = !chk.checked;
            notify("Failed to update checklist");
            return;
          }
          rawCache.delete(card);
          notify("Checklist updated");
        });
      });
    });
  }

  function highlightSearchTerms() {
    const q = $("#q").value.trim();
    if (!q || q.length < 2) return;
    const qLower = q.toLowerCase();
    const targets = $$("#feed .title, #feed pre.code:not(.secret-val), #feed .note.md");
    for (const root of targets) {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const nodes = [];
      let n;
      while ((n = walker.nextNode())) {
        const pTag = n.parentElement && n.parentElement.tagName;
        if (pTag !== "MARK" && pTag !== "BUTTON" && pTag !== "SCRIPT" && n.nodeValue.toLowerCase().includes(qLower)) {
          nodes.push(n);
        }
      }
      for (const textNode of nodes) {
        const val = textNode.nodeValue;
        const lower = val.toLowerCase();
        const frag = document.createDocumentFragment();
        let pos = 0;
        let idx;
        while ((idx = lower.indexOf(qLower, pos)) !== -1) {
          if (idx > pos) frag.append(document.createTextNode(val.slice(pos, idx)));
          const m = document.createElement("mark");
          m.className = "hl";
          m.textContent = val.slice(idx, idx + q.length);
          frag.append(m);
          pos = idx + q.length;
        }
        if (pos < val.length) frag.append(document.createTextNode(val.slice(pos)));
        textNode.replaceWith(frag);
      }
    }
  }

  function enhanceFeed() {
    enhanceCodeFences($("#feed"));
    enhanceTaskCheckboxes();
    highlightSearchTerms();
    enhanceCollapsibles();
  }
  enhanceFeed();

  // ---- Dialog Helpers & Modals ----
  function syncModalLock() {
    const anyOpen = $$("dialog.modal").some((d) => d.open);
    if (!anyOpen) {
      document.documentElement.classList.remove("modal-open");
      document.body.style.paddingRight = "";
    }
  }
  function openModal(dlg) {
    if (!dlg || dlg.open) return;
    const sbw = window.innerWidth - document.documentElement.clientWidth;
    if (sbw > 0 && !document.documentElement.classList.contains("modal-open")) {
      document.body.style.paddingRight = sbw + "px";
    }
    document.documentElement.classList.add("modal-open");
    dlg.showModal();
  }
  function closeModal(id) {
    const d = document.getElementById(id);
    if (d && d.open) d.close();
    syncModalLock();
  }
  function inDialogBox(dlg, e) {
    const r = dlg.getBoundingClientRect();
    return e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom;
  }
  $$("dialog.modal").forEach((dlg) => {
    dlg.addEventListener("close", syncModalLock);
    dlg.addEventListener("click", (e) => {
      if (e.target === dlg && !inDialogBox(dlg, e)) dlg.close();
    });
    dlg.addEventListener(
      "wheel",
      (e) => {
        if (e.target === dlg && !inDialogBox(dlg, e)) e.preventDefault();
      },
      { passive: false }
    );
  });
  document.addEventListener("click", (e) => {
    const closer = e.target.closest("[data-close-modal]");
    if (closer) closeModal(closer.dataset.closeModal);
  });

  // 1) Image Lightbox
  let lbItems = [];
  let lbIdx = 0;
  const lbModal = $("#lightbox");
  const lbImg = $("#lbImg");
  const lbStage = $("#lbStage");

  function showLightboxAt(idx) {
    if (!lbItems.length) return;
    lbIdx = (idx + lbItems.length) % lbItems.length;
    const item = lbItems[lbIdx];
    lbStage.classList.remove("zoomed");
    $("#lbZoom").textContent = "1:1";
    lbImg.src = item.href;
    lbImg.alt = item.title;
    $("#lbTitle").textContent = `${item.title} (${item.size})`;
    $("#lbDownload").href = item.download;
    $("#lbPrev").hidden = lbItems.length <= 1;
    $("#lbNext").hidden = lbItems.length <= 1;
    if (!lbModal.open) openModal(lbModal);
  }
  if ($("#lbPrev")) $("#lbPrev").onclick = () => showLightboxAt(lbIdx - 1);
  if ($("#lbNext")) $("#lbNext").onclick = () => showLightboxAt(lbIdx + 1);
  if ($("#lbZoom")) {
    $("#lbZoom").onclick = () => {
      const z = lbStage.classList.toggle("zoomed");
      $("#lbZoom").textContent = z ? "Fit" : "1:1";
    };
  }
  if (lbImg) lbImg.onclick = () => $("#lbZoom").click();

  // 2) QR Code Modal
  let qrActiveItemId = null;
  let qrShareURL = "";
  const qrModal = $("#qrModal");

  function setQRFrameImage(src) {
    const frame = $("#qrFrame");
    frame.classList.remove("empty");
    frame.textContent = "";
    const img = document.createElement("img");
    img.src = src;
    img.alt = "QR Code";
    frame.append(img);
  }

  function openQRModal(card, btn) {
    qrActiveItemId = btn.dataset.id;
    qrShareURL = "";
    $("#qrTitle").textContent = `QR Code · ${btn.dataset.title}`;
    $("#qrCopyLink").hidden = true;
    $("#qrMakeShare").hidden = false;

    const fitsDirect = card.dataset.qrFits === "1";
    if (fitsDirect) {
      $("#qrSub").textContent = "Direct encrypted-vault payload (scan with camera)";
      $("#qrNote").textContent =
        card.dataset.type === "secret"
          ? "Contains raw secret text. Prefer a one-time Share Link QR if scanning in public."
          : "Encodes item text directly.";
      $("#qrMakeShare").textContent = "Switch to One-Time Share Link QR";
      setQRFrameImage(`/items/${qrActiveItemId}/qr?t=${Date.now()}`);
    } else {
      $("#qrSub").textContent = "Generate a scoped Share Link QR";
      const frame = $("#qrFrame");
      frame.classList.add("empty");
      frame.textContent =
        card.dataset.type === "file"
          ? "Files transfer via a scoped Share Link QR."
          : card.dataset.burn === "1"
          ? "Burn-on-read items transfer via a one-time Share Link QR."
          : "Item exceeds direct QR capacity (858 bytes). Click below to generate a Share Link QR.";
      $("#qrNote").textContent = "One-time link expires in 1 hour.";
      $("#qrMakeShare").textContent = "Generate 1-Hour One-Time QR";
    }
    openModal(qrModal);
  }

  if ($("#qrMakeShare")) {
    $("#qrMakeShare").addEventListener("click", async () => {
      if (!qrActiveItemId) return;
      const body = new URLSearchParams({ ttl: "1h", max_views: "1" });
      const r = await fetch(`/items/${qrActiveItemId}/share`, { method: "POST", headers: XHR, body });
      if (r.status === 401) {
        location.href = "/login";
        return;
      }
      if (!r.ok) {
        notify("Failed to create share link");
        return;
      }
      const data = await r.json();
      qrShareURL = data.url;
      setQRFrameImage(data.qr_url);
      $("#qrSub").textContent = "One-time Share Link QR (expires in 1h)";
      $("#qrNote").textContent = data.url;
      $("#qrMakeShare").hidden = true;
      $("#qrCopyLink").hidden = false;
    });
  }
  if ($("#qrCopyLink")) {
    $("#qrCopyLink").addEventListener("click", async () => {
      if (!qrShareURL) return;
      await copyText(qrShareURL);
      notify("Copied share URL");
    });
  }

  // 3) Scoped Share Modal
  let shareActiveItemId = null;
  const shareModal = $("#shareModal");

  function openShareModal(btn) {
    shareActiveItemId = btn.dataset.id;
    $("#shareItemName").textContent = `Sharing: ${btn.dataset.title}`;
    $("#shareResult").hidden = true;
    openModal(shareModal);
  }

  if ($("#shareForm")) {
    $("#shareForm").addEventListener("submit", async (e) => {
      e.preventDefault();
      if (!shareActiveItemId) return;
      const body = new URLSearchParams({
        ttl: $("#shareTTL").value,
        max_views: $("#shareMaxViews").value,
      });
      const r = await fetch(`/items/${shareActiveItemId}/share`, { method: "POST", headers: XHR, body });
      if (r.status === 401) {
        location.href = "/login";
        return;
      }
      if (!r.ok) {
        notify("Failed to create share link");
        return;
      }
      const data = await r.json();
      $("#shareURLInput").value = data.url;
      const qf = $("#shareQRFrame");
      qf.textContent = "";
      const img = document.createElement("img");
      img.src = data.qr_url;
      img.alt = "Share QR";
      qf.append(img);
      $("#shareResult").hidden = false;
      await copyText(data.url);
      notify("Share link generated & copied");
    });
  }
  if ($("#copyShareURL")) {
    $("#copyShareURL").addEventListener("click", async () => {
      await copyText($("#shareURLInput").value);
      notify("Copied share link");
    });
  }

  // 4) Vault Status, Sessions, Shares & Backup Modal
  const vaultModal = $("#vaultModal");
  async function loadVaultStatus(mintedToken = "") {
    const box = $("#vaultContent");
    const r = await fetch("/vault/status", { headers: XHR });
    if (r.status === 401) {
      location.href = "/login";
      return;
    }
    if (!r.ok) {
      box.textContent = "Failed to load vault status.";
      return;
    }
    const data = await r.json();
    const st = data.stats;
    const tokens = data.tokens || [];
    box.textContent = "";

    // Storage & Item Stats
    const grid = document.createElement("div");
    grid.className = "stat-grid";
    const addStat = (label, value, sub) => {
      const d = document.createElement("div");
      d.className = "stat-box";
      const l = document.createElement("span");
      l.className = "muted hint";
      l.textContent = label;
      const v = document.createElement("strong");
      v.textContent = value;
      const s = document.createElement("span");
      s.className = "muted hint";
      s.textContent = sub;
      d.append(l, v, s);
      grid.append(d);
    };
    const tokenSub = tokens.length
      ? `${tokens.length} CLI key${tokens.length > 1 ? "s" : ""} active`
      : data.has_env_token
      ? "Env CLI token active"
      : "No CLI keys active";
    addStat("Vault Items", String(st.all), `${st.snippets} snip · ${st.notes} note · ${st.files} file · ${st.secrets} sec`);
    addStat("Encrypted Storage", fmtSize(st.db_bytes + st.blob_bytes), `DB ${fmtSize(st.db_bytes)} · ${st.blob_count} blobs`);
    addStat("Upload Limit", `${data.max_upload_mb} MB`, tokenSub);
    box.append(grid);

    // Backup Section
    const bSec = document.createElement("div");
    bSec.className = "vault-sec";
    const bRow = document.createElement("div");
    bRow.className = "vault-row";
    const bDesc = document.createElement("div");
    const bTitle = document.createElement("strong");
    bTitle.textContent = "Encrypted Vault Snapshot (.zip)";
    const bSub = document.createElement("p");
    bSub.className = "muted hint";
    bSub.textContent = "Atomic SQLite snapshot + encrypted blobs (requires STASH_SECRET to decrypt)";
    bDesc.append(bTitle, bSub);
    const bLink = document.createElement("a");
    bLink.className = "btn sm primary";
    bLink.href = "/vault/backup";
    bLink.textContent = "Download";
    bRow.append(bDesc, bLink);
    bSec.append(bRow);
    box.append(bSec);

    // Active Sessions Section
    const sSec = document.createElement("div");
    sSec.className = "vault-sec";
    const sHead = document.createElement("div");
    sHead.className = "vault-sec-head";
    const sH3 = document.createElement("h3");
    sH3.textContent = `Active Sessions (${(data.sessions || []).length})`;
    sHead.append(sH3);
    if ((data.sessions || []).length > 1) {
      const revAll = document.createElement("button");
      revAll.type = "button";
      revAll.className = "btn sm ghost danger";
      revAll.textContent = "Revoke all others";
      revAll.onclick = async () => {
        const rr = await fetch("/vault/sessions/revoke-others", { method: "POST", headers: XHR });
        if (rr.ok) {
          notify("Revoked other sessions");
          loadVaultStatus();
        }
      };
      sHead.append(revAll);
    }
    sSec.append(sHead);
    const sList = document.createElement("ul");
    sList.className = "vault-list";
    for (const sess of data.sessions || []) {
      const li = document.createElement("li");
      li.className = "vault-row";
      const left = document.createElement("div");
      const name = document.createElement("strong");
      name.textContent = sess.label || `${sess.user} (${sess.id})`;
      const sub = document.createElement("p");
      sub.className = "muted hint";
      const expDate = new Date(sess.expires_at * 1000).toLocaleDateString();
      sub.textContent = `${sess.current ? "Current device · " : ""}Expires ${expDate}`;
      left.append(name, sub);
      li.append(left);
      if (sess.current) {
        const badge = document.createElement("span");
        badge.className = "enc-pill";
        badge.textContent = "Current";
        li.append(badge);
      } else {
        const rev = document.createElement("button");
        rev.type = "button";
        rev.className = "btn sm ghost danger";
        rev.textContent = "Revoke";
        rev.onclick = async () => {
          const body = new URLSearchParams({ id: sess.id });
          const rr = await fetch("/vault/sessions/revoke", { method: "POST", headers: XHR, body });
          if (rr.ok) {
            notify("Session revoked");
            loadVaultStatus();
          }
        };
        li.append(rev);
      }
      sList.append(li);
    }
    sSec.append(sList);
    box.append(sSec);

    // Active Share Links Section
    const shSec = document.createElement("div");
    shSec.className = "vault-sec";
    const shH3 = document.createElement("h3");
    shH3.textContent = `Active Share Links (${(data.shares || []).length})`;
    shSec.append(shH3);
    if (!(data.shares || []).length) {
      const empty = document.createElement("p");
      empty.className = "muted hint";
      empty.textContent = "No active public share links.";
      shSec.append(empty);
    } else {
      const shList = document.createElement("ul");
      shList.className = "vault-list";
      for (const sh of data.shares) {
        const li = document.createElement("li");
        li.className = "vault-row";
        const left = document.createElement("div");
        const name = document.createElement("strong");
        name.textContent = `[${sh.item_type}] ${sh.item_title}`;
        const sub = document.createElement("p");
        sub.className = "muted hint";
        const viewsLabel = sh.max_views > 0 ? `${sh.views}/${sh.max_views} views` : `${sh.views} views`;
        sub.textContent = `${viewsLabel} · Expires ${new Date(sh.expires_at).toLocaleString()}`;
        left.append(name, sub);
        const rev = document.createElement("button");
        rev.type = "button";
        rev.className = "btn sm ghost danger";
        rev.textContent = "Revoke";
        rev.onclick = async () => {
          const rr = await fetch(`/vault/shares/${sh.id}/revoke`, { method: "POST", headers: XHR });
          if (rr.ok) {
            notify("Share link revoked");
            loadVaultStatus();
          }
        };
        li.append(left, rev);
        shList.append(li);
      }
      shSec.append(shList);
    }
    box.append(shSec);

    // CLI API Keys Section (UI-generated & revocable)
    const tkSec = document.createElement("div");
    tkSec.className = "vault-sec";
    const tkH3 = document.createElement("h3");
    tkH3.textContent = `CLI API Keys (${tokens.length})`;
    tkSec.append(tkH3);

    const tkForm = document.createElement("form");
    tkForm.className = "token-form";
    const tkNameIn = document.createElement("input");
    tkNameIn.type = "text";
    tkNameIn.maxLength = 60;
    tkNameIn.placeholder = "Key label (e.g. Laptop, Production VPS)";
    tkNameIn.ariaLabel = "API key label";
    const tkGenBtn = document.createElement("button");
    tkGenBtn.type = "submit";
    tkGenBtn.className = "btn sm primary";
    tkGenBtn.textContent = "Generate Key";
    tkForm.append(tkNameIn, tkGenBtn);
    tkForm.onsubmit = async (ev) => {
      ev.preventDefault();
      tkGenBtn.disabled = true;
      const body = new URLSearchParams({ name: tkNameIn.value.trim() || "CLI Key" });
      const rr = await fetch("/vault/tokens", { method: "POST", headers: XHR, body });
      tkGenBtn.disabled = false;
      if (rr.status === 401) {
        location.href = "/login";
        return;
      }
      if (!rr.ok) {
        notify((await rr.text()).trim() || "Failed to generate key");
        return;
      }
      const res = await rr.json();
      await copyText(res.token);
      notify("API key generated & copied to clipboard");
      loadVaultStatus(res.token);
    };
    tkSec.append(tkForm);

    if (mintedToken) {
      const once = document.createElement("div");
      once.className = "token-once";
      const warn = document.createElement("strong");
      warn.textContent = "Copy this API key now — it is hashed at rest and won't be shown again:";
      const row = document.createElement("div");
      row.className = "share-url-row";
      const inp = document.createElement("input");
      inp.type = "text";
      inp.readOnly = true;
      inp.value = mintedToken;
      inp.ariaLabel = "Generated API Key";
      const cp = document.createElement("button");
      cp.type = "button";
      cp.className = "btn sm primary";
      cp.textContent = "Copy";
      cp.onclick = async () => {
        await copyText(mintedToken);
        notify("Copied API key");
      };
      row.append(inp, cp);
      once.append(warn, row);
      tkSec.append(once);
    }

    if (!tokens.length) {
      const empty = document.createElement("p");
      empty.className = "muted hint";
      empty.textContent = data.has_env_token
        ? "No UI keys yet (an environment STASH_API_TOKEN is also configured)."
        : "No CLI API keys yet. Generate one above to push from curl or stash -push.";
      tkSec.append(empty);
    } else {
      const tkList = document.createElement("ul");
      tkList.className = "vault-list";
      for (const tk of tokens) {
        const li = document.createElement("li");
        li.className = "vault-row";
        const left = document.createElement("div");
        const titleLine = document.createElement("div");
        const name = document.createElement("strong");
        name.textContent = tk.name;
        const pref = document.createElement("span");
        pref.className = "token-prefix";
        pref.textContent = tk.prefix;
        titleLine.append(name, pref);
        const sub = document.createElement("p");
        sub.className = "muted hint";
        const createdStr = new Date(tk.created_at * 1000).toLocaleDateString();
        const usedStr = tk.last_used_at > 0 ? `Last used ${new Date(tk.last_used_at * 1000).toLocaleString()}` : "Never used";
        sub.textContent = `Created ${createdStr} · ${usedStr}`;
        left.append(titleLine, sub);
        const rev = document.createElement("button");
        rev.type = "button";
        rev.className = "btn sm ghost danger";
        rev.textContent = "Revoke";
        rev.onclick = async () => {
          const rr = await fetch(`/vault/tokens/${tk.id}/revoke`, { method: "POST", headers: XHR });
          if (rr.ok) {
            notify("API key revoked");
            loadVaultStatus();
          }
        };
        li.append(left, rev);
        tkList.append(li);
      }
      tkSec.append(tkList);
    }
    box.append(tkSec);

    // Headless CLI Quick Reference
    const cliSec = document.createElement("div");
    cliSec.className = "vault-sec";
    const cliH3 = document.createElement("h3");
    cliH3.textContent = "Headless CLI Push (curl / stash -push)";
    const cliPre = document.createElement("pre");
    cliPre.className = "code";
    cliPre.textContent =
      `# Export a generated CLI API key and push from any terminal:\n` +
      `export STASH_API_TOKEN="stsh_..."\n` +
      `cat ~/.kube/config | curl -sS -H "Authorization: Bearer $STASH_API_TOKEN" \\\n` +
      `  -F type=secret -F title="kubeconfig" -F tags="k8s,ops" -F ttl=24h \\\n` +
      `  -F "body=<-" ${data.base_url}/items\n\n` +
      `# Or with the stash binary:\n` +
      `stash -push -url ${data.base_url} -tags "ops" ./archive.tar.gz`;
    cliSec.append(cliH3, cliPre);
    enhanceCodeFences(cliSec);
    box.append(cliSec);
  }

  if ($("#openVault")) {
    $("#openVault").addEventListener("click", () => {
      openModal(vaultModal);
      loadVaultStatus();
    });
  }

  // ---- Feed Delegated Clicks ----
  $("#feed").addEventListener("click", async (e) => {
    // Compact mode: collapsed cards show only title; clicking title (or collapsed card) toggles full card
    if (document.body.classList.contains("compact")) {
      const card = e.target.closest(".card.item");
      if (card) {
        const isOpen = card.classList.contains("compact-open");
        if (!isOpen) {
          card.classList.add("compact-open");
          return;
        }
        if (e.target.closest(".title") && !card.querySelector(".edit-form")) {
          card.classList.remove("compact-open");
          return;
        }
      }
    }

    // Lightbox trigger
    const lbLink = e.target.closest(".thumb a[data-lightbox]");
    if (lbLink && !e.ctrlKey && !e.metaKey && !e.shiftKey) {
      e.preventDefault();
      const allLinks = $$("#feed .thumb a[data-lightbox]");
      lbItems = allLinks.map((a) => ({
        href: a.getAttribute("href"),
        title: a.dataset.title || "Image",
        download: a.dataset.download || a.getAttribute("href"),
        size: a.dataset.size || "",
      }));
      showLightboxAt(Math.max(0, allLinks.indexOf(lbLink)));
      return;
    }

    // Burn-on-read file download refresh
    const burnDl = e.target.closest("a[data-burn-dl='1']");
    if (burnDl) {
      notify("Downloading & burning item…");
      setTimeout(refresh, 1200);
      return;
    }

    // Pagination
    const pager = e.target.closest(".pager a[data-page]");
    if (pager) {
      e.preventDefault();
      state.page = Math.max(1, parseInt(pager.dataset.page, 10) || 1);
      refresh();
      window.scrollTo({ top: 0, behavior: "smooth" });
      return;
    }

    // Reveal secret or burn-after-read text
    const reveal = e.target.closest(".reveal");
    if (reveal) {
      const card = reveal.closest(".item");
      const isBurn = card.dataset.burn === "1";
      const pre = card.querySelector(".secret-val");
      const masked = pre.dataset.masked === "1";

      if (isBurn) {
        if (!masked) return;
        const raw = await fetchRaw(card, true);
        if (raw === null) {
          notify("Item already burned or unavailable");
          refresh();
          return;
        }
        pre.textContent = raw;
        pre.hidden = false;
        pre.dataset.masked = "0";
        rawCache.set(card, raw);
        card.dataset.burn = "0"; // prevent second server burn call when copying
        const notice = card.querySelector(".burn-notice");
        if (notice) {
          notice.textContent = "🔥 Burned from server storage — copy now before leaving this page.";
        }
        reveal.disabled = true;
        notify("Revealed & permanently burned from vault");
        return;
      }

      if (masked) {
        const raw = await fetchRaw(card, false);
        if (raw === null) return;
        pre.textContent = raw;
        pre.dataset.masked = "0";
        reveal.innerHTML = ICO.eyeOff;
        reveal.title = reveal.ariaLabel = "Hide";
        reveal.classList.add("on");
        startSecretAutoMask(card, pre, reveal);
      } else {
        maskSecretElement(card, pre, reveal);
      }
      return;
    }

    // Copy
    const copy = e.target.closest(".copy");
    if (copy) {
      let text;
      let burnedNow = false;
      if (copy.dataset.src) {
        const r = await fetch(copy.dataset.src, { headers: XHR });
        if (r.status === 401) {
          location.href = "/login";
          return;
        }
        if (!r.ok) {
          notify("Failed to copy");
          return;
        }
        text = await r.text();
      } else {
        const card = copy.closest(".item");
        const isBurn = card.dataset.burn === "1";
        text = await fetchRaw(card, isBurn);
        if (text === null) {
          notify("Item unavailable");
          if (isBurn) refresh();
          return;
        }
        burnedNow = isBurn;
      }
      await copyText(text);
      copy.innerHTML = ICO.check;
      copy.title = "Copied";
      copy.classList.add("copied");
      if (burnedNow) {
        notify("Copied to clipboard & burned from vault");
        setTimeout(refresh, 450);
      } else {
        notify("Copied to clipboard");
        setTimeout(() => {
          copy.innerHTML = ICO.copy;
          copy.title = copy.dataset.src ? "Copy text" : "Copy";
          copy.classList.remove("copied");
        }, 1500);
      }
      return;
    }

    // QR Code modal
    const qrBtn = e.target.closest(".qr-btn");
    if (qrBtn) {
      openQRModal(qrBtn.closest(".item"), qrBtn);
      return;
    }

    // Share modal
    const shareBtn = e.target.closest(".share-btn");
    if (shareBtn) {
      openShareModal(shareBtn);
      return;
    }

    // Pin toggle
    const pin = e.target.closest(".pin");
    if (pin) {
      const wasPinned = pin.classList.contains("on");
      const r = await fetch(`/items/${pin.dataset.id}/pin`, { method: "POST", headers: XHR });
      if (r.status === 401) {
        location.href = "/login";
        return;
      }
      if (r.ok || r.status === 204) {
        notify(wasPinned ? "Unpinned" : "Pinned to top");
        refresh();
      }
      return;
    }

    // Cleaner Inline Edit
    const edit = e.target.closest(".edit");
    if (edit) {
      const card = edit.closest(".item");
      if (card.querySelector(".edit-form")) return;
      let initialBody = "";
      if (edit.dataset.type !== "file") {
        const raw = await fetchRaw(card, false);
        if (raw === null) return;
        initialBody = raw;
      }
      const itemBody = card.querySelector(".item-body");
      const actions = card.querySelector(".actions");
      if (itemBody) itemBody.hidden = true;
      actions.hidden = true;

      const form = document.createElement("form");
      form.className = "edit-form";

      const tIn = document.createElement("input");
      tIn.name = "title";
      tIn.maxLength = 200;
      tIn.placeholder = "Title (optional)";
      tIn.value = edit.dataset.title || "";
      form.append(tIn);

      let bIn = null;
      if (edit.dataset.type !== "file") {
        bIn = document.createElement("textarea");
        bIn.name = "body";
        bIn.rows = 6;
        bIn.required = true;
        bIn.value = initialBody;
        enableCodeTextarea(bIn);

        if (edit.dataset.type === "note") {
          const modeBar = document.createElement("div");
          modeBar.className = "md-mode-bar";
          const wBtn = document.createElement("button");
          wBtn.type = "button";
          wBtn.className = "md-tab on";
          wBtn.textContent = "Write";
          const pBtn = document.createElement("button");
          pBtn.type = "button";
          pBtn.className = "md-tab";
          pBtn.textContent = "Preview";
          const prevBox = document.createElement("div");
          prevBox.className = "note md md-preview-box";
          prevBox.hidden = true;
          wBtn.onclick = () => {
            wBtn.classList.add("on");
            pBtn.classList.remove("on");
            prevBox.hidden = true;
            bIn.hidden = false;
            bIn.focus();
          };
          pBtn.onclick = () => {
            pBtn.classList.add("on");
            wBtn.classList.remove("on");
            bIn.hidden = true;
            prevBox.hidden = false;
            renderServerMarkdown(bIn.value, prevBox);
          };
          modeBar.append(wBtn, pBtn);
          form.append(modeBar, bIn, prevBox);
        } else {
          form.append(bIn);
        }
      }

      const metaRow = document.createElement("div");
      metaRow.className = "two-col";
      const tagsIn = document.createElement("input");
      tagsIn.name = "tags";
      tagsIn.maxLength = 200;
      tagsIn.placeholder = "Tags (comma-separated)";
      tagsIn.value = edit.dataset.tags || "";
      const ttlIn = document.createElement("select");
      ttlIn.name = "ttl";
      [
        ["keep", "⏳ Keep current expiry"],
        ["clear", "⏳ Never expire (clear TTL)"],
        ["15m", "⏳ Expire in 15 min"],
        ["1h", "⏳ Expire in 1 hour"],
        ["24h", "⏳ Expire in 24 hours"],
        ["7d", "⏳ Expire in 7 days"],
      ].forEach(([val, label]) => {
        const opt = document.createElement("option");
        opt.value = val;
        opt.textContent = label;
        ttlIn.append(opt);
      });
      metaRow.append(tagsIn, ttlIn);
      form.append(metaRow);

      const err = document.createElement("p");
      err.className = "error";
      err.hidden = true;

      const bar = document.createElement("div");
      bar.className = "actions";
      const save = document.createElement("button");
      save.type = "submit";
      save.className = "btn sm primary";
      save.textContent = "Save changes";
      const cancel = document.createElement("button");
      cancel.type = "button";
      cancel.className = "btn sm ghost cancel-edit";
      cancel.textContent = "Cancel";
      cancel.onclick = () => {
        form.remove();
        if (itemBody) itemBody.hidden = false;
        actions.hidden = false;
      };
      bar.append(save, cancel);
      form.append(err, bar);

      form.onsubmit = async (ev) => {
        ev.preventDefault();
        err.hidden = true;
        save.disabled = true;
        const body = new URLSearchParams();
        body.set("title", tIn.value);
        body.set("tags", tagsIn.value);
        body.set("ttl", ttlIn.value);
        if (bIn) body.set("body", bIn.value);
        const r = await fetch(`/items/${edit.dataset.id}/edit`, { method: "POST", headers: XHR, body });
        save.disabled = false;
        if (r.status === 401) {
          location.href = "/login";
          return;
        }
        if (!r.ok) {
          err.textContent = (await r.text()).trim() || "Failed to update";
          err.hidden = false;
          return;
        }
        rawCache.delete(card);
        notify("Updated");
        refresh();
      };

      card.append(form);
      if (bIn) {
        autoGrow(bIn);
        bIn.focus();
      } else {
        tIn.focus();
      }
      return;
    }

    // Two-step Delete (no native window.confirm)
    const del = e.target.closest(".del");
    if (del) {
      if (!del.classList.contains("confirming")) {
        armDeleteBtn(del);
        return;
      }
      del.disabled = true;
      const r = await fetch(`/items/${del.dataset.id}/delete`, { method: "POST", headers: XHR });
      if (r.status === 401) {
        location.href = "/login";
        return;
      }
      if (r.ok || r.status === 204) {
        notify("Deleted");
        refresh();
      } else {
        del.disabled = false;
        resetDeleteBtn(del);
      }
    }
  });

  // ---- Lazy Details Toggles: Text Preview, Inline PDF, and Zip Archive Browser ----
  $("#feed").addEventListener(
    "toggle",
    async (e) => {
      const det = e.target;
      if (!det.matches || !det.open || det.dataset.loaded) return;

      if (det.matches("details.text-prev")) {
        const pre = det.querySelector("pre");
        try {
          const r = await fetch(det.dataset.src, { headers: XHR });
          if (r.status === 401) {
            location.href = "/login";
            return;
          }
          if (!r.ok) {
            pre.textContent = "Preview unavailable.";
            return;
          }
          const txt = await r.text();
          pre.textContent = txt.length > 65536 ? txt.slice(0, 65536) + "\n… (truncated)" : txt;
          det.dataset.loaded = "1";
        } catch {
          pre.textContent = "Failed to load preview.";
        }
        return;
      }

      if (det.matches("details.pdf-prev")) {
        const box = det.querySelector(".pdf-box");
        const frame = document.createElement("iframe");
        frame.className = "pdf-frame";
        frame.src = det.dataset.src;
        frame.title = "PDF Preview";
        box.textContent = "";
        box.append(frame);
        det.dataset.loaded = "1";
        return;
      }

      if (det.matches("details.zip-prev")) {
        const box = det.querySelector(".zip-box");
        const itemId = det.dataset.id;
        try {
          const r = await fetch(`/items/${itemId}/zip`, { headers: XHR });
          if (r.status === 401) {
            location.href = "/login";
            return;
          }
          if (!r.ok) {
            box.textContent = "Archive listing unavailable.";
            return;
          }
          const data = await r.json();
          box.textContent = "";
          const entries = data.entries || [];
          if (!entries.length) {
            box.textContent = "Archive is empty.";
          } else {
            const ul = document.createElement("ul");
            ul.className = "zip-list";
            for (const en of entries) {
              const li = document.createElement("li");
              li.className = "zip-row";
              const name = document.createElement("span");
              name.className = "zip-name";
              name.textContent = (en.is_dir ? "📁 " : "📄 ") + en.name;
              const meta = document.createElement("span");
              meta.className = "zip-meta";
              if (!en.is_dir) {
                const sz = document.createElement("span");
                sz.textContent = fmtSize(en.size);
                const dl = document.createElement("a");
                dl.className = "zip-dl";
                dl.href = `/items/${itemId}/zip/entry?name=${encodeURIComponent(en.name)}`;
                dl.textContent = "Download";
                meta.append(sz, dl);
              }
              li.append(name, meta);
              ul.append(li);
            }
            box.append(ul);
            if (data.truncated) {
              const note = document.createElement("p");
              note.className = "muted hint";
              note.textContent = "Showing first 500 entries.";
              box.append(note);
            }
          }
          det.dataset.loaded = "1";
        } catch {
          box.textContent = "Failed to inspect archive.";
        }
      }
    },
    true
  );

  // ---- Global Keyboard Shortcuts ----
  document.addEventListener("keydown", (e) => {
    // Lightbox arrow navigation
    if (lbModal && lbModal.open) {
      if (e.key === "ArrowLeft") {
        e.preventDefault();
        showLightboxAt(lbIdx - 1);
        return;
      }
      if (e.key === "ArrowRight") {
        e.preventDefault();
        showLightboxAt(lbIdx + 1);
        return;
      }
    }

    const tag = (e.target && e.target.tagName) || "";
    const inField = tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";

    if (e.key === "/" && !inField && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault();
      $("#q").focus();
      $("#q").select();
      return;
    }
    if ((e.key === "n" || e.key === "N") && !inField && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault();
      openMobileComposer();
      ($("#type").value === "file" ? $("#titleInput") : $("#body")).focus();
      return;
    }
    if (e.key === "Escape") {
      $$(".btn.del.confirming").forEach(resetDeleteBtn);
      const openEdit = $(".edit-form");
      if (openEdit) {
        const cancel = $(".cancel-edit", openEdit);
        if (cancel) cancel.click();
        return;
      }
      if (document.activeElement === $("#q")) {
        $("#q").blur();
      }
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key === "Enter" && inField) {
      const f = e.target.closest("form");
      if (f && (f.id === "add" || f.classList.contains("edit-form"))) {
        e.preventDefault();
        f.requestSubmit();
      }
    }
  });
})();
