import type { Process } from "@/api/gen";
import type { StatusTone } from "@/components/status";

export function procTone(p: Process): StatusTone {
  switch (p.status.active) {
    case "active":
      return "ok";
    case "failed":
    case "missing":
      return "err";
    case "activating":
    case "deactivating":
    case "reloading":
      return p.status.sub === "auto-restart" ? "warn" : "busy";
    default:
      return "off";
  }
}

export function isRunning(p: Process) {
  return ["active", "activating", "reloading"].includes(p.status.active);
}

export function cpuText(v?: number) {
  if (v === undefined) return "—";
  return `${v < 10 ? v.toFixed(1) : Math.round(v)}%`;
}

export const priorityTone = (p: number) =>
  p <= 3 ? "text-destructive" : p === 4 ? "text-warning-fg" : "";
