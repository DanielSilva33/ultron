import { describe, expect, it } from "vitest";
import { toDetail } from "../api/board";
import type { BoardItemDetail } from "../api/types";
import { run } from "../test/fixtures";
import { authorOf, blockedBy, lineOf, openedByUltron, pieces, questionsOf, whyWords, workingOf } from "./story";

const detail = (over: Partial<BoardItemDetail> = {}) =>
  toDetail({ id: "APP-7", title: "T", project_slug: "demo-app", column: null, agent: null, tokens: 0, run_id: null, state: "backlog", ...over });
const ev = (seq: number, op: string, by: string, data: unknown = {}) => ({ seq, op, by, channel: "api", at: "2026-12-17T10:00:00Z", data });
const NOW = Date.parse("2026-12-17T10:00:00Z");
const say = (op: string, by: string, data: unknown = {}) => {
  const l = lineOf(detail({ events: [ev(1, op, by, data)] }).events[0]!, [run("r1", { agent: "backend-dev" })], NOW);
  return l.quote ? `${l.text} | ${l.quote}` : l.text;
};

describe("journal", () => {
  it("says every move in a sentence, with free text kept apart", () => {
    expect(say("propose", "agent")).toBe("Proposed by an agent.");
    expect(say("add", "operator")).toBe("Added by you.");
    expect(say("approve", "operator")).toBe("Approved by you.");
    expect(say("ready", "brain")).toBe("Put in the queue by Ultron: nothing was missing.");
    expect(say("claim", "agent", { holder: "r1" })).toBe("Claimed by backend-dev.");
    expect(say("claim", "agent", { holder: "someone" })).toBe("Claimed by an agent. | someone");
    expect(say("review", "brain", { head_sha: "0123456789abcdef" })).toBe("Sent to review by Ultron at 0123456.");
    expect(say("watch", "brain", { landed_sha: "0123456789abcdef" })).toBe("Merged as 0123456, and watched since by Ultron.");
    expect(say("block", "agent", { block_kind: "needs_input", reason: "Which?" })).toBe("Stopped by an agent with a question. | Which?");
    expect(say("block", "brain", { block_kind: "transient", reason: "502" })).toBe("Blocked by Ultron: transient. | 502");
    expect(say("unblock", "operator", { answer: "This" })).toBe("Answered by you. | This");
    expect(say("unblock", "brain")).toBe("Unblocked by Ultron.");
    expect(say("drop", "operator", { reason: "old" })).toBe("Dropped by you. | old");
    expect(say("set", "operator", { priority: 1, checks: ["check"], goal: "x", deps: [] })).toBe("Changed by you: goal; priority to P1; dependencies to none; checks to check.");
    expect(say("gate", "brain", null)).toBe("gate by Ultron."); // a verb this page does not know yet
  });

  it("has a sentence for each verb of the lane and the lease", () => {
    const until = new Date(2026, 11, 18, 14, 30);
    expect(say("grant", "operator", { lane_until: until.toISOString() })).toBe("Allowed by you until Fri 14:30: a session Ultron opens may work on it.");
    // An end already past names its date: "Fri" alone could be last Friday.
    expect(say("grant", "operator", { lane_until: new Date(2026, 11, 14, 14, 30).toISOString() })).toBe("Allowed by you until Mon 14 Dec 14:30: a session Ultron opens may work on it.");
    expect(say("revoke", "operator")).toBe("Ok taken back by you.");
    expect(say("renew", "brain", { lease_s: 7200 })).toBe("Claim kept by Ultron: it saw work on the task.");
    expect(say("expire", "brain", { lease_s: 7200 })).toBe("Claim ended by Ultron: no sign of work for 2 h. It counts as an attempt.");
    expect(say("expire", "brain", { lease_s: 7200, pause: "quota" })).toBe("Claim ended by Ultron: no sign of work for 2 h, with the usage limit reached. No attempt was counted.");
    expect(say("expire", "brain", { pause: "waiting" })).toBe("Claim ended by Ultron: no sign of work in time, while its session waited for a person. No attempt was counted.");
    // ItemOps of internal/domain/item.go: none may fall to the words of an unknown verb.
    for (const op of ["add", "propose", "approve", "ready", "claim", "review", "land", "watch", "done", "block", "unblock", "drop", "set", "git", "renew", "expire", "grant", "revoke"]) expect(say(op, "brain"), op).not.toBe(`${op} by Ultron.`);
  });

  it("names a session Ultron opened and its reviewer, and no name that only looks like one", () => {
    expect(say("claim", "agent", { holder: "lane-1a2b3c4d" })).toBe("Claimed by a session Ultron opened.");
    expect(say("claim", "agent", { holder: "review-1a2b3c4d" })).toBe("Claimed by its reviewer, a session Ultron opened.");
    expect(say("claim", "agent", { holder: "lane-1a2b3c4d-x" })).toBe("Claimed by an agent. | lane-1a2b3c4d-x");
    const land = { head_sha: "0123456789abcdef", review_run: "review-1a2b3c4d" };
    expect(say("land", "brain", { ...land, review_class: "edge" })).toBe("Cleared to merge by Ultron at 0123456: its reviewer approved it, under your ok.");
    expect(say("land", "brain", { ...land, review_run: "r1", review_class: "edge" })).toBe("Cleared to merge by Ultron at 0123456: a reviewer approved it, under your ok.");
    expect(say("land", "brain", { ...land, review_run: "r1" })).toBe("Cleared to merge by Ultron at 0123456.");
  });

  it("says a session Ultron opened holds it only while its claim is the last one, and the task runs", () => {
    const claims = (...holders: string[]) => holders.map((holder, i) => ev(i + 1, "claim", "agent", { holder }));
    const of = (state: string, ...holders: string[]) => openedByUltron(detail({ state, events: claims(...holders) }));
    expect([of("running", "r1", "lane-1a2b3c4d"), of("running", "lane-1a2b3c4d", "r1"), of("review", "lane-1a2b3c4d"), of("running")]).toEqual([true, false, false, false]);
    expect(whyWords(detail({ state: "running", events: claims("lane-1a2b3c4d") }), true)).toBe("A session Ultron opened is working on it now.");
  });

  it("names who blocked it: an author's block, or the brain's when the claim ran out at max attempts", () => {
    const block = ev(1, "block", "agent", { block_kind: "approval", reason: "r" });
    expect(blockedBy(detail({ state: "blocked", events: [block] }))).toBe("agent");
    expect(blockedBy(detail({ state: "blocked", events: [block, ev(2, "unblock", "operator"), ev(3, "claim", "agent", { holder: "r1" }), ev(4, "expire", "brain")] }))).toBe("brain");
    expect(blockedBy(detail({ state: "blocked", events: [ev(1, "propose", "agent")] }))).toBeNull();
  });

  it("pairs each question with its answer", () => {
    const q = (n: number, reason: string) => ev(n, "block", "agent", { block_kind: "needs_input", reason });
    const t = detail({ events: [q(1, "A?"), ev(2, "unblock", "operator", { answer: "a" }), q(3, "B?"), ev(4, "unblock", "operator"), ev(5, "block", "brain", { block_kind: "transient", reason: "502" }), ev(6, "unblock", "brain"), q(7, "C?")] });
    expect(questionsOf(t).map((x) => [x.text, x.answer?.text ?? null, x.open])).toEqual([["A?", "a", false], ["B?", null, false], ["C?", null, true]]);
  });

  it("names the last writer of each field, not the one who filed the task", () => {
    const t = detail({ origin_trust: "agent", events: [ev(1, "propose", "agent", { title: "T", goal: "g", accept: "a" }), ev(2, "set", "operator", { goal: "better" })] });
    expect([authorOf(t, "title"), authorOf(t, "goal"), authorOf(t, "accept")]).toEqual(["agent", "operator", "agent"]);
    expect(authorOf(detail({ origin_trust: "code" }), "title")).toBe("brain");
  });
});

describe("whyWords", () => {
  it("says what a task waits for", () => {
    const why = (over: Partial<BoardItemDetail>, working = false) => whyWords(detail(over), working);
    expect(why({ state: "proposed" })).toContain("your approval");
    expect(why({ body: { goal: "g" }, deps: ["APP-1"], waiting_on: ["APP-1"] })).toBe("It still needs an accept section, a check and a class. It waits for APP-1.");
    expect(why({ body: { goal: "g", accept: "a" }, checks: ["check"], class: "small" })).toBe("Nothing is missing. Ultron queues it by itself.");
    expect(why({ waiting_on: ["APP-1"], dropped_deps: ["APP-1"] })).toContain("APP-1, which was dropped");
    expect(why({ state: "running" })).toContain("none of its runs is at work now");
    expect(why({ state: "running" }, true)).toBe("An agent is working on it now.");
    expect(why({ state: "blocked", block: { kind: "needs_input", reason: "?", count: 2 } })).toBe("Stopped until you answer its question. This is block 2 in a row for the same reason.");
    expect(why({ state: "done", landed_sha: "0123456789" })).toBe("Done, merged as 0123456.");
    expect(why({ kind: "epic" })).toContain("never run");
  });
  it("says no run is at work only from a full and fresh answer", () => {
    const now = Date.parse("2026-12-17T10:00:00Z");
    const live = run("r1", { status: "running", last_seen: "2026-12-17T09:59:00Z" });
    const over = run("r2", { status: "done", ended_at: "2026-12-17T09:00:00Z" });
    const of = (runs: (typeof live)[] | null, error: Error | null = null, more = false) => workingOf({ data: runs && { runs, more }, error }, now);
    expect([of([live]), of([over]), of([{ ...live, status: "idle" }])]).toEqual([true, false, false]);
    expect([of(null), of(null, new Error("down")), of([over], new Error("down")), of([], null, true)]).toEqual(["loading", "failed", "failed", "cut"]);
    expect(of([live], new Error("down"), true)).toBe(true);
    const said = ([true, false, "loading", "failed", "cut"] as const).map((w) => whyWords(detail({ state: "running" }), w));
    expect(new Set(said).size).toBe(5);
    expect(said.filter((x) => x.includes("none of its runs"))).toEqual([said[1]]);
  });
  it("reads a dropped task, which no board shows", () => {
    expect(detail({ state: "dropped" })).toMatchObject({ state: "dropped", column: null });
  });
});

describe("pieces", () => {
  const links = (s: string) => pieces(s).flatMap((p) => p.href ?? []);
  it("links web addresses and nothing else, and loses no text", () => {
    const s = "See https://example.com/a?b=1, (http://example.com/c). javascript:alert(1) data:text/html,x file:///srv/a //evil.example";
    expect(links(s)).toEqual(["https://example.com/a?b=1", "http://example.com/c"]);
    expect(pieces(s).map((p) => p.text).join("")).toBe(s);
  });
  it("does not link an address that hides its host behind a user name, or a broken one", () => {
    expect(links("https://example.com@evil.example/ https:// http://[")).toEqual([]);
  });
});
