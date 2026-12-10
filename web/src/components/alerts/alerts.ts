import type { BadgeVariant } from "@/components/kit/badge";
import { queryOptions, useQuery } from "@tanstack/react-query";
import {
  ArrowUpRight,
  Ban,
  ScanEye,
  Dices,
  SearchX,
  Unplug,
  GitCompareArrows,
  BellRing,
  Bot,
  Calendar,
  Rocket,
  CircleArrowUp,
  Container,
  Cpu,
  DatabaseBackup,
  Earth,
  Gauge,
  Globe,
  HardDrive,
  LogIn,
  MemoryStick,
  ShieldAlert,
  ShieldBan,
  ShieldCheck,
  ShieldOff,
  Bug,
  Timer,
  TriangleAlert,
  Waypoints,
  ServerCog,
  ServerOff,
  HeartPulse,
  Hourglass,
  type LucideIcon,
  PackageCheck,
  Power,
  Bomb,
  FlaskConical,
  SquareTerminal,
  Terminal,
  KeyRound,
  KeySquare,
  Clock,
  ServerCrash,
  UserCog,
  Boxes,
} from "lucide-react";
import { getAlertAi, getAlerts, type AlertRule } from "@/api/gen";

export function alertsQuery() {
  return queryOptions({
    queryKey: ["alerts"],
    queryFn: async () => (await getAlerts()).data,
    refetchInterval: 60_000,
  });
}

export function alertAIQuery() {
  return queryOptions({
    queryKey: ["alerts", "ai"],
    queryFn: async () => (await getAlertAi()).data,
  });
}

type Translate = (key: never) => string;

export function kindName(t: Translate, kind: string) {
  return kind === "metric" ? t("alerts.ai.metric" as never) : t(`alerts.choices.${kind}` as never);
}

export function useFiringCount() {
  const q = useQuery(alertsQuery());
  return q.data?.firing.length ?? 0;
}

export const severityVariant: Record<string, BadgeVariant> = {
  critical: "danger",
  warning: "warning",
  info: "muted",
};

export const severityTones: Record<string, string> = {
  critical: "bg-destructive-bg text-destructive-fg border-destructive-border",
  warning: "bg-warning-bg text-warning-fg border-warning-border",
  info: "bg-muted text-muted-foreground border-border",
};

export const kindIcons: Record<string, LucideIcon> = {
  metric: Gauge,
  disk: HardDrive,
  cert: ShieldCheck,
  site_down: Globe,
  site_5xx: TriangleAlert,
  site_p95: Timer,
  new_country: Earth,
  container_restarts: Container,
  container_unhealthy: Container,
  container_oom: MemoryStick,
  backup: DatabaseBackup,
  cron: Calendar,
  deploy: Rocket,
  login: LogIn,
  autoban: ShieldAlert,
  process: Cpu,
  mesh_peer: Waypoints,
  node_offline: ServerOff,
  controller_outdated: ServerCog,
  upstream_health: HeartPulse,
  pg_pool_wait: Hourglass,
  pg_repl_lag: Timer,
  os_updates: CircleArrowUp,
  library_updates: PackageCheck,
  container_updates: Boxes,
  mcp_approval: Bot,
  vuln: Bug,
  vuln_action: ShieldOff,
  drift: GitCompareArrows,
  egress_new: ArrowUpRight,
  egress_no_dns: Unplug,
  egress_block: Ban,
  runtime: ScanEye,
  edge_denied: ShieldBan,
  dns_nxdomain: SearchX,
  dns_entropy: Dices,
  reboot: Power,
  panel_crash: Bomb,
  dev_settings: FlaskConical,
  console_reset: SquareTerminal,
  passkey_fallback: KeyRound,
  time_sync: Clock,
  host_units: ServerCrash,
  account_change: UserCog,
  ssh_login: Terminal,
  token_new_ip: KeySquare,
};

export const fallbackIcon = BellRing;
export function ruleThreshold(rules: AlertRule[] | undefined, metric: string) {
  const r = rules?.find(
    (x) => x.enabled && x.kind === "metric" && x.params.metric === metric && x.params.op === ">",
  );
  return r?.params.threshold;
}

export function diskThreshold(rules: AlertRule[] | undefined) {
  return rules?.find((x) => x.enabled && x.kind === "disk" && !x.params.target)?.params.threshold;
}
