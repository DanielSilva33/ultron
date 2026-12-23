import type { StreamState, UltronAdapter } from "../api/adapter";
import type { AgentRun, Limits, Project, StreamEvent } from "../api/types";
import { mergeRuns } from "./live";
import { everyVisible } from "./visible";

// Snapshot + stream lifecycle, framework-free so tests (and the e2e) can drive it.

export interface Snapshot {
  runs: AgentRun[];
  limits: Limits;
  projects: Project[];
}

/** The brain's /v1/runs page cap. */
export const SNAPSHOT_RUNS = 200;

export async function loadSnapshot(a: UltronAdapter, signal?: AbortSignal): Promise<Snapshot> {
  const [live, recent, limits, projects] = await Promise.all([
    a.listRuns({ live: true, limit: SNAPSHOT_RUNS }, signal),
    a.listRuns({ limit: SNAPSHOT_RUNS }, signal),
    a.getLimits(signal),
    a.listProjects(signal),
  ]);
  return { runs: mergeRuns(live.runs, recent.runs), limits, projects };
}

export interface SyncHandlers {
  snapshot(s: Snapshot): void;
  event(e: StreamEvent): void;
  stream(s: StreamState): void;
  /** Every failed load, the first or a refresh: the stream can stay open while the reads fail. */
  error(e: Error): void;
}

/**
 * First snapshot, whenever it comes, then the stream. One load runs at a time. Every reopen after the first refetches the
 * snapshot (the brain does not replay missed frames), and so does a slow timer
 * that also ages out runs whose last_seen left the live window.
 */
export function startSync(a: UltronAdapter, h: SyncHandlers, refreshMs = 30_000): () => void {
  const ctrl = new AbortController();
  let close: (() => void) | undefined;
  let pending = false;
  let again = false;
  const load = async (): Promise<void> => {
    if (pending) return;
    pending = true;
    try {
      const s = await loadSnapshot(a, ctrl.signal);
      if (ctrl.signal.aborted) return;
      h.snapshot(s);
      close ??= a.subscribe(h.event, (st) => {
        h.stream(st);
        if (st !== "open") return;
        again = pending; // frames between the snapshot and the open are lost: one more, after the one in flight
        void load();
      });
    } catch (e) {
      if (!ctrl.signal.aborted) h.error(e instanceof Error ? e : new Error(String(e)));
    } finally {
      pending = false;
    }
    if (again && !ctrl.signal.aborted) {
      again = false;
      void load();
    }
  };

  void load();
  const stopTimer = everyVisible(() => void load(), refreshMs);
  return () => {
    ctrl.abort();
    stopTimer();
    close?.();
  };
}
