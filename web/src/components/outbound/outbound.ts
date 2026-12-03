import { Container, HelpCircle, Layers, Server, User } from "lucide-react";
import type { ElementType } from "react";

export type WorkloadKind = "stack" | "container" | "rootless" | "host" | "unknown";

export function workloadKind(w: string): WorkloadKind {
  if (w.startsWith("stack:")) return "stack";
  if (w.startsWith("container:")) return "container";
  if (w.startsWith("rootless:")) return "rootless";
  if (w === "host") return "host";
  return "unknown";
}

export function workloadName(w: string): string {
  const i = w.indexOf(":");
  return i < 0 ? w : w.slice(i + 1);
}

export const workloadIcons: Record<WorkloadKind, ElementType> = {
  stack: Layers,
  container: Container,
  rootless: User,
  host: Server,
  unknown: HelpCircle,
};

export const canAllowlist = (w: string) => ["stack", "container"].includes(workloadKind(w));

export const waitsForRestart = (pending: { name: string; workload: string }[], workload: string) =>
  pending.some(
    (c) =>
      c.workload === workload ||
      (c.workload.startsWith("rootless:") && `${c.workload}/${c.name}` === workload),
  );

export function containerWorkload(
  c: {
    name: string;
    runtime: string;
    labels: Record<string, string>;
    host_network?: boolean;
  },
  connections: boolean,
) {
  if (c.runtime === "docker" && c.host_network) return "host";
  if (c.runtime.startsWith("docker@")) {
    const user = `rootless:${c.runtime.slice("docker@".length)}`;
    return connections ? `${user}/${c.name}` : user;
  }
  const stack = c.labels["com.docker.compose.project"];
  const service = c.labels["com.docker.compose.service"];
  return stack && service ? `stack:${stack}/${service}` : `container:${c.name}`;
}

export function destLabel(d: { host?: string; ip: string }) {
  return d.host || d.ip;
}

export const ranges = ["1h", "24h", "7d", "30d"] as const;
export type OutboundRange = (typeof ranges)[number];

export const dnsHashes = ["#names", "#rules", "#queries"];

export function policyBlock(
  mode: "off" | "report" | "enforce",
  hasPolicy: boolean,
  bothOn: boolean,
  pendingStart: boolean,
): "" | "needBoth" | "pendingStart" {
  if (mode === "off" && hasPolicy) return "";
  if (!bothOn) return "needBoth";
  return mode === "enforce" && pendingStart ? "pendingStart" : "";
}
