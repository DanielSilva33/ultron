// Ported from harnaissance (MIT), web/src/ui/Indicator.tsx; changed: our column type. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import type { Column } from "../api/board";
import { cx } from "./cx";
import "./Indicator.css";

/** A column's color, before its name. */
export function Dot({ col }: { col: Column }) {
  return <i className={`dot ${col}`} />;
}

/** A blinking dot for something live. `current` takes the text color around it. */
export function Pulse({ current, className }: { current?: boolean; className?: string }) {
  return <i className={cx("pulse", current && "pulse--current", className)} />;
}
