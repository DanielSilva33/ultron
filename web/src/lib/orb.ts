import { RUN_CAP, type SphereState, type VoiceMode } from "./sphere";

// The particle sphere: a dust shell on a tilted axis, a core, and two orbits whose bright runners are the
// live agents. Geometry is built once from a fixed seed; a frame eases the look and draws, allocating nothing.

export const SEED = 0x51f15e;
/** Radius of the shell as a share of half the box: the orbits need the rest. */
export const FILL = 0.66;
const FOCAL = 3.2;
const TILT = 0.41;
const PITCH = 0.26;
const RINGS = [
  { r: 1.16, n: [0.3, 0.92, 0.24] },
  { r: 1.26, n: [-0.72, 0.42, 0.55] },
] as const;
const TAIL = 7;
const BANDS = [0.3, 0.52, 0.8, 1] as const;

export type RGB = readonly [number, number, number];
export interface Palette {
  calm: RGB;
  amber: RGB;
  red: RGB;
  dim: RGB;
  /** Light adds up on a dark page; on a light one the ink covers. */
  additive: boolean;
}

/** Everything a frame eases towards. */
export interface Look {
  r: number; g: number; b: number;
  /** Shell and orbit speed, rad/s. */
  spin: number;
  orbit: number;
  shimmer: number;
  core: number;
  /** 0 whole .. 1 broken up. */
  scatter: number;
  /** The beacon that calls the person. */
  ping: number;
  runners: number;
  /** Voice: bands that ripple over the shell (listening), and a swell from the core (speaking). */
  wave: number;
  swell: number;
  alpha: number;
}

const clamp01 = (v: number) => Math.max(0, Math.min(1, v));

/** The look a state asks for. `level` is the voice level, 0..1; it moves nothing without a mode. */
export function lookOf(s: SphereState, voice: VoiceMode | null, level: number, p: Palette): Look {
  const [r, g, b] = p[s.tone];
  const e = s.energy;
  const look: Look = { r, g, b, spin: 0.1 + 0.3 * e, orbit: 0.16 + 0.9 * e, shimmer: 0.12 + 0.6 * e, core: 0.45 + 0.4 * e, scatter: 0, ping: 0, runners: s.runners, wave: 0, swell: 0, alpha: 1 };
  if (s.name === "offline") return { ...look, spin: 0.03, orbit: 0.02, shimmer: 0.04, core: 0.06, scatter: 1, alpha: 0.6 };
  if (s.name === "held") Object.assign(look, { spin: 0.012, orbit: 0, shimmer: 0, core: 0.3 });
  if (s.name === "waiting") look.ping = 1;
  if (s.name === "limit") Object.assign(look, { spin: look.spin * (1 - 0.35 * s.heat), core: Math.min(1, look.core + 0.25 * s.heat) });
  const l = clamp01(level);
  if (voice === "listening") Object.assign(look, { wave: 0.3 + 0.7 * l, core: 0.35, spin: look.spin * 0.6 });
  if (voice === "thinking") Object.assign(look, { orbit: 2.2, shimmer: 0.55, core: 0.8 });
  if (voice === "speaking") Object.assign(look, { swell: l, wave: 0.25 * l, core: 0.55 + 0.45 * l });
  return look;
}

export interface Orb {
  n: number;
  /** 0 shell, 1 core, 2+ a point of that orbit. */
  kind: Uint8Array;
  x: Float32Array; y: Float32Array; z: Float32Array;
  /** A fixed random number per particle, 0..1. */
  ph: Float32Array;
  jx: Float32Array; jy: Float32Array; jz: Float32Array;
  px: Float32Array; py: Float32Array; ps: Float32Array;
  band: Uint8Array;
  look: Look;
  t: number;
  spinA: number;
  orbitA: number;
  ink: string;
  spark: string;
  inkKey: number;
  glow: CanvasGradient | null;
  glowKey: number;
}

/** mulberry32: small, fast, and the same picture on every machine. */
export function rng(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), a | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/** Particles for a box `px` CSS pixels wide: enough to read as a globe at 48, bounded at 480. */
export const particleCount = (px: number) => Math.round(Math.max(130, Math.min(1500, px * 3.1)));

// Each orbit's plane as two unit vectors.
const PLANES = RINGS.map(({ n }) => {
  const m = Math.hypot(n[0], n[1], n[2]);
  const [a, b, c] = [n[0] / m, n[1] / m, n[2] / m];
  const h = Math.hypot(b, a);
  const u = [b / h, -a / h, 0] as const;
  return { u, v: [b * u[2] - c * u[1], c * u[0] - a * u[2], a * u[1] - b * u[0]] as const };
});

export function createOrb(n: number, start: Look, seed = SEED): Orb {
  const f = () => new Float32Array(n);
  const o: Orb = {
    n, kind: new Uint8Array(n), x: f(), y: f(), z: f(), ph: f(), jx: f(), jy: f(), jz: f(), px: f(), py: f(), ps: f(), band: new Uint8Array(n),
    look: { ...start }, t: 0, spinA: 0.6, orbitA: 0.9, ink: "", spark: "", inkKey: -1, glow: null, glowKey: -1,
  };
  const rand = rng(seed);
  const core = Math.round(n * 0.16);
  const ring = Math.round(n * 0.11);
  const shell = n - core - ring * RINGS.length;
  const golden = Math.PI * (3 - Math.sqrt(5));
  for (let i = 0; i < n; i++) {
    o.ph[i] = rand();
    o.jx[i] = rand() * 2 - 1; o.jy[i] = rand() * 2 - 1; o.jz[i] = rand() * 2 - 1;
    if (i < shell) {
      // A Fibonacci lattice: even cover, no poles bunching up.
      const y = 1 - (2 * (i + 0.5)) / shell;
      const rad = Math.sqrt(1 - y * y);
      o.x[i] = Math.cos(golden * i) * rad; o.y[i] = y; o.z[i] = Math.sin(golden * i) * rad;
    } else if (i < shell + core) {
      o.kind[i] = 1;
      const y = rand() * 2 - 1;
      const a = rand() * Math.PI * 2;
      const rad = Math.sqrt(1 - y * y) * (0.12 + 0.24 * Math.sqrt(rand()));
      o.x[i] = Math.cos(a) * rad; o.y[i] = y * (0.12 + 0.24 * Math.sqrt(rand())); o.z[i] = Math.sin(a) * rad;
    } else {
      const k = Math.floor((i - shell - core) / ring);
      o.kind[i] = 2 + Math.min(k, RINGS.length - 1);
      o.x[i] = (((i - shell - core) % ring) / ring) * Math.PI * 2;
    }
  }
  return o;
}

/** Jumps to a look with no transition: the first frame, and every frame without motion. */
export function settleOrb(o: Orb, target: Look): void {
  Object.assign(o.look, target);
}

/** One channel of the runners, the agents at work: the state's colour in near-white, or its plain ink on a light page. */
export const spark = (v: number, additive: boolean) => (additive ? v + (255 - v) * 0.78 : v);

const css = ([r, g, b]: RGB, a?: number) => `rgb${a === undefined ? "" : "a"}(${Math.round(r)},${Math.round(g)},${Math.round(b)}${a === undefined ? "" : `,${a}`})`;
const ease = (from: number, to: number, dt: number, tau: number) => from + (to - from) * (1 - Math.exp(-dt / tau));

/** Advances the orb by `dt` seconds towards `target`. */
export function stepOrb(o: Orb, target: Look, dt: number): void {
  const l = o.look;
  const d = Math.min(0.1, Math.max(0, dt));
  l.r = ease(l.r, target.r, d, 0.5); l.g = ease(l.g, target.g, d, 0.5); l.b = ease(l.b, target.b, d, 0.5);
  l.spin = ease(l.spin, target.spin, d, 0.7); l.orbit = ease(l.orbit, target.orbit, d, 0.7);
  l.shimmer = ease(l.shimmer, target.shimmer, d, 0.5); l.core = ease(l.core, target.core, d, 0.4);
  l.scatter = ease(l.scatter, target.scatter, d, 0.6); l.ping = ease(l.ping, target.ping, d, 0.5);
  l.runners = ease(l.runners, target.runners, d, 0.5); l.alpha = ease(l.alpha, target.alpha, d, 0.5);
  // The voice follows the level closely: rise fast, fall slower.
  l.wave = ease(l.wave, target.wave, d, target.wave > l.wave ? 0.06 : 0.2);
  l.swell = ease(l.swell, target.swell, d, target.swell > l.swell ? 0.06 : 0.2);
  o.t += d;
  o.spinA += l.spin * d;
  o.orbitA += l.orbit * d;
}

const TAU = Math.PI * 2;
const cT = Math.cos(TILT), sT = Math.sin(TILT), cP = Math.cos(PITCH), sP = Math.sin(PITCH);

/** Draws one frame into a square canvas `w` device pixels wide. */
export function drawOrb(ctx: CanvasRenderingContext2D, o: Orb, w: number, p: Palette): void {
  const l = o.look;
  const c = w / 2;
  const R = c * FILL;
  // A small copy has few points and little room: larger dots, more light.
  const small = clamp01((220 - w) / 124);
  const unit = Math.max(1.3 + 0.75 * small, w / 340);
  const key = ((Math.round(l.r) << 16) | (Math.round(l.g) << 8) | Math.round(l.b)) * 2 + (p.additive ? 1 : 0);
  if (key !== o.inkKey) {
    o.inkKey = key;
    o.ink = css([l.r, l.g, l.b]);
    o.spark = css([spark(l.r, p.additive), spark(l.g, p.additive), spark(l.b, p.additive)]);
  }
  ctx.setTransform(1, 0, 0, 1, 0, 0);
  ctx.clearRect(0, 0, w, w);
  ctx.globalCompositeOperation = p.additive ? "lighter" : "source-over";

  // The core's light.
  const gk = key * 4096 + w;
  if (gk !== o.glowKey || !o.glow) {
    o.glowKey = gk;
    o.glow = ctx.createRadialGradient(c, c, 0, c, c, R * 0.95);
    const rgb: RGB = [l.r, l.g, l.b];
    o.glow.addColorStop(0, css(rgb, 0.9 + 0.1 * small));
    o.glow.addColorStop(0.35, css(rgb, 0.3 + 0.4 * small));
    o.glow.addColorStop(1, css(rgb, 0.3 * small));
  }
  const breath = 0.85 + 0.15 * Math.sin(o.t * 1.6);
  ctx.globalAlpha = clamp01(l.core * breath * l.alpha * (0.75 + 0.5 * l.swell + 0.45 * small));
  ctx.fillStyle = o.glow;
  ctx.beginPath();
  ctx.arc(c, c, R, 0, TAU);
  ctx.fill();

  const cA = Math.cos(o.spinA), sA = Math.sin(o.spinA);
  const cC = Math.cos(-o.spinA * 2.3), sC = Math.sin(-o.spinA * 2.3);
  const coreScale = (1 + 0.9 * l.swell) * (0.94 + 0.06 * breath);
  const hide = l.scatter * 0.42;
  for (let i = 0; i < o.n; i++) {
    const kind = o.kind[i]!, ph = o.ph[i]!;
    let x: number, y: number, z: number, gain: number;
    if (kind === 0) {
      const lat = o.y[i]!;
      const rad = 1 + l.shimmer * 0.05 * Math.sin(o.t * (1.4 + 3 * ph) + ph * 40) + l.wave * 0.09 * Math.sin(lat * 7 - o.t * 7) + l.swell * 0.07;
      const ux = o.x[i]! * rad, uz = o.z[i]! * rad;
      const rx = ux * cA + uz * sA;
      z = -ux * sA + uz * cA;
      x = rx * cT - lat * rad * sT;
      y = rx * sT + lat * rad * cT;
      gain = 0.8 + 0.2 * Math.sin(o.t * 2 + ph * 50);
    } else if (kind === 1) {
      x = (o.x[i]! * cC + o.z[i]! * sC) * coreScale;
      z = (-o.x[i]! * sC + o.z[i]! * cC) * coreScale;
      y = o.y[i]! * coreScale;
      gain = 0.35 + l.core;
    } else {
      const ring = RINGS[kind - 2]!, pl = PLANES[kind - 2]!;
      const a = o.x[i]! + o.orbitA * 0.2;
      const ca = Math.cos(a) * ring.r, sa = Math.sin(a) * ring.r;
      x = ca * pl.u[0] + sa * pl.v[0]; y = ca * pl.u[1] + sa * pl.v[1]; z = ca * pl.u[2] + sa * pl.v[2];
      gain = 0.5;
    }
    if (ph < hide) { o.band[i] = 255; continue; }
    if (l.scatter > 0.001) {
      const far = l.scatter * (kind > 1 ? 0.08 : 0.2);
      x += o.jx[i]! * far; y += o.jy[i]! * far; z += o.jz[i]! * far;
    }
    const y2 = y * cP - z * sP;
    const z2 = y * sP + z * cP;
    const k = FOCAL / (FOCAL - z2);
    const depth = clamp01((z2 / 1.3 + 1) / 2);
    const a = (0.3 + 0.7 * depth * depth) * gain;
    o.px[i] = c + x * k * R; o.py[i] = c - y2 * k * R;
    o.ps[i] = unit * (0.55 + 0.75 * depth) * k * (kind === 1 ? 0.8 : 1);
    o.band[i] = a < 0.24 ? 0 : a < 0.46 ? 1 : a < 0.78 ? 2 : 3;
  }
  ctx.fillStyle = o.ink;
  for (let b = 0; b < BANDS.length; b++) {
    ctx.globalAlpha = Math.min(1, BANDS[b]! * (1 + 0.8 * small)) * l.alpha;
    ctx.beginPath();
    for (let i = 0; i < o.n; i++) {
      if (o.band[i] !== b) continue;
      const s = o.ps[i]!;
      if (s < 2.2) ctx.rect(o.px[i]! - s / 2, o.py[i]! - s / 2, s, s);
      else { ctx.moveTo(o.px[i]! + s / 2, o.py[i]!); ctx.arc(o.px[i]!, o.py[i]!, s / 2, 0, TAU); }
    }
    ctx.fill();
  }

  // The limb holds the silhouette at small sizes; the beacon runs out from the core.
  ctx.strokeStyle = o.ink;
  ctx.lineWidth = Math.max(1, w / 420);
  ctx.globalAlpha = (0.34 + 0.3 * small) * l.alpha * (1 - l.scatter);
  ctx.beginPath();
  ctx.arc(c, c, R * 1.045, 0, TAU);
  ctx.stroke();
  if (l.ping > 0.01) {
    for (let j = 0; j < 2; j++) {
      const u = (o.t / 2.6 + j * 0.5) % 1;
      ctx.globalAlpha = l.ping * 0.6 * (1 - u) * (1 - u) * l.alpha;
      ctx.beginPath();
      ctx.arc(c, c, R * (0.28 + 1.08 * u), 0, TAU);
      ctx.stroke();
    }
  }

  // Runners: one bright point per live agent, each with a short tail.
  if (l.runners > 0.02) {
    ctx.fillStyle = o.spark;
    for (let j = 0; j < RUN_CAP && j < l.runners; j++) {
      const ring = RINGS[j % RINGS.length]!, pl = PLANES[j % RINGS.length]!;
      const shown = clamp01(l.runners - j);
      for (let q = 0; q < TAIL; q++) {
        const a = o.orbitA * (1 + 0.11 * j) + j * 2.4 - q * 0.055;
        const ca = Math.cos(a) * ring.r, sa = Math.sin(a) * ring.r;
        const x = ca * pl.u[0] + sa * pl.v[0], y = ca * pl.u[1] + sa * pl.v[1], z = ca * pl.u[2] + sa * pl.v[2];
        const y2 = y * cP - z * sP, z2 = y * sP + z * cP;
        const k = FOCAL / (FOCAL - z2);
        const depth = clamp01((z2 / 1.3 + 1) / 2);
        const s = unit * (q === 0 ? 2.6 : 1.7 - q * 0.12) * (0.6 + 0.6 * depth) * k;
        ctx.globalAlpha = shown * (0.35 + 0.65 * depth) * (1 - q / TAIL) * l.alpha;
        ctx.beginPath();
        ctx.arc(c + x * k * R, c - y2 * k * R, s / 2, 0, TAU);
        ctx.fill();
      }
    }
  }
  ctx.globalAlpha = 1;
}

/** "#rrggbb" or "#rgb" to a triple; anything else gives the fallback. */
export function parseHex(v: string, fallback: RGB): RGB {
  const s = v.trim().replace(/^#/, "");
  const full = s.length === 3 ? s.replace(/./g, "$&$&") : s;
  if (!/^[0-9a-f]{6}$/i.test(full)) return fallback;
  const n = parseInt(full, 16);
  return [n >> 16, (n >> 8) & 255, n & 255];
}
