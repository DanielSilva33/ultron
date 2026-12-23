import { isItemId } from "./router";
import { itemSlug } from "./slug";
import type { Priority } from "../api/board";

// Commands a person pastes in a terminal. Free text is the only part that can hold anything, so it is always quoted.

/** One word for zsh or bash. Inside single quotes nothing expands; control characters, which a terminal could act on, become spaces. */
export const quote = (s: string) => `'${s.replace(/\r\n?/g, "\n").replace(/[^\P{Cc}\n]/gu, " ").replaceAll("'", "'\\''")}'`;

const item = (verb: string, id: string, rest = "") => (isItemId(id) ? `ultron item ${verb} ${id}${rest}` : null);

/** The operator's verbs of `ultron item`; null for an id the brain would refuse. */
export const itemCommand = {
  approve: (id: string) => item("approve", id),
  unblock: (id: string, answer: string) => item("unblock", id, answer.trim() && ` --answer ${quote(answer.trim())}`),
  priority: (id: string, p: Priority) => item("set", id, ` --priority ${p}`),
  drop: (id: string, reason: string) => item("drop", id, reason.trim() && ` --reason ${quote(reason.trim())}`),
};

export const OK_HOURS = 72;

/** The verbs of `ultron lane`: your ok for one task, and the stop of a whole project. Null for a name the CLI would refuse. */
export const laneCommand = {
  approve: (id: string) => (isItemId(id) ? `ultron lane approve ${id} --for ${OK_HOURS}h` : null),
  revoke: (id: string) => (isItemId(id) ? `ultron lane revoke ${id}` : null),
  stop: (project: string) => (itemSlug(project) === project ? `ultron lane stop ${project}` : null),
};
