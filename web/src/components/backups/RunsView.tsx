import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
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
import { formatDate } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { runIcons, runTones } from "./backups";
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
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("backups.runs.kind")}</TableHead>
                <TableHead>{t("backups.runs.started")}</TableHead>
                <TableHead>{t("backups.runs.duration")}</TableHead>
                <TableHead>{t("backups.runs.result")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {runs.data.map((r) => (
                <TableRow key={r.id}>
                  <TableCell className="whitespace-nowrap">
                    <span className={cn(["inline-flex items-center gap-1.5", runTones[r.status]])}>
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
                  <TableCell title={formatDate(r.started_at)} className="whitespace-nowrap">
                    {formatRun(r.started_at)}
                  </TableCell>
                  <TableCell className="whitespace-nowrap tabular-nums">
                    {r.finished_at ? formatSeconds(r.duration) : "—"}
                  </TableCell>
                  <TableCell className="max-w-[320px]">
                    {r.snapshot ? <span className="font-mono text-xs">{r.snapshot}</span> : null}
                    {r.kind === "backup" && r.status !== "failed" && r.finished_at ? (
                      <span className="text-muted-foreground text-xs">
                        {" · +"}
                        {formatBytes(r.added)}
                        {" / "}
                        {formatBytes(r.total)}
                      </span>
                    ) : null}
                    {r.error ? (
                      <span title={r.error} className="text-destructive-fg block truncate text-xs">
                        {r.error}
                      </span>
                    ) : r.warnings.length ? (
                      <span
                        title={r.warnings.join("\n")}
                        className="text-warning-fg block truncate text-xs"
                      >
                        {r.warnings[0]}
                      </span>
                    ) : null}
                    {r.job_id ? (
                      <RouterLink
                        to={`/jobs/${r.job_id}`}
                        className="text-muted-foreground text-xs underline-offset-2 hover:underline"
                      >
                        {t("backups.runs.log")}
                      </RouterLink>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}
