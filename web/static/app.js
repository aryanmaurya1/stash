(() => {
  const $ = (s) => document.querySelector(s);
  const state = { type: new URLSearchParams(location.search).get("type") || "" };
  const XHR = { "X-Requested-With": "stash" };

  function url(partial) {
    const p = new URLSearchParams();
    if (state.type) p.set("type", state.type);
    const q = $("#q").value.trim();
    if (q) p.set("q", q);
    if (partial) p.set("partial", "1");
    return "/?" + p;
  }

  async function refresh() {
    const r = await fetch(url(true), { headers: XHR });
    if (r.status === 401) return (location.href = "/login");
    $("#feed").innerHTML = await r.text();
    // tabs (counts) come from the full page
    const full = await fetch(url(false), { headers: XHR });
    const doc = new DOMParser().parseFromString(await full.text(), "text/html");
    $("#tabs").innerHTML = doc.querySelector("#tabs").innerHTML;
    history.replaceState(null, "", url(false));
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
  }
  function setFiles(list) { sel = { folder: null, entries: [...list].map((f) => ({ file: f, path: f.name })) }; renderSel(); }
  function setFolder(name, entries) { sel = { folder: name, entries }; renderSel(); }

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

  let timer;
  $("#q").addEventListener("input", () => { clearTimeout(timer); timer = setTimeout(refresh, 200); });

  $("#tabs").addEventListener("click", (e) => {
    const a = e.target.closest("a.chip");
    if (!a) return;
    e.preventDefault();
    state.type = a.dataset.type;
    refresh();
  });

  $("#add").addEventListener("submit", async (e) => {
    e.preventDefault();
    const msg = $("#msg"); msg.hidden = true;
    const form = e.target, title = form.title.value, type = $("#type").value;
    const jobs = [];
    if (type === "file") {
      if (!sel.entries.length) { msg.textContent = "Choose a file or folder first."; msg.hidden = false; return; }
      if (sel.folder) {
        const fd = new FormData();
        fd.set("type", "folder"); fd.set("title", title); fd.set("name", sel.folder);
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
    refresh();
  });

  $("#feed").addEventListener("click", async (e) => {
    const copy = e.target.closest(".copy");
    if (copy) {
      const card = copy.closest(".item");
      const text = card.dataset.raw;
      try { await navigator.clipboard.writeText(text); }
      catch { const t = document.createElement("textarea"); t.value = text; document.body.append(t); t.select(); document.execCommand("copy"); t.remove(); }
      copy.textContent = "Copied ✓";
      copy.classList.add("copied");
      setTimeout(() => { copy.textContent = "Copy"; copy.classList.remove("copied"); }, 1500);
      return;
    }
    const del = e.target.closest(".del");
    if (del && confirm("Permanently delete this item?")) {
      const r = await fetch(`/items/${del.dataset.id}/delete`, { method: "POST", headers: XHR });
      if (r.ok || r.status === 204) refresh();
    }
  });
})();
