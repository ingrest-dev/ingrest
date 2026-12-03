import type {
  MetricsSeries,
  PgInstance,
  PgLink,
  PgPoolerSettings,
  PgReplica,
  PgStandbyInfo,
} from "@/api/gen";
import type { StatusTone } from "@/components/status";
import { formatBytes } from "@/components/containers/ctr";
import { notifyError } from "@/composables/feedback";
import { withNode } from "@/composables/node";
import { requestSudo } from "@/composables/sudo";
import { currentLocale } from "@/i18n";
import { session } from "@/session";

export { formatBytes };

export function percent(v: number, digits = 1): string {
  return `${(v * 100).toFixed(digits)}%`;
}

export function formatAge(seconds: number): string {
  if (seconds < 1) return `${Math.round(seconds * 1000)} ms`;
  if (seconds < 60) return `${seconds.toFixed(1)} s`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ${Math.floor(seconds % 60)}s`;
  return `${Math.floor(seconds / 3600)}h ${Math.floor((seconds % 3600) / 60)}m`;
}

export function compact(n: number): string {
  return new Intl.NumberFormat(currentLocale(), {
    notation: "compact",
    maximumFractionDigits: 1,
  }).format(n);
}

export function daysSince(value?: string | null): number | undefined {
  if (!value) return undefined;
  return Math.floor((Date.now() - Date.parse(value)) / 86_400_000);
}

export const staleDays = 90;

export function withPassword(url: string, password: string): string {
  try {
    const u = new URL(url);
    u.password = encodeURIComponent(password);
    return u.toString();
  } catch {
    return url;
  }
}

export function maskPassword(url: string, mask: string): string {
  return withPassword(url, "x").replace(":x@", `:${mask}@`);
}

export function psqlCommand(url: string): string {
  return `psql '${url.replaceAll("'", "%27")}'`;
}

export async function downloadDump(id: string) {
  try {
    if (session().sudoUntil <= Date.now()) await requestSudo();
    const a = document.createElement("a");
    a.href = withNode(`/api/v1/postgres/dumps/${id}/download`);
    a.rel = "noopener";
    document.body.appendChild(a);
    a.click();
    a.remove();
  } catch (err) {
    notifyError(err);
  }
}

export function linkTo(l: PgLink) {
  if (l.kind === "library") return { path: "/library", query: { i: l.id } };
  return { path: "/backups", query: { set: l.id } };
}

export type PoolMode = "transaction" | "session";

export interface PoolerForm {
  mode: PoolMode;
  maxClient: string;
  maxDb: string;
  poolSize: string;
  databases: { name: string; mode: PoolMode }[];
}

export function poolerForm(s?: PgPoolerSettings): PoolerForm {
  return {
    mode: s?.pool_mode === "session" ? "session" : "transaction",
    maxClient: String(s?.max_client_conn ?? 500),
    maxDb: String(s?.max_db_connections ?? 20),
    poolSize: String(s?.default_pool_size ?? 10),
    databases: (s?.databases ?? []).map((d) => ({ name: d.name, mode: d.pool_mode })),
  };
}

export function poolerBody(f: PoolerForm): PgPoolerSettings {
  const seen = new Set<string>();
  return {
    pool_mode: f.mode,
    max_client_conn: Number(f.maxClient) || 0,
    max_db_connections: Number(f.maxDb) || 0,
    default_pool_size: Number(f.poolSize) || 0,
    databases: f.databases
      .map((d) => ({ name: d.name.trim(), pool_mode: d.mode }))
      .filter((d) => d.name && !seen.has(d.name) && seen.add(d.name)),
  };
}

export const poolerDots: Record<string, string> = {
  running: "bg-success",
  stopped: "bg-muted-foreground/40",
  missing: "bg-destructive",
  unknown: "bg-warning",
  off: "bg-muted-foreground/40",
};

export type PoolerMetric = "tps" | "qps" | "wait";

export function poolerTotal(
  series: MetricsSeries[] | undefined,
  metric: PoolerMetric,
): [number, number][] {
  const by = new Map<number, number>();
  for (const s of series ?? []) {
    if (!s.name.endsWith(`.${metric}`)) continue;
    for (const p of s.points) {
      const ts = p[0] ?? 0;
      const v = p[1] ?? 0;
      const cur = by.get(ts);
      by.set(ts, metric === "wait" ? Math.max(cur ?? 0, v) : (cur ?? 0) + v);
    }
  }
  return [...by.entries()].sort((a, b) => a[0] - b[0]);
}

export const replicaTones: Record<PgReplica["state"], StatusTone> = {
  streaming: "ok",
  catchup: "busy",
  startup: "busy",
  backup: "busy",
  stopping: "warn",
  disconnected: "warn",
  lost: "err",
  unknown: "off",
};

export function isStandby(i?: PgInstance | null): i is PgInstance & { standby: PgStandbyInfo } {
  return !!i?.standby && i.standby.state !== "promoted";
}

export function standbyTone(s: PgStandbyInfo): StatusTone {
  if (s.state === "failed") return "err";
  if (s.state === "preparing" || s.state === "seeding") return "busy";
  if (s.state === "streaming" && s.receiver !== "streaming") return "warn";
  return s.state === "promoted" ? "off" : "ok";
}
