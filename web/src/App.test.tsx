// @vitest-environment happy-dom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { press, wait } from "./test/type";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLElement;
const HIS = "ult_" + "owner_test";
let owner: boolean; // whether the brain knows his token
const his = () => { owner = true; localStorage.setItem("ultron.owner", HIS); };
let trade: () => Response;
let away: boolean;
const calls: string[] = [];
const no = (status: number, code: string) => Response.json({ error: { code, message: "no" } }, { status });
const posts = () => calls.filter((c) => c.startsWith("POST"));

beforeEach(() => {
  owner = false;
  away = false;
  trade = () => ((owner = true), Response.json({ token: HIS, until: "2026-04-02T03:04:05Z" }));
  calls.length = 0;
  sessionStorage.clear();
  localStorage.clear();
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const h = init.headers as Headers;
    const known = h.get("Authorization") === `Bearer ${HIS}`;
    calls.push(`${init.method ?? "GET"} ${url}${known ? " his" : ""}${h.get("X-Ultron-Client") === "web" ? "" : " NO CLIENT HEADER"}`);
    if (away) throw new TypeError("Failed to fetch");
    if (url === "/v1/owner/session") {
      if (init.method === "POST") return trade();
      if (init.method === "DELETE") return (owner = false), new Response(null, { status: 204 });
      return Response.json({ owner: owner && known });
    }
    if (!(owner && known) && h.get("Authorization") !== "Bearer ult_agent_test") return no(401, "unauthorized");
    if (url === "/v1/projects") return Response.json({ projects: [] });
    if (url === "/v1/limits") return Response.json({ meters: [] });
    if (url === "/v1/stream") return new Response(new ReadableStream());
    return Response.json([]);
  });
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  window.location.hash = "";
  expect(calls.filter((c) => c.includes("NO CLIENT HEADER"))).toEqual([]);
  vi.unstubAllGlobals();
});
async function start(hash: string) {
  window.location.hash = hash;
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root.render(<StrictMode><App /></StrictMode>));
  await wait(20);
}
const title = () => host.querySelector("h1")?.textContent;

describe("whose browser it is", () => {
  it("trades the code of the link once, cleans the address and goes to the Kanban", async () => {
    await start("#/owner/c0de");
    expect(posts()).toEqual(["POST /v1/owner/session"]); // strict mode runs the effect twice
    expect(window.location.hash).toBe("#/kanban");
    expect(title()).toBe("Kanban");
    expect(calls).toContain("GET /v1/projects his");
    expect([localStorage.getItem("ultron.owner"), window.location.href.includes(HIS)]).toEqual([HIS, false]);
  });

  it("says that a link was used, old or wrong, and takes its code out of the address", async () => {
    trade = () => no(401, "owner_code");
    await start("#/owner/0ld");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("This link does not work");
    expect(host.textContent).toContain("run ultron board open once on this Mac.");
    expect(window.location.hash).toBe("#/owner");
  });

  it("takes an old link in a browser that is his already for a way in, and names too many tries", async () => {
    his();
    trade = () => no(401, "owner_code");
    await start("#/owner/0ld");
    expect(title()).toBe("Kanban");
    act(() => root.unmount());
    trade = () => no(429, "too_many");
    await start("#/owner/0ld2");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Wait a minute");
  });

  it("tries the same code again when the brain was away", async () => {
    away = true;
    await start("#/owner/c0de");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Ultron did not answer");
    away = false;
    await press(host, "Try again");
    await wait(20);
    expect(title()).toBe("Kanban");
  });

  it("asks a browser that is not his for the token, and one that is for nothing", async () => {
    await start("#/kanban");
    expect(title()).toBe("Sign in to Ultron");
    act(() => root.unmount());
    his();
    await start("#/kanban");
    expect(title()).toBe("Kanban");
  });

  it("reads on with the agent's token when his ends, and says so when there is none", async () => {
    his();
    owner = false; // `ultron board close`
    sessionStorage.setItem("ultron.token", "ult_agent_test");
    await start("#/kanban");
    expect([title(), localStorage.getItem("ultron.owner")]).toEqual(["Kanban", null]);
    act(() => root.unmount());
    sessionStorage.clear();
    his();
    owner = false;
    await start("#/kanban");
    expect(title()).toBe("Sign in to Ultron");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("no longer yours");
  });

  it("ends his session on Disconnect", async () => {
    his();
    await start("#/kanban");
    await press(host, "Disconnect");
    await wait(20);
    expect(calls).toContain("DELETE /v1/owner/session his");
    expect(localStorage.getItem("ultron.owner")).toBeNull();
    expect(title()).toBe("Sign in to Ultron");
  });
});
