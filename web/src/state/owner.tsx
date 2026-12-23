import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from "react";
import { ApiError, type UltronAdapter } from "../api/adapter";
import type { OwnerSession } from "../api/types";
import { usePolled } from "../lib/usePolled";

interface OwnerCtx {
  /** Whether this browser may answer; null until the brain said so. */
  owner: boolean | null;
  /** Asks again now. */
  check: () => void;
}

const Ctx = createContext<OwnerCtx | null>(null);
// `ultron board open` opens another tab: this one finds out by itself.
const REFRESH_MS = 10_000;

/** A brain that refuses the question, or does not know it, has no owner here. One that is away says nothing. */
export async function askOwner(adapter: UltronAdapter, signal?: AbortSignal): Promise<OwnerSession> {
  try {
    return await adapter.ownerSession(signal);
  } catch (e) {
    if (e instanceof ApiError && e.status < 500 && e.status !== 429) return { owner: false };
    throw e;
  }
}

export function OwnerProvider({ adapter, children }: { adapter: UltronAdapter; children: ReactNode }) {
  const [asked, setAsked] = useState(0);
  const { data } = usePolled((s) => askOwner(adapter, s), REFRESH_MS, [adapter, asked]);
  const check = useCallback(() => setAsked((n) => n + 1), []);
  const owner = data ? data.owner : null;
  const value = useMemo(() => ({ owner, check }), [owner, check]);
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

export function useOwner(): OwnerCtx {
  const v = useContext(Ctx);
  if (!v) throw new Error("useOwner outside OwnerProvider");
  return v;
}
