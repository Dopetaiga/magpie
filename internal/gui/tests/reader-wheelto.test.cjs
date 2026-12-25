// Run with Node's test runner and Playwright on the module path; see README.md.
// wheelTo on a control that is in the page but in no .view when it is
// first looked at: a whole-file privacy-model run read its row so, and
// wheelTo asked for the view "#" (#5292). It looks again until the
// control is in a view, then wheels it up to the line; one never in a
// view is named as such. In Chromium and WebKit.
const assert = require("node:assert/strict");
const { test } = require("node:test");
const { chromium, webkit } = require("playwright");
const { reach, wheelTo } = require("./reader.cjs");

const html = `<!doctype html><style>
  body { margin: 0 }
  .view { height: 400px; overflow-y: auto }
  .tall { height: 1600px }
  button { height: 30px }
</style>
<div id="out"><button id="go">Go</button></div>
<main class="view" id="view-test"><div class="tall"></div><div id="spot"></div><div class="tall"></div></main>`;

async function open(engine, t, content = html) {
  const browser = await (engine === "webkit" ? webkit.launch() : chromium.launch({ channel: "chromium" }));
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 800, height: 600 } });
  await page.setContent(content);
  return page;
}

for (const engine of (process.env.BROWSER ? [process.env.BROWSER] : ["chromium", "webkit"])) {
  test(`${engine}: wheelTo looks again when the control is first read in no view`, async (t) => {
    const page = await open(engine, t);
    // the first look for its view reads none, and the control is put in
    // the view right after it, as a redraw puts a row back
    await page.evaluate(() => {
      const go = document.getElementById("go");
      go.closest = function (sel) {
        const at = Element.prototype.closest.call(this, sel);
        if (sel === ".view" && !window.looked) {
          window.looked = true;
          document.getElementById("spot").append(this);
        }
        return at;
      };
    });
    const go = page.locator("#go");
    await wheelTo(page, go, 200);
    const at = await go.evaluate((e) => {
      const v = Element.prototype.closest.call(e, ".view"), r = v.getBoundingClientRect(), b = e.getBoundingClientRect();
      return { looked: window.looked, view: v.id, scrolled: v.scrollTop, top: b.top, bottom: b.bottom, vtop: r.top, vbottom: r.bottom };
    });
    assert.equal(at.looked, true, "the control was read in no view first");
    assert.equal(at.view, "view-test");
    assert(at.scrolled > 0 && at.top >= at.vtop && at.bottom <= at.vbottom, `wheeled into sight: ${JSON.stringify(at)}`);
  });

  test(`${engine}: wheelTo names a control that is never in a view`, async (t) => {
    const page = await open(engine, t);
    await assert.rejects(wheelTo(page, page.locator("#go"), 200), /control not in a view/);
  });

  test(`${engine}: reach wheels the view both ways past the edge of an inner list`, async (t) => {
    // The view's middle is 200.75px down, just past the list's foot at
    // 200.5625px. Keep that edge in place for the wheel back up (#11378).
    const page = await open(engine, t, `<!doctype html><style>
      .view { height: 401.5px; overflow-y: auto }
      button { display: block; height: 30px }
      #list { position: sticky; top: 30px; height: 170.5625px; overflow-y: auto; overscroll-behavior-y: contain }
      #next { margin-top: 175px }
      .tall { height: 1000px }
    </style>
    <main class="view" id="view-test">
      <button id="back">Back</button>
      <div id="list"><div class="tall"></div></div>
      <button id="next">Next</button><div class="tall"></div>
    </main>`);
    await page.evaluate(() => {
      window.wheels = window.clicks = 0;
      document.querySelector("#list").addEventListener("wheel", () => window.wheels++);
      document.querySelector("#next").onclick = () => window.clicks++;
    });
    const next = page.locator("#next");
    await reach(page, next);
    const at = await next.evaluate((e) => {
      const v = e.closest(".view"), r = v.getBoundingClientRect(), b = e.getBoundingClientRect();
      const x = b.left + b.width / 2, y = b.top + b.height / 2;
      return { x, y, scrolled: v.scrollTop, inside: b.top >= r.top && b.bottom <= r.bottom, hit: document.elementFromPoint(x, y) === e };
    });
    assert(at.scrolled > 0 && at.inside && at.hit, JSON.stringify(at));
    await page.mouse.click(at.x, at.y);
    assert.equal(await page.evaluate(() => window.clicks), 1);
    await reach(page, page.locator("#back"));
    assert.equal(await page.locator(".view").evaluate((v) => v.scrollTop), 0);
    assert.equal(await page.locator("#list").evaluate((e) => e.scrollTop), 0);
    assert.equal(await page.evaluate(() => window.wheels), 0, "the list took a wheel");
  });
}
