// @vitest-environment happy-dom
import { describe, expect, it, vi } from "vitest";
import type { StreamState, UltronAdapter } from "../api/adapter";
import type { StreamEvent } from "../api/types";
import { run } from "../test/fixtures";
import { startSync, type Snapshot } from "./sync";

function fakeAdapter() {
  let onState: ((s: StreamState) => void) | undefined;
  let onEvent: ((e: StreamEvent) => void) | undefined;
  const a = {
    kind: "http",
    listRuns: vi.fn(async (f?: { live?: boolean }) => ({ runs: [run(f?.live ? "live" : "recent")], next: null })),
    listProjects: vi.fn(async () => []),
    getLimits: vi.fn(async () => ({ meters: [] })),
    getProject: vi.fn(),
    getBoard: vi.fn(),
    subscribe: vi.fn((ev: (e: StreamEvent) => void, st?: (s: StreamState) => void) => {
      onEvent = ev;
      onState = st;
      return () => undefined;
    }),
  } as unknown as UltronAdapter & { listRuns: ReturnType<typeof vi.fn>; subscribe: ReturnType<typeof vi.fn> };
  return { a, state: (s: StreamState) => onState?.(s), event: (e: StreamEvent) => onEvent?.(e) };
}

describe("startSync", () => {
  it("snapshot first, then the stream; every open, the first included, refetches the snapshot", async () => {
    const { a, state } = fakeAdapter();
    const snaps: Snapshot[] = [];
    const stop = startSync(a, { snapshot: (s) => snaps.push(s), event: () => undefined, stream: () => undefined, error: () => undefined }, 60_000);
    await vi.waitFor(() => expect(a.subscribe).toHaveBeenCalledOnce());
    expect(snaps).toHaveLength(1);
    expect(snaps[0]?.runs.map((r) => r.id)).toEqual(["live", "recent"]);
    expect(a.listRuns).toHaveBeenCalledWith({ live: true, limit: 200 }, expect.anything());
    state("open");
    await vi.waitFor(() => expect(snaps).toHaveLength(2));
    state("retrying");
    state("open");
    await vi.waitFor(() => expect(snaps).toHaveLength(3));
    stop();
  });
  it("reports a failed first load, and never subscribes", async () => {
    const { a } = fakeAdapter();
    a.listRuns.mockRejectedValueOnce(new Error("down"));
    const errors: Error[] = [];
    const stop = startSync(a, { snapshot: () => undefined, event: () => undefined, stream: () => undefined, error: (e) => errors.push(e) }, 60_000);
    await vi.waitFor(() => expect(errors.map((e) => e.message)).toEqual(["down"]));
    expect(a.subscribe).not.toHaveBeenCalled();
    stop();
  });
  it("subscribes once a later load answers, and runs one load at a time", async () => {
    const { a, state } = fakeAdapter();
    a.listRuns.mockRejectedValueOnce(new Error("down"));
    const open: (() => void)[] = [];
    const snaps: Snapshot[] = [];
    const stop = startSync(a, { snapshot: (s) => snaps.push(s), event: () => undefined, stream: () => undefined, error: () => undefined }, 20);
    await vi.waitFor(() => expect(a.subscribe).toHaveBeenCalledOnce());
    const limits = a.getLimits as ReturnType<typeof vi.fn>;
    limits.mockImplementation(() => new Promise((r) => open.push(() => r({ meters: [] }))));
    await vi.waitFor(() => expect(open).toHaveLength(1));
    state("open"); // asked while one is in flight: it must run after it, not beside it
    await new Promise((r) => setTimeout(r, 70));
    expect(open).toHaveLength(1);
    const before = snaps.length;
    open[0]?.();
    await vi.waitFor(() => expect(open).toHaveLength(2));
    expect(snaps).toHaveLength(before + 1);
    stop();
  });
  it("an open during a load asks once more after it, without waiting for the timer", async () => {
    const { a, state } = fakeAdapter();
    const stop = startSync(a, { snapshot: () => undefined, event: () => undefined, stream: () => undefined, error: () => undefined }, 60_000);
    await vi.waitFor(() => expect(a.subscribe).toHaveBeenCalledOnce());
    await new Promise((r) => setTimeout(r, 0));
    const open: (() => void)[] = [];
    (a.getLimits as ReturnType<typeof vi.fn>).mockImplementation(() => new Promise((r) => open.push(() => r({ meters: [] }))));
    state("open");
    state("open");
    expect(open).toHaveLength(1);
    open[0]?.();
    await vi.waitFor(() => expect(open).toHaveLength(2));
    stop();
  });
});
