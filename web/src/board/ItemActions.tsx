// Ported from harnaissance (MIT), web/src/TaskPanel.tsx (Body's actions, AnswerForm) and Dialogs.tsx (PriorityChoice);
// changed: every action is a command to run on the Mac: from the page the owner may answer (Answer.tsx) and send an idea only.
// Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useId, useState, type ReactNode } from "react";
import type { ItemDetail, Priority } from "../api/board";
import { OK_HOURS, itemCommand, laneCommand } from "../lib/shell";
import { Button, ChoicePill, Field, Input } from "../ui";
import { Command } from "./Command";
import { PRIORITIES, okLive, takesOk } from "./cards";
import { asksHim, openedByUltron } from "./story";

type Action = "approve" | "unblock" | "allow" | "revoke" | "stop" | "priority" | "drop";
const LABEL: Record<Action, string> = { approve: "Approve", unblock: "Unblock", allow: "Give your ok", revoke: "Take back your ok", stop: "Stop Ultron", priority: "Change priority", drop: "Drop" };

/** What a person may do from this state beside an answer, which has its own box (the operator's rows of internal/domain/item.go), the one it waits on first. */
export function actionsFor(t: ItemDetail, now: number): Action[] {
  if (t.state === "done" || t.state === "dropped") return [];
  const first: Action[] = t.state === "proposed" ? ["approve"] : t.state === "blocked" && !asksHim(t) ? ["unblock"] : [];
  const live = okLive(t, now);
  const lane: Action[] = takesOk(t) ? [live ? "revoke" : "allow"] : [];
  if (laneCommand.stop(t.project) && ((live && takesOk(t)) || openedByUltron(t))) lane.push("stop");
  return [...first, ...lane, "priority", "drop"];
}

/** The ones a task waits on: the first of them is open by itself. */
const WAITS: Action[] = ["approve", "unblock"];

export function ItemActions({ t, now }: { t: ItemDetail; now: number }) {
  const actions = actionsFor(t, now);
  // Undefined until a person picks: the one the task waits on is open by itself, and follows the task.
  const [picked, setPicked] = useState<Action | null>();
  const [reason, setReason] = useState("");
  const [priority, setPriority] = useState<Priority | null>(null);
  const body = useId();
  if (!actions.length || !itemCommand.approve(t.id)) return null;
  const waits = actions.find((a) => WAITS.includes(a)) ?? null;
  const open = picked && !actions.includes(picked) ? null : picked === undefined ? waits : picked;

  const form: Record<Action, () => ReactNode> = {
    approve: () => <Command text={itemCommand.approve(t.id) ?? ""} />,
    unblock: () => <Command text={itemCommand.unblock(t.id, "") ?? ""} />,
    allow: () => (
      <>
        <p className="small">For {OK_HOURS} hours a session Ultron opens may work on it, and it lands without you once a reviewer approves it. A change to a protected file still asks you first. Its project must be on the lane's list.</p>
        <Command text={laneCommand.approve(t.id) ?? ""} />
      </>
    ),
    revoke: () => (
      <>
        <p className="small">Ultron starts nothing new on it, and it does not land without you. A session already at work goes on: Stop Ultron ends it.</p>
        <Command text={laneCommand.revoke(t.id) ?? ""} />
      </>
    ),
    stop: () => (
      <>
        <p className="small">Ends what Ultron runs in {t.project}, on every task, and starts nothing there until you resume it. Its project must be on the lane's list.</p>
        <Command text={laneCommand.stop(t.project) ?? ""} />
      </>
    ),
    priority: () => (
      <>
        <div className="choice" role="group" aria-label="New priority">
          {PRIORITIES.map((p) => (
            <ChoicePill key={p.value} on={(priority ?? t.priority) === p.value} onClick={() => setPriority(p.value)}>{p.label} {p.name}</ChoicePill>
          ))}
        </div>
        <Command text={itemCommand.priority(t.id, priority ?? t.priority) ?? ""} needs={(priority ?? t.priority) === t.priority ? `It is P${t.priority} now. Pick another one to get the command.` : null} />
      </>
    ),
    drop: () => (
      <>
        <Field label="Reason, kept in the journal (optional)"><Input maxLength={500} value={reason} onChange={(e) => setReason(e.target.value)} /></Field>
        <Command text={itemCommand.drop(t.id, reason) ?? ""} />
      </>
    ),
  };
  return (
    <section className="item-actions" aria-label="Actions">
      <div className="item-actions-row">
        {actions.map((a) => (
          <Button key={a} size="sm" variant={a === waits ? "primary" : "default"} aria-expanded={open === a} aria-controls={body} onClick={() => setPicked(open === a ? null : a)}>
            {LABEL[a]}
          </Button>
        ))}
      </div>
      <div id={body} className="item-action" hidden={!open}>
        {open && form[open]()}
        <p className="muted small">This page cannot do it. Run the command in a terminal on the Mac that runs Ultron.</p>
      </div>
    </section>
  );
}
