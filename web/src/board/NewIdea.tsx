import { useEffect, useId, useRef, useState } from "react";
import type { ItemDetail } from "../api/board";
import { draftOf, dropDraft, notOwner, refusalWords, sendDraft, setDraft, tooLong, useDraft } from "../state/drafts";
import { useLive } from "../state/live";
import { useOwner } from "../state/owner";
import { Button, CloseButton, Drawer, Field, Picker, Textarea, closeDrawer } from "../ui";
import { NotYours } from "./Command";
import { SendRow, sendKey } from "./SendForm";
import "./TaskPanel.css";

const KEY = "idea";

/** The button and its dialog. `project`: the one of the page it is on, or null. `onSent` gets the idea's item. */
export function NewIdea({ project, projects, onSent }: { project: string | null; projects: string[]; onSent: (t: ItemDetail) => void }) {
  const [open, setOpen] = useState(false);
  const start = () => {
    if (!draftOf(KEY).text) dropDraft(KEY); // a project chosen on another page does not stick
    setOpen(true);
  };
  return (
    <>
      <Button size="sm" variant="primary" onClick={start}>New idea</Button>
      {open && <Dialog project={project} projects={projects} onClose={() => setOpen(false)} onSent={(t) => { setOpen(false); onSent(t); }} />}
    </>
  );
}

function Dialog({ project, projects, onClose, onSent }: { project: string | null; projects: string[]; onClose: () => void; onSent: (t: ItemDetail) => void }) {
  const { adapter } = useLive();
  const { owner, check } = useOwner();
  const draft = useDraft(KEY);
  const title = useId();
  const box = useRef<HTMLTextAreaElement>(null);
  const [asked, setAsked] = useState(false);
  const to = draft.project ?? project;
  const long = tooLong(draft.text);
  const off = !draft.text.trim() || long !== null || owner === null;
  const here = useRef(true);
  useEffect(() => {
    here.current = true;
    box.current?.focus();
    return () => void (here.current = false);
  }, []);

  const send = async () => {
    if (off || !owner) return;
    if (!to) return setAsked(true);
    const got = await sendDraft(KEY, () => adapter.sendIdea(to, draft.text.trim()).catch((e: unknown) => {
      if (e instanceof Error && notOwner(e)) check();
      throw e;
    }));
    if (got && here.current) onSent(got); // closed meanwhile: the board shows it, and he stays where he is
  };
  const error = asked && !to ? "Choose a project first." : long ?? (draft.error && refusalWords(draft.error, "Look for it on the board before you send it again."));
  const options = [...(to ? [] : [{ value: "", label: "Choose one" }]), ...[...new Set([...projects, ...(to ? [to] : [])])].sort().map((p) => ({ value: p, label: p }))];
  return (
    <Drawer labelledBy={title} className="task-panel" onClose={onClose}>
      <header className="panel-head"><h2 id={title}>New idea</h2><span className="panel-gap" /><CloseButton onClick={closeDrawer} /></header>
      <div className="panel-body">
        <Picker label="Project" value={to ?? ""} options={options} onChange={(p) => p && setDraft(KEY, { project: p, error: null })} />
        <Field label="Your idea" hint="Ultron turns it into cards. Sending it is your ok for it and for them, for 7 days.">
          <Textarea ref={box} rows={8} value={draft.text} readOnly={draft.sending} aria-invalid={error ? true : undefined} onKeyDown={(e) => sendKey(e, () => void send())}
            onChange={(e) => setDraft(KEY, { text: e.target.value, error: null })} />
        </Field>
        {owner !== false
          ? <SendRow sending={draft.sending} off={off} error={error} onSend={() => void send()} />
          : <>{error && <p className="bad small" role="alert">{error}</p>}<NotYours to="To send it from here" /></>}
      </div>
    </Drawer>
  );
}
