// @ts-check
// Wires the page together: config, panel, views and status here; arcs in fx.js, the feed in
// socket.js, hot routes and the card in insights.js, the wall display in kiosk.js.
import { Map as MapLibre, setWorkerUrl } from "/vendor/maplibre/maplibre-gl.mjs";
import { reloadWhenUp, retryLoad, started } from "/boot.js";
import { dataDelay, reduceMotion, redraw, startFx } from "/fx.js";
import { initInsights } from "/insights.js";
import { initKiosk, kiosk } from "/kiosk.js";
import { connect, connected, downSince, lastBatchWall, serverNow } from "/socket.js";
import { $, LOGPUSH_LAG, MINUTES, OUTCOMES, fillUrl, html, paint, readHash, render, setText } from "/util.js";

/** @typedef {import("./util.js").Outcome} Outcome */

const statusEl = $("status");
/** Says why the page cannot run, and parks this module for good: nothing below works without it. */
const stop = (/** @type {string} */ why) => {
  setText(statusEl, why);
  return new Promise(() => {});
};

// The server's public config: APIs, the origin every arc lands on, extra views and drill-down links.
/** @type {import("./types.js").Config} */
const config = await fetch("/config.json", { cache: "no-cache" })
  .then((r) => (r.ok ? r.json() : Promise.reject(new Error(`HTTP ${r.status}`))))
  .catch(async (err) => {
    retryLoad();
    return stop(`could not load /config.json (${err.message}), retrying`);
  });

const title = config.title || "Specter"; // white-labeled installs set their own
document.title = title;
setText($("title"), title);
// Panel links from config. {from} and {to} follow the summary window, like the card's drill-downs.
function renderLinks(to = Date.now(), minutes = MINUTES) {
  const vals = { from: to - minutes * 60000, to };
  const items = (config.links ?? []).flatMap((l) => {
    const url = fillUrl(String(l?.url ?? ""), vals);
    return url ? html`<li><a href="${url}" target="_blank" rel="noopener">${l.label || url}</a></li>` : [];
  });
  render($("links"), html`${items}`);
  $("links").hidden = !items.length;
}
renderLinks();

const APIS = config.apis.map((a) => a.name);
const API_LABELS = Object.fromEntries(config.apis.map((a) => [a.name, a.label || a.name]));
const apiLabel = (/** @type {string} */ api) => API_LABELS[api] ?? api;
// World always exists; config views add regions, and a kiosk can open straight into one with a URL hash, e.g. /#US.
/** @type {Record<string, import("./types.js").Bounds>} */
const VIEWS = {
  World: [
    [-170, -50],
    [175, 72],
  ],
};
for (const v of config.views ?? []) VIEWS[v.name] ??= v.bounds;
const small = matchMedia("(max-width: 600px), (max-height: 500px)"); // phones, portrait or landscape

// --- Filters: what the map and counters show ---
const shown = { apis: new Set(APIS), outcomes: new Set(Object.keys(OUTCOMES)) };
/** @param {string} key @param {string} text @param {boolean} [swatch] */
const checkbox = (key, text, swatch) =>
  html`<label><input type="checkbox" checked value="${key}">${swatch && html`<span class="swatch" data-k="${key}"></span>`}<span>${text}</span>${swatch && html`<span class="count">--</span>`}</label>`;
render($("apis"), html`<legend>API</legend>${APIS.map((api) => checkbox(api, apiLabel(api)))}`);
render($("outcomes"), html`<legend>Last full minute</legend>${Object.entries(OUTCOMES).map(([k, o]) => checkbox(k, o.label, true))}`);
paint($("outcomes"));
const counts = [...$("outcomes").querySelectorAll(".count")];
const outcomesLegend = /** @type {Element} */ ($("outcomes").querySelector("legend"));
// Registered before insights.js's listener on the same element, so the sets are current when it runs.
$("panel").addEventListener("change", (e) => {
  const i = /** @type {HTMLInputElement} */ (e.target);
  const set = i.closest("#apis") ? shown.apis : shown.outcomes;
  if (i.checked) set.add(i.value);
  else set.delete(i.value);
});

// --- Map and views ---
/** @type {MapLibre} */
let map;
// MapLibre's own worker URL carries its version as ?v=, which the server refuses as another build's;
// the server versions this quoted path with the build instead.
setWorkerUrl("/vendor/maplibre/maplibre-gl-worker.mjs");
try {
  map = new MapLibre({
    container: "map",
    style: {
      version: 8,
      sources: { world: { type: "geojson", data: "/world.json", attribution: "Natural Earth" } },
      layers: [
        { id: "bg", type: "background", paint: { "background-color": "#0b0e14" } },
        { id: "land", type: "fill", source: "world", paint: { "fill-color": "#151b27" } },
        { id: "borders", type: "line", source: "world", paint: { "line-color": "#2b3446", "line-width": 0.6 } },
      ],
    },
    bounds: VIEWS[readHash().view] ?? VIEWS.World,
    fitBoundsOptions: { padding: 8 },
    dragRotate: false,
    touchPitch: false,
    attributionControl: { compact: true },
    renderWorldCopies: false,
    maxZoom: 6,
    pixelRatio: Math.min(devicePixelRatio || 1, 2),
  });
} catch (err) {
  console.warn(err);
  await stop("This browser cannot draw the map: it needs WebGL2, which is turned off or unsupported here.");
  throw err; // unreachable; tells the type checker map is set below
}

// The world cannot shrink below a portrait phone's width, so phones open on the first config view, if any.
const HOME = !kiosk && matchMedia("(max-width: 600px) and (orientation: portrait)").matches ? (Object.keys(VIEWS)[1] ?? "World") : "World";
let view = HOME;

/** The one place the hash is written: the current view, then insights.js's filters and selection. */
function writeHash(query = readHash().query) {
  const q = query.toString().replaceAll("%2C", ",");
  history.replaceState(null, "", view === HOME && !q ? location.pathname + location.search : `#${encodeURIComponent(view)}${q && `&${q}`}`);
}

// On phones the panel covers a big slice of the map, so fit the view into what is left:
// below it in portrait (full-width panel), beside it in landscape.
function fitPadding() {
  const p = $("panel").getBoundingClientRect();
  if (kiosk || !small.matches || !p.width) return 8;
  return p.width > innerWidth * 0.6 ? { top: p.bottom + 8, bottom: 8, left: 8, right: 8 } : { top: 8, bottom: 8, left: p.right + 8, right: 8 };
}
function showView(/** @type {string} */ name, animate = true) {
  view = VIEWS[name] ? name : HOME; // an unknown #View falls back and is dropped from the URL
  map.fitBounds(VIEWS[view], { padding: fitPadding(), animate: animate && !reduceMotion });
  for (const b of $("views").querySelectorAll("button")) b.setAttribute("aria-pressed", String(b.value === view));
  writeHash();
  /** @type {HTMLAnchorElement} */ ($("tv-link")).href = `/?kiosk=1#${encodeURIComponent(view)}`; // the TV opens on the view you're looking at
}
render($("views"), html`<legend>View</legend>${Object.keys(VIEWS).map((name) => html`<button type="button" class="btn" value="${name}">${name}</button>`)}`);
$("views").addEventListener("click", (e) => {
  const b = /** @type {Element} */ (e.target).closest("button");
  if (b) showView(b.value);
});
if (small.matches) /** @type {HTMLDetailsElement} */ ($("filters")).open = false; // before the fit, which measures the panel
showView(readHash().view, false);
// On phones the first fit runs before layout settles, and rotation changes the shape: fit again.
let fitW = innerWidth;
addEventListener("resize", () => {
  if (small.matches && innerWidth !== fitW) {
    fitW = innerWidth;
    showView(view, false);
  }
});
addEventListener("hashchange", () => showView(readHash().view));
const wall = initKiosk(showView, Object.keys(VIEWS), view);

// --- Status line and counters ---
/** While the feed is down: the reason, on the panel and the wall. While it is up, renderStatus owns both. */
function setStatus(/** @type {string} */ text) {
  setText(statusEl, text);
  wall?.banner(text);
}
// The wall says "connecting" only when the first connect is slow, so a reload does not flash a banner.
setText(statusEl, "connecting");
setTimeout(() => statusEl.textContent === "connecting" && wall?.banner("connecting"), 10000);

// Counters come from /api/summary's last complete minute (insights.js polls it), not from
// batch arrivals: Logpush delivers in bursts, so an arrival window swings by up to 50%.
/** @type {import("./types.js").Summary | null} */
let summary = null;
let summaryWall = Date.now(); // of the last summary, or of page load while none has come
let youngUntil = 0; // viewer ms until the server is a minute old
// The newest summary minute that no late data can still land in, summed over the shown APIs.
// The summary is fed by Logpush even while Instant Logs draws the arcs.
function fullMinute(/** @type {import("./types.js").Summary} */ s) {
  const done = (s.per_minute ?? []).filter((m) => m.t >= (s.since ?? 0) && m.t + 60000 + LOGPUSH_LAG <= s.as_of).pop();
  if (!done) return null;
  const sum = /** @type {Record<Outcome, number>} */ (Object.fromEntries(Object.keys(OUTCOMES).map((k) => [k, 0])));
  for (const [api, t] of Object.entries(done.by_api ?? {})) {
    if (shown.apis.has(api)) for (const k of /** @type {Outcome[]} */ (Object.keys(sum))) sum[k] += t[k] || 0;
  }
  return { t: done.t, sum };
}
const delayText = () => `~${Math.max(5, Math.round(dataDelay / 5000) * 5)}s`;

function renderStatus() {
  // A server up for under a minute has had no minute of traffic to replay (just after a deploy, say).
  const quiet = Date.now() - lastBatchWall > 60000 && Date.now() >= youngUntil;
  const countsLate = Date.now() - summaryWall > 70000; // 3 polls missed
  const full = summary && !countsLate ? fullMinute(summary) : null;
  const stale = !connected || quiet || !full;
  for (const [i, k] of /** @type {Outcome[]} */ (Object.keys(OUTCOMES)).entries()) setText(counts[i], full ? full.sum[k].toLocaleString() : "--");
  $("outcomes").classList.toggle("stale", stale);
  const hhmm = full ? new Date(full.t).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }) : "";
  setText(outcomesLegend, full ? `Last full minute (${hhmm})` : "Last full minute");
  wall?.counts(stale ? null : full.sum, connected && !quiet && dataDelay ? `data ${delayText()} behind` : "");
  // Late counts get the wall's banner too: its strip and hot route come only from the summary.
  const trouble = quiet ? "no traffic in the last minute" : countsLate ? "counts unavailable, retrying" : "";
  if (!connected) return; // the feed's own status stands
  setText(statusEl, trouble ? `live, ${trouble}` : dataDelay ? `live, data ${delayText()} behind` : "live");
  wall?.banner(trouble);
}

// --- Wiring ---
/** @type {Record<string, [number, number]>} */
const colos = {};
fetch("/colos.json")
  .then((r) => r.json())
  .then((c) => Object.assign(colos, c))
  .catch(() => {});

const insights = initInsights({
  map,
  config,
  shownApis: shown.apis,
  colos,
  apiLabel,
  serverNow,
  writeHash,
  redraw,
  onSummary(s) {
    summary = s;
    summaryWall = Date.now();
    // The server's age on its own clock, so a viewer whose clock is off still gets it right.
    youngUntil = s.now ? summaryWall + 60000 - (s.now - (s.since ?? 0)) : 0;
    renderLinks(s.as_of, s.window_minutes);
    renderStatus();
  },
  onHot: (cells) => wall?.hot(cells),
});
const enqueue = startFx({ map, origin: config.origin, colos, shown, serverNow, big: kiosk, match: insights.match, overlay: insights.overlay });
connect({
  onBatch: enqueue,
  onStatus(text) {
    if (!connected) return setStatus(text);
    insights.refresh(); // a restarted server's start time, for youngUntil
    renderStatus();
  },
  name: title,
});

// MapLibre never fires "load" if its worker or the world data fails to load, and never refetches the
// world, so the map would stay blank all day: reload instead, as for a module that fails to load.
let drawn = false;
map.on("error", (e) => {
  const world = e.sourceId === "world";
  console.error(world ? "could not load the map, retrying:" : "map error:", e.error); // MapLibre logs only while nothing listens
  if (world) retryLoad();
});
// "load" fires on a render, and hidden tabs never render, so a hidden page gets its minute once shown.
const watchdog = () =>
  setTimeout(() => drawn || (document.hidden ? document.addEventListener("visibilitychange", watchdog, { once: true }) : retryLoad(() => !drawn)), 60000);
watchdog();

map.on("load", () => {
  drawn = true;
  started();
  if (small.matches) showView(view, false);
  setInterval(renderStatus, 1000);
});

// Any page reloads after a day open, to shed whatever a long-lived page accumulates, and a kiosk
// also after 5 minutes down, since nobody is there to reload it if the sign-in expired. Only while
// visible, so a background tab does not reload unseen, and only once the server or its login answers.
const reloadDue = () => !document.hidden && (performance.now() > 864e5 || (kiosk && !connected && downSince > 0 && Date.now() - downSince > 300000));
setInterval(() => reloadDue() && reloadWhenUp(reloadDue), 10000);
