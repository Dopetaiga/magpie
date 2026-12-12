// X-SCI-TECH, #9875: with 18 servers the only Add server was below the
// fold. Both the list heading and Discover open a fresh editor, even when
// the market can't answer. Only an address result fills the editor in.
const assert = require("node:assert/strict");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");
const { server } = require("./app-pages.cjs");
const { openLibTab } = require("./reader.cjs");
const { controlClashes } = require("./control-room.cjs");
const { I18N } = require("./strings.cjs").strings();

async function open(t, browser, lang, width, count, tab = "mcp") {
  const agents = [{ id: "claude", name: "Claude Code", mcp: "/u/.claude.json" },
    { id: "codex", name: "Codex", mcp: "/u/.codex/config.toml" }];
  if (tab === "pi") agents.push({ id: "pi", name: "Pi" });
  const lib = {
    dir: "/u/.magpie/library", home: "/u", agents: count === 1 ? [] : agents,
    instructions: { sets: [], agents: [] }, skills: [], foundSkills: [], foundServers: [], projects: [],
    servers: Array.from({ length: count }, (_, i) => ({ name: "mine" + i, command: "mine", transport: "stdio", agents: [] })),
  };
  const page = await browser.newPage({ viewport: { width, height: 800 }, reducedMotion: "reduce" });
  const saves = [], errors = [];
  let release;
  const pending = new Promise((resolve) => { release = resolve; });
  t.after(async () => { release(); await page.close(); assert.deepEqual(errors, []); });
  page.setDefaultTimeout(5000);
  page.setDefaultNavigationTimeout(60000);
  page.on("pageerror", (e) => errors.push(e.message));
  await page.addInitScript((id) => localStorage.setItem("magpie.libTab", id), tab === "pi" ? "mcp" : tab);
  const serve = server(lang);
  await page.route("**/*", async (route) => {
    const req = route.request(), url = new URL(req.url());
    const json = (data) => route.fulfill({ json: data });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"${lang}",theme:"light",web:true};` });
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings: { lang, theme: "light", agentsHidden: ["codex"] } });
    if (url.pathname === "/api/library") return json(lib);
    if (url.pathname === "/api/library/native") return json([{
      agent: "claude", agentName: "Claude Code", name: "chrome@market", scope: "user",
      parts: [{ kind: "mcp", name: "chrome_mcp", detail: "stdio" }],
    }]);
    if (url.pathname === "/api/library/pi") return json({ pis: [{ id: "pi", name: "Pi" }] });
    if (url.pathname === "/api/library/market/servers") {
      const q = url.searchParams.get("q");
      if (!q) await pending;
      if (q === "offline") return route.fulfill({ status: 503, json: { error: "offline" } });
      if (q.startsWith("https://")) return json({ items: [], custom: { name: "remote", transport: "http", url: q } });
      return json({ items: [] });
    }
    if (url.pathname === "/api/library/servers/save") {
      const body = req.postDataJSON();
      saves.push({ method: req.method(), ...body });
      lib.servers.push(body.server);
      return json({ ...lib, result: { changed: body.server.agents } });
    }
    return serve(route);
  });
  await page.goto("http://magpie.test/?view=library");
  if (tab === "pi") await openLibTab(page, "Pi packages");
  const view = page.locator("#view-library"), head = view.locator(".lib-serverhead");
  const market = view.locator(`.mk[data-market="${tab === "plugins" ? "claude" : tab}"]`);
  await market.locator("input").waitFor();
  // The native reply redraws the whole tab. Wait for its row before
  // measuring controls or tabbing between them, with Discover still loading.
  if (tab === "mcp" && lib.agents.length) await view.locator(".lib-nativebox").waitFor();
  return { page, view, head, market, saves, release };
}

async function checkBar(bar) {
  const { crossed, covered } = await bar.evaluate(controlClashes);
  assert.deepEqual({ crossed, covered }, { crossed: [], covered: [] });
  assert.ok(await bar.evaluate((e) => {
    const view = e.closest(".view"), box = e.getBoundingClientRect();
    return document.documentElement.scrollWidth <= innerWidth && view.scrollWidth <= view.clientWidth + 1 &&
      box.left >= 0 && box.right <= innerWidth && box.top >= 0 && box.bottom <= innerHeight &&
      [...e.querySelectorAll("button, input")].every((b) => {
        const r = b.getBoundingClientRect();
        return r.width && r.left >= box.left && r.right <= box.right && r.top >= box.top && r.bottom <= box.bottom &&
          b.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
      });
  }), "all controls in view and reachable, no sideways scroll");
}

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  test(engine + ": add an MCP server without going to the foot of the list", async (t) => {
    const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: process.env.PLAYWRIGHT_CHANNEL || "chromium" }));
    t.after(() => browser.close());
    const tab = engine === "webkit" ? "Alt+Tab" : "Tab";
    for (const lang of ["en", "zh", "zh-TW", "ja", "de"]) for (const width of [1100, 390, 320]) {
      if (width === 320 && lang !== "en" && lang !== "de") continue;
      await t.test(`${lang} ${width}px`, async (t) => {
        const { page, view, head, market, saves, release } = await open(t, browser, lang, width, 18);
        const w = (key) => I18N[lang]?.[key] || key;
        if (lang !== "en") assert.ok(I18N[lang]["＋ Add one yourself"]);
        const button = (box, key) => box.getByRole("button", { name: w(key), exact: true });
        const add = button(head, "＋ Add server"), find = market.locator(".mk-find");
        const manual = button(find, "＋ Add one yourself"), search = find.locator("input");
        const ed = page.locator("#modal .lib-editor"), name = ed.locator(`input[placeholder="${w("e.g. github")}"]`);
        const blank = async () => {
          await page.waitForFunction(() => document.activeElement?.matches("#modal .lib-editor input"));
          assert.equal(await name.inputValue(), "");
          assert.equal(await ed.locator(".lib-cmd").inputValue(), "");
          assert.deepEqual(await ed.locator(".lib-ag.on[data-agent]").evaluateAll((xs) => xs.map((x) => x.dataset.agent)), ["claude"]);
          await button(ed, "JSON").click();
          assert.deepEqual(JSON.parse(await ed.locator(".lib-json").inputValue()), { mcpServers: { "": { type: "stdio", command: "", args: [], env: {} } } });
          await button(ed, "Form").click();
        };
        const cancel = async (dirty = false) => {
          await button(ed, "Cancel").click();
          if (dirty) await button(page.getByRole("alertdialog"), "Discard").click();
          await ed.waitFor({ state: "detached" });
          assert.deepEqual(saves, []);
        };

        // Measure before any click or focus that could bring the button into view.
        assert.equal(await view.locator(".lib-server").count(), 18);
        assert.equal(await add.count(), 1, "Add server in the populated library heading");
        assert.equal(await view.evaluate((v) => v.scrollTop), 0);
        await checkBar(head);
        assert.ok((await add.boundingBox()).y < (await view.locator(".lib-server").first().boundingBox()).y);
        assert.equal(await button(view.locator(".after-list"), "＋ Add server").count(), 1);
        await head.locator(".sortby button").first().focus();
        await page.keyboard.press("Shift+" + tab);
        assert.ok(await add.evaluate((b) => b === document.activeElement));
        await page.keyboard.press("Enter");
        await blank();
        await name.fill("draft");
        await cancel(true);
        await add.click();
        await blank();
        await cancel();

        await view.locator(".lib-discover").click();
        await market.locator(".mk-skel").first().waitFor();
        await checkBar(find);
        assert.ok(await search.evaluate((e) => e.clientWidth >= 6 * parseFloat(getComputedStyle(e).fontSize)),
          "the search field keeps at least 6em beside the localized Add button");
        await manual.click();
        await blank();
        await name.fill("draft");
        release();
        await market.locator(".mk-msg").waitFor();
        assert.equal(await name.inputValue(), "draft", "market results leave the open draft alone");
        await cancel(true);
        await search.focus();
        await page.keyboard.press(tab);
        assert.ok(await manual.evaluate((b) => b === document.activeElement));
        await page.keyboard.press("Enter");
        await cancel();

        const query = async (q) => { await search.fill(q); await search.press("Enter"); };
        await query("offline");
        await market.locator(".mk-msg.err").waitFor();
        await manual.click();
        await cancel();
        const url = "https://remote.test/mcp";
        await query(url);
        await market.locator(".mk-custom button").click();
        assert.equal(await name.inputValue(), "remote");
        assert.equal(await ed.locator("input.mono").first().inputValue(), url);
        await cancel();
        await manual.click();
        await blank();
        await name.fill("docs");
        await ed.locator(".lib-cmd").fill("docs-mcp --local");
        await button(ed, "Add").click();
        await ed.waitFor({ state: "detached" });
        assert.equal(saves.length, 1);
        const { method, old, server: s } = saves[0];
        assert.deepEqual([method, old, s.name, s.transport, s.command, s.args, s.agents], ["POST", "", "docs", "stdio", "docs-mcp", ["--local"], ["claude"]]);
      });
    }
    for (const n of [0, 1]) await t.test(n ? "one server without agents" : "empty library", async (t) => {
      const { page, head, view } = await open(t, browser, "en", 390, n);
      assert.equal(await head.count(), n);
      assert.equal(await head.locator(".sortby, .lib-select, .lib-barmore").count(), 0);
      assert.equal(await view.locator(".after-list").count(), n);
      await (n ? head : view.locator(".lib-empty")).getByRole("button", { name: n ? "＋ Add server" : "＋ Add a server", exact: true }).click();
      await page.locator("#modal .lib-editor .lib-cmd").waitFor();
    });
    for (const kind of ["skills", "pi", "plugins"]) await t.test(kind + " has no MCP action", async (t) => {
      const { market } = await open(t, browser, "en", 390, 0, kind);
      assert.equal(await market.getByRole("button", { name: "＋ Add one yourself" }).count(), 0);
    });
  });
}
