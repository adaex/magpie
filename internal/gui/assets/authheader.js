// A third-party Anthropic or Gemini API's Key header row in the provider
// editor's Advanced › Connection (Aloha on Discord; #9234). A third-party
// Anthropic API defaults to sending both x-api-key and Authorization: Bearer
// and can narrow to one; a third-party Gemini API defaults to x-goog-api-key
// and can switch to Authorization: Bearer. app.js imports this when the editor
// draws the row, so it weighs nothing on the core.
window.authHeaderRow = function ({ p, draft, custom, at, addressOf, show }) {
  const hostnameOf = (u) => {
    try { return new URL(/^[a-z]+:\/\//i.test(u) ? u : "https://" + u).hostname.toLowerCase(); }
    catch { return ""; }
  };
  const isCloud = (h) => h.endsWith(".azure.com") || /^bedrock-runtime\..*\.amazonaws\.com$/.test(h) || /^bedrock-mantle\..*\.api\.aws$/.test(h);
  const antAuth = () => {
    if (p && !custom) return !!p.bothAuth;
    const a = addressOf("anthropic").trim();
    if (!a) return false;
    const h = hostnameOf(a);
    return !h || (!h.endsWith("anthropic.com") && !isCloud(h));
  };
  const gemAuth = () => {
    if (p && !custom) return !!p.geminiAuth;
    const g = addressOf("gemini").trim();
    if (!g) return false;
    const h = hostnameOf(g);
    return !h || (h !== "googleapis.com" && !h.endsWith(".googleapis.com") && !isCloud(h));
  };
  const antHint = t("Which header the API key goes in on the Anthropic API. Most services take both; pick one for a service that refuses the two together. magpie also switches to one by itself when a service says so.");
  const gemHint = t("Which header the API key goes in on the Gemini API. Default is x-goog-api-key; pick Authorization: Bearer for relays that require it.");
  const bothHint = t("Which header the API key goes in on the Anthropic API (Authorization: Bearer also applies to the Gemini API). Most services take both; pick one for a service that refuses the two together. magpie also switches to one by itself when a service says so.");

  const seg = segs([["", t("Both")], ["x-api-key", "x-api-key"], ["bearer", "Authorization: Bearer"]], draft.authHeader || "", (v) => { draft.authHeader = v; });
  seg.classList.add("auth-header");
  const row = field(t("Key header"), seg, antHint);
  const opts = seg.querySelectorAll(".opt");
  const hint = row[1].querySelector(".hint.expl");
  const update = () => {
    const a = antAuth(), g = gemAuth(), on = a || g;
    for (const e of row) e.style.display = on ? "" : "none";
    if (!on) return;
    opts[0].textContent = a ? t("Both") : "x-goog-api-key";
    opts[1].style.display = a ? "" : "none";
    const cur = a ? (draft.authHeader || "") : (draft.authHeader === "bearer" ? "bearer" : "");
    for (const b of opts) {
      const picked = b.dataset.seg === cur;
      b.classList.toggle("on", picked);
      b.setAttribute("aria-pressed", String(picked));
    }
    hint.textContent = a ? (g ? bothHint : antHint) : gemHint;
    thumbRefit(seg);
  };
  at.replaceWith(...row);
  show(update);
  return (body) => {
    const a = antAuth(), g = gemAuth();
    if (a) body.authHeader = draft.authHeader || "";
    else if (g) body.authHeader = draft.authHeader === "bearer" ? "bearer" : "";
  };
};
