import { describe, expect, it } from "vitest";
import type { AgentRun } from "../api/types";
import { providerLabel } from "./providers";

const tk = (n: number) => ({ input: n, output: 0, cache_read: 0, cache_write: 0 });
const runs: Pick<AgentRun, "id" | "harness" | "backend" | "tokens">[] = [
  { id: "a", harness: "claude-code", backend: "anthropic", tokens: tk(100) },
  { id: "b", harness: "codex", backend: "openai", tokens: tk(500) },
  { id: "c", harness: "claude-code", backend: null, tokens: tk(7) },
  { id: "d", harness: "claude-code", backend: "anthropic", tokens: { input: 1, output: 2, cache_read: 3, cache_write: 4 } },
];

describe("providers", () => {
  it("labels harness · backend, harness alone when the backend is unknown", () => {
    expect(providerLabel(runs[0]!)).toBe("claude-code · anthropic");
    expect(providerLabel(runs[1]!)).toBe("codex · openai");
    expect(providerLabel(runs[2]!)).toBe("claude-code");
  });
});
