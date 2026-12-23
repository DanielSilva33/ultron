import { useCallback, useRef, useState } from "react";
import type { UltronAdapter } from "../api/adapter";
import type { Cut, Item, ItemDetail, ItemRuns } from "../api/board";
import { openedByUltron } from "./story";
import { usePolled, type Polled } from "../lib/usePolled";
import { useLive } from "../state/live";

export interface Items {
  /** Null until the brain has answered once. */
  items: Item[] | null;
  cut: Cut[];
  /** Set while the last refresh failed: `items` is then the answer of `at`. */
  error: string | null;
  at: number | null;
}

/** A scope's items, refreshed on a timer. A null scope has no board and asks nothing. */
export function useItems(scope: string | null, refreshMs: number): Items {
  const { adapter } = useLive();
  const { data, error, at } = usePolled(scope === null ? null : (s) => adapter.getBoard(scope, s), refreshMs, [adapter, scope]);
  return { items: data?.items ?? null, cut: data?.cut ?? [], error: error?.message ?? null, at };
}

const lastSeq = (t: ItemDetail) => t.events.at(-1)?.seq ?? 0;

/** One item with its journal, refreshed on a timer. `put` shows what a send brought back, until a refresh is as new. */
export function useItem(id: string, refreshMs: number): Polled<ItemDetail> & { put: (t: ItemDetail) => void } {
  const { adapter } = useLive();
  const got = usePolled((s) => adapter.getItem(id, s), refreshMs, [adapter, id]);
  const [sent, setSent] = useState<ItemDetail | null>(null);
  const put = useCallback((t: ItemDetail) => setSent(t), []);
  // A refresh asked for before the send may land after it.
  return { ...got, data: sent && (!got.data || lastSeq(sent) > lastSeq(got.data)) ? sent : got.data, put };
}

const NONE: ReadonlySet<string> = new Set();

/**
 * The running tasks a session Ultron opened holds. A board row does not name its holder, so the journal of each running
 * task is read, once per move of it. One that could not be read is not in the set, and is asked for again.
 */
export function useOpened(items: Item[] | null, refreshMs: number): ReadonlySet<string> {
  const { adapter } = useLive();
  const read = useRef(new Map<string, boolean>());
  const claimed = (items ?? []).filter((t) => t.kind === "task" && t.state === "running").map((t) => ({ id: t.id, move: `${t.id}@${t.updatedAt}` }));
  const load = async (s: AbortSignal) => {
    await Promise.allSettled(claimed.filter((t) => !read.current.has(t.move)).map(async (t) => void read.current.set(t.move, openedByUltron(await adapter.getItem(t.id, s)))));
    return new Set(claimed.filter((t) => read.current.get(t.move)).map((t) => t.move));
  };
  const { data } = usePolled(claimed.length ? load : null, refreshMs, [adapter, claimed.map((t) => t.move).join()]);
  // The last answer outlives a move: only a move it read counts for the claim a task holds now.
  return claimed.length && data ? new Set(claimed.filter((t) => data.has(t.move)).map((t) => t.id)) : NONE;
}

const RUN_PAGES = 5;

/**
 * The runs a board counts for an item, newest first. The search also matches longer ids and other fields, so each row
 * is checked; a run the brain has not linked to the item is not in its tokens either.
 */
export async function itemRuns(adapter: UltronAdapter, id: string, signal?: AbortSignal): Promise<ItemRuns> {
  const runs: ItemRuns["runs"] = [];
  let cursor: string | undefined;
  for (let i = 0; i < RUN_PAGES; i++) {
    const page = await adapter.listRuns({ q: id, limit: 200, cursor }, signal);
    runs.push(...page.runs.filter((r) => r.item === id && !r.item_unlinked));
    if (!page.next) return { runs, more: false };
    cursor = page.next;
  }
  return { runs, more: true };
}

export function useItemRuns(id: string, refreshMs: number): Polled<ItemRuns> {
  const { adapter } = useLive();
  return usePolled((s) => itemRuns(adapter, id, s), refreshMs, [adapter, id]);
}
