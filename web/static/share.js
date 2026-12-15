(() => {
  const btn = document.getElementById("copyShared");
  const src = document.getElementById("sharedPlain");
  if (!btn || !src) return;
  btn.addEventListener("click", async () => {
    const text = src.value;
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
    const orig = btn.textContent;
    btn.textContent = "Copied!";
    btn.classList.add("copied");
    setTimeout(() => {
      btn.textContent = orig;
      btn.classList.remove("copied");
    }, 1600);
  });
})();
