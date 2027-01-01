import {
  CircleAlert,
  CircleCheck,
  CircleX,
  Cloud,
  CloudCog,
  Database,
  Folder,
  Globe,
  HardDrive,
  Laptop,
  LoaderCircle,
  Server,
} from "lucide-react";
import type { BackupKeep, BackupRun, BackupSet, BackupSource, BackupStorage } from "@/api/gen";
import { t } from "@/i18n";

export type StorageKind = BackupStorage["kind"];

export const kindIcons: Record<StorageKind, typeof Cloud> = {
  s3: Cloud,
  sftp: Server,
  local: HardDrive,
  rest: Globe,
  rclone: CloudCog,
  device: Laptop,
};

export function ownStorages(storages: BackupStorage[]): BackupStorage[] {
  return storages.filter((s) => s.kind !== "device");
}

export function cutShort(run?: BackupRun | null): boolean {
  return run?.reason === "device_offline";
}

export function setDevice(set: BackupSet, storages: BackupStorage[]) {
  return storages.find((s) => s.kind === "device" && set.spec.storages.includes(s.id))?.device;
}

export const sourceIcons = { pg: Database, volume: HardDrive, path: Folder, panel: Server };

export function keepLabel(k: BackupKeep): string {
  return (
    [
      ["h", k.hourly],
      ["d", k.daily],
      ["w", k.weekly],
      ["m", k.monthly],
      ["y", k.yearly],
    ] as const
  )
    .filter(([, n]) => (n ?? 0) > 0)
    .map(([p, n]) => `${p}${n}`)
    .join(" ");
}

function sourceLabel(s: BackupSource, instances: Record<string, string>): string {
  switch (s.kind) {
    case "pg":
      return `${instances[s.instance ?? ""] ?? "?"}/${s.database}`;
    case "volume":
      return s.volume ?? "";
    case "path":
      return s.path ?? "";
    default:
      return "Ingrest";
  }
}

export function sourceKey(s: BackupSource): string {
  switch (s.kind) {
    case "pg":
      return `pg:${s.instance}/${s.database}`;
    case "volume":
      return `volume:${s.runtime}/${s.volume}`;
    case "path":
      return `path:${s.path}`;
    default:
      return s.kind;
  }
}

export function setSummary(set: BackupSet, instances: Record<string, string>): string {
  const src = set.spec.sources;
  const pg = src.filter((s) => s.kind === "pg");
  const vols = src.filter((s) => s.kind === "volume");
  const paths = src.filter((s) => s.kind === "path");
  const parts: string[] = [];
  if (pg.length) parts.push(pg.map((s) => sourceLabel(s, instances)).join(", "));
  if (vols.length)
    parts.push(
      t("backups.summary.volumes", { count: vols.length }) +
        (vols.some((v) => v.pause) ? ` · ${t("backups.summary.pause")}` : ""),
    );
  if (paths.length) parts.push(paths.map((s) => s.path).join(", "));
  if (src.some((s) => s.kind === "panel")) parts.push(t("backups.summary.panel"));
  if (set.spec.pre_command) parts.push(t("backups.summary.preHook"));
  return parts.join(" · ");
}

export function storageNames(set: BackupSet): string {
  return set.repos.map((r) => r.storage_name || "?").join(" + ");
}

export const runTones: Record<BackupRun["status"], string> = {
  running: "text-muted-foreground",
  succeeded: "text-success",
  partial: "text-warning-fg",
  failed: "text-destructive-fg",
};

export const runIcons: Record<BackupRun["status"], typeof Cloud> = {
  running: LoaderCircle,
  succeeded: CircleCheck,
  partial: CircleAlert,
  failed: CircleX,
};
