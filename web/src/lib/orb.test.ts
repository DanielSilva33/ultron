import { describe, expect, it } from "vitest";
import { createOrb, drawOrb, lookOf, parseHex, particleCount, rng, settleOrb, spark, stepOrb, type Look, type Palette } from "./orb";
import { sphereState, type SphereInput } from "./sphere";

const P: Palette = { calm: [10, 20, 30], amber: [250, 150, 60], red: [240, 100, 100], dim: [150, 150, 160], additive: true };
const calm: SphereInput = { reachable: true, answered: true, hold: null, running: 0, waiting: 0, fiveHour: 0.3, sevenDay: 0.4 };
const look = (over: Partial<SphereInput> = {}, voice: Parameters<typeof lookOf>[1] = null, level = 0) => lookOf(sphereState({ ...calm, ...over }), voice, level, P);

/** A context that records every rectangle and arc of one frame. */
function recorder() {
  const marks: number[] = [];
  const mark = (...v: number[]) => { for (const n of v) marks.push(Math.round(n * 16)); };
  const ctx = {
    globalAlpha: 1, globalCompositeOperation: "", fillStyle: "" as unknown, strokeStyle: "", lineWidth: 1,
    setTransform() {}, clearRect() {}, beginPath() {}, moveTo() {}, fill() {}, stroke() {}, fillRect() {},
    rect: (x: number, y: number, w: number) => mark(x, y, w),
    arc: (x: number, y: number, r: number) => mark(x, y, r),
    createRadialGradient: () => ({ addColorStop() {} }),
  };
  return { ctx: ctx as unknown as CanvasRenderingContext2D, marks };
}
function frame(l: Look, n = 400, seconds = 0): number[] {
  const o = createOrb(n, l);
  for (let i = 0; i < seconds * 30; i++) stepOrb(o, l, 1 / 30);
  const r = recorder();
  drawOrb(r.ctx, o, 320, P);
  return r.marks;
}

describe("lookOf", () => {
  it("takes the colour of the tone", () => {
    expect([look().r, look({ fiveHour: 0.9 }).r, look({ hold: "halted" }).r, look({ reachable: false }).r]).toEqual([10, 250, 240, 150]);
  });
  it("gives the runners the state's colour, near-white on a dark page and plain on a light one", () => {
    for (const l of [look({ running: 2 }), look({ running: 2, fiveHour: 0.9 })]) {
      const rgb = [l.r, l.g, l.b], on = rgb.map((v) => spark(v, true));
      expect(Math.min(...on)).toBeGreaterThan(190);
      expect(on.indexOf(Math.max(...on))).toBe(rgb.indexOf(Math.max(...rgb)));
      expect(rgb.map((v) => spark(v, false))).toEqual(rgb);
    }
  });
  it("spins faster and shows one runner per live run", () => {
    expect(look({ running: 4 }).spin).toBeGreaterThan(look({ running: 1 }).spin);
    expect(look({ running: 1 }).spin).toBeGreaterThan(look().spin);
    expect([look().runners, look({ running: 4 }).runners, look({ running: 40 }).runners]).toEqual([0, 4, 6]);
  });
  it("is almost still when held, and broken up only when offline", () => {
    expect(look({ hold: "paused", running: 5 }).spin).toBeLessThan(look().spin / 5);
    expect(look({ hold: "paused" })).toMatchObject({ orbit: 0, shimmer: 0, scatter: 0, runners: 0 });
    expect(look({ reachable: false }).scatter).toBe(1);
    expect(look({ reachable: false }).alpha).toBeLessThan(1);
    expect(look().scatter).toBe(0);
  });
  it("pings only while something waits on the person", () => {
    expect([look().ping, look({ running: 2 }).ping, look({ waiting: 1 }).ping, look({ waiting: 1, hold: "paused" }).ping]).toEqual([0, 0, 1, 0]);
  });
  it("answers the voice level per mode, and ignores a level with no mode", () => {
    expect(look({}, null, 1)).toEqual(look({}, null, 0));
    expect(look({}, "listening", 1).wave).toBeGreaterThan(look({}, "listening", 0).wave);
    expect(look({}, "speaking", 1).swell).toBe(1);
    expect(look({}, "speaking", 0).swell).toBe(0);
    expect(look({}, "speaking", 7).swell).toBe(1);
    expect(look({}, "thinking").orbit).toBeGreaterThan(look({ running: 6 }).orbit);
    expect(look({ reachable: false }, "speaking", 1)).toEqual(look({ reachable: false }));
  });
});

describe("the orb", () => {
  it("draws the same frame from the same seed, and another from another", () => {
    expect(frame(look({ running: 3 }), 400, 1)).toEqual(frame(look({ running: 3 }), 400, 1));
    const a = createOrb(200, look()), b = createOrb(200, look(), 7);
    expect(Array.from(a.ph)).not.toEqual(Array.from(b.ph));
    expect(rng(1)()).toBe(rng(1)());
  });
  it("keeps every point inside the canvas, in every state and voice mode", () => {
    const looks = [look(), look({ running: 9 }), look({ waiting: 1 }), look({ fiveHour: 1 }), look({ hold: "halted" }), look({ reachable: false }), look({}, "listening", 1), look({}, "thinking", 1), look({}, "speaking", 1)];
    for (const l of looks) {
      const marks = frame(l, 600, 2);
      expect(marks.length).toBeGreaterThan(600);
      expect(marks.every((v) => Number.isFinite(v) && v >= 0 && v <= 320 * 16)).toBe(true);
    }
  });
  it("draws a runner and its tail per live run", () => {
    const arcs = (running: number) => frame(look({ running }), 130).length;
    expect(arcs(2) - arcs(1)).toBe(arcs(3) - arcs(2));
    expect(arcs(1)).toBeGreaterThan(arcs(0));
  });
  it("hides part of the dust when broken up", () => {
    expect(frame(look({ reachable: false })).length).toBeLessThan(frame(look()).length * 0.8);
  });
  it("moves when it steps, and eases to a new look instead of jumping", () => {
    const from = look(), to = look({ hold: "halted" });
    const o = createOrb(200, from);
    const angle = o.spinA;
    stepOrb(o, to, 1 / 30);
    expect(o.spinA).toBeGreaterThan(angle);
    expect(o.look.r).toBeGreaterThan(from.r);
    expect(o.look.r).toBeLessThan(from.r + (to.r - from.r) * 0.2);
    for (let i = 0; i < 150; i++) stepOrb(o, to, 1 / 30);
    expect(o.look.r).toBeCloseTo(to.r, 0);
    settleOrb(o, from);
    expect(o.look).toEqual(from);
  });
  it("clamps a stalled frame", () => {
    const o = createOrb(130, look({ running: 6 }));
    stepOrb(o, o.look, 30);
    expect(o.t).toBeCloseTo(0.1);
  });
  it("sizes the dust to the box, bounded both ways", () => {
    expect([particleCount(20), particleCount(160), particleCount(480), particleCount(4000)]).toEqual([130, 496, 1488, 1500]);
  });
  it("reads a hex colour and falls back on anything else", () => {
    expect(parseHex(" #fb923c ", [0, 0, 0])).toEqual([251, 146, 60]);
    expect(parseHex("#fff", [0, 0, 0])).toEqual([255, 255, 255]);
    expect(parseHex("rgb(1, 2, 3)", [9, 9, 9])).toEqual([9, 9, 9]);
    expect(parseHex("", [9, 9, 9])).toEqual([9, 9, 9]);
  });
});
