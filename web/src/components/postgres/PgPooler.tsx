import JobDialog from "@/components/JobDialog";
import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { useImperativeHandle, useState, type Ref } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { CircleAlert, CircleArrowUp, Network } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { deletePgPooler, type PgInstance } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import MetricChart from "@/components/metrics/MetricChart";
import { round } from "@/components/metrics/metrics";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { describeError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { formatAge, linkTo, poolerDots, poolerTotal } from "./pg";
import SkeletonRows from "@/components/SkeletonRows";

type PgPoolerHandle = {
  disable: () => void;
};
type Props = {
  instance: PgInstance;
  ref?: Ref<PgPoolerHandle | null>;
  onConfigure?: () => void;
};
export default function PgPooler({ instance, ref, onConfigure }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const query = useQuery({
    ...queries.pgPooler(id),
    refetchInterval: 15_000,
  });
  const pooler = query.data;
  const running = pooler?.state === "running";
  const pools = useQuery({
    ...queries.pgPools(id),
    enabled: running,
    refetchInterval: 5_000,
  });
  const rows = [...(pools.data ?? [])].sort(
    (a, b) => a.database.localeCompare(b.database) || a.user.localeCompare(b.user),
  );
  const [range, setRange] = useState<"1h" | "24h" | "7d">("1h");
  const ranges = (["1h", "24h", "7d"] as const).map((v) => ({
    value: v,
    label: t(`postgres.pooler.range.${v}`),
  }));
  const stats = useQuery({
    ...queries.pgPoolerStats(id, range),
    enabled: !!pooler?.enabled,
    refetchInterval: 60_000,
  });
  const traffic = (() => {
    const d = stats.data;
    const tps = poolerTotal(d?.series, "tps");
    const qps = poolerTotal(d?.series, "qps");
    const wait = poolerTotal(d?.series, "wait");
    return {
      from: d?.from ?? 0,
      to: d?.to ?? 0,
      step: d?.step ?? 60,
      tps,
      qps,
      wait,
      empty: !tps.length && !wait.length,
      last: (p: [number, number][]) => round(p[p.length - 1]?.[1] ?? 0),
    };
  })();
  const [remove, updateRemove] = useImmer({
    open: false,
    busy: false,
    error: "",
  });
  const [job, updateJob] = useImmer({
    open: false,
    id: "",
  });
  function refresh() {
    void qc.invalidateQueries({
      queryKey: ["pg-pooler", id],
    });
    void qc.invalidateQueries({
      queryKey: ["pg-pools", id],
    });
  }
  async function doRemove() {
    updateRemove((d) => {
      d.busy = true;
      d.error = "";
    });
    try {
      const { data } = await withSudo(() =>
        deletePgPooler({
          path: {
            id: id,
          },
        }),
      );
      updateRemove((d) => {
        d.open = false;
      });
      updateJob({
        open: true,
        id: data.job_id,
      });
    } catch (err) {
      if (!isSudoCanceled(err))
        updateRemove((d) => {
          d.error = describeError(err);
        });
    } finally {
      updateRemove((d) => {
        d.busy = false;
      });
    }
  }
  useImperativeHandle(ref, () => ({
    disable: () => updateRemove({ open: true, busy: false, error: "" }),
  }));
  return (
    <>
      {query.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(query.error)}</ErrorAlert>
      ) : query.isPending ? (
        <SkeletonRows className="p-4" row="h-8" />
      ) : !pooler?.enabled ? (
        <Empty className="py-10">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <Network />
            </EmptyMedia>
            <EmptyTitle>{t("postgres.pooler.emptyTitle")}</EmptyTitle>
            <EmptyDescription>{t("postgres.pooler.emptyHint")}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button
              onClick={() => {
                onConfigure?.();
              }}
            >
              {t("postgres.pooler.enable")}
            </Button>
          </EmptyContent>
        </Empty>
      ) : pooler ? (
        <>
          <div className="grid gap-x-6 gap-y-4 border-b p-4 sm:grid-cols-2 lg:grid-cols-4">
            <div className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">{t("postgres.pooler.status")}</span>
              <span className="flex items-center gap-2 text-xs font-medium">
                <span className={cn(["size-2 shrink-0 rounded-full", poolerDots[pooler.state]])} />
                {t(`postgres.pooler.state.${pooler.state}`)}
              </span>
              {pooler.upgrade ? (
                <span className="text-muted-foreground flex items-start gap-1 text-xs">
                  <CircleArrowUp className="text-info mt-px size-3.5 shrink-0" />
                  {t("postgres.pooler.upgrade")}
                </span>
              ) : pooler.version ? (
                <span className="text-muted-foreground text-xs">
                  {"PgBouncer "}
                  {pooler.version}
                </span>
              ) : null}
            </div>
            <div className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">{t("postgres.pooler.address")}</span>
              <span
                title={`${pooler.host}:6432`}
                className="truncate font-mono text-xs font-medium"
              >
                {pooler.host}
                :6432
              </span>
              <span className="text-muted-foreground font-mono text-xs">
                {t("postgres.pooler.hostPort", {
                  port: pooler.port ?? "",
                })}
              </span>
              <span className="text-muted-foreground text-xs">
                {pooler.server_socket
                  ? t("postgres.pooler.serverSocket")
                  : instance.recreate
                    ? t("postgres.pooler.serverTcp")
                    : pooler.upgrade
                      ? t("postgres.pooler.serverTcpPooler")
                      : t("postgres.pooler.serverTcpHba")}
              </span>
            </div>
            <div className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">{t("postgres.pooler.servers")}</span>
              <span className="text-xs font-medium tabular-nums">
                {t("postgres.pooler.serversValue", {
                  limit: pooler.settings.max_db_connections ?? "",
                })}
              </span>
              {pooler.budget !== undefined ? (
                <span className="text-muted-foreground text-xs tabular-nums">
                  {t("postgres.pooler.budget", {
                    budget: pooler.budget,
                  })}
                </span>
              ) : null}
            </div>
            <div className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">{t("postgres.pooler.mode")}</span>
              <span className="text-xs font-medium">
                {t(`postgres.pooler.modes.${pooler.settings.pool_mode || "transaction"}`)}
              </span>
              <span className="text-muted-foreground text-xs tabular-nums">
                {t("postgres.pooler.clients")}
                {": "}
                {t("postgres.pooler.clientsValue", {
                  limit: pooler.settings.max_client_conn ?? "",
                })}
              </span>
              {pooler.settings.databases?.length ? (
                <div className="mt-1 flex flex-wrap gap-1.5">
                  {pooler.settings.databases.map((d) => (
                    <Badge key={d.name} variant="secondary">
                      <span className="font-mono">{d.name}</span>
                      {" · "}
                      {t(`postgres.pooler.modes.${d.pool_mode}`)}
                    </Badge>
                  ))}
                </div>
              ) : null}
            </div>
          </div>
          <div className="flex flex-col gap-2 border-b p-4">
            <span className="text-muted-foreground text-xs">{t("postgres.pooler.pooled")}</span>
            {pooler.pooled.length ? (
              <div className="flex flex-wrap gap-1.5">
                {pooler.pooled.map((l) => (
                  <Badge key={l.id} variant="outline" render={<RouterLink to={linkTo(l)} />}>
                    {l.name}
                    <span className="text-muted-foreground font-mono">{l.database}</span>
                  </Badge>
                ))}
              </div>
            ) : null}
            {pooler.pooled.length ? null : (
              <span className="text-muted-foreground text-sm">{t("postgres.pooler.noPooled")}</span>
            )}
          </div>
          <div className="flex flex-col gap-3 border-b p-4">
            <div className="flex items-center justify-between gap-3">
              <span className="text-muted-foreground text-sm">{t("postgres.pooler.traffic")}</span>
              <SegmentedControl value={range} onValueChange={setRange} options={ranges} />
            </div>
            {stats.isPending ? (
              <Skeleton className="h-[120px]" />
            ) : traffic.empty ? (
              <EmptyRow className="py-4">{t("postgres.pooler.noTraffic")}</EmptyRow>
            ) : (
              <div className="grid gap-x-6 gap-y-4 md:grid-cols-2">
                <div className="flex min-w-0 flex-col gap-2">
                  <div className="flex flex-wrap items-baseline justify-between gap-x-3 text-xs">
                    <span className="text-xs font-medium tabular-nums">
                      {t("postgres.pooler.tpsValue", {
                        tps: traffic.last(traffic.tps),
                        qps: traffic.last(traffic.qps),
                      })}
                    </span>
                    <span className="text-muted-foreground flex items-center gap-3">
                      <span className="flex items-center gap-1.5">
                        <span className="bg-foreground h-0.5 w-2.5 rounded" />
                        {t("postgres.pooler.tps")}
                      </span>
                      <span className="flex items-center gap-1.5">
                        <span className="bg-info h-0.5 w-2.5 rounded" />
                        {t("postgres.pooler.qps")}
                      </span>
                    </span>
                  </div>
                  <MetricChart
                    series={[
                      {
                        label: t("postgres.pooler.tps"),
                        points: traffic.tps,
                        tone: "primary",
                      },
                      {
                        label: t("postgres.pooler.qps"),
                        points: traffic.qps,
                        tone: "info",
                      },
                    ]}
                    from={traffic.from}
                    to={traffic.to}
                    step={traffic.step}
                    format={(v: number) => round(v)}
                  />
                </div>
                <div className="flex min-w-0 flex-col gap-2">
                  <div className="flex flex-wrap items-baseline justify-between gap-x-3 text-xs">
                    <span className="text-xs font-medium tabular-nums">
                      {t("postgres.pooler.waitValue", {
                        ms: traffic.last(traffic.wait),
                      })}
                    </span>
                    <span className="text-muted-foreground">{t("postgres.pooler.waitHint")}</span>
                  </div>
                  <MetricChart
                    series={[
                      {
                        label: t("postgres.pooler.wait"),
                        points: traffic.wait,
                        tone: "primary",
                      },
                    ]}
                    from={traffic.from}
                    to={traffic.to}
                    step={traffic.step}
                    format={(v: number) => round(v)}
                  />
                </div>
              </div>
            )}
          </div>
          {running && pools.isError ? (
            <Alert variant="warning" className="m-4 w-auto">
              <CircleAlert />
              <AlertDescription className="break-words">
                {describeError(pools.error)}
              </AlertDescription>
            </Alert>
          ) : running && rows.length ? (
            <div className="overflow-x-auto">
              <Table className="min-w-[680px]">
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="pl-4">{t("postgres.pooler.col.database")}</TableHead>
                    <TableHead>{t("postgres.pooler.col.user")}</TableHead>
                    <TableHead>{t("postgres.pooler.col.mode")}</TableHead>
                    <TableHead className="text-right">{t("postgres.pooler.col.clients")}</TableHead>
                    <TableHead className="text-right">{t("postgres.pooler.col.waiting")}</TableHead>
                    <TableHead className="text-right">{t("postgres.pooler.col.servers")}</TableHead>
                    <TableHead className="pr-4 text-right">
                      {t("postgres.pooler.col.wait")}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {rows.map((p) => (
                    <TableRow key={`${p.database}/${p.user}`}>
                      <TableCell className="pl-4 font-mono">{p.database}</TableCell>
                      <TableCell className="font-mono">{p.user}</TableCell>
                      <TableCell className="text-muted-foreground">
                        {p.pool_mode === "session" || p.pool_mode === "transaction"
                          ? t(`postgres.pooler.modes.${p.pool_mode}`)
                          : p.pool_mode}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">{p.clients_active}</TableCell>
                      <TableCell
                        className={cn([
                          "text-right tabular-nums",
                          p.clients_waiting ? "font-medium" : "text-muted-foreground",
                        ])}
                      >
                        {p.clients_waiting}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        {p.servers_active}{" "}
                        {p.servers_idle ? (
                          <span className="text-muted-foreground text-xs">
                            {t("postgres.pooler.idle", { n: p.servers_idle })}
                          </span>
                        ) : null}
                      </TableCell>
                      <TableCell
                        className={cn([
                          "pr-4 text-right tabular-nums",
                          p.max_wait >= 5
                            ? "text-warning-fg"
                            : p.max_wait
                              ? ""
                              : "text-muted-foreground",
                        ])}
                      >
                        {p.max_wait ? formatAge(p.max_wait) : "0"}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          ) : running ? (
            <EmptyRow>{t("postgres.pooler.noPools")}</EmptyRow>
          ) : null}
        </>
      ) : null}
      <ConfirmDialog
        open={remove.open}
        onOpenChange={(v) =>
          updateRemove((d) => {
            d.open = v;
          })
        }
        title={t("postgres.pooler.disableTitle", {
          name: instance.name,
        })}
        message={t("postgres.pooler.disableWarn")}
        action={t("postgres.pooler.disable")}
        busy={remove.busy}
        error={remove.error}
        onConfirm={doRemove}
      />
      <JobDialog
        open={job.open}
        onOpenChange={(v) =>
          updateJob((d) => {
            d.open = v;
          })
        }
        title={t("postgres.pooler.removeTitle", { name: instance.name })}
        hint={t("postgres.pooler.disableWarn")}
        jobId={job.id}
        onFinished={refresh}
      />
    </>
  );
}
