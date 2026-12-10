// Run with Node's test runner and Playwright on the module path; see README.md.
// Routing groups support custom icons and automatic maker icon matching across
// the live Routing stage (including nested subgroups and DOM reuse when a
// group's icon changes between traces), the Groups list, and the group editor.
// Every language, Chromium and WebKit, wide and narrow. No backend; the API is
// faked here.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");

const assets = path.resolve(__dirname, "../assets");
const iso = (s = 0) => new Date(Date.now() - s * 1e3).toISOString();

const W = {
  en: { icon: "Icon", builtin: "Built-in icons", automatic: "Automatic", save: "Save" },
  zh: { icon: "图标", builtin: "内置图标", automatic: "自动", save: "保存" },
  "zh-TW": { icon: "圖示", builtin: "內建圖示", automatic: "自動", save: "儲存" },
  ja: { icon: "アイコン", builtin: "組み込みアイコン", automatic: "自動", save: "保存" },
  de: { icon: "Symbol", builtin: "Integrierte Symbole", automatic: "Automatisch", save: "Speichern" },
};

const ra = { id: "relay-a", provider: "relay-a", name: "Relay A", kind: "provider", model: "gemini-2.5-pro", routing: "", via: ["sub-auto"] };
const rb = { id: "relay-b", provider: "relay-b", name: "Relay B", kind: "provider", model: "claude-sonnet-4-5", routing: "" };
const live = (w) => [{ id: w.id, model: w.model, start: iso(1), done: false }];
const route = (id, agent, model, provider, order, group) => ({ id, seq: id, time: iso(2), agent, model, provider, order, tries: live(order[0]), done: false, group });

function makeGroups() {
  return [
    {
      id: "gemini-pool", ref: "group/gemini-pool", name: "Gemini Pool", icon: "", autoIcon: "gemini-color", resolvedIcon: "gemini-color",
      members: ["relay-a/gemini-2.5-pro", "relay-b/gemini-2.5-flash"], ready: true, routing: "order", affinity: "",
      memberInfo: [
        { id: "relay-a/gemini-2.5-pro", provider: "relay-a", name: "Relay A", icon: "openai", model: "gemini-2.5-pro", ready: true, on: 1 },
        { id: "relay-b/gemini-2.5-flash", provider: "relay-b", name: "Relay B", icon: "deepseek-color", model: "gemini-2.5-flash", ready: true, on: 1 },
      ],
      holds: [], offers: [], shared: [], patterns: [],
    },
    {
      id: "mixed-pool", ref: "group/mixed-pool", name: "Mixed Pool", icon: "", autoIcon: "", resolvedIcon: "",
      members: ["relay-a/gemini-2.5-pro", "relay-b/claude-sonnet-4-5"], ready: true, routing: "order", affinity: "",
      memberInfo: [
        { id: "relay-a/gemini-2.5-pro", provider: "relay-a", name: "Relay A", icon: "openai", model: "gemini-2.5-pro", ready: true, on: 1 },
        { id: "relay-b/claude-sonnet-4-5", provider: "relay-b", name: "Relay B", icon: "deepseek-color", model: "claude-sonnet-4-5", ready: true, on: 1 },
      ],
      holds: [], offers: [], shared: [], patterns: [],
    },
  ];
}

function serve(lang, state) {
  return async (request) => {
    const req = request.request();
    const url = new URL(req.url());
    const json = (data) => request.fulfill({ json: data });
    if (url.pathname === "/boot.js") return request.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"${lang}",theme:"light",web:true};` });
    if (url.pathname === "/wails/runtime.js") return request.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") {
      return json({
        agents: [["codex", "Codex"], ["claude", "Claude Code"]].map(([id, name]) => ({ id, name, path: `/test/${id}.json`, fields: [] })),
        profiles: [], settings: { lang, theme: "light" },
      });
    }
    if (url.pathname === "/api/gateway/trace") {
      if (url.searchParams.get("wait")) {
        if (state.feed.queued.length) return json(state.feed.queued.shift());
        state.feed.pending.push(request);
        return;
      }
      return json({ mine: true, now: iso(), seq: 1, totals: { requests: 1, rerouted: 0, errors: 0 }, routes: state.initialRoutes });
    }
    if (url.pathname === "/api/gateway/history") return json({ cut: false, days: [], routes: [] });
    if (url.pathname === "/api/groups/save") {
      const body = req.postDataJSON();
      state.saved.push(body);
      const g = state.groups.find((x) => x.id === (body.from || body.id));
      if (g) {
        g.icon = body.icon || "";
        g.resolvedIcon = g.icon || g.autoIcon || "";
      }
      return json({ groups: state.groups, pools: [], models: [], deciders: [], drawers: [] });
    }
    if (url.pathname === "/api/groups") return json({ groups: state.groups, pools: [], models: [], deciders: [], drawers: [] });
    if (url.pathname === "/api/providers") return json({ providers: [], presets: [{ id: "google", icon: "gemini-color" }, { id: "anthropic", icon: "claude-color" }], excluded: [], gateway: { running: true, window: true } });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    const body = await fs.readFile(file).catch(() => null);
    if (!body) return request.fulfill({ status: 404, body: "" });
    await request.fulfill({ body, contentType });
  };
}

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  for (const lang of ["en", "zh", "zh-TW", "ja", "de"]) {
    for (const width of [1100, 420]) {
      test(`${engine} ${lang} ${width}px: live routing stage shows group and subgroup icons and updates on DOM reuse`, async (t) => {
        const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
        t.after(() => browser.close());
        const page = await browser.newPage({ viewport: { width, height: 900 }, reducedMotion: "reduce" });
        page.setDefaultTimeout(6000);
        page.setDefaultNavigationTimeout(60000);
        const errors = [];
        page.on("pageerror", (e) => errors.push(e.message));

        const g1 = (icon, subIcon) => ({
          id: "gemini-pool", ref: "group/gemini-pool", name: "Gemini Pool", icon, routing: "order",
          members: ["relay-a/gemini-2.5-pro"],
          subs: [{ id: "sub-auto", ref: "group/sub-auto", name: "Sub Auto", icon: subIcon, routing: "order", in: "gemini-pool" }],
        });
        const g2 = (icon) => ({
          id: "mixed-pool", ref: "group/mixed-pool", name: "Mixed Pool", icon, routing: "order",
          members: ["relay-b/claude-sonnet-4-5"],
        });
        const state = {
          groups: makeGroups(),
          saved: [],
          feed: { pending: [], queued: [], seq: 1 },
          initialRoutes: [
            route(1, "codex", "group/gemini-pool", "relay-a", [ra], g1("gemini-color", "doubao-color")),
            route(2, "claude", "group/mixed-pool", "relay-b", [rb], g2("")),
          ],
        };
        const send = (...routes) => {
          const d = { mine: true, now: iso(), seq: ++state.feed.seq, totals: { requests: state.feed.seq }, routes };
          const r = state.feed.pending.shift();
          if (r) r.fulfill({ json: d }); else state.feed.queued.push(d);
        };
        await page.route("**/*", serve(lang, state));
        await page.goto("http://magpie.test/?view=routing");
        await page.waitForFunction(() => document.querySelectorAll(".rt-accts > li.rt-sub").length === 3);

        const heads = () => page.locator(".rt-accts > li.rt-sub").evaluateAll((lis) => lis.map((li) => ({
          name: li.querySelector("b")?.textContent || "",
          icon: li.firstElementChild?.classList.contains("ic") ? li.firstElementChild.dataset.icon : "FAN",
        })));

        assert.deepEqual(await heads(), [
          { name: "Gemini Pool", icon: "gemini-color" },
          { name: "Sub Auto", icon: "doubao-color" },
          { name: "Mixed Pool", icon: "FAN" },
        ]);

        // Subsequent traces reuse the exact same subNode DOM nodes: verify icon slots swap cleanly both ways
        send(
          route(3, "codex", "group/gemini-pool", "relay-a", [ra], g1("", "claude-color")),
          route(4, "claude", "group/mixed-pool", "relay-b", [rb], g2("doubao-color")),
        );
        await page.waitForFunction(() => {
          const lis = [...document.querySelectorAll(".rt-accts > li.rt-sub")];
          return lis.length === 3 && lis[2].firstElementChild?.dataset?.icon === "doubao-color";
        });
        assert.deepEqual(await heads(), [
          { name: "Gemini Pool", icon: "FAN" },
          { name: "Sub Auto", icon: "claude-color" },
          { name: "Mixed Pool", icon: "doubao-color" },
        ]);
        assert.deepEqual(errors, []);
      });
    }
  }
}

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  for (const lang of ["en", "zh", "zh-TW", "ja", "de"]) {
    test(`${engine} ${lang}: group list shows resolved icon or stack and editor picks and resets group icon`, async (t) => {
      const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
      t.after(() => browser.close());
      const page = await browser.newPage({ viewport: { width: 1100, height: 900 }, reducedMotion: "reduce" });
      page.setDefaultTimeout(6000);
      page.setDefaultNavigationTimeout(60000);
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));
      const state = { groups: makeGroups(), saved: [], feed: { pending: [], queued: [], seq: 1 }, initialRoutes: [] };
      await page.route("**/*", serve(lang, state));
      await page.goto("http://magpie.test/?view=groups");
      await page.locator('.rt-group[data-id="gemini-pool"]').waitFor();

      // Auto-matched group renders single vendor logo; mixed group falls back to provider stack
      assert.equal(await page.locator('.rt-group[data-id="gemini-pool"] > .ics .ic').getAttribute("data-icon"), "gemini-color");
      assert.equal(await page.locator('.rt-group[data-id="mixed-pool"] > .ics .ic-stack').count(), 1);

      // Open editor, pick built-in icon, save, then reset back to Automatic
      await page.locator('.rt-group[data-id="gemini-pool"]').click();
      const ed = page.locator(".rt-gedit");
      await ed.waitFor();
      assert.equal(await ed.locator(".icon-now .ic").getAttribute("data-icon"), "gemini-color");
      await ed.getByRole("button", { name: W[lang].builtin, exact: true }).click();
      await ed.locator(".icon-grid button[title='claude']").click();
      assert.equal(await ed.locator(".icon-now .ic").getAttribute("data-icon"), "claude-color");
      await ed.locator("button.primary").click();
      await page.waitForFunction(() => !document.querySelector(".rt-gedit"));
      assert.equal(state.saved.at(-1).icon, "claude-color");

      // Re-open editor and reset to Automatic
      await page.locator('.rt-group[data-id="gemini-pool"]').click();
      await ed.waitFor();
      await ed.getByRole("button", { name: W[lang].automatic, exact: true }).click();
      assert.equal(await ed.locator(".icon-now .ic").getAttribute("data-icon"), "gemini-color");
      await ed.locator("button.primary").click();
      await page.waitForFunction(() => !document.querySelector(".rt-gedit"));
      assert.equal(state.saved.at(-1).icon, "");
      assert.deepEqual(errors, []);
    });
  }
}
