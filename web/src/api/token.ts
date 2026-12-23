/** Whose token a request carries. */
export type TokenKind = "agent" | "owner";

export interface TokenStore {
  get(): string | null;
  set(token: string): void;
  clear(): void;
}

const store = (key: string, storage: Storage | undefined): TokenStore => ({
  get: () => storage?.getItem(key) ?? null,
  set: (t) => storage?.setItem(key, t.trim()),
  clear: () => storage?.removeItem(key),
});

/** The agent token only reads. It is gone when the tab closes. */
export const sessionTokenStore = (storage: Storage | undefined = globalThis.sessionStorage) => store("ultron.token", storage);
/** What makes this browser the owner's, in every tab. No page of another port can read it. */
export const ownerTokenStore = (storage: Storage | undefined = globalThis.localStorage) => store("ultron.owner", storage);

/** Rejects empty input and anything that could not be a header value. */
export function validToken(raw: string): boolean {
  const t = raw.trim();
  return t.length >= 16 && t.length <= 512 && /^[\x21-\x7e]+$/.test(t);
}
