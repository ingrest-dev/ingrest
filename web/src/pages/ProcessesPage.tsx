import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Cpu, Play, Plus, RotateCw, Square } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { processAction, type Process } from "@/api/gen";
import KpiStrip from "@/components/KpiStrip";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import StatusBadge from "@/components/StatusBadge";
import { formatBytes } from "@/components/containers/ctr";
import ProcessDetailSheet from "@/components/procs/ProcessDetailSheet";
import ProcessSheet from "@/components/procs/ProcessSheet";
import { cpuText, isRunning, procTone } from "@/components/procs/procs";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDuration } from "@/composables/datetime";
import { describeError, notifyError } from "@/composables/feedback";
import { queries } from "@/queries";
import { tx } from "@/i18n";

type Props = Record<string, never>;
export default function ProcessesPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const list = useQuery({
    ...queries.processes(),
    refetchInterval: 5000,
  });
  const items = list.data ?? [];
  const kpis = (() => {
    const all = items;
    const running = all.filter((p) => p.status.active === "active").length;
    const failed = all.filter(
      (p) => p.status.active === "failed" || p.status.active === "missing",
    ).length;
    const memory = all.reduce((s, p) => s + (p.status.memory ?? 0), 0);
    const restarts = all.reduce((s, p) => s + p.status.restarts, 0);
    return [
      {
        label: t("procs.kpi.total"),
        value: all.length,
        sub: t("procs.kpi.autostart", { n: all.filter((p) => p.spec.autostart).length }),
      },
      {
        label: t("procs.kpi.running"),
        value: running,
        tone: "success" as const,
        sub: running ? t("procs.kpi.ok") : undefined,
      },
      {
        label: t("procs.kpi.failed"),
        value: failed,
        tone: failed ? ("destructive" as const) : ("default" as const),
        sub: failed ? t("procs.kpi.check") : t("procs.kpi.none"),
      },
      {
        label: t("procs.kpi.memory"),
        value: formatBytes(memory),
        sub: t("procs.kpi.restarts", { n: restarts }),
      },
    ];
  })();
  const route = useRoute();
  const router = useRouter();
  const selectedId = typeof route.query.p === "string" ? route.query.p : "";
  const selected = items.find((p) => p.id === selectedId) ?? null;
  const detailOpen = !!selected;
  const setDetailOpen = (v: boolean) => {
    if (!v) void router.patch({ p: undefined });
  };
  function openDetail(p: Process) {
    void router.patch({ p: p.id });
  }
  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<Process | null>(null);
  function openForm(p: Process | null) {
    setEditing(p);
    setFormOpen(true);
  }
  function saved(p: Process) {
    void qc.invalidateQueries({
      queryKey: ["processes"],
    });
    openDetail(p);
  }
  const [busy, setBusy] = useState("");
  async function act(p: Process, action: "start" | "stop" | "restart") {
    setBusy(`${action}:${p.id}`);
    try {
      await processAction({
        path: {
          id: p.id,
          action,
        },
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
      void qc.invalidateQueries({
        queryKey: ["processes"],
      });
    }
  }
  function stateText(p: Process) {
    const s = p.status;
    const base = tx(`procs.states.${s.active}`, { n: s.active });
    if (s.active === "active" && s.since) return { label: base, detail: formatDuration(s.since) };
    if (s.sub === "auto-restart") return { label: t("procs.states.restarting") };
    if (s.active === "failed" && s.exit_status !== undefined)
      return { label: base, detail: t("procs.exitCode", { code: s.exit_status }) };
    return { label: base };
  }
  return (
    <>
      <PageHeader title={t("procs.title")} subtitle={t("procs.subtitle")}>
        <Button
          onClick={() => {
            openForm(null);
          }}
        >
          <Plus />
          {t("procs.new")}
        </Button>
      </PageHeader>
      {list.isError ? <ErrorAlert>{describeError(list.error)}</ErrorAlert> : null}
      {items.length ? <KpiStrip items={kpis} /> : null}
      <ListCard>
        <Table className="min-w-[880px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-4">{t("procs.cols.process")}</TableHead>
              <TableHead>{t("procs.cols.status")}</TableHead>
              <TableHead>{t("procs.cols.user")}</TableHead>
              <TableHead className="text-right">CPU</TableHead>
              <TableHead className="text-right">{t("procs.cols.memory")}</TableHead>
              <TableHead className="text-right">{t("procs.cols.restarts")}</TableHead>
              <TableHead className="w-[96px]" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={7}>
                    <Skeleton className="h-9" />
                  </TableCell>
                </TableRow>
              ))
            ) : !items.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={7} className="p-0">
                  <Empty className="py-10">
                    <EmptyHeader>
                      <EmptyMedia variant="icon">
                        <Cpu />
                      </EmptyMedia>
                      <EmptyTitle>{t("procs.empty")}</EmptyTitle>
                      <EmptyDescription>{t("procs.emptyHint")}</EmptyDescription>
                    </EmptyHeader>
                  </Empty>
                </TableCell>
              </TableRow>
            ) : (
              items.map((p) => (
                <TableRow
                  key={p.id}
                  onActivate={() => {
                    openDetail(p);
                  }}
                  className={cn(["cursor-pointer", selectedId === p.id && "bg-muted/50"])}
                >
                  <TableCell className="max-w-[360px] pl-4">
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <span className="flex min-w-0 items-baseline gap-1.5">
                        <span className="shrink-0 font-medium">{p.name}</span>
                        {p.spec.description ? (
                          <span className="text-muted-foreground truncate text-xs">
                            {p.spec.description}
                          </span>
                        ) : null}
                      </span>
                      <code className="text-muted-foreground truncate font-mono text-xs">
                        {p.spec.command}
                      </code>
                    </div>
                  </TableCell>
                  <TableCell>
                    <StatusBadge tone={procTone(p)} detail={stateText(p).detail}>
                      {stateText(p).label}
                    </StatusBadge>
                  </TableCell>
                  <TableCell className="text-foreground/90 font-mono text-xs">
                    {p.spec.user || "root"}
                  </TableCell>
                  <TableCell className="text-right text-xs tabular-nums">
                    {cpuText(p.status.cpu)}
                  </TableCell>
                  <TableCell className="text-right text-xs tabular-nums">
                    {p.status.memory !== undefined ? formatBytes(p.status.memory) : "—"}{" "}
                    {p.spec.memory_max ? (
                      <span className="text-muted-foreground">
                        {" / "}
                        {p.spec.memory_max}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell
                    className={cn([
                      "text-right text-xs tabular-nums",
                      p.status.restarts ? "text-warning-fg" : "text-muted-foreground",
                    ])}
                  >
                    {p.status.restarts}
                  </TableCell>
                  <TableCell
                    onClick={(e) => {
                      e.stopPropagation();
                    }}
                    className="pr-4"
                  >
                    <div className="flex items-center justify-end gap-1">
                      {isRunning(p) ? (
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          title={t("procs.stop")}
                          disabled={!!busy}
                          onClick={() => {
                            void act(p, "stop");
                          }}
                        >
                          {busy === `stop:${p.id}` ? <Spinner swap /> : <Square />}
                        </Button>
                      ) : (
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          title={t("procs.start")}
                          disabled={!!busy}
                          onClick={() => {
                            void act(p, "start");
                          }}
                        >
                          {busy === `start:${p.id}` ? <Spinner swap /> : <Play />}
                        </Button>
                      )}
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        title={t("procs.restartNow")}
                        disabled={!!busy}
                        onClick={() => {
                          void act(p, "restart");
                        }}
                      >
                        {busy === `restart:${p.id}` ? <Spinner swap /> : <RotateCw />}
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </ListCard>
      <ProcessDetailSheet
        open={detailOpen}
        onOpenChange={setDetailOpen}
        proc={selected}
        onEdit={(p) => openForm(p)}
      />
      <ProcessSheet open={formOpen} onOpenChange={setFormOpen} proc={editing} onSaved={saved} />
    </>
  );
}
