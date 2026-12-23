// Ported from harnaissance (MIT), web/src/ui/Choice.tsx; changed: only the single pill, the group comes with
// the forms. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import type { ButtonHTMLAttributes } from "react";
import { Button } from "@/components/ui/button";
import { cx } from "./cx";
import "./Choice.css";

/** A pill that is on or off. */
export function ChoicePill({ on, className, ...rest }: ButtonHTMLAttributes<HTMLButtonElement> & { on?: boolean }) {
  return <Button className={cx("choice-item", on && "on", className)} aria-pressed={!!on} {...rest} />;
}
