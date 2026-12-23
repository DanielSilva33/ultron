import type { ToolRun } from "../api/types";

export interface ToolStat {
  key: string;
  calls: number;
  failures: number;
  ms: number;
  /** Calls that reported a duration. */
  timed: number;
  raw: number;
  kept: number;
}

/** A Bash call groups by its command head, any other tool by its name. */
export function toolKey(t: ToolRun): string {
  return t.cmd_head ?? t.tool ?? "tool";
}

export const toolFailed = (t: ToolRun) => t.exit_code !== null && t.exit_code !== 0;
/** Output the filter refused to store (size or secret). */
export const toolDropped = (t: ToolRun) => t.raw_state !== null && t.raw_state !== "stored";

/** Per-tool aggregates, most failures first, then most calls. */
export function toolStats(rows: ToolRun[]): ToolStat[] {
  const by = new Map<string, ToolStat>();
  for (const t of rows) {
    const key = toolKey(t);
    const s = by.get(key) ?? { key, calls: 0, failures: 0, ms: 0, timed: 0, raw: 0, kept: 0 };
    s.calls += 1;
    s.failures += toolFailed(t) ? 1 : 0;
    if (t.duration_ms !== null) {
      s.ms += t.duration_ms;
      s.timed += 1;
    }
    s.raw += t.raw_bytes ?? 0;
    s.kept += t.kept_bytes ?? 0;
    by.set(key, s);
  }
  return [...by.values()].sort((a, b) => b.failures - a.failures || b.calls - a.calls || a.key.localeCompare(b.key));
}
