import { Database, Package } from "lucide-react";
import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import type { LibraryInstall, LibraryParam } from "@/api/gen";
import {
  appIcon,
  configureBody,
  formatMemory,
  installTone,
  paramDefault,
  paramValues,
  slugify,
} from "./library";

const param = (p: Partial<LibraryParam>) => ({ name: "p", type: "string", ...p }) as LibraryParam;
const install = (i: Partial<LibraryInstall>) => i as LibraryInstall;

test("appIcon falls back to the package icon", () => {
  expect(appIcon("database")).toBe(Database);
  expect(appIcon("nope")).toBe(Package);
  expect(appIcon()).toBe(Package);
});

test("formatMemory rounds gigabytes", () => {
  expect(formatMemory()).toBe("");
  expect(formatMemory(512)).toBe("512 MB");
  expect(formatMemory(1024)).toBe("1 GB");
  expect(formatMemory(1536)).toBe("1.5 GB");
});

test("installTone orders busy, failed, warning, ok", () => {
  expect(installTone(install({ status: "upgrading", error: "x" }))).toBe("busy");
  expect(installTone(install({ status: "failed", error: "x" }))).toBe("err");
  expect(installTone(install({ status: "installed", error: "x" }))).toBe("warn");
  expect(installTone(install({ status: "installed" }))).toBe("ok");
});

test("paramDefault gives each type its form value", () => {
  expect(paramDefault(param({ type: "boolean", default: "true" }))).toBe(true);
  expect(paramDefault(param({ type: "boolean", default: true }))).toBe(true);
  expect(paramDefault(param({ type: "boolean" }))).toBe(false);
  expect(paramDefault(param({ default: 5 }))).toBe("5");
  expect(paramDefault(param({ default: null }))).toBe("");
  expect(paramDefault(param({}))).toBe("");
});

test("paramValues drops only unset values and blank secrets", () => {
  const params = [
    param({ name: "a" }),
    param({ name: "s", secret: true }),
    param({ name: "b", type: "boolean" }),
    param({ name: "missing" }),
  ];
  expect(paramValues(params, { a: "", s: "", b: false })).toEqual({ a: "", b: false });
  expect(paramValues(params, { a: "x", s: "y", b: true })).toEqual({ a: "x", s: "y", b: true });
});

test("defaults pass through the form unchanged", async () => {
  await fc.assert(
    fc.property(
      fc.uniqueArray(
        fc.record({
          name: fc.stringMatching(/^[a-z]{1,6}$/),
          type: fc.constantFrom("string", "boolean"),
          flag: fc.boolean(),
          text: fc.string({ maxLength: 6 }),
        }),
        { selector: (p) => p.name, maxLength: 5 },
      ),
      (list) => {
        const params = list.map((p) =>
          param({ name: p.name, type: p.type, default: p.type === "boolean" ? p.flag : p.text }),
        );
        const form = Object.fromEntries(params.map((p) => [p.name, paramDefault(p)]));
        expect(paramValues(params, form)).toEqual(
          Object.fromEntries(params.map((p) => [p.name, p.default])),
        );
      },
    ),
  );
});

test("slugify yields a valid slug or nothing", async () => {
  expect(slugify("My App 2!")).toBe("my-app-2");
  expect(slugify("---")).toBe("");
  expect(slugify(`${"a".repeat(39)}-b`)).toBe("a".repeat(39));
  await fc.assert(
    fc.property(fc.string({ maxLength: 60 }), (s) => {
      expect(slugify(s)).toMatch(/^$|^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$/);
    }),
  );
});

test("configure body sends only what changed through edits", () => {
  const a = install({
    domain: "wiki.example.com",
    pg_pooled: true,
    params: { TITLE: "Wiki" },
    schema: [param({ name: "TITLE" }), param({ name: "KEY", secret: true })],
  });
  const vals = { TITLE: "Wiki", KEY: "" };
  expect(configureBody(a, vals, "wiki.example.com", true)).toEqual({ params: {} });
  expect(configureBody(a, vals, "wiki.example.com", false)).toEqual({ params: {}, pooled: false });
  expect(configureBody(a, vals, "wiki.example.com", true)).toEqual({ params: {} });
  expect(configureBody(a, { ...vals, KEY: "s" }, " wiki.example.com ", true)).toEqual({
    params: { KEY: "s" },
  });
  expect(configureBody({ ...a, pg_pooled: undefined }, vals, "", true)).toEqual({
    params: {},
    domain: "",
    pooled: true,
  });
  expect(configureBody({ ...a, pg_pooled: undefined }, vals, "", false).pooled).toBeUndefined();
});
