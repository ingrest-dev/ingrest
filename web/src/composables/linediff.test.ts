import * as fc from "fast-check";
import { expect, test } from "vite-plus/test";
import { lineMarks } from "./linediff";

const entries = (m: Map<number, string>) => [...m].sort((a, b) => a[0] - b[0]);

test("equal text has no marks", () => {
  expect(lineMarks("a\nb", "a\nb").size).toBe(0);
});

test("added lines are +", () => {
  expect(entries(lineMarks("a\nc", "a\nb\nc"))).toEqual([[2, "+"]]);
  expect(entries(lineMarks("a", "a\nb\nc"))).toEqual([
    [2, "+"],
    [3, "+"],
  ]);
});

test("changed lines are ~", () => {
  expect(entries(lineMarks("a\nb\nc", "a\nB\nc"))).toEqual([[2, "~"]]);
});

test("a deletion marks the line after the gap", () => {
  expect(entries(lineMarks("a\nb\nc", "a\nc"))).toEqual([[2, "-"]]);
});

test("a deletion at the end marks the last line", () => {
  expect(entries(lineMarks("a\nb", "a"))).toEqual([[1, "-"]]);
});

test("separate hunks get separate marks", () => {
  expect(entries(lineMarks("a\nb\nc\nd\ne", "a\nx\nc\nd\ne\nf"))).toEqual([
    [2, "~"],
    [6, "+"],
  ]);
});

test("a huge rewrite falls back to changed lines", () => {
  const base = Array.from({ length: 2100 }, (_, i) => `a${i}`).join("\n");
  const text = Array.from({ length: 2100 }, (_, i) => `b${i}`).join("\n");
  const marks = lineMarks(`keep\n${base}\nend`, `keep\n${text}\nend`);
  expect(marks.size).toBe(2100);
  expect(marks.get(1)).toBeUndefined();
  expect(marks.get(2)).toBe("~");
  expect(marks.get(2102)).toBeUndefined();
});

const lines = fc.array(fc.constantFrom("a", "b", "c", "d", ""), { minLength: 1, maxLength: 12 });

test("marks point at existing lines and only unmarked lines come from the base", async () => {
  await fc.assert(
    fc.property(lines, lines, (a, b) => {
      const marks = lineMarks(a.join("\n"), b.join("\n"));
      if (a.join("\n") === b.join("\n")) expect(marks.size).toBe(0);
      else expect(marks.size).toBeGreaterThan(0);
      const pool = [...a];
      b.forEach((line, i) => {
        const mark = marks.get(i + 1);
        if (mark === "+" || mark === "~") return;
        const at = pool.indexOf(line);
        expect(at).toBeGreaterThanOrEqual(0);
        pool.splice(at, 1);
      });
      for (const n of marks.keys()) {
        expect(n).toBeGreaterThanOrEqual(1);
        expect(n).toBeLessThanOrEqual(b.length);
      }
    }),
  );
});

test("an append marks exactly the new lines", async () => {
  await fc.assert(
    fc.property(
      lines,
      fc.array(fc.constantFrom("x", "y"), { minLength: 1, maxLength: 4 }),
      (a, t) => {
        const marks = lineMarks(a.join("\n"), [...a, ...t].join("\n"));
        expect(entries(marks).map(([n]) => n)).toEqual(t.map((_, i) => a.length + i + 1));
        expect([...marks.values()].every((m) => m === "+")).toBe(true);
      },
    ),
  );
});
