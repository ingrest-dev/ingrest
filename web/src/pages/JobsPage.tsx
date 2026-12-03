import { useTranslation } from "react-i18next";
import { useRouter, RouterLink } from "@/lib/nav";
import { useState } from "react";
import { tx } from "@/i18n";
import { X } from "lucide-react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { cancelJob, listJobs, type JobItem } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import StatusBadge from "@/components/StatusBadge";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Progress } from "@/components/ui/progress";
import { Skeleton } from "@/components/ui/skeleton";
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
import { jobElapsed, jobLabel, useJobTarget } from "@/composables/jobs";
import { finishedStatuses, jobTones } from "@/composables/jobStatus";

type Filter = "all" | JobItem["status"];
const PAGE = 50;
const MAX = 500;

export default function JobsPage() {
  const { t } = useTranslation();
  const router = useRouter();
  const jobTarget = useJobTarget();
  const [filter, setFilterState] = useState<Filter>("all");
  const [limit, setLimit] = useState(PAGE);
  function setFilter(v: Filter) {
    setFilterState(v);
    setLimit(PAGE);
  }
  const list = useQuery({
    queryKey: ["jobs", "list", filter, limit],
    queryFn: async () =>
      (
        await listJobs({
          query: {
            limit: limit,
            status: filter === "all" ? undefined : filter,
          },
        })
      ).data.items,
    placeholderData: keepPreviousData,
  });
  const items = list.data ?? [];
  const more = items.length >= limit && limit < MAX;
  const filters = (["all", "running", "queued", "failed", "succeeded", "canceled"] as Filter[]).map(
    (v) => ({
      value: v,
      label: v === "all" ? t("jobs.all") : tx(`jobs.statuses.${v}`),
    }),
  );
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
    <>
      <PageHeader title={t("jobs.title")} subtitle={t("jobs.subtitle")} />
      <div className="flex flex-col gap-3 text-sm">
        <div className="overflow-x-auto">
          <SegmentedControl value={filter} onValueChange={setFilter} options={filters} />
        </div>
        {list.isPending ? (
          <Skeleton className="h-60 rounded-lg" />
        ) : list.isError ? (
          <ErrorAlert>{describeError(list.error)}</ErrorAlert>
        ) : (
          <ListCard>
            <Table className="min-w-[720px]">
              <TableHeader>
                <TableRow className="bg-muted/50 hover:bg-muted/50">
                  <TableHead className="pl-4">{t("jobs.job")}</TableHead>
                  <TableHead className="w-[160px]">{t("jobs.status")}</TableHead>
                  <TableHead className="w-[140px]">{t("jobs.actor")}</TableHead>
                  <TableHead className="w-[130px]">{t("common.created")}</TableHead>
                  <TableHead className="w-[100px] text-right">{t("jobs.duration")}</TableHead>
                  <TableHead className="w-12" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((j) => (
                  <TableRow
                    key={j.id}
                    onActivate={() => {
                      void router.push(`/jobs/${j.id}`);
                    }}
                    className="hover:bg-muted/50 cursor-pointer"
                  >
                    <TableCell className="max-w-0 pl-4">
                      <RouterLink
                        to={`/jobs/${j.id}`}
                        onClick={(e) => {
                          e.stopPropagation();
                        }}
                        className="flex min-w-0 items-center gap-2.5"
                      >
                        <span className="flex min-w-0 flex-col gap-px">
                          <span className="truncate font-medium">{jobLabel(j.kind)}</span>
                          <span className="text-muted-foreground truncate font-mono text-xs">
                            {j.target ? jobTarget(j.target) : j.kind}
                          </span>
                        </span>
                      </RouterLink>
                    </TableCell>
                    <TableCell>
                      <div className="flex flex-col gap-1">
                        <StatusBadge tone={jobTones[j.status] ?? "off"}>
                          {tx(`jobs.statuses.${j.status}`)}
                        </StatusBadge>
                        {j.status === "running" && j.progress > 0 && (
                          <Progress
                            aria-label={`${Math.round(j.progress ?? 0)}%`}
                            value={j.progress}
                            className="w-24"
                          />
                        )}
                      </div>
                    </TableCell>
                    <TableCell className="text-muted-foreground truncate text-xs">
                      {j.actor || "—"}
                    </TableCell>
                    <TableCell
                      title={formatDate(j.created_at)}
                      className="text-muted-foreground text-xs"
                    >
                      {formatRelative(j.created_at)}
                    </TableCell>
                    <TableCell className="text-muted-foreground text-right text-xs tabular-nums">
                      {jobElapsed(j)}
                    </TableCell>
                    <TableCell className="pr-3 text-right">
                      {!finishedStatuses.has(j.status) && (
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={t("jobs.cancel")}
                          title={t("jobs.cancel")}
                          onClick={(e) => {
                            e.stopPropagation();
                            void cancel(j);
                          }}
                        >
                          <X />
                        </Button>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
                {!items.length && (
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={6} className="p-0">
                      <EmptyRow>
                        {filter === "all" ? t("jobs.empty") : t("jobs.emptyFilter")}
                      </EmptyRow>
                    </TableCell>
                  </TableRow>
                )}
              </TableBody>
            </Table>
          </ListCard>
        )}
        {more && (
          <Button
            variant="outline"
            disabled={list.isFetching}
            onClick={() => {
              setLimit(Math.min(limit + PAGE, MAX));
            }}
            className="self-center"
          >
            {t("jobs.more")}
          </Button>
        )}
      </div>
    </>
  );
}
