// Smoke: the mock build's Overview renders with zero console errors, the
// board draws its six columns, filters, narrows to a project and fits a phone,
// the runs list filters and opens its drawer, and the Ultron screen
// paints its particle sphere. The page is served under the brain's CSP. Run after `npm run build:mock` (serves dist-mock/).
// Playwright is not a dependency: point ULTRON_PLAYWRIGHT at an install
// (e.g. /Users/alice/qa/node_modules/playwright). Uses the local Chrome.
import { spawn } from "node:child_process";
import { createRequire } from "node:module";
import { mkdirSync } from "node:fs";

const require = createRequire(import.meta.url);
const { chromium } = require(process.env.ULTRON_PLAYWRIGHT || "playwright");
const PORT = Number(process.env.SMOKE_PORT || 4731);
const BASE = `http://127.0.0.1:${PORT}/`;
const SHOTS = process.env.SHOT_DIR;
// The brain's policy (internal/transport/http/router.go): vite preview sends none.
const CSP = "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'";

const server = spawn("npx", ["vite", "preview", "--outDir", "dist-mock", "--host", "127.0.0.1", "--port", String(PORT), "--strictPort"], { stdio: "ignore" });
const fail = (msg) => {
  console.error(`smoke: FAIL ${msg}`);
  process.exitCode = 1;
};
// The page answers a key a moment later on a loaded machine: both wait up to 2 s, then say what they see.
const closed = (l) => l.waitFor({ state: "detached", timeout: 2000 }).then(() => true, () => false);
const hasFocus = async (l) => {
  for (let i = 0; i < 40; i++) {
    if (await l.evaluate((e) => e === document.activeElement)) return true;
    await l.page().waitForTimeout(50);
  }
  return false;
};

// What a sphere shows on the page (a WebGL canvas cannot be read back, so this reads a screenshot, decoded on a
// blank page): lit pixels, and the share of them that is cool (calm), amber, red or grey; the near-white pixels outside
// the shell, where only a runner is; plus a hash of all of it.
const pixels = async (b64) => {
  const img = new globalThis.Image();
  img.src = `data:image/png;base64,${b64}`;
  await img.decode();
  const c = globalThis.document.createElement("canvas");
  c.width = img.width;
  c.height = img.height;
  const g = c.getContext("2d");
  g.drawImage(img, 0, 0);
  const { data } = g.getImageData(0, 0, c.width, c.height);
  let lit = 0, cool = 0, amber = 0, red = 0, grey = 0, runner = 0, hash = 0;
  for (let i = 0; i < data.length; i += 4) {
    // By hue, over the page's own dark: a dim glow keeps its colour's ratios, not its distances.
    const [r, g2, b] = [Math.max(0, data[i] - 11), Math.max(0, data[i + 1] - 11), Math.max(0, data[i + 2] - 12)];
    const top = Math.max(r, g2, b);
    if (top > 30) {
      lit++;
      if (top - Math.min(r, g2, b) < top * 0.18) {
        grey++;
        // The shell's radius is 0.66 of half the box.
        const at = i / 4, half = c.width / 2;
        if (Math.hypot((at % c.width) - half, Math.floor(at / c.width) - half) > half * 0.66 * 1.12) runner++;
      }
      else if (b > r * 1.2) cool++;
      else if (r > b * 1.3) g2 > b * 1.4 ? amber++ : red++;
    }
    hash = (Math.imul(hash, 31) + r + g2 * 3 + b * 5) | 0;
  }
  const n = Math.max(1, lit);
  return { lit, cool: cool / n, amber: amber / n, red: red / n, grey: grey / n, runner, hash };
};
let decoder = null;
async function shot(sphere) {
  decoder ??= await sphere.page().context().browser().newPage();
  return { ...(await decoder.evaluate(pixels, (await sphere.screenshot()).toString("base64"))), width: await sphere.evaluate((el) => el.width) };
}

async function waitForServer() {
  for (let i = 0; i < 50; i++) {
    try {
      if ((await fetch(BASE)).ok) return;
    } catch {
      // not up yet
    }
    await new Promise((r) => setTimeout(r, 200));
  }
  throw new Error("preview server did not start");
}

let browser;
try {
  await waitForServer();
  browser = await chromium.launch({ channel: "chrome" });
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 1000 }, reducedMotion: "reduce" });
  await ctx.route((url) => !["127.0.0.1", "localhost"].includes(url.hostname), (r) => r.abort());
  await ctx.route(BASE, async (r) => {
    const res = await r.fetch();
    await r.fulfill({ response: res, headers: { ...res.headers(), "content-security-policy": CSP } });
  });
  const csp = [];
  await ctx.exposeFunction("__cspReport", (v) => csp.push(v));
  await ctx.addInitScript(() =>
    document.addEventListener("securitypolicyviolation", (e) => globalThis.__cspReport(`${e.violatedDirective} ${e.blockedURI} ${e.sourceFile}:${e.lineNumber}`)),
  );
  const page = await ctx.newPage();
  const errors = [];
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));
  page.on("pageerror", (e) => errors.push(String(e)));

  await page.goto(BASE);
  await page.getByRole("heading", { level: 1, name: "Home" }).waitFor();
  await page.locator(".home-block li").first().waitFor();
  const homeSphere = page.locator(".home-face canvas.sphere");
  if (!(await homeSphere.getAttribute("aria-label"))?.startsWith("Ultron: ")) fail("the home sphere has no accessible name");
  if ((await page.locator(".home-state").textContent()) !== (await homeSphere.getAttribute("aria-label")).replace(": ", " · ")) fail("home does not say the sphere's state in words");
  if ((await homeSphere.getAttribute("data-renderer")) !== "webgl2") fail(`the home sphere draws with ${await homeSphere.getAttribute("data-renderer")}, not WebGL2`);
  if ((await shot(homeSphere)).lit < 300) fail("the home sphere is blank");
  for (const name of ["Running now", "Waits on you"]) {
    const box = await page.getByRole("heading", { level: 2, name }).boundingBox();
    if (!box || box.y > 300) fail(`"${name}" starts at ${box?.y}px: the header pushed it down`);
  }
  const blocks = await page.locator(".home-block h2").allTextContents();
  const wantBlocks = ["Running now", "Waits on you", "Up next", "Limits", "Broke in the last 24 hours"];
  if (blocks.join() !== wantBlocks.join()) fail(`home blocks: ${JSON.stringify(blocks)}`);
  const limits = await page.locator(".home-limits .limit").count();
  if (limits !== 3) fail(`expected 3 limits on home, got ${limits}`);
  if ((await page.locator(".side-limits .limit").count()) !== 2) fail("the sidebar must show the 5-hour and 7-day limits");
  const projects = await page.locator(".side-projects a").count();
  if (projects < 1) fail("no projects in the sidebar");
  const asks = page.locator(".home-note.whole");
  if (!(await asks.count())) fail("home shows no question that waits for an answer");
  for (const q of await asks.all()) if (await q.evaluate((el) => el.scrollWidth > el.clientWidth || el.scrollHeight > el.clientHeight + 1)) fail("home cuts a question");
  await page.waitForTimeout(2_000); // let a few mock ticks land
  if (SHOTS) {
    mkdirSync(SHOTS, { recursive: true });
    await page.screenshot({ path: `${SHOTS}/home.png`, fullPage: true });
  }

  // Phone: one bar and a menu, and no page wider than the screen.
  await page.setViewportSize({ width: 390, height: 844 });
  const phoneFace = await page.locator(".home-face").boundingBox();
  const phoneBlock = await page.locator(".home-block").first().boundingBox();
  if (!phoneFace || phoneFace.y + phoneFace.height > 260 || !phoneBlock || phoneBlock.y > 320) fail(`phone home starts with a blank screen: sphere ${JSON.stringify(phoneFace)}, first block at ${phoneBlock?.y}`);
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/phone-home.png`, fullPage: true });
  if (await page.locator("#side-body").isVisible()) fail("the phone menu is open before anyone opens it");
  await page.keyboard.press("Tab"); // the skip link
  await page.getByRole("button", { name: "Menu" }).click();
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/menu-phone.png` });
  await page.locator("#side-body").getByRole("link", { name: "Kanban" }).click();
  await page.getByRole("heading", { level: 1, name: "Kanban" }).waitFor();
  if (await page.locator("#side-body").isVisible()) fail("the phone menu stayed open after a navigation");
  for (const [hash, h1] of [["#/", "Home"], ["#/runs", "Runs"], ["#/projects/demo-app", "demo-app"], ["#/ultron", "Ultron"]]) {
    await page.evaluate((x) => { document.location.hash = x; }, hash);
    await page.getByRole("heading", { level: 1, name: h1, exact: true }).waitFor();
    // Measure the loaded page, not its loading line.
    if (/runs|projects/.test(hash)) await page.locator("tr[data-run]").first().waitFor();
    await page.waitForTimeout(200);
    const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    if (over > 0) fail(`${hash} is ${over} px wider than a phone`);
    if (SHOTS && /runs|projects/.test(hash)) await page.screenshot({ path: `${SHOTS}/${h1}-phone.png` });
  }
  await page.setViewportSize({ width: 1440, height: 1000 });

  await page.getByRole("link", { name: "Kanban" }).click();
  await page.getByRole("heading", { level: 1, name: "Kanban" }).waitFor();
  await page.locator(".task").first().waitFor();
  const cols = await page.locator(".board > section.col h2").allTextContents();
  if (cols.join() !== "Backlog,Ready,Running,Review,Blocked,Done") fail(`board columns: ${cols}`);
  if (!(await page.locator(".task.epic progress").count())) fail("no epic card shows its progress");
  if (await page.locator('.task[draggable="true"]').count()) fail("a card is draggable, and the brain has no verb for it");
  const everyCard = await page.locator(".task").count();
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/kanban.png`, fullPage: true });
  // A card's agent opens the item's newest run over the board, and the focus comes back to it.
  const lastRun = page.locator('.col-done .task[data-id="APP-16"] .card-run');
  await lastRun.focus();
  await page.keyboard.press("Enter");
  const cardRun = page.getByRole("dialog");
  await cardRun.getByText("latest calls").waitFor();
  const itsItem = await cardRun.locator('[data-field="Item"]').textContent();
  if (itsItem !== "APP-16") fail(`the card of APP-16 opened a run of ${itsItem}`);
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/kanban-run.png` });
  await page.keyboard.press("Escape");
  if (!(await closed(cardRun))) fail("Escape left the card's run open");
  if (!(await hasFocus(lastRun))) fail("closing a card's run lost the focus");
  // The panel: a card opens it, its address holds, its links go from task to task, Back and Escape both give the focus back.
  const panel = page.locator("dialog.task-panel");
  const cardOf = (id) => page.locator(`.task[data-id="${id}"] .card-open`);
  const hashIs = (h) => page.waitForFunction((x) => document.location.hash === x, h);
  const focused = (id) => page.waitForFunction((x) => document.activeElement?.closest(".task")?.getAttribute("data-id") === x && !document.querySelector("dialog[open]"), id, { timeout: 3_000 }).catch(() => fail(`the focus did not come back to the card of ${id}`));
  await cardOf("OPS-38").focus();
  await page.keyboard.press("Enter");
  await hashIs("#/kanban/all/OPS-38");
  await panel.getByText("Approved by you.").waitFor();
  await panel.locator('section[aria-label="Waits for"] a').click();
  await hashIs("#/kanban/all/OPS-26");
  await panel.locator('section[aria-label="Holds back"] a', { hasText: "OPS-38" }).waitFor();
  await page.goBack();
  await hashIs("#/kanban/all/OPS-38");
  await page.goBack();
  await hashIs("#/kanban");
  await focused("OPS-38");
  // Closing a chain of links goes back to the board under it, also after a reload or from a link: Back then opens none of its tasks.
  const chain = async () => {
    await panel.locator('section[aria-label="Waits for"] a').click();
    await hashIs("#/kanban/all/OPS-26");
    await panel.locator('section[aria-label="Holds back"] a', { hasText: "OPS-38" }).waitFor();
  };
  const backTo = async (h) => {
    await page.goBack();
    const got = await page.evaluate(() => document.location.hash);
    if (got !== h) fail(`Back after closing a chain of panels went to ${got}, want ${h}`);
  };
  await page.goto(`${BASE}#/runs`);
  await page.goto(`${BASE}#/kanban`);
  await cardOf("OPS-38").click();
  await chain();
  await page.reload();
  await panel.locator(".journal li").first().waitFor();
  await page.keyboard.press("Escape");
  await hashIs("#/kanban");
  await focused("OPS-26");
  await backTo("#/runs");
  await page.goto(`${BASE}#/kanban/all/OPS-38`);
  await chain();
  await page.keyboard.press("Escape");
  await hashIs("#/kanban");
  await focused("OPS-26");
  await backTo("#/runs");
  // Back with a run open over the panel closes both, and the focus still comes back to the card.
  await page.goto(`${BASE}#/kanban`);
  await cardOf("APP-93").click();
  await panel.locator("[data-run]").first().click();
  await page.locator("dialog.run-drawer").getByText("latest calls").waitFor();
  await page.goBack();
  await hashIs("#/kanban");
  await focused("APP-93");
  await cardOf("REV-09").click();
  if ((await panel.locator("pre").textContent()) !== "ultron item approve REV-09") fail("a proposed task does not offer its approve command");
  await page.keyboard.press("Escape");
  await hashIs("#/kanban");
  await focused("REV-09");
  // Each kind of task, and a run opened over the panel: Escape closes one at a time.
  for (const [name, id] of [["proposed", "REV-09"], ["running", "APP-93"], ["blocked", "APP-71"], ["epic", "APP-01"]]) {
    await page.goto(`${BASE}#/kanban/demo-app/${id}`);
    if (id === "REV-09") await page.goto(`${BASE}#/kanban/all/${id}`);
    await panel.locator(".journal li").first().waitFor();
    if (name === "blocked") {
      if (!(await panel.locator(".not-yours").textContent())?.includes("ultron board open")) fail("a browser that is not the owner's does not say how it becomes his");
      await panel.getByLabel("Your answer").fill("the www one, it's canonical");
      if (!(await panel.locator("pre").textContent())?.endsWith("--answer 'the www one, it'\\''s canonical'")) fail(`the answer command is ${await panel.locator("pre").textContent()}`);
    }
    if (await panel.evaluate((d) => d.scrollWidth > d.clientWidth)) fail(`the panel of a ${name} task overflows`);
    if (SHOTS) {
      await page.screenshot({ path: `${SHOTS}/panel-${name}.png` });
      if (name === "running") {
        await panel.evaluate((d) => d.scrollTo(0, d.scrollHeight));
        await page.screenshot({ path: `${SHOTS}/panel-running-end.png` });
      }
    }
    if (name === "running") {
      const its = panel.locator("[data-run]").first();
      await its.focus();
      await page.keyboard.press("Enter");
      const over = page.locator("dialog.run-drawer");
      await over.getByText("latest calls").waitFor();
      if ((await over.locator('[data-field="Item"]').textContent()) !== id) fail("a run of the panel is not the task's");
      await page.keyboard.press("Escape");
      if (!(await closed(over)) || !(await panel.isVisible())) fail("Escape over a run must close the run and keep the panel");
      if (!(await hasFocus(its))) fail("closing a run lost its place in the panel");
    }
  }
  // Your ok, its end, and a session Ultron opened: on the cards, and each command one press from its button.
  await page.goto(`${BASE}#/kanban/demo-app`);
  for (const [id, words] of [["APP-81", "Your ok until"], ["APP-82", "A session Ultron opened is on it"], ["APP-83", "Waiting for you"], ["APP-84", "Your ok ended"], ["APP-93", null]]) {
    const card = page.locator(`.task[data-id="${id}"]`);
    if (words) await card.getByText(words).waitFor();
    else if (await card.locator(".status-line.session").count()) fail(`${id} says a session Ultron opened is on it, and none is`);
  }
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/board-ok.png` });
  for (const [id, button, command] of [["APP-84", "Give your ok", "ultron lane approve APP-84 --for 72h"], ["APP-81", "Take back your ok", "ultron lane revoke APP-81"], ["APP-82", "Stop Ultron", "ultron lane stop demo-app"]]) {
    await page.goto(`${BASE}#/kanban/demo-app/${id}`);
    await panel.locator(".journal li").first().waitFor();
    await panel.getByRole("button", { name: button }).click();
    if ((await panel.locator("pre").textContent()) !== command) fail(`${button} on ${id} gives ${await panel.locator("pre").textContent()}`);
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/panel-${id}.png` });
  }
  // The owner's link, his answer and his idea.
  await page.goto(`${BASE}#/runs`);
  await page.evaluate(() => { globalThis.location.hash = "#/owner/0ld"; });
  await page.getByText("This link does not work").waitFor();
  if (page.url().includes("0ld")) fail("the code of the link stays in the address");
  await page.evaluate(() => { globalThis.location.hash = "#/owner/demo"; });
  await hashIs("#/kanban");
  await page.evaluate(() => { globalThis.location.hash = "#/kanban/all/APP-83"; });
  const answer = panel.getByLabel("Your answer");
  await answer.fill("Keep it until March.");
  await page.keyboard.press("Escape");
  await closed(panel);
  await page.locator('.task[data-id="APP-83"] .card-open').click();
  if ((await answer.inputValue()) !== "Keep it until March.") fail("Escape lost the answer");
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/answer-before.png` });
  await answer.press("Meta+Enter");
  await panel.locator(".next-line").waitFor();
  if (!(await panel.locator(".answer").textContent())?.includes("Keep it until March.")) fail("the answer is not on the card");
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/answer-after.png` });
  await page.keyboard.press("Escape");
  await closed(panel);
  await page.getByRole("button", { name: "New idea" }).click();
  await panel.getByLabel("Your idea").fill("Warn a site before its plan ends.\n\nTwo of them went dark last month.");
  await panel.getByRole("button", { name: "Send" }).click();
  await panel.getByText("Choose a project first.").waitFor();
  await panel.getByRole("button", { name: /^Project/ }).click();
  await page.keyboard.press("Escape");
  if (await closed(page.getByRole("listbox")) && !(await panel.count())) fail("Escape in the project menu closed the dialog too");
  await panel.getByRole("button", { name: /^Project/ }).click();
  await page.getByRole("option", { name: "demo-app" }).click();
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/idea-new.png` });
  await panel.getByRole("button", { name: "Send" }).click();
  await panel.getByText("Ultron takes it up at its next free turn, unless a usage limit holds it.").waitFor();
  if (!(await page.locator('.task[data-id^="IDEA-"]').filter({ hasText: "Warn a site" }).count())) fail("the idea is not on the board at once");
  await page.goto(`${BASE}#/kanban/demo-app/IDEA-7`);
  await panel.locator("progress").waitFor();
  if (await panel.evaluate((d) => d.scrollWidth > d.clientWidth)) fail("the panel of an idea overflows");
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/idea-cards.png` });
  await page.reload(); // the mock forgets the answer
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(`${BASE}#/kanban/demo-app`);
  for (const col of ["Ready", "Running", "Blocked"]) {
    await page.locator(".col-switch").getByText(col).click();
    await page.locator(".task:visible").first().waitFor();
    if (await page.evaluate(() => globalThis.document.documentElement.scrollWidth > globalThis.document.documentElement.clientWidth)) fail(`the ${col} column overflows a phone`);
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/board-phone-${col.toLowerCase()}.png`, fullPage: true });
  }
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto(`${BASE}#/kanban/demo-app/APP-83`);
  await panel.locator(".question.open").waitFor();
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/panel-APP-83.png` });
  await page.setViewportSize({ width: 390, height: 844 });
  for (const id of ["APP-71", "APP-93", "APP-81", "APP-82", "APP-83", "APP-84"]) {
    await page.goto(`${BASE}#/kanban/demo-app/${id}`);
    await panel.locator(".journal li").first().waitFor();
    const box = await panel.boundingBox();
    if (box?.x !== 0 || box.width !== 390 || box.height !== 844) fail(`the panel does not fill a phone: ${JSON.stringify(box)}`);
    if (await panel.evaluate((d) => d.scrollWidth > d.clientWidth)) fail(`the panel of ${id} overflows a phone`);
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/panel-phone-${id}.png` });
  }
  await panel.getByRole("button", { name: "Close" }).click();
  await hashIs("#/kanban/demo-app");
  await page.goto(`${BASE}#/kanban/all/NOPE-1`);
  await panel.getByRole("heading", { name: "No task NOPE-1" }).waitFor();
  await page.keyboard.press("Escape");
  await hashIs("#/kanban");
  await page.setViewportSize({ width: 1440, height: 1000 });

  await page.getByRole("searchbox", { name: "Search cards" }).fill("APP-50");
  if ((await page.locator(".task").count()) !== 1) fail("search by id did not narrow the board to one card");
  await page.getByRole("button", { name: /^Clear/ }).click();
  await page.getByRole("button", { name: /^Priority/ }).click();
  // The menu opens on the selected option: its ring must show there, and Tab must close the menu.
  const ring = () => page.evaluate(() => { const s = globalThis.getComputedStyle(document.activeElement); return `${s.outlineStyle} ${s.outlineWidth}`; });
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowUp");
  if ((await ring()) !== "solid 2px") fail(`the selected option shows no focus ring: ${await ring()}`);
  await page.keyboard.press("Tab");
  if (await page.getByRole("listbox").count()) fail("Tab left the priority menu open");
  await page.getByRole("button", { name: /^Priority/ }).click();
  await page.keyboard.press("Shift+Tab");
  if (await page.getByRole("listbox").count()) fail("Shift+Tab left the priority menu open");
  await page.getByRole("button", { name: /^Priority/ }).dblclick();
  if (await page.getByRole("listbox").count()) fail("a second press on the priority button left its menu open");
  await page.getByRole("button", { name: /^Priority/ }).click();
  await page.keyboard.press("ArrowDown");
  const option = await page.evaluate(() => document.activeElement?.textContent);
  if (option !== "P0 Urgent") fail(`ArrowDown in the priority menu focused "${option}"`);
  await page.keyboard.press("Enter");
  const p0 = await page.locator(".task").count();
  if (!(p0 > 0 && p0 < everyCard)) fail(`priority filter shows ${p0} of ${everyCard} cards`);
  await page.getByRole("button", { name: /^Clear/ }).click();
  await page.locator(".task .proj-link", { hasText: "demo-app" }).first().click();
  await page.waitForFunction(() => document.location.hash === "#/kanban/demo-app");
  await page.getByRole("button", { name: /^Project/ }).filter({ hasText: "demo-app" }).waitFor();
  await page.locator(".task").first().waitFor(); // the picker is there while the board still loads
  const scoped = await page.locator(".task").count();
  if (!(scoped > 0 && scoped < everyCard)) fail(`demo-app's board shows ${scoped} of ${everyCard} cards`);
  if (await page.locator(".task .proj-link").count()) fail("a one-project board still names the project on its cards");
  await page.setViewportSize({ width: 390, height: 844 });
  if ((await page.locator(".board > section.col:visible").count()) !== 1) fail("a phone must show one column at a time");
  await page.getByRole("tab", { name: /^Done/ }).click();
  if (!(await page.locator(".col-done").isVisible()) || (await page.locator(".col-ready").isVisible())) fail("the Done chip did not switch the column");
  if (await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth)) fail("the board overflows a phone sideways");
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/kanban-phone.png`, fullPage: true });
  await page.setViewportSize({ width: 1440, height: 1000 });

  await page.getByRole("link", { name: "Runs" }).click();
  await page.getByRole("heading", { level: 1, name: "Runs" }).waitFor();
  const row = page.locator("tr[data-run]");
  await row.first().waitFor();
  const rows = await row.count();
  if (rows < 3) fail(`runs list has ${rows} rows`);
  if ((await row.first().locator("td").first().textContent())?.trim() !== "Running") fail("the first run is not a running one");
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/runs.png` });
  await page.getByRole("button", { name: "Show", exact: true }).click();
  if ((await row.count()) <= rows) fail("Show brings no hidden run");
  await page.getByRole("button", { name: /^Live/ }).click();
  const statuses = await page.locator("tr[data-run] > td:first-child").allTextContents();
  if (!statuses.length || statuses.some((s) => s !== "Running" && s !== "Idle")) fail(`live filter leaked: ${[...new Set(statuses)]}`);
  const opener = page.locator(".run-open").first();
  await opener.focus();
  await page.keyboard.press("Enter");
  const drawer = page.getByRole("dialog");
  await drawer.getByText("latest calls").waitFor();
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/drawer.png` });
  await page.setViewportSize({ width: 390, height: 844 });
  if (await drawer.evaluate((d) => d.scrollWidth > d.clientWidth)) fail("the run drawer overflows at 390 px");
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/drawer-phone.png` });
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.keyboard.press("Escape");
  if (!(await closed(drawer))) fail("Escape left the run drawer open");
  if (!(await hasFocus(opener))) fail("closing the drawer lost the focus");

  const q = page.getByRole("searchbox");
  await q.pressSequentially("x".repeat(80));
  const typed = (await q.inputValue()).length;
  if (typed !== 64) fail(`search box accepted ${typed} chars, want 64`);
  await q.fill("");

  await page.goto(`${BASE}#/projects/demo-app`);
  await page.getByRole("heading", { level: 1, name: "demo-app" }).waitFor();
  await page.locator("tr[data-run]").first().waitFor();
  await page.locator("[data-column]").first().waitFor();
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/project.png`, fullPage: true });

  await page.getByRole("link", { name: "Ultron", exact: true }).click();
  await page.getByRole("heading", { level: 1, name: "Ultron" }).waitFor();
  const sphere = page.locator(".ultron-sphere canvas.sphere");
  await sphere.waitFor();
  if ((await sphere.getAttribute("role")) !== "img" || !(await sphere.getAttribute("aria-label"))?.startsWith("Ultron: ")) fail("the sphere lost its accessible name or role");
  const demo = page.getByRole("group", { name: "State", exact: true });
  // Demo chip, the state it gives, its words, the colour most of the sphere must have.
  const states = [["idle", "idle", "Idle", "cool"], ["working", "working", "Working", "cool"], ["waiting", "waiting", "Waiting on you", "cool"],
    ["limit near", "limit", "Limit near", "amber"], ["paused", "held", "Paused", "red"], ["halted", "held", "Halted", "red"], ["offline", "offline", "Offline", "grey"]];
  const shown = {};
  for (const [chip, name, words, colour] of states) {
    await demo.getByRole("button", { name: chip, exact: true }).click();
    if ((await sphere.getAttribute("data-state")) !== name) fail(`demo ${chip}: sphere state ${await sphere.getAttribute("data-state")}`);
    if ((await page.locator(".ultron-state").textContent()) !== words) fail(`demo ${chip}: the page says ${await page.locator(".ultron-state").textContent()}`);
    if ((await sphere.getAttribute("aria-label")) !== `Ultron: ${words}`) fail(`demo ${chip}: the sphere is named ${await sphere.getAttribute("aria-label")}`);
    const px = (shown[chip] = await shot(sphere));
    if (px.width < 400) fail(`sphere canvas is ${px.width}px wide: not sized to its box`);
    if (px.lit < (chip === "offline" ? 500 : 3_000)) fail(`demo ${chip}: the sphere is blank, ${px.lit} lit pixels`);
    if (px[colour] < 0.7) fail(`demo ${chip}: ${Math.round(px[colour] * 100)}% of the sphere is ${colour}: ${JSON.stringify(px)}`);
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/ultron-${chip.replace(" ", "-")}.png`, fullPage: true });
  }
  // Paused and halted differ in words only.
  if (new Set(states.map(([chip]) => shown[chip].hash)).size !== states.length - 1 || shown.paused.hash !== shown.halted.hash) fail("two states draw the same sphere");
  if (shown.working.runner < 5) fail(`working: no runner is drawn on the orbits: ${JSON.stringify(shown.working)}`);
  if (shown.idle.runner !== 0) fail(`idle: a runner is drawn with no agent: ${JSON.stringify(shown.idle)}`);
  if (shown.offline.lit > shown.idle.lit * 0.9) fail(`offline is not broken up: ${shown.offline.lit} lit pixels, idle ${shown.idle.lit}`);
  // Voice is an input with a visible answer: the mode changes the picture, and so does the level.
  await demo.getByRole("button", { name: "idle", exact: true }).click();
  // The small copies follow the state and stay out of the accessibility tree.
  const small = await Promise.all((await page.locator(".ultron-size canvas.sphere").all()).map(async (el) => ({ ...(await shot(el)), hidden: await el.getAttribute("aria-hidden") })));
  if (small.map((x) => x.width).join() !== "48,160" || small.some((x) => x.hidden !== "true" || x.cool < 0.7 || x.lit < 60)) fail(`the small spheres: ${JSON.stringify(small)}`);
  const voice = page.getByRole("group", { name: "Voice", exact: true });
  const level = page.getByRole("slider", { name: "Level" });
  if (!(await level.isDisabled())) fail("the level must be off with no voice mode");
  const heard = {};
  for (const mode of ["listening", "thinking", "speaking"]) {
    await voice.getByRole("button", { name: mode, exact: true }).click();
    if ((await sphere.getAttribute("aria-label"))?.toLowerCase() !== `ultron: ${mode}`) fail(`voice ${mode}: the sphere is named ${await sphere.getAttribute("aria-label")}`);
    await level.fill("0");
    const quiet = (await shot(sphere)).hash;
    await level.fill("100");
    heard[mode] = (await shot(sphere)).hash;
    if (mode !== "thinking" && quiet === heard[mode]) fail(`voice ${mode}: the level changes nothing`);
    if (heard[mode] === shown.idle.hash) fail(`voice ${mode}: the sphere looks idle`);
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/ultron-voice-${mode}.png`, fullPage: true });
  }
  if (new Set(Object.values(heard)).size !== 3) fail("two voice modes draw the same sphere");
  await voice.getByRole("button", { name: "off", exact: true }).click();
  await demo.getByRole("button", { name: "data", exact: true }).click();

  // Motion path: a second context without reduced motion, on the Ultron screen.
  const live = await browser.newContext({ viewport: { width: 1440, height: 1000 } });
  await live.route((url) => !["127.0.0.1", "localhost"].includes(url.hostname), (r) => r.abort());
  const lp = await live.newPage();
  lp.on("console", (m) => m.type() === "error" && errors.push(m.text()));
  lp.on("pageerror", (e) => errors.push(String(e)));
  await lp.goto(`${BASE}#/ultron`);
  const canvas = lp.locator(".ultron-sphere canvas.sphere");
  await canvas.waitFor();
  const hashAt = async () => (await shot(canvas)).hash;
  const first = await hashAt();
  await lp.waitForTimeout(400);
  if (first === (await hashAt())) fail("the sphere is not animating: the canvas is the same 400 ms later");
  // A hidden tab must stop the loop, and a visible one must start it again.
  const show = (state) => lp.evaluate((v) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, value: v });
    document.dispatchEvent(new globalThis.Event("visibilitychange"));
  }, state);
  await show("hidden");
  const frozen = await hashAt();
  await lp.waitForTimeout(400);
  if (frozen !== (await hashAt())) fail("the sphere keeps drawing in a hidden tab");
  await show("visible");
  await lp.waitForTimeout(400);
  if (frozen === (await hashAt())) fail("the sphere did not start again when the tab came back");
  await live.close();

  if (csp.length) fail(`CSP violations: ${csp.join(" | ")}`);
  if (errors.length) fail(`console errors: ${errors.join(" | ")}`);
  // The probe is armed: an inline style must be refused and reported.
  await page.evaluate(() => document.body.appendChild(document.createElement("i")).setAttribute("style", "color: red"));
  await page.waitForTimeout(100);
  if (csp.length !== 1 || !csp[0].startsWith("style-src")) fail(`the CSP probe is not armed: an inline style reported ${JSON.stringify(csp)}`);
  if (!process.exitCode) console.log(`smoke: ok limits=${limits} projects=${projects} runs=${rows} console_errors=0 csp_violations=0`);
} catch (e) {
  fail(String(e));
} finally {
  await browser?.close();
  server.kill();
}
