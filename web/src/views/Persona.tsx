import { useState } from "react";
import { useItems } from "../board/useItems";
import { LimitBar } from "../components/LimitBar";
import { Sphere } from "../components/Sphere";
import { boardNote, waitingCount } from "../lib/home";
import { useLimitsNow, useNow } from "../lib/hooks";
import { FIVE_HOUR, SEVEN_DAY, meterGauge, windowLabel, type WindowGauge } from "../lib/limits";
import { sphereLabel, sphereState, type SphereInput, type VoiceMode } from "../lib/sphere";
import { useSphereInput, useStale } from "../lib/useSphere";
import { useLive } from "../state/live";
import { Button, Card } from "../ui";
import "./Persona.css";

const REFRESH_MS = 5000;

// Mock build only: states the mock data does not reach, and the voice inputs nothing drives yet.
const calm = { reachable: true, answered: true, hold: null, running: 0, waiting: 0, fiveHour: 0.3, sevenDay: 0.4 } as const;
const DEMO: Record<string, SphereInput> = {
  idle: calm,
  working: { ...calm, running: 4 },
  waiting: { ...calm, running: 2, waiting: 2 },
  "limit near": { ...calm, running: 3, fiveHour: 0.88 },
  paused: { ...calm, hold: "paused", fiveHour: 0.96 },
  halted: { ...calm, hold: "halted" },
  offline: { ...calm, reachable: false },
};
const VOICES: VoiceMode[] = ["listening", "thinking", "speaking"];

/** Ultron's page: the sphere, large, and its state in words. */
export function Persona({ refreshMs = REFRESH_MS }: { refreshMs?: number }) {
  const { adapter, live } = useLive();
  const now = useNow(15_000);
  const limitsNow = useLimitsNow(live.limits);
  const board = useItems("all", refreshMs);
  const real = useSphereInput(waitingCount(board, now));
  const [demo, setDemo] = useState<string | null>(null);
  const [voice, setVoice] = useState<VoiceMode | null>(null);
  const [level, setLevel] = useState(60);
  const note = [useStale(), boardNote(board, now, "counted")].find(Boolean);
  const mock = adapter.kind === "mock";
  const input = (mock && demo && DEMO[demo]) || real;
  const state = sphereState(input);
  const gauge = (minutes: number, used: number | null): WindowGauge | null =>
    input === real ? meterGauge(live.limits, minutes, limitsNow)
      : { minutes, label: windowLabel(minutes), sampled_at: null, stale: false, reading: used === null ? null : { utilization: used, resets_at: null } };

  return (
    <div className="ds ultron">
      <h1>Ultron</h1>
      <section className="ultron-stage" aria-label="State">
        <div className="ultron-sphere">
          <Sphere state={state} voice={voice} level={voice ? level / 100 : 0} />
        </div>
        <p className="ultron-state" role="status" data-tone={state.tone}>{sphereLabel(state, voice)}</p>
        <p className="ultron-detail">{state.detail}</p>
        {input === real && note && <p className="ultron-detail">{note}</p>}
        <div className="ultron-limits" role="group" aria-label="Limits">
          <LimitBar minutes={FIVE_HOUR} gauge={gauge(FIVE_HOUR, input.fiveHour)} now={now} />
          <LimitBar minutes={SEVEN_DAY} gauge={gauge(SEVEN_DAY, input.sevenDay)} now={now} />
        </div>
      </section>
      {mock && (
        <Card className="ultron-demo" aria-label="Demo (mock build only)">
          <div className="ultron-demo-row" role="group" aria-label="State">
            <span className="ultron-demo-name">State</span>
            <Button size="sm" variant={demo === null ? "primary" : "ghost"} aria-pressed={demo === null} onClick={() => setDemo(null)}>data</Button>
            {Object.keys(DEMO).map((k) => (
              <Button key={k} size="sm" variant={demo === k ? "primary" : "ghost"} aria-pressed={demo === k} onClick={() => setDemo(k)}>{k}</Button>
            ))}
          </div>
          <div className="ultron-demo-row" role="group" aria-label="Voice">
            <span className="ultron-demo-name">Voice</span>
            <Button size="sm" variant={voice === null ? "primary" : "ghost"} aria-pressed={voice === null} onClick={() => setVoice(null)}>off</Button>
            {VOICES.map((v) => (
              <Button key={v} size="sm" variant={voice === v ? "primary" : "ghost"} aria-pressed={voice === v} onClick={() => setVoice(v)}>{v}</Button>
            ))}
            <label className="ultron-level">
              Level
              <input type="range" min={0} max={100} value={level} disabled={voice === null} onChange={(e) => setLevel(Number(e.target.value))} />
            </label>
          </div>
          <div className="ultron-demo-row ultron-sizes" role="group" aria-label="Sizes">
            <span className="ultron-demo-name">Sizes</span>
            <span className="ultron-size" data-px="48"><Sphere state={state} voice={voice} level={level / 100} still decorative /></span>
            <span className="ultron-size" data-px="160"><Sphere state={state} voice={voice} level={level / 100} still decorative /></span>
          </div>
        </Card>
      )}
    </div>
  );
}
