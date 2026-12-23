import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { UltronAdapter } from "../api/adapter";
import { LiveProvider } from "../state/live";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLElement | null = null;

/** Mounts a node over a stub adapter and lets its first loads settle. */
export async function render(adapter: UltronAdapter, node: ReactNode): Promise<HTMLElement> {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => root?.render(<LiveProvider adapter={adapter}>{node}</LiveProvider>));
  return host;
}

export function unmount(): void {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
}
