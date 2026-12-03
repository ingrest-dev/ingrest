import { describe, expect, it } from "vite-plus/test";
import type { HostServices } from "@/api/gen";
import { serviceDialog } from "./services";

const facts = (live: boolean, jobs = 0): HostServices => ({
  host: "vm",
  systemd: true,
  jobs,
  sites: 3,
  engines: [
    { runtime: "docker", active: true, containers: 5, running: 4, live_restore: live },
    {
      runtime: "docker@rl1",
      user: "rl1",
      active: true,
      containers: 2,
      running: 1,
      live_restore: false,
    },
  ],
});
const keys = (d: { items: { key: string }[] }) => d.items.map((i) => i.key.split(".").pop());

describe("serviceDialog", () => {
  it("warns about sites when root Docker goes down", () => {
    const d = serviceDialog("stop", "docker", facts(false));
    expect(keys(d)).toEqual(["stopDown", "staysStopped"]);
    expect(d.items[0]!.params).toEqual({ sites: 3 });
    expect(d.typed && d.destructive).toBe(true);
  });

  it("tells that containers outlive the engine with live-restore", () => {
    expect(keys(serviceDialog("stop", "docker", facts(true)))).toEqual([
      "stopLive",
      "staysStopped",
    ]);
    expect(keys(serviceDialog("restart", "docker", facts(true)))[0]).toBe("restartKept");
    expect(keys(serviceDialog("restart", "docker", facts(false)))[0]).toBe("restartOutage");
    expect(serviceDialog("stop", "all", facts(true)).items[0]!.params).toEqual({ n: 4 });
    expect(keys(serviceDialog("restart", "all", facts(true)))).toEqual([
      "restartKept",
      "restartUser",
      "comesBack",
    ]);
  });

  it("limits a rootless stop to its user", () => {
    const d = serviceDialog("stop", "docker@rl1", facts(false));
    expect(keys(d)).toEqual(["stopUser", "staysStopped"]);
    expect(d.items[0]!.params).toEqual({ user: "rl1", n: 1 });
  });

  it("covers every engine for all", () => {
    expect(keys(serviceDialog("stop", "all", facts(false)))).toEqual([
      "stopDown",
      "stopUser",
      "staysStopped",
    ]);
  });

  it("shows running jobs only when there are any, and needs typing only for stop and reboot", () => {
    expect(keys(serviceDialog("restart", "panel", facts(false)))).not.toContain("jobs");
    expect(keys(serviceDialog("restart", "panel", facts(false, 2)))).toContain("jobs");
    expect(serviceDialog("restart", "panel", facts(false)).typed).toBe(false);
    expect(serviceDialog("restart", "docker", facts(false)).typed).toBe(false);
    expect(serviceDialog("stop", "panel", facts(false)).typed).toBe(true);
    expect(serviceDialog("reboot", "server", facts(false)).typed).toBe(true);
  });
});
