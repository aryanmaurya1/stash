(() => {
  const $ = (s) => document.querySelector(s);
  const qs = new URLSearchParams(location.search);
  const state = { type: qs.get("type") || "", page: Math.max(1, parseInt(qs.get("page") || "1", 10) || 1) };
  const XHR = { "X-Requested-With": "stash" };

  function url(partial) {
    const p = new URLSearchParams();
    if (state.type) p.set("type", state.type);
    const q = $("#q").value.trim();
    if (q) p.set("q", q);
    if (state.page > 1 && partial !== "tabs") p.set("page", String(state.page));
    if (partial) p.set("partial", String(partial));
    const s = p.toString();
    return s ? "/?" + s : "/";
  }

  async function refresh() {
    const [r, tabs] = await Promise.all([
      fetch(url("1"), { headers: XHR }),
      fetch(url("tabs"), { headers: XHR }),
    ]);
    if (r.status === 401 || tabs.status === 401) return (location.href = "/login");
    $("#feed").innerHTML = await r.text();
    if (tabs.ok) $("#tabs").innerHTML = await tabs.text();
    history.replaceState(null, "", url(false));
  }

  async function fetchRaw(card) {
    if (card.dataset.raw !== undefined) return card.dataset.raw;
    const r = await fetch(`/items/${card.dataset.id}/body`, { headers: XHR });
    if (r.status === 401) { location.href = "/login"; return null; }
    if (!r.ok) return null;
    return await r.text();
  }

  // ---- file / folder selection ----
  // sel = { folder: "name" | null, entries: [{file, path}] }
  let sel = { folder: null, entries: [] };
  const fmt = (n) => (n < 1024 ? n + " B" : n < 1048576 ? (n / 1024).toFixed(1) + " KB" : (n / 1048576).toFixed(1) + " MB");

  function renderSel() {
    const ul = $("#sel"); ul.textContent = "";
    const n = sel.entries.length, total = sel.entries.reduce((s, e) => s + e.file.size, 0);
    if (n) {
      const li = document.createElement("li");
      li.textContent = sel.folder
        ? `📁 ${sel.folder}/ — ${n} file${n > 1 ? "s" : ""}, ${fmt(total)} (uploaded as ${sel.folder}.zip)`
        : sel.entries.slice(0, 5).map((e) => `${e.file.name} (${fmt(e.file.size)})`).join(", ") + (n > 5 ? ` … +${n - 5} more` : "");
      ul.append(li);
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
  function setFiles(list) { sel = { folder: null, entries: [...list].map((f) => ({ file: f, path: f.name })) }; renderSel(); }
  function setFolder(name, entries) { sel = { folder: name, entries }; renderSel(); }

  $("#bundle").onchange = (e) => {
    $("#bundleName").hidden = !e.target.checked;
    if (e.target.checked) $("#bundleName").focus();
  };

  $("#pickFiles").onclick = () => $("#fileInput").click();
  $("#pickFolder").onclick = () => $("#dirInput").click();
  $("#clear").onclick = () => { sel = { folder: null, entries: [] }; $("#fileInput").value = ""; $("#dirInput").value = ""; renderSel(); };
  $("#fileInput").onchange = (e) => setFiles(e.target.files);
  $("#dirInput").onchange = (e) => {
    const fs = [...e.target.files];
    if (!fs.length) return;
    setFolder(fs[0].webkitRelativePath.split("/")[0], fs.map((f) => ({ file: f, path: f.webkitRelativePath })));
  };

  // drag & drop (files or folders)
  const drop = $("#drop");
  ["dragenter", "dragover"].forEach((ev) => drop.addEventListener(ev, (e) => { e.preventDefault(); drop.classList.add("over"); }));
  ["dragleave", "drop"].forEach((ev) => drop.addEventListener(ev, (e) => { e.preventDefault(); drop.classList.remove("over"); }));
  const readAll = (reader) => new Promise((res, rej) => {
    const out = [];
    (function next() { reader.readEntries((b) => (b.length ? (out.push(...b), next()) : res(out)), rej); })();
  });
  async function walk(entry, prefix, out) {
    if (entry.isFile) {
      const file = await new Promise((res, rej) => entry.file(res, rej));
      out.push({ file, path: prefix + entry.name });
    } else if (entry.isDirectory) {
      for (const c of await readAll(entry.createReader())) await walk(c, prefix + entry.name + "/", out);
    }
  }
  drop.addEventListener("drop", async (e) => {
    const items = [...(e.dataTransfer.items || [])].map((i) => i.webkitGetAsEntry && i.webkitGetAsEntry()).filter(Boolean);
    if (items.length === 1 && items[0].isDirectory) {
      const out = []; await walk(items[0], "", out);
      setFolder(items[0].name, out);
    } else if (items.length) {
      const out = []; for (const it of items) await walk(it, "", out);
      // flatten: dropped multiple items become separate uploads (dirs flattened by name)
      setFiles(out.map((o) => o.file));
    } else setFiles(e.dataTransfer.files);
  });

  const HINTS = {
    snippet: ["Plain text · encrypted at rest", "Paste text, a command, a key…"],
    note: ["Markdown supported · encrypted at rest", "Write a Markdown note…"],
    file: ["Files & folders (zipped) · encrypted at rest", ""],
    secret: ["Masked in feed · encrypted at rest", "Paste a password, API key, token…"],
  };

  function syncForm() {
    const val = $("#type").value;
    const isFile = val === "file";
    $("#body").hidden = isFile;
    $("#drop").hidden = !isFile;
    const [hint, ph] = HINTS[val] || HINTS.snippet;
    if ($("#typeHint")) $("#typeHint").textContent = hint;
    if (ph) $("#body").placeholder = ph;
    document.querySelectorAll("#typeSeg .seg-btn").forEach((b) => {
      const on = b.dataset.val === val;
      b.classList.toggle("on", on);
      b.setAttribute("aria-selected", on ? "true" : "false");
    });
  }
  if ($("#typeSeg")) {
    $("#typeSeg").addEventListener("click", (e) => {
      const btn = e.target.closest(".seg-btn");
      if (!btn) return;
      $("#type").value = btn.dataset.val;
      syncForm();
    });
  }
  $("#type").addEventListener("change", syncForm);
  syncForm();

  function post(fd, onprog) {
    return new Promise((resolve) => {
      const x = new XMLHttpRequest();
      x.open("POST", "/items");
      x.setRequestHeader("X-Requested-With", "stash");
      x.upload.onprogress = (e) => e.lengthComputable && onprog(e.loaded / e.total);
      x.onload = () => resolve({ ok: x.status < 300, text: x.responseText });
      x.onerror = () => resolve({ ok: false, text: "Network error" });
      x.send(fd);
    });
  }

  let toastTimer;
  function notify(msg) {
    const el = $("#toast");
    if (!el) return;
    el.textContent = msg;
    el.classList.add("show");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove("show"), 2000);
  }

  document.addEventListener("keydown", (e) => {
    const tag = (e.target && e.target.tagName) || "";
    const inField = tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";
    if (e.key === "/" && !inField && !e.ctrlKey && !e.metaKey && !e.altKey) {
      e.preventDefault();
      $("#q").focus();
      return;
    }
    if (e.key === "Escape") {
      const openEdit = document.querySelector(".edit-form");
      if (openEdit) {
        const cancel = openEdit.querySelector('button[type="button"]');
        if (cancel) cancel.click();
        return;
      }
      if (document.activeElement === $("#q")) $("#q").blur();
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

  let timer;
  $("#q").addEventListener("input", () => { state.page = 1; clearTimeout(timer); timer = setTimeout(refresh, 200); });

  $("#tabs").addEventListener("click", (e) => {
    const a = e.target.closest("a.chip");
    if (!a) return;
    e.preventDefault();
    state.type = a.dataset.type;
    state.page = 1;
    refresh();
  });

  $("#add").addEventListener("submit", async (e) => {
    e.preventDefault();
    const msg = $("#msg"); msg.hidden = true;
    const form = e.target, title = form.title.value, type = $("#type").value;
    const jobs = [];
    if (type === "file") {
      if (!sel.entries.length) { msg.textContent = "Choose a file or folder first."; msg.hidden = false; return; }
      if (sel.folder || (sel.entries.length > 1 && $("#bundle").checked)) {
        const name = sel.folder || $("#bundleName").value.trim().replace(/\.zip$/i, "");
        if (!name) { msg.textContent = "Enter a bundle name."; msg.hidden = false; $("#bundleName").focus(); return; }
        const fd = new FormData();
        fd.set("type", "folder"); fd.set("title", title); fd.set("name", name);
        for (const en of sel.entries) { fd.append("paths", en.path); fd.append("files", en.file, en.file.name); }
        jobs.push(fd);
      } else {
        for (const en of sel.entries) {
          const fd = new FormData();
          fd.set("type", "file"); fd.set("title", sel.entries.length === 1 ? title : ""); fd.set("file", en.file, en.file.name);
          jobs.push(fd);
        }
      }
    } else jobs.push(new FormData(form));

    const prog = $("#prog"); prog.hidden = false; prog.value = 0;
    for (let i = 0; i < jobs.length; i++) {
      const r = await post(jobs[i], (p) => (prog.value = (i + p) / jobs.length));
      if (!r.ok) { msg.textContent = r.text.trim() || "Failed to save"; msg.hidden = false; prog.hidden = true; refresh(); return; }
    }
    prog.hidden = true;
    $("#body").value = ""; form.title.value = "";
    $("#clear").onclick();
    notify("Saved to stash");
    refresh();
  });

  const ICO = {
    eye: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z"/><circle cx="12" cy="12" r="3"/></svg>`,
    eyeOff: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19m-6.72-1.07a3 3 0 1 1-4.24-4.24"/><line x1="1" y1="1" x2="23" y2="23"/></svg>`,
    copy: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>`,
    check: `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="20 6 9 17 4 12"/></svg>`,
  };

  $("#feed").addEventListener("click", async (e) => {
    const pager = e.target.closest(".pager a[data-page]");
    if (pager) {
      e.preventDefault();
      state.page = Math.max(1, parseInt(pager.dataset.page, 10) || 1);
      refresh();
      return;
    }
    const reveal = e.target.closest(".reveal");
    if (reveal) {
      const card = reveal.closest(".item");
      const pre = card.querySelector(".secret-val");
      const masked = pre.dataset.masked === "1";
      if (masked) {
        const raw = await fetchRaw(card);
        if (raw === null) return;
        pre.textContent = raw;
      } else {
        pre.textContent = "••••••••••••••••";
      }
      pre.dataset.masked = masked ? "0" : "1";
      reveal.innerHTML = masked ? ICO.eyeOff : ICO.eye;
      reveal.title = reveal.ariaLabel = masked ? "Hide" : "Reveal";
      reveal.classList.toggle("on", masked);
      return;
    }
    const copy = e.target.closest(".copy");
    if (copy) {
      let text;
      if (copy.dataset.src) {
        const r = await fetch(copy.dataset.src, { headers: XHR });
        if (r.status === 401) return (location.href = "/login");
        if (!r.ok) { notify("Failed to copy"); return; }
        text = await r.text();
      } else {
        const card = copy.closest(".item");
        text = await fetchRaw(card);
        if (text === null) return;
      }
      try { await navigator.clipboard.writeText(text); }
      catch { const t = document.createElement("textarea"); t.value = text; document.body.append(t); t.select(); document.execCommand("copy"); t.remove(); }
      copy.innerHTML = ICO.check;
      copy.title = "Copied";
      copy.classList.add("copied");
      notify("Copied to clipboard");
      setTimeout(() => { copy.innerHTML = ICO.copy; copy.title = copy.dataset.src ? "Copy text" : "Copy"; copy.classList.remove("copied"); }, 1500);
      return;
    }
    const pin = e.target.closest(".pin");
    if (pin) {
      const wasPinned = pin.classList.contains("on");
      const r = await fetch(`/items/${pin.dataset.id}/pin`, { method: "POST", headers: XHR });
      if (r.status === 401) return (location.href = "/login");
      if (r.ok || r.status === 204) { notify(wasPinned ? "Unpinned" : "Pinned to top"); refresh(); }
      return;
    }
    const edit = e.target.closest(".edit");
    if (edit) {
      const card = edit.closest(".item");
      if (card.querySelector(".edit-form")) return;
      let initialBody = "";
      if (edit.dataset.type !== "file") {
        const raw = await fetchRaw(card);
        if (raw === null) return;
        initialBody = raw;
      }
      const actions = card.querySelector(".actions");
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
        bIn.rows = 5;
        bIn.required = true;
        bIn.value = initialBody;
        form.append(bIn);
      }
      const err = document.createElement("p");
      err.className = "error";
      err.hidden = true;
      const bar = document.createElement("div");
      bar.className = "actions";
      const save = document.createElement("button");
      save.type = "submit";
      save.className = "btn sm primary";
      save.textContent = "Save";
      const cancel = document.createElement("button");
      cancel.type = "button";
      cancel.className = "btn sm ghost";
      cancel.textContent = "Cancel";
      cancel.onclick = () => { form.remove(); actions.hidden = false; };
      bar.append(save, cancel);
      form.append(err, bar);
      form.onsubmit = async (ev) => {
        ev.preventDefault();
        err.hidden = true;
        const body = new URLSearchParams();
        body.set("title", tIn.value);
        if (bIn) body.set("body", bIn.value);
        const r = await fetch(`/items/${edit.dataset.id}/edit`, { method: "POST", headers: XHR, body });
        if (r.status === 401) return (location.href = "/login");
        if (!r.ok) { err.textContent = (await r.text()).trim() || "Failed to update"; err.hidden = false; return; }
        notify("Updated");
        refresh();
      };
      card.append(form);
      tIn.focus();
      return;
    }
    const del = e.target.closest(".del");
    if (del && confirm("Permanently delete this item?")) {
      const r = await fetch(`/items/${del.dataset.id}/delete`, { method: "POST", headers: XHR });
      if (r.status === 401) return (location.href = "/login");
      if (r.ok || r.status === 204) { notify("Deleted"); refresh(); }
    }
  });

  $("#feed").addEventListener("toggle", async (e) => {
    const det = e.target;
    if (!det.matches || !det.matches("details.text-prev") || !det.open || det.dataset.loaded) return;
    const pre = det.querySelector("pre");
    try {
      const r = await fetch(det.dataset.src, { headers: XHR });
      if (r.status === 401) return (location.href = "/login");
      if (!r.ok) { pre.textContent = "Preview unavailable."; return; }
      const txt = await r.text();
      pre.textContent = txt.length > 65536 ? txt.slice(0, 65536) + "\n… (truncated)" : txt;
      det.dataset.loaded = "1";
    } catch {
      pre.textContent = "Failed to load preview.";
    }
  }, true);
})();
