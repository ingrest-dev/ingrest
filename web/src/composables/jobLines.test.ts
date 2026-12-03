import { expect, test } from "vite-plus/test";
import { capLines, createLineBuffer, loadLines, MAX_JOB_LINES, PAGE_LINES } from "./jobLines";

const line = (seq: number) => ({ seq, at: "", line: String(seq) });

test("keeps the newest lines", () => {
  const old = Array.from({ length: MAX_JOB_LINES }, (_, i) => line(i));
  const out = capLines(old, [line(MAX_JOB_LINES), line(MAX_JOB_LINES + 1)]);
  expect(out).toHaveLength(MAX_JOB_LINES);
  expect(out.at(0)?.seq).toBe(2);
  expect(out.at(-1)?.seq).toBe(MAX_JOB_LINES + 1);
});

test("batches lines and reports the last sequence before the flush", () => {
  let scheduled: (() => void) | undefined;
  const flushed: number[][] = [];
  const buffer = createLineBuffer(
    (lines) => flushed.push(lines.map((l) => l.seq)),
    (fn) => {
      scheduled = fn;
      return 1;
    },
    () => {},
  );
  buffer.push(line(1));
  buffer.push(line(2));
  expect(buffer.last()?.seq).toBe(2);
  expect(flushed).toHaveLength(0);
  scheduled?.();
  expect(flushed).toEqual([[1, 2]]);
  expect(buffer.last()).toBeUndefined();
});

test("clear drops pending lines", () => {
  const flushed: unknown[] = [];
  const buffer = createLineBuffer(
    (lines) => flushed.push(lines),
    () => 1,
    () => {},
  );
  buffer.push(line(1));
  buffer.clear();
  buffer.flush();
  expect(flushed).toHaveLength(0);
});

test("loads every page of a long log at once", async () => {
  const total = PAGE_LINES + 3;
  const asked: (number | undefined)[] = [];
  const out = await loadLines(async (after) => {
    asked.push(after);
    const from = after ?? 0;
    return Array.from({ length: Math.min(PAGE_LINES, total - from) }, (_, i) => line(from + i + 1));
  });
  expect(asked).toEqual([undefined, PAGE_LINES]);
  expect(out).toHaveLength(MAX_JOB_LINES);
  expect(out.at(-1)?.seq).toBe(total);
});

test("stops on a short first page", async () => {
  expect(await loadLines(async () => [line(1)])).toEqual([line(1)]);
});
