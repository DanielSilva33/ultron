// Ported from harnaissance (MIT), web/src/ui/List.tsx; changed: only the link row. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import type { ReactNode } from "react";
import "./List.css";

/** A link to another card: its title, then an arrow. */
export function LinkRow({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a className="link-row" href={href}>
      <span className="link-row-main">{children}</span>
      <span className="arrow" aria-hidden>→</span>
    </a>
  );
}
