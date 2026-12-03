import { useQuery } from "@tanstack/react-query";
import {
  Archive,
  Box,
  Bug,
  CloudUpload,
  Container,
  Database,
  Globe,
  Hammer,
  Package,
  ScanEye,
  Waypoints,
  type LucideIcon,
} from "lucide-react";
import { getPanelUpdate, type UpdateItem } from "@/api/gen";
import type { StatusTone } from "@/components/status";
import { queries } from "@/queries";

export type Group = UpdateItem["group"];
export type HistoryGroup = "all" | "panel" | "deps" | "system";

export const GROUPS: Group[] = ["panel", "deps", "tools", "system"];

const icons: Record<string, LucideIcon> = {
  panel: Box,
  edge: Globe,
  postgres: Database,
  pooler: Waypoints,
  docker: Container,
  os: Package,
  tetragon: ScanEye,
  buildkit: Hammer,
  railpack: Hammer,
  trivy: Bug,
  restic: Archive,
  rclone: CloudUpload,
  "wal-g": Database,
};

export function itemIcon(it: { kind: string; name: string }): LucideIcon {
  return icons[it.kind] ?? icons[it.name] ?? Box;
}

export function pending(it: UpdateItem) {
  return it.state !== "current";
}

export function stateTone(it: UpdateItem): StatusTone {
  switch (it.state) {
    case "running":
      return "busy";
    case "stuck":
      return "err";
    case "available":
      return "warn";
    default:
      return it.error ? "off" : "ok";
  }
}

export function itemLink(it: UpdateItem): string | undefined {
  if ((it.kind === "postgres" || it.kind === "pooler") && it.id) return `/database/${it.id}`;
  if (it.kind === "docker") return "/settings#runtimes";
  if (it.kind === "edge") return "/webserver";
  return undefined;
}

export function counts(items: UpdateItem[]) {
  const open = items.filter(pending);
  return {
    available: open.length,
    security: open.filter((i) => i.security).length,
    stuck: items.filter((i) => i.state === "stuck"),
  };
}

export function useUpdatesCount() {
  const q = useQuery({ ...queries.updates(), staleTime: 300_000, retry: false });
  return q.data ? counts(q.data.items).available : 0;
}

export function waitForPanel(current: string, limit: number) {
  const started = Date.now();
  const poll = async () => {
    const data = await getPanelUpdate().then(
      (r) => r.data,
      () => undefined,
    );
    if ((data && data.current !== current) || Date.now() - started > limit) {
      window.location.reload();
      return;
    }
    setTimeout(poll, 2000);
  };
  setTimeout(poll, 3000);
}
