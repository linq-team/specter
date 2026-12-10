// @ts-check
// Hot routes, the click-to-inspect card, drill-down links and deep links, all fed by /api/summary.
import { $, LOGPUSH_LAG, MINUTES, OUTCOMES, html, num, paint, pct, readHash, render, fillUrl, setText, short } from "/util.js";

/** @typedef {import("./types.js").Summary} Summary */
/** @typedef {import("./types.js").Selection} Selection */
/** @typedef {import("./types.js").HotRoute} HotRoute */

const REFRESH_MS = 20000;
// Selection keys in the URL hash; a route's api is "route_api" so it never clashes with the api= filter.
const SEL_HASH = { api: "route_api", lat: "lat", lon: "lon", colo: "colo", asn: "asn" };
const FILTERS = [
  ["apis", "api"],
  ["outcomes", "outcomes"],
]; // fieldset id, hash key

const place = (/** @type {number} */ lat, /** @type {number} */ lon) => `${lat.toFixed(1)}, ${lon.toFixed(1)}`;
const asnLabel = (/** @type {number} */ asn, /** @type {string} */ name = "") => (name ? `${name} (AS${asn})` : `AS${asn}`);
const near = (/** @type {number} */ a, /** @type {number} */ b) => Math.abs(a - b) < 0.01;
/** A hot route's identity, and of the events on it: API, place to a tenth of a degree, data center, network. */
const routeKey = (/** @type {{ api: string, lat: number, lon: number, colo: string, asn: number }} */ r) =>
  `${r.api}|${r.lat?.toFixed(1)},${r.lon?.toFixed(1)}|${r.colo}|${r.asn}`;
const topError = (/** @type {HotRoute} */ r) => r.top_statuses?.find(([code]) => +code >= 500 && +code < 600)?.[0];

/** @param {Selection} sel @param {(api: string) => string} apiLabel */
function selTitle(sel, apiLabel) {
  const parts = [];
  if (sel.lat != null && sel.lon != null) parts.push(place(sel.lat, sel.lon));
  if (sel.colo) parts.push(parts.length ? `-> ${sel.colo}` : `Data center ${sel.colo}`);
  if (sel.asn) parts.push(`AS${sel.asn}`);
  if (sel.api) parts.push(`(${apiLabel(sel.api)})`);
  return parts.join(" ");
}

/** @param {Selection} [sel] @returns {Promise<Summary>} */
async function getSummary(sel = {}) {
  const q = new URLSearchParams({ minutes: String(MINUTES) });
  for (const [k, v] of Object.entries(sel)) if (v != null && v !== "") q.set(k, String(v));
  const r = await fetch(`/api/summary?${q}`, { cache: "no-store" });
  if (!r.ok) throw new Error(`HTTP ${r.status}`);
  return r.json();
}

// Minutes from index done on can still receive late data, so they draw dashed: a partial
// last minute should not read as a recovery.
function sparkline(/** @type {{ errors: number }[]} */ points, /** @type {number} */ done) {
  const w = 200,
    h = 32,
    ys = points.map((p) => p.errors || 0),
    color = OUTCOMES.server_error.color;
  const max = Math.max(1, ...ys),
    step = ys.length > 1 ? w / (ys.length - 1) : 0;
  const xy = ys.map((y, i) => `${(i * step).toFixed(1)},${(h - 2 - ((h - 4) * y) / max).toFixed(1)}`);
  const cut = Math.max(1, done);
  return html`<svg class="spark" viewBox="0 0 ${w} ${h}" width="${w}" height="${h}" role="img" aria-label="5xx per minute, peak ${max}">
    <polyline fill="none" stroke="${color}" stroke-width="1.5" points="${xy.slice(0, cut).join(" ")}"/>
    <polyline fill="none" stroke="${color}" stroke-width="1.5" stroke-dasharray="2 3" opacity="0.6" points="${xy.slice(cut - 1).join(" ")}"/></svg>`;
}

function recipe(/** @type {Selection} */ sel, /** @type {string} */ host) {
  const lines = ["Edge status code >= 500"];
  if (host) lines.push(`Host equals ${host}`);
  if (sel.asn) lines.push(`Source ASN equals ${sel.asn}`);
  if (sel.colo) lines.push(`Data center equals ${sel.colo}`);
  return lines.join("\n");
}

/**
 * Config drill-downs for the card's selection and window. Every value is URL-encoded, {host} is the
 * selected (or busiest) API's first host, {path} the top failing endpoint. d.apis limits where a link shows.
 * @param {import("./types.js").Drilldown[]} links @param {Summary} s @param {Selection} sel @param {string} host
 */
function drillLinks(links, s, sel, host) {
  const to = s.as_of || Date.now(),
    from = to - (s.window_minutes ?? MINUTES) * 60000;
  /** @type {Record<string, unknown>} */
  const vals = { ...sel, host, from, to, path: s.paths?.[0]?.path };
  const shown = sel.api ? [sel.api] : (s.apis ?? []).map((r) => r.api);
  return links
    .filter((d) => !d.apis?.length || d.apis.some((a) => shown.includes(a)))
    .flatMap((d) => {
      const note = d.text && html` <span class="muted">${d.text}</span>`;
      const url = d.url && fillUrl(d.url, vals);
      if (d.url && !url) return []; // not http(s): dropped rather than shown as text
      return html`<li>${url ? html`<a href="${url}" target="_blank" rel="noopener noreferrer">${d.label}</a>` : d.label}${note}</li>`;
    });
}

/** @template T @param {T[]} rows @param {(r: T) => unknown} fmt */
const list = (rows, fmt) => (rows.length ? html`<ul>${rows.map((r) => html`<li>${fmt(r)}</li>`)}</ul>` : html`<p class="muted">none</p>`);
const count = (/** @type {unknown} */ text) => html`<span class="count">${text}</span>`;
const row = (/** @type {string} */ label, /** @type {import("./types.js").Counts} */ r) =>
  html`${label}${count(`${num(r.total)} (${pct(r.errors, r.total)}% err)`)}`;

function pathRow(/** @type {import("./types.js").PathRow} */ p) {
  const st = Object.entries(p.statuses ?? {})
    .sort((a, b) => b[1] - a[1])
    .slice(0, 3)
    .map(([c, n]) => `${c} x${num(n)}`)
    .join(", ");
  // <wbr> after each "/": Chromium and WebKit would otherwise break a long path mid-word.
  return html`<code>${p.path.split(/(?<=\/)/).map((part) => html`${part}<wbr>`)}</code>${count(`${num(p.errors)} 5xx of ${num(p.total)}${st && `, ${st}`}`)}`;
}

/**
 * @param {Summary} s @param {Selection} sel @param {(api: string) => string} apiLabel
 * @param {import("./types.js").Drilldown[]} drilldowns @param {string} host
 */
function cardHtml(s, sel, apiLabel, drilldowns, host) {
  const errors = (s.by_outcome?.server_error || 0) + (s.by_outcome?.edge_error || 0);
  const statuses = Object.entries(s.statuses ?? {})
    .sort((a, b) => b[1] - a[1])
    .slice(0, 6);
  const pm = s.per_minute ?? [],
    done = pm.filter((m) => m.t + 60000 + LOGPUSH_LAG <= s.as_of).length;
  const links = drillLinks(drilldowns, s, sel, host);
  return html`
    <p><strong>${num(s.total)}</strong> requests, <strong>${num(errors)}</strong> 5xx (${pct(errors, s.total)}%)</p>
    <p class="muted"><span class="asof"></span>, last ${s.window_minutes ?? MINUTES} min, all requests (not sampled).
      The map replays traffic late, so it lags this card and real time.</p>
    <h3>Outcomes</h3>${list(Object.entries(OUTCOMES), ([k, o]) => html`<span class="swatch" data-k="${k}"></span>${o.label}${count(num(s.by_outcome?.[/** @type {import("./util.js").Outcome} */ (k)]))}`)}
    <h3>5xx per minute</h3>${sparkline(pm, done)}
    <h3>Top status codes</h3>${list(statuses, ([code, n]) => html`${code}${count(num(n))}`)}
    <h3>Top ASNs</h3>${list((s.asns ?? []).slice(0, 5), (r) => row(asnLabel(r.asn, r.name), r))}
    <h3>Top failing endpoints</h3>${list(s.paths ?? [], pathRow)}
    <h3>APIs</h3>${list(s.apis ?? [], (r) => row(apiLabel(r.api), r))}
    <h3>Drill down</h3>${links.length > 0 && html`<ul>${links}</ul>`}`;
}

/**
 * @param {object} o
 * @param {import("/vendor/maplibre/maplibre-gl.mjs").Map} o.map
 * @param {import("./types.js").Config} o.config
 * @param {Set<string>} o.shownApis
 * @param {Record<string, [number, number]>} o.colos colo code to [lon, lat]
 * @param {(api: string) => string} o.apiLabel
 * @param {() => number} o.serverNow
 * @param {() => void} o.redraw
 * @param {(query: URLSearchParams) => void} o.writeHash
 * @param {(s: Summary) => void} o.onSummary every fresh unfiltered summary
 * @param {(cells: string[] | null) => void} o.onHot the worst hot route, for the wall display
 */
export function initInsights({ map, config, shownApis, colos, apiLabel, serverNow, redraw, writeHash, onSummary, onHot }) {
  const card = $("card"),
    body = $("card-body"),
    hotList = $("hot-list"),
    hotNote = $("hot-note");
  const apis = config.apis.map((a) => a.name);
  setText($("hot-title"), `Hot routes (${MINUTES} min)`);
  /** @type {Summary | null} */
  let global = null; // last unfiltered summary: hot routes and the clickable dots
  let hotKeys = new Set(); // its hot routes, by routeKey
  /** @type {Selection | null} */
  let sel = null;
  /** @type {Summary | null} */
  let selData = null;
  /** @type {HotRoute[]} */
  let hotRows = [];
  /** @type {HTMLElement | null} */
  let opener = null;
  let reqId = 0,
    applying = false;

  // --- URL hash: View&api=..&outcomes=..&colo=.. ---
  const inputs = (/** @type {string} */ fs) => /** @type {HTMLInputElement[]} */ ([...$(fs).querySelectorAll("input")]);
  function saveHash() {
    if (applying) return;
    const q = new URLSearchParams();
    for (const [fs, key] of FILTERS) {
      const all = inputs(fs),
        on = all.filter((i) => i.checked).map((i) => i.value);
      if (on.length !== all.length) q.set(key, on.join(","));
    }
    if (sel)
      for (const [k, h] of Object.entries(SEL_HASH))
        if (sel[/** @type {keyof Selection} */ (k)] != null) q.set(h, String(sel[/** @type {keyof Selection} */ (k)]));
    writeHash(q);
  }
  function applyHash() {
    const q = readHash().query;
    applying = true;
    for (const [fs, key] of FILTERS) {
      const want = q.get(key)?.split(","); // absent: all on
      for (const i of inputs(fs))
        if (i.checked !== (want?.includes(i.value) ?? true)) {
          i.checked = !i.checked;
          i.dispatchEvent(new Event("change", { bubbles: true })); // bubbles to the panel: back/forward refilters
        }
    }
    applying = false;
    /** @type {Selection} */
    const s = {};
    const colo = (q.get("colo") ?? "").toUpperCase();
    if (/^[A-Z0-9]{2,4}$/.test(colo)) s.colo = colo; // the server's colo rule; anything else is ignored
    const lat = coord(q.get("lat"), 90),
      lon = coord(q.get("lon"), 180);
    if (lat != null && lon != null) Object.assign(s, { lat, lon });
    if (Number(q.get("asn")) > 0) s.asn = Math.trunc(Number(q.get("asn")));
    const api = q.get("route_api");
    if (api && apis.includes(api)) s.api = api;
    if (s.colo || s.lat != null) select(s, null);
    else if (sel) close();
  }
  $("panel").addEventListener("change", () => {
    // #apis and #outcomes
    saveHash();
    renderHot();
  });
  addEventListener("hashchange", applyHash);

  // --- Hot routes ---
  function renderHot() {
    if (!global) return;
    hotRows = (global.hot_routes ?? []).filter((r) => shownApis.has(r.api));
    setText(hotNote, hotRows.length ? "" : "No routes with 20% or more 5xx.");
    render(
      hotList,
      html`${hotRows.map((r, i) => {
        const top = topError(r);
        return html`<li><button type="button" class="hot-row" data-i="${i}"><span class="tag">${apiLabel(r.api)}</span>
        ${short.format(r.errors)} server errors (${pct(r.errors, r.total)}%)${top && html` <em>mostly ${top}</em>`}
        <small>${asnLabel(r.asn, r.name)} via ${r.colo}, near ${place(r.lat, r.lon)}</small></button></li>`;
      })}`,
    );
    const w = hotRows[0];
    onHot(
      w
        ? [
            apiLabel(w.api),
            `${pct(w.errors, w.total)}%`, // the count would sit over the strip's server errors and read as a contradiction
            topError(w) ? `HTTP ${topError(w)}` : "various codes",
            w.name || `Unnamed network (AS${w.asn})`,
            w.colo,
          ]
        : null,
    );
  }
  hotList.addEventListener("click", (e) => {
    const b = /** @type {HTMLElement} */ (e.target).closest("button");
    const r = b && hotRows[Number(b.dataset.i)];
    if (r) select({ api: r.api, lat: r.lat, lon: r.lon, colo: r.colo, asn: r.asn }, b);
  });

  // Hidden tabs skip polls and catch up as soon as they are shown again.
  async function refresh() {
    if (document.hidden) return;
    try {
      global = await getSummary();
      hotKeys = new Set((global.hot_routes ?? []).map(routeKey));
      onSummary(global);
      renderHot();
      redraw();
    } catch (err) {
      onHot(null); // a stale route on the wall would read as current
      hotKeys = new Set();
      setText(hotNote, `Summary unavailable (${/** @type {Error} */ (err).message}).`);
    }
    if (sel) loadCard();
  }

  // --- Selection, card ---
  async function loadCard() {
    const id = ++reqId,
      s = /** @type {Selection} */ (sel);
    try {
      const data = await getSummary(s);
      if (id !== reqId) return; // a newer selection won
      selData = data;
      const host = config.apis.find((a) => a.name === (s.api || data.apis?.[0]?.api))?.host || "";
      render(body, cardHtml(data, s, apiLabel, config.drilldowns ?? [], host));
      paint(body);
      setText($("recipe"), recipe(s, host));
      tick();
    } catch (err) {
      // Keep numbers already on screen: "As of …s ago" keeps counting, which says they are aging.
      if (id === reqId && !selData) render(body, html`<p>Could not load the summary (${/** @type {Error} */ (err).message}).</p>`);
    }
  }

  /** @param {Selection} s @param {HTMLElement | null} [from] the control that opened it; null: from the URL, focus stays */
  function select(s, from) {
    sel = s;
    selData = null;
    if (from !== null) opener = from ?? /** @type {HTMLElement} */ (document.activeElement);
    setText($("card-title"), selTitle(s, apiLabel));
    render(body, html`<p class="muted">Loading</p>`);
    setText($("copy-done"), "");
    card.hidden = false;
    document.body.classList.add("card-open");
    if (from !== null) $("card-close").focus();
    redraw();
    saveHash();
    loadCard();
  }

  function close() {
    sel = selData = null;
    reqId++;
    card.hidden = true;
    document.body.classList.remove("card-open");
    redraw();
    saveHash();
    if (opener?.isConnected) opener.focus();
    opener = null;
  }
  $("card-close").addEventListener("click", close);
  addEventListener("keydown", (e) => {
    if (e.key === "Escape" && sel) close();
  });

  $("copy-recipe").addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText($("recipe").textContent ?? "");
      setText($("copy-done"), "Copied");
    } catch {
      getSelection()?.selectAllChildren($("recipe"));
      setText($("copy-done"), "Selected, press copy");
    }
  });

  function tick() {
    const el = body.querySelector(".asof");
    if (el && selData?.as_of) setText(el, `As of ${Math.max(0, Math.round((serverNow() - selData.as_of) / 1000))}s ago`);
  }
  setInterval(tick, 1000);

  // --- Persistent dots and picking ---
  function targets() {
    const out = [];
    for (const c of global?.colos ?? []) {
      const at = colos[c.colo];
      if (at) out.push({ ll: at, sel: { colo: c.colo }, colo: true, r: c });
    }
    for (const c of global?.cities ?? [])
      out.push({ ll: /** @type {[number, number]} */ ([c.lon, c.lat]), sel: { lat: c.lat, lon: c.lon }, colo: false, r: c });
    return out;
  }

  map.on("click", (ev) => {
    const radius = matchMedia("(pointer: coarse)").matches ? 22 : 12;
    let best = null,
      bestD = radius;
    for (const t of targets()) {
      const p = map.project(t.ll),
        d = Math.hypot(p.x - ev.point.x, p.y - ev.point.y);
      if (d < bestD) {
        best = t;
        bestD = d;
      }
    }
    if (best) select(best.sel, map.getCanvas());
  });

  applyHash();
  refresh();
  setInterval(refresh, REFRESH_MS);
  document.addEventListener("visibilitychange", refresh);

  return {
    /** Whether an event is on a hot route, as of the last summary. */
    hot: (/** @type {import("./types.js").LiveEvent} */ e) => hotKeys.has(routeKey(e)),
    /** Whether an event is in the selection; undefined when nothing is selected. */
    match(/** @type {import("./types.js").LiveEvent} */ e) {
      const s = sel;
      if (!s) return undefined;
      return (
        (s.colo == null || e.colo === s.colo) &&
        (s.asn == null || e.asn === s.asn) &&
        (s.api == null || e.api === s.api) &&
        (s.lat == null || s.lon == null || (near(e.lat, s.lat) && near(e.lon, s.lon)))
      );
    },
    /** Clickable dots (squares: data centers), red when 20% or more fail, and a ring on the selection. */
    overlay(/** @type {CanvasRenderingContext2D} */ ctx) {
      for (const t of targets()) {
        const { x, y } = map.project(t.ll);
        const hot = t.r.total && t.r.errors / t.r.total >= 0.2;
        ctx.globalAlpha = hot ? 0.7 : 0.35;
        ctx.fillStyle = ctx.strokeStyle = hot ? OUTCOMES.server_error.color : "#ffffff";
        ctx.lineWidth = 1;
        ctx.beginPath();
        if (t.colo) {
          ctx.rect(x - 2.5, y - 2.5, 5, 5);
          ctx.stroke();
        } else {
          ctx.arc(x, y, 2, 0, 2 * Math.PI);
          ctx.fill();
        }
      }
      const ll = sel && (sel.lat != null && sel.lon != null ? [sel.lon, sel.lat] : sel.colo && colos[sel.colo]);
      if (!ll) return;
      const { x, y } = map.project(/** @type {[number, number]} */ (ll));
      ctx.globalAlpha = 1;
      ctx.strokeStyle = "#ffffff";
      ctx.lineWidth = 2;
      ctx.beginPath();
      ctx.arc(x, y, 8, 0, 2 * Math.PI);
      ctx.stroke();
    },
  };
}

/** A coordinate from the URL, or null: blank, junk and out-of-range values must not become 0,0. */
function coord(/** @type {string | null} */ v, /** @type {number} */ max) {
  const n = v?.trim() ? Number(v) : NaN;
  return Number.isFinite(n) && Math.abs(n) <= max ? n : null;
}
