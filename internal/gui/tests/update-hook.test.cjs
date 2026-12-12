// Run with Node's test runner and Playwright on the module path; see README.md.
// A magpie in a container with an update webhook (Sunwuyuan on Discord):
// the version row's Update asks the webhook, says it's asking, then what
// came back (taken, its status, no answer, unreachable). Settings › About
// folds the webhook under Advanced, in a container only: set with an
// address and a token, refused with the server's reason, shown by its host
// alone, removed in one click. Every language, both engines, narrow; no
// click moves the page, nothing is a native select. No backend, the API is
// faked.
const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const path = require("node:path");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");
const { watchSettingsReads, settingsDrawn, openPart } = require("./reader.cjs");

const assets = path.resolve(__dirname, "../assets");
const HOST = "watchtower:8080";
const available = (hook) => ({ state: "available", current: "0.1.900", latest: "0.1.901", hook: { host: HOST, ...hook } });

function server(lang, ctl) {
  return async (route) => {
    const req = route.request(), url = new URL(req.url());
    const json = (data, status) => route.fulfill({ json: data, status: status || 200 });
    const settings = () => ({ theme: "light", lang, version: "0.1.900", dir: "/config/magpie", gateway: "http://127.0.0.1:3425", lanURLs: [], fx: { rate: 7.2 },
      ...(ctl.show ? { updateHookShow: true } : {}), ...(ctl.host ? { updateHookHost: ctl.host, updateHookTokenSet: ctl.token, updateHookEnv: !!ctl.env } : {}) });
    if (url.pathname === "/boot.js") return route.fulfill({ contentType: "text/javascript", body: `window.bootPrefs = {lang:"${lang}",theme:"light",web:false};` });
    if (url.pathname === "/wails/runtime.js") return route.fulfill({ contentType: "text/javascript", body: "export const Window = {};" });
    if (url.pathname === "/api/state") return json({ agents: [], profiles: [], settings: settings() });
    if (url.pathname === "/api/settings") return json(settings());
    if (url.pathname === "/api/settings/update-hook") {
      const body = req.postDataJSON();
      ctl.posts.push([req.method(), body]);
      if (body.hook && !/^https?:\/\//.test(body.hook)) return json({ error: "an update webhook is an http:// or https:// address, like http://watchtower:8080/v1/update" }, 400);
      ctl.host = body.hook ? new URL(body.hook).host : "";
      ctl.token = !!body.hook && !!body.token;
      return json(settings());
    }
    if (url.pathname === "/api/update/install") {
      ctl.posts.push(["install", req.postDataJSON()]);
      ctl.update = available({ state: "sent" }); // the row's next look
      return json(available({ state: "sending" }));
    }
    if (url.pathname === "/api/update") return json(ctl.update);
    if (url.pathname === "/api/plugins") return json({ plugins: [] });
    if (url.pathname === "/api/usage/quotas") return json([]);
    if (url.pathname === "/api/groups") return json({ groups: [], models: [] });
    if (url.pathname.startsWith("/api/")) return json({});
    const file = path.join(assets, url.pathname === "/" ? "index.html" : url.pathname);
    const contentType = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png" }[path.extname(file)];
    try { await route.fulfill({ body: await fs.readFile(file), contentType }); } catch { await route.fulfill({ status: 404, body: "" }); }
  };
}

const scrolls = (page) => page.evaluate(() => ({
  window: window.scrollY, document: document.scrollingElement.scrollTop,
  ...Object.fromEntries([...document.querySelectorAll(".view")].map((v) => [v.id, v.scrollTop])),
}));
const frames = (page) => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
// the reader's own scroll, a wheel: the page holds its scroll against one
// a script makes (scrollOnPurpose)
async function inView(page, loc) {
  const view = page.locator("#view-settings");
  await view.hover();
  for (let i = 0; i < 40; i++) {
    const box = await loc.boundingBox(), v = await view.boundingBox();
    if (box && v && box.y >= v.y + 4 && box.y + box.height <= v.y + v.height - 4) break;
    await page.mouse.wheel(0, box && v && box.y < v.y ? -180 : 180);
    await page.waitForTimeout(16);
  }
  await page.waitForTimeout(250);
}
async function click(page, loc, shown) {
  await inView(page, loc);
  const before = await scrolls(page);
  await loc.click();
  if (shown) { await shown.waitFor(); await frames(page); }
  else await page.waitForTimeout(150);
  assert.deepEqual(await scrolls(page), before, "the click must not scroll the page");
}

// The refusal can grow above the address. On the next press, hold Save
// down across frames so the page sees the button shrink (#9150). Advanced
// is drawn anew on success, so find it again where the reader left it.
async function saveAgain(page, save, summary, saved) {
  await inView(page, save);
  const place = async () => {
    const advanced = await summary.evaluate((s) => {
      const b = s.getBoundingClientRect();
      return s.contains(document.elementFromPoint(b.x + b.width / 2, b.y + b.height / 2)) ? b.y : null;
    });
    assert.notEqual(advanced, null, "Advanced must be in sight");
    return { ...await scrolls(page), advanced };
  };
  const before = await place();
  await save.hover();
  await page.mouse.down();
  await frames(page);
  const pressed = await place();
  await page.mouse.up();
  await saved.waitFor();
  await frames(page);
  assert.deepEqual(pressed, before, "pressing Save moved the page");
  assert.deepEqual(await place(), before, "saving moved the page");
}

async function open(browser, lang, ctl, errors, width) {
  const page = await (await browser.newContext({ viewport: { width, height: 760 }, reducedMotion: "reduce" })).newPage();
  page.setDefaultTimeout(5000);
  page.setDefaultNavigationTimeout(60000);
  page.on("pageerror", (e) => { if (!/^ResizeObserver loop completed with undelivered notifications/.test(e.message)) errors.push(e.message); });
  await page.route("**/*", server(lang, ctl));
  await watchSettingsReads(page);
  await page.goto("http://magpie.test/?view=settings");
  await settingsDrawn(page);
  await openPart(page, "about");
  await page.locator("#setPage-about").waitFor({ state: "visible" });
  return page;
}

// what the page says, in its language; in any but English, not English
async function says(page, lang, key, vars) {
  const [said, known] = await page.evaluate(([k, v, l]) => [t(k, v), l === "en" || k in (I18N[l] || {})], [key, vars, lang]);
  assert.ok(known, `${lang} doesn't say ${JSON.stringify(key)}`);
  return said;
}

const langs = ["en", "zh", "zh-TW", "ja", "de"];
for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  test(engine + ": the version row's Update asks the update webhook, in every language", async (t) => {
    const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
    t.after(() => browser.close());
    for (const lang of langs) for (const width of [900, 420]) {
      await t.test(lang + " at " + width + "px", async () => {
        const ctl = { posts: [], show: true, update: available({}) }, errors = [];
        const page = await open(browser, lang, ctl, errors, width);
        const row = page.locator("#about .row.pref").first();
        const sub = row.locator(".sub");
        await sub.filter({ hasText: await says(page, lang, "Update asks {host} to update the container", { host: HOST }) }).waitFor();
        await click(page, row.getByRole("button", { name: await says(page, lang, "Update"), exact: true }));
        assert.deepEqual(ctl.posts, [["install", {}]], "Update asks the webhook once");
        await sub.filter({ hasText: await says(page, lang, "Asking {host} to update the container…", { host: HOST }) }).waitFor();
        // the row looks again and finds it taken
        await sub.filter({ hasText: await says(page, lang, "{host} took it and updates the container to {v}", { host: HOST, v: "0.1.901" }) }).waitFor();
        // what a failed ask says, each way it fails
        for (const [hook, key, vars] of [
          [{ state: "error", code: 401 }, "{host} answered {code}", { host: HOST, code: 401 }],
          [{ state: "error", timeout: true }, "{host} didn't answer in 3 minutes; the update may still be under way there", { host: HOST }],
          [{ state: "error", detail: "connection refused" }, "Couldn't reach {host}: {detail}", { host: HOST, detail: "connection refused" }],
        ]) {
          await page.evaluate((u) => renderUpdate(document.querySelector("#about .row.pref"), u), available(hook));
          await sub.filter({ hasText: await says(page, lang, key, vars) }).waitFor();
          await row.getByRole("button", { name: await says(page, lang, "Try again"), exact: true }).waitFor();
          const box = await row.boundingBox(), s = await sub.boundingBox();
          assert.ok(s.x + s.width <= box.x + box.width + 1, "the line stays inside its row");
        }
        const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
        assert.ok(over <= 0, `the page scrolls sideways by ${over}px`);
        assert.deepEqual(errors, []);
        await page.context().close();
      });
    }
  });

  test(engine + ": Settings › About › Advanced sets the update webhook, in a container only", async (t) => {
    const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
    t.after(() => browser.close());
    // out of a container: no fold
    await t.test("out of a container", async () => {
      const ctl = { posts: [], update: { state: "latest", current: "0.1.900" } }, errors = [];
      const page = await open(browser, "en", ctl, errors, 900);
      await page.locator("#about .update-mirror-row").waitFor();
      await page.waitForTimeout(300);
      assert.equal(await page.locator(".update-hook-fold").count(), 0);
      assert.deepEqual(errors, []);
      await page.context().close();
    });
    for (const lang of langs) for (const width of [900, 420]) {
      await t.test(lang + " at " + width + "px", async () => {
        const ctl = { posts: [], show: true, update: { state: "latest", current: "0.1.900" } }, errors = [];
        const page = await open(browser, lang, ctl, errors, width);
        const fold = page.locator("#setPage-about > details.update-hook-fold");
        await fold.waitFor();
        assert.equal(await fold.evaluate((d) => d.open), false, "folded at first");
        assert.equal(await fold.evaluate((d) => d.previousElementSibling?.id), "about", "under the page's list");
        const summary = fold.locator("summary");
        await click(page, summary);
        const row = fold.locator(".row.update-hook-row");
        assert.equal((await row.locator(".name").innerText()).trim(), await says(page, lang, "Update webhook"));
        await row.locator(".sub", { hasText: await says(page, lang, "Update asks it to update this container, as Watchtower's /v1/update does") }).waitFor();
        const setup = row.getByRole("button", { name: await says(page, lang, "Set up"), exact: true });
        await click(page, setup);
        const addr = row.locator("input.update-hook-input"), tok = row.locator("input.update-hook-token");
        await addr.waitFor();
        assert.equal(await tok.getAttribute("type"), "password");
        assert.equal(await tok.getAttribute("placeholder"), await says(page, lang, "Token (optional)"));
        assert.equal(await addr.getAttribute("aria-label"), await says(page, lang, "Webhook address"));
        const save = row.getByRole("button", { name: await says(page, lang, "Save"), exact: true });
        // a bad address: refused, and why, in the page's language
        const bad = { hook: "watchtower:8080/v1/update", token: "" };
        const good = { hook: "http://watchtower:8080/v1/update", token: "s3cr3t-token" };
        await addr.fill(bad.hook);
        await inView(page, save);
        const y = (await addr.boundingBox()).y;
        await save.click();
        await row.locator(".sub.err", { hasText: await says(page, lang, "an update webhook is an http:// or https:// address, like http://watchtower:8080/v1/update") }).waitFor();
        await frames(page);
        assert.ok(Math.abs((await addr.boundingBox()).y - y) < 1, "the click moved the field");
        assert.deepEqual(ctl.posts, [["POST", bad]]);
        if (process.env.ARTIFACT_DIR) {
          await fs.mkdir(process.env.ARTIFACT_DIR, { recursive: true });
          await page.screenshot({ path: path.join(process.env.ARTIFACT_DIR, `${engine}-${lang}-${width}-update-hook-edit.png`), fullPage: true });
        }
        await addr.fill(good.hook);
        await tok.fill(good.token);
        const code = row.locator("code", { hasText: HOST });
        await saveAgain(page, save, summary, code);
        assert.deepEqual(ctl.posts, [["POST", bad], ["POST", good]]);
        // shown by its host, never the address or token
        assert.equal((await code.innerText()).trim(), HOST + " · " + await says(page, lang, "with a token"));
        assert.equal(await page.evaluate(() => document.body.innerHTML.includes("s3cr3t")), false);
        assert.equal(await page.locator(".update-hook-fold").evaluate((d) => d.open), true, "stays open after the save");
        const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
        assert.ok(over <= 0, `the page scrolls sideways by ${over}px`);
        assert.equal(await page.locator("#setPage-about select").count(), 0, "no native select");
        if (process.env.ARTIFACT_DIR) await page.screenshot({ path: path.join(process.env.ARTIFACT_DIR, `${engine}-${lang}-${width}-update-hook-set.png`), fullPage: true });
        await click(page, row.getByRole("button", { name: await says(page, lang, "Remove"), exact: true }), setup);
        assert.deepEqual(ctl.posts, [["POST", bad], ["POST", good], ["POST", { hook: "" }]]);
        assert.deepEqual(errors, []);
        await page.context().close();
      });
    }
    // MAGPIE_UPDATE_HOOK's: said so, and no Remove
    await t.test("from the environment", async () => {
      const ctl = { posts: [], show: true, host: HOST, token: false, env: true, update: { state: "latest", current: "0.1.900" } }, errors = [];
      const page = await open(browser, "en", ctl, errors, 900);
      const fold = page.locator("#setPage-about > details.update-hook-fold");
      await fold.waitFor();
      await click(page, fold.locator("summary"));
      const row = fold.locator(".row.update-hook-row");
      await row.locator(".sub", { hasText: "From MAGPIE_UPDATE_HOOK" }).waitFor();
      assert.equal(await row.getByRole("button", { name: "Remove", exact: true }).count(), 0);
      assert.deepEqual(errors, []);
      await page.context().close();
    });
  });
}
