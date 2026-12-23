import { useEffect, useRef, useState } from "react";
import { useReducedMotion } from "../lib/hooks";
import { createOrb, drawOrb, lookOf, parseHex, particleCount, settleOrb, stepOrb, type Orb, type Palette } from "../lib/orb";
import { createGlOrb, disposeGlOrb, drawGlOrb, GL_MIN_PX, type GlOrb } from "../lib/orbgl";
import { sphereLabel, type SphereState, type VoiceMode } from "../lib/sphere";
import "./Sphere.css";

/** 30 frames a second is enough for slow dust, and half the work. */
export const FRAME_MS = 1000 / 30;
const MAX_DPR = 2;
const FALLBACK_PX = 160;
/** After a lost context the 2D engine draws; WebGL2 is tried again this many times, this far apart. */
export const GL_RETRIES = 2;
export const GL_RETRY_MS = 3000;
const GL_OPTS: WebGLContextAttributes = { alpha: true, premultipliedAlpha: true, antialias: false, depth: false, stencil: false, powerPreference: "low-power" };
// One WebGL context a page: a second sphere draws in 2D.
let glOwner: HTMLCanvasElement | null = null;
const DARK: Palette = { calm: [183, 211, 251], amber: [251, 146, 60], red: [248, 113, 113], dim: [154, 154, 162], additive: true };

function readPalette(el: Element): Palette {
  const css = getComputedStyle(el);
  const hex = (name: keyof Omit<Palette, "additive">) => parseHex(css.getPropertyValue(`--sphere-${name}`), DARK[name]);
  return { calm: hex("calm"), amber: hex("amber"), red: hex("red"), dim: hex("dim"), additive: css.getPropertyValue("--sphere-blend").trim() !== "cover" };
}

interface Props {
  state: SphereState;
  /** Voice, ready and not wired: only the mock build's demo sets these. */
  voice?: VoiceMode | null;
  level?: number;
  /** One frame per state, no loop: for a small copy that sits on every page. */
  still?: boolean;
  /** A copy next to text that already says the state. */
  decorative?: boolean;
  className?: string;
}

/**
 * The particle sphere. It fills its box's width; the loop runs only while the tab is visible, the canvas is on
 * screen and motion is allowed, and never faster than FRAME_MS.
 */
export function Sphere({ state, voice = null, level = 0, still = false, decorative = false, className }: Props) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const animate = !useReducedMotion() && !still;
  const drive = useRef({ state, voice, level });
  const retarget = useRef<() => void>(() => {});
  const [mode, setMode] = useState({ gen: 0, gl: true, lost: 0 });
  const key = `${state.name} ${state.tone} ${state.energy} ${state.runners} ${state.heat} ${voice} ${level}`;
  useEffect(() => {
    drive.current = { state, voice, level };
    retarget.current();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  useEffect(() => {
    const el = canvas.current;
    if (!el) return;
    let glo: GlOrb | null = null;
    const css0 = el.clientWidth || FALLBACK_PX;
    if (mode.gl && !still && css0 >= GL_MIN_PX && glOwner === null) {
      const gl = el.getContext("webgl2", GL_OPTS);
      if (gl) {
        try {
          glo = createGlOrb(gl, css0);
        } catch {
          // The canvas is bound to WebGL now: a new one draws in 2D.
          queueMicrotask(() => setMode((m) => ({ gen: m.gen + 1, gl: false, lost: GL_RETRIES + 1 })));
          return;
        }
        glOwner = el;
      }
    }
    const ctx = glo ? null : el.getContext("2d");
    if (!glo && !ctx) return;
    el.dataset.renderer = glo ? "webgl2" : "2d";
    const lost = (e: Event) => {
      e.preventDefault();
      setMode((m) => ({ gen: m.gen + 1, gl: false, lost: m.lost + 1 }));
    };
    if (glo) el.addEventListener("webglcontextlost", lost);
    const again = !mode.gl && mode.lost <= GL_RETRIES ? setTimeout(() => setMode((m) => ({ ...m, gen: m.gen + 1, gl: true })), GL_RETRY_MS) : undefined;
    let palette = readPalette(el);
    const target = () => lookOf(drive.current.state, drive.current.voice, drive.current.level, palette);
    let want = target();
    let orb: Orb | null = null;
    let w = 0;
    let raf = 0;
    let last = 0;
    let onScreen = true;

    const paint = () => {
      if (!orb) return;
      if (glo) drawGlOrb(glo, orb, w, palette);
      else if (ctx) drawOrb(ctx, orb, w, palette);
    };
    const size = () => {
      const css = el.clientWidth || FALLBACK_PX;
      const next = Math.round(css * Math.min(MAX_DPR, window.devicePixelRatio || 1));
      if (next === w) return;
      w = next;
      el.width = el.height = w;
      const n = glo ? 1 : particleCount(css);
      if (orb?.n !== n) orb = createOrb(n, orb?.look ?? want);
      paint();
    };
    const frame = (now: number) => {
      raf = requestAnimationFrame(frame);
      if (!orb || now - last < FRAME_MS - 1) return;
      stepOrb(orb, want, last ? (now - last) / 1000 : 0);
      last = now;
      paint();
    };
    // The one place the loop starts or stops.
    const sync = () => {
      const run = animate && onScreen && document.visibilityState !== "hidden";
      if (run && !raf) {
        last = 0;
        raf = requestAnimationFrame(frame);
      } else if (!run && raf) {
        cancelAnimationFrame(raf);
        raf = 0;
      }
    };
    retarget.current = () => {
      want = target();
      if (animate || !orb) return;
      settleOrb(orb, want);
      paint();
    };

    size();
    const resize = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(size);
    resize?.observe(el);
    const seen = typeof IntersectionObserver === "undefined" ? null : new IntersectionObserver((es) => {
      onScreen = es[es.length - 1]?.isIntersecting ?? true;
      sync();
    });
    seen?.observe(el);
    const theme = new MutationObserver(() => {
      palette = readPalette(el);
      retarget.current();
    });
    theme.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    document.addEventListener("visibilitychange", sync);
    sync();
    return () => {
      retarget.current = () => {};
      if (raf) cancelAnimationFrame(raf);
      resize?.disconnect();
      seen?.disconnect();
      theme.disconnect();
      document.removeEventListener("visibilitychange", sync);
      el.removeEventListener("webglcontextlost", lost);
      clearTimeout(again);
      if (glo) {
        disposeGlOrb(glo, !el.isConnected);
        glOwner = null;
      }
    };
  }, [animate, still, mode]);

  const cls = className ? `sphere ${className}` : "sphere";
  const data = { "data-state": state.name, "data-tone": state.tone, "data-voice": voice ?? undefined };
  return decorative
    ? <canvas key={mode.gen} ref={canvas} className={cls} aria-hidden="true" {...data} />
    : <canvas key={mode.gen} ref={canvas} className={cls} role="img" aria-label={`Ultron: ${sphereLabel(state, voice)}`} {...data} />;
}
