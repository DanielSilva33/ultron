import { describe, expect, it } from "vitest";
import { itemCommand, laneCommand, quote } from "./shell";

/**
 * Reads one word the way POSIX defines single quotes: everything up to the next one is literal, and outside them only an
 * escaped quote is allowed. Pure on purpose: a test never hands text to a real shell.
 */
function wordOf(s: string): string {
  let out = "";
  for (let i = 0; i < s.length; ) {
    if (s[i] === "'") {
      const end = s.indexOf("'", i + 1);
      if (end < 0) throw new Error("a quote is left open");
      out += s.slice(i + 1, end);
      i = end + 1;
    } else if (s.startsWith("\\'", i)) {
      out += "'";
      i += 2;
    } else throw new Error(`"${s[i]}" is outside the quotes`);
  }
  return out;
}

describe("quote", () => {
  it("keeps any text one literal word", () => {
    for (const s of ["DEMO", "it's fine", "'; echo out; '", "$(echo a) `echo b` $HOME !! \\", "--reason x", "two\nlines", "\"double\" * ? ~", "'"]) expect(wordOf(quote(s))).toBe(s);
  });
  it("lets no control character reach the terminal", () => {
    expect(quote("a\u001b[201~b\u0007\tc\r\nd")).toBe("'a [201~b  c\nd'");
  });
});

describe("itemCommand", () => {
  it("writes the operator's verbs", () => {
    expect(itemCommand.approve("DEMO-8")).toBe("ultron item approve DEMO-8");
    expect(itemCommand.unblock("DEMO-8", " DEMO ")).toBe("ultron item unblock DEMO-8 --answer 'DEMO'");
    expect(itemCommand.unblock("DEMO-8", " ")).toBe("ultron item unblock DEMO-8");
    expect(itemCommand.priority("DEMO-8", 0)).toBe("ultron item set DEMO-8 --priority 0");
    expect(itemCommand.drop("DEMO-8", "it's old")).toBe("ultron item drop DEMO-8 --reason 'it'\\''s old'");
    expect(itemCommand.drop("DEMO-8", "")).toBe("ultron item drop DEMO-8");
  });
  it("writes nothing for an id the brain would refuse", () => {
    for (const id of ["DEMO-8; id", "$(id)", "demo-8", "DEMO-8\nid", ""]) expect(itemCommand.approve(id)).toBeNull();
  });
});

describe("laneCommand", () => {
  it("writes the lane's verbs, and nothing for a name the CLI would refuse", () => {
    expect(laneCommand.approve("DEMO-8")).toBe("ultron lane approve DEMO-8 --for 72h");
    expect(laneCommand.revoke("DEMO-8")).toBe("ultron lane revoke DEMO-8");
    expect(laneCommand.stop("demo-app")).toBe("ultron lane stop demo-app");
    for (const bad of ["demo-8", "DEMO-8; id", "$(id)", ""]) expect([laneCommand.approve(bad), laneCommand.revoke(bad)]).toEqual([null, null]);
    for (const bad of ["Demo-App", "_other", "a; id", "--all", ""]) expect(laneCommand.stop(bad)).toBeNull();
  });
});
