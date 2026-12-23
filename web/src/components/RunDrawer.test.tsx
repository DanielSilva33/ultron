// @vitest-environment happy-dom
import { afterEach, expect, it } from "vitest";
import type { UltronAdapter } from "../api/adapter";
import { createMockAdapter } from "../api/mock";
import type { ToolRun } from "../api/types";
import { run } from "../test/fixtures";
import { render, unmount } from "../test/render";
import { RunDrawer } from "./RunDrawer";

afterEach(unmount);

const call = (id: string, run_id: string, cmd_head: string, exit_code: number): ToolRun => ({ id, run_id, project_slug: "demo-app", tool: "Bash", cmd_head, exit_code, duration_ms: 5, raw_bytes: 1, kept_bytes: 1, filter: null, raw_state: "stored", started_at: "", finished_at: "" });
const RUN = run("r1", { status: "limit_hit", ended_at: new Date().toISOString(), tool_calls: 9, tool_denied: 2 });
const open = (getProject: UltronAdapter["getProject"], shown = RUN) => render({ ...createMockAdapter(), getProject }, <RunDrawer run={shown} now={Date.now()} onClose={() => {}} />);
const list = (h: HTMLElement, name: string) => [...h.querySelectorAll(`ul[aria-label="${name}"] li`)].map((l) => l.textContent);

it("lists this run's tools and errors, and why it ended", async () => {
  const mock = await createMockAdapter().getProject("demo-app");
  const tool_runs = [call("a", "r1", "go test", 1), call("b", "r1", "go test", 0), call("c", "other", "npm ci", 1)];
  const h = await open(() => Promise.resolve({ ...mock, tool_runs }));
  expect(list(h, "Tools")).toEqual(["go test2×1 failed"]);
  expect(list(h, "Errors")).toEqual(["go testexit 1"]);
  expect(h.querySelector(".run-end")?.textContent).toBe("Stopped by a usage limit of the plan.");
  expect(h.textContent).toContain("9 tool calls, 2 denied. 2 of them");
});

it("says when the calls are loading or could not load", async () => {
  expect((await open(() => new Promise(() => {}))).textContent).toContain("Loading the calls…");
  unmount();
  expect((await open(() => Promise.reject(new Error("x")))).textContent).toContain("The calls could not be loaded.");
});

it("names the run's item, says when no task counts the run, and leaves an unknown item empty", async () => {
  const field = async (over: Partial<typeof RUN>) => {
    const h = await open(() => new Promise(() => {}), { ...RUN, ...over });
    const words = h.querySelector('[data-field="Item"]')?.textContent;
    unmount();
    return words;
  };
  expect(await field({})).toBe("APP-50");
  expect(await field({ item_unlinked: true })).toBe("APP-50 (no task on the board counts this run)");
  expect(await field({ item: null })).toBe("—");
});
