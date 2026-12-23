import { useLayoutEffect, useRef, useState } from "react";
import type { AgentRun } from "../api/types";
import { RunDrawer } from "../components/RunDrawer";
import { errorText } from "../lib/errors";
import { running } from "../lib/live";
import { leavePanel, markPanel, type PanelStep } from "../lib/panelHistory";
import { href, navigate } from "../lib/router";
import { useLive } from "../state/live";
import { EmptyState } from "../ui";
import { useAsync, useNow } from "../lib/hooks";
import { staleWords } from "../lib/limits";
import { itemSlug, projectName } from "../lib/slug";
import type { Item, ItemDetail } from "../api/board";
import { Board, ProjectPicker } from "./Board";
import { NewIdea } from "./NewIdea";
import { cutWords } from "./cards";
import { TaskPanel } from "./TaskPanel";
import { useItems, useOpened } from "./useItems";

const REFRESH_MS = 5000;

/** The board of one project or of all of them. Keyed by scope, so a change of project starts clean. `item` is the task whose panel is open over it. */
export function BoardView({ scope, item, refreshMs = REFRESH_MS }: { scope: string; item?: string; refreshMs?: number }) {
  const { projects, liveRuns } = useLive();
  const [run, setRun] = useState<{ id: string; row?: AgentRun; over?: string; press: number } | null>(null);
  if (run && run.over !== item) setRun(null); // Back took away the panel it was opened from
  // Each press asks again, also for the run that could not be read.
  const openRun = (id: string, row?: AgentRun) => setRun((r) => ({ id, row, over: item, press: (r?.press ?? 0) + 1 }));
  const now = useNow(15_000);
  // The board's own name for the project: lower case, or null for one that has no board.
  const slug = itemSlug(scope);
  const read = useItems(slug, refreshMs);
  // An idea is on the board as soon as the brain gave it back, and not only at the next refresh.
  const [sent, setSent] = useState<Item[]>([]);
  const items = read.items && [...read.items, ...sent.filter((t) => !read.items?.some((x) => x.id === t.id))];
  const got = { ...read, items };
  const { cut, at } = got;
  const opened = useOpened(items, refreshMs);
  const error = slug === null ? `"${projectName(scope)}" has no board: only named projects hold tasks.` : got.error;
  const missing = cutWords(cut, "shown");

  const slugs = [...new Set([...projects.flatMap((p) => itemSlug(p.slug) ?? []), ...(items ?? []).map((t) => t.project), ...(slug && slug !== "all" ? [slug] : [])])].sort();
  const last = useRef<PanelStep | null>(undefined);
  useLayoutEffect(() => {
    last.current = item ? markPanel(last.current) : null;
  }, [item]);
  const closePanel = () => {
    leavePanel(scope === "all" ? href.kanban : href.board(scope), last.current);
    // Nothing opened a panel that came from a link: the focus goes to its card.
    if (document.activeElement === document.body) document.querySelector<HTMLElement>(`.task[data-id="${item}"] .card-open`)?.focus();
  };
  const onScope = (s: string) => navigate(s === "all" ? href.kanban : href.board(s));
  const tasks = (items ?? []).filter((t) => t.kind === "task");
  const onSent = (t: ItemDetail) => {
    const { column } = t;
    if (column) setSent((all) => [...all, { ...t, column }]);
    navigate(href.item(scope === "all" ? "all" : t.project, t.id));
  };
  return (
    <div className="ds">
      <div className="page-head">
        <h1>Kanban</h1>
        {items && (
          <span className="board-count">
            {tasks.length} tasks · {tasks.filter((t) => t.column === "ready").length} queued
          </span>
        )}
        {missing && <span className="board-count">{missing}</span>}
        {items && error && (
          <span className="board-stale" role="status">
            {staleWords(error, at, now)}
          </span>
        )}
        <NewIdea project={slug === "all" ? null : slug} projects={slugs} onSent={onSent} />
      </div>
      {!items ? (
        <>
          <div className="filter-bar"><ProjectPicker scope={slug ?? scope} projects={slugs} onScope={onScope} /></div>
          <p className={got.error ? "bad" : "muted"} role={got.error ? "alert" : "status"}>{error ?? "Loading…"}</p>
        </>
      ) : items.length === 0 && scope === "all" ? (
        <EmptyState title="No items yet">
          <p className="muted">Work items appear here once a project has them.</p>
        </EmptyState>
      ) : (
        <Board items={items} scope={slug ?? scope} projects={slugs} onScope={onScope} now={now} opened={opened} working={new Set(running(liveRuns).map((r) => r.id))} onRun={(id) => openRun(id)} />
      )}
      {/* Before the panel, so Back closes it first: a panel closed under it could not give the focus back. */}
      {run && <OpenRun key={run.press} id={run.id} row={run.row} onClose={() => setRun(null)} />}
      {item && <TaskPanel id={item} scope={slug ?? scope} board={{ ...got, error }} refreshMs={refreshMs} onRun={(r) => openRun(r.id, r)} onClose={closePanel} />}
    </div>
  );
}

/** The drawer of a run. It may be older than any run the live state holds, so it is asked for by id; `row` is what the opener knew. */
function OpenRun({ id, row, onClose }: { id: string; row?: AgentRun; onClose: () => void }) {
  const { adapter, live } = useLive();
  const now = useNow(5_000);
  const got = useAsync((s) => adapter.getRun(id, s), [adapter, id]);
  const run = live.runs.find((r) => r.id === id) ?? (got.state === "ready" ? got.data : row);
  if (run) return <RunDrawer run={run} now={now} onClose={onClose} />;
  return got.state === "error" ? <p className="bad" role="alert">Could not read the run: {errorText(got.error)}</p> : null;
}
