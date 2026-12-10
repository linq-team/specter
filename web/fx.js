// @ts-check
// Replays sampled requests as arcs on a 2D canvas over the map. Per-frame GeoJSON setData re-tiles
// in MapLibre's worker, which phones cannot keep up with and which the adaptive cost never saw.
import { OUTCOMES, $ } from "/util.js";

/** @typedef {import("./types.js").LiveEvent} LiveEvent */
/** @typedef {{ x: number, y: number }} Pt */
/**
 * An event waiting or playing. k is a per-arc random key: thinning by it keeps a shown arc shown for its whole life.
 * @typedef {{ e: LiveEvent, start: number, k: number, local: boolean, lane?: string, path?: [number, number][], pts?: Pt[], pv?: number }} Arc
 */

const LIFE_MS = 3000;
const RING_MS = 500;
const LANE_MAX = 3; // live arcs per route and outcome; busier lanes draw wider instead of brighter
const BG = "#0b0e14";
// Errors redrawn opaque on top, in this order: 5xx last, so it wins a trunk it shares with other errors.
const ERROR_ORDER = /** @type {const} */ (["mitigated", "client_error", "edge_error", "server_error"]).map((k) => OUTCOMES[k].color);

const motionQuery = matchMedia("(prefers-reduced-motion: reduce)");
export let reduceMotion = motionQuery.matches;
motionQuery.addEventListener("change", (e) => {
  reduceMotion = e.matches;
});

export let dataDelay = 0; // ms the data runs behind real time; 0 until the first batch

/** @type {Arc[]} */
const queue = []; // sorted by start time from qHead on
let qHead = 0,
  qDirty = false; // played-out prefix, and unsorted pushes since the last frame
/** @type {{ at: number, late: number, live: boolean }[]} */
let lateness = []; // per batch, last 3 minutes
/** @type {{ at: number, n: number }[]} */
const localSeen = []; // events near the origin per batch, for the per-minute label
let dirty = true,
  projVer = 0; // projVer bumps on pan/zoom to invalidate cached screen points

/** Asks for a frame even when nothing moves (reduced motion skips idle frames). */
export const redraw = () => {
  dirty = true;
};

/**
 * Starts drawing. `match` says whether an event is in the card's selection (undefined: nothing selected);
 * `hot` whether it is on a hot route; `overlay` paints on top of the arcs.
 * @param {object} o
 * @param {import("/vendor/maplibre/maplibre-gl.mjs").Map} o.map
 * @param {import("./types.js").Config["origin"]} o.origin
 * @param {Record<string, [number, number]>} o.colos colo code to [lon, lat], filled in later
 * @param {{ apis: Set<string>, outcomes: Set<string> }} o.shown
 * @param {() => number} o.serverNow
 * @param {boolean} o.big larger labels, for a TV across the room
 * @param {(e: LiveEvent) => boolean | undefined} o.match
 * @param {(e: LiveEvent) => boolean} o.hot
 * @param {(ctx: CanvasRenderingContext2D) => void} o.overlay
 * @returns {(batch: import("./types.js").Batch) => void} enqueue
 */
export function startFx({ map, origin: o, colos, shown, serverNow, big, match, hot, overlay }) {
  const ORIGIN = /** @type {[number, number]} */ ([o.lon, o.lat]);
  const canvas = /** @type {HTMLCanvasElement} */ ($("fx"));
  const ctx = /** @type {CanvasRenderingContext2D} */ (canvas.getContext("2d"));
  let w = 0,
    h = 0;
  const size = () => {
    const dpr = Math.min(devicePixelRatio || 1, 2);
    w = canvas.clientWidth;
    h = canvas.clientHeight;
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round(h * dpr);
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    dirty = true;
    projVer++;
  };
  map.on("resize", size);
  map.on("move", () => {
    dirty = true;
    projVer++;
  });
  size();
  map.on("load", () => {
    size();
    requestAnimationFrame(frame);
  });

  // Clients this close to the origin would draw zero-length arcs; they get a ring at the origin instead.
  const isLocal = (/** @type {LiveEvent} */ e) => Math.hypot(e.lon - ORIGIN[0], e.lat - ORIGIN[1]) < 1.5;
  // Arcs stay on one world copy (Asia to North America crosses Europe, not the Pacific) so they never leave the screen.
  const route = (/** @type {LiveEvent} */ e) => {
    const c = colos[e.colo];
    return c ? arc([e.lon, e.lat], c).concat(arc(c, ORIGIN).slice(1)) : arc([e.lon, e.lat], ORIGIN);
  };

  // Batches arrive in bursts (Logpush ~30s, Instant Logs 1s), so each event plays at its real
  // request time (e.t) plus a fixed delay: the largest lateness seen recently.
  /** @param {import("./types.js").Batch} batch */
  function enqueue(batch) {
    const now = performance.now(),
      at = batch.at || serverNow();
    const events = batch.events ?? [];
    const oldest = events.reduce((m, e) => (e.t && e.t < m ? e.t : m), Infinity);
    // Back on Instant Logs after a Logpush gap: Logpush's minutes of lateness must not hold live arcs back.
    if (batch.live) lateness = lateness.filter((l) => l.live);
    if (batch.at && oldest !== Infinity) lateness.push({ at, late: at - oldest, live: !!batch.live });
    while (lateness.length && at - lateness[0].at > 180000) lateness.shift();
    dataDelay = Math.min(180000, lateness.reduce((m, l) => Math.max(m, l.late), 0) + 1000);
    const offset = now - serverNow(); // server ms to performance.now() ms
    // Events per outcome: all, and near the origin.
    /** @type {Record<string, number>} */
    const seen = {};
    /** @type {Record<string, number>} */
    const local = {};
    for (const e of events) {
      // Without a request time, spread over the next 30s; already past due, over the next second.
      let start = e.t ? e.t + dataDelay + offset : now + Math.random() * 30000;
      if (start < now) start = now + Math.random() * 1000;
      const isLoc = isLocal(e);
      seen[e.outcome] = (seen[e.outcome] || 0) + 1;
      if (isLoc) local[e.outcome] = (local[e.outcome] || 0) + 1;
      // A hidden tab never draws, so it would only pile up arcs; the counters still advance.
      if (!document.hidden) queue.push({ e, start, k: Math.random(), local: isLoc });
    }
    // Events are a sample that keeps errors first, so scale each outcome by its own sampling ratio.
    let n = 0;
    for (const [k, c] of Object.entries(local)) n += c * Math.max(1, (batch.totals?.[/** @type {import("./util.js").Outcome} */ (k)] || 0) / seen[k]);
    if (n) localSeen.push({ at, n });
    while (localSeen.length && localSeen[0].at < at - 60000) localSeen.shift(); // draw() trims too, but not while hidden
    qDirty = true;
  }

  // Adaptive quality: frame interval and live-arc cap follow measured draw cost, and the achieved
  // gap between frames, which also catches raster cost that JS timing never sees.
  let interval = 33,
    maxLive = 400;
  let costSum = 0,
    costN = 0,
    gapSum = 0,
    gapN = 0,
    lastAdapt = 0,
    lastDraw = 0;
  function adapt(/** @type {number} */ now) {
    if (now - lastAdapt < 1000 || costN === 0) return;
    const avg = costSum / costN,
      gap = gapN ? gapSum / gapN : interval;
    costSum = costN = gapSum = gapN = 0;
    lastAdapt = now;
    if (avg > interval * 0.5 || gap > interval * 2) {
      interval = Math.min(200, interval * 1.25);
      maxLive = Math.max(50, Math.floor(maxLive * 0.8));
    } else if (avg < interval * 0.15 && gap < interval * 1.5) {
      interval = Math.max(16, interval / 1.1);
      maxLive = Math.min(1000, Math.ceil(maxLive * 1.1));
    }
  }

  let wasEmpty = true,
    label = "",
    originVer = -1;
  let at0 = map.project(ORIGIN);
  // Point at fractional index f along screen points, so comet heads move smoothly between vertices.
  const at = (/** @type {Pt[]} */ pts, /** @type {number} */ f) => {
    const i = Math.min(Math.floor(f), pts.length - 2),
      u = f - i;
    return /** @type {[number, number]} */ ([pts[i].x + (pts[i + 1].x - pts[i].x) * u, pts[i].y + (pts[i + 1].y - pts[i].y) * u]);
  };
  const trace = (/** @type {Pt[]} */ pts, /** @type {number} */ a, /** @type {number} */ b) => {
    ctx.moveTo(...at(pts, a));
    for (let i = Math.floor(a) + 1; i < b; i++) ctx.lineTo(pts[i].x, pts[i].y);
    ctx.lineTo(...at(pts, b));
  };
  const circle = (/** @type {number} */ x, /** @type {number} */ y, /** @type {number} */ r) => {
    ctx.beginPath();
    ctx.arc(x, y, r, 0, 2 * Math.PI);
  };

  function draw(/** @type {number} */ now) {
    while (qHead < queue.length && now - queue[qHead].start > LIFE_MS) qHead++;
    if (qDirty || qHead > 1000) {
      queue.splice(0, qHead);
      qHead = 0;
    }
    if (qDirty) {
      qDirty = false;
      queue.sort((a, b) => a.start - b.start);
      if (queue.length > maxLive * 60) queue.length = maxLive * 60; // drop the furthest-future events, keep what plays next
    }
    const active = [];
    for (let i = qHead; i < queue.length; i++) {
      const l = queue[i];
      if (l.start > now) break; // sorted: everything after is in the future
      if (shown.apis.has(l.e.api) && shown.outcomes.has(l.e.outcome)) active.push(l);
    }
    // Over budget: thin evenly by the per-arc key, so shown arcs keep their full life.
    const keep = maxLive / active.length;
    const lanes = new Map(); // lane to live arcs on it
    for (const l of active) {
      // Errors are the alarm, so only ok and 4xx lanes get capped.
      const capped = !l.local && (l.e.outcome === "ok" || l.e.outcome === "client_error");
      l.lane ??= capped ? `${l.e.api}|${l.e.lat},${l.e.lon}|${l.e.colo}|${l.e.outcome}` : "";
      if (l.lane) lanes.set(l.lane, (lanes.get(l.lane) || 0) + 1);
    }
    const shownArcs = active.filter((l) => l.k < keep && (!l.lane || l.k < LANE_MAX / lanes.get(l.lane)));

    const cutoff = serverNow() - 60000;
    while (localSeen.length && localSeen[0].at < cutoff) localSeen.shift();
    const nLocal = localSeen.reduce((n, l) => n + l.n, 0);
    const text = nLocal ? `clients near it: ${Math.round(nLocal).toLocaleString()}/min` : "";
    if (text !== label) {
      label = text;
      dirty = true;
    }
    // The origin beacon pulses, so only a static (reduced-motion) idle frame can be skipped.
    if (reduceMotion && shownArcs.length === 0 && wasEmpty && !dirty) return;
    wasEmpty = shownArcs.length === 0;
    dirty = false;
    ctx.clearRect(0, 0, w, h);
    if (originVer !== projVer) {
      originVer = projVer;
      at0 = map.project(ORIGIN);
    }
    // Additive blending: overlapping traffic reads as brightness, not thickness.
    ctx.globalCompositeOperation = "lighter";
    const dots = new Map(); // colo code to its cached screen point
    /** @type {Map<string, [Pt[], number, number, number][]>} */
    const heads = new Map(); // color to error stretches redrawn opaque below: comet heads, or whole arcs with reduced motion
    for (const c of ERROR_ORDER) heads.set(c, []);
    // Per place and RING_MS, one ripple, plus one for an error: per-request rings summed to white blobs on busy cities.
    const rung = new Set();
    const ringOwner = (/** @type {Arc} */ l, /** @type {string} */ key) => {
      const b = `${key}|${Math.floor(l.start / RING_MS)}`;
      if (rung.has(b)) return false;
      rung.add(b);
      return true;
    };
    for (const l of shownArcs) {
      const p = (now - l.start) / LIFE_MS;
      const hi = match(l.e); // undefined: no selection; true/false: selected or dimmed
      const a = Math.min(1, 2 - 2 * p) * (hi === false ? 0.3 : 1); // full strength for the first half, then fade
      const n = l.lane ? lanes.get(l.lane) : 0;
      const wide = (hi ? 2 : 1) * (n > LANE_MAX ? Math.min(3, 1 + Math.log10(n / LANE_MAX)) : 1); // selected or busy: wider
      const color = OUTCOMES[l.e.outcome]?.color ?? "#ffffff";
      const err = l.e.outcome === "server_error" || l.e.outcome === "edge_error";
      const ring = err ? 0.6 : 0.2; // ripple strength: faint unless an error, so errors stand out
      ctx.strokeStyle = color;
      ctx.lineWidth = 1.5 * wide;
      if (l.local) {
        // traffic from next to the origin: a ring at the origin instead of a zero-length arc
        if (!ringOwner(l, `origin|${err}`)) continue;
        ctx.globalAlpha = ring * a;
        circle(at0.x, at0.y, reduceMotion ? 10 : 4 + 22 * p);
        ctx.stroke();
        continue;
      }
      l.path ??= route(l.e);
      if (l.pv !== projVer) {
        l.pv = projVer;
        l.pts = l.path.map((c) => map.project(c));
      }
      const pts = /** @type {Pt[]} */ (l.pts),
        end = pts.length - 1;
      /** @type {[number, number] | null} */
      let head = null; // the stretch an error redraws opaque below
      if (reduceMotion) {
        ctx.globalAlpha = 0.35 * a; // whole arcs, dimmer than comets: "lighter" sums shared trunks to white
        ctx.beginPath();
        trace(pts, 0, end);
        ctx.stroke();
        // A whole opaque arc paints the trunk it shares with other routes, so only a hot route's errors:
        // one sampled 5xx on a healthy trunk, a 4xx or a block stays blended.
        if (err && hot(l.e)) head = [0, end];
      } else {
        // Comet: the head reaches the origin at 2/3 of its life, then the tail drains into it.
        const hd = Math.min(1, p * 1.5) * end,
          t0 = Math.min(1, Math.max(0, p * 1.5 - 0.35)) * end;
        if (hd - t0 > 0.01) {
          ctx.beginPath();
          trace(pts, t0, hd);
          ctx.lineWidth = 5 * wide;
          ctx.globalAlpha = 0.05 * a;
          ctx.stroke(); // glow (shadowBlur is far too slow per arc)
          ctx.lineWidth = 1.5 * wide;
          ctx.globalAlpha = 0.25 * a;
          ctx.stroke(); // tail
          ctx.beginPath();
          trace(pts, Math.max(t0, hd - 0.8), hd);
          ctx.lineWidth = 2.5 * wide;
          ctx.globalAlpha = 0.7 * a;
          ctx.stroke(); // head
          head = [Math.max(t0, hd - 0.8), hd];
        }
        if (ringOwner(l, `${l.e.lat},${l.e.lon}|${err}`)) {
          ctx.lineWidth = 1.5;
          ctx.globalAlpha = ring * (1 - p);
          circle(pts[0].x, pts[0].y, 2 + 10 * p);
          ctx.stroke();
        }
      }
      if (head && l.e.outcome !== "ok" && hi !== false && (reduceMotion || a > 0.5)) {
        if (!heads.has(color)) heads.set(color, []);
        heads.get(color)?.push([pts, ...head, a]);
      }
      if (pts.length > 13) dots.set(l.e.colo, pts[12]); // routed via a colo: arc() point 12 is the colo
    }
    ctx.globalCompositeOperation = "source-over";
    // "lighter" sums busy lanes to white; errors go on top unblended so they keep their hue.
    // Comet heads take one stroke per color; with reduced motion each whole arc takes one, to fade with its life.
    ctx.lineWidth = 2;
    for (const [color, segs] of heads) {
      ctx.strokeStyle = color;
      ctx.beginPath();
      for (const [pts, s, e, a] of segs) {
        trace(pts, s, e);
        if (!reduceMotion) continue;
        ctx.globalAlpha = 0.9 * a;
        ctx.stroke();
        ctx.beginPath();
      }
      ctx.globalAlpha = 0.9;
      ctx.stroke();
    }
    ctx.globalAlpha = 0.6;
    ctx.fillStyle = ctx.strokeStyle = "#ffffff";
    ctx.beginPath();
    for (const { x, y } of dots.values()) {
      ctx.moveTo(x + 2.5, y);
      ctx.arc(x, y, 2.5, 0, 2 * Math.PI);
    }
    ctx.fill();

    // Origin beacon, so arcs visibly land somewhere.
    const beat = reduceMotion ? 0.3 : (now % 2000) / 2000;
    ctx.globalAlpha = 0.9;
    circle(at0.x, at0.y, 3);
    ctx.fill();
    ctx.globalAlpha = 0.5 * (1 - beat);
    ctx.lineWidth = 1.5;
    circle(at0.x, at0.y, 5 + 10 * beat);
    ctx.stroke();
    const px = big ? 18 : 12,
      flip = at0.x > w - 200; // near the right edge (phones), label to the left
    ctx.font = `${px}px system-ui, sans-serif`;
    ctx.textAlign = flip ? "right" : "left";
    ctx.textBaseline = "top";
    ctx.lineWidth = 3;
    ctx.strokeStyle = BG;
    ctx.globalAlpha = 0.9;
    const x = at0.x + (flip ? -14 : 14);
    for (const [i, t] of [o.label ?? "", label].entries()) {
      if (!t) continue;
      const y = at0.y + 10 + i * px * 1.25;
      ctx.strokeText(t, x, y);
      ctx.fillText(t, x, y);
    }
    overlay(ctx);
    ctx.globalAlpha = 1;
  }

  function frame(/** @type {number} */ t) {
    requestAnimationFrame(frame);
    if (t - lastDraw < interval) return;
    if (t - lastDraw < 1000) {
      // longer: the tab was hidden
      gapSum += t - lastDraw;
      gapN++;
    }
    lastDraw = t;
    const start = performance.now();
    try {
      draw(t);
    } catch (err) {
      console.error(err); // one bad frame must not stop the animation
    }
    costSum += performance.now() - start;
    costN++;
    adapt(t);
  }
  return enqueue;
}

/** A quadratic arc from `from` to `to`, lifted in proportion to its length. */
function arc(/** @type {[number, number]} */ [x0, y0], /** @type {[number, number]} */ [x1, y1], steps = 12) {
  const lift = Math.hypot(x1 - x0, y1 - y0) * 0.2;
  const cx = (x0 + x1) / 2,
    cy = Math.min(80, (y0 + y1) / 2 + lift);
  /** @type {[number, number][]} */
  const pts = [];
  for (let i = 0; i <= steps; i++) {
    const t = i / steps,
      u = 1 - t;
    pts.push([u * u * x0 + 2 * u * t * cx + t * t * x1, u * u * y0 + 2 * u * t * cy + t * t * y1]);
  }
  return pts;
}
