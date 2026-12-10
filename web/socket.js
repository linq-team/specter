// @ts-check
// The live feed: one websocket to /ws that reconnects with backoff, keeps the server's clock,
// and reloads the page when a reconnect finds a new deploy.
import { serverBuild } from "/boot.js";

export let connected = false;
export let downSince = Date.now(); // wall ms the feed went down (or the page loaded), 0 while it delivers
export let lastBatchWall = 0; // wall ms of the last batch (heartbeats don't count)
let skew = Infinity; // viewer clock minus server clock, ms: the smallest gap seen since connecting
export const serverNow = () => Date.now() - (skew === Infinity ? 0 : skew);

// This code's build: the server loads each file with its build tag as ?v=. Its ETag holds the same tag,
// maybe weak (W/"…") or as gzip's variant ("…-gz").
const build = new URL(import.meta.url).searchParams.get("v") ?? "";
let recheck = 0;
// Open tabs and kiosks never refetch their JS, so reload when a reconnect finds a new deploy.
// No tag (down, signed out) is no answer: the next reconnect asks again. A new pod holds its tag for
// its first minute, when the page reconnects after a deploy, so ask again after it, not an hour later.
async function checkBuild(tries = 3) {
  const tag = await serverBuild();
  if (tag === "" && tries) {
    clearTimeout(recheck);
    recheck = setTimeout(checkBuild, 60000 + Math.random() * 30000, tries - 1);
  }
  if (!tag || tag === "signin") return;
  if (!tag.includes(build)) location.reload();
}

/**
 * @param {object} o
 * @param {(batch: import("./types.js").Batch) => void} o.onBatch
 * @param {(text: string) => void} o.onStatus "live", or why the feed is down
 * @param {string} o.name the product name, for "too many … tabs"
 */
export function connect({ onBatch, onStatus, name }) {
  // failures counts closes in a row that never delivered a message; lastAt skips batches
  // the server replays on reconnect that were already played.
  let backoff = 1000,
    failures = 0,
    lastAt = 0,
    lastMsgWall = 0;
  let drop = () => {};

  const open = () => {
    let got = false,
      done = false,
      openedAt = 0;
    const ws = new WebSocket(`${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/ws`);
    const closed = (/** @type {number} */ code) => {
      if (done) return;
      done = true;
      connected = false;
      downSince ||= Date.now();
      if (!got) failures++;
      // Only a socket that lasted resets the backoff: a proxy that closes each one at once must not get a tight loop.
      const lasted = got && Date.now() - openedAt > 60000;
      if (lasted) backoff = 1000;
      if (code === 1000 && lasted) {
        // session lifetime: reconnect quietly
        setTimeout(() => connected || onStatus("reconnecting"), 3000);
        setTimeout(open, 250 + Math.random() * 500);
        return;
      }
      // 4429: the server's per-person cap. 1008: this viewer fell behind. Repeated silent failures
      // are an outage or an expired sign-in; the page cannot tell which, so it says both.
      onStatus(
        code === 4429
          ? `paused: too many ${name} tabs open, close one`
          : code === 1008
            ? "reconnecting (connection too slow)"
            : failures >= 4
              ? "reconnecting: server unreachable (reload if your sign-in expired)"
              : "reconnecting",
      );
      setTimeout(open, backoff * (0.5 + Math.random() / 2));
      backoff = Math.min(backoff * 2, 30000);
    };
    // A half-open socket may take minutes to fire close, so don't wait for it.
    drop = () => {
      ws.close();
      closed(1006);
    };
    ws.addEventListener("open", () => {
      openedAt = Date.now();
      connected = true;
      skew = Infinity;
      lastMsgWall = Date.now();
      // The replay of the last minute gets 5s to bring a batch before the feed reads as quiet, so an
      // outage's last counts never pass for live. Not when the feed was quiet before it went down: it stays so.
      if (!lastBatchWall || downSince - lastBatchWall < 60000) lastBatchWall = Math.max(lastBatchWall, Date.now() - 55000);
      onStatus("live");
      checkBuild();
    });
    ws.addEventListener("message", (m) => {
      if (!got) {
        got = true;
        failures = 0;
        downSince = 0;
      }
      lastMsgWall = Date.now();
      /** @type {import("./types.js").Batch} */
      let batch;
      try {
        batch = JSON.parse(m.data);
      } catch {
        return; // a malformed frame is not worth the connection
      }
      if (!batch.events && !batch.totals) return; // heartbeat: liveness only
      if (batch.at && batch.at <= lastAt) return;
      lastAt = batch.at || lastAt;
      lastBatchWall = Date.now();
      if (batch.at) skew = Math.min(skew, lastBatchWall - batch.at);
      onBatch(batch);
    });
    ws.addEventListener("close", (ev) => closed(ev.code));
  };
  open();
  // The server heartbeats every 30s, so two silent minutes means the socket is dead.
  setInterval(() => connected && Date.now() - lastMsgWall > 120000 && drop(), 10000);
}
