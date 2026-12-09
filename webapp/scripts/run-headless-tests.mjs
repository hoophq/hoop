// Runs the `:headless-test` shadow-cljs build in headless Chrome. Exits 1 on
// a failed test, when no test ran, or on an uncaught page error, including
// one after the result or during teardown. `npm test` builds it first.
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

// Every uncaught page error, recorded until the browser is closed. The first
// one also ends the wait for the result.
const pageErrors = [];
let failed = false;

const browser = await chromium.launch(
  process.env.CHROME_BIN
    ? { executablePath: process.env.CHROME_BIN }
    : { channel: "chrome" },
);
try {
  const page = await browser.newPage();
  page.on("console", (msg) => console.log(msg.text()));
  const firstPageError = new Promise((_, reject) =>
    page.on("pageerror", (err) => {
      pageErrors.push(err);
      reject(err);
    }),
  );
  firstPageError.catch(() => {});
  await page.route(`${origin}/**`, (route) =>
    route.fulfill({
      path: path.join(testDir, new URL(route.request().url()).pathname),
    }),
  );
  await page.goto(`${origin}/index.html`);
  const result = await Promise.race([
    page
      .waitForFunction(() => window.hoopTestResult, null, { timeout: 120_000 })
      .then((handle) => handle.jsonValue()),
    firstPageError,
  ]);
  console.log(
    `Tests: ${result.test}, passed assertions: ${result.pass}, ` +
      `failures: ${result.fail}, errors: ${result.error}`,
  );
  if (result.test === 0) {
    console.error("No test ran: the headless-test build ran no deftest.");
    failed = true;
  }
  if (result.fail + result.error > 0) {
    failed = true;
  }
} catch (err) {
  if (!pageErrors.includes(err)) {
    console.error(err);
  }
  failed = true;
} finally {
  await browser.close();
}

for (const err of pageErrors) {
  console.error("Uncaught page error:", err);
}
process.exitCode = failed || pageErrors.length > 0 ? 1 : 0;
