import { ApiError } from "../api/adapter";

/** "stream subscriber limit reached [too_many_streams · HTTP 503 · req abc]": the brain's code and message, verbatim. */
export function errorText(e: Error | null | undefined): string {
  if (!e) return "Unknown error.";
  if (!(e instanceof ApiError)) return e.message || "Unknown error.";
  const tags = [e.code, `HTTP ${e.status}`, e.requestId && `req ${e.requestId}`].filter(Boolean).join(" · ");
  return `${e.message} [${tags}]`;
}
