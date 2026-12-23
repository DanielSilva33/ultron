import { useId } from "react";
import type { AgentRun } from "../api/types";
import { formatDuration, formatModel, formatRelative, formatTokens, totalTokens } from "../lib/format";
import { useAsync } from "../lib/hooks";
import { FIVE_HOUR, SEVEN_DAY } from "../lib/limits";
import { usedWords } from "../lib/usage";
import { providerLabel } from "../lib/providers";
import { href } from "../lib/router";
import { endWords, statusOf } from "../lib/runwords";
import { projectName } from "../lib/slug";
import { toolFailed, toolStats } from "../lib/toolstats";
import { useLive } from "../state/live";
import { CloseButton, Drawer, Pill, closeDrawer } from "../ui";
import "./RunDrawer.css";

/** One run: what it did, why it ended, its numbers. */
export function RunDrawer({ run, now, onClose }: { run: AgentRun; now: number; onClose: () => void }) {
  const { adapter, live } = useLive();
  const title = useId();
  const detail = useAsync((s) => adapter.getProject(run.project_slug, s), [adapter, run.project_slug, run.id]);

  const s = statusOf(run, now);
  const calls = detail.state === "ready" ? detail.data.tool_runs.filter((t) => t.run_id === run.id) : [];
  const failed = calls.filter(toolFailed);
  const facts: [string, string][] = [
    ["Item", run.item ? `${run.item}${run.item_unlinked ? " (no task on the board counts this run)" : ""}` : "—"],
    ["Tokens", `${formatTokens(totalTokens(run.tokens))} (${formatTokens(run.tokens.input)} in, ${formatTokens(run.tokens.output)} out)`],
    ["Cache", `${formatTokens(run.tokens.cache_read)} read, ${formatTokens(run.tokens.cache_write)} written`],
    ["Plan now", `5-hour window ${usedWords(live.limits, FIVE_HOUR, now)}, 7-day window ${usedWords(live.limits, SEVEN_DAY, now)}`],
    ["Model", `${formatModel(run.model)}${run.effort ? `, ${run.effort} effort` : ""}`],
    ["Provider", providerLabel(run)],
    ["Started", formatRelative(run.started_at, now)],
    ["Duration", formatDuration((run.ended_at ? Date.parse(run.ended_at) : now) - Date.parse(run.started_at))],
    ["Host", run.host_id],
    ["Run", run.id],
    ["Session", run.session_id],
  ];
  return (
    <Drawer labelledBy={title} className="run-drawer" onClose={onClose}>
      <header className="run-drawer-head">
        <h2 id={title}>{run.agent || "agent"}</h2>
        <Pill tone={s.tone}>{s.label}</Pill>
        <CloseButton onClick={closeDrawer} />
      </header>
      <p className="run-end">{endWords(run, now)}</p>
      <a className="link small" href={href.project(run.project_slug)}>{projectName(run.project_slug)}</a>

      <h3>What it did</h3>
      <p className="muted small">
        {run.tool_calls} tool calls{run.tool_denied > 0 && `, ${run.tool_denied} denied`}. {detail.state === "loading" ? "Loading the calls…" : detail.state === "error" ? "The calls could not be loaded." : `${calls.length} of them in the project's latest calls. Ultron does not list the files a run touched yet.`}
      </p>
      <ul className="run-tools" aria-label="Tools">
        {toolStats(calls).map((t) => (
          <li key={t.key}><code>{t.key}</code><span className="muted">{t.calls}×</span>{t.failures > 0 && <span className="bad">{t.failures} failed</span>}</li>
        ))}
      </ul>
      {failed.length > 0 && (
        <>
          <h3>Errors</h3>
          <ul className="run-tools" aria-label="Errors">
            {failed.map((t) => <li key={t.id}><code>{t.cmd_head ?? t.tool ?? "tool"}</code><span className="bad">exit {t.exit_code}</span></li>)}
          </ul>
        </>
      )}
      <h3>Details</h3>
      <dl className="run-facts">
        {facts.map(([k, v]) => <div key={k} className="run-fact"><dt>{k}</dt><dd data-field={k}>{v}</dd></div>)}
      </dl>
    </Drawer>
  );
}
