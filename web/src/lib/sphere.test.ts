import { describe, expect, it } from "vitest";
import { LIMIT_AMBER, meterLevel } from "./format";
import { RUN_CAP, sphereLabel, sphereState, type SphereInput } from "./sphere";

const calm: SphereInput = { reachable: true, answered: true, hold: null, running: 0, waiting: 0, fiveHour: 0.3, sevenDay: 0.4 };
const of = (over: Partial<SphereInput>) => sphereState({ ...calm, ...over });

describe("sphereState", () => {
  // input, name, tone, label, detail
  const table: [string, Partial<SphereInput>, string, string, string, string][] = [
    ["nothing runs", {}, "idle", "calm", "Idle", "No agent is running."],
    ["no limit sample is not a limit", { fiveHour: null, sevenDay: null }, "idle", "calm", "Idle", "No agent is running."],
    ["one agent", { running: 1 }, "working", "calm", "Working", "1 agent running."],
    ["an item waits", { waiting: 1 }, "waiting", "calm", "Waiting on you", "1 item needs you. No agent is running."],
    ["waiting outranks working", { waiting: 2, running: 3 }, "waiting", "calm", "Waiting on you", "2 items need you. 3 agents running."],
    ["5h in the amber band", { fiveHour: 0.88, running: 2 }, "limit", "amber", "Limit near", "5-hour limit 88% used. 2 agents running."],
    ["7d in the amber band is amber too", { sevenDay: 0.8 }, "limit", "amber", "Limit near", "7-day limit 80% used. No agent is running."],
    ["a red bar is still amber on the sphere", { fiveHour: 0.97 }, "limit", "amber", "Limit near", "5-hour limit 97% used. No agent is running."],
    ["both windows, fullest first", { fiveHour: 0.82, sevenDay: 0.91 }, "limit", "amber", "Limit near", "7-day limit 91% used, 5-hour limit 82% used. No agent is running."],
    ["a limit outranks waiting", { fiveHour: 0.85, waiting: 4 }, "limit", "amber", "Limit near", "5-hour limit 85% used. No agent is running."],
    ["paused", { hold: "paused", running: 3, fiveHour: 0.99 }, "held", "red", "Paused", "Agents are paused until you resume them."],
    ["halted outranks everything but offline", { hold: "halted", waiting: 2, fiveHour: 0.9 }, "held", "red", "Halted", "Every agent is halted until you clear it."],
    ["offline outranks a hold", { reachable: false, hold: "halted", running: 5 }, "offline", "dim", "Offline", "The brain does not answer. This is the last state it sent."],
    ["offline before any answer", { reachable: false, answered: false }, "offline", "dim", "Offline", "The brain does not answer. It has not sent any state yet."],
    ["a board that cannot say", { waiting: null, running: 1 }, "working", "calm", "Working", "1 agent running. What waits on you is not known."],
  ];
  it.each(table)("%s", (_, input, name, tone, label, detail) => {
    expect(of(input)).toMatchObject({ name, tone, label, detail });
  });

  it("turns amber exactly where the limit bar does, on either window", () => {
    for (const key of ["fiveHour", "sevenDay"] as const) {
      for (let p = 0; p <= 120; p++) {
        const bar = meterLevel(p / 100) !== "nominal";
        expect([key, p, of({ [key]: p / 100 }).tone]).toEqual([key, p, bar ? "amber" : "calm"]);
      }
    }
  });

  it("never goes red on a limit alone", () => {
    expect(of({ fiveHour: 1.4, sevenDay: 1.2 }).tone).toBe("amber");
  });

  it("grows energy with the live runs and caps it", () => {
    const e = [0, 1, 3, RUN_CAP, RUN_CAP + 9].map((n) => of({ running: n }));
    expect(e.map((s) => s.energy)).toEqual([0, 1 / RUN_CAP, 3 / RUN_CAP, 1, 1]);
    expect(e.map((s) => s.runners)).toEqual([0, 1, 3, RUN_CAP, RUN_CAP]);
    expect(e[4]?.detail).toBe(`${RUN_CAP + 9} agents running.`);
  });

  it("keeps the energy of the runs under a limit or a wait, and drops it when held or offline", () => {
    expect(of({ running: 3, fiveHour: 0.9 }).runners).toBe(3);
    expect(of({ running: 3, waiting: 1 }).energy).toBe(0.5);
    expect(of({ running: 3, hold: "paused" })).toMatchObject({ energy: 0, runners: 0 });
    expect(of({ running: 3, reachable: false })).toMatchObject({ energy: 0, runners: 0 });
  });

  it("heats from the start of the amber band to a spent window", () => {
    expect(of({ fiveHour: LIMIT_AMBER }).heat).toBe(0);
    expect(of({ fiveHour: 0.9 }).heat).toBeCloseTo(0.5);
    expect(of({ sevenDay: 1.3 }).heat).toBe(1);
    expect(of({ fiveHour: 0.5 }).heat).toBe(0);
  });
});

describe("sphereLabel", () => {
  it("names the voice mode while one is on, except offline", () => {
    expect(sphereLabel(of({ running: 1 }), null)).toBe("Working");
    expect(sphereLabel(of({ running: 1 }), "listening")).toBe("Listening");
    expect(sphereLabel(of({}), "thinking")).toBe("Thinking");
    expect(sphereLabel(of({}), "speaking")).toBe("Speaking");
    expect(sphereLabel(of({ reachable: false }), "speaking")).toBe("Offline");
  });
});
