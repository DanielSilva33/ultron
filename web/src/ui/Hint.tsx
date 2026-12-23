// Ported from harnaissance (MIT), web/src/ui/Hint.tsx; changed: the browser's own `title`, because the Radix
// tooltip positions itself with a style attribute (our CSP has no inline style). Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { cloneElement, type ReactElement } from "react";

/** More about its one child on hover. The child must pass `title` on to its element. */
export function Hint({ text, children }: { text?: string; children: ReactElement<{ title?: string }> }) {
  return text ? cloneElement(children, { title: text }) : children;
}
