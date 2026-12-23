// Ported from harnaissance (MIT), web/src/ui/Pill.tsx; changed: Tag takes a title, Chip and the sidebar count Badge are left out. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { forwardRef, type HTMLAttributes, type ReactNode } from "react";
import { Badge as BadgeBase } from "@/components/ui/badge";
import { cn } from "@/lib/utils";
import { Pulse } from "./Indicator";

export type Tone = "ok" | "bad" | "info" | "warn" | "accent" | "neutral" | "ghost";

/**
 * A rounded label in a tone: a run's status, a card's column, a mode.
 * `outline` draws the tone's border; `compact` sets the line height to the
 * font's own, for pills that sit in a row of text.
 */
export const Pill = forwardRef<
  HTMLSpanElement,
  HTMLAttributes<HTMLSpanElement> & { tone?: Tone; outline?: boolean; compact?: boolean; pulse?: boolean }
>(function Pill({ tone, outline, compact, pulse, className, children, ...rest }, ref) {
  return (
    <BadgeBase
      ref={ref}
      variant="pill"
      tone={tone ?? "none"}
      className={cn(outline && "border", outline && !tone && "border-transparent", compact && "font-sans leading-[normal]", className)}
      {...rest}
    >
      {pulse && <Pulse current />}
      {children}
    </BadgeBase>
  );
});

/** A small square label: a card's project, an agent role. */
export function Tag({
  tone = "accent",
  size,
  sans,
  className,
  title,
  children,
}: {
  tone?: "accent" | "neutral";
  size?: "sm";
  sans?: boolean;
  className?: string;
  title?: string;
  children: ReactNode;
}) {
  return (
    <BadgeBase variant="tag" tone={tone} title={title} className={cn(size === "sm" && "px-[7px] py-px", sans && "font-sans", className)}>
      {children}
    </BadgeBase>
  );
}
