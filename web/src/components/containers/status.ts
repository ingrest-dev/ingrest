import type { ContainerSummary } from "@/api/gen";
import type { StatusTone } from "@/components/status";

export type CtrStatus = "running" | "unhealthy" | "loop" | "paused" | "stopped" | "created";
export type CtrExit = "done" | "failed" | "killed" | "terminated";

type Translate = (key: string, named?: Record<string, unknown>, plural?: number) => string;

export function statusOf(c: ContainerSummary): CtrStatus {
  if (c.restart_loop || c.state === "restarting") return "loop";
  if (c.state === "paused") return "paused";
  if (c.state === "running") return c.health === "unhealthy" ? "unhealthy" : "running";
  if (c.state === "created") return "created";
  return "stopped";
}

export function exitOf(c: ContainerSummary): CtrExit {
  if (c.state === "dead") return "failed";
  if (c.oom_killed || c.exit_code === 137) return "killed";
  if (c.exit_code === 143) return "terminated";
  return c.exit_code === 0 ? "done" : "failed";
}

export function isProblem(c: ContainerSummary) {
  const s = statusOf(c);
  return s === "unhealthy" || s === "loop" || (s === "stopped" && exitOf(c) === "failed");
}

function exitDetail(c: ContainerSummary, exit: CtrExit) {
  if (c.oom_killed) return "OOM";
  if (exit === "killed") return "SIGKILL";
  if (exit === "terminated") return "SIGTERM";
  return String(c.exit_code);
}

const tones: Record<CtrStatus | CtrExit, StatusTone> = {
  running: "ok",
  unhealthy: "warn",
  loop: "err",
  paused: "busy",
  stopped: "off",
  created: "off",
  done: "off",
  failed: "err",
  killed: "warn",
  terminated: "off",
};

export function statusView(c: ContainerSummary, t: Translate) {
  const status = statusOf(c);
  if (status === "stopped") {
    const exit = exitOf(c);
    return {
      label: t(`containers.exit.${exit}`),
      detail: exitDetail(c, exit),
      hint: t("containers.notes.exit", { n: c.exit_code }),
      tone: tones[exit],
    };
  }
  const base = {
    label: t(`containers.status.${status}`),
    detail: "",
    hint: "",
    tone: tones[status],
  };
  if (status === "loop") {
    const n = c.recent_dies ?? 0;
    return n
      ? { ...base, detail: `×${n}`, hint: t("containers.notes.loop", { count: n }) }
      : { ...base, hint: t("containers.notes.restarting") };
  }
  if (status === "unhealthy") {
    const n = c.failing_streak ?? 0;
    return { ...base, detail: n ? `×${n}` : "", hint: t("containers.notes.unhealthy", { n: n }) };
  }
  return base;
}
