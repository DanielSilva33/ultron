import type { BoardPage, ItemDetail } from "./board";
import type { AgentRun, Limits, OwnerSession, Project, ProjectDetail, RunFilter, RunPage, StreamEvent } from "./types";

// The UI talks only to this interface; http.ts and mock.ts implement it.
export interface UltronAdapter {
  readonly kind: "http" | "mock";
  listProjects(signal?: AbortSignal): Promise<Project[]>;
  getProject(slug: string, signal?: AbortSignal): Promise<ProjectDetail>;
  /** One page, newest first; `next` feeds `filter.cursor` for the following page. */
  listRuns(filter?: RunFilter, signal?: AbortSignal): Promise<RunPage>;
  getRun(id: string, signal?: AbortSignal): Promise<AgentRun>;
  getLimits(signal?: AbortSignal): Promise<Limits>;
  /** One project's items, or every project's with "all". */
  getBoard(project: string, signal?: AbortSignal): Promise<BoardPage>;
  /** One item with its spec and its journal. */
  getItem(id: string, signal?: AbortSignal): Promise<ItemDetail>;
  /** Whether this browser is the owner's. */
  ownerSession(signal?: AbortSignal): Promise<OwnerSession>;
  /** Trades the one-use code of `ultron board open` for the owner's token, and keeps that in this browser. */
  openOwner(code: string): Promise<void>;
  /** Ends this browser's owner session. */
  closeOwner(): Promise<void>;
  /** Answers the question of the journal line `question`; gives back the item as it then is. Owner only. */
  answerItem(id: string, answer: string, question: number): Promise<ItemDetail>;
  /** Files an idea; gives back its item. Owner only. */
  sendIdea(project: string, text: string): Promise<ItemDetail>;
  /** Opens the live stream; returns a function that closes it. */
  subscribe(onEvent: (e: StreamEvent) => void, onState?: (s: StreamState) => void): () => void;
}

export type StreamState = "connecting" | "open" | "retrying" | "busy" | "closed";

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly requestId?: string;
  constructor(status: number, code: string, message: string, requestId?: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.requestId = requestId;
  }
}
