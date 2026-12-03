import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useEffect, useEffectEvent, useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { nextTick, useIntervalFn } from "@/lib/hooks";
import { Badge } from "@/components/kit/badge";
import {
  CircleAlert,
  CircleCheck,
  CircleSlash,
  CircleX,
  LoaderCircle,
  Play,
  Plus,
  Server,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  listSystemTasks,
  runCronJob,
  runSystemTask,
  setCronJobEnabled,
  setSystemTaskPaused,
  type CronJob,
  type SystemTask,
} from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import ConfirmDialog from "@/components/ConfirmDialog";
import CronDetailSheet from "@/components/cron/CronDetailSheet";
import CronSheet from "@/components/cron/CronSheet";
import {
  commandLine,
  describeSchedule,
  everyText,
  expand,
  formatRun,
  formatSeconds,
  kindIcons,
  upcoming,
  statusBars,
  statusText,
  targetLabel,
  useBackupSets,
  type RunStatus,
} from "@/components/cron/cron";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatTime, setServerZone, wallClock } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { useNewQuery } from "@/composables/newQuery";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { tx } from "@/i18n";

type Props = Record<string, never>;
export default function CronPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const { names: setNames } = useBackupSets();
  const list = useQuery(queries.cron());
  const jobs = list.data?.items ?? [];
  const system = useQuery({
    queryKey: ["cron", "system"],
    queryFn: async () => (await listSystemTasks()).data.items,
  });
  const systemTasks = system.data ?? [];
  const timezone = list.data?.timezone ?? "";
  useEffect(() => {
    setServerZone(timezone);
  }, [timezone]);
  const [now, setNow] = useState(() => new Date());
  useIntervalFn(() => setNow(new Date()), 30_000);
  const day = 86_400_000;
  const timeline = (() => {
    const points: {
      x: string;
      top: boolean;
      tone: string;
      title: string;
    }[] = [];
    jobs
      .filter((j) => j.enabled)
      .forEach((j, i) => {
        let runs: Date[];
        try {
          runs = upcoming(j.spec.schedule, 49, now, day);
        } catch {
          return;
        }
        if (runs.length > 48) return;
        const failed = j.last_run && ["failed", "timeout"].includes(j.last_run.status);
        for (const d of runs) {
          points.push({
            x: `${(((d.getTime() - now.getTime()) / day) * 100).toFixed(2)}%`,
            top: i % 2 === 1,
            tone: failed ? "bg-destructive" : "bg-primary",
            title: `${j.name} · ${formatRun(d, now)}`,
          });
        }
      });
    return points;
  })();
  const frequent = jobs.some(
    (j) => j.enabled && timeline.every((p) => !p.title.startsWith(`${j.name} ·`)),
  );
  const ticks = Array.from(
    {
      length: 7,
    },
    (_, i) => {
      if (i === 0) return t("cron.now");
      return formatTime(wallClock(new Date(now.getTime() + i * 4 * 3_600_000)));
    },
  );
  const statusIcons: Record<RunStatus, typeof CircleCheck> = {
    running: LoaderCircle,
    succeeded: CircleCheck,
    failed: CircleX,
    timeout: CircleX,
    canceled: CircleSlash,
    skipped: CircleAlert,
    missed: CircleAlert,
  };
  function bars(j: CronJob) {
    const recent = j.recent as RunStatus[];
    return [
      ...Array.from(
        {
          length: 10 - recent.length,
        },
        () => "bg-input",
      ),
      ...recent.map((s) => statusBars[s]),
    ];
  }
  function lastText(j: CronJob) {
    if (j.running) return t("cron.status.running");
    const r = j.last_run;
    if (!r) return t("cron.neverRan");
    const parts = [formatRun(r.finished_at ?? r.started_at, now)];
    if (r.status !== "skipped" && r.status !== "missed") parts.push(formatSeconds(r.duration));
    return parts.join(" · ");
  }
  function lastStatus(j: CronJob): RunStatus | undefined {
    return j.running ? "running" : j.last_run?.status;
  }
  const [selectedId, setSelectedId] = useState("");
  const selected = jobs.find((j) => j.id === selectedId) ?? null;
  const [detailOpen, setDetailOpen] = useState(false);
  function openDetail(j: CronJob) {
    setSelectedId(j.id);
    setDetailOpen(true);
  }
  const route = useRoute();
  const router = useRouter();
  const jobParam = route.query.job;
  const jobItems = list.data?.items;
  const openFromQuery = useEffectEvent((id: string | undefined, items: CronJob[] | undefined) => {
    const j = id ? items?.find((x) => x.id === id) : undefined;
    if (!j) return;
    openDetail(j);
    void router.patch({ job: undefined });
  });
  useEffect(() => {
    openFromQuery(jobParam, jobItems);
  }, [jobParam, jobItems]);
  const [focusTask, setFocusTask] = useState("");
  const taskParam = route.query.task;
  const systemItems = system.data;
  const focusFromQuery = useEffectEvent(
    async (key: string | undefined, items: SystemTask[] | undefined) => {
      if (typeof key !== "string" || !items?.some((x) => x.key === key)) return;
      setFocusTask(key);
      void router.patch({ task: undefined });
      await nextTick();
      document.getElementById(`task-${key}`)?.scrollIntoView({
        block: "center",
        behavior: "smooth",
      });
      setTimeout(() => {
        setFocusTask("");
      }, 2500);
    },
  );
  useEffect(() => {
    void focusFromQuery(taskParam, systemItems);
  }, [taskParam, systemItems]);
  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<CronJob | null>(null);
  function openForm(j: CronJob | null) {
    setEditing(j);
    setFormOpen(true);
  }
  function saved(j: CronJob) {
    void qc.invalidateQueries({
      queryKey: ["cron"],
    });
    setSelectedId(j.id);
  }
  const [busy, setBusy] = useState("");
  const [rebootJob, setRebootJob] = useState<CronJob | null>(null);
  const [rebootOpen, setRebootOpen] = useState(false);
  function run(j: CronJob) {
    if (j.spec.kind !== "reboot") return start(j);
    setRebootJob(j);
    setRebootOpen(true);
  }
  async function confirmReboot() {
    if (rebootJob) await start(rebootJob);
    setRebootOpen(false);
  }
  async function start(j: CronJob) {
    setBusy(`run:${j.id}`);
    try {
      await withSudo(() =>
        runCronJob({
          path: {
            id: j.id,
          },
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["cron"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  async function toggle(j: CronJob, enabled: boolean) {
    setBusy(`toggle:${j.id}`);
    try {
      await withSudo(() =>
        setCronJobEnabled({
          path: {
            id: j.id,
          },
          body: {
            enabled,
          },
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["cron"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  function systemStatus(x: SystemTask): RunStatus | undefined {
    if (x.running) return "running";
    if (!x.last_run) return undefined;
    return x.last_error ? "failed" : "succeeded";
  }
  function systemLast(x: SystemTask) {
    if (x.running) return t("cron.status.running");
    if (!x.last_run) return t("cron.system.notYet");
    return `${formatRun(x.last_run, now)} · ${formatSeconds((x.last_duration_ms ?? 0) / 1000)}`;
  }
  async function runSystem(x: SystemTask) {
    setBusy(`run:${x.key}`);
    try {
      await runSystemTask({
        path: {
          key: x.key,
        },
      });
      notifySuccess(
        t("cron.system.started", {
          name: tx(`cron.system.names.${x.key.replace(".", "_")}`),
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["cron", "system"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  async function pauseSystem(x: SystemTask, enabled: boolean) {
    setBusy(`toggle:${x.key}`);
    try {
      await withSudo(() =>
        setSystemTaskPaused({
          path: {
            key: x.key,
          },
          body: {
            paused: !enabled,
          },
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["cron", "system"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  useNewQuery(() => openForm(null));
  return (
    <>
      <PageHeader title={t("cron.title")} subtitle={t("cron.subtitle")}>
        <Button
          onClick={() => {
            openForm(null);
          }}
        >
          <Plus />
          {t("cron.new")}
        </Button>
      </PageHeader>
      {list.isError ? <ErrorAlert>{describeError(list.error)}</ErrorAlert> : null}
      {jobs.length ? (
        <FormSection
          title={t("cron.next24")}
          description={
            t("cron.upcoming", { count: timeline.length }) +
            (frequent ? ` · ${t("cron.frequentHidden")}` : "")
          }
          bodyClass="gap-2.5"
        >
          <div className="relative h-9">
            <div className="bg-accent absolute inset-x-0 top-4.25 h-0.5 rounded-xs" />
            <div className="bg-primary absolute top-2.5 left-0 h-4 w-0.5 rounded-xs" />
            {timeline.map((p, i) => (
              <div
                key={i}
                title={p.title}
                className={cn([
                  "ring-background absolute -ml-1 size-2 rounded-full ring-2",
                  p.top ? "top-1" : "top-4.5",
                  p.tone,
                ])}
                style={{
                  left: p.x,
                }}
              />
            ))}
          </div>
          <div className="text-muted-foreground/70 flex justify-between text-xs tabular-nums">
            {ticks.map((l, i) => (
              <span key={i}>{l}</span>
            ))}
          </div>
        </FormSection>
      ) : null}
      <ListCard>
        <Table className="min-w-[900px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-4">{t("cron.col.job")}</TableHead>
              <TableHead>{t("cron.col.schedule")}</TableHead>
              <TableHead>{t("cron.col.where")}</TableHead>
              <TableHead>{t("cron.col.last")}</TableHead>
              <TableHead>{t("cron.col.next")}</TableHead>
              <TableHead className="w-[110px]" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={6}>
                    <Skeleton className="h-9" />
                  </TableCell>
                </TableRow>
              ))
            ) : !jobs.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={6} className="p-0">
                  <EmptyRow>
                    {t("cron.empty")}
                    {". "}
                    {t("cron.emptyHint")}
                  </EmptyRow>
                </TableCell>
              </TableRow>
            ) : (
              jobs.map((j) => (
                <TableRow
                  key={j.id}
                  onActivate={() => {
                    openDetail(j);
                  }}
                  className={cn([
                    "cursor-pointer",
                    j.enabled ? "" : "opacity-55",
                    detailOpen && selectedId === j.id ? "bg-muted hover:bg-muted" : "",
                  ])}
                >
                  <TableCell className="max-w-[320px] pl-4">
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <span className="truncate font-medium">{j.name}</span>
                      <code className="text-muted-foreground truncate font-mono text-xs">
                        {commandLine(j, setNames)}
                      </code>
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-0.5">
                      <span className="text-xs">{describeSchedule(j.spec.schedule)}</span>
                      <code className="text-muted-foreground font-mono text-xs">
                        {j.spec.schedule === expand(j.spec.schedule)
                          ? j.spec.schedule
                          : `${j.spec.schedule} · ${expand(j.spec.schedule)}`}
                      </code>
                    </div>
                  </TableCell>
                  <TableCell>
                    <span className="text-foreground/90 inline-flex items-center gap-1.5 text-xs whitespace-nowrap">
                      <Dynamic
                        is={kindIcons[j.spec.kind]}
                        className="text-muted-foreground size-3.5"
                      />
                      {targetLabel(j)}
                    </span>
                  </TableCell>
                  <TableCell>
                    <div className="flex items-center gap-2">
                      <span className="flex gap-0.5">
                        {bars(j).map((c, i) => (
                          <span key={i} className={cn(["h-3.5 w-1 rounded-xs", c])} />
                        ))}
                      </span>
                      <span
                        className={cn([
                          "flex items-center gap-1 text-xs whitespace-nowrap",
                          lastStatus(j) ? statusText[lastStatus(j)!] : "text-muted-foreground",
                        ])}
                      >
                        {lastStatus(j) ? (
                          <Dynamic
                            is={statusIcons[lastStatus(j)!]}
                            className={cn([
                              "size-3.5",
                              lastStatus(j) === "running" ? "animate-spin" : "",
                            ])}
                          />
                        ) : null}
                        {lastText(j)}
                      </span>
                    </div>
                  </TableCell>
                  <TableCell className="text-muted-foreground whitespace-nowrap">
                    {j.enabled ? (j.next_run ? formatRun(j.next_run, now) : "—") : t("cron.paused")}
                  </TableCell>
                  <TableCell
                    onClick={(e) => {
                      e.stopPropagation();
                    }}
                    className="pr-4"
                  >
                    <div className="flex items-center justify-end gap-2">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        title={t("cron.runNow")}
                        disabled={busy === `run:${j.id}`}
                        onClick={() => {
                          void run(j);
                        }}
                      >
                        {busy === `run:${j.id}` ? <Spinner swap /> : <Play />}
                      </Button>
                      <Switch
                        checked={j.enabled}
                        disabled={busy === `toggle:${j.id}`}
                        aria-label={t("cron.enabled")}
                        onCheckedChange={(v) => toggle(j, v)}
                      />
                    </div>
                  </TableCell>
                </TableRow>
              ))
            )}
            {!list.isPending
              ? systemTasks.map((x) => (
                  <TableRow
                    id={`task-${x.key}`}
                    key={x.key}
                    className={cn([
                      "transition-colors duration-500 hover:bg-transparent",
                      x.paused && focusTask !== x.key ? "opacity-55" : "",
                      focusTask === x.key ? "item-on hover:bg-accent" : "",
                    ])}
                  >
                    <TableCell className="max-w-[320px] pl-4">
                      <div className="flex min-w-0 flex-col gap-0.5">
                        <span className="flex items-center gap-1.5 truncate font-medium">
                          {tx(`cron.system.names.${x.key.replace(".", "_")}`)}{" "}
                          <Badge variant="outline">{t("cron.system.badge")}</Badge>
                        </span>
                        <span className="text-muted-foreground truncate text-xs">
                          {tx(`cron.system.hints.${x.key.replace(".", "_")}`)}
                        </span>
                      </div>
                    </TableCell>
                    <TableCell>
                      <div className="flex flex-col gap-0.5">
                        {everyText(x.every_seconds)}
                        {x.work_at ? (
                          <span className="text-muted-foreground text-xs">
                            {tx(`cron.system.work.${x.key.replace(".", "_")}`, {
                              when:
                                Date.parse(x.work_at) <= now.getTime()
                                  ? t("cron.system.workDue")
                                  : formatRun(x.work_at, now),
                            })}
                          </span>
                        ) : null}
                      </div>
                    </TableCell>
                    <TableCell>
                      <span className="text-foreground/90 inline-flex items-center gap-1.5 text-xs whitespace-nowrap">
                        <Server className="text-muted-foreground size-3.5" />
                        ingrest
                      </span>
                    </TableCell>
                    <TableCell>
                      <span
                        title={x.last_error}
                        className={cn([
                          "flex items-center gap-1 text-xs whitespace-nowrap",
                          systemStatus(x) ? statusText[systemStatus(x)!] : "text-muted-foreground",
                        ])}
                      >
                        {systemStatus(x) ? (
                          <Dynamic
                            is={statusIcons[systemStatus(x)!]}
                            className={cn(["size-3.5", x.running ? "animate-spin" : ""])}
                          />
                        ) : null}
                        {systemLast(x)}
                      </span>
                    </TableCell>
                    <TableCell className="text-muted-foreground whitespace-nowrap">
                      {x.paused ? t("cron.paused") : x.next_run ? formatRun(x.next_run, now) : "—"}
                    </TableCell>
                    <TableCell className="pr-4">
                      <div className="flex items-center justify-end gap-2">
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          title={t("cron.runNow")}
                          disabled={x.running || busy === `run:${x.key}`}
                          onClick={() => {
                            void runSystem(x);
                          }}
                        >
                          {busy === `run:${x.key}` ? <Spinner swap /> : <Play />}
                        </Button>
                        <Switch
                          checked={!x.paused}
                          disabled={!x.pausable || busy === `toggle:${x.key}`}
                          title={x.pausable ? undefined : t("cron.system.locked")}
                          aria-label={t("cron.enabled")}
                          onCheckedChange={(v) => pauseSystem(x, v)}
                        />
                      </div>
                    </TableCell>
                  </TableRow>
                ))
              : null}
          </TableBody>
        </Table>
      </ListCard>
      {timezone ? (
        <span className="text-muted-foreground text-sm">
          {t("cron.timezoneNote", {
            tz: timezone,
          })}{" "}
          {t("cron.system.note")}
        </span>
      ) : null}
      <CronDetailSheet
        open={detailOpen}
        onOpenChange={setDetailOpen}
        job={selected}
        onEdit={(j) => openForm(j)}
      />
      <CronSheet
        open={formOpen}
        onOpenChange={setFormOpen}
        job={editing}
        timezone={timezone}
        onSaved={saved}
      />
      <ConfirmDialog
        open={rebootOpen}
        onOpenChange={setRebootOpen}
        title={t("cron.reboot.runTitle")}
        message={t("cron.reboot.runText", { n: rebootJob?.spec.lead ?? 15 })}
        action={t("cron.reboot.runAction")}
        busy={busy === `run:${rebootJob?.id}`}
        onConfirm={confirmReboot}
      />
    </>
  );
}
