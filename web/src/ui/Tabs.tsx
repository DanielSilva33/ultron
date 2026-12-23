// Ported from harnaissance (MIT), web/src/ui/Tabs.tsx; changed: built on our own tab list (components/ui/tabs.tsx),
// no link tabs yet. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useEffect, useRef, type ReactNode } from "react";
import { TabsList, TabsTrigger } from "@/components/ui/tabs";

export type TabItem<T extends string> = { id: T; label: ReactNode };

/**
 * One set of tabs. `pill` for a page's views, `line` for a panel's sections,
 * `chips` for a scrolling row that keeps the selected one in view.
 */
export function Tabs<T extends string>({
  variant,
  items,
  value,
  onChange,
  label,
  className,
}: {
  variant: "pill" | "line" | "chips";
  items: TabItem<T>[];
  value: T;
  onChange?: (id: T) => void;
  label?: string;
  className?: string;
}) {
  const active = useRef<HTMLButtonElement | null>(null);
  // Only when the selection changes: a ref callback would also scroll on every repaint.
  useEffect(() => {
    if (variant === "chips") active.current?.scrollIntoView?.({ inline: "nearest", block: "nearest" });
  }, [variant, value]);
  return (
    <TabsList variant={variant} aria-label={label} className={className}>
      {items.map((x) => (
        <TabsTrigger
          key={x.id}
          variant={variant}
          active={value === x.id}
          onClick={() => onChange?.(x.id)}
          ref={value === x.id ? active : undefined}
        >
          {x.label}
        </TabsTrigger>
      ))}
    </TabsList>
  );
}
