// @ts-check
// Wall-display mode: /?kiosk=1#US stays on its view. ?cycle=seconds rotates through the views, ?clock=24 for a 24h clock.
import { $, MINUTES, paint, setText } from "/util.js";

const q = new URLSearchParams(location.search);
export const kiosk = q.get("kiosk") === "1";

/**
 * Shows the wall display and returns its setters, or null outside kiosk mode.
 * @param {(name: string) => void} showView
 * @param {string[]} views in cycle order
 * @param {string} view the one showing now
 */
export function initKiosk(showView, views, view) {
  if (!kiosk) return null;
  document.body.classList.add("kiosk");
  $("kiosk").hidden = false;
  const strip = $("kiosk-strip"),
    hot = $("kiosk-hot"),
    banner = $("kiosk-banner");
  const [clock, lag] = $("kiosk-when").children;
  const stats = /** @type {HTMLElement[]} */ ([...strip.querySelectorAll("b[data-k]")]);
  const hotCells = [...hot.querySelectorAll("b")];
  paint(strip);
  setText($("kiosk-hot-title"), `Most server errors, last ${MINUTES} min`);

  const fmt = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit", hour12: q.get("clock") === "24" ? false : undefined });
  const tick = () => setText(clock, fmt.format(new Date()));
  tick();
  setInterval(tick, 1000);

  const secs = Number(q.get("cycle")); // absent, 0 or not a number: stay put
  if (secs > 0) {
    let i = Math.max(0, views.indexOf(view));
    setInterval(() => {
      i = (i + 1) % views.length;
      showView(views[i]);
    }, secs * 1000);
  }

  // The lock drops whenever the page is hidden, so take it again on return.
  const wake = () => navigator.wakeLock?.request("screen").catch(() => {});
  wake();
  document.addEventListener("visibilitychange", () => document.visibilityState === "visible" && wake());

  /** @type {ReturnType<typeof setTimeout>} */
  let idle;
  const poke = () => {
    document.body.classList.remove("idle");
    clearTimeout(idle);
    idle = setTimeout(() => document.body.classList.add("idle"), 3000);
  };
  addEventListener("pointermove", poke);
  poke();

  return {
    /**
     * One full minute of outcomes, or null when disconnected or stale: the strip then dims and
     * shows "--" instead of zeros that would look like a healthy, quiet system.
     * @param {Record<string, number> | null} sum
     * @param {string} delay
     */
    counts(sum, delay) {
      strip.classList.toggle("stale", !sum);
      const total = Object.values(sum ?? {}).reduce((a, b) => a + b, 0);
      for (const b of stats) setText(b, sum ? (b.dataset.k === "total" ? total : sum[b.dataset.k ?? ""] || 0).toLocaleString() : "--");
      setText(lag, delay);
    },
    /** One value per #kiosk-hot cell, or null when no route is hot (the row then hides). */
    hot(/** @type {string[] | null} */ vals) {
      hot.hidden = !vals;
      for (const [i, v] of (vals ?? []).entries()) setText(hotCells[i], v);
    },
    /** The panel's status line, but only when something is wrong or the feed is quiet ("" hides it). */
    banner(/** @type {string} */ text) {
      banner.hidden = !text;
      setText(banner, text);
    },
  };
}
