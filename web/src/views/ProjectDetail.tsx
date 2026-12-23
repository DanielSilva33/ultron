import { useMemo, useState } from "react";
import { ApiError } from "../api/adapter";
import type { Column } from "../api/board";
import { cutWords } from "../board/cards";
import { NewIdea } from "../board/NewIdea";
import { useItems } from "../board/useItems";
import { RunDrawer } from "../components/RunDrawer";
import { RunList } from "../components/RunList";
import { errorText } from "../lib/errors";
import { formatTokens } from "../lib/format";
import { useAsync, useNow } from "../lib/hooks";
import { FIVE_HOUR, SEVEN_DAY, staleWords } from "../lib/limits";
import { isLive } from "../lib/live";
import { href, navigate } from "../lib/router";
import { itemSlug, projectName } from "../lib/slug";
import { isNoise } from "../lib/runtree";
import { liveFirst } from "../lib/runwords";
import { useStale } from "../lib/useSphere";
import { usedWords } from "../lib/usage";
import { useLive } from "../state/live";
import { Card, Empty, Metric, Metrics } from "../ui";
import { RunPager, useLiveOverlay, useRunPages } from "./Runs";
import "./ProjectDetail.css";

const REFRESH_MS = 5000;
const COLUMNS: [Column, string][] = [["backlog", "Backlog"], ["ready", "Ready"], ["running", "Running"], ["review", "Review"], ["blocked", "Blocked"], ["done", "Done"]];

/** One project: what runs now, where its tasks stand, what it used, what ran lately. */
export function ProjectDetail({ slug }: { slug: string }) {
  const { adapter, live, projects } = useLive();
  const stale = useStale();
  const now = useNow(5_000);
  const detail = useAsync((s) => adapter.getProject(slug, s), [adapter, slug]);
  const boardSlug = itemSlug(slug);
  const board = useItems(boardSlug, REFRESH_MS);
  const runFilter = useMemo(() => ({ project: slug, limit: 100 }), [slug]);
  const { res, fetched, next, extra, loadMore } = useRunPages(runFilter);
  const runs = useLiveOverlay(fetched, runFilter);
  const [drawer, setDrawer] = useState<string | null>(null);

  if (detail.state !== "ready") {
    const missing = detail.state === "error" && detail.error instanceof ApiError && detail.error.status === 404;
    return (
      <div className="ds">
        <div className="page-head"><h1>{projectName(slug)}</h1></div>
        <Card>
          {detail.state === "loading" ? <p className="muted" role="status">Loading…</p>
            : missing ? <p>No project has this name. <a className="link" href={href.overview}>Back to home</a></p>
            : <p className="bad" role="alert">{errorText(detail.error)}</p>}
        </Card>
      </div>
    );
  }
  const p = projects.find((x) => x.slug === slug) ?? detail.data.project;
  const all = projects.reduce((n, x) => n + x.tokens_week, 0);
  const running = runs.filter((r) => isLive(r, now));
  const recent = runs.filter((r) => !isLive(r, now) && !isNoise(r, now));
  // It only has items: no session, so no run, was ever seen here.
  const unseen = p.last_seen === null && runs.length === 0;
  const tasks = (board.items ?? []).filter((t) => t.kind === "task");
  const missing = cutWords(board.cut, "counted");
  const opened = drawer ? runs.find((r) => r.id === drawer) : undefined;
  const runsState = res.state === "loading" ? <p className="muted" role="status">Loading…</p> : res.state === "error" ? <p className="bad" role="alert">{errorText(res.error)}</p> : null;

  return (
    <div className="ds">
      <div className="page-head"><h1>{projectName(p.slug)}</h1>{boardSlug && <NewIdea project={boardSlug} projects={projects.flatMap((x) => itemSlug(x.slug) ?? [])} onSent={(t) => navigate(href.item(t.project, t.id))} />}</div>
      <Card aria-labelledby="pj-now">
        <h2 id="pj-now">Running now</h2>
        {running.length ? <RunList rows={liveFirst(running, now)} now={now} onOpen={setDrawer} /> : runsState ?? <Empty>{stale ? "Nothing ran here at the last answer." : unseen ? "No session yet. The first one that opens in this project shows here." : "Nothing is running here."}</Empty>}
        {stale && <p className="bad small" role="status">{stale}</p>}
      </Card>
      <Card aria-labelledby="pj-board">
        <h2 id="pj-board">Board</h2>
        {boardSlug === null ? <p className="muted">These runs belong to no named project, so they have no board.</p> : board.items ? (
          <a className="pj-columns" href={href.board(boardSlug)} aria-label="Open the board of this project">
            {COLUMNS.map(([id, label]) => <span key={id} data-column={id}><strong>{tasks.filter((t) => t.column === id).length}</strong>{label}</span>)}
          </a>
        ) : <p className={board.error ? "bad" : "muted"} role={board.error ? "alert" : "status"}>{board.error ?? "Loading…"}</p>}
        {missing && <p className="muted small">{missing}.</p>}
        {board.items && board.error && <p className="bad small" role="status">{staleWords(board.error, board.at, now)}</p>}
      </Card>
      <Card aria-labelledby="pj-spend">
        <h2 id="pj-spend">Spend</h2>
        <Metrics>
          <Metric label="Tokens, 7 days" value={formatTokens(p.tokens_week)} sub={all > 0 ? `${Math.round((p.tokens_week / all) * 100)}% of all projects` : undefined} />
          <Metric label="Runs today" value={String(p.runs_today)} />
          <Metric label="5-hour window" value={usedWords(live.limits, FIVE_HOUR, now)} sub="all projects" />
          <Metric label="7-day window" value={usedWords(live.limits, SEVEN_DAY, now)} sub="all projects" />
        </Metrics>
      </Card>
      <Card aria-labelledby="pj-recent">
        <h2 id="pj-recent">Recent runs</h2>
        {recent.length ? <RunList rows={liveFirst(recent, now)} now={now} onOpen={setDrawer} /> : runsState ?? <Empty>{unseen ? "No session yet." : "No run has finished here yet."}</Empty>}
        <RunPager next={next} extra={extra} onMore={loadMore} />
      </Card>
      {opened && <RunDrawer key={opened.id} run={opened} now={now} onClose={() => setDrawer(null)} />}
    </div>
  );
}
