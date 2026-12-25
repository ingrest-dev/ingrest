import { Tile } from "@/components/kit/tile";
import { TextButton, TextLink } from "@/components/kit/text-button";
import EmptyRow from "@/components/EmptyRow";
import { type ElementType, useState } from "react";
import { useTranslation } from "react-i18next";
import { RouterLink, useRouter } from "@/lib/nav";
import { useNow } from "@/lib/hooks";
import { currentLocale, tx } from "@/i18n";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import {
  Archive,
  ArrowDownUp,
  BrickWall,
  Bug,
  CircleX,
  Cpu,
  HardDrive,
  MemoryStick,
  ChevronDown,
  ChevronRight,
  CircleArrowUp,
  CircleCheck,
  Copy,
  Globe,
  RefreshCw,
  ServerCrash,
  ShieldAlert,
  TriangleAlert,
} from "lucide-react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import {
  getMetrics,
  getShieldOverview,
  getSiteMetrics,
  listAudit,
  listJobs,
  type Sample,
} from "@/api/gen";
import {
  alertsQuery,
  diskThreshold,
  fallbackIcon,
  kindIcons,
  ruleThreshold,
} from "@/components/alerts/alerts";
import { Progress } from "@/components/ui/progress";
import { certDays, certTitle, certTone, EXPIRY_WARN_DAYS } from "@/components/certs/cert";
import { formatBytes, updatesQuery } from "@/components/containers/ctr";
import { formatRun } from "@/components/cron/cron";
import MetricChart from "@/components/metrics/MetricChart";
import SparkBars from "@/components/metrics/SparkBars";
import { mbit, pick, round, type Point } from "@/components/metrics/metrics";
import SegmentedControl from "@/components/SegmentedControl";
import { useSubscription } from "@/composables/realtime";
import PageHeader from "@/components/PageHeader";
import { auditSubject, sourceIcons } from "@/components/settings/audit";
import ExternalAddressHint from "@/components/settings/ExternalAddressHint";
import { mainAddress } from "@/components/settings/externalAddress";
import { useExternalAddress } from "@/composables/externalAddress";
import { hasIssue, primaryDomain, siteTone, sourceText, tlsState } from "@/components/sites/site";
import StatusDot from "@/components/StatusDot";
import ListCard from "@/components/ListCard";
import SegmentBar from "@/components/SegmentBar";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDate, formatRelative } from "@/composables/datetime";
import { copyText } from "@/composables/feedback";
import { jobLabel, useJobTarget } from "@/composables/jobs";
import { jobTones } from "@/composables/jobStatus";
import { queries } from "@/queries";
import { useCurrentNode } from "@/composables/node";
import { useNodes, useNodeTitle } from "@/composables/nodeSwitch";
import { RowButton } from "@/components/kit/row-button";

type Tone = "err" | "warn" | "info";
interface Attention {
  key: string;
  icon: ElementType;
  tone: Tone;
  title: string;
  desc?: string;
  to?: string;
  action?: string;
  at?: string;
}
const DAY_MS = 86_400_000;

export default function DashboardPage() {
  const { t } = useTranslation();
  const router = useRouter();
  const locale = currentLocale();
  const now = useNow(60_000);
  const node = useCurrentNode();
  const sites = useQuery(queries.sites());
  const certs = useQuery(queries.certificates());
  const webServer = useQuery(queries.webServer());
  const firewall = useQuery(queries.firewall());
  const jobs = useQuery({
    queryKey: ["jobs", "recent", 20],
    queryFn: async () =>
      (
        await listJobs({
          query: {
            limit: 20,
          },
        })
      ).data.items,
  });
  const updates = useQuery(updatesQuery());
  const vulns = useQuery(queries.vulns());
  const audit = useQuery({
    queryKey: ["audit", "recent"],
    queryFn: async () =>
      (
        await listAudit({
          query: {
            limit: 8,
          },
        })
      ).data.items,
  });
  const [range, setRange] = useState<"1h" | "24h" | "7d">("1h");
  const metrics = useQuery({
    queryKey: ["metrics", range],
    queryFn: async () =>
      (
        await getMetrics({
          query: {
            range,
          },
        })
      ).data,
    refetchInterval: 60_000,
    placeholderData: keepPreviousData,
  });
  const siteMetrics = useQuery({
    queryKey: ["metrics", "sites", range],
    queryFn: async () =>
      (
        await getSiteMetrics({
          query: {
            range,
          },
        })
      ).data.items,
    refetchInterval: 60_000,
    placeholderData: keepPreviousData,
  });
  const alerts = useQuery(alertsQuery());
  const ctrList = useQuery(queries.containers());
  const backups = useQuery(queries.backups());
  const shield = useQuery(queries.shield());
  const shieldStats = useQuery({
    queryKey: ["shield-overview", 24],
    queryFn: async () =>
      (
        await getShieldOverview({
          query: {
            hours: 24,
          },
        })
      ).data,
    refetchInterval: 60_000,
  });
  const shieldRules = (() => {
    const names = new Map<string, string>([
      ["challenge", t("shield.challenge.siteRule")],
      ...(shield.data?.rules ?? []).map((r) => [r.id, r.name] as [string, string]),
    ]);
    const hits = (shieldStats.data?.rule_hits ?? [])
      .filter((h) => h.hits > 0 && names.has(h.rule_id))
      .slice(0, 4);
    const max = Math.max(1, ...hits.map((h) => h.hits));
    return hits.map((h) => ({
      id: h.rule_id,
      name: names.get(h.rule_id)!,
      hits: h.hits,
      width: `${Math.max(2, (h.hits / max) * 100)}%`,
    }));
  })();
  const [live, setLive] = useState<Sample | null>(null);
  useSubscription("metrics", (_, d) => {
    setLive(d);
  });
  const jobTarget = useJobTarget();
  const host = node.data?.host;
  const title = useNodeTitle();
  const external = useExternalAddress();
  const subtitle = (() => {
    const h = host;
    if (!h) return "";
    return [
      title !== h.hostname && h.hostname,
      `${h.platform} ${h.version}`.trim(),
      mainAddress(h.addrs, external.view?.address),
      t("dashboard.uptime", {
        time: uptime(h.uptime_seconds),
      }),
      node.data?.version ? `ingrest ${node.data.version}` : "",
    ]
      .filter(Boolean)
      .join(" · ");
  })();
  function uptime(seconds: number) {
    const d = Math.floor(seconds / 86400);
    const h = Math.floor((seconds % 86400) / 3600);
    return d ? t("dashboard.days", { count: d }) : t("dashboard.hours", { count: h });
  }
  const certMap = new Map((certs.data ?? []).map((c) => [c.id, c]));
  const downSites = new Set(
    (alerts.data?.firing ?? [])
      .filter((i) => i.rule_kind === "site_down")
      .map((i) => (i.link ?? "").replace("/sites/", "")),
  );
  const siteRows = (sites.data ?? [])
    .map((site) => {
      const tls = tlsState(site, certMap);
      const down = site.enabled && downSites.has(site.id);
      return {
        site,
        tls,
        tone: down ? ("err" as const) : siteTone(site, tls),
        issue: down || hasIssue(site, tls),
        domain: primaryDomain(site),
        source: sourceText(site),
      };
    })
    .sort((a, b) => Number(b.issue) - Number(a.issue) || a.domain.localeCompare(b.domain));
  const runtimes = (node.data?.runtimes ?? []).filter((r) => !r.error);
  const ranges = (["1h", "24h", "7d"] as const).map((v) => ({
    value: v,
    label: t(`metrics.ranges.${v}`),
  }));
  const sample = live ?? metrics.data?.sample ?? null;
  const rootMount = (() => {
    const ms = metrics.data?.mounts ?? [];
    return ms.find((m) => m.path === "/") ?? ms[0];
  })();
  const n = (v?: number) =>
    v === undefined ? "—" : round(v).replace(".", locale === "ru" ? "," : ".");
  const resources = (() => {
    const s = metrics.data?.series;
    const smp = sample;
    const root = rootMount;
    const memTotal = smp?.mem_total ?? 0;
    const rules = alerts.data?.rules;
    const usage = (pct: number | undefined, limit: number | undefined) =>
      pct === undefined ? undefined : { pct, hot: limit !== undefined && pct > limit };
    const net: Point[] = pick(s, "host.net.rx", 8 / 1e6).map(([ts, v]) => [
      ts,
      v + (pick(s, "host.net.tx", 8 / 1e6).find((p) => p[0] === ts)?.[1] ?? 0),
    ]);
    return [
      {
        key: "cpu",
        icon: Cpu,
        label: t("metrics.cpu"),
        meta: smp ? `load ${n(smp.load1)}` : "",
        value: n(smp?.cpu),
        unit: smp ? "%" : "",
        points: pick(s, "host.cpu"),
        max: 100,
        usage: usage(smp?.cpu, ruleThreshold(rules, "cpu")),
      },
      {
        key: "mem",
        icon: MemoryStick,
        label: t("metrics.memory"),
        meta: smp ? `swap ${smp.swap_total ? formatBytes(smp.swap_used) : "0"}` : "",
        value: n(smp ? smp.mem_used / 1024 ** 3 : undefined),
        unit: smp ? t("dashboard.res.ofGb", { n: Math.round(memTotal / 1024 ** 3) }) : "",
        points: pick(s, "host.mem.used", 1 / 1024 ** 3),
        max: memTotal / 1024 ** 3 || undefined,
        usage: usage(
          smp && memTotal ? (smp.mem_used / memTotal) * 100 : undefined,
          ruleThreshold(rules, "mem"),
        ),
      },
      {
        key: "disk",
        icon: HardDrive,
        label: t("dashboard.res.disk"),
        meta: root?.days
          ? t("dashboard.res.fill", { count: Math.max(1, Math.round(root.days)) })
          : (root?.path ?? ""),
        value: root ? n(root.used / 1024 ** 3) : "—",
        unit: root
          ? t("dashboard.res.ofGb", { n: Math.round((root.used + root.free) / 1024 ** 3) })
          : "",
        points: root ? pick(s, `fs:${root.path}`, 1 / 1024 ** 3) : [],
        max: root ? (root.used + root.free) / 1024 ** 3 : undefined,
        usage: usage(
          root && root.used + root.free > 0
            ? (root.used / (root.used + root.free)) * 100
            : undefined,
          diskThreshold(rules),
        ),
      },
      {
        key: "net",
        icon: ArrowDownUp,
        label: t("metrics.network"),
        meta: smp ? `↑ ${n(mbit(smp.net_tx))}` : "",
        value: n(smp ? mbit(smp.net_rx + smp.net_tx) : undefined),
        unit: smp ? t("metrics.mbit") : "",
        points: net,
        max: undefined,
        usage: undefined,
      },
    ];
  })();
  const span = {
    from: metrics.data?.from ?? 0,
    to: metrics.data?.to ?? 0,
    step: metrics.data?.step ?? 60,
  };
  const firing = alerts.data?.firing ?? [];
  const ctrSummary = (() => {
    const list = ctrList.data ?? [];
    const loop = list.filter((c) => c.restart_loop || c.state === "restarting").length;
    const unhealthy = list.filter(
      (c) => c.health === "unhealthy" && !(c.restart_loop || c.state === "restarting"),
    ).length;
    const running = list.filter((c) => c.state === "running" && c.health !== "unhealthy").length;
    const stopped = list.length - running - unhealthy - loop;
    return {
      total: list.length,
      running,
      unhealthy,
      loop,
      stopped,
    };
  })();
  const backupSets = (backups.data?.sets ?? []).filter((x) => x.enabled);
  const nextBackup = backupSets
    .map((x) => x.next_run)
    .filter((v): v is string => !!v)
    .sort()[0];
  const siteStats = new Map((siteMetrics.data ?? []).map((m) => [m.site, m]));
  const siteTable = siteRows
    .map((r) => ({
      ...r,
      stats: siteStats.get(r.site.name),
    }))
    .sort(
      (a, b) =>
        Number(b.issue) - Number(a.issue) ||
        (b.stats?.requests ?? 0) - (a.stats?.requests ?? 0) ||
        a.domain.localeCompare(b.domain),
    )
    .slice(0, 8);
  const totalPerMinute = (siteMetrics.data ?? []).reduce((a, m) => a + m.per_minute, 0);
  const attention: Attention[] = (() => {
    const out: Attention[] = [];
    const certIncidents = new Set<string>();
    for (const i of firing) {
      if (i.rule_kind === "cert") certIncidents.add(i.key);
      out.push({
        key: `inc-${i.id}`,
        icon: kindIcons[i.rule_kind] ?? fallbackIcon,
        tone: i.severity === "critical" ? "err" : i.severity === "warning" ? "warn" : "info",
        title: i.title,
        desc: i.detail,
        to: i.link || "/alerts",
        action: t("dashboard.att.open"),
        at: i.started_at,
      });
    }
    const fw = firewall.data;
    if (fw?.pending) {
      out.push({
        key: "fw",
        icon: BrickWall,
        tone: "warn",
        title: t("dashboard.att.firewall"),
        desc: t("dashboard.att.firewallDesc", {
          at: formatRelative(fw.pending.deadline),
        }),
        to: "/firewall",
        action: t("dashboard.att.open"),
      });
    }
    const a = webServer.data;
    if (a && !a.deployed)
      out.push({
        key: "webserver",
        icon: Globe,
        tone: "info",
        title: t("dashboard.att.webMissing"),
        desc: t("dashboard.att.webMissingDesc"),
        to: "/webserver",
        action: t("dashboard.att.open"),
      });
    else if (a && !a.healthy)
      out.push({
        key: "webserver",
        icon: Globe,
        tone: "err",
        title: t("dashboard.att.webDown"),
        desc: a.error,
        to: "/webserver",
        action: t("dashboard.att.open"),
      });
    else if (a?.update_available)
      out.push({
        key: "webserver",
        icon: RefreshCw,
        tone: "info",
        title: t("dashboard.att.webUpdate"),
        desc: a.desired_image,
        to: "/webserver",
        action: t("dashboard.att.update"),
      });
    else if (a?.image_update)
      out.push({
        key: "webserver",
        icon: RefreshCw,
        tone: "info",
        title: t("dashboard.att.webImage"),
        desc: a.desired_image,
        to: "/updates",
        action: t("dashboard.att.open"),
      });
    for (const c of certs.data ?? []) {
      if (certIncidents.has(c.id)) continue;
      const tone = certTone(c);
      const days = certDays(c);
      if (
        tone !== "err" &&
        tone !== "warn" &&
        !(days !== undefined && days < EXPIRY_WARN_DAYS && c.source !== "acme")
      )
        continue;
      const name = certTitle(c);
      const title =
        c.status === "failed" && !c.not_after
          ? t("dashboard.att.certFailed", {
              name,
            })
          : days !== undefined && days < 0
            ? t("dashboard.att.certExpired", {
                name,
              })
            : t("dashboard.att.certExpiring", { count: days ?? 0, name });
      out.push({
        key: `cert-${c.id}`,
        icon: ShieldAlert,
        tone: tone === "err" ? "err" : "warn",
        title,
        desc: c.last_error,
        to: "/certificates",
        action: t("dashboard.att.fix"),
      });
    }
    const since = now - DAY_MS;
    for (const j of jobs.data ?? []) {
      if (j.status !== "failed" || Date.parse(j.finished_at ?? j.created_at) < since) continue;
      out.push({
        key: `job-${j.id}`,
        icon: TriangleAlert,
        tone: "err",
        title: t("dashboard.att.jobFailed", {
          kind: jobLabel(j.kind),
        }),
        desc: [jobTarget(j.target), j.error].filter(Boolean).join(" · "),
        to: `/jobs/${j.id}`,
        action: t("dashboard.att.log"),
        at: j.finished_at ?? j.created_at,
      });
    }
    const vc = vulns.data?.open_runtime;
    if (vc && (vc.critical || vc.high))
      out.push({
        key: "vulns",
        icon: Bug,
        tone: vc.critical ? "err" : "warn",
        title: t("vulns.attention", { n: vc.critical + vc.high }),
        desc: t("vulns.attentionDesc", {
          critical: vc.critical,
          high: vc.high,
        }),
        to: "/vulns",
        action: t("dashboard.att.open"),
      });
    const pending = (updates.data?.items ?? []).filter(
      (i) => i.status === "update" || i.status === "pulled",
    );
    if (pending.length) {
      const byImage = new Map<string, number>();
      for (const i of pending) byImage.set(i.image, (byImage.get(i.image) ?? 0) + 1);
      out.push({
        key: "updates",
        icon: CircleArrowUp,
        tone: "info",
        title: t("updates.attention", { n: pending.length }),
        desc: [...byImage].map(([img, n]) => (n > 1 ? `${img} (×${n})` : img)).join(", "),
        to: "/containers#updates",
        action: t("updates.apply"),
      });
    }
    for (const r of node.data?.runtimes ?? []) {
      if (r.error)
        out.push({
          key: `rt-${r.socket}`,
          icon: ServerCrash,
          tone: "err",
          title: t("dashboard.att.runtime", {
            name: r.kind || r.socket,
          }),
          desc: r.error,
        });
    }
    return out;
  })();
  const toneRank: Record<Tone, number> = {
    err: 0,
    warn: 1,
    info: 2,
  };
  const ATT_LIMIT = 5;
  const [attAll, setAttAll] = useState(false);
  const attSorted = [...attention].sort((a, b) => toneRank[a.tone] - toneRank[b.tone]);
  const attShown = attAll ? attSorted : attSorted.slice(0, ATT_LIMIT);
  const attCounts = (["err", "warn", "info"] as const)
    .map((tone) => ({
      tone,
      n: attention.filter((a) => a.tone === tone).length,
    }))
    .filter((x) => x.n);
  const toneDot: Record<Tone, string> = {
    err: "bg-destructive",
    warn: "bg-warning",
    info: "bg-muted-foreground/40",
  };
  const toneIcon: Record<Tone, string> = {
    err: "text-destructive-fg",
    warn: "text-warning-fg",
    info: "text-muted-foreground",
  };
  function tidy(text?: string) {
    if (!text) return "";
    return text
      .replace(/https?:\/\/\S+/g, "")
      .replace(/urn:ietf:params:acme:error:/g, "")
      .replace(/\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/g, "")
      .replace(/\s*::\s*/g, " · ")
      .replace(/(\s*·\s*)+/g, " · ")
      .replace(/^\s*·\s*|\s*·\s*$/g, "")
      .replace(/\s+/g, " ")
      .trim();
  }
  const loadingAttention = [certs, webServer, firewall, jobs, node].some((q) => q.isPending);
  const recentJobs = (jobs.data ?? []).slice(0, 5);
  const gb = (bytes: number) => t("dashboard.memoryGb", { n: n(bytes / 1024 ** 3) });
  const cpuName = (model: string) =>
    model.replace(/\s+(w\/|with)\s.*$/i, "").replace(/\s+\d+-Core Processor$/i, "");
  const server = (() => {
    const h = host;
    if (!h) return null;
    const s = sample;
    const rows: {
      key: string;
      label: string;
      value: string;
      copy?: boolean;
    }[] = [
      {
        key: "os",
        label: t("dashboard.server.os"),
        value: `${h.platform} ${h.version}`.trim(),
      },
      {
        key: "kernel",
        label: t("dashboard.server.kernel"),
        value: h.kernel,
      },
      {
        key: "cpu",
        label: "CPU",
        value: [
          h.cpu_model ? cpuName(h.cpu_model) : h.arch,
          t("dashboard.cpus", { n: h.cpus }),
        ].join(" · "),
      },
      {
        key: "mem",
        label: t("metrics.memory"),
        value: s ? `${n(s.mem_used / 1024 ** 3)} / ${gb(h.memory_total)}` : gb(h.memory_total),
      },
      {
        key: "swap",
        label: "Swap",
        value: h.swap_total
          ? `${s ? n(s.swap_used / 1024 ** 3) : "—"} / ${gb(h.swap_total)}`
          : t("dashboard.server.none"),
      },
      {
        key: "load",
        label: t("dashboard.server.load"),
        value: s ? [s.load1, s.load5, s.load15].map((v) => n(v)).join(" · ") : "—",
      },
      {
        key: "up",
        label: t("dashboard.server.uptime"),
        value: [uptime(h.uptime_seconds), h.virtualization].filter(Boolean).join(" · "),
      },
      ...(external.view?.address
        ? [
            {
              key: "external",
              label: t("dashboard.server.external"),
              value: external.view.address,
              copy: true,
            },
          ]
        : []),
      ...h.addrs.slice(0, 4).map((x) => ({
        key: x.addr,
        label: x.iface,
        value: x.addr,
        copy: true,
      })),
    ];
    return rows;
  })();
  const nodes = useNodes();
  const nodeNames = new Map((nodes.data ?? []).map((x) => [x.id, x.name]));
  const activity = (audit.data ?? []).map((e) => {
    const subject = auditSubject(e);
    return {
      ...e,
      subject: nodeNames.get(subject) ?? subject,
    };
  });
  const ctrParts = (
    [
      ["running", "bg-success"],
      ["unhealthy", "bg-warning"],
      ["loop", "bg-destructive"],
      ["stopped", "bg-muted-foreground/20"],
    ] as const
  ).map(([key, cls]) => ({
    key,
    cls,
    value: ctrSummary[key],
    label: t(`dashboard.containers.${key}`),
    text: String(ctrSummary[key]),
  }));
  const runtimeRows = runtimes.map((r) => ({
    key: r.socket,
    name: r.kind ? "Docker" : r.socket,
    version: r.version,
    user: r.user,
    socket: r.socket,
    running: r.containers_running,
    total: r.containers,
  }));
  return (
    <>
      <PageHeader title={title || t("dashboard.title")} subtitle={subtitle}>
        <SegmentedControl value={range} onValueChange={setRange} options={ranges} />
      </PageHeader>
      <div
        data-slot="resource-tiles"
        className="grid grid-cols-2 gap-3 sm:grid-cols-[repeat(auto-fit,minmax(220px,1fr))] sm:gap-4"
      >
        {resources.map((k) => (
          <Tile
            key={k.key}
            data-key={k.key}
            className="min-w-0 gap-0 py-0"
            render={<RouterLink to={k.key === "disk" ? "/disk" : "/metrics"} />}
          >
            <div className="flex flex-col gap-3 px-4 pt-4">
              <div className="flex min-w-0 items-center gap-2">
                <span className="bg-muted flex size-6 shrink-0 items-center justify-center rounded-md">
                  <Dynamic is={k.icon} className="size-3.5" />
                </span>
                <span className="shrink-0 font-medium">{k.label}</span>
                <span className="text-muted-foreground ml-auto truncate text-xs max-sm:hidden">
                  {k.meta}
                </span>
              </div>
              <div className="flex min-w-0 items-baseline gap-1.5">
                <span className="truncate text-2xl leading-none font-semibold tracking-tight tabular-nums">
                  {metrics.isPending ? "—" : k.value}
                </span>
                <span className="text-muted-foreground truncate text-xs">{k.unit}</span>
                {k.usage ? (
                  <span
                    data-slot="tile-pct"
                    className={cn([
                      "ml-auto shrink-0 text-xs font-medium tabular-nums",
                      k.usage.hot ? "text-warning-fg" : "text-muted-foreground",
                    ])}
                  >
                    {Math.round(k.usage.pct)}%
                  </span>
                ) : null}
              </div>
              <Progress
                aria-label={k.usage ? `${Math.round(k.usage.pct)}%` : undefined}
                aria-hidden={k.usage ? undefined : true}
                value={k.usage?.pct ?? 0}
                className={cn([
                  !k.usage && "invisible",
                  k.usage?.hot && "**:data-[slot=progress-indicator]:bg-warning",
                ])}
              />
            </div>
            <div className="mt-3">
              {metrics.isPending ? (
                <Skeleton className="h-14 rounded-none" />
              ) : (
                <MetricChart
                  series={[
                    {
                      label: k.label,
                      points: k.points,
                      tone: "primary",
                    },
                  ]}
                  from={span.from}
                  to={span.to}
                  step={span.step}
                  max={k.max}
                  height={56}
                  axis={false}
                  format={n}
                />
              )}
            </div>
          </Tile>
        ))}
      </div>
      <div className="grid items-start gap-x-4 gap-y-6 text-sm lg:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
        <div className="flex min-w-0 flex-col gap-6">
          <ListCard
            title={<>{t("dashboard.att.title")}</>}
            description={
              attCounts.length ? (
                <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
                  {attCounts.map((c) => (
                    <span key={c.tone} className="flex items-center gap-1.5">
                      <span className={cn(["size-1.5 rounded-full", toneDot[c.tone]])} />
                      {t(`dashboard.att.tones.${c.tone}`, { count: c.n })}
                    </span>
                  ))}
                </span>
              ) : undefined
            }
            action={
              <RouterLink
                to="/alerts"
                className="text-muted-foreground hover:text-foreground text-xs"
              >
                {t("dashboard.att.allAlerts")}
              </RouterLink>
            }
          >
            {loadingAttention ? (
              <Skeleton className="m-4 h-10" />
            ) : !attention.length ? (
              <EmptyRow className="py-4" icon={<CircleCheck className="text-success" />}>
                {t("dashboard.att.none")}
              </EmptyRow>
            ) : (
              <>
                {attShown.map((a) => (
                  <Dynamic
                    is={a.to ? RouterLink : "div"}
                    key={a.key}
                    to={a.to}
                    title={a.desc}
                    className="group border-accent flex h-10 items-center gap-3 border-b px-4 transition-colors last:border-b-0 [&[href]]:hover:bg-muted/50 focus-visible:ring-ring/50 outline-none focus-visible:ring-3 focus-visible:ring-inset"
                  >
                    <Dynamic is={a.icon} className={cn(["size-4 shrink-0", toneIcon[a.tone]])} />
                    <span className="min-w-0 flex-1 truncate text-xs">
                      <span className="font-medium">{a.title}</span>
                      {tidy(a.desc) && (
                        <span className="text-muted-foreground ml-2">{tidy(a.desc)}</span>
                      )}
                    </span>
                    {a.at && (
                      <span className="text-muted-foreground shrink-0 text-xs whitespace-nowrap">
                        {formatRelative(a.at)}
                      </span>
                    )}
                    {a.to && (
                      <ChevronRight className="text-muted-foreground/70 group-hover:text-foreground size-4 shrink-0 transition-colors" />
                    )}
                  </Dynamic>
                ))}
                {attention.length > ATT_LIMIT && (
                  <RowButton
                    onClick={() => {
                      setAttAll(!attAll);
                    }}
                    className="text-muted-foreground hover:text-foreground hover:bg-muted/50 flex h-9 items-center justify-center gap-1 text-xs transition-colors"
                  >
                    {attAll
                      ? t("dashboard.att.less")
                      : t("dashboard.att.more", { n: attention.length - ATT_LIMIT })}
                    <ChevronDown
                      className={cn(["size-3.5 transition-transform", attAll && "rotate-180"])}
                    />
                  </RowButton>
                )}
              </>
            )}
          </ListCard>
          <ListCard
            title={t("dashboard.sites.title")}
            description={
              <>
                {t("dashboard.sites.summary", { count: siteRows.length })}
                {totalPerMinute > 0 && (
                  <>
                    {" · "}
                    {t("dashboard.sites.perMinute", {
                      n: Math.round(totalPerMinute).toLocaleString(locale),
                    })}
                  </>
                )}
              </>
            }
            action={
              <RouterLink
                to="/sites"
                className="text-muted-foreground hover:text-foreground text-xs"
              >
                {t("dashboard.sites.all")}
              </RouterLink>
            }
          >
            {sites.isPending ? (
              <Skeleton className="m-4 h-24" />
            ) : !siteRows.length ? (
              <EmptyRow className="py-4">
                {t("dashboard.sites.empty")}{" "}
                <TextLink to="/sites">{t("dashboard.sites.create")}</TextLink>
              </EmptyRow>
            ) : (
              <Table className="table-fixed">
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="w-[38%]">{t("dashboard.sites.domain")}</TableHead>
                    <TableHead className="hidden sm:table-cell">
                      {t("dashboard.sites.upstream")}
                    </TableHead>
                    <TableHead className="hidden w-28 md:table-cell">
                      {t("dashboard.sites.traffic")}
                    </TableHead>
                    <TableHead className="w-24 text-right">{t("dashboard.sites.rpm")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {siteTable.map((r) => (
                    <TableRow
                      key={r.site.id}
                      onActivate={() => {
                        void router.push(`/sites/${r.site.id}`);
                      }}
                      className="hover:bg-muted/50 cursor-pointer"
                    >
                      <TableCell>
                        <RouterLink
                          to={`/sites/${r.site.id}`}
                          onClick={(e) => {
                            e.stopPropagation();
                          }}
                          className="flex min-w-0 items-center gap-2.5"
                        >
                          <StatusDot tone={r.tone} />
                          <span className="truncate font-medium">{r.domain}</span>
                          {r.tls && (r.tls.tone === "err" || r.tls.tone === "warn") && (
                            <ShieldAlert
                              {...{ title: r.tls.label }}
                              className={cn([
                                "size-3.5 shrink-0",
                                r.tls.tone === "err" ? "text-destructive" : "text-warning",
                              ])}
                            />
                          )}
                        </RouterLink>
                      </TableCell>
                      <TableCell className="text-muted-foreground hidden truncate font-mono text-xs sm:table-cell">
                        {r.source}
                      </TableCell>
                      <TableCell className="hidden md:table-cell">
                        {!!r.stats?.requests && (
                          <SparkBars values={r.stats.spark} width={96} height={16} />
                        )}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        {r.stats?.requests ? (
                          <span>{n(r.stats.per_minute)}</span>
                        ) : (
                          <span className="text-muted-foreground/70">—</span>
                        )}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </ListCard>
          <ListCard
            title={t("dashboard.activity.title")}
            action={
              <RouterLink
                to="/audit"
                className="text-muted-foreground hover:text-foreground text-xs"
              >
                {t("dashboard.activity.all")}
              </RouterLink>
            }
          >
            {audit.isPending ? (
              <Skeleton className="m-4 h-24" />
            ) : !activity.length ? (
              <EmptyRow className="py-4">{t("dashboard.activity.empty")}</EmptyRow>
            ) : (
              <Table className="table-fixed">
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="w-[22%]">{t("dashboard.activity.who")}</TableHead>
                    <TableHead className="w-[30%]">{t("dashboard.activity.what")}</TableHead>
                    <TableHead className="hidden sm:table-cell">
                      {t("dashboard.activity.object")}
                    </TableHead>
                    <TableHead className="w-32 text-right">
                      {t("dashboard.activity.when")}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {activity.map((e) => (
                    <TableRow key={e.id} className="hover:bg-transparent">
                      <TableCell>
                        <span
                          title={tx(`settings.audit.sources.${e.source}`, { n: e.source })}
                          className="flex min-w-0 items-center gap-2"
                        >
                          <Dynamic
                            is={sourceIcons[e.source] ?? sourceIcons.ui}
                            className="text-muted-foreground size-3.5 shrink-0"
                          />
                          <span className="truncate font-medium">{e.actor || e.source}</span>
                        </span>
                      </TableCell>
                      <TableCell className="truncate font-mono text-xs">
                        {e.operation}
                        {e.status >= 400 && (
                          <span className="text-destructive ml-1.5">{e.status}</span>
                        )}
                      </TableCell>
                      <TableCell className="text-muted-foreground hidden truncate sm:table-cell">
                        {e.subject}
                      </TableCell>
                      <TableCell
                        title={formatDate(e.created_at)}
                        className="text-muted-foreground text-right text-xs"
                      >
                        {formatRelative(e.created_at)}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </ListCard>
          <ListCard
            title={t("dashboard.jobs.title")}
            action={
              <RouterLink
                to="/jobs"
                className="text-muted-foreground hover:text-foreground text-xs"
              >
                {t("dashboard.jobs.all")}
              </RouterLink>
            }
          >
            {jobs.isPending ? (
              <Skeleton className="m-4 h-24" />
            ) : (
              <>
                {recentJobs.map((j) => (
                  <RouterLink
                    key={j.id}
                    to={`/jobs/${j.id}`}
                    className="border-accent hover:bg-muted/50 focus-visible:ring-ring/50 flex items-center gap-2.5 border-b px-4 py-2.5 text-xs transition-colors outline-none last:border-b-0 focus-visible:ring-3 focus-visible:ring-inset"
                  >
                    <StatusDot tone={jobTones[j.status] ?? "off"} />
                    <span className="min-w-0 flex-1 truncate">
                      {jobLabel(j.kind)}
                      {j.target && (
                        <span className="text-muted-foreground">
                          {" · "}
                          {jobTarget(j.target)}
                        </span>
                      )}
                    </span>
                    <span className="text-muted-foreground shrink-0 text-xs whitespace-nowrap">
                      {formatRelative(j.created_at)}
                    </span>
                  </RouterLink>
                ))}
                {!recentJobs.length && (
                  <EmptyRow className="py-4">{t("dashboard.jobs.empty")}</EmptyRow>
                )}
              </>
            )}
          </ListCard>
        </div>
        <div className="flex min-w-0 flex-col gap-6">
          <ListCard title={t("dashboard.server.title")}>
            {!server ? (
              <Skeleton className="m-4 h-40" />
            ) : (
              server.map((r) => (
                <div
                  key={r.key}
                  className="border-accent flex items-baseline gap-3 border-b px-4 py-2.5 text-xs last:border-b-0"
                >
                  <span className="text-muted-foreground w-20 shrink-0 truncate">{r.label}</span>
                  {r.copy ? (
                    <TextButton
                      title={t("common.copy")}
                      onClick={() => {
                        void copyText(r.value);
                      }}
                      className="group text-foreground ml-auto min-w-0 gap-1.5"
                    >
                      <Copy className="text-muted-foreground size-3 opacity-0 transition-opacity group-hover:opacity-100 group-focus-visible:opacity-100" />
                      <span className="truncate font-mono text-xs">{r.value}</span>
                    </TextButton>
                  ) : (
                    <span
                      title={r.value}
                      className="ml-auto min-w-0 truncate text-right tabular-nums"
                    >
                      {r.value}
                    </span>
                  )}
                </div>
              ))
            )}
            {server ? <ExternalAddressHint {...external} /> : null}
          </ListCard>
          <ListCard
            title={t("dashboard.kpi.containers")}
            action={
              <RouterLink
                to="/containers"
                className="text-muted-foreground hover:text-foreground text-xs"
              >
                {t("dashboard.shield.open")}
              </RouterLink>
            }
          >
            {ctrList.isPending ? (
              <Skeleton className="m-4 h-16" />
            ) : (
              <>
                {ctrSummary.total ? (
                  <div className="border-accent flex flex-col gap-2.5 border-b px-4 py-3">
                    <div className="flex items-baseline justify-between gap-2 text-xs">
                      <span>
                        {t("dashboard.containers.running")}{" "}
                        <span className="font-medium tabular-nums">{ctrSummary.running}</span>
                      </span>
                      <span className="text-muted-foreground tabular-nums">
                        {t("dashboard.containers.ofTotal", { n: ctrSummary.total })}
                      </span>
                    </div>
                    <SegmentBar
                      parts={ctrParts}
                      legend={ctrParts.filter((x) => x.key !== "running" && x.value)}
                    />
                  </div>
                ) : runtimes.length ? (
                  <p className="text-muted-foreground border-accent border-b px-4 py-3 text-sm">
                    {t("dashboard.containers.none")}
                  </p>
                ) : (
                  <RouterLink
                    to="/settings#runtimes"
                    className="text-muted-foreground block px-4 py-3 text-xs underline-offset-2 hover:underline"
                  >
                    {t("dashboard.containers.noRuntime")}
                  </RouterLink>
                )}
                {runtimeRows.map((r) => (
                  <div
                    key={r.key}
                    title={r.socket}
                    className="border-accent flex items-baseline gap-2 border-b px-4 py-2.5 text-xs last:border-b-0"
                  >
                    <span className="shrink-0">{r.name}</span>
                    <span className="text-muted-foreground truncate text-xs">
                      {[r.version, r.user].filter(Boolean).join(" · ")}
                    </span>
                    <span className="text-muted-foreground ml-auto shrink-0 text-xs tabular-nums">
                      {r.running}
                      {" / "}
                      {r.total}
                    </span>
                  </div>
                ))}
              </>
            )}
          </ListCard>
          <ListCard
            title={t("nav.backups")}
            description={
              nextBackup ? (
                <>
                  {t("dashboard.backups.next", {
                    at: formatRun(nextBackup),
                  })}
                </>
              ) : undefined
            }
            action={
              <RouterLink
                to="/backups"
                className="text-muted-foreground hover:text-foreground text-xs"
              >
                {t("dashboard.shield.open")}
              </RouterLink>
            }
          >
            {backups.isPending ? (
              <Skeleton className="m-4 h-12" />
            ) : (
              <>
                {backupSets.slice(0, 5).map((b) => (
                  <RouterLink
                    key={b.id}
                    to={`/backups?set=${b.id}`}
                    className="border-accent hover:bg-muted/50 focus-visible:ring-ring/50 flex items-center gap-2.5 border-b px-4 py-2.5 text-xs transition-colors outline-none last:border-b-0 focus-visible:ring-3 focus-visible:ring-inset"
                  >
                    <Dynamic
                      is={
                        !b.last_run
                          ? Archive
                          : b.last_run.status === "succeeded"
                            ? CircleCheck
                            : b.last_run.status === "running"
                              ? RefreshCw
                              : CircleX
                      }
                      className={cn([
                        "size-3.5 shrink-0",
                        b.last_run?.status === "succeeded"
                          ? "text-success"
                          : b.last_run?.status === "partial"
                            ? "text-warning"
                            : b.last_run?.status === "failed"
                              ? "text-destructive"
                              : "text-muted-foreground",
                      ])}
                    />
                    <span className="min-w-0 flex-1 truncate">{b.name}</span>
                    <span className="text-muted-foreground shrink-0 text-xs">
                      {b.last_run
                        ? b.last_run.status === "failed"
                          ? t("dashboard.backups.failed")
                          : formatRelative(b.last_run.started_at)
                        : t("dashboard.backups.never")}
                    </span>
                  </RouterLink>
                ))}
                {backups.isSuccess && !backupSets.length && (
                  <EmptyRow className="py-4">
                    {t("dashboard.backups.empty")}{" "}
                    <TextLink to="/backups">{t("dashboard.backups.create")}</TextLink>
                  </EmptyRow>
                )}
              </>
            )}
          </ListCard>
          <ListCard
            title={t("dashboard.shield.title")}
            description={
              shieldStats.data ? (
                <>
                  {t("dashboard.shield.summary", {
                    n: shieldStats.data.totals.blocked.toLocaleString(locale),
                    ips: shieldStats.data.banned,
                  })}
                </>
              ) : undefined
            }
            action={
              <RouterLink
                to="/shield"
                className="text-muted-foreground hover:text-foreground text-xs"
              >
                {t("dashboard.shield.open")}
              </RouterLink>
            }
          >
            {shieldStats.isPending ? (
              <Skeleton className="m-4 h-12" />
            ) : (
              shieldStats.data && (
                <>
                  {shieldRules.map((r) => (
                    <div
                      key={r.id}
                      className="border-accent flex flex-col gap-1.5 border-b px-4 py-2.5 last:border-b-0"
                    >
                      <div className="flex items-baseline justify-between gap-2 text-xs">
                        <span className="truncate">{r.name}</span>
                        <span className="text-muted-foreground text-xs tabular-nums">
                          {r.hits.toLocaleString(locale)}
                        </span>
                      </div>
                      <div className="bg-accent h-1 overflow-hidden rounded-full">
                        <div
                          className="bg-muted-foreground/60 h-full rounded-full"
                          style={{ width: r.width }}
                        />
                      </div>
                    </div>
                  ))}
                  {!shieldRules.length && (
                    <p className="text-muted-foreground px-4 py-3 text-sm">
                      {t("dashboard.shield.quiet")}
                    </p>
                  )}
                </>
              )
            )}
          </ListCard>
        </div>
      </div>
    </>
  );
}
