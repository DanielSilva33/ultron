// The README's picture: the board of the mock build, so sample data only. The
// clock stands still and the mock is seeded: two runs draw the same picture.
//   npm run build:mock && ULTRON_PLAYWRIGHT=/Users/alice/qa/node_modules/playwright node scripts/readme-picture.mjs [FILE]
// Playwright is not a dependency (as in e2e/smoke.mjs). Uses the local Chrome.
import { spawn } from "node:child_process";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { statSync } from "node:fs";

const require = createRequire(import.meta.url);
const { chromium } = require(process.env.ULTRON_PLAYWRIGHT || "playwright");
const PORT = Number(process.env.PICTURE_PORT || 4741);
const BASE = `http://127.0.0.1:${PORT}/`;
const OUT = process.argv[2] || fileURLToPath(new URL("../../docs/board.png", import.meta.url));
// The README shows it 900 wide: twice the pixels, under 300 KB.
const SHOWN = 900;
const VIEW = { width: 1440, height: 900 };
const MAX = 300 * 1024;

const web = fileURLToPath(new URL("..", import.meta.url));
const vite = fileURLToPath(new URL("../node_modules/vite/bin/vite.js", import.meta.url));
const server = spawn(process.execPath, [vite, "preview", "--outDir", "dist-mock", "--host", "127.0.0.1", "--port", String(PORT), "--strictPort"], { cwd: web, stdio: "ignore" });
let gone = false;
server.on("exit", () => (gone = true));

let browser;
try {
  for (let i = 0; ; i++) {
    if (gone || i > 50) throw new Error(`no preview on port ${PORT}: is it taken, or dist-mock/ missing?`);
    if (await fetch(BASE).then((r) => r.ok, () => false)) break;
    await new Promise((r) => setTimeout(r, 200));
  }
  if (gone) throw new Error(`port ${PORT} is another program's`);
  browser = await chromium.launch({ channel: "chrome" });
  const page = await browser.newPage({ viewport: VIEW, deviceScaleFactor: (2 * SHOWN) / VIEW.width, reducedMotion: "reduce", timezoneId: "UTC", locale: "en-GB" });
  await page.route((url) => url.hostname !== "127.0.0.1", (r) => r.abort());
  await page.clock.install({ time: new Date("2026-01-15T14:00:00Z") });
  await page.goto(`${BASE}#/kanban/demo-app`);
  await page.clock.runFor(1_000); // the mock answers after 220 ms, its first tick comes at 1.6 s
  await page.locator(".task").first().waitFor();
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({ path: OUT });
  const { size } = statSync(OUT);
  console.log(`${OUT}: ${2 * SHOWN} wide, ${Math.round(size / 1024)} KB`);
  if (size > MAX) throw new Error("over 300 KB");
} catch (e) {
  console.error(`readme-picture: ${e.message}`);
  process.exitCode = 1;
} finally {
  await browser?.close();
  server.kill();
}
