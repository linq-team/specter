// Runs the real Go server with the example config and drives it in every major browser engine.
// `npm test` uses Chromium, Firefox and WebKit (Safari's engine). Set E2E_BRANDED=1 to add
// installed Google Chrome and Microsoft Edge (CI installs both).
import { availableParallelism } from "node:os";
import { defineConfig, devices } from "@playwright/test";

const port = Number(process.env.E2E_PORT || 18181);
export const baseURL = `http://127.0.0.1:${port}`;

// Headless Chromium no longer falls back to software WebGL on its own; MapLibre needs it.
const chromium = { launchOptions: { args: ["--enable-unsafe-swiftshader", "--use-angle=swiftshader"] } };
// Headless Firefox on Linux has no GL context at all, so CI runs it headed under Xvfb
// (E2E_HEADED_FIREFOX=1) with software WebGL forced past the blocklist.
const firefox = {
  headless: !process.env.E2E_HEADED_FIREFOX,
  launchOptions: { firefoxUserPrefs: { "webgl.force-enabled": true } },
};
const desktop = { viewport: { width: 1440, height: 900 } };

export default defineConfig({
  testDir: ".",
  outputDir: "results",
  fullyParallel: true,
  // Playwright's default of half the cores, but at most 4: every page reaches the server as 127.0.0.1,
  // one viewer, and the example config admits 5 tabs per viewer, so more pages at once get 4429.
  workers: Math.min(4, Math.ceil(availableParallelism() / 2)),
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["github"], ["html", { open: "never" }]] : [["list"], ["html", { open: "never" }]],
  globalSetup: "./global-setup.js",
  // CI retries once; the retry records a trace, so a flake that passes on retry is still visible.
  use: { baseURL, trace: process.env.CI ? "on-first-retry" : "retain-on-failure", screenshot: "only-on-failure" },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"], ...desktop, ...chromium } },
    { name: "firefox", use: { ...devices["Desktop Firefox"], ...desktop, ...firefox } },
    { name: "webkit", use: { ...devices["Desktop Safari"], ...desktop } },
    { name: "mobile", use: { ...devices["iPhone 15"] } }, // WebKit at phone size: the panel layout changes
    ...(process.env.E2E_BRANDED
      ? [
          { name: "chrome", use: { ...devices["Desktop Chrome"], ...desktop, ...chromium, channel: "chrome" } },
          { name: "edge", use: { ...devices["Desktop Edge"], ...desktop, ...chromium, channel: "msedge" } },
        ]
      : []),
  ],
  webServer: {
    command: "go run ./cmd/specter",
    cwd: "..",
    url: `${baseURL}/healthz`,
    env: { SPECTER_ADDR: `127.0.0.1:${port}`, SPECTER_CONFIG: "examples/config.example.json", SPECTER_ALLOW_OPEN_INGEST: "1" },
    reuseExistingServer: false, // a stale server on the port would test old code; pick another with E2E_PORT
    timeout: 120_000,
    stdout: "ignore",
    stderr: "pipe",
  },
});
