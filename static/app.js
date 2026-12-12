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

  function syncForm() {
    const t = $("#type").value, isFile = t === "file";
    $("#body").hidden = isFile;
    $("#file").hidden = !isFile;
  }
  $("#type").addEventListener("change", syncForm);
  syncForm();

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
    const r = await fetch("/items", { method: "POST", body: new FormData(e.target), headers: XHR });
    if (!r.ok) { msg.textContent = (await r.text()).trim() || "Failed to save"; msg.hidden = false; return; }
    $("#body").value = ""; $("#file").value = ""; e.target.title.value = "";
    refresh();
  });

  $("#feed").addEventListener("click", async (e) => {
    const copy = e.target.closest(".copy");
    if (copy) {
      const card = copy.closest(".item");
      const text = (card.querySelector("pre.code, .note")).textContent;
      try { await navigator.clipboard.writeText(text); }
      catch { const t = document.createElement("textarea"); t.value = text; document.body.append(t); t.select(); document.execCommand("copy"); t.remove(); }
      copy.textContent = "Copied ✓";
      setTimeout(() => (copy.textContent = "Copy"), 1500);
      return;
    }
    const del = e.target.closest(".del");
    if (del && confirm("Permanently delete this item?")) {
      const r = await fetch(`/items/${del.dataset.id}/delete`, { method: "POST", headers: XHR });
      if (r.ok || r.status === 204) refresh();
    }
  });
})();
