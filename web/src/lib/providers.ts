import type { AgentRun } from "../api/types";

type Provided = Pick<AgentRun, "harness" | "backend">;

/** "harness · backend"; the harness alone when the backend is unknown. */
export function providerLabel(r: Provided): string {
  return r.backend ? `${r.harness} · ${r.backend}` : r.harness;
}
