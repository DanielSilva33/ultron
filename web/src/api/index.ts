import type { UltronAdapter } from "./adapter";
import { createHttpAdapter } from "./http";
import { createMockAdapter } from "./mock";
import { ownerTokenStore, sessionTokenStore, type TokenKind } from "./token";

export const tokens = sessionTokenStore();
const owner = ownerTokenStore();
/** Whether this page has anything to read with. */
export const signedIn = (): boolean => isMock || tokens.get() !== null || owner.get() !== null;
export const isMock = import.meta.env.VITE_ULTRON_MOCK === "1";

export function createAdapter(onUnauthorized: (by: TokenKind) => void): UltronAdapter {
  return isMock ? createMockAdapter({ latencyMs: 220 }) : createHttpAdapter({ tokens, owner, onUnauthorized });
}
