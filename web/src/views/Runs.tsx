import { useDeferredValue, useMemo, useState } from "react";
import { MAX_RUN_LIMIT, MAX_RUN_Q } from "../api/http";
import type { AgentRun, RunFilter, RunPage } from "../api/types";
import { RunDrawer } from "../components/RunDrawer";
import { RunList } from "../components/RunList";
import { errorText } from "../lib/errors";
import { useAsync, useNow } from "../lib/hooks";
import { FIVE_HOUR, SEVEN_DAY } from "../lib/limits";
import { mergeRuns, running } from "../lib/live";
import { matchesRun, overlayRuns, runsEmptyText } from "../lib/runs";
import { CHIPS, CHIP_LABEL, RANGES, chipCounts, inRange, isNoise, matchesChip, type Chip, type Range } from "../lib/runtree";
import { liveFirst } from "../lib/runwords";
import { OTHER, projectName } from "../lib/slug";
import { useStale } from "../lib/useSphere";
import { usedWords } from "../lib/usage";
import { useLive } from "../state/live";
import { Button, Card, ChoicePill, Empty, Input, Metric, Metrics, Picker } from "../ui";
import "./Runs.css";

const EMPTY: AgentRun[] = [];
const FIRST_PAGE: RunFilter = { limit: MAX_RUN_LIMIT };

/** A fetched page of runs, kept current by the live stream; every live run that matches joins it. */
export function useLiveOverlay(rows: AgentRun[], filter: RunFilter): AgentRun[] {
  const { live, liveRuns } = useLive();
  return useMemo(
    () => mergeRuns(liveRuns.filter((r) => matchesRun(r, filter)), overlayRuns(rows, live.runs, filter)),
    [rows, live.runs, liveRuns, filter],
  );
}

/** First page of a run query, plus the pages past it fetched by X-Next-Cursor. */
export function useRunPages(query: RunFilter) {
  const { adapter } = useLive();
  const res = useAsync((s) => adapter.listRuns(query, s), [adapter, query]);
  // Pages past the first, fetched by X-Next-Cursor; tied to the query they belong to.
  const [more, setMore] = useState<{ query: RunFilter; page: RunPage; busy: boolean; error: Error | null } | null>(null);
  const extra = more?.query === query ? more : null;
  const first = res.state === "ready" ? res.data : null;
  const fetched = useMemo(() => (first ? [...first.runs, ...(extra?.page.runs ?? [])] : EMPTY), [first, extra]);
  const next = extra ? extra.page.next : first?.next ?? null;
  const loadMore = () => {
    if (!next) return;
    const prev = extra?.page.runs ?? [];
    setMore({ query, page: { runs: prev, next }, busy: true, error: null });
    adapter.listRuns({ ...query, cursor: next }).then(
      (p) => setMore((m) => (m?.query === query ? { query, page: { runs: [...prev, ...p.runs], next: p.next }, busy: false, error: null } : m)),
      (e: unknown) => setMore((m) => (m?.query === query ? { ...m, busy: false, error: e instanceof Error ? e : new Error(String(e)) } : m)),
    );
  };
  return { res, fetched, next, extra, loadMore };
}

/** "Load older runs" and the error from a failed page. */
export function RunPager({ next, extra, onMore }: { next: string | null; extra: { busy: boolean; error: Error | null } | null; onMore: () => void }) {
  if (!next && !extra?.error) return null;
  return (
    <div className="run-foot">
      {extra?.error && <p className="bad small" role="alert">{errorText(extra.error)}</p>}
      {next && <Button onClick={onMore} disabled={extra?.busy}>{extra?.busy ? "Loading…" : "Load older runs"}</Button>}
    </div>
  );
}

const RANGE_LABEL: Record<Range, string> = { "24h": "Last 24 hours", "7d": "Last 7 days", all: "Everything loaded" };
const options = (all: string, values: Iterable<string>) => [{ value: "", label: all }, ...[...new Set(values)].sort().map((v) => ({ value: v, label: v }))];

const projectOptions = (slugs: string[]) => {
  const named = options("All", slugs.filter((s) => s !== OTHER));
  return slugs.includes(OTHER) ? [...named, { value: OTHER, label: projectName(OTHER) }] : named;
};

export function Runs() {
  const stale = useStale();
  const { projects, live, liveRuns, status } = useLive();
  const now = useNow(5_000);
  const [filter, setFilter] = useState<RunFilter>(FIRST_PAGE);
  const [chip, setChip] = useState<Chip | null>(null);
  const [range, setRange] = useState<Range>("24h");
  const [agent, setAgent] = useState("");
  const [showNoise, setShowNoise] = useState(false);
  const [drawer, setDrawer] = useState<string | null>(null);
  const q = useDeferredValue(filter.q ?? "");
  const query = useMemo(() => ({ ...filter, q }), [filter, q]);
  const { res, fetched, next, extra, loadMore } = useRunPages(query);
  const rows = useLiveOverlay(fetched, query);
  const set = (patch: Partial<RunFilter>) => setFilter((f) => ({ ...f, ...patch }));

  const scoped = rows.filter((r) => inRange(r, range, now) && (!agent || r.agent === agent));
  const visible = showNoise ? scoped : scoped.filter((r) => !isNoise(r, now));
  const held = scoped.length - visible.length;
  const counts = chipCounts(visible, now);
  const shown = liveFirst(visible.filter((r) => matchesChip(r, chip, now)), now);
  const opened = drawer ? rows.find((r) => r.id === drawer) : undefined;

  return (
    <div className="ds">
      <div className="page-head"><h1>Runs</h1></div>
      <Metrics>
        <Metric label="Running now" value={status === "ready" ? String(running(liveRuns).length) : "—"} sub={stale ?? "all projects"} />
        <Metric label="5-hour window" value={usedWords(live.limits, FIVE_HOUR, now)} />
        <Metric label="7-day window" value={usedWords(live.limits, SEVEN_DAY, now)} />
      </Metrics>
      <div className="run-filters" role="search" aria-label="Filter runs">
        <Input type="search" aria-label="Search runs" placeholder="Item, agent, model or run id" value={filter.q ?? ""} onChange={(e) => set({ q: e.target.value })} autoComplete="off" spellCheck={false} maxLength={MAX_RUN_Q} />
        <Picker label="Project" value={filter.project ?? ""} active={!!filter.project} onChange={(v) => set({ project: v || undefined })} options={projectOptions(projects.map((p) => p.slug))} />
        <Picker label="Agent" value={agent} active={!!agent} onChange={setAgent} options={options("All", [...rows.map((r) => r.agent).filter(Boolean), ...(agent ? [agent] : [])])} />
        <Picker label="When" value={range} onChange={setRange} options={RANGES.map((r) => ({ value: r, label: RANGE_LABEL[r] }))} />
      </div>
      <div className="run-filters" role="group" aria-label="Filter by status">
        <ChoicePill on={chip === null} onClick={() => setChip(null)}>All {visible.length}</ChoicePill>
        {CHIPS.map((c) => <ChoicePill key={c} on={chip === c} onClick={() => setChip(chip === c ? null : c)}>{CHIP_LABEL[c]} {counts[c]}</ChoicePill>)}
      </div>
      {res.state === "error" ? (
        <Card><p className="bad" role="alert">{errorText(res.error)}</p></Card>
      ) : res.state === "loading" ? (
        <Card><p className="muted" role="status">Loading…</p></Card>
      ) : (
        <Card className="run-card">
          {shown.length ? <RunList rows={shown} now={now} withProject onOpen={setDrawer} /> : <Empty>{rows.length === 0 ? runsEmptyText(next !== null) : "No loaded run matches these filters."}</Empty>}
          {(held > 0 || showNoise) && (
            <div className="run-foot">
              <span className="muted small">{showNoise ? "Showing runs that did nothing" : `${held} runs that did nothing are hidden`}</span>
              <Button size="sm" aria-pressed={showNoise} onClick={() => setShowNoise((v) => !v)}>{showNoise ? "Hide" : "Show"}</Button>
            </div>
          )}
          <RunPager next={next} extra={extra} onMore={loadMore} />
        </Card>
      )}
      {opened && <RunDrawer key={opened.id} run={opened} now={now} onClose={() => setDrawer(null)} />}
    </div>
  );
}
