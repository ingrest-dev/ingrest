import FactGrid from "@/components/FactGrid";
import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  CircleAlert,
  CircleCheck,
  CircleSlash,
  CircleStop,
  CircleX,
  History,
  LoaderCircle,
  Pencil,
  Play,
  Trash2,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  cancelCronRun,
  deleteCronJob,
  getCronRun,
  listCronRuns,
  runCronJob,
  type CronJob,
  type CronRun,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import ConfirmDialog from "@/components/ConfirmDialog";
import {
  cleanOutput,
  commandLine,
  describeSchedule,
  formatRun,
  formatSeconds,
  statusText,
  targetLabel,
  useBackupSets,
  type RunStatus,
} from "@/components/cron/cron";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { withSudo } from "@/composables/sudo";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { RowButton } from "@/components/kit/row-button";

type Props = {
  job: CronJob | null;
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onEdit?: (job: CronJob) => void };
export default function CronDetailSheet({ job, open = false, onOpenChange, onEdit }: Props) {
  const { t } = useTranslation();
  const { names: setNames } = useBackupSets();
  const qc = useQueryClient();
  const jobId = job?.id ?? "";
  const runs = useQuery({
    queryKey: ["cron-runs", jobId],
    queryFn: async () =>
      (
        await listCronRuns({
          path: {
            id: jobId,
          },
          query: {
            limit: 50,
          },
        })
      ).data.items,
    enabled: open && !!jobId,
  });
  const items = runs.data ?? [];
  const [picked, setPicked] = useState("");
  const [pickedJob, setPickedJob] = useState(jobId);
  if (pickedJob !== jobId) {
    setPickedJob(jobId);
    setPicked("");
  }
  const selectedId = picked || items[0]?.id || "";
  const run = useQuery({
    queryKey: ["cron-run", selectedId],
    queryFn: async () =>
      (
        await getCronRun({
          path: {
            id: selectedId,
          },
        })
      ).data,
    enabled: open && !!selectedId,
    refetchInterval: (q) => (q.state.data?.status === "running" ? 1000 : false),
  });
  const output = cleanOutput(run.data?.output ?? "");
  const icons: Record<RunStatus, typeof CircleCheck> = {
    running: LoaderCircle,
    succeeded: CircleCheck,
    failed: CircleX,
    timeout: CircleX,
    canceled: CircleSlash,
    skipped: CircleAlert,
    missed: CircleAlert,
  };
  function runMeta(r: CronRun) {
    if (r.status === "running") return t("cron.status.running");
    const parts: string[] = [t(`cron.status.${r.status}`)];
    if (r.exit_code !== undefined && r.exit_code !== 0) parts.push(`exit ${r.exit_code}`);
    if (r.status !== "skipped" && r.status !== "missed") parts.push(formatSeconds(r.duration));
    if (r.trigger === "manual") parts.push(r.actor || t("cron.manual"));
    return parts.join(" · ");
  }
  const stats = (() => {
    const done = items.filter((r) => !["running", "skipped", "canceled"].includes(r.status));
    const ok = done.filter((r) => r.status === "succeeded").length;
    const timed = items.filter((r) => r.status === "succeeded" || r.status === "failed");
    const avg = timed.length ? timed.reduce((n, r) => n + r.duration, 0) / timed.length : undefined;
    const j = job;
    return [
      {
        k: t("cron.stats.success", { count: items.length }),
        v: done.length ? `${Math.round((ok / done.length) * 100)}%` : "—",
      },
      {
        k: t("cron.stats.avg"),
        v: avg !== undefined ? formatSeconds(avg) : "—",
      },
      {
        k: t("cron.timeout"),
        v: formatSeconds(j?.spec.timeout || 600),
      },
      {
        k: t("cron.col.next"),
        v: j?.enabled ? (j.next_run ? formatRun(j.next_run) : "—") : t("cron.paused"),
      },
    ];
  })();
  const [busy, setBusy] = useState("");
  const [rebootOpen, setRebootOpen] = useState(false);
  function runNow() {
    if (job?.spec.kind === "reboot") setRebootOpen(true);
    else void start();
  }
  async function confirmReboot() {
    await start();
    setRebootOpen(false);
  }
  async function start() {
    if (!job) return;
    setBusy("run");
    try {
      const id = job.id;
      const { data } = await withSudo(() =>
        runCronJob({
          path: {
            id,
          },
        }),
      );
      setPicked(data.run_id);
      await qc.invalidateQueries({
        queryKey: ["cron-runs", job.id],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  async function cancel() {
    if (!selectedId) return;
    setBusy("cancel");
    try {
      await cancelCronRun({
        path: {
          id: selectedId,
        },
      });
      await run.refetch();
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  async function remove() {
    if (!job) return;
    setBusy("delete");
    setDeleteError("");
    try {
      await deleteCronJob({
        path: {
          id: job.id,
        },
      });
      notifySuccess(
        t("cron.deleted", {
          name: job.name,
        }),
      );
      setConfirmOpen(false);
      onOpenChange?.(false);
      void qc.invalidateQueries({
        queryKey: ["cron"],
      });
    } catch (err) {
      setDeleteError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="md">
          <SheetHeader className="flex-row items-start gap-2">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <SheetTitle className="truncate">{job?.name}</SheetTitle>
              <SheetDescription className="truncate">
                {job ? `${describeSchedule(job.spec.schedule)} · ${targetLabel(job)}` : ""}
              </SheetDescription>
            </div>
            <Button variant="outline" disabled={busy === "run"} onClick={runNow}>
              {busy === "run" ? <Spinner swap /> : <Play />}
              {t("cron.run")}
            </Button>
            <Button
              variant="ghost"
              size="icon"
              title={t("common.delete")}
              onClick={() => {
                setConfirmOpen(true);
              }}
            >
              <Trash2 />
            </Button>
            <Button
              variant="outline"
              onClick={() => {
                if (job) onEdit?.(job);
              }}
              className="max-sm:hidden"
            >
              <Pencil />
              {t("common.edit")}
            </Button>
            <Button
              variant="outline"
              size="icon"
              title={t("common.edit")}
              onClick={() => {
                if (job) onEdit?.(job);
              }}
              className="sm:hidden"
            >
              <Pencil />
            </Button>
          </SheetHeader>
          <FactGrid items={stats} />
          <div className="flex min-h-0 flex-1 flex-col sm:flex-row">
            <div className="max-h-[30vh] shrink-0 overflow-auto border-b sm:max-h-none sm:w-[220px] sm:border-r sm:border-b-0">
              {runs.isPending ? (
                Array.from({ length: 5 }, (_, i) => i + 1).map((i) => (
                  <div key={i} className="border-accent border-b px-3.5 py-2.5">
                    <Skeleton className="h-8" />
                  </div>
                ))
              ) : !items.length ? (
                <EmptyRow icon={<History />}>{t("cron.noRuns")}</EmptyRow>
              ) : null}
              {items.map((r) => (
                <RowButton
                  key={r.id}
                  onClick={() => {
                    setPicked(r.id);
                  }}
                  className={cn([
                    "border-accent hover:bg-muted/50 flex w-full items-center gap-2 border-b px-3.5 py-2.5 text-left",
                    r.id === selectedId ? "bg-muted hover:bg-muted" : "",
                  ])}
                >
                  <Dynamic
                    is={icons[r.status]}
                    className={cn([
                      "size-3.5 shrink-0",
                      statusText[r.status],
                      r.status === "running" ? "animate-spin" : "",
                    ])}
                  />
                  <span className="flex min-w-0 flex-1 flex-col gap-px">
                    <span className="truncate text-xs">
                      {formatRun(r.scheduled_at ?? r.started_at)}
                    </span>
                    <span className="text-muted-foreground truncate text-xs">{runMeta(r)}</span>
                  </span>
                </RowButton>
              ))}
            </div>
            <div className="flex min-h-[240px] min-w-0 flex-1 flex-col">
              <div className="text-muted-foreground flex h-8.25 shrink-0 items-center gap-2 border-b px-3.5 text-xs">
                <span className="min-w-0 flex-1 truncate font-mono">
                  {job ? `${targetLabel(job)} · ${commandLine(job, setNames)}` : ""}
                </span>
                {run.data?.status === "running" ? (
                  <Button variant="ghost" size="xs" disabled={busy === "cancel"} onClick={cancel}>
                    {busy === "cancel" ? <Spinner swap /> : <CircleStop />}
                    {t("cron.cancelRun")}
                  </Button>
                ) : null}
              </div>
              <div className="flex min-h-0 flex-1 flex-col gap-2 overflow-auto p-3.5 text-xs">
                {run.data ? (
                  <>
                    {output ? (
                      <CodeView
                        text={output}
                        language="ansi"
                        lineNumbers={false}
                        wrap
                        maxHeight="none"
                      />
                    ) : (
                      <p className="text-muted-foreground">
                        {run.data.status === "running"
                          ? t("cron.waitingOutput")
                          : t("cron.noOutput")}
                      </p>
                    )}
                    {run.data.status === "canceled" ? (
                      <p className="text-muted-foreground">{t("cron.status.canceled")}</p>
                    ) : run.data.error ? (
                      <p
                        className={cn(
                          run.data.status === "failed" || run.data.status === "timeout"
                            ? "text-destructive"
                            : "text-warning-fg",
                        )}
                      >
                        {run.data.error}
                      </p>
                    ) : run.data.status === "succeeded" ? (
                      <p className="text-success">
                        {run.data.exit_code !== undefined ? `exit ${run.data.exit_code} · ` : ""}
                        {formatSeconds(run.data.duration)}
                      </p>
                    ) : null}
                  </>
                ) : !items.length && !runs.isPending ? (
                  <p className="text-muted-foreground">{t("cron.noRunsHint")}</p>
                ) : null}
              </div>
            </div>
          </div>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={rebootOpen}
        onOpenChange={setRebootOpen}
        title={t("cron.reboot.runTitle")}
        message={t("cron.reboot.runText", { n: job?.spec.lead ?? 15 })}
        action={t("cron.reboot.runAction")}
        busy={busy === "run"}
        onConfirm={confirmReboot}
      />
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={t("cron.deleteTitle")}
        message={t("cron.deleteText", {
          name: job?.name ?? "",
        })}
        items={[
          {
            icon: History,
            text: t("cron.deleteHistory"),
          },
        ]}
        action={t("common.delete")}
        busy={busy === "delete"}
        error={deleteError}
        onConfirm={remove}
      />
    </>
  );
}
