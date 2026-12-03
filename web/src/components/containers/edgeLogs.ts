import type { LogEntry } from "@/api/gen";

export const EDGE_CONTAINER = "ingrest-edge";
export const EDGE_POLL_MS = 2000;

export type EdgeSource = "web_err" | "web" | "docker";

export interface FileLine {
  id: string;
  t: string;
  s: string;
  m: string;
  level: LogEntry["level"];
}

export function fileLine(e: LogEntry): FileLine {
  return { id: e.id, t: e.t, s: e.level, m: e.msg, level: e.level };
}

export function appendFresh<T extends { id?: string }>(
  lines: T[],
  entries: LogEntry[],
  max: number,
  toLine: (e: LogEntry) => T,
): T[] {
  const seen = new Set(lines.map((l) => l.id));
  const fresh = entries.filter((e) => !seen.has(e.id)).map(toLine);
  if (!fresh.length) return lines;
  return lines.concat(fresh).slice(-max);
}

export function edgeDownload(source: Exclude<EdgeSource, "docker">, from: string) {
  const p = new URLSearchParams({ sources: source, only: "true", from });
  return `/api/v1/logs/download?${p}`;
}
