import type { KeyboardEvent, ReactNode } from "react";
import { Button } from "../ui";

/** Cmd+Enter (Ctrl+Enter elsewhere) sends; an Enter that ends a composed character does not. */
export function sendKey(e: KeyboardEvent, send: () => void): void {
  if (e.key !== "Enter" || !(e.metaKey || e.ctrlKey) || e.nativeEvent.isComposing) return;
  e.preventDefault();
  send();
}

/** The foot of a text he sends: the button, and what became of the last press. While it sends, the button keeps the focus. */
export function SendRow({ label = "Send", sending, off, error, onSend, children }: { label?: string; sending: boolean; off: boolean; error: string | null; onSend: () => void; children?: ReactNode }) {
  return (
    <>
      {error && <p className="bad small" role="alert">{error}</p>}
      <div className="command-foot">
        <Button size="sm" variant="primary" disabled={off} aria-disabled={sending || undefined} onClick={onSend}>{sending ? "Sending…" : label}</Button>
        {children ?? <span className="muted small send-key">Cmd+Enter</span>}
      </div>
    </>
  );
}
