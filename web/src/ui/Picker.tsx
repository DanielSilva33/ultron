// Ported from harnaissance (MIT), web/src/ui/Picker.tsx; changed: the menu is our own, placed by CSS under its
// button, because the Radix popover positions itself with a style attribute (our CSP has no inline style);
// no search box yet. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useEffect, useRef, useState, type KeyboardEvent, type MouseEvent, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { cx } from "./cx";
import "./Picker.css";

export type PickerOption<T extends string> = { value: T; label: ReactNode; hint?: string };

/**
 * One value out of a list that may be long (projects, epics, a sort order): a
 * button showing the choice that opens a menu. Escape, a click outside or the
 * focus leaving the options closes it; the arrows move through the options, which are one tab stop.
 */
export function Picker<T extends string>({
  label,
  options,
  value,
  onChange,
  active,
  align,
  className,
}: {
  /** Shown before the value on the button, and as the menu's name. */
  label: string;
  options: PickerOption<T>[];
  value: T;
  onChange: (v: T) => void;
  /** Marks the button as narrowing something (a filter that is set). */
  active?: boolean;
  /** `end` hangs the menu from the button's right edge. */
  align?: "start" | "end";
  className?: string;
}) {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const current = options.find((o) => o.value === value);

  useEffect(() => {
    if (!open) return;
    const items = root.current?.querySelectorAll<HTMLElement>('[role="option"]');
    (root.current?.querySelector<HTMLElement>('[aria-selected="true"]') ?? items?.[0])?.focus();
    const away = (e: PointerEvent) => {
      if (!root.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", away);
    return () => document.removeEventListener("pointerdown", away);
  }, [open]);

  const close = () => {
    setOpen(false);
    root.current?.querySelector<HTMLElement>(".picker")?.focus();
  };

  // A press must not blur the open menu: it would close before the click lands (Safari gives a pressed button no focus).
  const keepFocus = (e: MouseEvent) => open && e.preventDefault();

  const onKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!open) return;
    if (e.key === "Escape") {
      e.stopPropagation();
      e.preventDefault(); // or the dialog around it closes too
      close();
      return;
    }
    const step = e.key === "ArrowDown" ? 1 : e.key === "ArrowUp" ? -1 : 0;
    if (!step && e.key !== "Home" && e.key !== "End") return;
    const items = [...(root.current?.querySelectorAll<HTMLElement>('[role="option"]') ?? [])];
    const at = items.indexOf(document.activeElement as HTMLElement);
    const next = e.key === "Home" ? 0 : e.key === "End" ? items.length - 1 : (at + step + items.length) % items.length;
    e.preventDefault();
    items[next]?.focus();
  };

  return (
    <div className="picker-wrap" ref={root} onKeyDown={onKey}>
      <Button className={cx("picker", active && "on", className)} aria-haspopup="listbox" aria-expanded={open} onMouseDown={keepFocus} onClick={() => (open ? close() : setOpen(true))}>
        <span className="picker-label">{label}</span>
        <span className="picker-value">{current?.label ?? value}</span>
        <span className="picker-caret" aria-hidden>
          ▾
        </span>
      </Button>
      {open && (
        <div className={cx("picker-pop", align === "end" && "end")} onMouseDown={keepFocus} onBlur={(e) => !e.currentTarget.contains(e.relatedTarget) && setOpen(false)}>
          <div role="listbox" aria-label={label} className="picker-menu">
            {options.map((o) => (
              <Button
                key={o.value}
                role="option"
                tabIndex={-1}
                aria-selected={o.value === value}
                className={cx("picker-item", o.value === value && "on")}
                onClick={() => {
                  onChange(o.value);
                  close();
                }}
              >
                <span>{o.label}</span>
                {o.hint && <small>{o.hint}</small>}
              </Button>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}
