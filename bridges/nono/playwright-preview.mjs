import { spawn } from "node:child_process";
import { createRequire } from "node:module";
import { setTimeout as delay } from "node:timers/promises";

const [modulePath, payload, executable, ...args] = process.argv.slice(2);
const request = JSON.parse(payload);
const origin = `http://127.0.0.1:${process.env.PORT}`;
const target = new URL(request.path, origin);
if (target.origin !== origin) throw new Error("Browser preview requires a local URL path");

const { chromium } = createRequire(import.meta.url)(modulePath);
const app = spawn(executable, args, { stdio: ["ignore", "ignore", "inherit"] });
let startError;
app.on("error", (err) => {
  startError = err;
});
app.unref();
let browser;

try {
  const deadline = Date.now() + 20000;
  for (;;) {
    if (startError) throw startError;
    if (app.exitCode !== null || app.signalCode !== null)
      throw new Error("Preview command exited before serving");
    const ready = await fetch(target, {
      redirect: "manual",
      signal: AbortSignal.timeout(600),
    }).catch(() => null);
    if (ready) {
      await ready.body?.cancel();
      break;
    }
    if (Date.now() > deadline) throw new Error("Preview command did not serve the assigned port");
    await delay(100);
  }
  browser = await chromium.launch({ timeout: 12000 });
  const page = await browser.newPage({
    viewport: { width: request.width, height: request.height },
    serviceWorkers: "block",
  });
  await page.context().route("**/*", (route) => {
    return new URL(route.request().url()).origin === origin ? route.continue() : route.abort();
  });
  page.setDefaultTimeout(3000);
  await page.goto(target.href, { timeout: 10000, waitUntil: "domcontentloaded" });
  for (const action of request.actions ?? []) {
    const locator = page.locator(action.selector);
    switch (action.kind) {
      case "click":
        await locator.click();
        break;
      case "fill":
        await locator.fill(action.value ?? "");
        break;
      case "press":
        await locator.press(action.value);
        break;
      default:
        throw new Error("Unsupported browser preview action");
    }
  }
  const pageURL = new URL(page.url());
  if (pageURL.origin !== origin) throw new Error("Preview navigation left the local project");
  process.stdout.write(
    JSON.stringify({
      path: pageURL.pathname + pageURL.search + pageURL.hash,
      title: (await page.title()).slice(0, 500),
      snapshot: (await page.locator("body").ariaSnapshot()).slice(0, 12000),
    }),
  );
} finally {
  try {
    await browser?.close();
  } finally {
    app.kill();
  }
}
