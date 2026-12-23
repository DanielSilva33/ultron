// Display formatters. Pure and locale-pinned so tests and the UI agree.
// Null or non-finite input (a field with no source yet) renders as an em dash.

type Num = number | null | undefined;

/** 999 → "999", 12_400 → "12.4k", 3_200_000 → "3.2M", 1.5e9 → "1.5B". */
export function formatTokens(n: Num): string {
  if (typeof n !== "number" || !Number.isFinite(n) || n < 0) return "—";
  const units: [number, string][] = [[1e9, "B"], [1e6, "M"], [1e3, "k"]];
  for (const [v, s] of units) {
    if (n >= v) {
      const x = n / v;
      return `${x >= 100 ? Math.round(x) : trim(x.toFixed(1))}${s}`;
    }
  }
  return String(Math.round(n));
}

function trim(s: string): string {
  return s.endsWith(".0") ? s.slice(0, -2) : s;
}

export function formatPct(ratio: Num): string {
  if (typeof ratio !== "number" || !Number.isFinite(ratio)) return "—";
  return `${Math.round(Math.min(1, Math.max(0, ratio)) * 100)}%`;
}

/** Milliseconds → "4h 07m", "12m 03s", "45s". Negative clamps to 0. */
export function formatDuration(ms: Num): string {
  if (typeof ms !== "number" || !Number.isFinite(ms)) return "—";
  const s = Math.max(0, Math.floor(ms / 1000));
  const d = Math.floor(s / 86_400);
  const h = Math.floor((s % 86_400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  const p2 = (x: number) => String(x).padStart(2, "0");
  if (d > 0) return `${d}d ${p2(h)}h`;
  if (h > 0) return `${h}h ${p2(m)}m`;
  if (m > 0) return `${m}m ${p2(sec)}s`;
  return `${sec}s`;
}

/** "now", "42s ago", "5m ago", "3h ago", "2d ago". */
export function formatRelative(iso: string | null | undefined, now: number): string {
  const t = iso ? Date.parse(iso) : NaN;
  if (Number.isNaN(t)) return "—";
  const s = Math.round((now - t) / 1000);
  if (s < 5) return "now";
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86_400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86_400)}d ago`;
}

/** Short model label for dense tables: "claude-opus-5-5" → "opus 5.5". */
export function formatModel(model: string | null | undefined): string {
  if (!model) return "—";
  const m = /^claude-([a-z]+)-(\d+)(?:-(\d+))?$/.exec(model);
  if (!m) return model;
  return `${m[1]} ${m[2]}${m[3] ? `.${m[3]}` : ""}`;
}

/** Used share of a limit window where its bar turns amber, then red. The sphere reads the same two. */
export const LIMIT_AMBER = 0.8;
export const LIMIT_RED = 0.9;

export function meterLevel(ratio: number): "nominal" | "elevated" | "critical" {
  if (ratio >= LIMIT_RED) return "critical";
  if (ratio >= LIMIT_AMBER) return "elevated";
  return "nominal";
}

export function totalTokens(t: { input: number; output: number; cache_read: number; cache_write: number }): number {
  return t.input + t.output + t.cache_read + t.cache_write;
}
