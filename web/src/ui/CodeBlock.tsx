// Ported from harnaissance (MIT), web/src/ui/CodeBlock.tsx; changed: takes a ref, no ErrorBlock. Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import type { ReactNode, Ref } from "react";
import { cx } from "./cx";
import "./CodeBlock.css";

/** A block of source to read or copy: a command. */
export function CodeBlock({ className, children, ref }: { className?: string; children: ReactNode; ref?: Ref<HTMLPreElement> }) {
  return <pre ref={ref} className={cx("code-block", className)}>{children}</pre>;
}
