import { act } from "react";

/** Types into a controlled field, the way React sees it. */
export const type = (box: HTMLTextAreaElement, text: string) =>
  act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(box, text);
    box.dispatchEvent(new Event("input", { bubbles: true }));
  });
export const wait = (ms = 5) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
export const press = (at: Element, name: string) => act(async () => [...at.querySelectorAll("button")].find((b) => b.textContent === name)?.click());
export const key = (box: Element, init: KeyboardEventInit) => act(async () => void box.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init })));
