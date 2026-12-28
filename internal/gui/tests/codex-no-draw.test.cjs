// Run with Node's test runner and Playwright on the module path; see README.md.
// Codex signed in to a Free ChatGPT account has no image tool of its own
// (xiaoxiaofeihh on X: "built-in image generation is unavailable"), so
// "Codex image generation" in its sheet has nothing to steer there. The row
// says so in one line and has one button: Magpie Image on for Codex, or the
// image model's setting first while none is picked. With it on the row names
// it, and without a Free sign-in it is the picker, as before. Every
// language, Chromium and WebKit, narrow and wide; no backend, the API is
// faked here.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");
const { watchSettingsReads, agentRow, openAgentSettings, press, settled, wheelTo } = require("./reader.cjs");

const assets = path.resolve(__dirname, "../assets");
const MODEL = "relay/gpt-image-2.6-sunburst";

function server(lang, posted, over, fresh) {
  let cur = {
    theme: "light", lang, tray: "panel", currency: "usd", proxy: "", redactWords: [], trayUsageEvery: 3, vision: "", imageGen: MODEL,
    version: "0.1.400", dir: "~/.config/magpie", gateway: "http://127.0.0.1:3425", proxyNow: "none", proxySource: "none",
    visionModels: [], workbuddyCheckins: [], lanURLs: [], titleModels: [], codexNoDraw: "add",
    imageGenModels: [{ id: MODEL, name: "GPT Image 2.6 Sunburst", provider: "relay", providerName: "Relay", icon: "openai" }],
    fx: { rate: 7.2, at: new Date().toISOString(), stale: false },
    ...over,
  };
  return async (route) => {
    const req = route.request(), url = new URL(req.url());
    const json = (data) => route.fulfill({ json: data });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"${lang}",theme:"light",web:false};` });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname.startsWith("/api/") && req.method() === "POST") posted.push(url.pathname.slice(5));
    if (url.pathname === "/api/state") {
      const last = fresh && url.searchParams.has("last");
      if (fresh && !last) await fresh;
      const codex = agentRow("codex", last ? "Codex (cached)" : "Codex");
      return json({ last, agents: [codex, ...["claude", "pi", "opencode", "kimi", "goose", "crush", "droid"].map((id) => agentRow(id, id))], profiles: [], settings: { lang, theme: "light" }, fx: cur.fx });
    }
    if (url.pathname === "/api/settings/codex-draw") {
      cur = { ...cur, codexNoDraw: "on" };
      return json(cur);
    }
    if (url.pathname === "/api/settings") return json(cur);
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname === "/api/usage/quotas") return json([]);
    if (url.pathname === "/api/groups") return json({ groups: [], models: [] });
    if (url.pathname === "/api/library") {
      return json({
        dir: "/Users/me/.magpie/library", backups: "/Users/me/.magpie/backups", home: "/Users/me",
        agents: [{ id: "codex", name: "Codex", icon: "openai", mcp: "/Users/me/.codex/config.toml", skills: "/Users/me/.codex/skills" }],
        instructions: { agents: [], sets: [] }, foundServers: [], projects: [], foundSkills: [], skills: [], problems: [], servers: [],
      });
    }
    if (url.pathname === "/api/library/market") return json({ items: [], more: false });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    try {
      await route.fulfill({ body: await fs.readFile(file), contentType });
    } catch {
      await route.fulfill({ status: 404, body: "" });
    }
  };
}

// the words as i18n.js has them
const want = {
  en: ["Codex has no image tool of its own on a Free account", "Turn on Magpie Image", "Choose an image model…", "ChatGPT accounts"],
  zh: ["Free 账号的 Codex 不带生图工具", "开启 Magpie Image", "选择生图模型…", "ChatGPT 账号"],
  "zh-TW": ["Free 帳號的 Codex 不帶生圖工具", "開啟 Magpie Image", "選擇生圖模型…", "ChatGPT 帳號"],
  ja: ["Free アカウントの Codex には自前の画像生成ツールがありません", "Magpie Image をオンにする", "画像モデルを選ぶ…", "ChatGPT アカウント"],
  de: ["Mit einem Free-Konto hat Codex kein eigenes Bildwerkzeug", "Magpie Image einschalten", "Bildmodell wählen…", "ChatGPT-Konten"],
  ko: ["Free 계정의 Codex에는 자체 이미지 도구가 없습니다", "Magpie Image 켜기", "이미지 모델 선택…", "ChatGPT"],
};

async function details(t, engine, width, lang, over, fresh) {
  const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
  t.after(() => browser.close());
  const page = await (await browser.newContext({ viewport: { width, height: 620 }, reducedMotion: "reduce" })).newPage();
  page.setDefaultTimeout(5000);
  page.setDefaultNavigationTimeout(60000);
  const errors = [], posted = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/*", server(lang, posted, over, fresh));
  await watchSettingsReads(page);
  await page.goto("http://magpie.test/?view=agents");
  await openAgentSettings(page);
  const fold = page.locator('.row.agent[data-id="codex"] .own-fields');
  await fold.waitFor();
  return { page, fold, errors, posted };
}

// sheet opens Codex's sheet and its Advanced, and gives back the row
async function sheet(t, engine, width, lang, over) {
  const { page, fold, errors, posted } = await details(t, engine, width, lang, over);
  // The summary can be below the view. The page undoes an automatic scroll.
  if (!await fold.evaluate((d) => d.open)) await press(page, fold.locator("summary"));
  const row = page.locator("#codexImagesRow");
  await row.waitFor();
  await settled(page);
  await wheelTo(page, row.locator("button"), 300);
  const shot = async (name) => {
    if (!process.env.ARTIFACT_DIR) return;
    await fs.mkdir(process.env.ARTIFACT_DIR, { recursive: true });
    await page.screenshot({ path: path.join(process.env.ARTIFACT_DIR, `${engine}-${width}-${lang}-${name}.png`) });
  };
  const saved = () => posted.filter((p) => p.startsWith("settings") || p.startsWith("library/server"));
  return { page, row, errors, saved, shot };
}

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  for (const width of [420, 980]) for (const lang of Object.keys(want)) {
    test(`${engine} ${width}px ${lang}: on a Free account the row says Codex has no image tool and turns Magpie Image on`, async (t) => {
      const [line, on, , accounts] = want[lang];
      const { page, row, errors, saved, shot } = await sheet(t, engine, width, lang);
      const b = row.locator("button"), sub = row.locator(".sub");
      assert.deepEqual(await sub.allTextContents(), [line], "one line");
      assert.deepEqual(await b.allTextContents(), [on], "one button");
      assert(!(await row.textContent()).includes(accounts), "it doesn't say it draws on the ChatGPT accounts");
      assert.equal(await row.locator(".who").getAttribute("title"), null, "nor in the tooltip");
      // the line whole, in its row and clear of the button
      const r = await row.boundingBox(), l = await sub.boundingBox(), k = await b.boundingBox();
      assert(k.x >= r.x && k.x + k.width <= r.x + r.width + 1, "the button fits its row");
      assert(l.x + l.width <= k.x + 1 || l.y + l.height <= k.y + 1, "the line is clear of the button");
      const n = await row.locator(".name").boundingBox();
      assert(l.y >= n.y + n.height - 1 && Math.abs(l.x - n.x) <= 1, "the line is under the name");
      assert(await sub.evaluate((e) => e.scrollWidth <= e.clientWidth + 1), "the line isn't cut");
      await shot("free");
      assert.deepEqual(saved(), [], "nothing is turned on before the click");

      // the row gets shorter as its line goes: the page holds the button
      // where it was clicked
      const middle = () => b.evaluate((e) => { const r = e.getBoundingClientRect(); return r.top + r.height / 2; });
      const at = await middle();
      await b.click();
      await row.locator("button", { hasText: /^Magpie Image$/ }).waitFor();
      assert.deepEqual(saved(), ["settings/codex-draw"]);
      assert.equal(await sub.count(), 0, "with it on the line is gone");
      await settled(page);
      const now = await middle();
      assert(Math.abs(now - at) <= 1, `the button left the pointer: ${at} to ${now}`);
      await shot("on");
      assert.deepEqual(errors, []);
    });
  }

  for (const [why, over] of Object.entries({ unset: { imageGen: "", imageGenAuto: MODEL }, off: { imageGen: "off" }, gone: { imageGen: "old/x", imageGenMissing: "old/x" } })) {
    test(`${engine}: with the image model ${why}, the button leads to its setting and turns nothing on`, async (t) => {
      const { page, row, errors, saved, shot } = await sheet(t, engine, 420, "zh", over);
      const b = row.locator("button");
      assert.deepEqual(await b.allTextContents(), [want.zh[2]]);
      await shot("model-" + why);
      await b.click();
      await page.locator("#imageGenRow.flash").waitFor();
      assert.deepEqual(saved(), []);
      assert.deepEqual(errors, []);
    });
  }

  test(`${engine}: switched off in the Library, the button leads there and turns nothing on`, async (t) => {
    const { page, row, errors, saved, shot } = await sheet(t, engine, 420, "zh", { codexNoDraw: "off" });
    const b = row.locator("button");
    assert.deepEqual(await b.allTextContents(), [want.zh[1]]);
    await shot("library-off");
    await b.click();
    await page.locator("#view-library:not([hidden])").waitFor();
    assert.deepEqual(saved(), []);
    assert.deepEqual(errors, []);
  });

  test(`${engine}: a sign-in that isn't Free, or can't be read, has the picker alone`, async (t) => {
    const { row, errors } = await sheet(t, engine, 420, "en", { codexNoDraw: undefined });
    assert.deepEqual(await row.locator("button").allTextContents(), [want.en[3]]);
    assert.equal(await row.locator(".sub").count(), 0);
    assert.deepEqual(errors, []);
  });

  // #11730: open Details on the last state and let the fresh one arrive
  // only after the reader has seen the picker. The name proves it drew.
  for (const width of [420, 980]) for (const focus of [false, true]) for (const close of [false, true]) {
    const choice = close ? "closed" : "open";
    test(`${engine} ${width}px: fresh state keeps Advanced ${choice} in the same Details${focus ? " after focus" : ""}`, async (t) => {
      let release;
      const fresh = new Promise((r) => { release = r; });
      t.after(() => release());
      const lang = width === 420 ? "en" : "zh";
      const { page, fold, errors, posted } = await details(t, engine, width, lang, { codexNoDraw: undefined }, fresh);
      const codex = page.locator('.row.agent[data-id="codex"]');
      const row = fold.locator("#codexImagesRow"), summary = fold.locator("summary");
      assert.equal(await codex.locator(":scope > .who .name").textContent(), "Codex (cached)");
      assert.equal(await fold.evaluate((d) => d.open), false);
      await press(page, summary);
      await row.waitFor();
      assert.deepEqual(await row.locator("button").allTextContents(), [want[lang][3]]);
      if (close) {
        await press(page, summary);
        await row.waitFor({ state: "hidden" });
      }
      if (focus) {
        // The window comes back while its first read is still on the way.
        await Promise.all([
          page.waitForRequest("**/api/state"),
          page.evaluate(() => window.dispatchEvent(new Event("focus"))),
        ]);
        assert(await fold.isVisible(), "focus hid Details before fresh state arrived");
        assert.equal(await row.locator("button").isVisible(), !close, "focus changed the picker");
      }
      release();
      await codex.locator(":scope > .who .name", { hasText: /^Codex$/ }).waitFor();
      await settled(page);
      assert.equal(await codex.locator(".ag-link").getAttribute("aria-expanded"), "true");
      assert.equal(await fold.evaluate((d) => d.open), !close, "Advanced changed on redraw");
      if (close) {
        assert.equal(await row.count(), 1);
        assert.equal(await row.isVisible(), false);
      } else {
        await row.locator("button").waitFor();
        assert.deepEqual(await row.locator("button").allTextContents(), [want[lang][3]]);
        await openAgentSettings(page, "claude");
        assert.equal(await page.locator('.row.agent[data-id="claude"] .own-fields').evaluate((d) => d.open), false);
        await openAgentSettings(page);
        assert.equal(await fold.evaluate((d) => d.open), false, "back from another agent");
        await press(page, summary);
        await row.waitFor();
        await press(page, codex.locator(".ag-link"));
        await fold.waitFor({ state: "detached" });
        await openAgentSettings(page);
        assert.equal(await fold.evaluate((d) => d.open), false, "a new visit");
      }
      assert.deepEqual(posted.filter((p) => p === "set" || p.startsWith("settings")), []);
      assert.deepEqual(errors, []);
    });
  }
}
