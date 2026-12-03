import type { StreamParser } from "@codemirror/language";

const patterns: [RegExp, string][] = [
  [/^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?/, "meta"],
  [/^\d{4}[/-]\d{2}[/-]\d{2}/, "meta"],
  [/^(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) [ \d]\d \d{2}:\d{2}:\d{2}/, "meta"],
  [/^\[\d{2}\/\w{3}\/\d{4}:[^\]]+\]/, "meta"],
  [/^\d{2}:\d{2}:\d{2}(?:[.,]\d+)?/, "meta"],
  [/^[a-z][a-z0-9+.-]*:\/\/[^\s"'<>]+/i, "link"],
  [/^\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?(?:\/\d+)?/, "number"],
  [/^"(?:[^"\\]|\\.)*"?/, "string"],
  [/^'(?:[^'\\]|\\.)*'?/, "string"],
  [/^\d+(?:\.\d+)?(?:ms|s|[kmg]i?b)?(?![\w.])/i, "number"],
];

const levels: Record<string, string> = {
  fatal: "error",
  panic: "error",
  emerg: "error",
  alert: "error",
  crit: "error",
  critical: "error",
  err: "error",
  error: "error",
  failed: "error",
  warn: "keyword",
  warning: "keyword",
  notice: "atom",
  info: "atom",
  debug: "atom",
  trace: "atom",
};

export const log: StreamParser<null> = {
  name: "log",
  token(stream) {
    if (stream.eatSpace()) return null;
    for (const [re, style] of patterns) if (stream.match(re)) return style;
    if (stream.match(/^[A-Za-z_][\w.-]*/)) {
      const level = levels[stream.current().toLowerCase()];
      if (level) return level;
      return stream.peek() === "=" ? "property" : null;
    }
    stream.next();
    return null;
  },
};
