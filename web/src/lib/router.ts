import { useSyncExternalStore } from "react";

// Hash routing: the Go binary serves one index.html with no rewrite rules,
// and the panel may later sit under a Tailscale path prefix.

export type Route =
  | { name: "overview" }
  | { name: "runs" }
  | { name: "kanban"; project: string | null; item?: string }
  | { name: "ultron" }
  | { name: "project"; slug: string }
  /** The link of `ultron board open`. The code is null once the page took it out of the address. */
  | { name: "owner"; code: string | null }
  | { name: "not_found"; path: string };

/** The brain's rule for an item id (internal/ident). */
const ITEM_ID = /^[A-Z]{2,8}(-[A-Za-z0-9]{1,12}){1,3}$/;
export const isItemId = (s: string) => ITEM_ID.test(s);

export function parseRoute(hash: string): Route {
  const path = hash.replace(/^#/, "") || "/";
  if (path === "/" || path === "") return { name: "overview" };
  if (path === "/runs") return { name: "runs" };
  if (path === "/kanban") return { name: "kanban", project: null };
  if (path === "/ultron") return { name: "ultron" };
  const o = /^\/owner(?:\/(.*))?$/.exec(path);
  if (o) return { name: "owner", code: o[1] && /^[A-Za-z0-9_-]{1,256}$/.test(o[1]) ? o[1] : null };
  const m = /^\/(projects|kanban)\/([^/]+)(?:\/([^/]+))?$/.exec(path);
  if (m?.[2] && (m[3] === undefined || (m[1] === "kanban" && isItemId(m[3])))) {
    try {
      const slug = decodeURIComponent(m[2]);
      return m[1] === "kanban" ? { name: "kanban", project: slug, ...(m[3] && { item: m[3] }) } : { name: "project", slug };
    } catch {
      return { name: "not_found", path };
    }
  }
  return { name: "not_found", path };
}

export const href = {
  overview: "#/",
  runs: "#/runs",
  kanban: "#/kanban",
  /** One project's board; `kanban` is the board of all of them. */
  board: (slug: string) => `#/kanban/${encodeURIComponent(slug)}`,
  /** An item's panel over a board: one project's, or "all". */
  item: (scope: string, id: string) => `#/kanban/${encodeURIComponent(scope)}/${encodeURIComponent(id)}`,
  ultron: "#/ultron",
  owner: "#/owner",
  project: (slug: string) => `#/projects/${encodeURIComponent(slug)}`,
};

function subscribe(cb: () => void): () => void {
  window.addEventListener("hashchange", cb);
  return () => window.removeEventListener("hashchange", cb);
}

export function useRoute(): Route {
  const hash = useSyncExternalStore(subscribe, () => window.location.hash);
  return parseRoute(hash);
}

export function navigate(to: string): void {
  window.location.hash = to.replace(/^#/, "");
}

/** Goes there in place of the current history entry, so Back does not return to this one. */
export function replaceRoute(to: string): void {
  window.location.replace(to);
}
