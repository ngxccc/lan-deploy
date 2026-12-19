import { describe, expect, test } from "bun:test";
import { buildRoutePath, parseRoute } from "./router";

describe("webui/lib/router", () => {
  test("parses canonical routes accurately", () => {
    expect(parseRoute("/")).toEqual({
      route: { section: "overview", subtab: "" },
      canonical: true,
    });
    expect(parseRoute("/pxe/config")).toEqual({
      route: { section: "pxe", subtab: "config" },
      canonical: true,
    });
    expect(parseRoute("/windows/lanscan")).toEqual({
      route: { section: "windows", subtab: "lanscan" },
      canonical: true,
    });
    expect(parseRoute("/system/logs")).toEqual({
      route: { section: "system", subtab: "logs" },
      canonical: true,
    });
  });

  test("normalizes section-only and invalid subtab paths to section default", () => {
    expect(parseRoute("/pxe")).toEqual({
      route: { section: "pxe", subtab: "queue" },
      canonical: false,
    });
    expect(parseRoute("/system/unknown-tab")).toEqual({
      route: { section: "system", subtab: "network" },
      canonical: false,
    });
    expect(parseRoute("/windows/")).toEqual({
      route: { section: "windows", subtab: "online" },
      canonical: false,
    });
  });

  test("falls back unknown sections to overview", () => {
    expect(parseRoute("/does-not-exist/foo")).toEqual({
      route: { section: "overview", subtab: "" },
      canonical: false,
    });
  });

  test("buildRoutePath builds clean canonical URLs", () => {
    expect(buildRoutePath("overview")).toBe("/");
    expect(buildRoutePath("pxe")).toBe("/pxe/queue");
    expect(buildRoutePath("pxe", "postinstall")).toBe("/pxe/postinstall");
    expect(buildRoutePath("system", "invalid")).toBe("/system/network");
  });
});
