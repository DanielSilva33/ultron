import { useCallback, useSyncExternalStore } from "react";
import { ApiError } from "../api/adapter";

// What he is writing, by subject. It outlives the panel it was typed in, and only the memory of this tab holds it: a
// text the brain refuses as a secret must not be left on a disk.

export interface Draft {
  text: string;
  /** Answers: the question it was written for. */
  to?: number;
  /** Ideas: the project he chose. */
  project?: string;
  sending: boolean;
  /** Why the last send was not confirmed. */
  error: Error | null;
}

const EMPTY: Draft = { text: "", sending: false, error: null };
const kept = new Map<string, Draft>();
const listeners = new Set<() => void>();
const tell = () => listeners.forEach((l) => l());
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

export const draftOf = (key: string): Draft => kept.get(key) ?? EMPTY;
export function setDraft(key: string, patch: Partial<Draft>): void {
  kept.set(key, { ...draftOf(key), ...patch });
  tell();
}
export function dropDraft(key: string): void {
  if (kept.delete(key)) tell();
}
export function clearDrafts(): void {
  kept.clear();
  tell();
}
export const useDraft = (key: string): Draft => useSyncExternalStore(subscribe, useCallback(() => draftOf(key), [key]));

/** Sends a draft, one at a time. The draft goes only once the brain confirmed it; null means that it did not. */
export async function sendDraft<T>(key: string, send: () => Promise<T>): Promise<T | null> {
  if (draftOf(key).sending) return null;
  setDraft(key, { sending: true, error: null });
  try {
    const got = await send();
    dropDraft(key);
    return got;
  } catch (e) {
    setDraft(key, { sending: false, error: e instanceof Error ? e : new Error(String(e)) });
    return null;
  }
}

/** The brain may hold a text whose confirmation did not reach the page. */
export const unsure = (e: Error): boolean => !(e instanceof ApiError) || e.status >= 500;
export const notOwner = (e: Error | null): boolean => e instanceof ApiError && (e.status === 401 || e.status === 403);

/** The longest answer or idea the brain takes. */
export const MAX_TEXT = 4000;
export const tooLong = (text: string): string | null => {
  const n = [...text.trim()].length;
  return n > MAX_TEXT ? `Too long: ${n} of ${MAX_TEXT} characters.` : null;
};

/** Why a text was not sent, in words. `again` is what to do when it may have arrived. */
export function refusalWords(e: Error, again: string): string {
  if (unsure(e)) return `Ultron did not confirm it, so it may not have arrived. ${again}`;
  if (notOwner(e)) return "Not sent: Ultron does not know this browser as yours. Your text is still here.";
  switch ((e as ApiError).code) {
    case "secret_detected": return "Not sent: it looks like it holds a password or a key. Take that out and send it again.";
    case "stale_question": return "Not sent: the question changed. Your text is still here.";
    default: return `Not sent: ${e.message}. Your text is still here.`;
  }
}
