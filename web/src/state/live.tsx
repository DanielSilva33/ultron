import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import type { StreamState, UltronAdapter } from "../api/adapter";
import type { AgentRun, Project } from "../api/types";
import { applyEvent, applySnapshot, isLive, type LiveState } from "../lib/live";
import { markRetrying, retryingSinceOf, type RetryMark } from "../lib/persona";
import { startSync } from "../lib/sync";
import { OwnerProvider } from "./owner";

interface LiveCtx {
  adapter: UltronAdapter;
  live: LiveState;
  projects: Project[];
  stream: StreamState;
  /** Start of the current unbroken `retrying` run, or null. */
  retryingSince: number | null;
  status: "loading" | "ready" | "error";
  /** Why the last load failed. With `status` "ready" the data is old: it is the answer of `refreshedAt`. */
  error: Error | null;
  refreshedAt: number | null;
  retry: () => void;
  /** Runs that are running or idle and seen inside the live window. */
  liveRuns: AgentRun[];
  liveBySlug: Map<string, number>;
}

const Ctx = createContext<LiveCtx | null>(null);
const REFRESH_MS = 30_000;

export function LiveProvider({ adapter, children }: { adapter: UltronAdapter; children: ReactNode }) {
  const [live, setLive] = useState<LiveState>({ runs: [], limits: null });
  const [projects, setProjects] = useState<Project[]>([]);
  const [stream, setStream] = useState<StreamState>("connecting");
  const [retryMark, setRetryMark] = useState<RetryMark>({ epoch: null, since: null });
  const [status, setStatus] = useState<LiveCtx["status"]>("loading");
  const [error, setError] = useState<Error | null>(null);
  const [refreshedAt, setRefreshedAt] = useState<number | null>(null);
  const [attempt, setAttempt] = useState(0);
  const [tick, setTick] = useState(() => Date.now());
  // One sync run: a retry or an adapter swap starts a new one, and its retrying clock starts over.
  const epoch = useMemo(() => ({ adapter, attempt }), [adapter, attempt]);
  const retryingSince = retryingSinceOf(retryMark, epoch);

  useEffect(
    () =>
      startSync(epoch.adapter, {
        snapshot: (s) => {
          const at = Date.now();
          setProjects(s.projects);
          setLive((st) => applySnapshot(st, s.runs, s.limits, at));
          setTick(at);
          setRefreshedAt(at);
          setError(null);
          setStatus("ready");
        },
        event: (e) => {
          setLive((st) => applyEvent(st, e));
        },
        stream: (s) => {
          const at = Date.now();
          setStream(s);
          setRetryMark((p) => markRetrying(p, epoch, s, at));
        },
        error: (e) => {
          setError(e);
          setStatus((s) => (s === "ready" ? s : "error"));
        },
      }, REFRESH_MS),
    [epoch],
  );

  const retry = useCallback(() => {
    setStatus("loading");
    setError(null);
    setAttempt((a) => a + 1);
  }, []);

  const liveRuns = useMemo(() => live.runs.filter((r) => isLive(r, tick)), [live.runs, tick]);
  const liveBySlug = useMemo(() => {
    const m = new Map<string, number>();
    for (const r of liveRuns) m.set(r.project_slug, (m.get(r.project_slug) ?? 0) + 1);
    return m;
  }, [liveRuns]);

  const value = useMemo<LiveCtx>(
    () => ({ adapter, live, projects, stream, retryingSince, status, error, refreshedAt, retry, liveRuns, liveBySlug }),
    [adapter, live, projects, stream, retryingSince, status, error, refreshedAt, retry, liveRuns, liveBySlug],
  );
  return <Ctx.Provider value={value}><OwnerProvider adapter={adapter}>{children}</OwnerProvider></Ctx.Provider>;
}

export function useLive(): LiveCtx {
  const v = useContext(Ctx);
  if (!v) throw new Error("useLive outside LiveProvider");
  return v;
}
