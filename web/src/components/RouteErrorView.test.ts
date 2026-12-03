import { expect, test, vi } from "vite-plus/test";
import { errorReport } from "./RouteErrorView";

test("error report has build, path without query, and the cause chain", () => {
  vi.stubGlobal("location", { pathname: "/sites/abc", search: "?token=secret" });
  const root = new Error("socket closed");
  const err = new Error("render failed", { cause: root });
  const report = errorReport(err);
  expect(report).toMatch(/^Build: \S+/);
  expect(report).toContain("Path: /sites/abc\n");
  expect(report).not.toContain("secret");
  expect(report).toContain("render failed");
  expect(report).toContain("Caused by: Error: socket closed");
  vi.unstubAllGlobals();
});

test("error report accepts non-Error values", () => {
  vi.stubGlobal("location", { pathname: "/", search: "" });
  expect(errorReport("boom")).toContain("\nboom");
  vi.unstubAllGlobals();
});
