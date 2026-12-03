import EmptyRow from "@/components/EmptyRow";
import { useOrderWhileOpen } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { RouterLink } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  ArrowRight,
  CircleCheck,
  CircleSlash,
  CircleX,
  Clock,
  ListChecks,
  LoaderCircle,
  X,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { cancelJob, listJobs, type JobItem } from "@/api/gen";
import { Button } from "@/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Progress } from "@/components/ui/progress";
import { formatDate, formatRelative } from "@/composables/datetime";
import { notifyError } from "@/composables/feedback";
import { jobElapsed, jobLabel, useJobTarget } from "@/composables/jobs";

export default function JobsPopover() {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const jobTarget = useJobTarget(open);
  const jobs = useQuery({
    queryKey: ["jobs", "recent", 8],
    queryFn: async () =>
      (
        await listJobs({
          query: {
            limit: 8,
          },
        })
      ).data.items,
  });
  const ordered = useOrderWhileOpen(jobs.data ?? [], (j) => j.id, open);
  const active = (jobs.data ?? []).filter((j) => j.status === "running" || j.status === "queued");
  const looks: Record<
    JobItem["status"],
    {
      icon: typeof CircleCheck;
      tone: string;
    }
  > = {
    queued: {
      icon: Clock,
      tone: "text-muted-foreground",
    },
    running: {
      icon: LoaderCircle,
      tone: "bg-info/10 text-info border-transparent [&>svg]:animate-spin",
    },
    succeeded: {
      icon: CircleCheck,
      tone: "bg-success/10 text-success border-transparent",
    },
    failed: {
      icon: CircleX,
      tone: "bg-destructive-bg text-destructive-fg border-transparent",
    },
    canceled: {
      icon: CircleSlash,
      tone: "text-muted-foreground",
    },
  };
  function when(j: JobItem) {
    if (j.status === "running") return j.progress > 0 ? `${j.progress}%` : jobElapsed(j);
    if (j.status === "queued") return t("jobs.statuses.queued");
    return formatRelative(j.finished_at ?? j.created_at);
  }
  async function cancel(j: JobItem) {
    try {
      await cancelJob({
        path: {
          id: j.id,
        },
      });
    } catch (err) {
      notifyError(err);
    }
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={<Button variant="outline" aria-label={t("nav.jobs")} className="shrink-0" />}
      >
        {active.length ? <LoaderCircle className="animate-spin" /> : <ListChecks />}
        <span className="hidden sm:inline">
          {active.length ? t("shell.jobsRunning", { count: active.length }) : t("nav.jobs")}
        </span>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        initialFocus={(type) => type === "keyboard"}
        className="flex w-[380px] max-w-[calc(100vw-1.5rem)] flex-col gap-0 overflow-hidden rounded-xl p-0"
      >
        <div className="flex items-center gap-2 border-b px-3.5 py-3">
          <span className="font-semibold">{t("nav.jobs")}</span>
          {active.length > 0 && (
            <span className="text-muted-foreground text-xs">
              {t("shell.jobsActive", { count: active.length })}
            </span>
          )}
        </div>
        <div className="flex max-h-[420px] flex-col overflow-auto">
          {ordered.map((j) => (
            <div
              key={j.id}
              className="hover:bg-muted/50 border-accent relative flex gap-3 border-b px-3.5 py-3 last:border-b-0"
            >
              <span
                className={cn([
                  "flex size-7 shrink-0 items-center justify-center rounded-lg border",
                  looks[j.status].tone,
                ])}
              >
                <Dynamic is={looks[j.status].icon} className="size-3.5" />
              </span>
              <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                <span className="flex items-baseline gap-3">
                  <RouterLink
                    to={`/jobs/${j.id}`}
                    onClick={() => {
                      setOpen(false);
                    }}
                    className="flex-1 truncate text-xs leading-snug font-medium outline-none after:absolute after:inset-0 focus-visible:after:ring-3 focus-visible:after:ring-ring/50 focus-visible:after:ring-inset"
                  >
                    {jobLabel(j.kind)}
                  </RouterLink>
                  <span
                    title={formatDate(j.finished_at ?? j.created_at)}
                    className="text-muted-foreground shrink-0 text-xs whitespace-nowrap tabular-nums"
                  >
                    {when(j)}
                  </span>
                </span>
                {j.target && (
                  <span className="text-muted-foreground truncate text-xs leading-snug">
                    {jobTarget(j.target)}
                  </span>
                )}
                {j.status === "running" && j.progress > 0 && (
                  <Progress
                    aria-label={`${Math.round(j.progress ?? 0)}%`}
                    value={j.progress}
                    className="mt-1"
                  />
                )}
              </span>
              {(j.status === "running" || j.status === "queued") && (
                <Button
                  variant="ghost"
                  size="icon-xs"
                  title={t("jobs.cancel")}
                  aria-label={t("jobs.cancel")}
                  onClick={() => {
                    void cancel(j);
                  }}
                  className="relative z-10 -my-0.5 shrink-0"
                >
                  <X />
                </Button>
              )}
            </div>
          ))}
          {jobs.isSuccess && !jobs.data?.length && (
            <EmptyRow className="py-6">{t("shell.noJobs")}</EmptyRow>
          )}
        </div>
        <div className="text-muted-foreground flex items-center justify-between gap-3 border-t px-3.5 py-2.5 text-xs">
          <span className="truncate">{t("shell.jobsRecent")}</span>
          <RouterLink
            to="/jobs"
            onClick={() => {
              setOpen(false);
            }}
            className="text-foreground inline-flex shrink-0 items-center gap-1 font-medium hover:underline"
          >
            {t("shell.allJobs")}
            <ArrowRight className="size-3.5" />
          </RouterLink>
        </div>
      </PopoverContent>
    </Popover>
  );
}
