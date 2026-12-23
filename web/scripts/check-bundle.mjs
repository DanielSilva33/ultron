// Post-build guard: the HTTP bundle (dist/) must hold none of the mock seed.
// Markers are read from src/api/mock.ts on every run, so they cannot drift
// from the seed and no mock build has to exist. Usage:
//   node scripts/check-bundle.mjs [--dist dist] [--mock src/api/mock.ts]
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const MIN_LEN = 10; // shorter literals ("reviewer") may be real UI copy
const MIN_MARKERS = 24; // the seed yields 30; fewer means the extraction broke

const arg = (name, def) => {
  const i = process.argv.indexOf(`--${name}`);
  return i > 0 ? process.argv[i + 1] : def;
};

const strings = (text) => [...text.matchAll(/"([^"\n]+)"/g)].map((m) => m[1]);
const between = (src, re) => src.match(re)?.[1] ?? "";

function markersFrom(src) {
  const items = [...src.matchAll(/\["[A-Z]+-\d+", "([^"\n]+)"\]/g)].map((m) => m[1]);
  const agents = strings(between(src, /const AGENTS = \[([^\]]*)\]/));
  const cmds = [...between(src, /const cmds: [^=]*= \[([\s\S]*?)\];/).matchAll(/\["([^"\n]+)", "[^"\n]+"\]/g)].map((m) => m[1]);
  const root = src.includes("/Users/alice/code/") ? ["/Users/alice/code/"] : [];
  return [...new Set([...items, ...agents, ...cmds, ...root])].filter((m) => m.length >= MIN_LEN);
}

function bundle(dir) {
  const assets = join(dir, "assets");
  return readdirSync(assets).filter((f) => f.endsWith(".js")).map((f) => readFileSync(join(assets, f), "utf8")).join("\n");
}

const dist = arg("dist", "dist");
const markers = markersFrom(readFileSync(arg("mock", "src/api/mock.ts"), "utf8"));
if (markers.length < MIN_MARKERS) {
  console.error(`check-bundle: FAIL found ${markers.length} markers in the mock source, want >= ${MIN_MARKERS}: update markersFrom`);
  process.exit(1);
}
const code = bundle(dist);
const leaked = markers.filter((m) => code.includes(m));
if (leaked.length) {
  console.error(`check-bundle: FAIL ${dist}/ holds mock seed: ${leaked.join(" | ")}`);
  process.exit(1);
}
console.log(`check-bundle: ok markers=${markers.length} ${dist}=clean`);
