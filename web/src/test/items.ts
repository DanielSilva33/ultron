import { toItem, type Item } from "../api/board";
import type { BoardItem } from "../api/types";

/** An Item built the way the app builds one: from a wire row. */
export const item = (id: string, over: Partial<BoardItem> = {}): Item => {
  const t = toItem({ id, title: `Title of ${id}`, project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, state: "backlog", ...over });
  if (!t) throw new Error(`${id} is dropped`);
  return t;
};
