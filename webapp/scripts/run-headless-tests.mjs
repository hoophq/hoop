// Runs the `:headless-test` shadow-cljs build in headless Chrome. Exits 1 on
// a failed test or an uncaught page error. `npm test` builds it first.
// Uses the installed Chrome, or the binary in CHROME_BIN.
import path from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright-core";

const testDir = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "../target/headless-test",
);
// The page loads /js/test.js, so it needs an origin. Requests to this one
// are answered from testDir and never reach the network.
const origin = "http://headless-test.invalid";

const browser = await chromium.launch(
  process.env.CHROME_BIN
    ? { executablePath: process.env.CHROME_BIN }
    : { channel: "chrome" },
);
try {
  const page = await browser.newPage();
  page.on("console", (msg) => console.log(msg.text()));
  await page.route(`${origin}/**`, (route) =>
    route.fulfill({
      path: path.join(testDir, new URL(route.request().url()).pathname),
    }),
  );
  const pageError = new Promise((_, reject) => page.on("pageerror", reject));
  await page.goto(`${origin}/index.html`);
  const result = await Promise.race([
    page
      .waitForFunction(() => window.hoopTestResult, null, { timeout: 120_000 })
      .then((handle) => handle.jsonValue()),
    pageError,
  ]);
  console.log(
    `Tests: ${result.test}, passed assertions: ${result.pass}, ` +
      `failures: ${result.fail}, errors: ${result.error}`,
  );
  process.exitCode = result.fail + result.error > 0 ? 1 : 0;
} catch (err) {
  console.error(err);
  process.exitCode = 1;
} finally {
  await browser.close();
}
