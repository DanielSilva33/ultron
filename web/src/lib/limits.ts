import type { LimitWindow, Limits } from "../api/types";

/** The meter the sidebar and the face read. */
export const PLAN_METER = "anthropic-plan";
export const FIVE_HOUR = 300;
export const SEVEN_DAY = 10080;

/** A window as the gauges draw it: utilization as a 0..1 ratio. */
export interface WindowReading {
  utilization: number;
  resets_at: string | null;
}

/**
 * One window of one meter, or null when absent or stale: the brain nulls a
 * window past its reset at read time, so a page left open must do it too.
 */
export function meterWindow(l: Limits | null, minutes: number, now: number, meter = PLAN_METER): WindowReading | null {
  const w = l?.meters.find((m) => m.id === meter)?.windows.find((x) => x.minutes === minutes);
  return w ? readWindow(w, now) : null;
}

const isPast = (w: LimitWindow, now: number) => w.resets_at !== null && Date.parse(w.resets_at) < now;

function readWindow(w: LimitWindow, now: number): WindowReading | null {
  if (w.utilization === null) return null;
  if (isPast(w, now)) return null;
  return { utilization: w.utilization / 100, resets_at: w.resets_at };
}

/** "5h", "7d"; otherwise the largest whole unit: "90m", "12h", "2d". */
export function windowLabel(minutes: number): string {
  if (minutes > 0 && minutes % 1440 === 0) return `${minutes / 1440}d`;
  if (minutes > 0 && minutes % 60 === 0) return `${minutes / 60}h`;
  return `${minutes}m`;
}

/** One gauge. Reading is null when unsampled; stale means the last sample is from before the window's reset. */
export interface WindowGauge {
  minutes: number;
  label: string;
  sampled_at: string | null;
  reading: WindowReading | null;
  stale: boolean;
}

const unsampled = (minutes: number): WindowGauge => ({ minutes, label: windowLabel(minutes), sampled_at: null, reading: null, stale: false });

function gaugeOf(w: LimitWindow, now: number): WindowGauge {
  return { minutes: w.minutes, label: windowLabel(w.minutes), sampled_at: w.sampled_at, reading: readWindow(w, now), stale: isPast(w, now) };
}

/** One window's gauge; null while the brain has never answered. */
export function meterGauge(l: Limits | null, minutes: number, now: number, meter = PLAN_METER): WindowGauge | null {
  if (!l) return null;
  const w = l.meters.find((m) => m.id === meter)?.windows.find((x) => x.minutes === minutes);
  return w ? gaugeOf(w, now) : unsampled(minutes);
}

export interface MeterGauges {
  id: string;
  sampled_at: string | null;
  windows: WindowGauge[];
}

/**
 * Every meter, one gauge per window it reports; an absent window gets no gauge.
 * With no meters at all, the plan meter's two windows show unsampled.
 */
export function meterGauges(l: Limits | null, now: number): MeterGauges[] {
  if (!l?.meters.length) {
    return [{ id: PLAN_METER, sampled_at: null, windows: [FIVE_HOUR, SEVEN_DAY].map(unsampled) }];
  }
  return l.meters.map((m) => ({
    id: m.id,
    sampled_at: m.sampled_at,
    windows: [...m.windows].sort((a, b) => a.minutes - b.minutes).map((w) => gaugeOf(w, now)),
  }));
}

/** The earliest reset after `now` across every window, as epoch ms, or null. */
export function nextReset(l: Limits | null, now: number): number | null {
  let next: number | null = null;
  for (const m of l?.meters ?? []) {
    for (const w of m.windows) {
      const at = w.resets_at === null ? NaN : Date.parse(w.resets_at);
      if (at >= now && (next === null || at < next)) next = at;
    }
  }
  return next;
}

// setTimeout stores its delay in 31 bits; a longer one fires at once.
const MAX_DELAY = 2 ** 31 - 1;

/** Calls `fire` once, just after the next reset. Returns the canceller. */
export function scheduleReset(l: Limits | null, now: number, fire: () => void): () => void {
  const at = nextReset(l, now);
  if (at === null) return () => {};
  const id = setTimeout(fire, Math.min(at - now + 1, MAX_DELAY));
  return () => clearTimeout(id);
}

const MIN = 60_000;

/** "2 d 3 h", "2 h 14 min", "14 min", "under a minute". */
export function spanWords(ms: number): string {
  const m = Math.floor(ms / MIN);
  if (!(m >= 1)) return "under a minute";
  const parts = m >= 1440 ? [`${Math.floor(m / 1440)} d`, `${Math.floor((m % 1440) / 60)} h`] : [`${Math.floor(m / 60)} h`, `${m % 60} min`];
  return parts.filter((x) => !x.startsWith("0 ")).join(" ");
}

/** A running agent brings a new sample with each status line: from this age on, the bar says how old it is. */
const OLD_SAMPLE_MS = 10 * MIN;

/** "sampled 14 min ago", or null with no sample or a fresh one. */
export function sampleWords(iso: string | null, now: number): string | null {
  const age = iso ? now - Date.parse(iso) : NaN;
  return age >= OLD_SAMPLE_MS ? `sampled ${spanWords(age)} ago` : null;
}

/** Why what is on screen is old: "Not refreshed: db down. Last answer 2 min ago." */
export function staleWords(error: string, at: number | null, now: number, what = "Not refreshed"): string {
  return `${what}: ${error}.${at === null ? "" : ` Last answer ${spanWords(now - at)} ago.`}`;
}

/** "Resets in 2 h 14 min, at 18:20"; past a day the weekday joins the clock. */
export function resetWords(iso: string | null, now: number): string {
  const at = iso ? Date.parse(iso) : NaN;
  if (Number.isNaN(at)) return "Reset time unknown";
  const clock = new Date(at).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });
  const far = at - now >= 1440 * MIN;
  const day = new Date(at).toLocaleDateString("en-GB", { weekday: "short" });
  return `Resets in ${spanWords(at - now)}, ${far ? day : "at"} ${clock}`;
}

/** "5-hour", "7-day", "90-minute". */
export function windowName(minutes: number): string {
  if (minutes > 0 && minutes % 1440 === 0) return `${minutes / 1440}-day`;
  if (minutes > 0 && minutes % 60 === 0) return `${minutes / 60}-hour`;
  return `${minutes}-minute`;
}
