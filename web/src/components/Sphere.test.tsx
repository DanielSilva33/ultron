// @vitest-environment happy-dom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { sphereState, type SphereInput, type VoiceMode } from "../lib/sphere";
import { GL_RETRIES, GL_RETRY_MS, Sphere } from "./Sphere";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLElement | null = null;
let frames = 0;
let ink: string[] = [];
let pending = new Set<number>();
let reduced = false;
let seen: ((es: { isIntersecting: boolean }[]) => void) | null = null;
let observers = 0;
let webgl: "none" | "ok" | "no-compile" = "none";
let contexts: FakeGl[] = [];

interface FakeGl { frames: number; draws: string[]; live: Set<object>; released: number; lost: boolean }
/** A WebGL2 context that counts what it was asked to make, free and draw. Unknown calls do nothing. */
function fakeGl(): FakeGl {
  const g: FakeGl = { frames: 0, draws: [], live: new Set(), released: 0, lost: false };
  const make = () => { const o = {}; g.live.add(o); return o; };
  const free = (o: object) => { g.live.delete(o); };
  const known: Record<string, unknown> = {
    createProgram: make, createShader: make, createBuffer: make, createVertexArray: make,
    deleteProgram: free, deleteShader: free, deleteBuffer: free, deleteVertexArray: free,
    getShaderParameter: () => webgl !== "no-compile", getProgramParameter: () => true,
    clear: () => { g.frames++; }, drawArrays: (mode: string) => { g.draws.push(mode); },
    isContextLost: () => g.lost,
    getExtension: () => ({ loseContext: () => { g.released++; g.lost = true; } }),
  };
  const gl = new Proxy(known, { get: (t, k: string) => t[k] ?? (k === k.toUpperCase() ? k : () => {}) });
  contexts.push(g);
  return Object.assign(g, { gl });
}

beforeEach(() => {
  frames = 0;
  ink = [];
  pending = new Set();
  reduced = false;
  observers = 0;
  webgl = "none";
  contexts = [];
  const kinds = new WeakMap<HTMLCanvasElement, string>();
  // happy-dom has no canvas and resolves no custom property from a stylesheet. No WebGL2 unless a test turns it on.
  const ctx = {
    clearRect: () => { frames++; },
    set fillStyle(v: unknown) { if (typeof v === "string") ink.push(v); },
    setTransform() {}, beginPath() {}, moveTo() {}, rect() {}, arc() {}, fill() {}, stroke() {}, fillRect() {},
    createRadialGradient: () => ({ addColorStop() {} }),
  };
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(function (this: HTMLCanvasElement, type: string) {
    // As in a browser, a canvas keeps the first kind of context it gave.
    const kind = kinds.get(this) ?? (type === "2d" || webgl !== "none" ? type : null);
    if (kind) kinds.set(this, kind);
    if (kind !== type) return null;
    return type === "2d" ? ctx : (fakeGl() as unknown as { gl: unknown }).gl;
  } as unknown as HTMLCanvasElement["getContext"]);
  vi.spyOn(window, "getComputedStyle").mockReturnValue({ getPropertyValue: (n: string) => (n === "--sphere-red" ? "#ff0000" : n === "--sphere-calm" ? "#0000ff" : "") } as unknown as CSSStyleDeclaration);
  vi.spyOn(window, "matchMedia").mockImplementation(() => ({ matches: reduced, addEventListener() {}, removeEventListener() {} }) as unknown as MediaQueryList);
  // Every frame request is tracked: what is left in `pending` after an unmount is a leak.
  let id = 0;
  const timers = new Map<number, ReturnType<typeof setTimeout>>();
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
    const mine = ++id;
    pending.add(mine);
    timers.set(mine, setTimeout(() => { pending.delete(mine); cb(performance.now()); }, 4));
    return mine;
  });
  vi.stubGlobal("cancelAnimationFrame", (n: number) => { pending.delete(n); clearTimeout(timers.get(n)); });
  vi.stubGlobal("IntersectionObserver", class {
    constructor(cb: typeof seen) { seen = cb; observers++; }
    observe() {}
    disconnect() { observers--; }
  });
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
});

const calm: SphereInput = { reachable: true, answered: true, hold: null, running: 2, waiting: 0, fiveHour: 0.3, sevenDay: 0.4 };
interface Opt { input?: Partial<SphereInput>; voice?: VoiceMode | null; level?: number; still?: boolean; decorative?: boolean }
function draw(o: Opt = {}) {
  host ??= document.body.appendChild(document.createElement("div"));
  root ??= createRoot(host);
  act(() => root?.render(<Sphere state={sphereState({ ...calm, ...o.input })} voice={o.voice} level={o.level} still={o.still} decorative={o.decorative} />));
  return host.querySelector("canvas")!;
}
const wait = (ms: number) => act(async () => { await new Promise((r) => setTimeout(r, ms)); });
function hide(hidden: boolean) {
  Object.defineProperty(document, "visibilityState", { configurable: true, value: hidden ? "hidden" : "visible" });
  act(() => { document.dispatchEvent(new Event("visibilitychange")); });
}

describe("Sphere", () => {
  it("says its state in words, and the voice mode while one is on", () => {
    const c = draw();
    expect([c.getAttribute("role"), c.getAttribute("aria-label"), c.dataset.state, c.dataset.tone]).toEqual(["img", "Ultron: Working", "working", "calm"]);
    expect(draw({ input: { hold: "halted" } }).getAttribute("aria-label")).toBe("Ultron: Halted");
    expect(draw({ voice: "listening" }).getAttribute("aria-label")).toBe("Ultron: Listening");
  });

  it("hides a decorative copy from a screen reader", () => {
    const c = draw({ decorative: true });
    expect([c.getAttribute("aria-hidden"), c.getAttribute("role"), c.getAttribute("aria-label")]).toEqual(["true", null, null]);
  });

  it("animates, at no more than 30 frames a second", async () => {
    draw();
    const first = frames;
    await wait(400);
    expect(frames - first).toBeGreaterThan(3);
    expect(frames - first).toBeLessThanOrEqual(14);
  });

  it("stops the loop in a hidden tab and starts it again", async () => {
    draw();
    await wait(60);
    hide(true);
    expect(pending.size).toBe(0);
    const at = frames;
    await wait(120);
    expect(frames).toBe(at);
    hide(false);
    await wait(120);
    expect(frames).toBeGreaterThan(at);
  });

  it("stops the loop while it is off screen", async () => {
    draw();
    await wait(60);
    act(() => seen?.([{ isIntersecting: false }]));
    expect(pending.size).toBe(0);
    const at = frames;
    await wait(120);
    expect(frames).toBe(at);
    act(() => seen?.([{ isIntersecting: true }]));
    await wait(120);
    expect(frames).toBeGreaterThan(at);
  });

  it("draws once under reduced motion, and once more per new state", async () => {
    reduced = true;
    draw();
    await wait(120);
    expect([frames, pending.size]).toEqual([1, 0]);
    draw();
    await wait(60);
    expect(frames).toBe(1);
    draw({ input: { hold: "paused" } });
    await wait(60);
    expect(frames).toBe(2);
    expect(ink.at(-1)).toBe("rgb(255,0,0)");
  });

  it("draws a still copy once and never loops", async () => {
    draw({ still: true });
    await wait(120);
    expect([frames, pending.size]).toEqual([1, 0]);
    draw({ still: true, voice: "speaking", level: 0.5 });
    expect(frames).toBe(2);
  });

  it("eases to a new state while it animates", async () => {
    draw({ input: { running: 0 } });
    await wait(40);
    expect(ink.at(-1)).toBe("rgb(0,0,255)");
    draw({ input: { hold: "halted" } });
    await wait(80);
    const mid = ink.at(-1);
    expect(mid).not.toBe("rgb(0,0,255)");
    expect(mid).not.toBe("rgb(255,0,0)");
  });

  it("leaves no frame request or observer behind", async () => {
    draw();
    await wait(60);
    expect(pending.size).toBe(1);
    expect(observers).toBe(1);
    act(() => root?.unmount());
    root = null;
    expect([pending.size, observers]).toEqual([0, 0]);
    const at = frames;
    await wait(80);
    expect(frames).toBe(at);
  });
});

describe("Sphere on WebGL2", () => {
  beforeEach(() => { webgl = "ok"; });
  afterEach(() => { vi.useRealTimers(); });
  const glFrames = () => contexts.reduce((n, g) => n + g.frames, 0);
  const lose = (c: HTMLCanvasElement) => act(() => { contexts.at(-1)!.lost = true; c.dispatchEvent(new Event("webglcontextlost", { cancelable: true })); });

  it("draws the light, the arcs and the points each frame, and nothing in 2D", async () => {
    expect(draw().dataset.renderer).toBe("webgl2");
    await wait(150);
    expect(contexts).toHaveLength(1);
    expect(glFrames()).toBeGreaterThan(2);
    expect(contexts[0]!.draws.slice(0, 3)).toEqual(["TRIANGLES", "LINES", "POINTS"]);
    expect(contexts[0]!.draws).toHaveLength(glFrames() * 3);
    expect(frames).toBe(0);
  });

  it("draws in 2D without WebGL2, in a small box and for a still copy", () => {
    webgl = "none";
    expect(draw().dataset.renderer).toBe("2d");
    act(() => root?.render(null));
    webgl = "ok";
    expect(draw({ still: true }).dataset.renderer).toBe("2d");
    act(() => root?.render(null));
    const width = vi.spyOn(HTMLCanvasElement.prototype, "clientWidth", "get").mockReturnValue(99);
    expect(draw().dataset.renderer).toBe("2d");
    expect(contexts).toHaveLength(0);
    act(() => root?.render(null));
    width.mockReturnValue(100);
    expect(draw().dataset.renderer).toBe("webgl2");
  });

  it("holds one context a page, and hands it on when its sphere goes", () => {
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    const s = sphereState(calm);
    const kinds = () => Array.from(host!.querySelectorAll("canvas"), (c) => c.dataset.renderer);
    act(() => root?.render(<><Sphere key="a" state={s} /><Sphere key="b" state={s} /></>));
    expect(kinds()).toEqual(["webgl2", "2d"]);
    expect(contexts).toHaveLength(1);
    act(() => root?.render(<Sphere key="c" state={s} />));
    expect(kinds()).toEqual(["webgl2"]);
    expect(contexts.map((g) => g.released)).toEqual([1, 0]);
  });

  it("turns to 2D on a new canvas when the context is lost, and back to WebGL2 later", async () => {
    vi.useFakeTimers();
    const first = draw();
    lose(first);
    const second = host!.querySelector("canvas")!;
    expect(second).not.toBe(first);
    expect(second.dataset.renderer).toBe("2d");
    expect(frames).toBeGreaterThan(0);
    await act(async () => { await vi.advanceTimersByTimeAsync(GL_RETRY_MS - 50); });
    expect(host!.querySelector("canvas")!.dataset.renderer).toBe("2d");
    await act(async () => { await vi.advanceTimersByTimeAsync(100); });
    expect(host!.querySelector("canvas")!.dataset.renderer).toBe("webgl2");
    expect(contexts).toHaveLength(2);
  });

  it("stays in 2D after its last retry", async () => {
    vi.useFakeTimers();
    draw();
    for (let i = 0; i <= GL_RETRIES; i++) {
      expect(host!.querySelector("canvas")!.dataset.renderer).toBe("webgl2");
      lose(host!.querySelector("canvas")!);
      await act(async () => { await vi.advanceTimersByTimeAsync(GL_RETRY_MS + 50); });
    }
    expect(host!.querySelector("canvas")!.dataset.renderer).toBe("2d");
    expect(contexts).toHaveLength(GL_RETRIES + 1);
  });

  it("draws in 2D for good when a shader does not compile", async () => {
    vi.useFakeTimers();
    webgl = "no-compile";
    draw();
    // One act a step: an update inside act renders when it ends.
    for (let i = 0; i < 3; i++) await act(async () => { await vi.advanceTimersByTimeAsync(GL_RETRY_MS + 50); });
    expect(host!.querySelector("canvas")!.dataset.renderer).toBe("2d");
    expect(frames).toBeGreaterThan(0);
    expect(contexts).toHaveLength(1);
  });

  it("runs no loop in a hidden tab, off screen or under reduced motion", async () => {
    draw();
    await wait(60);
    hide(true);
    expect(pending.size).toBe(0);
    const at = glFrames();
    await wait(100);
    expect(glFrames()).toBe(at);
    hide(false);
    expect(pending.size).toBe(1);
    act(() => seen?.([{ isIntersecting: false }]));
    expect(pending.size).toBe(0);
    act(() => root?.render(null));
    reduced = true;
    const before = glFrames();
    draw();
    await wait(100);
    expect([glFrames() - before, pending.size]).toEqual([1, 0]);
    draw({ input: { hold: "paused" } });
    expect(glFrames() - before).toBe(2);
  });

  it("frees every GL object, the context, the loop and the observer on unmount", async () => {
    draw();
    await wait(60);
    expect(contexts[0]!.live.size).toBeGreaterThan(8);
    act(() => root?.unmount());
    root = null;
    expect([contexts[0]!.live.size, contexts[0]!.released, pending.size, observers]).toEqual([0, 1, 0, 0]);
  });
});
