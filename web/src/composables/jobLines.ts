import type { LogLine } from "@/api/gen";

export const MAX_JOB_LINES = 5000;
const FLUSH_MS = 100;

export function capLines(lines: LogLine[], fresh: LogLine[]) {
  return [...lines, ...fresh].slice(-MAX_JOB_LINES);
}

export const PAGE_LINES = 5000;

export async function loadLines(page: (after?: number) => Promise<LogLine[]>) {
  let lines: LogLine[] = [];
  let after: number | undefined;
  for (;;) {
    const items = await page(after);
    lines = capLines(lines, items);
    if (items.length < PAGE_LINES) return lines;
    after = items.at(-1)?.seq;
  }
}

export function createLineBuffer<T>(
  onFlush: (lines: LogLine[]) => void,
  schedule: (fn: () => void) => T = (fn) => setTimeout(fn, FLUSH_MS) as T,
  cancel: (timer: T) => void = (timer) => clearTimeout(timer as ReturnType<typeof setTimeout>),
) {
  let pending: LogLine[] = [];
  let timer: T | undefined;

  function flush() {
    if (timer !== undefined) cancel(timer);
    timer = undefined;
    if (!pending.length) return;
    const lines = pending;
    pending = [];
    onFlush(lines);
  }
  return {
    flush,
    push(line: LogLine) {
      pending.push(line);
      timer ??= schedule(flush);
    },
    last: () => pending.at(-1),
    clear() {
      if (timer !== undefined) cancel(timer);
      timer = undefined;
      pending = [];
    },
  };
}
