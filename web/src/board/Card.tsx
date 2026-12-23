// Ported from harnaissance (MIT), web/src/Board.tsx (Card); changed: our item model, no drag, cost in tokens, no routes,
// review verdict, attempts or queue position (the brain does not send them). Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import type { Item } from "../api/board";
import { formatTokens } from "../lib/format";
import { href } from "../lib/router";
import { Dot, Hint, Pill, Priority, Progress, Pulse, Tag } from "../ui";
import { blockLabel, hhmm, okClass, okWords } from "./cards";

/** One item on the board. Its title opens the task panel, its agent the newest run. */
export function Card({
  t,
  to,
  project,
  epic,
  epicProgress,
  cards = [],
  waitingOn,
  now,
  opened,
  working,
  onRun,
}: {
  t: Item;
  /** Its panel. */
  to: string;
  /** Set on the all-projects board: the card names its project and links to that board. */
  project: string | null;
  /** The epic, or the idea, it sits under. */
  epic: Item | null;
  /** An idea's cards, with the address of each. */
  cards?: { t: Item; to: string }[];
  epicProgress: { done: number; total: number } | null;
  /** The open items this one depends on, loaded or not. */
  waitingOn: { id: string; blocked: boolean }[];
  now: number;
  /** A session Ultron opened holds it. */
  opened: boolean;
  /** Its newest run is at work now. A Running column alone does not say so. */
  working: boolean;
  onRun: (id: string) => void;
}) {
  const first = waitingOn[0];
  const agent = t.agent ?? "agent";
  const ok = okWords(t, now);
  const asks = t.questions.length > 0 || t.block?.kind === "needs_input" || t.block?.kind === "approval";
  const tag = (
    <Hint text={working ? `${agent} is working on it` : `Last run as ${agent}`}>
      <Tag className={working ? "agent-live" : undefined}>
        {working && <Pulse />}
        {agent}
      </Tag>
    </Hint>
  );
  return (
    <article className={`task${t.kind === "epic" ? " epic" : ""}`} data-id={t.id} data-state={t.state}>
      <div className="chips-row">
        <span className="ref">{t.id}</span>
        {t.kind !== "task" ? (
          <Tag tone="neutral" sans>
            {t.kind === "epic" ? "Epic" : "Idea"}
          </Tag>
        ) : (
          <Priority p={t.priority} quiet={t.column === "done"} />
        )}
        {project && (
          <a className="proj-link" href={href.board(project)} aria-label={`Board of ${project}`}>
            <Tag tone="neutral" className="proj">
              {project}
            </Tag>
          </a>
        )}
        {t.runId ? (
          <button type="button" className="card-run" aria-label={`${agent}, open its last run`} onClick={() => t.runId && onRun(t.runId)}>
            {tag}
          </button>
        ) : (
          t.agent && tag
        )}
        {t.class && (
          <Hint text="Size class">
            <Tag tone="neutral" sans>
              {t.class}
            </Tag>
          </Hint>
        )}
        {t.source &&
          (t.source.url ? (
            <a href={t.source.url} target="_blank" rel="noreferrer">
              <Tag tone="neutral" sans>
                {t.source.kind}
              </Tag>
            </a>
          ) : (
            <Tag tone="neutral" sans>
              {t.source.kind}
            </Tag>
          ))}
      </div>
      <h3><a className="card-open" href={to}>{t.title}</a></h3>
      {asks && (
        <div className="card-ask">
          <Pill tone="warn" outline compact className="waiting-badge">
            Waiting for you
          </Pill>
          <p>
            <b>{blockLabel(t.block?.kind ?? "needs_input")}</b> {t.questions[0]?.text ?? t.block?.reason}
          </p>
        </div>
      )}
      {epic && <div className="epic-line ellip">{epic.title}</div>}
      {epicProgress && (t.kind === "epic" || cards.length > 0) && <Progress done={epicProgress.done} total={epicProgress.total} />}
      {t.kind === "idea" && !cards.length && t.column !== "done" && !asks && <div className="status-line quiet">No cards yet</div>}
      {cards.length > 0 && (
        <ul className="card-cards">
          {cards.map((c) => <li key={c.t.id}><a className="status-line quiet" href={c.to}><Dot col={c.t.column} /><span>{c.t.title}</span></a></li>)}
        </ul>
      )}
      {t.state === "proposed" && <div className="status-line waiting">Proposed: not accepted yet</div>}
      {first && (
        <div className={`status-line ${first.blocked ? "changes" : "waiting"}`}>
          Waiting on {first.id}
          {first.blocked ? " (blocked)" : ""}
          {waitingOn.length > 1 ? ` +${waitingOn.length - 1}` : ""}
        </div>
      )}
      {t.droppedDeps.length > 0 && <div className="status-line changes">Needs a dropped task: {t.droppedDeps.join(", ")}</div>}
      {t.state === "landing" && <div className="status-line approved">Landing</div>}
      {t.state === "watching" && t.kind !== "idea" && <div className="status-line approved">Merged: watched for regressions</div>}
      {t.block && !asks && (
        <p className="card-err">
          <b>{blockLabel(t.block.kind)}</b> {t.block.reason}
        </p>
      )}
      {opened && <div className="status-line session">A session Ultron opened is on it</div>}
      {ok && <div className={okClass(t, now)}>{ok}</div>}
      {t.runAfter !== null && <div className="status-line">Retries at {hhmm(t.runAfter)}</div>}
      {(t.tokens !== null || t.branch || t.landedSha) && (
        <footer>
          {t.tokens !== null && (
            <Hint text="Tokens of all its runs, cache included">
              <span>{formatTokens(t.tokens)}</span>
            </Hint>
          )}
          {t.landedSha ? <code>{t.landedSha.slice(0, 7)}</code> : t.branch && <code>{t.branch}</code>}
        </footer>
      )}
    </article>
  );
}
