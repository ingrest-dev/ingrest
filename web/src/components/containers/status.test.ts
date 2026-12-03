import { describe, expect, it } from "vite-plus/test";
import type { ContainerSummary } from "@/api/gen";
import { exitOf, isProblem, statusOf, statusView } from "./status";

const t = (key: string, named?: Record<string, unknown>) =>
  named ? `${key} ${JSON.stringify(named)}` : key;

const stopped = (over: Partial<ContainerSummary>) =>
  ({ state: "exited", exit_code: 0, ...over }) as ContainerSummary;

describe("exit status", () => {
  it.each([
    [0, "done", "0", "off"],
    [1, "failed", "1", "err"],
    [255, "failed", "255", "err"],
    [137, "killed", "SIGKILL", "warn"],
    [143, "terminated", "SIGTERM", "off"],
  ])("code %i reads as %s", (code, exit, detail, dot) => {
    const c = stopped({ exit_code: code });
    expect(exitOf(c)).toBe(exit);
    const view = statusView(c, t);
    expect(view.label).toBe(`containers.exit.${exit}`);
    expect(view.detail).toBe(detail);
    expect(view.tone).toBe(dot);
    expect(view.hint).toContain(String(code));
  });

  it("marks only real failures red", () => {
    const red = [0, 1, 137, 143, 255].filter(
      (exit_code) => statusView(stopped({ exit_code }), t).tone === "err",
    );
    expect(red).toEqual([1, 255]);
  });

  it("names an out of memory kill whatever the code", () => {
    for (const exit_code of [137, 1, 0]) {
      const view = statusView(stopped({ exit_code, oom_killed: true }), t);
      expect(view.label).toBe("containers.exit.killed");
      expect(view.detail).toBe("OOM");
    }
  });

  it("never calls a dead container finished", () => {
    for (const exit_code of [0, 137, 143])
      expect(exitOf(stopped({ state: "dead", exit_code }))).toBe("failed");
  });
});

describe("problems filter", () => {
  it("holds every red status and nothing calm", () => {
    const all = [
      stopped({ exit_code: 0 }),
      stopped({ exit_code: 1 }),
      stopped({ exit_code: 137 }),
      stopped({ exit_code: 143 }),
      stopped({ state: "dead", exit_code: 137 }),
      { state: "running" } as ContainerSummary,
      { state: "restarting" } as ContainerSummary,
    ];
    for (const c of all) expect(isProblem(c)).toBe(statusView(c, t).tone === "err");
    expect(isProblem({ state: "running", health: "unhealthy" } as ContainerSummary)).toBe(true);
  });
});

describe("live status", () => {
  it("shows no exit code on containers that are not stopped", () => {
    for (const state of ["running", "paused", "created"]) {
      const c = { state, exit_code: 137 } as ContainerSummary;
      expect(statusView(c, t).label).toBe(`containers.status.${statusOf(c)}`);
      expect(statusView(c, t).detail).toBe("");
    }
  });

  it("keeps the restart count on one line", () => {
    const view = statusView(stopped({ restart_loop: true, recent_dies: 5 }), t);
    expect(view.label).toBe("containers.status.loop");
    expect(view.detail).toBe("×5");
    expect(view.hint).toContain("containers.notes.loop");
  });

  it("drops the count when there is nothing to count", () => {
    expect(statusView({ state: "restarting" } as ContainerSummary, t).detail).toBe("");
    const sick = { state: "running", health: "unhealthy" } as ContainerSummary;
    expect(statusView(sick, t).detail).toBe("");
    expect(statusView({ ...sick, failing_streak: 3 }, t).detail).toBe("×3");
  });
});
