// Real-brain e2e: the production UI build, served by a brain that replayed one
// session, renders that session's project, agents, token totals, gauges (window
// label and utilization per meter), provider (run drawer) and an item with its
// runs (card, run list, drawer) with zero console errors. Driven by internal/e2e (TestRealBrainUI, -tags ui), which passes
// the base URL, a read token and the expected values. Playwright comes from
// ULTRON_PLAYWRIGHT; uses local Chrome.
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const { chromium } = require(process.env.ULTRON_PLAYWRIGHT || "playwright");
const BASE = process.env.ULTRON_E2E_BASE;
const TOKEN = process.env.ULTRON_E2E_TOKEN;
const EXPECT = JSON.parse(process.env.ULTRON_E2E_EXPECT || "{}");

const fail = (msg) => {
  console.error(`e2e-real: FAIL ${msg}`);
  process.exitCode = 1;
};

/** Agent and token total of every run in the lists. */
async function runRows(page) {
  await page.locator("tr[data-run]").first().waitFor();
  const rows = [];
  for (const tr of await page.locator("tr[data-run]").all()) {
    rows.push({ Agent: (await tr.locator(".run-open").textContent())?.trim(), Tokens: (await tr.locator(".run-tokens").textContent())?.trim() });
  }
  return rows;
}

let browser;
try {
  if (!BASE || !TOKEN) throw new Error("ULTRON_E2E_BASE and ULTRON_E2E_TOKEN are required");
  const origin = new URL(BASE).host;
  browser = await chromium.launch({ channel: "chrome" });
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 1000 }, reducedMotion: "reduce" });
  // A stuck wait fails here, well inside the Go harness's bound, so the
  // finally below still closes Chrome.
  ctx.setDefaultTimeout(10_000);
  ctx.setDefaultNavigationTimeout(10_000);
  await ctx.route((url) => url.host !== origin, (r) => r.abort());
  await ctx.addInitScript((t) => globalThis.sessionStorage.setItem("ultron.token", t), TOKEN);
  const page = await ctx.newPage();
  const errors = [];
  const paths = [];
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("request", (r) => paths.push(new URL(r.url()).pathname));

  // Login: a tab without a token gets the form, and a bad token never leaves it.
  const signedOut = await browser.newContext({ viewport: { width: 390, height: 844 } });
  signedOut.setDefaultTimeout(10_000);
  const lp = await signedOut.newPage();
  lp.on("console", (m) => m.type() === "error" && errors.push(m.text()));
  await lp.goto(BASE);
  await lp.getByRole("heading", { level: 1, name: "Sign in to Ultron" }).waitFor();
  await lp.getByLabel("Agent token").fill("short");
  await lp.getByRole("button", { name: "Sign in" }).click();
  await lp.getByText("16 to 512 printable characters").waitFor();
  if (await lp.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth)) fail("the login overflows a phone sideways");
  await signedOut.close();

  // Home: per meter, one limit per reported window, in window order, reading
  // the replayed utilization; then the project in the sidebar.
  await page.goto(BASE);
  await page.getByRole("heading", { level: 1, name: "Home" }).waitFor();
  for (const [meter, want] of Object.entries(EXPECT.meters ?? {})) {
    const limits = page.locator(`section[aria-label="${meter} limits"] .limit`);
    await limits.first().waitFor();
    const got = await limits.evaluateAll((ls) => ls.map((l) => `${l.querySelector(".limit-name")?.textContent}: ${l.querySelector(".limit-used")?.textContent}`));
    const unit = { h: "hour", d: "day", m: "minute" };
    const wantText = want.map((g) => `${g.window.slice(0, -1)}-${unit[g.window.slice(-1)]} limit: ${parseInt(g.used, 10)}% used`);
    if (got.join() !== wantText.join()) fail(`${meter} limits: ${JSON.stringify(got)}, want ${JSON.stringify(wantText)}`);
  }
  if ((await page.locator(".side-projects a", { hasText: EXPECT.project }).count()) < 1) fail(`${EXPECT.project} is not in the sidebar`);

  // Project: its runs, one per agent, each with the replayed token total.
  await page.goto(`${BASE}#/projects/${EXPECT.project}`);
  await page.getByRole("heading", { level: 1, name: EXPECT.project }).waitFor();
  const runs = await runRows(page);
  if (runs.length !== EXPECT.runs.length) fail(`project runs: ${runs.length}, want ${EXPECT.runs.length}`);
  for (const want of EXPECT.runs) {
    const got = runs.filter((r) => r.Agent === want.agent);
    if (got.length !== 1) fail(`agent ${want.agent}: ${got.length} runs`);
    else if (got[0].Tokens !== String(want.tokens)) fail(`agent ${want.agent}: tokens ${got[0].Tokens}, want ${want.tokens}`);
  }

  // Runs: the same board, the provider in the run drawer.
  await page.getByRole("link", { name: "Runs" }).click();
  await page.getByRole("heading", { level: 1, name: "Runs" }).waitFor();
  const all = await runRows(page);
  if (all.length !== EXPECT.runs.length) fail(`runs board: ${all.length} runs, want ${EXPECT.runs.length}`);
  const items = await page.locator("tr[data-run]", { hasText: EXPECT.item.agent }).locator(".run-item").allTextContents();
  if (items.join() !== EXPECT.item.id) fail(`runs board, item of ${EXPECT.item.agent}: ${JSON.stringify(items)}, want ${EXPECT.item.id}`);
  await page.locator(".run-open").first().click();
  const provider = (await page.getByRole("dialog").locator('[data-field="Provider"]').textContent())?.trim();
  if (provider !== EXPECT.provider) fail(`run drawer provider: ${provider}, want ${EXPECT.provider}`);
  await page.keyboard.press("Escape");

  // The board, under the CSP header the brain really sends (a violation is a console error).
  await page.getByRole("link", { name: "Kanban" }).click();
  await page.getByRole("heading", { level: 1, name: "Kanban" }).waitFor();
  await page.locator(".board, .empty-state").first().waitFor();
  const cols = await page.locator(".board > section.col").count();
  if (cols !== 6) fail(`board columns: ${cols}, want 6`);
  const card = page.locator(".board .task", { hasText: EXPECT.item.title });
  if ((await card.count()) !== 1) fail("the proposed item is not on the board");
  else {
    if (!(await card.textContent())?.includes("Proposed: not accepted yet")) fail("the proposed item does not say it is proposed");
    // What the brain joins to the item: its newest run's agent, the tokens of all its runs, and that run behind the agent.
    const said = { agent: (await card.locator(".card-run").textContent())?.trim(), tokens: (await card.locator("footer").textContent())?.trim() };
    if (said.agent !== EXPECT.item.agent || said.tokens !== String(EXPECT.item.tokens)) fail(`item card: ${JSON.stringify(said)}, want ${JSON.stringify(EXPECT.item)}`);
    await card.locator(".card-run").click();
    const drawer = page.getByRole("dialog");
    await drawer.waitFor();
    const run = { agent: (await drawer.locator("h2").textContent())?.trim(), item: (await drawer.locator('[data-field="Item"]').textContent())?.trim() };
    if (run.agent !== EXPECT.item.agent || run.item !== EXPECT.item.id) fail(`the card's run: ${JSON.stringify(run)}, want ${EXPECT.item.agent} on ${EXPECT.item.id}`);
    await page.keyboard.press("Escape");

    // Its panel, from GET /v1/items/{id}: the spec as text, the journal, both runs with the board's sum, and one of them opened.
    await card.locator(".card-open").click();
    const panel = page.locator("dialog.task-panel");
    await panel.locator(".journal li").first().waitFor();
    await panel.locator("[data-run]").first().waitFor();
    const told = {
      hash: await page.evaluate(() => document.location.hash),
      title: (await panel.locator("h2").textContent())?.trim(),
      goal: await panel.locator('section[aria-label="Goal"] .panel-text').textContent(),
      journal: (await panel.locator(".journal-text").allTextContents()).join(),
      sum: (await panel.locator(".run-sum").textContent())?.trim(),
      command: await panel.locator("pre").textContent(),
    };
    const wantTold = {
      hash: `#/kanban/all/${EXPECT.item.id}`, title: EXPECT.item.title, goal: "One board.\n<b>Six columns.</b>", journal: "Proposed by an agent.",
      sum: `${EXPECT.runs.length} runs, ${EXPECT.item.tokens} tokens, cache included`, command: `ultron item approve ${EXPECT.item.id}`,
    };
    if (JSON.stringify(told) !== JSON.stringify(wantTold)) fail(`item panel: ${JSON.stringify(told)}, want ${JSON.stringify(wantTold)}`);
    await panel.locator("[data-run]").first().click();
    const itsRun = (await page.locator("dialog.run-drawer").locator('[data-field="Item"]').textContent())?.trim();
    if (itsRun !== EXPECT.item.id) fail(`the panel's run is on ${itsRun}, want ${EXPECT.item.id}`);
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.querySelector("dialog[open]"));
  }
  if (!paths.some((p) => p.startsWith("/v1/items/"))) fail("the panel did not ask the brain for the item");
  if (!paths.some((p) => p.startsWith("/v1/board"))) fail("the board did not ask the brain for /v1/board");

  if (!paths.some((p) => p.startsWith("/v1/"))) fail("no request reached the brain API");
  const mock = paths.filter((p) => /mock/i.test(p));
  if (mock.length) fail(`mock paths requested: ${mock.join(" ")}`);
  if (errors.length) fail(`console errors: ${errors.join(" | ")}`);
  if (!process.exitCode) {
    console.log(`e2e-real: ok project=${EXPECT.project} runs=${runs.map((r) => `${r.Agent}:${r.Tokens}`).join(",")} provider=${EXPECT.provider} api_requests=${paths.filter((p) => p.startsWith("/v1/")).length} board_cols=${cols} item=${EXPECT.item.id}:${EXPECT.item.agent}:${EXPECT.item.tokens} console_errors=0`);
  }
} catch (e) {
  fail(String(e));
} finally {
  await browser?.close();
}
