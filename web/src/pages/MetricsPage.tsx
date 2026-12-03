import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { ChevronDown } from "lucide-react";
import { RowButton } from "@/components/kit/row-button";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { getMetrics, type MetricsProcess, type Sample } from "@/api/gen";
import { alertsQuery, ruleThreshold } from "@/components/alerts/alerts";
import { formatBytes } from "@/components/containers/ctr";
import MetricCard from "@/components/metrics/MetricCard";
import {
  avg,
  gib,
  mbit,
  mbytes,
  metricRanges,
  peak,
  pick,
  round,
  type MetricRange,
  type Point,
} from "@/components/metrics/metrics";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import { Progress } from "@/components/ui/progress";
import {
  Table,
  TableBody,
  TableCell,
  TableHeader,
  TableRow,
  TableSortHead,
} from "@/components/kit/table";
import { useSubscription } from "@/composables/realtime";
import { describeError } from "@/composables/feedback";
import { currentLocale } from "@/i18n";
import SkeletonRows from "@/components/SkeletonRows";

type Sort = "name" | "pid" | "user" | "cpu" | "mem";
const ROWS_LIMIT = 8;
type Props = Record<string, never>;
export default function MetricsPage(_props: Props) {
  const { t } = useTranslation();
  const [range, setRange] = useState<MetricRange>("1h");
  const data = useQuery({
    queryKey: ["metrics", range],
    queryFn: async () =>
      (
        await getMetrics({
          query: {
            range: range,
          },
        })
      ).data,
    refetchInterval: range === "1h" || range === "6h" ? 60_000 : 300_000,
    placeholderData: keepPreviousData,
  });
  const alerts = useQuery(alertsQuery());
  const [live, setLive] = useState<Sample | null>(null);
  useSubscription("metrics", (_, d) => {
    setLive(d);
  });
  const sample = live ?? data.data?.sample ?? null;
  const series = data.data?.series;
  const span = {
    from: data.data?.from ?? 0,
    to: data.data?.to ?? 0,
    step: data.data?.step ?? 60,
  };
  const rules = alerts.data?.rules;
  const n = (v: number) => round(v).replace(".", currentLocale() === "ru" ? "," : ".");
  const cards = (() => {
    const s = series;
    const smp = sample;
    const memTotal = smp?.mem_total || peak(s, "host.mem.total");
    const cpuLimit = ruleThreshold(rules, "cpu");
    const memLimit = ruleThreshold(rules, "mem");
    const cpus = data.data?.cpus ?? 0;
    const cpu = pick(s, "host.cpu");
    const load1 = pick(s, "host.load1");
    const mem = pick(s, "host.mem.used", 1 / 1024 ** 3);
    const rx = pick(s, "host.net.rx", 8 / 1e6);
    const tx = pick(s, "host.net.tx", 8 / 1e6);
    const rd = pick(s, "host.disk.read", 1 / 1e6);
    const wr = pick(s, "host.disk.write", 1 / 1e6);
    const req = pick(s, "host.http.req");
    const err = pick(s, "host.http.5xx");
    const errShare = avg(req) > 0 ? (avg(err) / avg(req)) * 100 : 0;
    const st = (points: Point[], v: number, unit = "") => (points.length ? n(v) + unit : "—");
    const gb = ` ${t("metrics.gb")}`;
    const mbitU = ` ${t("metrics.mbit")}`;
    const mbsU = ` ${t("metrics.mbs")}`;
    const rpsU = ` ${t("metrics.rps")}`;
    return [
      {
        key: "cpu",
        live: [smp?.cpu, smp?.iowait],
        title: t("metrics.cpu"),
        value: smp ? n(smp.cpu) : "—",
        unit: "%",
        max: 100,
        threshold: cpuLimit,
        thresholdLabel: cpuLimit ? t("metrics.alertLine", { v: `${cpuLimit}%` }) : undefined,
        series: [
          { label: t("metrics.busy"), points: cpu, tone: "primary" as const },
          { label: "iowait", points: pick(s, "host.cpu.iowait"), tone: "info" as const },
        ],
        stats: [
          { label: t("metrics.stats.avg"), value: st(cpu, avg(cpu), "%") },
          { label: t("metrics.stats.peak"), value: st(cpu, peak(s, "host.cpu"), "%") },
          { label: t("metrics.stats.alert"), value: cpuLimit ? `${cpuLimit}%` : "—" },
        ],
      },
      {
        key: "load",
        live: [smp?.load1, smp?.load15],
        title: t("metrics.load"),
        value: smp ? n(smp.load1) : "—",
        unit: "",
        threshold: cpus || undefined,
        thresholdLabel: cpus ? t("metrics.vcpu", { n: cpus }) : undefined,
        series: [
          { label: t("metrics.load1"), points: load1, tone: "primary" as const },
          { label: t("metrics.load15"), points: pick(s, "host.load15"), tone: "info" as const },
        ],
        stats: [
          { label: t("metrics.stats.avg"), value: st(load1, avg(load1)) },
          { label: t("metrics.stats.peak"), value: st(load1, peak(s, "host.load1")) },
          { label: t("metrics.stats.cores"), value: cpus ? t("metrics.vcpu", { n: cpus }) : "—" },
        ],
      },
      {
        key: "mem",
        live: [smp ? gib(smp.mem_used) : undefined, smp ? gib(smp.mem_cache) : undefined],
        title: t("metrics.memory"),
        value: smp ? n(gib(smp.mem_used)) : "—",
        unit: memTotal ? t("metrics.gbOf", { n: n(gib(memTotal)) }) : t("metrics.gb"),
        max: memTotal ? gib(memTotal) : undefined,
        threshold: memLimit && memTotal ? (gib(memTotal) * memLimit) / 100 : undefined,
        thresholdLabel:
          memLimit && memTotal ? t("metrics.memLine", { v: `${memLimit}%` }) : undefined,
        series: [
          { label: t("metrics.used"), points: mem, tone: "primary" as const },
          {
            label: t("metrics.cache"),
            points: pick(s, "host.mem.cache", 1 / 1024 ** 3),
            tone: "info" as const,
          },
        ],
        stats: [
          { label: t("metrics.stats.avg"), value: st(mem, avg(mem), gb) },
          {
            label: t("metrics.stats.peak"),
            value: st(mem, peak(s, "host.mem.used", 1 / 1024 ** 3), gb),
          },
          {
            label: t("metrics.stats.swap"),
            value: smp?.swap_total ? formatBytes(smp.swap_used) : "—",
          },
        ],
      },
      {
        key: "net",
        live: [smp ? mbit(smp.net_rx) : undefined, smp ? mbit(smp.net_tx) : undefined],
        title: t("metrics.network"),
        value: smp ? n(mbit(smp.net_rx + smp.net_tx)) : "—",
        unit: t("metrics.mbit"),
        total: true,
        series: [
          { label: `↓ ${t("metrics.in")}`, points: rx, tone: "primary" as const },
          { label: `↑ ${t("metrics.out")}`, points: tx, tone: "info" as const },
        ],
        stats: [
          { label: t("metrics.stats.avgIn"), value: st(rx, avg(rx), mbitU) },
          {
            label: t("metrics.stats.peakIn"),
            value: st(rx, peak(s, "host.net.rx", 8 / 1e6), mbitU),
          },
          { label: t("metrics.stats.avgOut"), value: st(tx, avg(tx), mbitU) },
        ],
      },
      {
        key: "disk",
        live: [smp ? mbytes(smp.disk_read) : undefined, smp ? mbytes(smp.disk_write) : undefined],
        title: t("metrics.diskio"),
        value: smp ? n(mbytes(smp.disk_read + smp.disk_write)) : "—",
        unit: t("metrics.mbs"),
        total: true,
        series: [
          { label: t("metrics.read"), points: rd, tone: "primary" as const },
          { label: t("metrics.write"), points: wr, tone: "info" as const },
        ],
        stats: [
          { label: t("metrics.stats.avgRead"), value: st(rd, avg(rd), mbsU) },
          {
            label: t("metrics.stats.peakRead"),
            value: st(rd, peak(s, "host.disk.read", 1 / 1e6), mbsU),
          },
          { label: t("metrics.stats.avgWrite"), value: st(wr, avg(wr), mbsU) },
        ],
      },
      {
        key: "http",
        live: [smp?.http_req, smp?.http_5xx],
        title: t("metrics.http"),
        value: smp ? n(smp.http_req) : "—",
        unit: t("metrics.rps"),
        series: [
          { label: t("metrics.all"), points: req, tone: "primary" as const },
          { label: "5xx", points: err, tone: "info" as const },
        ],
        stats: [
          { label: t("metrics.stats.avg"), value: st(req, avg(req), rpsU) },
          { label: t("metrics.stats.peak"), value: st(req, peak(s, "host.http.req"), rpsU) },
          {
            label: t("metrics.stats.share5xx"),
            value: st(req, errShare, "%"),
            warn: errShare > 1,
          },
        ],
      },
    ];
  })();
  const [procs, setProcs] = useState<MetricsProcess[] | null>(null);
  useSubscription("processes", (_, d) => {
    setProcs(d);
  });
  const [sort, setSort] = useState<Sort>("cpu");
  const [allRows, setAllRows] = useState(false);
  const rows = (() => {
    const by: Record<Sort, (a: MetricsProcess, b: MetricsProcess) => number> = {
      name: (a, b) => a.name.localeCompare(b.name),
      pid: (a, b) => a.pid - b.pid,
      user: (a, b) => a.user.localeCompare(b.user),
      cpu: (a, b) => b.cpu - a.cpu,
      mem: (a, b) => b.memory - a.memory,
    };
    return [...(procs ?? [])].sort((a, b) => by[sort](a, b) || a.pid - b.pid);
  })();
  const shownRows = allRows ? rows : rows.slice(0, ROWS_LIMIT);
  const cpuScale = Math.max(100, (data.data?.cpus ?? 1) * 100);
  const memScale = sample?.mem_total || peak(series, "host.mem.total");
  const rangeOptions = metricRanges.map((r) => ({
    value: r,
    label: t(`metrics.ranges.${r}`),
  }));
  const head = (key: Sort, label: string, className?: string) => (
    <TableSortHead
      active={sort === key}
      dir={key === "name" || key === "pid" || key === "user" ? "asc" : "desc"}
      onSort={() => {
        setSort(key);
      }}
      className={className}
    >
      {label}
    </TableSortHead>
  );
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("metrics.title")}
        subtitle={t("metrics.subtitle", {
          s: data.data?.interval ?? 10,
        })}
      >
        <div className="flex flex-wrap items-center gap-3">
          <span className="text-muted-foreground flex items-center gap-1.5 text-sm">
            <span
              className={cn([
                "size-1.5 rounded-full",
                live ? "bg-success" : "bg-muted-foreground/40",
              ])}
            />{" "}
            {live
              ? t("metrics.live", {
                  s: data.data?.interval ?? 10,
                })
              : t("metrics.waiting")}
          </span>
          <SegmentedControl value={range} onValueChange={setRange} options={rangeOptions} />
        </div>
      </PageHeader>
      {data.isError ? <ErrorAlert>{describeError(data.error)}</ErrorAlert> : null}
      <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,440px),1fr))] gap-4">
        {cards.map((c) => (
          <MetricCard
            key={c.key}
            title={c.title}
            value={c.value}
            unit={c.unit}
            series={c.series}
            from={span.from}
            to={span.to}
            step={span.step}
            max={c.max}
            threshold={c.threshold}
            thresholdLabel={c.thresholdLabel}
            format={n}
            stats={c.stats}
            live={c.live}
            total={c.total}
            loading={data.isPending}
          />
        ))}
      </div>
      <ListCard
        title={
          <>
            {t("metrics.processes")}
            {rows.length ? (
              <span className="text-muted-foreground font-normal">{rows.length}</span>
            ) : null}
          </>
        }
      >
        {procs === null ? (
          <SkeletonRows className="p-4" row="h-8" />
        ) : !rows.length ? (
          <EmptyRow>{t("metrics.noProcesses")}</EmptyRow>
        ) : (
          <>
            <Table className="min-w-[760px] table-fixed">
              <colgroup>
                <col className="w-[40%]" />
                <col className="w-[9%]" />
                <col className="w-[13%]" />
                <col className="w-[19%]" />
                <col className="w-[19%]" />
              </colgroup>
              <TableHeader>
                <TableRow>
                  {head("name", t("metrics.process"))}
                  {head("pid", "PID")}
                  {head("user", t("metrics.user"))}
                  {head("cpu", "CPU")}
                  {head("mem", t("metrics.memory"))}
                </TableRow>
              </TableHeader>
              <TableBody>
                {shownRows.map((r) => (
                  <TableRow key={r.pid} data-slot="process-row">
                    <TableCell className="max-w-0">
                      <div className="flex min-w-0 flex-col">
                        <span className="truncate font-medium">{r.name}</span>
                        <span
                          title={r.cmd}
                          className="text-muted-foreground truncate font-mono text-xs"
                        >
                          {r.cmd}
                        </span>
                      </div>
                    </TableCell>
                    <TableCell className="tabular-nums">{r.pid}</TableCell>
                    <TableCell className="truncate">{r.user}</TableCell>
                    <TableCell>
                      <div className="flex items-center gap-2.5">
                        <Progress
                          aria-label={`${Math.round((r.cpu / cpuScale) * 100)}%`}
                          value={Math.min(100, (r.cpu / cpuScale) * 100)}
                          className="max-w-30 flex-1"
                        />
                        <span className="w-12 text-right tabular-nums">{n(r.cpu)}%</span>
                      </div>
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center gap-2.5">
                        <Progress
                          aria-label={`${Math.round(memScale ? (r.memory / memScale) * 100 : 0)}%`}
                          value={memScale ? Math.min(100, (r.memory / memScale) * 100) : 0}
                          className="max-w-30 flex-1"
                        />
                        <span className="whitespace-nowrap tabular-nums">
                          {formatBytes(r.memory)}
                        </span>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            {rows.length > ROWS_LIMIT ? (
              <RowButton
                onClick={() => {
                  setAllRows(!allRows);
                }}
                className="text-muted-foreground hover:text-foreground hover:bg-muted/50 flex h-10 items-center justify-center gap-1 border-t text-xs transition-colors"
              >
                {allRows ? t("metrics.collapse") : t("metrics.showAll", { n: rows.length })}
                <ChevronDown
                  className={cn(["size-3.5 transition-transform", allRows && "rotate-180"])}
                />
              </RowButton>
            ) : null}
          </>
        )}
      </ListCard>
    </div>
  );
}
