import { describe, expect, it } from "vite-plus/test";
import type { LogEntry } from "@/api/gen";
import { appendFresh, edgeDownload, fileLine, type FileLine } from "./edgeLogs";

function entry(id: string, level: LogEntry["level"] = "info"): LogEntry {
  return {
    id,
    t: `2026-11-02T10:00:0${id}Z`,
    source: "web_err",
    who: "",
    level,
    msg: `line ${id}`,
  };
}

const add = (lines: FileLine[], entries: LogEntry[], max = 5000) =>
  appendFresh(lines, entries, max, fileLine);

describe("edge file logs", () => {
  it("keeps the level for the view", () => {
    expect(fileLine(entry("1", "error"))).toMatchObject({
      s: "error",
      level: "error",
      m: "line 1",
    });
  });

  it("replays polling: the after query repeats the last line", () => {
    let lines = add([], [entry("1"), entry("2")]);
    expect(lines.map((l) => l.id)).toEqual(["1", "2"]);

    const same = add(lines, [entry("2")]);
    expect(same).toBe(lines);

    lines = add(lines, [entry("2"), entry("3")]);
    expect(lines.map((l) => l.id)).toEqual(["1", "2", "3"]);

    lines = add(lines, []);
    expect(lines).toHaveLength(3);
  });

  it("keeps only the newest lines", () => {
    const lines = add(add([], [entry("1"), entry("2")], 2), [entry("3")], 2);
    expect(lines.map((l) => l.id)).toEqual(["2", "3"]);
  });

  it("downloads only the chosen file", () => {
    const url = new URL(edgeDownload("web_err", "2026-11-02T10:00:00Z"), "https://x");
    expect(url.pathname).toBe("/api/v1/logs/download");
    expect(url.searchParams.get("sources")).toBe("web_err");
    expect(url.searchParams.get("only")).toBe("true");
  });
});
