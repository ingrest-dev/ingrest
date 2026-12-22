import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { useEffect, useEffectEvent, useRef } from "react";
import { ExternalLink } from "lucide-react";
import LogView from "@/components/LogView";
import StatusDot from "@/components/StatusDot";
import { Progress } from "@/components/ui/progress";
import { formatRelative } from "@/composables/datetime";
import { jobLabel, useJobLog } from "@/composables/jobs";
import { finishedStatuses, jobTones } from "@/composables/jobStatus";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";

type Props = {
  jobId?: string;
  maxHeight?: string;
  onFinished?: (status: string) => void;
  serverTime?: boolean;
  className?: string;
};

export default function JobLog({
  jobId,
  maxHeight = "40vh",
  onFinished,
  serverTime,
  className,
}: Props) {
  const { t } = useTranslation();
  const { job, lines, error } = useJobLog(jobId);
  const running = !!job && !finishedStatuses.has(job.status);
  const reported = useRef("");
  const status = job?.status;
  const report = useEffectEvent((s: string) => {
    if (finishedStatuses.has(s) && reported.current !== job?.id) {
      reported.current = job?.id ?? "";
      onFinished?.(s);
    }
  });
  useEffect(() => {
    if (status) report(status);
  }, [status]);
  if (!jobId) return null;
  return (
    <div className={cn("flex min-w-0 flex-col gap-2", className)}>
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <StatusDot tone={job ? (jobTones[job.status] ?? "off") : "off"} />
        <span className="font-medium">{job ? jobLabel(job.kind) : "…"}</span>
        {job && (
          <span className="text-muted-foreground min-w-0 truncate text-xs">
            {tx(`jobs.statuses.${job.status}`)} · {formatRelative(job.created_at)}
          </span>
        )}
        <LinkButton variant="ghost" className="ml-auto" to={`/jobs/${jobId}`}>
          {t("jobs.open")}
          <ExternalLink />
        </LinkButton>
      </div>
      {running && job.progress > 0 && (
        <Progress aria-label={`${Math.round(job.progress ?? 0)}%`} value={job.progress} />
      )}
      {job?.error ? (
        <p className="text-destructive-fg text-sm break-words">{job.error}</p>
      ) : (
        error && <p className="text-destructive-fg text-sm">{error}</p>
      )}
      <LogView lines={lines} maxHeight={maxHeight} serverTime={serverTime} />
    </div>
  );
}
