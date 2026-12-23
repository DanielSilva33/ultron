// Ported from harnaissance (MIT), web/src/ui/Progress.tsx; changed: a native <progress>, so the bar's width is an
// attribute and not an inline style. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import "./Progress.css";

/** Done out of total, as a thin bar and "3 of 7 done". */
export function Progress({ done, total, className }: { done: number; total: number; className?: string }) {
  return (
    <div className={`progress ${className ?? ""}`}>
      <progress className="progress-bar" value={done} max={total || 1} aria-label="Progress" />
      <span>{total ? `${done} of ${total} done` : "no cards yet"}</span>
    </div>
  );
}
