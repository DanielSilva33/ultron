// @vitest-environment happy-dom
import { act } from "react";
import { afterEach, expect, it } from "vitest";
import { createMockAdapter } from "../api/mock";
import { render, unmount } from "../test/render";
import { ChoicePill, Picker } from ".";

afterEach(unmount);

const show = (node: React.ReactNode) => render({ ...createMockAdapter(), subscribe: () => () => {} }, node);

it("a picker is one tab stop, and closes when the focus leaves it without taking it back", async () => {
  const h = await show(<><Picker label="Sort" value="a" onChange={() => {}} options={[{ value: "a", label: "A" }, { value: "b", label: "B" }]} /><input /></>);
  await act(async () => h.querySelector<HTMLElement>(".picker")?.click());
  const options = [...h.querySelectorAll<HTMLElement>('[role="option"]')];
  expect(options.map((o) => o.tabIndex)).toEqual([-1, -1]);
  expect(document.activeElement).toBe(options[0]);
  await act(async () => options[1]?.focus());
  expect(h.querySelector('[role="listbox"]')).not.toBeNull();
  await act(async () => h.querySelector("input")?.focus());
  expect(h.querySelector('[role="listbox"]')).toBeNull();
  expect(document.activeElement).toBe(h.querySelector("input"));
});

it("a picker closes when the focus goes nowhere, or back to its button", async () => {
  const h = await show(<Picker label="Sort" value="a" onChange={() => {}} options={[{ value: "a", label: "A" }]} />);
  const button = h.querySelector<HTMLElement>(".picker")!;
  const list = () => h.querySelector('[role="listbox"]');
  for (const leave of [() => (document.activeElement as HTMLElement).blur(), () => button.focus()]) {
    await act(async () => button.click());
    expect(list()).not.toBeNull();
    await act(async () => leave());
    expect(list()).toBeNull();
  }
});

it("a press on the open menu or its button moves no focus, so the click still lands", async () => {
  const h = await show(<Picker label="Sort" value="a" onChange={() => {}} options={[{ value: "a", label: "A" }]} />);
  const button = h.querySelector<HTMLElement>(".picker")!;
  const press = (el: Element) => !el.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }));
  expect(press(button)).toBe(false);
  await act(async () => button.click());
  expect([press(button), press(h.querySelector('[role="option"]')!)]).toEqual([true, true]);
  await act(async () => button.click());
  expect(h.querySelector('[role="listbox"]')).toBeNull();
  expect(document.activeElement).toBe(button);
});

it("a pill says on or off, not only by colour", async () => {
  const h = await show(<><ChoicePill on>Live</ChoicePill><ChoicePill>Done</ChoicePill></>);
  expect([...h.querySelectorAll("button")].map((b) => b.getAttribute("aria-pressed"))).toEqual(["true", "false"]);
});
