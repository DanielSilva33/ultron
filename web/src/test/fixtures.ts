import type { AgentRun, ToolRun } from "../api/types";

// Placeholder-only fixtures shared by the unit tests.

export const T0 = "2026-12-17T10:00:00Z";

export const run = (id: string, over: Partial<AgentRun> = {}): AgentRun => ({
  id, session_id: "s", project_slug: "demo-app", host_id: "mac-1", item: "APP-50", agent: "frontend-dev", kind: "subagent",
  model: "claude-opus-5-5", effort: "high", harness: "claude-code", backend: "anthropic", status: "running", started_at: T0, last_seen: T0, ended_at: null,
  tokens: { input: 1, output: 1, cache_read: 1, cache_write: 1 }, cost_usd: 0, tool_calls: 0, tool_denied: 0, ...over,
});

export const toolRun = (id: string, over: Partial<ToolRun> = {}): ToolRun => ({
  id, run_id: "r1", project_slug: "demo-app", tool: "Bash", cmd_head: "go test ./...", exit_code: 0, duration_ms: 1200,
  raw_bytes: 4096, kept_bytes: 512, filter: "auto", raw_state: "stored", started_at: T0, finished_at: T0, ...over,
});
