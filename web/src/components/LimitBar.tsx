import { meterLevel } from "../lib/format";
import { resetWords, sampleWords, windowName, type WindowGauge } from "../lib/limits";
import "./LimitBar.css";

/**
 * One limit window: how much is used, as a bar that fills (as Claude shows it), when it resets and how old the sample is.
 * With no reading it says which: the brain never answered (`gauge` null), the window reset since, or no sample. Never 0%.
 */
export function LimitBar({ minutes, gauge, now, compact }: { minutes: number; gauge: WindowGauge | null; now: number; compact?: boolean }) {
  const name = `${windowName(minutes)} limit`;
  const reading = gauge?.reading ?? null;
  const used = reading ? Math.min(100, Math.round(reading.utilization * 100)) : null;
  const none = !gauge ? "Not known yet" : gauge.stale ? "Reset, no new sample" : "No sample";
  const notes = [reading && resetWords(reading.resets_at, now), (reading || gauge?.stale) && sampleWords(gauge?.sampled_at ?? null, now)].filter(Boolean).join(" · ");
  return (
    <div className={compact ? "limit limit--compact" : "limit"} data-level={reading ? meterLevel(reading.utilization) : undefined}>
      <span className="limit-name">{name}</span>
      <strong className="limit-used">{used === null ? none : `${used}% used`}</strong>
      {used !== null && <progress value={used} max={100} aria-label={`${name}, used`} />}
      {notes && <small className="limit-reset">{notes}</small>}
    </div>
  );
}
