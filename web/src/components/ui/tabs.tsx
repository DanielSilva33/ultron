// Ported from harnaissance (MIT), web/src/components/ui/tabs.tsx; changed: a plain tab list instead of Radix Tabs,
// whose roving focus writes a style attribute (our CSP has no inline style). Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import * as React from "react";
import { cva, type VariantProps } from "class-variance-authority";
import { cn } from "@/lib/utils";

/*
 * Tabs in three looks. `pill`: a page's views. `line`: a panel's sections.
 * `chips`: a scrolling row (the phone board's columns). One tab stop: the
 * arrows move between tabs, Enter or Space picks the focused one.
 */
const listVariants = cva("flex", {
  variants: {
    variant: {
      pill: "gap-0.5 rounded-chip border border-border bg-card p-[3px]",
      line: "gap-0.5",
      chips: "gap-1.5 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden",
    },
  },
});

const triggerVariants = cva("", {
  variants: {
    variant: {
      pill: "rounded-chip px-3.5 py-[5px] text-md font-medium text-muted-foreground data-[state=inactive]:hover:text-foreground data-[state=active]:bg-foreground data-[state=active]:text-background",
      line: "min-h-10 cursor-pointer rounded-none border-0 border-b-2 border-transparent bg-transparent px-2.5 pt-2 pb-2.5 font-sans text-md leading-[normal] font-medium text-muted-foreground data-[state=inactive]:hover:border-b-border-strong data-[state=inactive]:hover:text-foreground data-[state=active]:border-b-brand data-[state=active]:text-foreground",
      chips: "inline-flex min-h-9 flex-none cursor-pointer items-center gap-[7px] rounded-chip border border-border bg-card px-3 py-1.5 font-sans text-md leading-[normal] font-medium text-muted-foreground data-[state=inactive]:hover:border-border-strong data-[state=active]:border-foreground data-[state=active]:bg-foreground data-[state=active]:text-background",
    },
  },
});

type Variant = VariantProps<typeof listVariants>["variant"];

const STEP: Record<string, 1 | -1 | "first" | "last"> = { ArrowRight: 1, ArrowLeft: -1, Home: "first", End: "last" };

function TabsList({ className, variant, onKeyDown, ...props }: React.ComponentProps<"div"> & { variant: Variant }) {
  return (
    <div
      role="tablist"
      data-slot="tabs-list"
      className={cn(listVariants({ variant }), className)}
      onKeyDown={(e) => {
        onKeyDown?.(e);
        const step = STEP[e.key];
        if (!step) return;
        const tabs = [...e.currentTarget.querySelectorAll<HTMLElement>('[role="tab"]')];
        const at = tabs.indexOf(document.activeElement as HTMLElement);
        const next = step === "first" ? 0 : step === "last" ? tabs.length - 1 : (at + step + tabs.length) % tabs.length;
        e.preventDefault();
        tabs[next]?.focus();
      }}
      {...props}
    />
  );
}

const TabsTrigger = React.forwardRef<HTMLButtonElement, React.ComponentProps<"button"> & { variant: Variant; active: boolean }>(
  function TabsTrigger({ className, variant, active, ...props }, ref) {
    return (
      <button
        ref={ref}
        type="button"
        role="tab"
        aria-selected={active}
        tabIndex={active ? 0 : -1}
        data-state={active ? "active" : "inactive"}
        data-slot="tabs-trigger"
        className={cn(triggerVariants({ variant }), className)}
        {...props}
      />
    );
  },
);

export { TabsList, TabsTrigger };
