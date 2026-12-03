import { queryOptions, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import {
  listContainerUpdates,
  type ContainerPortItem,
  type ContainerStatsItem,
  type ContainerSummary,
} from "@/api/gen";
import { useSubscription } from "@/composables/realtime";
import { t } from "@/i18n";

export type { ContainerStatsItem };

export function isLive(c: ContainerSummary) {
  return c.state === "running" || c.state === "restarting";
}

export function formatBytes(n: number): string {
  if (n <= 0) return t("containers.units.mb", { n: 0 });
  const mb = n / (1 << 20);
  if (mb < 1) return t("containers.units.kb", { n: Math.max(1, Math.round(n / 1024)) });
  if (mb < 1024) return t("containers.units.mb", { n: Math.round(mb) });
  const gb = mb / 1024;
  return t("containers.units.gb", {
    n: Number.isInteger(Math.round(gb * 10) / 10) ? Math.round(gb) : Number(gb.toFixed(1)),
  });
}

export function shortDuration(from: string, now: number): string {
  const s = Math.max(0, (now - Date.parse(from)) / 1000);
  if (s < 60) return t("containers.time.justNow");
  if (s < 3600) return t("containers.time.m", { n: Math.floor(s / 60) });
  if (s < 86400) return t("containers.time.h", { n: Math.floor(s / 3600) });
  return t("containers.time.d", { n: Math.floor(s / 86400) });
}

export function uptime(c: ContainerSummary, now: number): string {
  if (isLive(c) || c.state === "paused")
    return c.started_at ? shortDuration(c.started_at, now) : "—";
  if (c.finished_at) {
    const d = shortDuration(c.finished_at, now);
    return d === t("containers.time.justNow") ? d : t("containers.time.ago", { d });
  }
  return "—";
}

export function portText(p: ContainerPortItem): string {
  if (!p.public) return `${p.private}/${p.protocol}`;
  const ip = p.ip && p.ip !== "::" ? p.ip : "0.0.0.0";
  return `${ip}:${p.public}${p.public === p.private ? "" : `→${p.private}`}${p.protocol === "tcp" ? "" : `/${p.protocol}`}`;
}

export function isPublic(p: ContainerPortItem) {
  return !!p.public && !p.ip?.startsWith("127.") && p.ip !== "::1";
}

export function uniquePorts(ports: ContainerPortItem[]) {
  const seen = new Set<string>();
  return ports.filter((p) => {
    const key = `${p.public ?? 0}:${p.private}/${p.protocol}`;
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}

export function updatesQuery() {
  return queryOptions({
    queryKey: ["container-updates"],
    queryFn: async () => (await listContainerUpdates()).data,
  });
}

const HISTORY = 60;

interface StatsPoint {
  cpu: number;
  mem: number;
}

export interface ContainerStats {
  stats: Map<string, ContainerStatsItem>;
  history: Map<string, StatsPoint[]>;
  at?: number;
}

const STATS_GRACE_MS = 8000;
const STATS_STALE_MS = 20_000;

export type StreamBadge = "live" | "connecting" | undefined;

export function streamBadge(at: number | undefined, since: number, now: number): StreamBadge {
  if (at !== undefined && now - at < STATS_STALE_MS) return "live";
  if (at === undefined && now - since < STATS_GRACE_MS) return undefined;
  return "connecting";
}

export function applyStats(
  prev: ContainerStats,
  items: ContainerStatsItem[],
  at = Date.now(),
): ContainerStats {
  const stats = new Map<string, ContainerStatsItem>();
  const history = new Map(prev.history);
  for (const it of items) {
    stats.set(it.id, it);
    const h = [...(history.get(it.id) ?? []), { cpu: it.cpu, mem: it.memory }];
    history.set(it.id, h.length > HISTORY ? h.slice(h.length - HISTORY) : h);
  }
  return { stats, history, at };
}

export function useContainerStats(): ContainerStats {
  const [state, setState] = useState<ContainerStats>(() => ({
    stats: new Map(),
    history: new Map(),
  }));
  useSubscription("container-stats", (_, items) => setState((prev) => applyStats(prev, items)));
  return state;
}

const EVENT_KEYS: Record<string, string[][]> = {
  container: [
    ["containers"],
    ["images"],
    ["networks"],
    ["volumes"],
    ["stacks"],
    ["stack"],
    ["container-updates"],
  ],
  image: [["images"], ["disk-usage"], ["container-updates"]],
  network: [["networks"]],
  volume: [["volumes"], ["disk-usage"]],
};

export function eventKeys(types: Iterable<string>): string[][] {
  const keys = new Map<string, string[]>();
  for (const type of types) for (const k of EVENT_KEYS[type] ?? []) keys.set(k.join("/"), k);
  return [...keys.values()];
}

export function useRuntimeEvents() {
  const qc = useQueryClient();
  const pending = useRef(new Set<string>());
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  useSubscription("containers", (_, event) => {
    pending.current.add(event.type || "container");
    clearTimeout(timer.current);
    timer.current = setTimeout(() => {
      const keys = eventKeys(pending.current);
      pending.current.clear();
      for (const queryKey of keys) void qc.invalidateQueries({ queryKey });
    }, 300);
  });
  useEffect(() => () => clearTimeout(timer.current), []);
}

export function runtimeLabel(name: string) {
  const user = name.split("@")[1];
  return user ? `Docker · ${user}` : "Docker";
}

export function runtimeNames(list: { name?: string; kind?: string }[] | undefined) {
  return (list ?? []).map((r) => r.name ?? "").filter((n) => /^docker(@.+)?$/.test(n));
}

export function deployRuntimes(list: { name?: string; kind?: string }[] | undefined) {
  return runtimeNames(list).sort((a, b) =>
    a === "docker" ? -1 : b === "docker" ? 1 : a.localeCompare(b),
  );
}

export function systemRuntimes(list: { kind?: string; user?: string }[] | undefined) {
  return (list ?? []).filter((r) => !r.user && r.kind === "docker").map(() => "docker" as const);
}

export function containerDot(state: string) {
  if (state === "running") return "bg-success";
  if (state === "restarting" || state === "dead") return "bg-destructive";
  if (state === "paused") return "bg-info";
  return "bg-muted-foreground/40";
}
