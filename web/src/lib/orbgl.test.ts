import { describe, expect, it } from "vitest";
import { buildGlGeometry, GL_MIN_PX, glParticleCount, TAIL } from "./orbgl";
import { RUN_CAP } from "./sphere";

const STRIDE = 8;
/** Each point's layer and distance from the centre. */
function layers(points: Float32Array) {
  const by = new Map<number, number[]>();
  for (let i = 0; i < points.length; i += STRIDE) {
    const layer = points[i + 4]!;
    by.set(layer, [...(by.get(layer) ?? []), Math.hypot(points[i]!, points[i + 1]!, points[i + 2]!)]);
  }
  return by;
}

describe("glParticleCount", () => {
  it("follows the size, bounded both ways", () => {
    const at = [GL_MIN_PX, 180, 480, 4000].map(glParticleCount);
    expect(at).toEqual([3400, 6120, 16000, 16000]);
    expect(glParticleCount(10)).toBe(3000);
  });
});

describe("buildGlGeometry", () => {
  const g = buildGlGeometry(3400);

  it("gives the same picture from the same seed, and another from another", () => {
    const again = buildGlGeometry(3400);
    expect(again.points).toEqual(g.points);
    expect(again.lines).toEqual(g.lines);
    expect(buildGlGeometry(3400, 7).points).not.toEqual(g.points);
  });

  it("fills three layers and one tail per possible runner", () => {
    const by = layers(g.points);
    expect([0, 1, 2, 4].map((k) => by.get(k)?.length)).toEqual([2108, 578, 714, RUN_CAP * TAIL]);
    expect(g.nPoints).toBe(3400 + RUN_CAP * TAIL);
    expect(g.points).toHaveLength(g.nPoints * STRIDE);
    expect(g.points.every(Number.isFinite)).toBe(true);
  });

  it("puts the shell on the sphere, the mid layer inside it and the core in the middle", () => {
    const by = layers(g.points);
    expect(by.get(0)!.every((r) => Math.abs(r - 1) < 1e-5)).toBe(true);
    expect(by.get(1)!.every((r) => Math.abs(r - 0.68) < 1e-5)).toBe(true);
    expect(Math.max(...by.get(2)!)).toBeLessThanOrEqual(0.2701);
  });

  it("gathers the shell in filaments: some of it dense, some of it nearly empty", () => {
    const cells = new Array<number>(48).fill(0);
    for (let i = 0; i < 2108 * STRIDE; i += STRIDE) {
      const lon = Math.floor(((Math.atan2(g.points[i + 2]!, g.points[i]!) / Math.PI + 1) / 2) * 11.999);
      cells[Math.floor(((g.points[i + 1]! + 1) / 2) * 3.999) * 12 + lon]!++;
    }
    // Equal areas: an even cover would put about 44 points in each.
    expect(Math.max(...cells) / Math.min(...cells)).toBeGreaterThan(3);
  });

  it("draws the arcs as segments with gaps", () => {
    expect(g.lines).toHaveLength(g.nLineVerts * STRIDE);
    expect(g.nLineVerts % 2).toBe(0);
    expect(g.nLineVerts / 2).toBeGreaterThan(200);
    expect(g.nLineVerts / 2).toBeLessThan(270);
  });
});
