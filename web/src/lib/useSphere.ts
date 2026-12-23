import { useMemo } from "react";
import { useLive } from "../state/live";
import { useLimitsNow, useNow } from "./hooks";
import { running as atWork } from "./live";
import { FIVE_HOUR, SEVEN_DAY, meterWindow, staleWords } from "./limits";
import { brainReachable } from "./persona";
import { sphereState, type SphereInput, type SphereState } from "./sphere";

/** Why the runs and limits on screen are old, or null while they are current. */
export function useStale(): string | null {
  const { status, stream, retryingSince, error, refreshedAt } = useLive();
  const now = useNow(5_000);
  if (status !== "ready") return null;
  if (error) return staleWords(error.message, refreshedAt, now);
  return brainReachable(status, stream, retryingSince, now) ? null : staleWords("the brain does not answer", refreshedAt, now);
}

/** What the brain reports now, as the sphere reads it. `waiting` comes from the board, which the caller holds. */
export function useSphereInput(waiting: number | null): SphereInput {
  const { live, liveRuns, stream, retryingSince, status, refreshedAt } = useLive();
  const answered = refreshedAt !== null;
  const now = useNow(5_000);
  const limitsNow = useLimitsNow(live.limits);
  const reachable = status === "loading" ? null : brainReachable(status, stream, retryingSince, now);
  const running = atWork(liveRuns).length;
  const fiveHour = meterWindow(live.limits, FIVE_HOUR, limitsNow)?.utilization ?? null;
  const sevenDay = meterWindow(live.limits, SEVEN_DAY, limitsNow)?.utilization ?? null;
  // No route reports a pause or the halt switch yet.
  return useMemo(() => ({ reachable, answered, hold: null, running, waiting, fiveHour, sevenDay }), [reachable, answered, running, waiting, fiveHour, sevenDay]);
}

export function useSphere(waiting: number | null): SphereState {
  const input = useSphereInput(waiting);
  return useMemo(() => sphereState(input), [input]);
}
