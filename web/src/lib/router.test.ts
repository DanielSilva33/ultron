import { describe, expect, it } from "vitest";
import { href, parseRoute } from "./router";

describe("parseRoute", () => {
  it("maps known paths", () => {
    expect(parseRoute("")).toEqual({ name: "overview" });
    expect(parseRoute("#/")).toEqual({ name: "overview" });
    expect(parseRoute("#/runs")).toEqual({ name: "runs" });
    expect(parseRoute("#/kanban")).toEqual({ name: "kanban", project: null });
    expect(parseRoute(href.board("demo-app"))).toEqual({ name: "kanban", project: "demo-app" });
    expect(parseRoute(href.item("demo-app", "APP-7"))).toEqual({ name: "kanban", project: "demo-app", item: "APP-7" });
    expect(parseRoute(href.item("all", "ULT-UI-K1b"))).toEqual({ name: "kanban", project: "all", item: "ULT-UI-K1b" });
    expect(parseRoute(href.ultron)).toEqual({ name: "ultron" });
    expect(parseRoute(href.project("demo-bot"))).toEqual({ name: "project", slug: "demo-bot" });
  });
  it("round-trips encoded slugs and rejects junk", () => {
    expect(parseRoute(href.project("a b"))).toEqual({ name: "project", slug: "a b" });
    expect(parseRoute("#/projects/%E0%A4%A")).toMatchObject({ name: "not_found" });
    expect(parseRoute(href.board("a b"))).toEqual({ name: "kanban", project: "a b" });
    expect(parseRoute("#/kanban/%E0%A4%A")).toMatchObject({ name: "not_found" });
    expect(parseRoute("#/kanban/a/b")).toMatchObject({ name: "not_found" });
    expect(parseRoute("#/projects/a/APP-7")).toMatchObject({ name: "not_found" });
    expect(parseRoute("#/kanban/a/APP-7/x")).toMatchObject({ name: "not_found" });
    expect(parseRoute("#/nope")).toEqual({ name: "not_found", path: "/nope" });
  });
});
