// End-to-end checks of the map UI against a real server. Every test runs in every browser project,
// except the two-minute deploy test.
import { spawn } from "node:child_process";
import http from "node:http";
import { connect, createServer } from "node:net";
import { fileURLToPath } from "node:url";
import { test as base, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { bin, sendSample } from "./global-setup.js";
import { baseURL } from "./playwright.config.js";

// A quiet console is part of the contract: any page error or console.error fails the test.
// `snap` takes a screenshot without tripping that: WebKit applies the page's CSP to the <style>
// Playwright injects while capturing, and logs a refusal that has nothing to do with Specter.
let capturing = false; // set by snap(); each worker runs one test at a time
const test = base.extend({
  // Console errors a test causes on purpose, such as a failed load or a server outage.
  expectedErrors: [[], { option: true }],
  page: async ({ page, expectedErrors }, use) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("console", (m) => m.type() === "error" && !capturing && !expectedErrors.some((re) => re.test(m.text())) && errors.push(m.text()));
    // Browsers word CSP errors vaguely; name the directive and the source so a failure is actionable.
    await page.addInitScript(() =>
      document.addEventListener("securitypolicyviolation", (e) =>
        console.error(`CSP ${e.effectiveDirective} blocked ${e.blockedURI || "inline"} at ${e.sourceFile}:${e.lineNumber} ${e.sample}`),
      ),
    );
    await use(page);
    expect(errors, "browser console errors").toEqual([]);
  },
  snap: async ({ page }, use, info) => {
    await use(async (name) => {
      capturing = true;
      await page.screenshot({ path: info.outputPath(`${name}.png`) });
      await page.evaluate(() => new Promise(requestAnimationFrame)); // let late console messages land
      capturing = false;
    });
  },
  // A server of the test's own on a free port, for tests that stop it or deploy another build in its
  // place. start() takes a binary from global-setup.js: "specter", or "specter-old" (another build tag).
  // biome-ignore lint/correctness/noEmptyPattern: Playwright reads a fixture's dependencies from this pattern
  server: async ({}, use) => {
    const port = await new Promise((resolve) => {
      const l = createServer().listen(0, "127.0.0.1", () => {
        const { port } = l.address();
        l.close(() => resolve(port));
      });
    });
    const origin = `http://127.0.0.1:${port}`;
    const config = fileURLToPath(new URL("../examples/config.example.json", import.meta.url));
    const running = new Set();
    const start = async (build) => {
      const env = { ...process.env, SPECTER_ADDR: `127.0.0.1:${port}`, SPECTER_CONFIG: config, SPECTER_ALLOW_OPEN_INGEST: "1" };
      const proc = spawn(bin(build), { env, stdio: "ignore" });
      running.add(proc);
      proc.once("exit", () => running.delete(proc));
      await expect.poll(async () => (await fetch(`${origin}/healthz`).catch(() => null))?.ok).toBe(true);
      return { stop: () => new Promise((exited) => proc.once("exit", exited).kill()) };
    };
    await use({ origin, start });
    for (const proc of running) proc.kill();
  },
});

const fxPixels = (page) =>
  page.evaluate(() => {
    const c = document.getElementById("fx");
    const d = c.getContext("2d").getImageData(0, 0, c.width, c.height).data;
    let n = 0;
    for (let i = 3; i < d.length; i += 4) if (d[i]) n++;
    return n;
  });

test("connects, renders the map and draws live arcs", async ({ page, snap }) => {
  await page.goto("/");
  await expect(page.locator("#status")).toHaveText(/^live/);
  await expect(page.locator(".maplibregl-canvas")).toBeVisible();
  expect(
    await page.evaluate(() => {
      const c = document.querySelector(".maplibregl-canvas");
      return !!(c.getContext("webgl2") || c.getContext("webgl"));
    }),
    "WebGL context",
  ).toBe(true);

  sendSample(300);
  await expect.poll(() => fxPixels(page), { message: "arcs on the fx canvas", timeout: 30_000 }).toBeGreaterThan(50);
  await snap("map");
});

// Pixels on the fx canvas close to the 5xx color, #e6337a.
const pinkPixels = (page) =>
  page.evaluate(() => {
    const c = document.getElementById("fx");
    const d = c.getContext("2d").getImageData(0, 0, c.width, c.height).data;
    let n = 0;
    for (let i = 0; i < d.length; i += 4) if (d[i + 3] > 128 && Math.abs(d[i] - 230) + Math.abs(d[i + 1] - 51) + Math.abs(d[i + 2] - 122) < 90) n++;
    return n;
  });

test("with reduced motion, a hot route keeps its color and a healthy one does not take it", async ({ page, server }) => {
  await server.start("specter"); // its own server: no other test's traffic on the map
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.goto(`${server.origin}/#US`);
  await expect(page.locator("#status")).toHaveText(/^live/);
  await expect.poll(() => fxPixels(page), { message: "map loaded and drawing", timeout: 30_000 }).toBeGreaterThan(0); // the beacon
  const idle = await fxPixels(page);
  // Requests from Denver via DEN, all at one instant, so their arcs share one path and one life.
  const post = async (statuses, where = {}) => {
    const t = Date.now() * 1e6;
    const rec = (s) => ({
      ClientRequestHost: "api.example.com",
      ClientRequestPath: "/v3/chats",
      ClientLatitude: "39.7",
      ClientLongitude: "-104.9",
      ClientASN: 7922,
      EdgeColoCode: "DEN",
      EdgeResponseStatus: s,
      OriginResponseStatus: s,
      EdgeStartTimestamp: t,
      ...where,
    });
    const r = await page.request.post(`${server.origin}/ingest`, { data: statuses.map((s) => JSON.stringify(rec(s))).join("\n") });
    expect(r.ok(), await r.text()).toBe(true);
  };

  // Each batch's arcs play about a second after the post and live 3s. Every step waits for its own to show
  // and then to go, so no arcs from one step are still to come in the next.
  const drawn = () => expect.poll(() => fxPixels(page), { message: "arcs drawn", timeout: 10_000 }).toBeGreaterThan(idle + 300);
  const faded = () => expect.poll(() => fxPixels(page), { message: "arcs faded", timeout: 10_000 }).toBeLessThan(idle + 1000); // a hot route's dots stay
  const noPaint = async (base, why) => {
    for (let i = 0; i < 3; i++) {
      expect(await pinkPixels(page), why).toBeLessThan(base + 100);
      await page.waitForTimeout(400);
    }
  };

  await post([500, ...Array(9).fill(200)]); // one 500 in ten: not a hot route
  await drawn();
  await noPaint(0, "a 5xx, with no route hot, does not paint the trunk");
  await faded();

  await post([...Array(10).fill(500), ...Array(10).fill(200)]); // Denver is now 11 errors in 30: hot
  await drawn();
  await faded();
  // Ask for the summary rather than wait for the 20s poll. Right after a post it may be the 5s cached copy.
  await expect(async () => {
    await refreshSummary(page);
    await expect(page.locator("#hot-list li"), "the summary lists it").toHaveCount(1, { timeout: 500 });
  }).toPass({ timeout: 15_000 });
  const dots = await pinkPixels(page); // a hot route's red dots

  // Colorado Springs via DEN: healthy, on the hot route's trunk. Only Denver's own errors may paint it.
  await post([500, ...Array(9).fill(200)], { ClientLatitude: "38.8", ClientLongitude: "-104.8" });
  await drawn();
  await noPaint(dots, "a 5xx off the hot route does not paint the trunk it shares");
  await faded();

  await post([500, 200, 500, 200, 500, 200]); // Denver again: "lighter" alone sums the trunk to white
  await expect.poll(() => pinkPixels(page), { message: "the hot trunk in the 5xx color" }).toBeGreaterThan(dots + 500);
});

test("view buttons press, deep-link and retarget the TV view link", async ({ page }) => {
  await page.goto("/");
  for (const view of ["US", "World", "US"]) {
    // phones start on US (home), desktops on World
    const button = page.getByRole("button", { name: view, exact: true });
    await button.click();
    await expect(button).toHaveAttribute("aria-pressed", "true");
    await expect(page.getByRole("link", { name: "TV view" })).toHaveAttribute("href", `/?kiosk=1#${view}`);
  }
  await page.goto("/#US"); // a deep link opens on its view
  await expect(page.getByRole("button", { name: "US", exact: true })).toHaveAttribute("aria-pressed", "true");
});

test("hot route opens a card that closes with Escape and returns focus", async ({ page }) => {
  await page.goto("/");
  const row = page.locator(".hot-row").first();
  await expect(row, "seeded Denver route").toBeVisible({ timeout: 30_000 });
  await row.click();

  const card = page.getByRole("dialog");
  await expect(card).toBeVisible();
  await expect(page.locator("#card-title")).not.toBeEmpty();
  await expect(page.locator("#card-close")).toBeFocused();

  await page.keyboard.press("Escape");
  await expect(card).toBeHidden();
  await expect(row).toBeFocused();
});

test("API filters persist in the URL across a reload", async ({ page }) => {
  await page.goto("/");
  await expect(page.locator("#apis input")).not.toHaveCount(0); // the app runs after the load event, and collapses the filters on phones
  const filters = page.locator("#filters");
  if ((await filters.getAttribute("open")) === null) await filters.locator("summary").click(); // collapsed on phones
  await page.getByRole("checkbox", { name: "Partner API" }).uncheck();
  await expect(page).toHaveURL(/#.*&/); // filter state rides in the hash after the view
  await page.reload();
  await expect(page.locator("#apis input[value=partner]")).not.toBeChecked(); // by value: the panel may be collapsed
});

test("kiosk mode hides the panel and shows the wall strip", async ({ page, snap }) => {
  await page.goto("/?kiosk=1#US");
  await expect(page.locator("#panel")).toBeHidden();
  await expect(page.locator("#kiosk-strip")).toBeVisible();
  await expect(page.locator("#kiosk-strip b")).toHaveCount(5); // five stat values, then the clock
  await expect(page.locator("#kiosk-when time")).toHaveText(/\d/);
  await expect(page.locator("#kiosk-hot")).toBeVisible({ timeout: 30_000 });
  await expect(page.locator("#kiosk-hot b").nth(1), "a share, not a second count of server errors").toHaveText(/^\d+%$/);
  await snap("kiosk");
});

test("a kiosk stays on its view unless ?cycle asks it to rotate", async ({ page }) => {
  const showing = (view) => page.locator(`#views button[value=${view}]`); // the panel is hidden in kiosk mode
  await page.clock.install();
  await page.goto("/?kiosk=1#US");
  await expect(page.locator("#kiosk-strip")).toBeVisible();
  await page.clock.fastForward("01:05"); // past the old 60s default
  await expect(showing("US")).toHaveAttribute("aria-pressed", "true");

  await page.goto("/?kiosk=1&cycle=30#US");
  await expect(page.locator("#kiosk-strip")).toBeVisible();
  await page.clock.fastForward("00:31");
  await expect(showing("World")).toHaveAttribute("aria-pressed", "true");
});

// The summary refreshes every 20s; a visibilitychange triggers the same refresh without waiting.
const refreshSummary = async (page, calls = 1) => {
  const done = Promise.all(Array.from({ length: calls }, () => page.waitForResponse((r) => r.url().includes("/api/summary"), { timeout: 10_000 })));
  await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
  await done;
  await page.evaluate(() => new Promise(requestAnimationFrame));
};

test("a refresh keeps focus and scroll in the hot list and the card", async ({ page }) => {
  await page.goto("/");
  const row = page.locator(".hot-row").first();
  await expect(row).toBeVisible({ timeout: 30_000 });
  await row.focus();
  await row.evaluate((el) => {
    el.marked = true;
  });
  await refreshSummary(page);
  expect(await page.evaluate(() => document.activeElement?.marked), "same hot row still focused").toBe(true);

  await row.click();
  const link = page.getByRole("link", { name: "Search logs" });
  await link.focus();
  await link.evaluate((el) => {
    el.marked = true;
  });
  await page.locator("#card").evaluate((el) => {
    el.scrollTop = 80;
  });
  const scrolled = await page.locator("#card").evaluate((el) => el.scrollTop);
  await refreshSummary(page, 2); // the hot list's summary, then the card's
  expect(await page.evaluate(() => document.activeElement?.marked), "same drill-down link still focused").toBe(true);
  expect(await page.locator("#card").evaluate((el) => el.scrollTop)).toBe(scrolled);
});

test("a mangled or blank deep link opens the home view instead of failing", async ({ page }) => {
  await page.goto("/#%E0%A4&lat=&lon=&colo=x");
  await expect(page.locator("#status")).toHaveText(/^live/);
  const home = page.viewportSize().width <= 600 ? "US" : "World"; // portrait phones start on the first config view
  await expect(page.getByRole("button", { name: home, exact: true })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("dialog"), "blank lat/lon is no selection, not 0,0").toBeHidden();
});

test("back and forward reapply the filters in the URL", async ({ page }) => {
  await page.goto("/#US");
  const partner = page.locator(".hot-row", { hasText: "Partner API" });
  await expect(partner.first()).toBeVisible({ timeout: 30_000 });
  await page.goto("/#US&api=api,other");
  await expect(page.locator("#apis input[value=partner]")).not.toBeChecked();
  await expect(partner).toHaveCount(0);
  await page.goBack();
  await expect(page.locator("#apis input[value=partner]")).toBeChecked();
  await expect(partner.first()).toBeVisible();
});

test("outcome counts stay on one line", async ({ page }) => {
  await page.goto("/");
  await expect(page.locator("#outcomes .count")).toHaveCount(5);
  for (const c of await page.locator("#outcomes .count").all()) {
    const lines = await c.evaluate((el) => Math.round(el.getBoundingClientRect().height / parseFloat(getComputedStyle(el).lineHeight)));
    expect(lines).toBe(1);
  }
});

test("endpoint paths in the card stay on one line", async ({ page }) => {
  await page.goto("/");
  const row = page.locator(".hot-row").first();
  await expect(row).toBeVisible({ timeout: 30_000 });
  await row.click();
  await expect(page.locator("#card code")).not.toHaveCount(0);
  for (const c of await page.locator("#card code").all()) {
    const lines = await c.evaluate((el) => Math.round(el.getBoundingClientRect().height / parseFloat(getComputedStyle(el).lineHeight)));
    expect(lines, await c.textContent()).toBe(1); // the sample's paths fit; the count wraps under them instead
  }
});

test("without WebGL the page says so instead of connecting forever", async ({ page }) => {
  await page.addInitScript(() => {
    const get = HTMLCanvasElement.prototype.getContext;
    HTMLCanvasElement.prototype.getContext = function (type, ...rest) {
      return type.startsWith("webgl") ? null : get.call(this, type, ...rest);
    };
  });
  await page.goto("/");
  await expect(page.locator("#status")).toHaveText(/needs WebGL2/);
});

// Each case loads the page once: reloading mid-load aborts basemap and worker fetches, which
// Firefox and WebKit log as console errors.
const brand = (page, extra) =>
  page.route("/config.json", async (route) => {
    const { title, links, ...json } = await (await route.fetch()).json();
    await route.fulfill({ json: { ...json, ...extra } });
  });

test("title and links default when the config has none", async ({ page }) => {
  await brand(page, {});
  await page.goto("/");
  // The defaults are also the page's own HTML, so first wait until the app has run on the config.
  await expect(page.locator("#status")).toHaveText(/^live/);
  await expect(page).toHaveTitle("Specter");
  await expect(page.locator("#links")).toBeHidden();
});

test("title and links come from the config", async ({ page }) => {
  await brand(page, {
    title: "Acme <Traffic>",
    links: [
      { label: "Runbook", url: "https://example.com/runbook?from={from}&to={to}" },
      { label: "Bad", url: "javascript:alert(1)" },
    ],
  });
  await page.goto("/");
  await expect(page).toHaveTitle("Acme <Traffic>");
  await expect(page.getByRole("heading", { level: 1 })).toContainText("Acme <Traffic>");
  const links = page.locator("#links a");
  await expect(links).toHaveCount(1);
  await expect(links).toHaveAttribute("href", /^https:\/\/example\.com\/runbook\?from=\d+&to=\d+$/);
  await expect(links).toHaveAttribute("target", "_blank");
  await expect(links).toHaveAttribute("rel", /noopener/);
});

test("has no serious accessibility violations", async ({ page }) => {
  await page.goto("/");
  await expect(page.locator("#status")).toHaveText(/^live/);
  const { violations } = await new AxeBuilder({ page }).exclude(".maplibregl-canvas").analyze();
  const serious = violations.filter((v) => ["serious", "critical"].includes(v.impact));
  expect(serious.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(", ")}`)).toEqual([]);
});

// The counters show only a minute that late Logpush data can no longer change: one that started after
// the server did and ended LOGPUSH_LAG (160s) ago, so a fresh server shows "--" for about 4 minutes.
// Rather than wait, serve the server's own summary aged by 5 minutes, frozen so the values hold still.
// Returns the newest minute's counts per API, which the counters must show.
async function agedSummary(page) {
  const s = await (await page.request.get("/api/summary?minutes=15")).json();
  delete s.since;
  while (s.per_minute.length && !s.per_minute.at(-1).by_api) s.per_minute.pop(); // end on a minute with traffic
  for (const m of s.per_minute) m.t -= 5 * 60_000;
  await page.route("/api/summary**", (route) => route.fulfill({ json: s }));
  return s.per_minute.at(-1).by_api;
}
const total = (byApi, outcome) => Object.values(byApi).reduce((n, t) => n + (t[outcome] || 0), 0);
const OUTCOME_KEYS = ["ok", "client_error", "server_error", "edge_error", "mitigated"];
const localeNum = (page, n) => page.evaluate((v) => v.toLocaleString(), n);

test("the kiosk strip shows the last full minute's counts", async ({ page }) => {
  const byApi = await agedSummary(page);
  await page.goto("/?kiosk=1#US");
  const strip = page.locator("#kiosk-strip");
  const want = Object.fromEntries(OUTCOME_KEYS.map((k) => [k, total(byApi, k)]));
  want.total = Object.values(want).reduce((a, b) => a + b, 0);
  delete want.ok; // the strip shows the total instead
  expect(want.total, "seeded traffic in the newest minute").toBeGreaterThan(0);
  for (const [k, n] of Object.entries(want)) await expect(strip.locator(`b[data-k=${k}]`)).toHaveText(await localeNum(page, n));
  await expect(strip).not.toHaveClass(/stale/);
});

test("panel counts follow the API filter", async ({ page }) => {
  const byApi = await agedSummary(page);
  await page.goto("/");
  const ok = page.locator("#outcomes label", { hasText: "OK" }).locator(".count");
  await expect(ok).toHaveText(await localeNum(page, total(byApi, "ok")));
  const [api, counts] = Object.entries(byApi).sort((a, b) => (b[1].ok || 0) - (a[1].ok || 0))[0]; // the busiest, so the count moves
  const filters = page.locator("#filters");
  if ((await filters.getAttribute("open")) === null) await filters.locator("summary").click(); // collapsed on phones
  await page.locator(`#apis input[value=${api}]`).uncheck();
  await expect(ok).toHaveText(await localeNum(page, total(byApi, "ok") - counts.ok));
});

// A server holds its build tag off /boot.js for its first minute (internal/server/static.go), and the
// page reloads only on a tagged answer, so tests of reloads wait for the tag first.
const tagged = (origin) =>
  expect
    .poll(() => fetch(`${origin}/boot.js`, { method: "HEAD" }).then((r) => r.headers.get("etag")), { message: `${origin} tagged`, timeout: 70_000 })
    .toBeTruthy();

// A stand-in for a CDN in front of `target` that, as Cloudflare does, strips ETag from HTML and JSON, asks
// for scripts with GET when the browser sent HEAD, and tells browsers to cache scripts for 4 hours (its
// default Browser Cache TTL, which replaces any shorter origin TTL, even private, no-cache; here, the worst
// case, also on errors and no-store). It passes everything else through, websockets included. Node sends a
// HEAD response's headers only. While the server is down requests fail, as they would without the proxy.
// With `stray`, the first request that starts with stray.path goes to stray.origin instead, as one would to
// the other pod in a rollout, and `strays` records the status and Cache-Control that pod answered.
const strippingProxy = async (target, stray) => {
  const { hostname, port } = new URL(target);
  const strays = [];
  let strayed = false;
  const proxy = http.createServer((req, res) => {
    const script = /\.js(\?|$)/.test(req.url);
    const method = req.method === "HEAD" && script ? "GET" : req.method;
    const away = !strayed && !!stray && req.url.startsWith(stray.path);
    strayed ||= away;
    const to = away ? new URL(stray.origin) : { hostname, port };
    const up = http.request({ hostname: to.hostname, port: to.port, path: req.url, method, headers: req.headers, agent: false }, (r) => {
      if (away) strays.push([r.statusCode, r.headers["cache-control"]]);
      if (/^(text\/html|application\/json)/.test(r.headers["content-type"] ?? "")) delete r.headers.etag;
      const maxAge = Number(/max-age=(\d+)/.exec(r.headers["cache-control"] ?? "")?.[1] ?? 0);
      if (script && maxAge < 14400) r.headers["cache-control"] = "public, max-age=14400";
      res.writeHead(r.statusCode, r.headers);
      r.on("error", () => res.destroy()).pipe(res);
    });
    up.on("error", () => res.destroy());
    req.pipe(up);
  });
  proxy.on("upgrade", (req, client, head) => {
    const up = connect(Number(port), hostname, () => {
      up.write(`${req.method} ${req.url} HTTP/1.1\r\n${req.rawHeaders.map((h, i) => h + (i % 2 ? "\r\n" : ": ")).join("")}\r\n`);
      up.write(head);
      up.pipe(client).pipe(up);
    });
    for (const s of [up, client])
      s.on("error", () => {
        up.destroy();
        client.destroy();
      });
  });
  await new Promise((listening) => proxy.listen(0, "127.0.0.1", listening));
  return {
    origin: `http://127.0.0.1:${proxy.address().port}`,
    strays,
    close: () => {
      proxy.close();
      proxy.closeAllConnections();
    },
  };
};

test.describe("failures and deploys", () => {
  // Chromium, Firefox and WebKit each log failed requests and websockets their own way.
  test.use({
    expectedErrors: [
      /Failed to load resource|WebSocket|can.t establish a connection|status of 500|could not load the (page|map)|Worker failed to load|disallowed MIME type/i,
    ],
  });

  test("a failing /api/summary blanks the counts and says why on the wall", async ({ page }) => {
    await page.route("/api/summary**", (route) => route.fulfill({ status: 500 }));
    await page.clock.install();
    await page.goto("/?kiosk=1#US");
    await expect(page.locator("#hot-note")).toHaveText("Summary unavailable (HTTP 500).");
    sendSample(20);
    await expect(page.locator("#kiosk-when span"), "status loop running").toHaveText(/behind/); // it starts once the map loads
    await expect(page.locator("#kiosk-strip b[data-k=total]")).toHaveText("--");
    await expect(page.locator("#kiosk-hot")).toBeHidden();
    // Three missed polls later, with traffic still flowing, the wall says the counts are out.
    await page.clock.fastForward("01:20");
    sendSample(20);
    await expect(page.locator("#kiosk-banner")).toHaveText("live, counts unavailable, retrying");
  });

  test("a module that fails to load heals with a reload", async ({ page }) => {
    test.slow(); // the retry waits out the server's first minute
    await tagged(baseURL);
    await page.route(/\/insights\.js\?v=/, (route) => route.abort(), { times: 1 });
    await page.goto("/?kiosk=1#US");
    await expect(page.locator("#status")).toHaveText(/^could not load the page/);
    await expect(page.locator("#status")).toHaveText(/^live/, { timeout: 30_000 });
    await expect(page.locator("#kiosk-strip")).toBeVisible();
    expect(page.url()).toMatch(/\/\?kiosk=1#US$/);
  });

  // Behind a CDN that tells browsers to keep even the other pod's answer, the worst case, the page heals still:
  // also when that answer is the entry script, which runs before anything that could retry.
  for (const file of ["boot.js", "app.js"]) {
    test(`${file} asked of another build's pod during a rollout heals with a reload, behind a CDN that caches the answer`, async ({ page, server }) => {
      test.slow(); // the retry waits out the server's first minute
      await tagged(baseURL);
      await server.start("specter-old"); // the old pod, still answering some requests
      const proxy = await strippingProxy(baseURL, { path: `/${file}?v=`, origin: server.origin });
      await page.goto(`${proxy.origin}/?kiosk=1#US`);
      await expect(page.locator("#status")).toHaveText(/^could not load the page/);
      // For boot.js the old pod sends its own, which sees that the ?v= is not its own and loads nothing.
      expect(proxy.strays, "the old pod's answer, which no cache may keep").toEqual([[file === "boot.js" ? 200 : 404, "no-store"]]);
      await expect(page.locator("#status")).toHaveText(/^live/, { timeout: 30_000 });
      await expect(page.locator("#kiosk-strip")).toBeVisible();
      expect(await page.evaluate(() => window.specterOld), "the new build's code runs").toBeUndefined();
      proxy.close();
    });
  }

  test("a failed /world.json heals with a reload", async ({ page }) => {
    test.slow(); // the retry waits out the server's first minute
    await tagged(baseURL);
    await page.route(/\/world\.json\?v=/, (route) => route.fulfill({ status: 500 }), { times: 1 });
    const worlds = [];
    page.on("response", (r) => /\/world\.json\?v=/.test(r.url()) && worlds.push(r.status()));
    await page.goto("/?kiosk=1#US");
    // The retry may revalidate the file before it reloads, so a 200 can come twice.
    await expect.poll(() => [worlds[0], worlds.at(-1)], { message: "world refetched", timeout: 30_000 }).toEqual([500, 200]);
    await expect.poll(() => fxPixels(page), { message: "map loaded and drawing" }).toBeGreaterThan(0);
    expect(page.url()).toMatch(/\/\?kiosk=1#US$/);
  });

  test("a map that never loads heals with a reload once the tab is shown", async ({ page }) => {
    // The watchdog is plain timers. Firefox and WebKit log the worker failure and the fetches the reload cuts off as errors.
    test.skip(test.info().project.name !== "chromium", "timers only, covered in one engine");
    test.slow(); // the retry waits out the server's first minute
    await tagged(baseURL);
    // Workers that fail to load leave no data to draw, so MapLibre never fires "load".
    let broken = true;
    await page.context().route(/maplibre-gl-worker/, (route) => (broken ? route.fulfill({ status: 500 }) : route.continue()));
    // A background tab never renders, so it must not reload for want of a map until it is shown.
    await page.addInitScript(() => Object.defineProperty(document, "hidden", { get: () => !window.shown }));
    await page.clock.install();
    await page.goto("/?kiosk=1#US");
    await expect(page.locator("#status")).toHaveText(/^live/); // the app has run and set its watchdog
    const navigations = [];
    page.on("request", (r) => r.isNavigationRequest() && navigations.push(r.url()));
    await page.clock.runFor("01:31"); // past the watchdog and a reload's first wait
    await page.waitForTimeout(2000); // a reload would follow its HEAD /boot.js at once
    expect(navigations, "no reload while hidden").toEqual([]);

    broken = false;
    await page.evaluate(() => {
      window.shown = true;
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await page.clock.runFor("01:31");
    await expect.poll(() => navigations, { message: "reloaded once shown" }).toHaveLength(1);
    await page.waitForLoadState();
    await expect.poll(() => fxPixels(page), { message: "map loaded and drawing", timeout: 30_000 }).toBeGreaterThan(0);
  });

  test("a failed /config.json retries until it loads", async ({ page }) => {
    test.slow(); // the retry waits out the server's first minute
    await tagged(baseURL);
    await page.route("/config.json", (route) => route.fulfill({ status: 500 }), { times: 1 });
    await page.goto("/?kiosk=1#US");
    await expect(page.locator("#status")).toHaveText("could not load /config.json (HTTP 500), retrying");
    await expect(page.locator("#status"), "a kiosk keeps the panel that says why").toBeVisible();
    await expect(page.locator("#status")).toHaveText(/^live/, { timeout: 30_000 });
  });

  test("a kiosk rides out a server outage without reloading onto an error page", async ({ page, server }) => {
    let s = await server.start("specter");
    await page.clock.install();
    await page.goto(`${server.origin}/?kiosk=1#US`);
    await expect(page.locator("#status")).toHaveText(/^live/);
    await expect.poll(() => fxPixels(page), { message: "map loaded and drawing" }).toBeGreaterThan(0); // before the basemap fetch could fail
    const navigations = [];
    page.on("request", (r) => r.isNavigationRequest() && navigations.push(r.url()));

    await s.stop();
    await expect(page.locator("#kiosk-banner")).toHaveText(/^reconnecting/);
    // Past 5 minutes down a kiosk wants a reload, but checks first that the server answers: it does not.
    const probed = page.waitForEvent("requestfailed", (r) => r.method() === "HEAD");
    await page.clock.fastForward("05:10");
    await page.clock.fastForward("00:30");
    await probed;

    s = await server.start("specter");
    await page.clock.fastForward("00:40"); // the next reconnect attempt
    await expect(page.locator("#status")).toHaveText(/^live/);
    await expect(page.locator("#kiosk-banner")).toBeHidden();
    expect(navigations, "no reload while down or after").toEqual([]);
  });

  test("a kiosk whose sign-in expired reloads into the login page", async ({ page, server }) => {
    const s = await server.start("specter");
    await page.clock.install();
    await page.goto(`${server.origin}/?kiosk=1#US`);
    await expect(page.locator("#status")).toHaveText(/^live/);
    await expect.poll(() => fxPixels(page), { message: "map loaded and drawing" }).toBeGreaterThan(0); // before the basemap fetch could fail
    await s.stop();
    // The 5 minutes count from when the page sees the outage, which can land after stop() returns.
    await expect(page.locator("#kiosk-banner")).toHaveText(/^reconnecting/);
    // In its place, an auth proxy whose session ended: it redirects everything to its login page, which can
    // sign the kiosk back in. (WebKit cannot fulfill a route with a redirect, so this is a real server.)
    const login = `${server.origin}/login`;
    const proxy = http.createServer((req, res) => (req.url === "/login" ? res.end("sign in") : res.writeHead(302, { location: login }).end()));
    await new Promise((listening) => proxy.listen(Number(new URL(server.origin).port), "127.0.0.1", listening));
    await page.clock.fastForward("05:10");
    await page.clock.fastForward("00:30");
    await page.waitForURL(`${login}#US`); // a redirect keeps the fragment
    proxy.close();
    proxy.closeAllConnections();
  });

  for (const proxied of [false, true]) {
    const behind = proxied ? ", behind a CDN that strips ETag from HTML and JSON and caches scripts for 4 hours" : "";
    test(`a new deploy on the same port reloads a kiosk onto the new build, keeping its URL${behind}`, async ({ page, server }) => {
      // The deploy handshake is the server's and the page's; the tests above cover the reload itself in every browser.
      test.skip(test.info().project.name !== "chromium", "two minutes per run");
      test.setTimeout(240_000); // each server holds its build tag for its first minute
      const proxy = proxied ? await strippingProxy(server.origin) : null;
      const origin = proxy?.origin ?? server.origin;
      // After an untagged answer the page asks again 60 to 90s later: once the tag is up, skip the rest of that
      // wait. The waiters start before the tag is up, so they outlast it.
      const url = `${origin}/?kiosk=1&clock=24#US`;
      const old = await server.start("specter-old");
      await page.clock.install();
      const learned = page.waitForResponse((r) => r.request().method() === "HEAD" && !!r.headers().etag, { timeout: 120_000 }); // the page learns its build
      await page.goto(url);
      await expect(page.locator("#status")).toHaveText(/^live/);
      expect(await page.evaluate(() => window.specterOld), "the old build's code runs").toBe(true);
      await tagged(origin);
      if (proxy) expect((await fetch(origin, { method: "HEAD" })).headers.get("etag"), "the proxy strips the page's ETag").toBeNull();
      await page.clock.fastForward("01:00");
      await learned;
      await page.evaluate(() => {
        window.firstLoad = true;
      });

      const navigations = [];
      page.on("request", (r) => r.isNavigationRequest() && navigations.push(r.url()));
      await old.stop();
      const checked = page.waitForResponse((r) => r.request().method() === "HEAD");
      await server.start("specter");
      await checked;
      // Inside the new server's first minute the page reconnects and keeps running: an old pod may still answer.
      await expect(page.locator("#status")).toHaveText(/^live/);
      await page.waitForTimeout(2000); // a reload would follow its HEAD /boot.js at once
      expect(navigations, "no reload in the new server's first minute").toEqual([]);

      const reloaded = page.waitForEvent("load", { timeout: 120_000 });
      await tagged(origin);
      await page.clock.fastForward("01:00");
      await reloaded;
      expect(page.url()).toBe(url);
      expect(await page.evaluate(() => window.firstLoad)).toBeUndefined();
      await expect(page.locator("#status")).toHaveText(/^live/);
      expect(await page.evaluate(() => window.specterOld), "the new build's code runs, not scripts cached from the old one").toBeUndefined();
      await expect(page.locator("#kiosk-strip")).toBeVisible();
      proxy?.close();
    });
  }
});
