// Ported from harnaissance (MIT), web/src/ui/Modal.tsx (Drawer); changed: the browser's own modal dialog, because Radix injects
// a style our CSP refuses. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useLayoutEffect, useRef, type ReactNode } from "react";
import { cx } from "./cx";
import "./Drawer.css";

/**
 * A panel over the page from its right edge, the whole screen on a phone. Focus, Escape and the inert page behind are
 * the browser's. Buttons inside close it with `closeDrawer`.
 */
export function Drawer({ labelledBy, className, onClose, children }: { labelledBy: string; className?: string; onClose: () => void; children: ReactNode }) {
  const dialog = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const d = dialog.current;
    if (!d) return;
    if (!d.open) d.showModal();
    // A dialog removed while open (browser Back) drops the focus; one closed first hands it back.
    return () => d.close();
  }, []);
  return (
    <dialog
      ref={dialog}
      className={cx("ds drawer", className)}
      aria-labelledby={labelledBy}
      // The close event is queued: by then a strict-mode remount has opened it again.
      onClose={(e) => !e.currentTarget.open && onClose()}
      onClick={(e) => e.target === e.currentTarget && e.currentTarget.close()}
    >
      {children}
    </dialog>
  );
}

/** Closes the drawer a button is in. */
export const closeDrawer = (e: { currentTarget: Element }) => e.currentTarget.closest("dialog")?.close();
