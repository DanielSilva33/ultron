// @vitest-environment happy-dom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { everyVisible } from "./visible";

let state: DocumentVisibilityState = "visible";
const show = (s: DocumentVisibilityState) => {
  state = s;
  document.dispatchEvent(new Event("visibilitychange"));
};

beforeEach(() => {
  state = "visible";
  vi.useFakeTimers();
  vi.spyOn(document, "visibilityState", "get").mockImplementation(() => state);
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it("runs while visible, not while hidden, and once at once on return", () => {
  const fn = vi.fn();
  const stop = everyVisible(fn, 1000);
  vi.advanceTimersByTime(2000);
  expect(fn).toHaveBeenCalledTimes(2);
  show("hidden");
  vi.advanceTimersByTime(10_000);
  expect(fn, "calls while hidden").toHaveBeenCalledTimes(2);
  show("visible");
  expect(fn, "calls on return").toHaveBeenCalledTimes(3);
  vi.advanceTimersByTime(1000);
  expect(fn).toHaveBeenCalledTimes(4);
  stop();
  show("hidden");
  show("visible");
  vi.advanceTimersByTime(5000);
  expect(fn, "calls after stop").toHaveBeenCalledTimes(4);
});

it("a short look away does not add a call", () => {
  const fn = vi.fn();
  const stop = everyVisible(fn, 1000);
  vi.advanceTimersByTime(300);
  show("hidden");
  vi.advanceTimersByTime(200);
  show("visible");
  expect(fn).not.toHaveBeenCalled();
  stop();
});
