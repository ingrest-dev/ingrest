import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import { mergeServer, sectionDirty } from "./sections";

type Form = { a: string[]; b: number; c: { on: boolean } };

const blank = (): Form => ({ a: [], b: 0, c: { on: false } });

test("server updates keep edited sections and refresh untouched ones", () => {
  const first: Form = { a: ["x"], b: 1, c: { on: true } };
  let form = mergeServer(blank(), first, undefined);
  expect(form).toEqual(first);
  expect(sectionDirty(form, first, ["a", "b", "c"])).toBe(false);

  form = { ...form, a: ["x", "y"] };
  expect(sectionDirty(form, first, ["a"])).toBe(true);
  expect(sectionDirty(form, first, ["b", "c"])).toBe(false);

  const second: Form = { a: ["z"], b: 2, c: { on: false } };
  form = mergeServer(form, second, first);
  expect(form).toEqual({ a: ["x", "y"], b: 2, c: { on: false } });
  expect(sectionDirty(form, second, ["b", "c"])).toBe(false);

  form = { ...form, a: second.a };
  expect(sectionDirty(form, second, ["a"])).toBe(false);
});

test("a merged form never shares objects with the server", async () => {
  await fc.assert(
    fc.property(fc.array(fc.string()), fc.integer(), fc.boolean(), (a, b, on) => {
      const server: Form = { a, b, c: { on } };
      const form = mergeServer(blank(), server, undefined);
      expect(form).toEqual(server);
      expect(form.a).not.toBe(server.a);
      expect(form.c).not.toBe(server.c);
    }),
  );
});

test("no server means nothing is dirty", () => {
  expect(sectionDirty(blank(), undefined, ["a", "b", "c"])).toBe(false);
});

type Optional = { engine?: "trivy" | "osv"; on: boolean };

test("an optional field that is missing or undefined survives every step", () => {
  const blank = (): Optional => ({ on: false });
  const steps: Optional[] = [
    { engine: undefined, on: true },
    { engine: "trivy", on: true },
    { engine: undefined, on: false },
    { on: true },
    { engine: "osv", on: true },
  ];
  let prev: Optional | undefined;
  let form = blank();
  for (const server of steps) {
    form = mergeServer(form, server, prev);
    expect(form.engine).toBe(server.engine);
    expect(form.on).toBe(server.on);
    expect(sectionDirty(form, server, ["engine", "on"])).toBe(false);
    form = { ...form, on: !form.on };
    expect(sectionDirty(form, server, ["on"])).toBe(true);
    expect(sectionDirty(form, server, ["engine"])).toBe(false);
    form = { ...form, on: server.on };
    prev = server;
  }
});
