// Where a panel's history entry stands above the board it opened over. Kept in the entry itself, so Back, Forward and
// a reload do not lose it.
import { replaceRoute } from "./router";

export interface PanelStep {
  /** Entries between this panel and the first one of its chain of links. */
  step: number;
  /** The entry under the first one is the board. False for a panel that came from a link. */
  board: boolean;
}

const kept = () => (window.history.state as { panel?: PanelStep } | null)?.panel;

/** Marks the current entry as a panel's. `before`: what this board showed last, null for no panel, undefined for nothing yet. */
export function markPanel(before: PanelStep | null | undefined): PanelStep {
  const old = kept();
  if (old) return old;
  const panel = before ? { step: before.step + 1, board: before.board } : { step: 0, board: before === null };
  window.history.replaceState({ ...window.history.state, panel }, "");
  return panel;
}

/** Closes the panel: to the board under the whole chain, so Back never opens a task of it again. `before` as in markPanel. */
export function leavePanel(board: string, before: PanelStep | null | undefined): void {
  const { step, board: under } = markPanel(before); // a link just pressed may not be drawn, so not marked, yet
  if (under) return window.history.go(-step - 1);
  if (!step) return replaceRoute(board);
  // popstate comes before hashchange: the first task of the chain is never drawn.
  window.addEventListener("popstate", () => replaceRoute(board), { once: true });
  window.history.go(-step);
}
