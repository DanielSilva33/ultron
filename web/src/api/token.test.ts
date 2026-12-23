import { describe, expect, it } from "vitest";
import { validToken } from "./token";

// The HUD only reads, so it takes any class the brain issues; the brain decides.
describe("validToken", () => {
  const body = "A".repeat(43);
  it("accepts the agent token as well as the operator token", () => {
    expect(validToken(`ult_agent_${body}`)).toBe(true);
    expect(validToken(`ult_operator_${body}\n`)).toBe(true);
  });
  it("rejects input that could not be a header value", () => {
    expect(validToken("short")).toBe(false);
    expect(validToken(`ult_agent_${body} x`)).toBe(false);
  });
});
