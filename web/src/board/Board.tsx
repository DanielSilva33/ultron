// Ported from harnaissance (MIT), web/src/Board.tsx (Board); changed: our item model and props, no Team view,
// new-task dialog, task panel, spend or worker status, and no drag and drop (the brain has no verb for it).
// Licence: web/THIRD_PARTY/harnaissance/LICENSE.
import { useState } from "react";
import type { Column, Item } from "../api/board";
import { href } from "../lib/router";
import { Button, ChoicePill, Dot, Hint, Input, Picker, Tabs } from "../ui";
import { Card } from "./Card";
import { COLUMNS, PRIORITIES, QUEUED, descendants, epicOf, matches, openDeps, progress, queueCmp } from "./cards";
import "./Board.css";

type Sort = "board" | "priority" | "created" | "updated";
const SORTS: { value: Sort; label: string; hint?: string }[] = [
  { value: "board", label: "Board order", hint: "The order the queue takes them in" },
  { value: "priority", label: "Priority" },
  { value: "created", label: "Newest" },
  { value: "updated", label: "Last change" },
];

/** On a phone the board shows one column at a time; it starts on the one that needs a person. */
const PHONE_FIRST: Column[] = ["blocked", "review", "running", "ready", "backlog"];

export function ProjectPicker({ scope, projects, onScope }: { scope: string; projects: string[]; onScope: (scope: string) => void }) {
  return <Picker label="Project" value={scope} onChange={onScope} active={scope !== "all"} options={[{ value: "all", label: "All" }, ...projects.map((p) => ({ value: p, label: p }))]} />;
}

export function Board({
  items,
  scope,
  projects,
  onScope,
  now,
  opened,
  working,
  onRun,
}: {
  items: Item[];
  /** "all", or one project's slug. */
  scope: string;
  projects: string[];
  onScope: (scope: string) => void;
  now: number;
  /** Ids of the tasks a session Ultron opened holds. */
  opened: ReadonlySet<string>;
  /** Ids of the runs at work now. */
  working: ReadonlySet<string>;
  onRun: (id: string) => void;
}) {
  const [phoneCol, setPhoneCol] = useState<Column | null>(null);
  const [query, setQuery] = useState("");
  const [fPriority, setFPriority] = useState("any");
  const [fAgent, setFAgent] = useState("any");
  const [fEpic, setFEpic] = useState("any");
  const [sort, setSort] = useState<Sort>("board");
  const [groupBy, setGroupBy] = useState(false);

  const all = scope === "all";
  const byId = new Map(items.map((t) => [t.id, t]));
  const epics = items.filter((t) => t.kind === "epic").sort((a, b) => a.id.localeCompare(b.id));
  const epicKey = (t: Item) => (t.kind === "epic" ? t.id : (epicOf(t, byId)?.id ?? null));
  const agents = [...new Set(items.flatMap((t) => (t.agent ? [t.agent] : [])))].sort();
  const filtered = query.trim() !== "" || fPriority !== "any" || fAgent !== "any" || fEpic !== "any";
  const visible = items.filter(
    (t) =>
      matches(t, query) &&
      (fPriority === "any" || String(t.priority) === fPriority) &&
      (fAgent === "any" || t.agent === fAgent) &&
      (fEpic === "any" || (fEpic === "none" ? epicKey(t) === null : epicKey(t) === fEpic)),
  );
  const cmp = (c: Column) =>
    sort === "priority"
      ? (a: Item, b: Item) => a.priority - b.priority || a.order - b.order
      : sort === "created"
        ? (a: Item, b: Item) => b.createdAt - a.createdAt
        : sort === "updated"
          ? (a: Item, b: Item) => b.updatedAt - a.updatedAt
          : QUEUED.includes(c)
            ? queueCmp
            : (a: Item, b: Item) => a.order - b.order;
  const byCol = (c: Column) => visible.filter((t) => t.column === c).sort(cmp(c));
  const shownCol: Column = phoneCol ?? PHONE_FIRST.find((c) => byCol(c).length > 0) ?? "backlog";

  const card = (t: Item) => (
    <Card
      key={t.id}
      t={t}
      to={href.item(scope, t.id)}
      project={all ? t.project : null}
      epic={t.kind === "epic" ? null : ((groupBy ? null : epicOf(t, byId)) ?? epicOf(t, byId, "idea"))}
      epicProgress={t.kind === "task" ? null : progress(items, t)}
      cards={t.kind === "idea" ? descendants(items, t.id).map((c) => ({ t: c, to: href.item(scope, c.id) })) : undefined}
      waitingOn={openDeps(t, byId)}
      now={now}
      opened={opened.has(t.id)}
      working={t.runId !== null && working.has(t.runId)}
      onRun={onRun}
    />
  );
  /** A column's cards under their epics, then the cards in none. */
  const grouped = (cards: Item[]) => {
    const keys = [...new Set(cards.map(epicKey))].sort((a, b) => (a === null ? 1 : b === null ? -1 : a.localeCompare(b)));
    return keys.map((k) => ({ epic: k ? (byId.get(k) ?? null) : null, cards: cards.filter((t) => epicKey(t) === k) }));
  };
  const clear = () => {
    setQuery("");
    setFPriority("any");
    setFAgent("any");
    setFEpic("any");
  };

  return (
    <>
      <div className="filter-bar">
        <Input
          className="board-search"
          type="search"
          value={query}
          placeholder="Search, or an item id"
          aria-label="Search cards"
          onChange={(e) => setQuery(e.target.value)}
        />
        <ProjectPicker scope={scope} projects={projects} onScope={onScope} />
        <Picker
          label="Priority"
          value={fPriority}
          onChange={setFPriority}
          active={fPriority !== "any"}
          options={[{ value: "any", label: "Any" }, ...PRIORITIES.map((p) => ({ value: String(p.value), label: `${p.label} ${p.name}` }))]}
        />
        {agents.length > 0 && (
          <Picker
            label="Agent"
            value={fAgent}
            onChange={setFAgent}
            active={fAgent !== "any"}
            options={[{ value: "any", label: "Any" }, ...agents.map((a) => ({ value: a, label: a }))]}
          />
        )}
        {epics.length > 0 && (
          <Picker
            label="Epic"
            value={fEpic}
            onChange={setFEpic}
            active={fEpic !== "any"}
            options={[
              { value: "any", label: "Any" },
              { value: "none", label: "No epic" },
              ...epics.map((e) => ({ value: e.id, label: `${e.id} ${e.title}` })),
            ]}
          />
        )}
        <Picker label="Sort" value={sort} onChange={setSort} active={sort !== "board"} options={SORTS} align="end" />
        {epics.length > 0 && (
          <Hint text="Show each column's cards under their epic">
            <ChoicePill className="group-toggle" on={groupBy} onClick={() => setGroupBy(!groupBy)}>
              Group by epic
            </ChoicePill>
          </Hint>
        )}
        {filtered && (
          <Button variant="ghost" size="sm" onClick={clear}>
            Clear · {visible.length} shown
          </Button>
        )}
      </div>
      <Tabs
        variant="chips"
        className="col-switch"
        label="Columns"
        value={shownCol}
        onChange={setPhoneCol}
        items={COLUMNS.map((c) => ({
          id: c.id,
          label: (
            <>
              <Dot col={c.id} />
              {c.label}
              <span className="count">{byCol(c.id).length}</span>
            </>
          ),
        }))}
      />
      <div className="board">
        {COLUMNS.map((c) => {
          const cards = byCol(c.id);
          return (
            <section key={c.id} className={`col col-${c.id}${shownCol === c.id ? " shown" : ""}`} aria-label={`${c.label}, ${cards.length}`}>
              <Hint text={c.hint}>
                <header>
                  <Dot col={c.id} />
                  <h2>{c.label}</h2>
                  <span className="count">{cards.length}</span>
                </header>
              </Hint>
              <div className="cards">
                {groupBy
                  ? grouped(cards).map((g) => (
                      <div key={g.epic?.id ?? "none"} className="epic-group">
                        <div className="epic-head">
                          {g.epic ? (
                            <>
                              <span className="ref">{g.epic.id}</span>
                              <span className="ellip">{g.epic.title}</span>
                            </>
                          ) : (
                            <span className="muted">No epic</span>
                          )}
                        </div>
                        {g.cards.map(card)}
                      </div>
                    ))
                  : cards.map(card)}
                {cards.length === 0 && <p className="col-empty">{filtered ? "Nothing matches." : c.hint}</p>}
              </div>
            </section>
          );
        })}
      </div>
    </>
  );
}
