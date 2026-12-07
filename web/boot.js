// @ts-check
// The page's entry point, outside the app's module graph. If any module fails to load or run (a network
// blip, a browser too old for the code, a reload that mixed two deploys' files), nothing in the graph is
// left to retry, so this reloads the page once the server answers, backing off while loads keep failing.

/**
 * The build HEAD /boot.js reports: its tag, "" for a 200 without one (a pod in its first minute holds it
 * back), "signin" for a redirect (an auth proxy's login), or null when nothing usable answers: down, or a
 * proxy's error page.
 * @returns {Promise<string | null>}
 */
export async function serverBuild() {
  try {
    // A script, not the page: CDNs such as Cloudflare strip ETag from HTML but not from scripts, and
    // every file carries the same build tag. Unversioned, unlike the quoted paths the server adds this
    // build's ?v= to: a pod of another build answers those with 404.
    const r = await fetch(new URL(import.meta.url).pathname, { method: "HEAD", cache: "no-store", redirect: "manual" });
    if (r.type === "opaqueredirect") return "signin";
    // Weak, and gzip's variant ("…-gz"), mark the same build; strip both so they compare equal.
    return r.status === 200 ? (r.headers.get("ETag")?.replace(/^W\//, "").replace(/-gz"$/, '"') ?? "") : null;
  } catch {
    return null; // offline
  }
}

const sleep = (/** @type {number} */ ms) => new Promise((r) => setTimeout(r, ms * (0.5 + Math.random() / 2)));
let reloading = false;

/**
 * Reloads once HEAD /boot.js answers as Specter, probing with backoff until then, so a page never reloads
 * onto an error page that has no script to try again. Stops waiting when `still()` turns false.
 */
export async function reloadWhenUp(still = () => true) {
  if (reloading) return;
  reloading = true;
  let bare = 0; // since when HEAD /boot.js has answered 200 without a tag
  for (let wait = 10000; ; wait = Math.min(wait * 2, 60000)) {
    await sleep(wait);
    if (!still()) break;
    const tag = await serverBuild();
    bare = tag === "" ? bare || Date.now() : 0;
    // A sign-in redirect counts as up: the login page signs the kiosk back in. A 200 untagged for longer
    // than any pod's hold means something in front strips the tag, and Specter is up anyway. So a failure
    // in a new pod's first minute heals up to about 100s later.
    if (tag || (bare && Date.now() - bare > 90000)) return location.reload();
  }
  reloading = false;
}

const FAILURES = "specter-boot-failures";
let failures = 0;
try {
  failures = Number(sessionStorage.getItem(FAILURES)) || 0;
} catch {
  // storage blocked: every retry waits the shortest backoff
}

/**
 * For a page that failed to load or start: reloads once the server answers, backing off across reloads,
 * up to 5 minutes, so a browser that can never run the page does not reload nonstop. Safe to call twice.
 */
export function retryLoad(still = () => true) {
  try {
    sessionStorage.setItem(FAILURES, String(failures + 1));
  } catch {}
  setTimeout(() => reloadWhenUp(still), Math.min(10000 * (2 ** failures - 1), 300000));
}

/** The page is up and drawing, so the next failure starts the backoff over. */
export function started() {
  try {
    sessionStorage.removeItem(FAILURES);
  } catch {}
}

import("/app.js").catch((err) => {
  console.error("could not load the page, retrying:", err);
  const status = document.getElementById("status");
  if (status) status.textContent = `could not load the page (${err?.message ?? err}), retrying`;
  retryLoad();
});
