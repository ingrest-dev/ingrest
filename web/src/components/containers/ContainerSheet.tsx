import { useEventListener, useNow } from "@/lib/hooks";
import { Toggle } from "@/components/kit/toggle";
import { useTranslation } from "react-i18next";
import { useState, useEffect, useEffectEvent, useRef, Fragment } from "react";
import { tx } from "@/i18n";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { RouterLink } from "@/lib/nav";
import I18nT from "@/components/I18nT";
import {
  ArrowDownToLine,
  Braces,
  ArrowUp,
  CircleAlert,
  Clock,
  Download,
  Eye,
  Gauge,
  Play,
  RotateCw,
  ScrollText,
  Square,
  SquarePen,
  SquareTerminal,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import {
  getContainer,
  getContainerEnv,
  inspectContainer,
  searchLogs,
  type ContainerDetail,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { CodeBlock, CodeBlockContent, CodeBlockLine } from "@/components/kit/code-block";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { formatDate, formatTime } from "@/composables/datetime";
import { describeError, notifyError } from "@/composables/feedback";
import { subscribe } from "@/composables/realtime";
import { withSudo } from "@/composables/sudo";
import { withNode } from "@/composables/node";
import {
  appendFresh,
  EDGE_CONTAINER,
  EDGE_POLL_MS,
  edgeDownload,
  fileLine,
  type EdgeSource,
} from "./edgeLogs";
import { useCurrentNode } from "@/composables/node";
import { containerWorkload as workloadOf } from "@/components/outbound/outbound";
import { queries } from "@/queries";
import ContainerStatus from "./ContainerStatus";
import ContainerTerminal from "./ContainerTerminal";
import RuntimeIcon from "./RuntimeIcon";
import UpdatePolicy, { UpdateNotes, updateTarget } from "./UpdatePolicy";
import {
  formatBytes,
  isLive,
  portText,
  uniquePorts,
  uptime,
  runtimeLabel,
  updatesQuery,
} from "./ctr";
import type { ContainerStatsItem } from "./ctr";
import SearchInput from "@/components/SearchInput";

type Action = "start" | "stop" | "restart" | "unpause";
type Range = "5m" | "15m" | "1h" | "24h";
type Stream = "all" | "stdout" | "stderr";
interface LogLine {
  id?: string;
  t?: string;
  s: string;
  m: string;
  level?: string;
}
type Props = {
  id: string | null;
  tab: string;
  stats?: ContainerStatsItem;
  history?: {
    cpu: number;
    mem: number;
  }[];
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onTab?: (tab: string) => void;
  onAction?: (action: Action, c: ContainerDetail) => void;
  onRecreate?: (c: ContainerDetail) => void;
};
export default function ContainerSheet({
  id,
  tab,
  stats,
  history,
  open = false,
  onOpenChange,
  onTab,
  onRecreate,
  onAction,
}: Props) {
  const outbound = useQuery(queries.outbound());
  const outboundOn = outbound.data?.dns.enabled || outbound.data?.connections.enabled;
  const { t } = useTranslation();
  const updates = useQuery({ ...updatesQuery(), enabled: open });
  const detail = useQuery({
    queryKey: ["containers", id],
    queryFn: async () =>
      (
        await getContainer({
          path: {
            id: id!,
          },
        })
      ).data,
    enabled: open && !!id,
  });
  const node = useCurrentNode(open);
  const inspect = useQuery({
    queryKey: ["containers", id, "inspect"],
    queryFn: async () =>
      (
        await inspectContainer({
          path: {
            id: id!,
          },
        })
      ).data,
    enabled: open && !!id && tab === "inspect",
  });
  const c = detail.data;
  const upd = c ? updates.data?.items.find((i) => i.id === c.id) : undefined;
  const canExec = !!c && c.state === "running";
  const tabValue =
    ["overview", "logs", "inspect"].includes(tab) || (tab === "term" && canExec) ? tab : "overview";
  const setTabValue = (v: string) => onTab?.(v);
  const now = useNow(30_000);
  const quick = (() => {
    const x = c;
    if (!x) return [];
    if (x.system)
      return [
        {
          action: "restart" as Action,
          icon: RotateCw,
          label: t("containers.actions.restart"),
        },
      ];
    if (isLive(x))
      return [
        {
          action: "restart" as Action,
          icon: RotateCw,
          label: t("containers.actions.restart"),
        },
        {
          action: "stop" as Action,
          icon: Square,
          label: t("containers.actions.stop"),
        },
      ];
    if (x.state === "paused")
      return [
        {
          action: "unpause" as Action,
          icon: Play,
          label: t("containers.actions.unpause"),
        },
      ];
    return [
      {
        action: "start" as Action,
        icon: Play,
        label: t("containers.actions.start"),
      },
    ];
  })();
  const BARS = 40;
  function bars(values: number[], max: number) {
    const tail = values.slice(-BARS);
    const pad = Array.from(
      {
        length: BARS - tail.length,
      },
      () => 0,
    );
    return [...pad, ...tail].map((v, i) => ({
      h: max > 0 ? Math.max(2, Math.min(100, (v / max) * 100)) : 2,
      last: i === BARS - 1 && tail.length > 0,
    }));
  }
  const charts = (() => {
    const x = c;
    if (!x) return [];
    const live = isLive(x) && !!stats;
    const h = history ?? [];
    const cpuMax = Math.max(100 * (x.cpu_limit || 1), ...h.map((p) => p.cpu));
    const memLimit = x.memory_limit || stats?.memory_limit || 0;
    const memPct = live && memLimit ? Math.round((stats!.memory / memLimit) * 100) : 0;
    return [
      {
        label: t("containers.sheet.cpu"),
        value: live ? `${stats!.cpu.toFixed(1)}%` : "—",
        sub: x.cpu_limit
          ? t("containers.sheet.cpuLimit", { n: x.cpu_limit })
          : t("containers.sheet.cpuNoLimit"),
        bars: bars(
          h.map((p) => p.cpu),
          cpuMax,
        ),
      },
      {
        label: t("containers.col.memory"),
        value: live && memLimit ? `${memPct}%` : "—",
        sub: live
          ? `${formatBytes(stats!.memory)} ${x.memory_limit ? t("containers.of", { n: formatBytes(x.memory_limit) }) : t("containers.noLimit")}`
          : "—",
        bars: bars(
          h.map((p) => p.mem),
          memLimit,
        ),
      },
    ];
  })();
  const runtimeText = (() => {
    const x = c;
    if (!x) return "";
    const rt = node.data?.runtimes.find((r) => r.name === x.runtime);
    return [runtimeLabel(x.runtime), rt?.version].filter(Boolean).join(" ");
  })();
  const [env, setEnv] = useState<Record<string, string> | null>(null);
  const [envBusy, setEnvBusy] = useState(false);
  const [edgeSource, setEdgeSource] = useState<EdgeSource>("web_err");
  const [seenId, setSeenId] = useState(id);
  if (seenId !== id) {
    setSeenId(id);
    setEnv(null);
    setEdgeSource("web_err");
  }
  async function revealEnv() {
    setEnvBusy(true);
    try {
      setEnv(
        (
          await withSudo(() =>
            getContainerEnv({
              path: {
                id: id!,
              },
            }),
          )
        ).data.env,
      );
    } catch (err) {
      notifyError(err);
    } finally {
      setEnvBusy(false);
    }
  }
  const facts = (() => {
    const x = c;
    if (!x) return [];
    const nets = x.host_network
      ? "host"
      : x.networks.map((n) => [n.name, n.ip].filter(Boolean).join(" · ")).join(", ") ||
        x.network_mode ||
        "—";
    const cmd = [...x.entrypoint, ...x.command].join(" ");
    return [
      {
        k: "ID",
        v: x.id,
        mono: true,
      },
      {
        k: t("containers.col.runtime"),
        v: runtimeText,
      },
      {
        k: t("containers.sheet.image"),
        v: x.image_id ? `${x.image} · ${x.image_id.replace("sha256:", "").slice(0, 12)}` : x.image,
        mono: true,
      },
      {
        k: t("containers.sheet.created"),
        v: formatDate(x.created_at),
      },
      {
        k: t("containers.col.uptime"),
        v: uptime(x, now),
      },
      {
        k: t("containers.col.ports"),
        v: x.host_network
          ? "host"
          : uniquePorts(x.ports).map(portText).join(", ") || t("containers.noPorts"),
        mono: true,
      },
      {
        k: t("containers.sheet.network"),
        v: nets,
        mono: true,
      },
      {
        k: t("containers.col.stack"),
        v: x.stack ? [x.stack, x.service].filter(Boolean).join(" / ") : "—",
      },
      {
        k: "Restart policy",
        v: `${x.restart_policy || "no"}${x.restart_count ? ` · ${t("containers.sheet.restarts", { count: x.restart_count })}` : ""}`,
        mono: true,
      },
      ...(cmd
        ? [
            {
              k: t("containers.sheet.command"),
              v: cmd,
              mono: true,
            },
          ]
        : []),
      ...(x.user
        ? [
            {
              k: t("containers.sheet.user"),
              v: x.user,
              mono: true,
            },
          ]
        : []),
    ];
  })();
  const tabs = [
    {
      value: "overview",
      label: t("containers.tabs.overview"),
      icon: Gauge,
    },
    {
      value: "logs",
      label: t("containers.tabs.logs"),
      icon: ScrollText,
    },
    ...(canExec
      ? [
          {
            value: "term",
            label: t("containers.tabs.term"),
            icon: SquareTerminal,
          },
        ]
      : []),
    {
      value: "inspect",
      label: "Inspect",
      icon: Braces,
    },
  ];
  const MAX_LINES = 5000;
  const RANGES: Record<Range, number> = {
    "5m": 300,
    "15m": 900,
    "1h": 3600,
    "24h": 86400,
  };
  const [range, setRange] = useState<Range>("15m");
  const [stream, setStream] = useState<Stream>("all");
  const [q, setQ] = useState("");
  const [showTs, setShowTs] = useState(true);
  const [follow, setFollow] = useState(true);
  const [lines, setLinesValue] = useState<LogLine[]>([]);
  const linesRef = useRef<LogLine[]>([]);
  function setLines(next: LogLine[]) {
    linesRef.current = next;
    setLinesValue(next);
  }
  const [logState, setLogState] = useState<"idle" | "live" | "ended" | "error">("idle");
  const [logError, setLogError] = useState("");
  const isEdge = c?.name === EDGE_CONTAINER;
  const fileSource = isEdge && edgeSource !== "docker" ? edgeSource : null;
  const [logEl, setLogEl] = useState<HTMLPreElement | null>(null);
  const logRef = useRef<HTMLPreElement | null>(null);
  function attachLog(el: HTMLPreElement | null) {
    logRef.current = el;
    setLogEl(el);
  }
  const unsub = useRef<(() => void) | null>(null);
  const lastT = useRef("");
  const pollTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const pollRun = useRef(0);
  function stopLogs() {
    unsub.current?.();
    unsub.current = null;
    pollRun.current++;
    clearTimeout(pollTimer.current);
  }
  function pollFile(source: Exclude<EdgeSource, "docker">, from: string) {
    const run = pollRun.current;
    const step = async () => {
      const after = linesRef.current.at(-1)?.t;
      try {
        const { data } = await searchLogs({
          query: {
            sources: [source],
            only: true,
            limit: after ? 1000 : 2000,
            ...(after
              ? {
                  after,
                }
              : {
                  from,
                }),
          },
        });
        if (run !== pollRun.current) return;
        setLines(appendFresh(linesRef.current, data.lines, MAX_LINES, fileLine));
        setLogState("live");
      } catch (err) {
        if (run !== pollRun.current) return;
        setLogState("error");
        setLogError(describeError(err));
      }
      pollTimer.current = setTimeout(step, EDGE_POLL_MS);
    };
    void step();
  }
  function startLogs() {
    stopLogs();
    setLines([]);
    lastT.current = "";
    setLogError("");
    if (!open || !id || tab !== "logs") {
      setLogState("idle");
      return;
    }
    setLogState("live");
    const since = Math.floor(Date.now() / 1000) - RANGES[range];
    if (fileSource) {
      pollFile(fileSource, new Date(since * 1000).toISOString());
      return;
    }
    unsub.current = subscribe(
      `container-logs:${id}`,
      (_, data) => {
        let batch = data as LogLine[];
        const last = lastT.current;
        if (last) batch = batch.filter((l) => !l.t || l.t > last);
        if (!batch.length) return;
        const tail = batch.findLast((l) => l.t);
        if (tail?.t) lastT.current = tail.t;
        const next = linesRef.current.concat(batch);
        setLines(next.length > MAX_LINES ? next.slice(-MAX_LINES) : next);
        setLogState("live");
      },
      {
        from: () => (lastT.current ? Math.floor(Date.parse(lastT.current) / 1000) : since),
        onEnd: () => {
          setLogState("ended");
        },
        onError: (code) => {
          setLogState("error");
          setLogError(code);
        },
      },
    );
  }
  const restartLogs = useEffectEvent(startLogs);
  const stopLogsEvent = useEffectEvent(stopLogs);
  useEffect(() => {
    restartLogs();
    return () => stopLogsEvent();
  }, [open, id, tab, range, fileSource]);
  const prevState = useRef(c?.state);
  const stateChanged = useEffectEvent((s: string | undefined, prev: string | undefined) => {
    if (tab === "logs" && prev && s !== prev && s === "running" && logState === "ended")
      startLogs();
  });
  useEffect(() => {
    const prev = prevState.current;
    prevState.current = c?.state;
    stateChanged(c?.state, prev);
  }, [c?.state]);
  const visible = (() => {
    const needle = q.trim().toLowerCase();
    return lines.filter(
      (l) =>
        (!!fileSource || stream === "all" || l.s === stream) &&
        (!needle || l.m.toLowerCase().includes(needle)),
    );
  })();
  function clock(at: string) {
    return formatTime(at, {
      millis: true,
    });
  }
  function parts(m: string) {
    const needle = q.trim().toLowerCase();
    const i = needle ? m.toLowerCase().indexOf(needle) : -1;
    return i < 0
      ? {
          pre: m,
          hit: "",
          post: "",
        }
      : {
          pre: m.slice(0, i),
          hit: m.slice(i, i + needle.length),
          post: m.slice(i + needle.length),
        };
  }
  function isError(l: LogLine) {
    return l.level ? l.level === "error" : /\b(error|fatal|panic|failed)\b/i.test(l.m);
  }
  function tone(l: LogLine) {
    if (isError(l)) return "bg-destructive/10 text-destructive";
    if (l.level ? l.level === "warn" : /\bwarn(ing)?\b/i.test(l.m)) return "text-warning-fg";
    return "";
  }
  const errors = lines.filter(isError).length;
  const followTail = useEffectEvent(() => {
    const el = logRef.current;
    if (follow && el) el.scrollTop = el.scrollHeight;
  });
  useEffect(() => {
    followTail();
  }, [visible.length]);
  useEventListener(logEl, "scroll", () => {
    const e = logEl;
    if (e && follow && e.scrollHeight - e.scrollTop - e.clientHeight > 48) setFollow(false);
  });
  function toggleFollow() {
    const next = !follow;
    setFollow(next);
    const el = logRef.current;
    if (next && el) el.scrollTop = el.scrollHeight;
  }
  const downloadHref = (() => {
    if (!id) return "";
    const from = new Date(Date.now() - RANGES[range] * 1000).toISOString();
    if (fileSource) return withNode(edgeDownload(fileSource, from));
    const p = new URLSearchParams({
      since: from,
    });
    if (stream !== "all") p.set("stream", stream);
    return withNode(`/api/v1/containers/${encodeURIComponent(id)}/logs?${p}`);
  })();
  const streamOptions = [
    {
      value: "all" as Stream,
      label: t("containers.filter.all"),
    },
    {
      value: "stdout" as Stream,
      label: "stdout",
    },
    {
      value: "stderr" as Stream,
      label: "stderr",
    },
  ];
  const edgeOptions = [
    {
      value: "web_err" as EdgeSource,
      label: "error.log",
    },
    {
      value: "web" as EdgeSource,
      label: "access.log",
    },
    {
      value: "docker" as EdgeSource,
      label: "Docker",
    },
  ];
  const rangeOptions = (Object.keys(RANGES) as Range[]).map((r) => ({
    value: r,
    label: tx(`containers.logs.range.${r}`),
  }));
  const inspectText = inspect.data ? JSON.stringify(inspect.data, null, 2) : "";
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="xl">
        <SheetHeader className="gap-3 pb-0">
          <div className="flex items-start gap-3">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <div className="flex flex-wrap items-baseline gap-2">
                <SheetTitle>{c?.name ?? "…"}</SheetTitle>
                {c && <ContainerStatus container={c} />}
                {c?.system && <Badge variant="outline">{t("containers.system")}</Badge>}
              </div>
              <SheetDescription className="flex min-w-0 items-center gap-1.5 font-mono text-xs">
                {c && <RuntimeIcon kind={c.runtime} className="size-3 shrink-0" />}
                <span className="truncate">{c?.image}</span>
              </SheetDescription>
            </div>
            <div className="flex gap-1">
              {c && !c.system && !c.stack && (
                <Button
                  variant="outline"
                  size="icon"
                  title={t("containers.form.recreate")}
                  aria-label={t("containers.form.recreate")}
                  onClick={() => {
                    onRecreate?.(c);
                  }}
                >
                  <SquarePen />
                </Button>
              )}
              {quick.map((a) => (
                <Button
                  key={a.action}
                  variant="outline"
                  size="icon"
                  title={a.label}
                  aria-label={a.label}
                  onClick={() => {
                    onAction?.(a.action, c!);
                  }}
                >
                  <Dynamic is={a.icon} />
                </Button>
              ))}
            </div>
          </div>
          <Tabs value={tabValue} onValueChange={setTabValue}>
            <TabsList variant="line">
              {tabs.map((tb) => (
                <TabsTrigger key={tb.value} value={tb.value}>
                  <Dynamic is={tb.icon} />
                  {tb.label}
                </TabsTrigger>
              ))}
            </TabsList>
          </Tabs>
        </SheetHeader>
        {detail.isError ? (
          <ErrorAlert className="m-5 w-auto">{describeError(detail.error)}</ErrorAlert>
        ) : (
          <Tabs value={tabValue} className="min-h-0 flex-1 gap-0">
            <TabsContent value="overview" className="min-h-0 flex-1 overflow-auto p-5">
              {!c ? (
                <div className="flex flex-col gap-3">
                  <Skeleton className="h-32" />
                  <Skeleton className="h-64" />
                </div>
              ) : (
                <div className="flex flex-col gap-5">
                  {c.error && (
                    <Alert variant="destructive">
                      <CircleAlert />
                      <AlertDescription className="font-mono text-xs">{c.error}</AlertDescription>
                    </Alert>
                  )}
                  <div className="grid grid-cols-[repeat(auto-fit,minmax(260px,1fr))] gap-3">
                    {charts.map((ch) => (
                      <div key={ch.label} className="flex flex-col gap-2.5 rounded-lg border p-3.5">
                        <div className="flex items-baseline justify-between">
                          <span className="text-muted-foreground text-xs">{ch.label}</span>
                          <span className="text-lg font-semibold tabular-nums">{ch.value}</span>
                        </div>
                        <div className="flex h-14 items-end gap-0.5">
                          {ch.bars.map((b, i) => (
                            <div
                              key={i}
                              className={cn([
                                "min-h-px flex-1 rounded-xs transition-[height]",
                                b.last ? "bg-primary" : "bg-input",
                              ])}
                              style={{ height: `${b.h}%` }}
                            />
                          ))}
                        </div>
                        <span className="text-muted-foreground text-xs">{ch.sub}</span>
                      </div>
                    ))}
                  </div>
                  <div className="grid grid-cols-[minmax(110px,180px)_minmax(0,1fr)] overflow-hidden rounded-lg border text-xs">
                    {facts.map((f) => (
                      <Fragment key={f.k}>
                        <div className="border-accent bg-muted/50 text-muted-foreground border-b px-3.5 py-2.5">
                          {f.k}
                        </div>
                        <div
                          className={cn([
                            "border-accent min-w-0 border-b px-3.5 py-2.5 wrap-anywhere",
                            f.mono && "font-mono text-xs leading-5",
                          ])}
                        >
                          {f.v}
                        </div>
                      </Fragment>
                    ))}
                    <div className="bg-muted/50 text-muted-foreground border-accent border-b px-3.5 py-2.5">
                      {t("containers.sheet.sites")}
                    </div>
                    <div className="border-accent flex min-w-0 flex-wrap gap-x-3 gap-y-1 border-b px-3.5 py-2.5">
                      {c.sites.map((s) => (
                        <RouterLink key={s.id} to={`/sites/${s.id}`} className="hover:underline">
                          {s.domain || s.name}{" "}
                          <span className="text-muted-foreground text-xs">
                            {"· "}
                            {tx(`containers.sheet.via.${s.via}`)}
                          </span>
                        </RouterLink>
                      ))}
                      {c.sites.length === 0 && <span>—</span>}
                    </div>
                    {c.runtime === "docker" && (
                      <>
                        <div className="bg-muted/50 text-muted-foreground border-accent border-b px-3.5 py-2.5">
                          {t("firewall.title")}
                        </div>
                        <div className="border-accent min-w-0 border-b px-3.5 py-2.5">
                          <RouterLink
                            to={{
                              path: "/firewall",
                              query: {
                                cut: c.name,
                              },
                            }}
                            className="hover:underline"
                          >
                            {t("firewall.deny.presets.cutoff")}
                          </RouterLink>
                        </div>
                      </>
                    )}
                    {outboundOn && (
                      <>
                        <div className="bg-muted/50 text-muted-foreground border-accent border-b px-3.5 py-2.5">
                          {t("outbound.title")}
                        </div>
                        <div className="border-accent min-w-0 border-b px-3.5 py-2.5">
                          <RouterLink
                            to={{
                              path: "/outbound",
                              query: {
                                workload: workloadOf(c, !!outbound.data?.connections.enabled),
                              },
                            }}
                            className="hover:underline"
                          >
                            {t("outbound.viewWorkload")}
                          </RouterLink>
                        </div>
                      </>
                    )}
                    {upd && (upd.updatable || upd.reason) && (
                      <>
                        <div className="bg-muted/50 text-muted-foreground border-accent border-b px-3.5 py-2.5">
                          {t("updates.title")}
                        </div>
                        <div className="border-accent flex min-w-0 flex-col gap-1.5 border-b px-3.5 py-2.5">
                          {(upd.status === "update" || upd.status === "pulled") && (
                            <span className="flex items-center gap-1.5">
                              <ArrowUp className="text-warning-fg size-3.5 shrink-0" />
                              <I18nT
                                keypath="updates.availableTo"
                                values={{
                                  target: <span className="font-mono">{updateTarget(upd)}</span>,
                                }}
                              />
                            </span>
                          )}
                          {!upd.updatable && upd.reason && (
                            <span className="text-muted-foreground">{upd.reason}</span>
                          )}
                          {upd.updatable && (
                            <>
                              <UpdatePolicy item={upd} window={updates.data?.window} />
                              <span className="text-muted-foreground">
                                {t(`updates.followAbout.${upd.follow}`)}
                              </span>
                              <UpdateNotes item={upd} />
                            </>
                          )}
                        </div>
                      </>
                    )}
                    <div className="bg-muted/50 text-muted-foreground border-accent border-b px-3.5 py-2.5">
                      {t("containers.sheet.mounts")}
                    </div>
                    <div className="border-accent flex min-w-0 flex-col gap-0.5 border-b px-3.5 py-2.5 font-mono text-xs leading-5">
                      {c.mounts.map((m) => (
                        <span key={m.destination} className="wrap-anywhere">
                          {m.name || m.source}
                          {" → "}
                          {m.destination}
                          <span className="text-muted-foreground">
                            {" · "}
                            {m.type}
                            {m.rw ? "" : " · ro"}
                          </span>
                        </span>
                      ))}
                      {c.mounts.length === 0 && <span className="font-sans text-xs">—</span>}
                    </div>
                    <div className="bg-muted/50 text-muted-foreground px-3.5 py-2.5">
                      {t("containers.sheet.env")}
                    </div>
                    <div className="flex min-w-0 flex-col gap-1.5 px-3.5 py-2.5">
                      {env ? (
                        <div className="flex flex-col gap-0.5 font-mono text-xs leading-5">
                          {Object.keys(env)
                            .sort()
                            .map((k) => (
                              <span key={k} className="wrap-anywhere">
                                <span className="text-muted-foreground">{k}=</span>
                                {env[k]}
                              </span>
                            ))}
                        </div>
                      ) : (
                        <>
                          <span className="font-mono text-xs leading-5 wrap-anywhere">
                            {c.env_keys.join(", ") || "—"}
                          </span>
                          {c.env_keys.length > 0 && (
                            <Button
                              variant="outline"
                              disabled={envBusy}
                              onClick={() => void revealEnv()}
                              className="self-start"
                            >
                              <Eye />
                              {t("containers.sheet.showEnv")}
                            </Button>
                          )}
                        </>
                      )}
                    </div>
                  </div>
                </div>
              )}
            </TabsContent>
            <TabsContent value="logs" className="flex min-h-0 flex-1 flex-col">
              <div className="flex flex-wrap items-center gap-2 border-b px-5 py-2.5">
                <SearchInput
                  className="w-60 max-w-full"
                  value={q}
                  onValueChange={setQ}
                  placeholder={t("containers.logs.filter")}
                  inputClassName="text-xs"
                />
                {isEdge && (
                  <SegmentedControl
                    value={edgeSource}
                    onValueChange={setEdgeSource}
                    options={edgeOptions}
                  />
                )}
                {!fileSource && (
                  <SegmentedControl
                    value={stream}
                    onValueChange={setStream}
                    options={streamOptions}
                  />
                )}
                <SegmentedControl value={range} onValueChange={setRange} options={rangeOptions} />
                <div className="ml-auto flex items-center gap-1.5">
                  <Toggle variant="outline" pressed={showTs} onPressedChange={setShowTs}>
                    <Clock />
                    {t("containers.logs.time")}
                  </Toggle>
                  <Toggle variant="outline" pressed={follow} onPressedChange={toggleFollow}>
                    <ArrowDownToLine />
                    {t("containers.logs.follow")}
                  </Toggle>
                  <Button
                    size="icon"
                    variant="outline"
                    title={t("containers.logs.download")}
                    render={<a href={downloadHref} download />}
                    nativeButton={false}
                  >
                    <Download />
                  </Button>
                </div>
              </div>
              {isEdge && (
                <p className="text-muted-foreground border-b px-5 py-2 text-sm">
                  <I18nT
                    keypath="containers.logs.edgeNote"
                    values={{
                      link: (
                        <RouterLink
                          to="/logs"
                          className="hover:text-foreground underline underline-offset-4"
                        >
                          {t("nav.logs")}
                        </RouterLink>
                      ),
                    }}
                  />
                </p>
              )}
              {visible.length === 0 ? (
                <p className="text-muted-foreground min-h-0 flex-1 px-5 py-4 text-sm">
                  {logState === "error"
                    ? t("containers.logs.error", {
                        code: logError,
                      })
                    : lines.length
                      ? t("containers.logs.noMatch")
                      : t("containers.logs.empty")}
                </p>
              ) : (
                <CodeBlock className="min-h-0 flex-1 rounded-none border-0">
                  <CodeBlockContent ref={attachLog} wrap className="flex-1 px-5 text-xs">
                    {visible.map((l, i) => (
                      <CodeBlockLine
                        key={i}
                        className={cn(["-mx-5 px-5 break-all hover:bg-muted", tone(l)])}
                      >
                        {showTs && l.t && (
                          <span className="text-muted-foreground pr-3 tabular-nums select-none">
                            {clock(l.t)}
                          </span>
                        )}
                        <span
                          className={cn([
                            "inline-block w-14 select-none",
                            l.s === "stderr" || l.level === "error"
                              ? "text-destructive"
                              : "text-muted-foreground",
                          ])}
                        >
                          {l.s}
                        </span>
                        <span>
                          {parts(l.m).pre}
                          {parts(l.m).hit && (
                            <span className="bg-warning/30 rounded-xs">{parts(l.m).hit}</span>
                          )}
                          {parts(l.m).post}
                        </span>
                      </CodeBlockLine>
                    ))}
                  </CodeBlockContent>
                </CodeBlock>
              )}
              <div className="text-muted-foreground flex justify-between border-t px-5 py-2 text-xs">
                <span>{t("containers.logs.count", { n: visible.length, errors })}</span>
                <span className="flex items-center gap-1.5">
                  <span
                    className={cn([
                      "size-1.5 rounded-full",
                      logState === "live"
                        ? "bg-success"
                        : logState === "error"
                          ? "bg-destructive"
                          : "bg-input",
                    ])}
                  />
                  {tx(`containers.logs.state.${logState}`)}
                </span>
              </div>
            </TabsContent>
            <TabsContent value="term" className="flex min-h-0 flex-1 flex-col">
              {c && canExec && tabValue === "term" && (
                <ContainerTerminal id={c.id} key={c.id} name={c.name} user={c.user} />
              )}
            </TabsContent>
            <TabsContent value="inspect" className="min-h-0 flex-1 overflow-auto p-5">
              {inspect.isError ? (
                <ErrorAlert>{describeError(inspect.error)}</ErrorAlert>
              ) : !inspect.data ? (
                <Skeleton className="h-96" />
              ) : (
                <CodeView
                  text={inspectText}
                  title={`GET /api/v1/containers/${c?.id ?? id}/inspect`}
                  maxHeight="none"
                />
              )}
            </TabsContent>
          </Tabs>
        )}
      </SheetContent>
    </Sheet>
  );
}
