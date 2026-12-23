// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it } from "vitest";
import { usePolled } from "./usePolled";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

it("aborts the request in flight when its subject changes and when it closes", async () => {
  const signals: Record<string, AbortSignal> = {};
  const answers: Record<string, (s: string) => void> = {};
  function Probe({ id }: { id: string }) {
    const { data } = usePolled((s) => { signals[id] = s; return new Promise<string>((r) => (answers[id] = r)); }, 10_000, [id]);
    return <p>{data ?? "none"}</p>;
  }
  const host = document.createElement("div");
  const root = createRoot(host);
  await act(async () => root.render(<Probe id="a" />));
  expect(signals.a?.aborted).toBe(false);
  await act(async () => root.render(<Probe id="b" />));
  expect([signals.a?.aborted, signals.b?.aborted]).toEqual([true, false]);
  await act(async () => answers.a?.("late")); // an answer that ignored its signal is dropped
  expect(host.textContent).toBe("none");
  act(() => root.unmount());
  expect(signals.b?.aborted).toBe(true);
});
