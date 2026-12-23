import type { Limits } from "../api/types";
import { meterWindow } from "./limits";

/** "42% used", or that the brain has no reading. */
export function usedWords(l: Limits | null, minutes: number, now: number): string {
  const w = meterWindow(l, minutes, now);
  return w ? `${Math.round(w.utilization * 100)}% used` : "no reading";
}
