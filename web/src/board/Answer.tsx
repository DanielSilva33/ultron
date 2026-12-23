import { useEffect, useRef } from "react";
import type { ItemDetail } from "../api/board";
import { itemCommand } from "../lib/shell";
import { dropDraft, notOwner, refusalWords, sendDraft, setDraft, tooLong, unsure, useDraft } from "../state/drafts";
import { useLive } from "../state/live";
import { useOwner } from "../state/owner";
import { Button, Field, Textarea } from "../ui";
import { Command, NotYours } from "./Command";
import { SendRow, sendKey } from "./SendForm";
import { questionsOf, type Question } from "./story";

const answeredWith = (t: ItemDetail, seq: number | undefined, text: string) =>
  questionsOf(t).some((q) => q.seq === seq && q.answer?.by === "operator" && q.answer.text.trim() === text.trim());

/** What his answer does where a "no" would be read as a stop. */
function doesWords(t: ItemDetail, q: Question): string | null {
  if (q.text.startsWith("hold @")) return "A yes lands it. Any other answer lets it go on with your words. To stop it, use Drop.";
  return t.block?.kind === "approval" ? "Any answer lets it go on, a no too. To stop it, use Drop." : null;
}

/** The box of the open question. `onItem` takes what the brain gave back. */
export function AnswerForm({ t, q, onItem }: { t: ItemDetail; q: Question; onItem: (t: ItemDetail) => void }) {
  const { adapter } = useLive();
  const { owner, check } = useOwner();
  const draft = useDraft(t.id);
  // The brain has it: what is left is the next question's empty box.
  const taken = draft.to !== q.seq && answeredWith(t, draft.to, draft.text);
  const text = taken ? "" : draft.text;
  const moved = text !== "" && draft.to !== q.seq;
  const long = tooLong(text);
  const off = !text.trim() || long !== null || owner === null;

  const send = async () => {
    if (off || !owner) return;
    if (moved) return setDraft(t.id, { to: q.seq, error: null });
    const got = await sendDraft(t.id, async () => {
      try {
        return await adapter.answerItem(t.id, text.trim(), q.seq);
      } catch (e) {
        const again = e instanceof Error && (unsure(e) || ("status" in e && e.status === 409)) ? await adapter.getItem(t.id).catch(() => null) : null;
        // An earlier press arrived, and only its confirmation was lost.
        if (again && answeredWith(again, q.seq, text)) return again;
        if (again) onItem(again);
        if (e instanceof Error && notOwner(e)) check();
        throw e;
      }
    });
    if (got) onItem(got);
  };

  const error = moved ? "The question changed while you wrote. Read it again: your text is still here." : long ?? (draft.error && refusalWords(draft.error, "Your text is still here: send it again."));
  const does = doesWords(t, q);
  return (
    <div className="send-form">
      {does && <p className="answer-does small">{does}</p>}
      <Field label="Your answer">
        <Textarea rows={3} value={text} readOnly={draft.sending} aria-invalid={error ? true : undefined} onKeyDown={(e) => sendKey(e, () => void send())}
          onChange={(e) => setDraft(t.id, { to: moved ? draft.to : q.seq, text: e.target.value, error: null })} />
      </Field>
      {owner !== false ? (
        <SendRow label={moved ? "Use it for this question" : undefined} sending={draft.sending} off={off} error={error} onSend={() => void send()} />
      ) : (
        <>
          {error && <p className="bad small" role="alert">{error}</p>}
          <NotYours />
          {moved
            ? <div className="command-foot"><Button size="sm" onClick={() => setDraft(t.id, { to: q.seq, error: null })}>Use it for this question</Button></div>
            : <Command text={itemCommand.unblock(t.id, text) ?? ""} needs={text.trim() ? null : "Or write it here and run the command that shows up. Your answer goes only when you run it."} />}
        </>
      )}
    </div>
  );
}

/** A question the board does not have: an answer here would be to a text he cannot see. */
export function UnsaidQuestion({ t }: { t: ItemDetail }) {
  return (
    <div className="send-form">
      <p className="small">The question is only on the Mac that runs the lane. Read it there:</p>
      <Command text="ultron lane status" />
      <p className="small">Then answer it there:</p>
      <Command text={itemCommand.unblock(t.id, "your answer") ?? ""} />
    </div>
  );
}

/** Who takes the answer, or the idea, from here: the brain's own words. */
export function NextLine({ t, focus }: { t: ItemDetail; focus?: boolean }) {
  const line = useRef<HTMLParagraphElement>(null);
  useEffect(() => {
    if (focus) line.current?.focus(); // the box that had it is gone
  }, [focus]);
  if (!t.next) return null;
  return <p ref={line} tabIndex={-1} role="status" data-next={t.next.who} className={`status-line next-line ${t.next.who === "nobody" ? "changes" : "approved"}`}>{t.next.text}</p>;
}

/** A text that lost its question: it was answered from somewhere else first. */
export function Unsent({ t }: { t: ItemDetail }) {
  const draft = useDraft(t.id);
  if (!draft.text.trim() || draft.sending || answeredWith(t, draft.to, draft.text)) return null;
  return (
    <div className="panel-block" role="alert">
      <b>Not sent: this question no longer waits.</b>
      <p className="panel-text">{draft.text}</p>
      <div className="command-foot"><Button size="sm" onClick={() => dropDraft(t.id)}>Discard my text</Button></div>
    </div>
  );
}
