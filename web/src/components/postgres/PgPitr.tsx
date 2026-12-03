import JobDialog from "@/components/JobDialog";
import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { useEffect, useEffectEvent, useImperativeHandle, useState, type Ref } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  CircleAlert,
  CircleCheck,
  CircleX,
  Download,
  History,
  LoaderCircle,
  TriangleAlert,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { backupPgPitr, getPgPitr, pullPgPitr, type PgInstance } from "@/api/gen";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError } from "@/composables/feedback";
import PgPitrRestoreSheet from "./PgPitrRestoreSheet";
import { formatBytes } from "./pg";
import SkeletonRows from "@/components/SkeletonRows";

type PgPitrHandle = {
  backup: () => void;
  restore: () => void;
};
export type PgPitrState = { ready: boolean; canRestore: boolean; enabled: boolean };
type Props = {
  instance: PgInstance;
  ref?: Ref<PgPitrHandle | null>;
  onRestored?: (id: string) => void;
  onConfigure?: () => void;
  onStateChange?: (state: PgPitrState) => void;
};
export default function PgPitr({ instance, ref, onRestored, onConfigure, onStateChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const query = useQuery({
    queryKey: ["pg-pitr", id],
    queryFn: async () =>
      (
        await getPgPitr({
          path: {
            id: id,
          },
        })
      ).data,
    refetchInterval: 15_000,
  });
  const pitr = query.data;
  const backups = [...(pitr?.backups ?? [])].reverse();
  const archiving = (() => {
    const p = pitr;
    if (!p?.enabled)
      return {
        tone: "text-muted-foreground",
        icon: CircleX,
        text: t("postgres.pitr.state.off"),
      };
    const err = p.panel?.error;
    if (err)
      return {
        tone: "text-destructive-fg",
        icon: CircleAlert,
        text: t("postgres.pitr.state.failing"),
      };
    if (p.archiver && p.archiver.mode !== "on")
      return {
        tone: "text-warning-fg",
        icon: LoaderCircle,
        text: t("postgres.pitr.state.pending"),
      };
    return {
      tone: "text-success",
      icon: CircleCheck,
      text: t("postgres.pitr.state.on"),
    };
  })();
  const lastWal = (() => {
    const p = pitr;
    const at = p?.panel?.last_at ?? p?.archiver?.last_at;
    return at
      ? {
          wal: p?.panel?.last_wal ?? p?.archiver?.last_wal,
          at,
        }
      : null;
  })();
  const [restoreOpen, setRestoreOpen] = useState(false);
  const [job, updateJob] = useImmer({
    open: false,
    id: "",
  });
  async function backupNow() {
    try {
      const { data } = await backupPgPitr({
        path: {
          id: id,
        },
      });
      updateJob({
        open: true,
        id: data.job_id,
      });
    } catch (err) {
      notifyError(err);
    }
  }
  async function pullNow() {
    try {
      const { data } = await pullPgPitr({
        path: {
          id: id,
        },
      });
      updateJob({
        open: true,
        id: data.job_id,
      });
    } catch (err) {
      notifyError(err);
    }
  }
  function refresh() {
    void qc.invalidateQueries({
      queryKey: ["pg-pitr", id],
    });
    void qc.invalidateQueries({
      queryKey: ["postgres"],
    });
  }
  useImperativeHandle(ref, () => ({
    backup: () => void backupNow(),
    restore: () => setRestoreOpen(true),
  }));
  const ready = !!pitr?.configured;
  const canRestore = !!pitr?.backups.length;
  const enabled = !!pitr?.enabled;
  const report = useEffectEvent((state: PgPitrState) => onStateChange?.(state));
  useEffect(() => {
    report({ ready, canRestore, enabled });
    return () => report({ ready: false, canRestore: false, enabled: false });
  }, [ready, canRestore, enabled]);
  return (
    <>
      {query.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(query.error)}</ErrorAlert>
      ) : query.isPending ? (
        <SkeletonRows className="p-4" row="h-8" />
      ) : !pitr?.configured ? (
        <Empty className="py-10">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <History />
            </EmptyMedia>
            <EmptyTitle>{t("postgres.pitr.emptyTitle")}</EmptyTitle>
            <EmptyDescription>{t("postgres.pitr.emptyHint")}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button
              onClick={() => {
                onConfigure?.();
              }}
            >
              {t("postgres.pitr.configure")}
            </Button>
          </EmptyContent>
        </Empty>
      ) : pitr ? (
        <>
          <div className="grid gap-x-6 gap-y-4 border-b p-4 sm:grid-cols-2 lg:grid-cols-4">
            <div className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">{t("postgres.pitr.archiving")}</span>
              <span
                className={cn(["flex items-start gap-1.5 text-xs font-medium", archiving.tone])}
              >
                <Dynamic is={archiving.icon} className="mt-0.5 size-3.5 shrink-0" />
                {archiving.text}
              </span>
              {lastWal ? (
                <span title={lastWal.wal} className="text-muted-foreground truncate text-xs">
                  {t("postgres.pitr.lastWal", {
                    when: formatRelative(lastWal.at),
                  })}
                </span>
              ) : null}
            </div>
            <div className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">{t("postgres.pitr.storage")}</span>
              <span className="truncate text-xs font-medium">
                {pitr.storage_name || pitr.storage}
              </span>
              <span className="text-muted-foreground text-xs">
                {pitr.storage_kind ? tx(`backups.storage.kinds.${pitr.storage_kind}`) : ""}
                {" · WAL-G"}
              </span>
              {pitr.upload ? (
                <span
                  title={`${pitr.upload.remote} · ${formatBytes(pitr.upload.size)}`}
                  className="text-muted-foreground truncate text-xs"
                >
                  {pitr.upload.uploaded_at
                    ? t("postgres.pitr.uploaded", { when: formatRelative(pitr.upload.uploaded_at) })
                    : t("postgres.pitr.notUploaded")}
                </span>
              ) : null}
            </div>
            <div className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">{t("postgres.pitr.window")}</span>
              {pitr.window ? (
                <>
                  <span className="text-xs font-medium tabular-nums">
                    {formatDate(pitr.window.from)}
                  </span>
                  <span className="text-muted-foreground text-xs tabular-nums">
                    {t("postgres.pitr.until", {
                      when: formatDate(pitr.window.to),
                    })}
                  </span>
                </>
              ) : (
                <span className="text-muted-foreground text-xs">{t("postgres.pitr.noWindow")}</span>
              )}
            </div>
            <div className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground text-xs">
                {t("postgres.pitr.baseBackups")}
              </span>
              <span className="text-xs font-medium">
                {pitr.last_backup_at
                  ? formatRelative(pitr.last_backup_at)
                  : t("postgres.pitr.never")}
              </span>
              <span className="text-muted-foreground text-xs">
                {pitr.enabled && pitr.next_backup
                  ? t("postgres.pitr.next", {
                      when: formatDate(pitr.next_backup),
                      keep: pitr.keep_full,
                    })
                  : t("postgres.pitr.keep", {
                      keep: pitr.keep_full,
                    })}
              </span>
            </div>
          </div>
          {pitr.last_error ||
          pitr.panel?.error ||
          pitr.backups_error ||
          pitr.previous ||
          pitr.upload?.error ||
          (pitr.upload && !pitr.upload.local) ? (
            <div className="flex flex-col gap-2 border-b p-4">
              {pitr.upload && !pitr.upload.local ? (
                <Alert variant="warning">
                  <Download />
                  <AlertDescription>
                    {t("postgres.pitr.pullHint", { storage: pitr.storage_name ?? "" })}
                  </AlertDescription>
                  <AlertAction>
                    <Button variant="outline" onClick={() => void pullNow()}>
                      {t("postgres.pitr.pull")}
                    </Button>
                  </AlertAction>
                </Alert>
              ) : null}
              {pitr.upload?.error ? (
                <ErrorAlert>
                  {t("postgres.pitr.uploadError", { error: pitr.upload.error })}
                </ErrorAlert>
              ) : null}
              {pitr.panel?.error ? (
                <ErrorAlert>
                  {t("postgres.pitr.pushError", {
                    error: pitr.panel.error,
                  })}
                </ErrorAlert>
              ) : null}
              {pitr.last_error ? (
                <ErrorAlert>
                  {t("postgres.pitr.backupError", {
                    error: pitr.last_error,
                  })}
                </ErrorAlert>
              ) : null}
              {pitr.backups_error ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription className="break-words">{pitr.backups_error}</AlertDescription>
                </Alert>
              ) : null}
              {pitr.previous ? (
                <Alert>
                  <History />
                  <AlertDescription>
                    {t("postgres.pitr.previous", {
                      volume: pitr.previous,
                    })}
                  </AlertDescription>
                </Alert>
              ) : null}
            </div>
          ) : null}
          {backups.length ? (
            <div className="overflow-x-auto">
              <Table className="min-w-[680px]">
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="pl-4">{t("postgres.pitr.col.backup")}</TableHead>
                    <TableHead>{t("postgres.pitr.col.finished")}</TableHead>
                    <TableHead>{t("postgres.pitr.col.duration")}</TableHead>
                    <TableHead className="pr-4 text-right">{t("postgres.pitr.col.size")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {backups.map((b) => (
                    <TableRow key={b.name}>
                      <TableCell className="pl-4 font-mono">{b.name}</TableCell>
                      <TableCell title={formatDate(b.finish)}>{formatRelative(b.finish)}</TableCell>
                      <TableCell className="text-muted-foreground text-xs tabular-nums">
                        {Math.max(
                          1,
                          Math.round((Date.parse(b.finish) - Date.parse(b.start)) / 1000),
                        )}
                        {" s"}
                      </TableCell>
                      <TableCell className="pr-4 text-right tabular-nums">
                        {formatBytes(b.compressed)}{" "}
                        <span className="text-muted-foreground text-xs">
                          {"/ "}
                          {formatBytes(b.size)}
                        </span>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          ) : !pitr.backups_error ? (
            <EmptyRow>{t("postgres.pitr.noBackups")}</EmptyRow>
          ) : null}
        </>
      ) : null}
      {pitr ? (
        <PgPitrRestoreSheet
          open={restoreOpen}
          onOpenChange={setRestoreOpen}
          instance={instance}
          pitr={pitr}
          onFinished={refresh}
          onRestored={(i) => onRestored?.(i)}
        />
      ) : null}
      <JobDialog
        open={job.open}
        onOpenChange={(v) =>
          updateJob((d) => {
            d.open = v;
          })
        }
        title={t("postgres.pitr.backupTitle", { name: instance.name })}
        hint={t("postgres.pitr.backupHint")}
        jobId={job.id}
        onFinished={refresh}
      />
    </>
  );
}
