// Incremental text/event-stream parser (WHATWG HTML §9.2.6, minus the
// dispatch-on-empty-data quirk). EventSource cannot send an Authorization
// header, and the brain refuses query-string tokens, so the stream is read
// with fetch and parsed here.

export interface SseMessage {
  event: string;
  data: string;
  id: string | null;
  retry: number | null;
}

export class SseParser {
  private buf = "";
  private data: string[] = [];
  private event = "";
  private id: string | null = null;
  private retry: number | null = null;
  lastEventId: string | null = null;
  /** Reconnection time from the last valid "retry:" field; applies at once, even in a data-less frame. */
  retryMs: number | null = null;

  feed(chunk: string): SseMessage[] {
    this.buf += chunk;
    const out: SseMessage[] = [];
    let nl: number;
    while ((nl = this.nextBreak()) !== -1) {
      const line = this.buf.slice(0, nl);
      const skip = this.buf[nl] === "\r" && this.buf[nl + 1] === "\n" ? 2 : 1;
      this.buf = this.buf.slice(nl + skip);
      const msg = this.line(line);
      if (msg) out.push(msg);
    }
    return out;
  }

  private nextBreak(): number {
    for (let i = 0; i < this.buf.length; i++) {
      const c = this.buf[i];
      if (c === "\n") return i;
      // A lone trailing \r may be the first half of \r\n: wait for more.
      if (c === "\r") return i + 1 < this.buf.length ? i : -1;
    }
    return -1;
  }

  private line(line: string): SseMessage | null {
    if (line === "") return this.dispatch();
    if (line.startsWith(":")) return null;
    const colon = line.indexOf(":");
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? "" : line.slice(colon + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    switch (field) {
      case "data":
        this.data.push(value);
        break;
      case "event":
        this.event = value;
        break;
      case "id":
        if (!value.includes("\0")) this.id = value;
        break;
      case "retry":
        if (/^\d+$/.test(value)) this.retry = this.retryMs = Number(value);
        break;
    }
    return null;
  }

  private dispatch(): SseMessage | null {
    if (this.id !== null) this.lastEventId = this.id;
    if (this.data.length === 0) {
      this.event = "";
      return null;
    }
    const msg: SseMessage = { event: this.event || "message", data: this.data.join("\n"), id: this.id, retry: this.retry };
    this.data = [];
    this.event = "";
    this.id = null;
    this.retry = null;
    return msg;
  }
}
