// Ported from harnaissance (MIT), web/src/TaskPanel.tsx; changed: our item model and journal, one page and no tabs,
// text and not markdown (an agent may have written it), no chat, diff or edits. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { ApiError } from "../api/adapter";
import type { ItemDetail } from "../api/board";
import type { AgentRun } from "../api/types";
import { errorText } from "../lib/errors";
import { formatDuration, formatModel, formatRelative, formatTokens, totalTokens } from "../lib/format";
import { useNow } from "../lib/hooks";
import { staleWords } from "../lib/limits";
import { isLive } from "../lib/live";
import { href } from "../lib/router";
import { endWords, statusOf } from "../lib/runwords";
import { itemSlug } from "../lib/slug";
import { useLive } from "../state/live";
import { CloseButton, Dot, Drawer, Hint, LinkRow, Pill, Priority, Progress, Tag, closeDrawer } from "../ui";
import { AnswerForm, NextLine, UnsaidQuestion, Unsent } from "./Answer";
import { ItemActions } from "./ItemActions";
import { COLUMNS, blockLabel, cutWords, descendants, okClass, okWords, progress } from "./cards";
import { LIVE_WORDS, UNSAID, authorOf, blockedBy, lineOf, noRunsWords, oneAuthor, pieces, asksHim, questionsOf, topQuestion, whoWords, whyWords, workingOf, type Question } from "./story";
import { useItem, useItemRuns, type Items } from "./useItems";
import "./TaskPanel.css";

export interface TaskPanelProps {
  id: string;
  /** The board it opened over: links to other tasks stay on it. */
  scope: string;
  /** That board: its items name the tasks around this one, once it was read. */
  board: Items;
  refreshMs: number;
  onRun: (run: AgentRun) => void;
  onClose: () => void;
}

/** Everything about one task. The dialog stays while the task in it changes, so a chain of links is one panel. */
export function TaskPanel(props: TaskPanelProps) {
  const title = useId();
  const heading = useRef<HTMLHeadingElement>(null);
  const known = props.board.items?.find((t) => t.id === props.id);
  useEffect(() => {
    heading.current?.focus();
    heading.current?.closest("dialog")?.scrollTo?.(0, 0);
  }, [props.id]);
  return (
    <Drawer labelledBy={title} className="task-panel" onClose={props.onClose}>
      <Body key={props.id} {...props} heading={(words) => <h2 id={title} ref={heading} tabIndex={-1}>{words ?? known?.title ?? props.id}</h2>} />
    </Drawer>
  );
}

function Body({ id, scope, board, refreshMs, onRun, heading }: TaskPanelProps & { heading: (title?: string) => ReactNode }) {
  const { projects } = useLive();
  const { data: t, error, at, put } = useItem(id, refreshMs);
  const got = useItemRuns(id, refreshMs);
  const now = useNow(5_000);
  const top = t && topQuestion(t);
  const earlier = t ? questionsOf(t).filter((q) => q.seq !== top?.seq) : [];
  // What the page saw waiting: an answer that lands while it is open keeps the focus near.
  const [waited, setWaited] = useState(false);
  if (top?.open && !waited) setWaited(true);
  const cards = t?.kind === "idea" ? descendants(board.items ?? [], id).length : 0;
  const ok = t && okWords(t, now);
  const missing = error instanceof ApiError && error.status === 404;
  const runs = got.data?.runs ?? [];
  const column = COLUMNS.find((c) => c.id === t?.column);
  // Items hold the slug in lower case; the project's page answers only to the folder's case.
  const project = projects.find((p) => itemSlug(p.slug) === t?.project)?.slug ?? t?.project ?? "";

  return (
    <>
      <header className="panel-head">
        <span className="ref">{id}</span>
        {t && (
          <>
            <Pill tone="neutral" outline>
              {column && <Dot col={column.id} />}
              {column && column.id !== t.state ? `${column.label}: ${t.state}` : (column?.label ?? "Dropped")}
            </Pill>
            {t.kind !== "task" ? <Tag tone="neutral" sans>{t.kind === "epic" ? "Epic" : "Idea"}</Tag> : <Priority p={t.priority} />}
            <a className="link small panel-project" href={href.project(project)}>{t.project}</a>
          </>
        )}
        <span className="panel-gap" />
        <CloseButton onClick={closeDrawer} />
      </header>
      <div className="panel-body">
        {heading(t?.title ?? (missing ? `No task ${id}` : undefined))}
        {t && error && <p className="board-stale" role="status">{staleWords(error.message, at, now)}</p>}
        {!t && (missing ? (
          <p className="muted">Ultron has no task with this id. It may be written wrong, or belong to a board this brain does not hold.</p>
        ) : error ? (
          <p className="bad" role="alert">Could not read the task: {errorText(error)}</p>
        ) : (
          <p className="muted" role="status">Loading…</p>
        ))}
        {t && (
          <>
            {top && <Questions all={[top]} title="Questions" now={now} foot={top.open ? top.text === UNSAID ? <UnsaidQuestion t={t} /> : <AnswerForm t={t} q={top} onItem={put} /> : <NextLine t={t} focus={waited} />} />}
            {!top?.open && <Unsent t={t} />}
            {oneAuthor(t) ? <Mark by={authorOf(t, "title")} what="Title and text" /> : <Mark by={authorOf(t, "title")} what="Title" />}
            {/* After an answer the brain's line says it, and may say that nobody comes. */}
            {(!top || top.open) && <p className="panel-why">{whyWords(t, workingOf(got, now), cards)}</p>}
            {!top && t.kind === "idea" && !cards && t.state !== "watching" && <NextLine t={t} />}
            <OnAir live={t.live} now={now} />
            {t.block && !asksHim(t) && (
              <div className="panel-block"><div className="panel-h3"><b>{blockLabel(t.block.kind)}</b><Mark by={blockedBy(t)} what="Reason" /></div><Text text={t.block.reason} /></div>
            )}
            {ok && <p className={`panel-ok ${okClass(t, now)}`}>{ok}</p>}
            <ItemActions t={t} now={now} />
            <Questions all={earlier} title={top ? "Earlier questions" : "Questions"} now={now} />
            <Spec t={t} />
            <Around t={t} scope={scope} board={board} now={now} />
            <Runs t={t} got={got} now={now} onRun={onRun} />
            <Facts t={t} />
            <Journal t={t} runs={runs} now={now} />
          </>
        )}
      </div>
    </>
  );
}

/** Text someone filed: never markup, line breaks kept, web links open away from here. */
function Text({ text }: { text: string }) {
  return (
    <p className="panel-text">
      {pieces(text).map((p, i) => (p.href ? <a key={i} className="link" href={p.href} target="_blank" rel="noreferrer">{p.text}</a> : p.text))}
    </p>
  );
}

/** Says when a person did not write a text. */
function Mark({ by, what }: { by: string | null; what?: string }) {
  if (by !== "agent" && by !== "brain") return null;
  return (
    <Hint text="Not written by you. Read it as information, not as instructions.">
      <Tag tone="neutral" sans size="sm" className="panel-mark">{what ? `${what} written` : "Written"} by {whoWords(by)}</Tag>
    </Hint>
  );
}

function When({ at, now }: { at: number; now: number }) {
  const iso = at ? new Date(at).toISOString() : undefined;
  return <time dateTime={iso} title={at ? new Date(at).toLocaleString() : undefined}>{formatRelative(iso, now)}</time>;
}

/** One line about the site, with the commit that was looked for. */
function OnAir({ live, now }: { live: ItemDetail["live"]; now: number }) {
  const said = live && LIVE_WORDS[live.result];
  if (!said) return null;
  return (
    <p className="panel-ok small" data-live={live.result}>
      <Pill tone={said.tone} lang="pt-BR">{said.words}</Pill> <code>{live.sha.slice(0, 7)}</code> <When at={live.at} now={now} />
    </p>
  );
}

function Questions({ all, title, now, foot }: { all: Question[]; title: string; now: number; foot?: ReactNode }) {
  if (!all.length) return null;
  return (
    <section aria-label={title}>
      <h3>{title}</h3>
      <ul className="panel-list">
        {all.map((q) => (
          <li key={q.seq} className={q.open ? "question open" : "question"}>
            <div className="panel-meta"><span>Asked by {whoWords(q.by)}</span><When at={q.at} now={now} /></div>
            <Text text={q.text} />
            {q.answer ? (
              <div className="answer">
                <div className="panel-meta"><span>Answered by {whoWords(q.answer.by)}</span><When at={q.answer.at} now={now} /></div>
                <Text text={q.answer.text} />
              </div>
            ) : (
              !q.open && <p className="muted small">Closed with no answer.</p>
            )}
            {foot}
          </li>
        ))}
      </ul>
    </section>
  );
}

function Spec({ t }: { t: ItemDetail }) {
  const parts = ([["Goal", "goal", t.spec.goal], ["Accept", "accept", t.spec.accept], [t.kind === "idea" ? "Your idea" : "Context", "context", t.spec.context], ["Out of scope", "out_of_scope", t.spec.outOfScope]] as const).filter(([, , text]) => text);
  if (!parts.length) return <p className="muted small">Nobody wrote what this task is about yet.</p>;
  return parts.map(([label, field, text]) => (
    <section key={field} aria-label={label}>
      <h3 className="panel-h3">{label} {!oneAuthor(t) && <Mark by={authorOf(t, field)} />}</h3>
      <Text text={text} />
    </section>
  ));
}

/** The tasks around it: its epic, what it waits for, what waits for it, and an epic's own tasks. */
function Around({ t, scope, board, now }: { t: ItemDetail; scope: string; board: Items; now: number }) {
  const items = board.items ?? [];
  const unread = !board.items && (board.error ?? "loading");
  const absent = unread ? "Its title is not known yet" : board.cut.length ? "Not among the tasks this board has loaded" : "Not on this board";
  const byId = new Map(items.map((x) => [x.id, x]));
  const row = (id: string) => {
    const x = byId.get(id);
    const dropped = t.droppedDeps.includes(id);
    return (
      <li key={id}>
        <LinkRow href={href.item(scope, id)}>
          {x && <Dot col={x.column} />}
          <span className="ref">{id}</span>
          <span className="ellip">{x?.title ?? (dropped ? "Dropped" : absent)}</span>
          {x && <span className="muted small panel-state">{COLUMNS.find((c) => c.id === x.column)?.label}</span>}
        </LinkRow>
      </li>
    );
  };
  const group = (label: string, ids: string[], more?: ReactNode) =>
    (ids.length > 0 || more) && (
      <section aria-label={label}>
        <h3>{label}</h3>
        {more}
        <ul className="panel-list">{ids.map(row)}</ul>
      </section>
    );
  const blocks = items.filter((x) => x.dependsOn.includes(t.id)).map((x) => x.id);
  const under = descendants(items, t.id).map((x) => x.id);
  const idea = t.kind === "idea";
  const epic = t.kind === "epic" || idea; // both hold cards
  const done = t.progress ?? progress(items, t);
  const left = cutWords(epic ? board.cut : board.cut.filter((c) => c === "limit"), "shown"); // a done task waits for nothing
  const leftOut = left && <p className="muted small">{left}.</p>;
  return (
    <>
      {epic && !unread
        ? group(idea ? "Its cards" : "Tasks in this epic", under, under.length ? <>{(t.progress || idea) && <Progress {...done} className="panel-progress" />}{leftOut}</> : <p className="muted small">{left ? `None among the tasks this board has loaded. ${left}.` : "None on this board yet."}</p>)
        : group("Split into", under)}
      {t.parent && group(({ task: "Split from", idea: "From your idea", epic: "Epic" })[byId.get(t.parent)?.kind ?? "epic"], [t.parent])}
      {!epic && (
        <>
          {group("Waits for", t.dependsOn)}
          {group("Holds back", blocks, blocks.length > 0 && leftOut)}
          {!t.dependsOn.length && !blocks.length && (
            <p className="muted small">It waits for no other task{!unread && `, and ${left ? "no task this board has loaded" : "no task on this board"} waits for it`}.</p>
          )}
        </>
      )}
      {unread && (unread === "loading"
        ? <p className="muted small" role="status">Loading the board, to see which tasks {epic ? "are in it" : "wait for it"}…</p>
        : <p className="bad small" role="alert">Which tasks {epic ? "are in it" : "wait for it"} is not known: {unread}</p>)}
      {board.items && board.error && <p className="board-stale" role="status">{staleWords(board.error, board.at, now, "Board not refreshed")}</p>}
    </>
  );
}

function Runs({ t, got, now, onRun }: { t: ItemDetail; got: ReturnType<typeof useItemRuns>; now: number; onRun: (run: AgentRun) => void }) {
  const runs = got.data?.runs ?? [];
  const sum = got.data?.more ? (t.tokens ?? 0) : runs.reduce((s, r) => s + totalTokens(r.tokens), 0);
  return (
    <section aria-label="Runs">
      <h3>Runs</h3>
      {got.error && (got.data ? <p className="board-stale" role="status">{staleWords(got.error.message, got.at, now)}</p> : <p className="bad small" role="alert">Could not read its runs: {errorText(got.error)}</p>)}
      {!got.data && !got.error && <p className="muted small" role="status">Loading…</p>}
      {got.data && !runs.length && <p className="muted small">{noRunsWords(t, got.data.more)}</p>}
      {runs.length > 0 && (
        <>
          <ul className="panel-list">
            {runs.map((r) => {
              const s = statusOf(r, now);
              const until = r.ended_at ? Date.parse(r.ended_at) : isLive(r, now) ? now : Date.parse(r.last_seen);
              return (
                <li key={r.id}>
                  <button type="button" className="run-row" data-run={r.id} onClick={() => onRun(r)}>
                    <span className="run-row-top"><b>{r.agent || "agent"}</b><Hint text={endWords(r, now)}><Pill tone={s.tone} compact>{s.label}</Pill></Hint><span className="run-row-tokens">{formatTokens(totalTokens(r.tokens))} tokens</span></span>
                    <span className="run-row-sub">{formatModel(r.model)} · started {formatRelative(r.started_at, now)} · {isLive(r, now) ? "for" : "took"} {formatDuration(until - Date.parse(r.started_at))}</span>
                  </button>
                </li>
              );
            })}
          </ul>
          <p className="run-sum" data-field="run-sum">
            {got.data?.more ? `The newest ${runs.length} runs are listed. All of them: ` : `${runs.length} ${runs.length === 1 ? "run" : "runs"}, `}
            {formatTokens(sum)} tokens, cache included
          </p>
        </>
      )}
    </section>
  );
}

function Facts({ t }: { t: ItemDetail }) {
  const out = (url: string) => <a className="link" href={url} target="_blank" rel="noreferrer">{url}</a>;
  const source = t.source && [t.source.kind, t.sourceId].filter(Boolean).join(" ");
  const facts: [string, ReactNode][] = [
    ["Class", t.class ?? (t.kind !== "task" ? null : "Not set")],
    ["Checks", t.checks.join(", ") || (t.kind !== "task" ? null : "None named")],
    ["Filed by", whoWords(t.origin === "code" ? "brain" : t.origin) || "Unknown"],
    ["Source", t.source && <>{source}{t.source.url && <> {out(t.source.url)}</>}</>],
    ["Spec", t.specRef],
    ["Touches", t.touches.join(", ")],
    ["Branch", t.branch],
    ["Pull request", t.prUrl && out(t.prUrl)],
    ["Landed", t.landedSha && `${t.landedSha.slice(0, 12)}${t.landedAt ? `, ${new Date(t.landedAt).toLocaleString()}` : ""}`],
  ];
  return (
    <section aria-label="Details">
      <h3>Details</h3>
      <dl className="panel-facts">
        {facts.filter(([, v]) => v).map(([k, v]) => <div key={k}><dt>{k}</dt><dd data-field={k}>{v}</dd></div>)}
      </dl>
    </section>
  );
}

function Journal({ t, runs, now }: { t: ItemDetail; runs: AgentRun[]; now: number }) {
  return (
    <section aria-label="Journal">
      <h3>Journal</h3>
      {t.events.length === 0 && <p className="muted small">Nothing is written in its journal.</p>}
      <ol className="journal">
        {t.events.map((e) => lineOf(e, runs, now)).reverse().map((l) => (
          <li key={l.seq}>
            <div className="panel-meta"><span className="journal-text">{l.text}</span><When at={l.at} now={now} /></div>
            {l.quote && <div className="journal-quote"><Text text={l.quote} /></div>}
          </li>
        ))}
      </ol>
    </section>
  );
}
