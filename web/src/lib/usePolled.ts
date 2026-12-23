import { useEffect, useState } from "react";
import { everyVisible } from "./visible";

export interface Polled<T> {
  /** The last answer; null until there is one. */
  data: T | null;
  /** Set while the last refresh failed: `data` is then the answer of `at`. */
  error: Error | null;
  at: number | null;
}

/** Loads now and then on a timer, one request at a time. Give it a new `key` (React's) for a new subject: the last answer is kept across `deps`. */
export function usePolled<T>(load: ((signal: AbortSignal) => Promise<T>) | null, refreshMs: number, deps: unknown[]): Polled<T> {
  const [got, setGot] = useState<{ data: T; at: number } | null>(null);
  const [error, setError] = useState<Error | null>(null);
  useEffect(() => {
    if (!load) return;
    const ac = new AbortController();
    let pending = false;
    const go = async () => {
      if (pending) return;
      pending = true;
      try {
        const data = await load(ac.signal);
        if (ac.signal.aborted) return;
        setGot({ data, at: Date.now() });
        setError(null);
      } catch (e) {
        if (!ac.signal.aborted) setError(e instanceof Error ? e : new Error(String(e)));
      } finally {
        pending = false;
      }
    };
    void go();
    const stop = everyVisible(() => void go(), refreshMs);
    return () => {
      stop();
      ac.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, refreshMs]);
  return { data: got?.data ?? null, error, at: got?.at ?? null };
}
