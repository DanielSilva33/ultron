/// <reference types="node" />
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { afterAll, describe, expect, it } from "vitest";

const script = fileURLToPath(new URL("../../scripts/check-bundle.mjs", import.meta.url));
const mockSrc = fileURLToPath(new URL("../api/mock.ts", import.meta.url));
const tmp = mkdtempSync(join(tmpdir(), "bundle-check-"));
afterAll(() => rmSync(tmp, { recursive: true, force: true }));

let n = 0;
function check(js: string, mock = mockSrc) {
  const dist = join(tmp, `dist${n++}`);
  mkdirSync(join(dist, "assets"), { recursive: true });
  writeFileSync(join(dist, "assets", "index.js"), js);
  const r = spawnSync(process.execPath, [script, "--dist", dist, "--mock", mock], { encoding: "utf8" });
  return { code: r.status, out: r.stdout + r.stderr };
}

describe("check-bundle", () => {
  it("passes a bundle with no seed, with no dist-mock/ around", () => {
    expect(check('console.log("hello")').code).toBe(0);
  });
  it.each([
    ["an item title", 'const t="Order book replay harness"'],
    ["the agent list only", 'const a=["orchestrator","brand-designer"]'],
    ["a command list only", 'const c=["docker compose ps"]'],
    ["the mock project root", "const r=`/Users/alice/code/${s}`"],
  ])("fails a partial leak: %s", (_name, js) => {
    const r = check(js);
    expect(r.code).toBe(1);
    expect(r.out).toContain("holds mock seed");
  });
  it("fails when the mock source yields too few markers", () => {
    const empty = join(tmp, "empty-mock.ts");
    writeFileSync(empty, "export const x = 1;\n");
    const r = check('console.log("hello")', empty);
    expect(r.code).toBe(1);
    expect(r.out).toContain("update markersFrom");
  });
});
