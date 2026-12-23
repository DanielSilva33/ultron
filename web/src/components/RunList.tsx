import type { AgentRun } from "../api/types";
import { formatDuration, formatModel, formatRelative, formatTokens, totalTokens } from "../lib/format";
import { isLive } from "../lib/live";
import { statusOf } from "../lib/runwords";
import { projectName } from "../lib/slug";
import { Pill } from "../ui";
import "./RunList.css";

/** Runs as rows, in the order given. Each row opens its run. */
export function RunList({ rows, now, withProject = false, onOpen }: { rows: AgentRun[]; now: number; withProject?: boolean; onOpen: (id: string) => void }) {
  return (
    <table className="run-list">
      <caption className="sr-only">Runs, live ones first</caption>
      <thead>
        <tr>
          <th scope="col">Status</th><th scope="col">Agent</th><th scope="col">Item</th>
          {withProject && <th scope="col">Project</th>}
          <th scope="col">Model</th><th scope="col" className="num">Tokens</th><th scope="col" className="num">Duration</th><th scope="col" className="num">Started</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => {
          const s = statusOf(r, now);
          return (
            <tr key={r.id} data-run={r.id}>
              <td><Pill tone={s.tone} compact pulse={isLive(r, now) && r.status !== "idle"}>{s.label}</Pill></td>
              <td className="run-agent"><button type="button" className="run-open" onClick={() => onOpen(r.id)}>{r.agent || "agent"}</button></td>
              <td className="run-item">{r.item ?? "—"}</td>
              {withProject && <td className="muted">{projectName(r.project_slug)}</td>}
              <td className="run-model muted">{formatModel(r.model)}</td>
              <td className="num run-tokens">{formatTokens(totalTokens(r.tokens))}</td>
              <td className="num">{formatDuration((r.ended_at ? Date.parse(r.ended_at) : now) - Date.parse(r.started_at))}</td>
              <td className="num muted">{formatRelative(r.started_at, now)}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}
