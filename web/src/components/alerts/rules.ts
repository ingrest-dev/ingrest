import type { AlertChannel, AlertRule } from "@/api/gen";

export type Choice =
  | "cpu"
  | "mem"
  | "load1"
  | "load15"
  | "iowait"
  | "swap"
  | "net_rx"
  | "net_tx"
  | "disk_read"
  | "disk_write"
  | "http_req"
  | "http_5xx"
  | "conntrack"
  | "disk"
  | "cert"
  | "site_down"
  | "site_5xx"
  | "site_p95"
  | "new_country"
  | "container_restarts"
  | "container_unhealthy"
  | "container_oom"
  | "backup"
  | "cron"
  | "deploy"
  | "login"
  | "autoban"
  | "process"
  | "mesh_peer"
  | "node_offline"
  | "controller_outdated"
  | "upstream_health"
  | "pg_pool_wait"
  | "pg_repl_lag"
  | "os_updates"
  | "library_updates"
  | "mcp_approval"
  | "vuln"
  | "vuln_action"
  | "drift"
  | "egress_new"
  | "egress_no_dns"
  | "egress_block"
  | "runtime"
  | "dns_nxdomain"
  | "dns_entropy"
  | "reboot"
  | "panel_crash"
  | "dev_settings"
  | "console_reset"
  | "passkey_fallback"
  | "container_updates"
  | "time_sync"
  | "host_units"
  | "account_change"
  | "ssh_login"
  | "edge_denied"
  | "token_new_ip";

export const metricKinds: Choice[] = [
  "cpu",
  "mem",
  "load1",
  "load15",
  "iowait",
  "swap",
  "net_rx",
  "net_tx",
  "disk_read",
  "disk_write",
  "http_req",
  "http_5xx",
  "conntrack",
];

export type KindGroup =
  | "host"
  | "disk"
  | "sites"
  | "containers"
  | "backups"
  | "postgres"
  | "security"
  | "outbound"
  | "updates"
  | "nodes"
  | "panel";

export const kindGroups: [KindGroup, Choice[]][] = [
  [
    "host",
    [
      "cpu",
      "mem",
      "load1",
      "load15",
      "iowait",
      "swap",
      "net_rx",
      "net_tx",
      "conntrack",
      "process",
      "host_units",
      "time_sync",
      "reboot",
    ],
  ],
  ["disk", ["disk", "disk_read", "disk_write"]],
  [
    "sites",
    [
      "http_req",
      "http_5xx",
      "site_down",
      "site_5xx",
      "site_p95",
      "new_country",
      "cert",
      "upstream_health",
    ],
  ],
  ["containers", ["container_restarts", "container_unhealthy", "container_oom", "deploy"]],
  ["backups", ["backup", "cron"]],
  ["postgres", ["pg_pool_wait", "pg_repl_lag"]],
  [
    "security",
    [
      "login",
      "ssh_login",
      "account_change",
      "token_new_ip",
      "autoban",
      "runtime",
      "edge_denied",
      "drift",
      "console_reset",
      "passkey_fallback",
    ],
  ],
  ["outbound", ["egress_new", "egress_no_dns", "egress_block", "dns_nxdomain", "dns_entropy"]],
  ["updates", ["os_updates", "library_updates", "container_updates", "vuln", "vuln_action"]],
  ["nodes", ["node_offline", "controller_outdated", "mesh_peer"]],
  ["panel", ["panel_crash", "dev_settings", "mcp_approval"]],
];

export const metricUnits: Record<string, string> = {
  cpu: "%",
  iowait: "%",
  mem: "%",
  swap: "%",
  load1: "",
  load15: "",
  net_rx: "Mbit/s",
  net_tx: "Mbit/s",
  disk_read: "MB/s",
  disk_write: "MB/s",
  http_req: "/s",
  http_5xx: "/s",
  conntrack: "%",
};

type Defaults = {
  op?: ">" | "<";
  threshold?: number;
  window?: number;
  severity: "info" | "warning" | "critical";
};

export const kindDefaults: Record<Choice, Defaults> = {
  cpu: { threshold: 90, window: 300, severity: "warning" },
  mem: { threshold: 90, window: 300, severity: "warning" },
  load1: { threshold: 8, window: 300, severity: "warning" },
  load15: { threshold: 4, window: 900, severity: "warning" },
  iowait: { threshold: 30, window: 300, severity: "warning" },
  swap: { threshold: 50, window: 900, severity: "warning" },
  net_rx: { threshold: 500, window: 300, severity: "info" },
  net_tx: { threshold: 500, window: 300, severity: "info" },
  disk_read: { threshold: 200, window: 300, severity: "info" },
  disk_write: { threshold: 200, window: 300, severity: "info" },
  http_req: { threshold: 500, window: 300, severity: "info" },
  http_5xx: { threshold: 1, window: 300, severity: "warning" },
  conntrack: { threshold: 80, window: 60, severity: "critical" },
  disk: { threshold: 85, severity: "critical" },
  cert: { threshold: 14, severity: "warning" },
  site_down: { window: 120, severity: "critical" },
  site_5xx: { threshold: 2, window: 300, severity: "warning" },
  site_p95: { threshold: 2000, window: 300, severity: "warning" },
  new_country: { threshold: 20, severity: "info" },
  container_restarts: { threshold: 3, severity: "critical" },
  container_unhealthy: { window: 120, severity: "warning" },
  container_oom: { severity: "warning" },
  backup: { threshold: 26, severity: "critical" },
  cron: { severity: "warning" },
  deploy: { severity: "warning" },
  login: { severity: "info" },
  autoban: { threshold: 20, severity: "info" },
  process: { window: 60, severity: "warning" },
  mesh_peer: { window: 300, severity: "warning" },
  node_offline: { window: 300, severity: "warning" },
  controller_outdated: { severity: "warning" },
  upstream_health: { window: 60, severity: "warning" },
  pg_pool_wait: { threshold: 5, window: 120, severity: "warning" },
  pg_repl_lag: { threshold: 30, window: 120, severity: "warning" },
  os_updates: { threshold: 0, severity: "info" },
  library_updates: { severity: "info" },
  container_updates: { severity: "info" },
  mcp_approval: { severity: "warning" },
  vuln: { severity: "warning" },
  vuln_action: { severity: "critical" },
  drift: { severity: "warning" },
  egress_new: { severity: "warning" },
  egress_no_dns: { severity: "warning" },
  egress_block: { severity: "critical" },
  runtime: { severity: "critical" },
  edge_denied: { severity: "critical" },
  dns_nxdomain: { severity: "warning" },
  dns_entropy: { severity: "warning" },
  reboot: { severity: "warning" },
  panel_crash: { severity: "warning" },
  dev_settings: { severity: "critical" },
  console_reset: { severity: "critical" },
  passkey_fallback: { severity: "critical" },
  time_sync: { window: 900, severity: "warning" },
  host_units: { window: 120, severity: "warning" },
  account_change: { severity: "warning" },
  ssh_login: { severity: "warning" },
  token_new_ip: { severity: "warning" },
};

type T = (key: string, args?: Record<string, unknown>) => string;

export function ruleLabel(t: T, r: AlertRule) {
  if (r.name) return r.name;
  return t(`alerts.choices.${r.kind === "metric" ? r.params.metric : r.kind}`);
}

export function ruleScope(t: T, r: AlertRule) {
  if (r.params.target) return r.params.target;
  return t(`alerts.scopes.${r.kind === "metric" ? "host" : r.kind}`);
}

const severityOrder = ["info", "warning", "critical"];

function subscribed(minSeverity: string, severity: string) {
  const lo = severityOrder.indexOf(minSeverity);
  return lo >= 0 && severityOrder.indexOf(severity) >= lo;
}

export type RuleTarget = { channel: AlertChannel; direct: boolean };

export function ruleTargets(
  rule: Pick<AlertRule, "channels" | "channels_only">,
  severity: string,
  channels: AlertChannel[],
): RuleTarget[] {
  return channels.flatMap((channel) => {
    const direct = rule.channels.includes(channel.id);
    const bySeverity =
      !rule.channels_only && channel.enabled && subscribed(channel.min_severity, severity);
    return direct || bySeverity ? [{ channel, direct }] : [];
  });
}
