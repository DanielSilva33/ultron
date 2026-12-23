import type { StreamState } from "../api/adapter";

// Whether the brain can be reached, from the stream and the first load.

/** `retrying` must last this long, unbroken, before the sphere calls the brain unreachable. */
export const OFFLINE_AFTER_MS = 10_000;

/** When the current unbroken `retrying` run began; `open` and `busy` (brain up, stream cap) end it. */
export function nextRetryingSince(prev: number | null, stream: StreamState, now: number): number | null {
  if (stream === "retrying") return prev ?? now;
  return stream === "open" || stream === "busy" ? null : prev;
}

/** `retryingSince` bound to the sync run it was measured in: a retry or an adapter swap starts a new epoch. */
export interface RetryMark {
  epoch: unknown;
  since: number | null;
}

export function markRetrying(prev: RetryMark, epoch: unknown, stream: StreamState, now: number): RetryMark {
  return { epoch, since: nextRetryingSince(retryingSinceOf(prev, epoch), stream, now) };
}

/** Null for a mark left by an earlier epoch: its clock must not make a fresh connection read offline. */
export function retryingSinceOf(mark: RetryMark, epoch: unknown): number | null {
  return mark.epoch === epoch ? mark.since : null;
}

export function brainReachable(status: "loading" | "ready" | "error", stream: StreamState, retryingSince: number | null, now: number): boolean {
  if (status === "error" || stream === "closed") return false;
  return !(stream === "retrying" && retryingSince !== null && now - retryingSince >= OFFLINE_AFTER_MS);
}
