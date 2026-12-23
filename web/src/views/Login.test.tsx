// @vitest-environment happy-dom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it } from "vitest";
import { Login } from "./Login";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLElement | null = null;
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
});

describe("Login", () => {
  // The HUD reads with the agent token: the form never asks for the operator one.
  it("asks for the agent token", async () => {
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => root?.render(<Login onToken={() => {}} expired={null} />));
    expect(host.querySelector("h1")?.textContent).toBe("Sign in to Ultron");
    expect(host.querySelector("label")?.textContent).toBe("Agent token");
    const form = host.querySelector("form");
    await act(async () => {
      form?.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(host.querySelector(".field-error")?.textContent).toBe(
      "Paste the agent token: 16 to 512 printable characters, no spaces.",
    );
    expect(host.textContent?.toLowerCase()).not.toContain("operator");
  });
});
