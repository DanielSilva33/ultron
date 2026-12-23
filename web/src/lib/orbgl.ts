import { FILL, rng, SEED, spark, type Orb, type Palette } from "./orb";
import { RUN_CAP } from "./sphere";

// The sphere on WebGL2, for 100 px and up: three layers of particles (a shell whose density follows smooth
// noise, a mid layer turning the other way, a compact core), thin broken arcs, and one pass for the light
// (core glow, rim, beacon). Rotation runs in the vertex shader; a frame sets uniforms and makes three draws.
// The same Look and clock as the 2D engine drive it.

/** Below this many CSS pixels the 2D engine draws the sphere. */
export const GL_MIN_PX = 100;
export const TAIL = 8;
const STRIDE = 8;
const ARCS = [
  { r: 1.13, n: [0.3, 0.92, 0.24], cover: 1 },
  { r: 1.21, n: [-0.72, 0.42, 0.55], cover: 0.78 },
  { r: 1.28, n: [0.55, 0.62, -0.56], cover: 0.55 },
] as const;
const ARC_SEGS = 120;

/** Particles for a box `px` CSS pixels wide: the cost follows the size. */
export const glParticleCount = (px: number) => Math.round(Math.max(3000, Math.min(16000, px * 34)));

export interface GlGeometry {
  /** 8 floats a vertex: x y z seed, layer size bright rank. Layers: 0 shell, 1 mid, 2 core, 4 runner. */
  points: Float32Array;
  nPoints: number;
  /** Arc segments, two vertices each: angle arc radius seed, 3 _ bright _. */
  lines: Float32Array;
  nLineVerts: number;
  /** Each arc's plane, two unit vectors: u then v. */
  planes: Float32Array;
}

type Wave = readonly [number, number, number, number];
const waves = (rand: () => number, k: number, lo: number, hi: number): Wave[] =>
  Array.from({ length: k }, () => {
    const y = rand() * 2 - 1, a = rand() * Math.PI * 2, f = lo + rand() * (hi - lo), s = Math.sqrt(1 - y * y);
    return [Math.cos(a) * s * f, y * f, Math.sin(a) * s * f, rand() * Math.PI * 2] as const;
  });
const field = (w: Wave[], x: number, y: number, z: number) => {
  let v = 0;
  for (const [a, b, c, p] of w) v += Math.sin(a * x + b * y + c * z + p);
  return v / w.length;
};
const smooth = (lo: number, hi: number, v: number) => {
  const t = Math.max(0, Math.min(1, (v - lo) / (hi - lo)));
  return t * t * (3 - 2 * t);
};

/** Built once per size from a fixed seed: the same picture on every machine. */
export function buildGlGeometry(n: number, seed = SEED): GlGeometry {
  const rand = rng(seed ^ 0x9e3779b9);
  const nShell = Math.round(n * 0.62), nMid = Math.round(n * 0.17), nCore = n - nShell - nMid;
  const nPoints = n + RUN_CAP * TAIL;
  const points = new Float32Array(nPoints * STRIDE);
  let at = 0;
  const put = (x: number, y: number, z: number, layer: number, size: number, bright: number, rank: number) => {
    points.set([x, y, z, rand(), layer, size, bright, rank], at);
    at += STRIDE;
  };
  // Shell: thin filaments along the zero lines of one field, land masses from another, dust everywhere.
  const veins = waves(rand, 5, 3.2, 6.4), veins2 = waves(rand, 5, 4, 7.5), land = waves(rand, 4, 1.4, 2.6);
  for (let made = 0; made < nShell; ) {
    const y = rand() * 2 - 1, a = rand() * Math.PI * 2, s = Math.sqrt(1 - y * y);
    const x = Math.cos(a) * s, z = Math.sin(a) * s;
    const v = field(veins, x, y, z) / 0.1, v2 = field(veins2, x, y, z) / 0.09;
    const vein = Math.max(Math.exp(-v * v), 0.8 * Math.exp(-v2 * v2));
    const mass = smooth(0.02, 0.3, field(land, x, y, z));
    if (rand() > 0.14 + 0.9 * vein + 0.5 * mass) continue;
    const node = vein > 0.55 && rand() < 0.07;
    put(x, y, z, 0, node ? 3.2 : 1.2 + 0.9 * rand(), node ? 1 : 0.38 + 0.5 * vein + 0.2 * mass, node ? rand() : 2);
    made++;
  }
  const inner = waves(rand, 4, 2.4, 5);
  for (let made = 0; made < nMid; ) {
    const y = rand() * 2 - 1, a = rand() * Math.PI * 2, s = Math.sqrt(1 - y * y);
    const x = Math.cos(a) * s, z = Math.sin(a) * s;
    const v = field(inner, x, y, z) / 0.11;
    const vein = Math.exp(-v * v);
    if (rand() > 0.04 + 0.96 * vein) continue;
    put(x * 0.68, y * 0.68, z * 0.68, 1, 1 + 0.6 * rand(), 0.4 + 0.5 * vein, 2);
    made++;
  }
  for (let i = 0; i < nCore; i++) {
    const y = rand() * 2 - 1, a = rand() * Math.PI * 2, s = Math.sqrt(1 - y * y), r = 0.27 * Math.pow(rand(), 0.8);
    put(Math.cos(a) * s * r, y * r, Math.sin(a) * s * r, 2, 0.9 + 0.8 * rand(), 0.55, 2);
  }
  for (let j = 0; j < RUN_CAP; j++) for (let q = 0; q < TAIL; q++) put(j, q, 0, 4, q === 0 ? 7 : 3.2 - q * 0.26, 1 - q / TAIL, 2);

  const planes = new Float32Array(ARCS.length * 6);
  const segs: number[] = [];
  ARCS.forEach(({ r, n: nn, cover }, k) => {
    const m = Math.hypot(nn[0], nn[1], nn[2]);
    const [a, b, c] = [nn[0] / m, nn[1] / m, nn[2] / m];
    const h = Math.hypot(b, a);
    const u = [b / h, -a / h, 0];
    planes.set([...u, b * u[2]! - c * u[1]!, c * u[0]! - a * u[2]!, a * u[1]! - b * u[0]!], k * 6);
    // A few gaps a turn, and the outer arcs do not close.
    const start = rand() * ARC_SEGS, gaps = [rand(), rand(), rand()].map((g) => Math.floor(g * ARC_SEGS));
    for (let i = 0; i < ARC_SEGS * cover; i++) {
      if (gaps.some((g) => (i - g + ARC_SEGS) % ARC_SEGS < 4)) continue;
      const a0 = ((start + i) / ARC_SEGS) * Math.PI * 2, a1 = ((start + i + 1) / ARC_SEGS) * Math.PI * 2, sd = rand();
      segs.push(a0, k, r, sd, 3, 2, 1, 2, a1, k, r, sd, 3, 2, 1, 2);
    }
  });
  return { points, nPoints, lines: new Float32Array(segs), nLineVerts: segs.length / STRIDE, planes };
}

const VERT = `#version 300 es
precision highp float;
layout(location=0) in vec4 a_p;
layout(location=1) in vec4 a_q;
uniform float u_t, u_spin, u_orbit, u_shimmer, u_scatter, u_wave, u_swell, u_core, u_runners, u_unit, u_alpha, u_gain;
uniform vec3 u_plane[6];
out float v_a;
out float v_hot;
out float v_spark;
vec3 rotY(vec3 p, float a) { float c = cos(a), s = sin(a); return vec3(p.x * c + p.z * s, p.y, -p.x * s + p.z * c); }
void main() {
  float layer = a_q.x, seed = a_p.w, size = a_q.y, bright = a_q.z;
  vec3 p = a_p.xyz;
  float hot = 0.0, back = 0.07;
  bool tilt = true;
  if (layer < 0.5) {
    float rad = 1.0 + u_shimmer * 0.03 * sin(u_t * (1.4 + 3.0 * seed) + seed * 40.0) + u_wave * 0.09 * sin(p.y * 7.0 - u_t * 7.0) + u_swell * 0.07;
    p = rotY(p * rad, u_spin);
    bright *= (0.72 + 0.28 * sin(u_t * (0.8 + 2.0 * seed) + seed * 50.0)) * (0.8 + 0.5 * u_shimmer);
    if (a_q.w < 0.12 + 1.1 * u_shimmer) { bright *= 1.7; size *= 1.5; hot = 0.75; }
  } else if (layer < 1.5) {
    p = rotY(p * (1.0 + u_swell * 0.1), 1.0 - u_spin * 1.7);
    back = 0.2;
  } else if (layer < 2.5) {
    p = rotY(p * (1.0 + 0.9 * u_swell) * (0.9 + 0.1 * sin(u_t * 1.6)), u_spin * 2.3);
    bright *= 0.3 + 1.3 * u_core;
    hot = 0.55 * u_core;
    back = 0.5;
  } else {
    float ang, rad;
    int k;
    if (layer < 3.5) { k = int(p.y); ang = p.x + u_orbit * 0.2; rad = p.z; }
    else {
      k = int(mod(p.x, 3.0));
      ang = u_orbit * (1.0 + 0.11 * p.x) + p.x * 2.4 - p.y * 0.045;
      rad = k == 0 ? ${ARCS[0].r} : k == 1 ? ${ARCS[1].r} : ${ARCS[2].r};
      bright *= clamp(u_runners - p.x, 0.0, 1.0);
      hot = 0.9;
      back = 0.5;
    }
    p = (cos(ang) * u_plane[k * 2] + sin(ang) * u_plane[k * 2 + 1]) * rad;
    tilt = false;
  }
  if (u_scatter > 0.001) {
    vec3 dir = fract(sin(seed * vec3(12.9898, 78.233, 37.719)) * 43758.5453) * 2.0 - 1.0;
    p += dir * u_scatter * (0.2 + 0.07 * sin(u_t * 0.5 + seed * 31.0));
    bright *= seed < u_scatter * 0.3 ? 0.0 : 1.0 + 1.4 * u_scatter;
    if (layer > 2.5) bright *= 1.0 - 0.6 * u_scatter;
  }
  if (tilt) p = vec3(p.x * ${Math.cos(0.41)} - p.y * ${Math.sin(0.41)}, p.x * ${Math.sin(0.41)} + p.y * ${Math.cos(0.41)}, p.z);
  p = vec3(p.x, p.y * ${Math.cos(0.26)} - p.z * ${Math.sin(0.26)}, p.y * ${Math.sin(0.26)} + p.z * ${Math.cos(0.26)});
  float k2 = 3.2 / (3.2 - p.z);
  float depth = clamp((p.z / 1.3 + 1.0) / 2.0, 0.0, 1.0);
  gl_Position = bright > 0.0 ? vec4(p.xy * k2 * ${FILL}, 0.0, 1.0) : vec4(2.0, 2.0, 2.0, 1.0);
  float px = u_unit * size * (0.55 + 0.85 * depth) * k2;
  gl_PointSize = max(px, 1.6);
  // A sprite the rasterizer had to grow keeps its light.
  v_a = bright * (back + (1.0 - back) * depth * depth) * u_alpha * (layer > 2.5 ? 1.0 : u_gain) * min(1.0, px * px / 2.56);
  v_hot = hot * (0.4 + 0.6 * depth);
  v_spark = layer > 3.5 ? 1.0 : 0.0;
}`;

const FRAG = `#version 300 es
precision highp float;
uniform vec3 u_color, u_spark;
uniform float u_line, u_white;
in float v_a;
in float v_hot;
in float v_spark;
out vec4 o;
void main() {
  vec2 d = gl_PointCoord * 2.0 - 1.0;
  float m = u_line > 0.5 ? 0.8 : exp(-dot(d, d) * 2.7);
  float a = min(1.0, v_a * m);
  o = vec4(mix(mix(u_color, u_spark, v_spark), vec3(1.0), v_hot * u_white * m * (1.0 - 0.6 * v_spark)) * a, a);
}`;

const LIGHT_VERT = `#version 300 es
out vec2 v_uv;
void main() {
  vec2 p = vec2(float((gl_VertexID << 1) & 2), float(gl_VertexID & 2)) * 2.0 - 1.0;
  v_uv = p;
  gl_Position = vec4(p, 0.0, 1.0);
}`;

const LIGHT_FRAG = `#version 300 es
precision highp float;
uniform vec3 u_color;
uniform float u_t, u_core, u_scatter, u_ping, u_swell, u_alpha, u_white;
in vec2 v_uv;
out vec4 o;
void main() {
  float r = length(v_uv) / ${FILL};
  float breath = 0.86 + 0.14 * sin(u_t * 1.6);
  float core = exp(-r * r * (22.0 - 9.0 * u_swell)) * u_core * breath * 1.15;
  float fog = exp(-r * r * 2.4) * (0.13 + 0.24 * u_core);
  // The limb: light gathers at the edge of a ball of dust, and a little leaks past it.
  float rim = (r < 1.0 ? pow(r, 5.0) : exp(-(r - 1.0) * 13.0)) * 0.27 * (1.0 - u_scatter);
  float u = fract(u_t / 2.6 + 0.45);
  float ring = (r - (0.32 + 1.0 * u)) / 0.017;
  float ping = u_ping * exp(-ring * ring) * pow(1.0 - u, 1.2) * 0.95;
  float a = min(1.0, (core + fog + rim + ping) * u_alpha);
  o = vec4(mix(u_color, vec3(1.0), min(1.0, core * 0.85 + ping * 0.5) * u_white) * a, a);
}`;

type U = Record<string, WebGLUniformLocation | null>;
export interface GlOrb {
  gl: WebGL2RenderingContext;
  n: number;
  geo: { nPoints: number; nLineVerts: number };
  dust: WebGLProgram;
  light: WebGLProgram;
  u: U;
  lu: U;
  vaos: WebGLVertexArrayObject[];
  buffers: WebGLBuffer[];
  shaders: WebGLShader[];
}

function program(gl: WebGL2RenderingContext, vert: string, frag: string, keep: WebGLShader[]): WebGLProgram {
  const p = gl.createProgram();
  for (const [type, src] of [[gl.VERTEX_SHADER, vert], [gl.FRAGMENT_SHADER, frag]] as const) {
    const s = gl.createShader(type);
    if (!s) throw new Error("sphere: no shader");
    gl.shaderSource(s, src);
    gl.compileShader(s);
    if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) throw new Error(`sphere: ${gl.getShaderInfoLog(s)}`);
    gl.attachShader(p, s);
    keep.push(s);
  }
  gl.linkProgram(p);
  if (!gl.getProgramParameter(p, gl.LINK_STATUS)) throw new Error(`sphere: ${gl.getProgramInfoLog(p)}`);
  return p;
}

const uniforms = (gl: WebGL2RenderingContext, p: WebGLProgram, names: string[]): U =>
  Object.fromEntries(names.map((n) => [n, gl.getUniformLocation(p, `u_${n}`)]));

/** Compiles the shaders and uploads the geometry. Throws when the context cannot do it. */
export function createGlOrb(gl: WebGL2RenderingContext, cssPx: number, seed = SEED): GlOrb {
  const n = glParticleCount(cssPx);
  const geo = buildGlGeometry(n, seed);
  const shaders: WebGLShader[] = [];
  const dust = program(gl, VERT, FRAG, shaders);
  const light = program(gl, LIGHT_VERT, LIGHT_FRAG, shaders);
  const vaos: WebGLVertexArrayObject[] = [], buffers: WebGLBuffer[] = [];
  for (const data of [geo.points, geo.lines]) {
    const vao = gl.createVertexArray(), buf = gl.createBuffer();
    gl.bindVertexArray(vao);
    gl.bindBuffer(gl.ARRAY_BUFFER, buf);
    gl.bufferData(gl.ARRAY_BUFFER, data, gl.STATIC_DRAW);
    gl.enableVertexAttribArray(0);
    gl.vertexAttribPointer(0, 4, gl.FLOAT, false, STRIDE * 4, 0);
    gl.enableVertexAttribArray(1);
    gl.vertexAttribPointer(1, 4, gl.FLOAT, false, STRIDE * 4, 16);
    vaos.push(vao);
    buffers.push(buf);
  }
  vaos.push(gl.createVertexArray());
  gl.bindVertexArray(null);
  gl.useProgram(dust);
  gl.uniform3fv(gl.getUniformLocation(dust, "u_plane"), geo.planes);
  gl.disable(gl.DEPTH_TEST);
  gl.enable(gl.BLEND);
  gl.clearColor(0, 0, 0, 0);
  return {
    gl, n, geo: { nPoints: geo.nPoints, nLineVerts: geo.nLineVerts }, dust, light, vaos, buffers, shaders,
    u: uniforms(gl, dust, ["t", "spin", "orbit", "shimmer", "scatter", "wave", "swell", "core", "runners", "unit", "alpha", "gain", "color", "spark", "line", "white"]),
    lu: uniforms(gl, light, ["t", "core", "scatter", "ping", "swell", "alpha", "color", "white"]),
  };
}

/** Draws one frame into a square canvas `w` device pixels wide. `o` is the clock and the eased look. */
export function drawGlOrb(g: GlOrb, o: Orb, w: number, p: Palette): void {
  const { gl, u, lu } = g, l = o.look;
  // Near-white highlights grow with the activity: a held sphere keeps its red.
  const white = p.additive ? Math.min(1, 0.3 + 3 * l.shimmer) : 0;
  gl.viewport(0, 0, w, w);
  gl.clear(gl.COLOR_BUFFER_BIT);
  // Light adds up on a dark page; on a light one the ink covers.
  gl.blendFunc(gl.ONE, p.additive ? gl.ONE : gl.ONE_MINUS_SRC_ALPHA);

  gl.useProgram(g.light);
  gl.uniform3f(lu.color!, l.r / 255, l.g / 255, l.b / 255);
  gl.uniform1f(lu.t!, o.t);
  gl.uniform1f(lu.core!, l.core);
  gl.uniform1f(lu.scatter!, l.scatter);
  gl.uniform1f(lu.ping!, l.ping);
  gl.uniform1f(lu.swell!, l.swell);
  gl.uniform1f(lu.alpha!, l.alpha * (p.additive ? 1 : 0.7));
  gl.uniform1f(lu.white!, white);
  gl.bindVertexArray(g.vaos[2]!);
  gl.drawArrays(gl.TRIANGLES, 0, 3);

  gl.useProgram(g.dust);
  gl.uniform3f(u.color!, l.r / 255, l.g / 255, l.b / 255);
  gl.uniform3f(u.spark!, spark(l.r, p.additive) / 255, spark(l.g, p.additive) / 255, spark(l.b, p.additive) / 255);
  gl.uniform1f(u.t!, o.t);
  gl.uniform1f(u.spin!, o.spinA);
  gl.uniform1f(u.orbit!, o.orbitA);
  gl.uniform1f(u.shimmer!, l.shimmer);
  gl.uniform1f(u.scatter!, l.scatter);
  gl.uniform1f(u.wave!, l.wave);
  gl.uniform1f(u.swell!, l.swell);
  gl.uniform1f(u.core!, l.core);
  gl.uniform1f(u.runners!, l.runners);
  gl.uniform1f(u.unit!, Math.max(1, w / 420));
  gl.uniform1f(u.alpha!, l.alpha);
  // The same light per pixel of disc at every size: fewer, larger sprites on a large canvas.
  gl.uniform1f(u.gain!, Math.max(0.45, Math.min(1.5, Math.sqrt((w * w) / g.n / 48))));
  gl.uniform1f(u.white!, white);
  gl.uniform1f(u.line!, 1);
  gl.bindVertexArray(g.vaos[1]!);
  gl.drawArrays(gl.LINES, 0, g.geo.nLineVerts);
  gl.uniform1f(u.line!, 0);
  gl.bindVertexArray(g.vaos[0]!);
  gl.drawArrays(gl.POINTS, 0, g.geo.nPoints);
  gl.bindVertexArray(null);
}

/** Frees everything the orb holds, and with `lose` the context itself (not when the canvas lives on). */
export function disposeGlOrb(g: GlOrb, lose: boolean): void {
  const { gl } = g;
  for (const v of g.vaos) gl.deleteVertexArray(v);
  for (const b of g.buffers) gl.deleteBuffer(b);
  for (const s of g.shaders) gl.deleteShader(s);
  gl.deleteProgram(g.dust);
  gl.deleteProgram(g.light);
  if (lose && !gl.isContextLost()) gl.getExtension("WEBGL_lose_context")?.loseContext();
}
