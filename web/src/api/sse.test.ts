import { describe, expect, it } from "vitest";
import { SseParser } from "./sse";

describe("SseParser", () => {
  it("parses frames split across chunks", () => {
    const p = new SseParser();
    expect(p.feed('id: 7\nevent: run\ndata: {"a"')).toEqual([]);
    const out = p.feed(':1}\n\n');
    expect(out).toEqual([{ event: "run", data: '{"a":1}', id: "7", retry: null }]);
    expect(p.lastEventId).toBe("7");
  });
  it("joins multi-line data, ignores comments, handles CRLF and a split CR", () => {
    const p = new SseParser();
    const out = p.feed(": keepalive\r\ndata: one\r\ndata:two\r");
    expect(out).toEqual([]);
    expect(p.feed("\n\r\n")).toEqual([{ event: "message", data: "one\ntwo", id: null, retry: null }]);
  });
  it("drops empty-data frames and keeps retry", () => {
    const p = new SseParser();
    expect(p.feed("event: x\n\nretry: 3000\ndata: y\n\n")).toEqual([{ event: "message", data: "y", id: null, retry: 3000 }]);
  });
});
