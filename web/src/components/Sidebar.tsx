// Ported from harnaissance (MIT), web/src/Sidebar.tsx; changed: our routes, no pins, groups or search, limits and
// link state in the footer, a menu on a phone. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useRef, useState } from "react";
import type { StreamState } from "../api/adapter";
import { useLimitsNow, useNow } from "../lib/hooks";
import { FIVE_HOUR, SEVEN_DAY, meterGauge, spanWords } from "../lib/limits";
import { href, type Route } from "../lib/router";
import { OTHER, projectName } from "../lib/slug";
import { useLive } from "../state/live";
import { Button, Pill, cx } from "../ui";
import { LimitBar } from "./LimitBar";
import "./Sidebar.css";

const NAV: { key: Route["name"]; to: string; label: string; icon: string }[] = [
  { key: "overview", to: href.overview, label: "Home", icon: "M2 7.5 8 2.5l6 5V14H9.5v-4h-3v4H2z" },
  { key: "kanban", to: href.kanban, label: "Kanban", icon: "M2 2h3v12H2zM6.5 2h3v8h-3zM11 2h3v5h-3z" },
  { key: "runs", to: href.runs, label: "Runs", icon: "M2 3.5h12M2 8h12M2 12.5h8" },
  { key: "ultron", to: href.ultron, label: "Ultron", icon: "M8 2a6 6 0 1 0 0 12A6 6 0 0 0 8 2zM8 6a2 2 0 1 0 0 4a2 2 0 0 0 0-4z" },
];

const LINK: Record<StreamState, string> = {
  connecting: "Connecting…",
  open: "Live",
  retrying: "Reconnecting…",
  busy: "Too many open tabs, retrying…",
  closed: "Disconnected",
};

/** The page's name, for the phone bar. */
function pageName(r: Route): string {
  if (r.name === "project") return projectName(r.slug);
  return NAV.find((n) => n.key === r.name)?.label ?? "Not found";
}

/** Pages, projects with their live agents, then the system: limits, link, session. On a phone, a bar and a menu. */
export function Sidebar({ route, mock, onSignOut }: { route: Route; mock: boolean; onSignOut?: () => void }) {
  const { status, error, refreshedAt, stream, live, projects, liveBySlug, liveRuns } = useLive();
  // Work outside every project is no project: it comes last, and only while it runs.
  const listed = [...projects.filter((p) => p.slug !== OTHER), ...projects.filter((p) => p.slug === OTHER && liveBySlug.has(OTHER))];
  const now = useNow(15_000);
  const limitsNow = useLimitsNow(live.limits);
  // The stream opens after the first answer, so a failed first load has no stream state to show.
  const old = status === "ready" && error !== null && refreshedAt !== null;
  const link = status === "error" ? { state: "closed", words: "Could not connect" }
    : old && stream === "open" ? { state: "stale", words: `Live, last refresh ${spanWords(now - refreshedAt)} ago` }
    : { state: stream, words: LINK[stream] };
  const at = JSON.stringify(route);
  // Open for one page only, so any navigation closes it.
  const [openAt, setOpenAt] = useState<string | null>(null);
  const open = openAt === at;
  const toggle = useRef<HTMLButtonElement>(null);
  const close = () => setOpenAt(null);

  return (
    <aside
      className="ds side"
      data-open={open || undefined}
      onKeyDown={(e) => {
        if (e.key !== "Escape" || !open) return;
        close();
        toggle.current?.focus();
      }}
      onBlur={(e) => e.relatedTarget && !e.currentTarget.contains(e.relatedTarget) && close()}
    >
      <div className="side-bar">
        <a className="brand" href={href.overview} aria-label="Ultron, home">Ultron</a>
        <span className="side-page">{pageName(route)}</span>
        {mock && <Pill tone="warn" compact>mock data</Pill>}
        <button ref={toggle} type="button" className="side-toggle" aria-expanded={open} aria-controls="side-body" onClick={() => setOpenAt(open ? null : at)}>
          {open ? "Close" : "Menu"}
        </button>
      </div>
      <div id="side-body" className="side-body" onClick={(e) => (e.target as Element).closest("a") && close()}>
        <nav className="side-band" aria-label="Primary">
          {NAV.map((n) => (
            <a key={n.key} href={n.to} className={cx("side-item", route.name === n.key && "on")} aria-current={route.name === n.key ? "page" : undefined}>
              <svg className="side-icon" viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d={n.icon} /></svg>
              <span>{n.label}</span>
              {n.key === "runs" && <Count n={liveRuns.length} />}
            </a>
          ))}
        </nav>
        <nav className="side-band side-projects" aria-labelledby="side-projects">
          <div className="side-section-head" id="side-projects">Projects</div>
          {listed.length === 0 && <p className="side-empty">{status === "loading" ? "Loading…" : status === "error" ? "Not known: the brain did not answer." : old ? "None at the last refresh." : "No projects yet."}</p>}
          {listed.map((p) => {
            const on = route.name === "project" && route.slug === p.slug;
            return (
              <a key={p.slug} href={href.project(p.slug)} className={cx("side-item", on && "on")} aria-current={on ? "page" : undefined}>
                <i className="side-avatar" aria-hidden="true">{projectName(p.slug).slice(0, 1).toUpperCase()}</i>
                <span>{projectName(p.slug)}</span>
                <Count n={liveBySlug.get(p.slug) ?? 0} />
              </a>
            );
          })}
        </nav>
        <div className="side-foot">
          <section className="side-limits" aria-label="Limits">
            {[FIVE_HOUR, SEVEN_DAY].map((m) => <LimitBar key={m} compact minutes={m} gauge={meterGauge(live.limits, m, limitsNow)} now={now} />)}
          </section>
          <div className="side-link">
            <span className="side-state" data-state={link.state} role="status">{link.words}</span>
            {onSignOut && <Button variant="ghost" size="sm" onClick={onSignOut}>Disconnect</Button>}
          </div>
        </div>
      </div>
    </aside>
  );
}

function Count({ n }: { n: number }) {
  return n > 0 ? <span className="side-count" aria-label={`${n} live`}>{n}</span> : null;
}
