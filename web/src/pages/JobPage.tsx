import { useTranslation } from "react-i18next";
import { useState } from "react";
import { X } from "lucide-react";
import { cancelJob } from "@/api/gen";
import LogView from "@/components/LogView";
import KpiStrip from "@/components/KpiStrip";
import PageHeader from "@/components/PageHeader";
import StatusDot from "@/components/StatusDot";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Progress } from "@/components/ui/progress";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { useCrumbs } from "@/composables/crumbs";
import { tx } from "@/i18n";
import { formatDate, formatRelative } from "@/composables/datetime";
import { notifyError } from "@/composables/feedback";
import { jobElapsed, jobLabel, useJobLog, useJobTarget } from "@/composables/jobs";
import { finishedStatuses, jobTones } from "@/composables/jobStatus";

type Props = {
  id: string;
};
export default function JobPage({ id }: Props) {
  const { t } = useTranslation();
  const { job, lines, error } = useJobLog(id);
  const jobTarget = useJobTarget();
  const [busy, setBusy] = useState(false);
  const running = !!job && !finishedStatuses.has(job.status);
  const title = job ? jobLabel(job.kind) : t("jobs.job");
  useCrumbs([title]);
  const facts = (() => {
    const j = job;
    if (!j) return [];
    return [
      {
        label: t("jobs.status"),
        value: tx(`jobs.statuses.${j.status}`),
      },
      {
        label: t("jobs.actor"),
        value: j.actor || "—",
      },
      {
        label: t("common.created"),
        value: formatRelative(j.created_at),
        title: formatDate(j.created_at),
      },
      {
        label: t("jobs.duration"),
        value: jobElapsed(j),
      },
    ];
  })();
  async function cancel() {
    setBusy(true);
    try {
      await cancelJob({
        path: {
          id,
        },
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  return !job && error ? (
    <ErrorAlert>{error}</ErrorAlert>
  ) : !job ? (
    <Skeleton className="h-40 rounded-lg" />
  ) : (
    <>
      <PageHeader title={title} subtitle={job.target ? jobTarget(job.target) : undefined}>
        {running && (
          <Button variant="outline" disabled={busy} onClick={() => void cancel()}>
            {busy ? <Spinner swap /> : <X />}
            {t("jobs.cancel")}
          </Button>
        )}
      </PageHeader>
      <div className="flex flex-col gap-6 text-sm">
        <KpiStrip
          dense
          items={facts.map((f, i) => ({
            label: f.label,
            title: f.title,
            value:
              i === 0 ? (
                <>
                  <StatusDot tone={jobTones[job.status] ?? "off"} />
                  {f.value}
                </>
              ) : (
                f.value
              ),
          }))}
        />
        {running && job.progress > 0 && (
          <Progress aria-label={`${Math.round(job.progress ?? 0)}%`} value={job.progress} />
        )}
        {(job.error || error) && <ErrorAlert>{job.error || error}</ErrorAlert>}
        <LogView
          lines={lines}
          title={t("jobs.log")}
          maxHeight="calc(100dvh - 22rem)"
          empty={running ? t("jobs.waiting") : t("jobs.noLog")}
        />
      </div>
    </>
  );
}
