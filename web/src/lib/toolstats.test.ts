import { describe, expect, it } from "vitest";
import { toolRun } from "../test/fixtures";
import { toolStats } from "./toolstats";

describe("toolStats", () => {
  it("averages time over the calls that reported one", () => {
    const [s] = toolStats([toolRun("a", { duration_ms: 1000 }), toolRun("b", { duration_ms: 3000 }), toolRun("c", { duration_ms: null })]);
    expect(s).toMatchObject({ calls: 3, timed: 2, ms: 4000 });
  });
});
