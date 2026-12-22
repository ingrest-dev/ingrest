import { describe, expect, it } from "vite-plus/test";
import { advance, type PanelProbe, type PanelRun } from "./panelUpdate";

const start: PanelRun = {
  node: "local",
  from: "0.2.6",
  to: "0.2.7",
  jobId: "j",
  rollback: false,
  phase: "prepare",
  open: true,
  misses: 0,
  answers: 0,
  slow: false,
};
const down: PanelProbe = {};
type Status = "running" | "succeeded" | "failed";
const old = (status?: Status, error?: string, startedAt = "t0"): PanelProbe => ({
  version: "0.2.6",
  startedAt,
  job: status && { status, error },
});
const again = (status?: Status, error?: string) => old(status, error, "t1");
const times = (n: number, probe: PanelProbe) => Array.from({ length: n }, () => probe);
const fresh: PanelProbe = { version: "0.2.7" };

function walk(run: PanelRun, probes: PanelProbe[], stepMs = 1500) {
  const seen: string[] = [];
  let now = 0;
  for (const p of probes) {
    now += stepMs;
    run = advance(run, p, now);
    seen.push(run.phase);
  }
  return { run, seen };
}

describe("panel update progress", () => {
  it("goes from download through the restart to the new version", () => {
    const { run, seen } = walk(start, [
      old("running"),
      old("running"),
      old("succeeded"),
      down,
      down,
      fresh,
      old(),
    ]);
    expect(seen).toEqual(["prepare", "prepare", "restart", "restart", "restart", "done", "done"]);
    expect(run.version).toBe("0.2.7");
  });

  it("keeps the first step on one lost request and forgets it", () => {
    const { run, seen } = walk(start, [old("running"), down, old("running"), old("succeeded")]);
    expect(seen).toEqual(["prepare", "prepare", "prepare", "restart"]);
    expect(run.downAt).toBeUndefined();
  });

  it("does not call a panel that has not gone down yet reverted", () => {
    const { seen } = walk(start, times(20, old("succeeded")));
    expect(new Set(seen)).toEqual(new Set(["restart"]));
  });

  it("shows the job error", () => {
    const { run } = walk(start, [old("running"), old("failed", "checksum mismatch")]);
    expect([run.phase, run.error]).toEqual(["failed", "checksum mismatch"]);
  });

  it("warns when the panel stays away and reports the old version coming back", () => {
    const away = walk(start, [old("running"), old("succeeded"), ...times(40, down)]).run;
    expect([away.phase, away.slow]).toEqual(["restart", true]);
    expect(walk(away, [again("succeeded")]).run.phase).toBe("reverted");
    const lost = again("failed", "interrupted by panel restart");
    const back = walk(away, [lost]).run;
    expect([back.phase, back.error]).toEqual(["reverted", undefined]);
  });

  it("goes on after a long loss of connection while the job runs", () => {
    const probes = [old("running"), ...times(300, down), old("running"), old("running")];
    const { run } = walk(start, probes);
    expect([run.phase, run.slow]).toEqual(["prepare", false]);
    const failed = walk(run, [...times(300, down), old("failed", "checksum mismatch")]).run;
    expect([failed.phase, failed.error]).toEqual(["failed", "checksum mismatch"]);
    const late = [...times(300, down), old("succeeded"), down, fresh];
    expect(walk(run, late).run.phase).toBe("done");
  });

  it("counts answers, not the time while nobody looked", () => {
    const waiting = walk(start, [old("running"), old("succeeded")]).run;
    const hour = 3_600_000;
    expect(walk(waiting, [old("succeeded")], hour).run.phase).toBe("restart");
    expect(walk(waiting, [again("succeeded")], hour).run.phase).toBe("reverted");
    expect(walk(waiting, times(79, old("succeeded"))).run.phase).toBe("restart");
    expect(walk(waiting, times(80, old("succeeded"))).run.phase).toBe("stuck");
  });

  it("does not take a restart before the job ran for a return to the old version", () => {
    const { run, seen } = walk(start, [
      old("running"),
      again("running"),
      again("succeeded"),
      down,
      fresh,
    ]);
    expect(seen).toEqual(["prepare", "prepare", "restart", "restart", "done"]);
    expect(run.version).toBe("0.2.7");
  });

  describe("rollback", () => {
    const rollback: PanelRun = { ...start, jobId: undefined, rollback: true, phase: "restart" };

    it("starts with the restart and ends on the previous version", () => {
      expect(walk(rollback, [old(), down, { version: "0.2.5" }]).seen).toEqual([
        "restart",
        "restart",
        "done",
      ]);
    });

    it("tells a lost request from a restart, however short", () => {
      const blink = walk(rollback, [old(), down, down, down, ...times(10, old())]).run;
      expect(blink.phase).toBe("restart");
      expect(walk(blink, [down, { version: "0.2.5" }]).run.phase).toBe("done");
      expect(walk(blink, [down, again()]).run.phase).toBe("reverted");
      expect(walk(blink, [again()]).run.phase).toBe("reverted");
    });

    it("knows the start from before the request", () => {
      const known = { ...rollback, startedAt: "t0" };
      expect(walk(known, [down, again()]).run.phase).toBe("reverted");
    });

    it("ends when the panel is never stopped", () => {
      expect(walk(rollback, times(200, old())).run.phase).toBe("restart");
      expect(walk(rollback, times(201, old())).run.phase).toBe("stuck");
    });
  });
});
