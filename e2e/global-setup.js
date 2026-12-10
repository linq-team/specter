// Builds the sample sender once and posts a first batch, so /api/summary has a hot route
// (the sender always includes Denver via DEN, mostly 500s) before any page loads. Also builds the
// server twice, for tests that stop it or deploy a different build on the same port.
import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { baseURL } from "./playwright.config.js";

const root = fileURLToPath(new URL("..", import.meta.url));
export const bin = (/** @type {string} */ name) => fileURLToPath(new URL(`./.bin/${name}`, import.meta.url));
export const sender = bin("send-sample");

export const sendSample = (count = 300, origin = baseURL) => execFileSync(sender, [`${origin}/ingest`, String(count)], { encoding: "utf8" }).trim();

export default function setup() {
  const go = (/** @type {string[]} */ ...args) => execFileSync("go", args, { cwd: root, stdio: "inherit" });
  go("build", "-o", sender, "./scripts/send-sample");
  // "specter-old" is another build tag whose app.js also sets window.specterOld, so a test can tell
  // which build's code runs.
  go("build", "-o", bin("specter"), "./cmd/specter");
  const css = `${root}web/style.css`;
  const app = `${root}web/app.js`;
  writeFileSync(bin("old.css"), `${readFileSync(css, "utf8")}/* old build */\n`);
  writeFileSync(bin("old.js"), `${readFileSync(app, "utf8")}window.specterOld = true;\n`);
  writeFileSync(bin("overlay.json"), JSON.stringify({ Replace: { [css]: bin("old.css"), [app]: bin("old.js") } }));
  go("build", "-overlay", bin("overlay.json"), "-o", bin("specter-old"), "./cmd/specter");
  const status = sendSample(400);
  if (!status.startsWith("2")) throw new Error(`seeding /ingest failed: ${status}`);
}
