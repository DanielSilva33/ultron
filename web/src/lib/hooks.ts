import { useEffect, useState, useSyncExternalStore } from "react";
import type { Limits } from "../api/types";
import { scheduleReset } from "./limits";
import { everyVisible } from "./visible";

/** Wall clock, ticking every `ms` while the tab is visible. */
export function useNow(ms = 1000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    return everyVisible(() => setNow(Date.now()), ms);
  }, [ms]);
  return now;
}

/** Wall clock that moves only when a limits window passes its reset: one timer, no polling. */
export function useLimitsNow(limits: Limits | null): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => scheduleReset(limits, Date.now(), () => setNow(Date.now())), [limits, now]);
  return now;
}

const RM = "(prefers-reduced-motion: reduce)";

export function useReducedMotion(): boolean {
  return useSyncExternalStore(
    (cb) => {
      const mq = window.matchMedia(RM);
      mq.addEventListener("change", cb);
      return () => mq.removeEventListener("change", cb);
    },
    () => window.matchMedia(RM).matches,
  );
}

export type Async<T> = { state: "loading" } | { state: "error"; error: Error } | { state: "ready"; data: T };

/** Runs `load` on mount and whenever `deps` change; aborts the stale call. */
export function useAsync<T>(load: (signal: AbortSignal) => Promise<T>, deps: unknown[]): Async<T> {
  const [res, setRes] = useState<Async<T>>({ state: "loading" });
  useEffect(() => {
    const ctrl = new AbortController();
    load(ctrl.signal).then(
      (data) => !ctrl.signal.aborted && setRes({ state: "ready", data }),
      (e: unknown) => !ctrl.signal.aborted && setRes({ state: "error", error: e instanceof Error ? e : new Error(String(e)) }),
    );
    return () => ctrl.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);
  return res;
}
