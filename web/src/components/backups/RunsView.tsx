import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { TextLink } from "@/components/kit/text-button";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { useQuery } from "@tanstack/react-query";
import { listBackupRuns, type BackupSet } from "@/api/gen";
import { formatBytes } from "@/components/containers/ctr";
import { formatRun, formatSeconds } from "@/components/cron/cron";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatServerTime } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { runIcons, runTones } from "./backups";
import { keyTitle, resultTitle, withPicks } from "./restore";
import SkeletonRows from "@/components/SkeletonRows";

type Props = { set: BackupSet };
export default function RunsView({ set }: Props) {
  const { t } = useTranslation();
  const runs = useQuery({
    queryKey: ["backup-runs", set.id],
    queryFn: async () =>
      (
        await listBackupRuns({
          path: {
            id: set.id,
          },
          query: {
            limit: 50,
          },
        })
      ).data.items,
  });
  return (
    <div className="flex flex-col gap-4 p-5">
      {runs.isPending ? (
        <SkeletonRows count={4} row="h-9" />
      ) : runs.isError ? (
        <span className="text-destructive-fg text-sm">{describeError(runs.error)}</span>
      ) : !runs.data?.length ? (
        <EmptyRow>{t("backups.runs.empty")}</EmptyRow>
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("backups.runs.kind")}</TableHead>
                <TableHead>{t("backups.runs.started")}</TableHead>
                <TableHead>{t("backups.runs.result")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {runs.data.map((r) => {
                const restore = r.restore;
                const warnings = restore
                  ? r.warnings.filter((w) => !w.startsWith("restored into "))
                  : r.warnings;
                const failed = restore?.results.filter((x) => x.error) ?? [];
                return (
                  <TableRow key={r.id}>
                    <TableCell className="whitespace-nowrap">
                      <span
                        className={cn(["inline-flex items-center gap-1.5", runTones[r.status]])}
                      >
                        <Dynamic
                          is={runIcons[r.status]}
                          className={cn(["size-3.5", r.status === "running" ? "animate-spin" : ""])}
                        />
                        {t(`backups.runs.kinds.${r.kind}`)}
                      </span>
                      <span className="text-muted-foreground block text-xs">
                        {r.actor ||
                          (r.trigger === "schedule"
                            ? t("backups.runs.scheduled")
                            : t("backups.runs.manual"))}
                      </span>
                    </TableCell>
                    <TableCell title={formatServerTime(r.started_at)}>
                      <span className="block">{formatRun(r.started_at)}</span>
                      {r.finished_at ? (
                        <span className="text-muted-foreground block text-xs tabular-nums">
                          {formatSeconds(r.duration)}
                        </span>
                      ) : null}
                    </TableCell>
                    <TableCell className="min-w-0 whitespace-normal">
                      <div className="flex min-w-0 flex-col gap-0.5 break-words">
                        {restore ? (
                          <span>
                            {t(`backups.restore.modes.${restore.mode}`)}
                            {" · "}
                            {restore.items
                              .map((key) => {
                                const res = restore.results.find((x) => x.key === key);
                                return withPicks(
                                  res ? resultTitle(res) : keyTitle(key),
                                  restore.subpaths?.[key],
                                );
                              })
                              .join(", ")}
                          </span>
                        ) : null}
                        {restore?.target ? (
                          <span className="text-muted-foreground font-mono break-all">
                            {restore.target}
                          </span>
                        ) : null}
                        <span>
                          {r.snapshot ? <span className="font-mono">{r.snapshot}</span> : null}
                          {r.kind === "backup" && r.status !== "failed" && r.finished_at ? (
                            <span className="text-muted-foreground">
                              {" · +"}
                              {formatBytes(r.added)}
                              {" / "}
                              {formatBytes(r.total)}
                            </span>
                          ) : null}
                          {r.job_id ? (
                            <>
                              {r.snapshot ? " · " : null}
                              <TextLink muted to={`/jobs/${r.job_id}`}>
                                {t("backups.runs.log")}
                              </TextLink>
                            </>
                          ) : null}
                        </span>
                        {failed.length ? (
                          failed.map((x) => (
                            <span key={x.key} className="text-destructive-fg">
                              {resultTitle(x)}: {x.error}
                            </span>
                          ))
                        ) : r.error ? (
                          <span className="text-destructive-fg">{r.error}</span>
                        ) : null}
                        {warnings.map((w) => (
                          <span
                            key={w}
                            className={
                              w.startsWith("restored into ")
                                ? "text-muted-foreground break-all"
                                : "text-warning-fg"
                            }
                          >
                            {w}
                          </span>
                        ))}
                      </div>
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}
