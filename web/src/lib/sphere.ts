import { LIMIT_AMBER, formatPct, meterLevel } from "./format";
import { FIVE_HOUR, SEVEN_DAY, windowName } from "./limits";

// The sphere's state is a pure function of what the brain reports. One state at a time, by urgency.

export type SphereName = "connecting" | "offline" | "held" | "limit" | "waiting" | "working" | "idle";
export type SphereTone = "calm" | "amber" | "red" | "dim";
export type VoiceMode = "listening" | "thinking" | "speaking";

/** Live runs past this add no more energy, and no more runners on the orbits. */
export const RUN_CAP = 6;

export interface SphereInput {
  /** False when the brain cannot be reached, null until it answers for the first time. */
  reachable: boolean | null;
  /** The brain has sent its state at least once. */
  answered: boolean;
  /** Agents stopped by the person. No route serves this yet, so the live build passes null. */
  hold: "paused" | "halted" | null;
  /** Live runs that are not idle. */
  running: number;
  /** Items only the person can move; null when the board cannot say. */
  waiting: number | null;
  /** Window utilization as a 0..1 ratio; null with no current sample. */
  fiveHour: number | null;
  sevenDay: number | null;
}

export interface SphereState {
  name: SphereName;
  tone: SphereTone;
  /** 0..1, from the live runs. Zero while held or offline. */
  energy: number;
  /** Bright points on the orbits, one per live run up to the cap. */
  runners: number;
  /** 0..1 across the amber band of the limit bars: 0 where it starts, 1 at a spent window. */
  heat: number;
  /** The state in words: colour is never the only signal. */
  label: string;
  detail: string;
}

const agents = (n: number) => `${n} ${n === 1 ? "agent" : "agents"} running.`;

/** Windows inside the amber or red band of their limit bar, fullest first. */
function nearLimits(i: SphereInput): { minutes: number; used: number }[] {
  return [{ minutes: FIVE_HOUR, used: i.fiveHour }, { minutes: SEVEN_DAY, used: i.sevenDay }]
    .flatMap((w) => (w.used !== null && meterLevel(w.used) !== "nominal" ? [{ minutes: w.minutes, used: w.used }] : []))
    .sort((a, b) => b.used - a.used);
}

export function sphereState(i: SphereInput): SphereState {
  const base = { energy: 0, runners: 0, heat: 0 };
  if (i.reachable === null) return { ...base, name: "connecting", tone: "dim", label: "Connecting", detail: "The brain has not answered yet." };
  if (!i.reachable) return { ...base, name: "offline", tone: "dim", label: "Offline", detail: `The brain does not answer. ${i.answered ? "This is the last state it sent." : "It has not sent any state yet."}` };
  if (i.hold === "halted") return { ...base, name: "held", tone: "red", label: "Halted", detail: "Every agent is halted until you clear it." };
  if (i.hold === "paused") return { ...base, name: "held", tone: "red", label: "Paused", detail: "Agents are paused until you resume them." };

  const running = Math.max(0, Math.floor(i.running));
  const runners = Math.min(running, RUN_CAP);
  const live = { energy: runners / RUN_CAP, runners };
  const work = `${running > 0 ? agents(running) : "No agent is running."}${i.waiting === null ? " What waits on you is not known." : ""}`;
  const near = nearLimits(i);
  if (near[0]) {
    const heat = Math.min(1, Math.max(0, (near[0].used - LIMIT_AMBER) / (1 - LIMIT_AMBER)));
    const words = near.map((w) => `${windowName(w.minutes)} limit ${formatPct(w.used)} used`).join(", ");
    return { ...live, heat, name: "limit", tone: "amber", label: "Limit near", detail: `${words[0]?.toUpperCase()}${words.slice(1)}. ${work}` };
  }
  if (i.waiting) {
    return { ...live, heat: 0, name: "waiting", tone: "calm", label: "Waiting on you", detail: `${i.waiting} ${i.waiting === 1 ? "item needs" : "items need"} you. ${work}` };
  }
  if (running > 0) return { ...live, heat: 0, name: "working", tone: "calm", label: "Working", detail: work };
  return { ...base, name: "idle", tone: "calm", label: "Idle", detail: work };
}

const VOICE: Record<VoiceMode, string> = { listening: "Listening", thinking: "Thinking", speaking: "Speaking" };

/** What the sphere is called on screen: the voice mode while one is on, else the state. */
export function sphereLabel(s: SphereState, voice: VoiceMode | null): string {
  return voice && s.name !== "offline" && s.name !== "connecting" ? VOICE[voice] : s.label;
}
