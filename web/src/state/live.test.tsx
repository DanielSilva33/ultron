// @vitest-environment happy-dom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";
import type { StreamState, UltronAdapter } from "../api/adapter";
import { createMockAdapter } from "../api/mock";
import type { StreamEvent } from "../api/types";
import { run } from "../test/fixtures";
import { LiveProvider, useLive } from "./live";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLElement | null = null;

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
});

type Seen = ReturnType<typeof useLive>;

/** A provider over an adapter the test drives by hand: one live run, then whatever `wire` is told. */
async function mount() {
  const wire: { state?: (s: StreamState) => void; event?: (e: StreamEvent) => void; subs: number } = { subs: 0 };
  const now = new Date().toISOString();
  const adapter: UltronAdapter = {
    ...createMockAdapter(),
    listRuns: () => Promise.resolve({ runs: [run("r1", { started_at: now, last_seen: now })], next: null }),
    subscribe: (onEvent, onState) => {
      wire.subs++;
      wire.event = onEvent;
      wire.state = onState;
      return () => {};
    },
  };
  const seen: { v?: Seen } = {};
  function Probe() {
    const v = useLive();
    seen.v = v;
    return null;
  }
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root?.render(<LiveProvider adapter={adapter}><Probe /></LiveProvider>));
  await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
  return { wire, seen };
}

describe("LiveProvider", () => {
  it("retry() starts the retrying clock over", async () => {
    const { wire, seen } = await mount();
    act(() => wire.state?.("retrying"));
    expect(seen.v?.retryingSince).toEqual(expect.any(Number));
    act(() => seen.v?.retry());
    // The new sync run has reported no stream state yet: the old clock is gone already.
    expect(seen.v?.retryingSince).toBeNull();
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    expect(wire.subs).toBe(2);
    expect(seen.v?.retryingSince).toBeNull();
    act(() => wire.state?.("retrying"));
    expect(seen.v?.retryingSince).toEqual(expect.any(Number));
  });
});
