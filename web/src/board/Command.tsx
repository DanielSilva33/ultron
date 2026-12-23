import { useRef, useState, type RefObject } from "react";
import { Button, CodeBlock } from "../ui";

/** Copies a command, and says what became of it. */
function CopyFoot({ text, code }: { text: string; code: RefObject<HTMLElement | null> }) {
  const [said, setSaid] = useState<{ of: string; words: string } | null>(null);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setSaid({ of: text, words: "Copied, not sent yet: paste it in your terminal and press Enter." });
    } catch {
      // No clipboard on a page that is not local or https: leave it selected instead.
      if (code.current) globalThis.getSelection()?.selectAllChildren(code.current);
      setSaid({ of: text, words: "Not copied by the browser. It is selected: copy it by hand, then paste it in your terminal." });
    }
  };
  return (
    <div className="command-foot">
      <Button size="sm" onClick={() => void copy()}>Copy command</Button>
      <span className="muted small" role="status">{said?.of === text ? said.words : ""}</span>
    </div>
  );
}

/** A command to paste in a terminal. `needs` says what is still missing: until then there is nothing to copy. */
export function Command({ text, needs }: { text: string; needs?: string | null }) {
  const code = useRef<HTMLPreElement>(null);
  if (needs) return <p className="muted small">{needs}</p>;
  return (
    <div className="command">
      <CodeBlock ref={code}>{text}</CodeBlock>
      <CopyFoot text={text} code={code} />
    </div>
  );
}

const OPEN = "ultron board open";

/** A browser that is not the owner's: the one command that makes it his. `to` says what for. */
export function NotYours({ to = "To answer from here" }: { to?: string }) {
  const code = useRef<HTMLElement>(null);
  return (
    <div className="command not-yours">
      <p className="small">{to}, run <code ref={code}>{OPEN}</code> once on this Mac.</p>
      <CopyFoot text={OPEN} code={code} />
    </div>
  );
}
