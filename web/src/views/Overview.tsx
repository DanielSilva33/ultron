// Ported from harnaissance (MIT), web/src/Overview.tsx; changed: all projects at once, our five questions, limits.
// Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import type { ReactNode } from "react";
import { useItems } from "../board/useItems";
import { LimitBar } from "../components/LimitBar";
import { errorText } from "../lib/errors";
import { Sphere } from "../components/Sphere";
import { formatModel } from "../lib/format";
import { BROKEN, boardNote, brokeAt, brokeLastDay, upNext, waitingCount, waitsOnYou } from "../lib/home";
import { useAsync, useLimitsNow, useNow } from "../lib/hooks";
import { meterGauges, spanWords } from "../lib/limits";
import { running } from "../lib/live";
import { useSphere, useStale } from "../lib/useSphere";
import { href } from "../lib/router";
import { projectName } from "../lib/slug";
import { useLive } from "../state/live";
import { Button, Card, Empty, Pill, type Tone } from "../ui";
import "./Overview.css";

const SHOWN = 6;
const REFRESH_MS = 5000;

/** Home, for every project: what runs, what waits on you, what is next, how much limit is used, what broke. */
export function Overview({ refreshMs = REFRESH_MS }: { refreshMs?: number }) {
  const { adapter, live, liveRuns, status, error, retry } = useLive();
  const now = useNow(15_000);
  const limitsNow = useLimitsNow(live.limits);
  const board = useItems("all", refreshMs);
  const minute = Math.floor(now / 60_000);
  const broken = useAsync(
    (s) => Promise.all(BROKEN.map((status) => adapter.listRuns({ status, limit: 50 }, s))).then((ps) => ps.flatMap((p) => p.runs)),
    [adapter, minute],
  );

  const waits = board.items && waitsOnYou(board.items, now);
  const next = board.items && upNext(board.items);
  const stale = useStale();
  // The board on screen may be old, short, or both: neither may read as "nothing".
  const note = boardNote(board, now, "shown");
  const boardState = board.items ? null : (note ?? "Loading…");
  const short = board.cut.includes("limit");
  const noItem = (none: string, then: string, seen: string) => (board.error ? then : short ? seen : none);
  const broke = broken.state === "ready" ? brokeLastDay(broken.data, live.runs, now) : null;
  const face = useSphere(waitingCount(board, now));

  return (
    <div className="ds">
      <header className="home-head">
        <a className="home-face" href={href.ultron}><Sphere state={face} /></a>
        <div>
          <div className="home-state" data-tone={face.tone}>Ultron · {face.label}</div>
          <h1>Home</h1>
          {status === "ready" && (
            <p className="muted">
              {running(liveRuns).length} running{waits && ` · ${waits.length}${short ? " or more" : ""} waiting on you`}
            </p>
          )}
        </div>
      </header>
      {status === "loading" && <p className="muted" role="status">Loading…</p>}
      {status === "error" && (
        <Card role="alert">
          <h2>Could not reach the brain</h2>
          <p className="muted">{errorText(error)}</p>
          <Button variant="primary" onClick={retry}>Try again</Button>
        </Card>
      )}
      {status === "ready" && (
        <div className="home-grid">
          <Block title="Running now" more={href.runs} empty={stale ? "No agent was running at the last answer." : "No agent is running."} note={stale}>
            {liveRuns.map((r) => (
              <Line key={r.id} to={href.project(r.project_slug)} code={r.item ?? "session"} title={r.agent} pill={r.status === "idle" ? "idle" : "running"} tone={r.status === "idle" ? "neutral" : "ok"}
                note={`${projectName(r.project_slug)} · ${formatModel(r.model)} · ${spanWords(now - Date.parse(r.started_at))}`} />
            ))}
          </Block>
          <Block title="Waits on you" more={href.kanban} empty={noItem("Nothing waits on you.", "Nothing waited on you at the last answer.", "Nothing in the tasks shown waits on you.")} note={note} state={boardState} failed={!!board.error}>
            {(waits ?? []).map((w) => (
              <Line key={w.item.id} to={w.asks ? href.item(w.item.project, w.item.id) : href.board(w.item.project)} whole={w.asks} code={w.item.id} title={w.item.title} pill={w.label} tone={w.tone} note={w.why ?? w.item.project} />
            ))}
          </Block>
          {next && (
            <Block title="Up next" more={href.kanban} empty={noItem("The queue is empty.", "The queue was empty at the last answer.", "No task shown is queued.")} note={note}>
              {next.map((t, i) => (
                <Line key={t.id} to={href.board(t.project)} code={t.id} title={t.title} pill={i === 0 ? "next" : undefined} tone="accent" note={t.project} />
              ))}
            </Block>
          )}
          <Card className="home-block home-limits" aria-labelledby="home-limits">
            <h2 id="home-limits">Limits</h2>
            {meterGauges(live.limits, limitsNow).map((m) => (
              <section key={m.id} aria-label={`${m.id} limits`}>
                <h3>{m.id}</h3>
                {m.windows.length === 0 && <Empty>No window reported.</Empty>}
                {m.windows.map((w) => <LimitBar key={w.minutes} minutes={w.minutes} gauge={w} now={now} />)}
              </section>
            ))}
          </Card>
          <Block title="Broke in the last 24 hours" more={href.runs} empty="Nothing broke." failed={broken.state === "error"}
            state={broken.state === "error" ? `Could not read the runs: ${broken.error.message}` : broken.state === "loading" ? "Loading…" : null}>
            {(broke ?? []).map((r) => (
              <Line key={r.id} to={href.project(r.project_slug)} code={r.item ?? "session"} title={r.agent} pill={r.status === "limit_hit" ? "hit the limit" : r.status} tone={r.status === "limit_hit" ? "warn" : "bad"}
                note={`${projectName(r.project_slug)} · ${spanWords(now - brokeAt(r))} ago`} />
            ))}
          </Block>
        </div>
      )}
    </div>
  );
}

/** One question and its answer. `state` replaces the rows while they are unknown, `note` says why they are old or short; a list too long links to the rest. */
function Block({ title, more, empty, note, state, failed, children }: { title: string; more: string; empty: string; note?: string | null; state?: string | null; failed?: boolean; children: ReactNode[] }) {
  const id = `home-${title.toLowerCase().replace(/\W+/g, "-")}`;
  return (
    <Card className="home-block" aria-labelledby={id}>
      <div className="home-block-head">
        <h2 id={id}>{title}</h2>
        {!state && children.length > SHOWN && <a className="home-more" href={more} aria-label={`${title}: see all ${children.length}`}>See all {children.length}</a>}
      </div>
      {state ? <p className={failed ? "empty bad" : "empty"} role={failed ? "alert" : "status"}>{state}</p> : children.length ? <ul>{children.slice(0, SHOWN)}</ul> : <Empty>{empty}</Empty>}
      {!state && note && <p className="home-note" role="status">{note}</p>}
    </Card>
  );
}

/** `whole`: the note is a text to read, so it wraps and is never cut. */
function Line({ to, code, title, note, pill, tone, whole }: { to: string; code: string; title: string; note: string; pill?: string; tone: Tone; whole?: boolean }) {
  return (
    <li>
      <a href={to}>
        <span className="home-line">
          <span className="home-code">{code}</span>
          <span className="home-title">{title}</span>
        </span>
        <span className={whole ? "home-note whole" : "home-note"}>{note}</span>
      </a>
      {pill && <Pill tone={tone} compact>{pill}</Pill>}
    </li>
  );
}
