// @ts-check
// Small helpers every module shares, plus the outcome palette the server's events use.

export const OUTCOMES = {
  ok: { label: "OK", color: "#3fe0d0" },
  client_error: { label: "4xx", color: "#ffd84a" },
  server_error: { label: "5xx", color: "#e6337a" },
  edge_error: { label: "Edge error", color: "#ff7f11" },
  mitigated: { label: "Blocked at edge", color: "#8f88ff" },
};
/** @typedef {keyof typeof OUTCOMES} Outcome */

// /api/summary is fed by Logpush, which lands up to ~155s late, so a minute is final only this long after it ends.
export const LOGPUSH_LAG = 160000;
// The window /api/summary is asked for: hot routes, the card and {from}/{to} in links.
export const MINUTES = 15;

/** The element with this id. Markup and code ship together, so a missing one is a bug worth failing on. */
export function $(/** @type {string} */ id) {
  const el = document.getElementById(id);
  if (!el) throw new Error(`#${id} is missing from index.html`);
  return el;
}

/** Only touches the DOM on change, so an aria-live region is not re-announced every second. */
export function setText(/** @type {Element} */ el, /** @type {string} */ text) {
  if (el.textContent !== text) el.textContent = text;
}

export const num = (/** @type {number | undefined} */ n) => (n ?? 0).toLocaleString();
export const pct = (/** @type {number} */ a, /** @type {number} */ b) => (b ? Math.round((100 * a) / b) : 0);
export const short = new Intl.NumberFormat(undefined, { notation: "compact", maximumFractionDigits: 1 });

/**
 * Gives every [data-k] element under root its outcome's color as --c, which CSS turns into a swatch
 * or text color. The CSP forbids inline style attributes; the CSSOM is fine.
 */
export function paint(/** @type {ParentNode} */ root) {
  for (const el of /** @type {NodeListOf<HTMLElement>} */ (root.querySelectorAll("[data-k]"))) {
    const color = OUTCOMES[/** @type {Outcome} */ (el.dataset.k)]?.color;
    if (color) el.style.setProperty("--c", color);
  }
}

/**
 * A config URL with {name} placeholders filled from vals (URL-encoded; unknown names stay as written),
 * or "" unless it is http(s): a `javascript:` link from config must never become a link.
 * @param {string} url @param {Record<string, unknown>} vals
 */
export function fillUrl(url, vals) {
  const filled = url.replace(/\{(\w+)\}/g, (m, k) => (Object.hasOwn(vals, k) ? encodeURIComponent(String(vals[k] ?? "")) : m));
  try {
    return /^https?:$/.test(new URL(filled).protocol) ? filled : "";
  } catch {
    return "";
  }
}

/** Markup that html`` produced, so nesting it does not escape it twice. */
class Html {
  constructor(/** @type {string} */ s) {
    this.s = s;
  }
  toString() {
    return this.s;
  }
}
/** @param {unknown} v @returns {string} */
const esc = (v) =>
  v instanceof Html
    ? v.s
    : Array.isArray(v)
      ? v.map(esc).join("")
      : v == null || v === false
        ? ""
        : String(v).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);

// Values in attributes are safe only inside double quotes (href="${url}"), so keep every attribute quoted.
/** Tagged template that escapes every value, so server and config strings can never become markup. */
export const html = (/** @type {TemplateStringsArray} */ strings, /** @type {unknown[]} */ ...values) =>
  new Html(strings.reduce((out, s, i) => out + esc(values[i - 1]) + s));

/**
 * Renders markup into el by patching only the nodes that changed, so a refresh every few seconds
 * keeps focus, scroll position and text selection. Listeners belong on el (delegated), since
 * replaced nodes do not keep theirs. Matching is by position, not identity: if rows reorder, a
 * focused row stays focused but now shows whichever item moved into its place.
 * @param {Element} el
 * @param {Html} markup
 */
export function render(el, markup) {
  const t = document.createElement("template");
  t.innerHTML = markup.s;
  patch(el, t.content);
}
/** @param {Node} to @param {Node} from */
function patch(to, from) {
  const want = [...from.childNodes];
  for (const [i, n] of want.entries()) {
    const cur = to.childNodes[i];
    if (!cur) to.appendChild(n);
    else if (cur.isEqualNode(n)) continue;
    else if (cur instanceof Element && n instanceof Element && cur.tagName === n.tagName) {
      for (const { name } of [...cur.attributes]) if (!n.hasAttribute(name)) cur.removeAttribute(name);
      for (const { name, value } of n.attributes) if (cur.getAttribute(name) !== value) cur.setAttribute(name, value);
      patch(cur, n);
    } else cur.replaceWith(n);
  }
  while (to.childNodes.length > want.length) to.lastChild?.remove();
}

/** The URL hash is "View&key=value&...": the view first (a bare #US still works), then filters and selection. */
export function readHash() {
  const [view, ...rest] = location.hash.slice(1).split("&");
  let name = "";
  try {
    name = decodeURIComponent(view);
  } catch {
    // a mangled link (#%E0) opens the home view instead of killing the page
  }
  return { view: name, query: new URLSearchParams(rest.join("&")) };
}
