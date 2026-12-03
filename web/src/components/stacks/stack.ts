import type { StackServiceItem, StackSummary, StackVersionItem } from "@/api/gen";
import type { StatusTone } from "@/components/status";

export function stackKey(s: Pick<StackSummary, "id" | "runtime" | "name" | "dir">) {
  return s.id || `${s.runtime}:${s.name}:${s.dir}`;
}

export function sharedProject(s: Pick<StackSummary, "shared" | "shared_with">) {
  return !!s.shared || (s.shared_with?.length ?? 0) > 0;
}

export function suggestStackName(s: Pick<StackSummary, "name" | "dir">) {
  const parts = s.dir.split("/").filter(Boolean);
  const pick = parts.length > 1 ? parts[parts.length - 2] : (parts[0] ?? s.name);
  const name = pick
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^[^a-z0-9]+/, "")
    .slice(0, 63);
  return name || s.name;
}

export function importBody(s: StackSummary, stackName?: string) {
  const shared = (s.shared_with?.length ?? 0) > 0;
  return {
    name: s.name,
    runtime: s.runtime,
    dir: s.dir,
    stack_name: shared ? stackName || suggestStackName(s) : undefined,
  };
}

export function serviceBars(s: StackSummary): string[] {
  const bars: string[] = [];
  for (let i = 0; i < s.services; i++) {
    if (i < s.running) bars.push("bg-success");
    else if (s.state === "down") bars.push("bg-muted-foreground/20");
    else if (s.state === "partial" && i === s.running) bars.push("bg-warning");
    else bars.push("bg-destructive");
  }
  return bars;
}

export const serviceDot: Record<StackServiceItem["state"], string> = {
  running: "bg-success",
  partial: "bg-warning",
  stopped: "bg-destructive",
  missing: "bg-muted-foreground/40",
  orphan: "border border-dashed border-muted-foreground/40",
};

export const versionDot: Record<StackVersionItem["status"], string> = {
  applied: "bg-success",
  pending: "bg-warning",
  failed: "bg-destructive",
  saved: "bg-muted-foreground/40",
};

export function stackTone(s: Pick<StackSummary, "state">): StatusTone {
  if (s.state === "running") return "ok";
  if (s.state === "partial") return "warn";
  if (s.state === "stopped") return "err";
  return "off";
}
