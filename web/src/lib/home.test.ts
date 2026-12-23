import { describe, expect, it } from "vitest";
import { item } from "../test/items";
import { waitingCount, waitsOnYou } from "./home";

describe("what waits on you", () => {
  const now = Date.parse("2026-12-22T12:00:00Z");
  const review = (id: string, lane_until: string | null) => item(id, { state: "review", lane_until });
  const ids = (t: ReturnType<typeof review>[]) => waitsOnYou(t, now).map((w) => w.item.id);

  it("leaves out a review under a live ok, and takes it back when the ok ends", () => {
    const under = review("A-1", "2026-12-22T13:00:00Z");
    const over = review("A-2", "2026-12-22T11:00:00Z");
    const none = review("A-3", null);
    expect(ids([under, over, none]).sort()).toEqual(["A-2", "A-3"]);
    expect(waitsOnYou([under], Date.parse("2026-12-22T14:00:00Z")).map((w) => w.item.id)).toEqual(["A-1"]);
    expect(waitingCount({ items: [under, over, none], cut: [], error: null, at: now }, now)).toBe(2);
  });

  it("still lists a question or a block under a live ok", () => {
    const asks = item("A-4", { state: "blocked", block: { kind: "needs_input", reason: "Which?", count: 1 }, questions: [{ seq: 1, text: "Which?", at: "2026-12-22T04:00:00Z" }], lane_until: "2026-12-22T13:00:00Z" });
    expect(ids([asks])).toEqual(["A-4"]);
  });
});
