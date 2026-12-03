import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useInfiniteQuery } from "@tanstack/react-query";
import { ArrowRight, ArrowUpRight } from "lucide-react";
import { listUpdateHistory, type UpdateEntry } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import StatusBadge from "@/components/StatusBadge";
import type { StatusTone } from "@/components/status";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { TextLink } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate, formatDateTime } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { tx } from "@/i18n";
import { itemIcon, type HistoryGroup } from "./updates";

const PAGE = 50;

const tones: Record<string, StatusTone> = { ok: "ok", rollback: "busy", fail: "err" };

export default function UpdateHistory() {
  const { t } = useTranslation();
  const [group, setGroup] = useState<HistoryGroup>("all");
  const q = useInfiniteQuery({
    queryKey: ["update-history", group],
    initialPageParam: undefined as { at: string; id?: string } | undefined,
    queryFn: async ({ pageParam }) =>
      (
        await listUpdateHistory({
          query: {
            group: group === "all" ? undefined : group,
            before: pageParam?.at,
            before_id: pageParam?.id,
            limit: PAGE,
          },
        })
      ).data,
    getNextPageParam: (last) => (last.more ? last.items.at(-1) : undefined),
  });
  const rows = q.data?.pages.flatMap((p) => p.items) ?? [];
  const groups: HistoryGroup[] = ["all", "panel", "deps", "system"];
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <SegmentedControl
          value={group}
          onValueChange={setGroup}
          options={groups.map((g) => ({ value: g, label: tx(`updatesPage.history.groups.${g}`) }))}
        />
        <TextLink to="/audit" muted>
          {t("updatesPage.history.audit")}
          <ArrowUpRight />
        </TextLink>
      </div>
      {q.isError ? <ErrorAlert>{describeError(q.error)}</ErrorAlert> : null}
      <ListCard>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t("updatesPage.history.when")}</TableHead>
              <TableHead>{t("updatesPage.history.object")}</TableHead>
              <TableHead>{t("updatesPage.history.change")}</TableHead>
              <TableHead>{t("updatesPage.history.who")}</TableHead>
              <TableHead>{t("updatesPage.history.result")}</TableHead>
              <TableHead>{t("updatesPage.history.job")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {q.isPending
              ? Array.from({ length: 4 }, (_, i) => (
                  <TableRow key={i} className="hover:bg-transparent">
                    <TableCell colSpan={6} className="px-4">
                      <Skeleton className="h-5" />
                    </TableCell>
                  </TableRow>
                ))
              : null}
            {!q.isPending && rows.length === 0 ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={6} className="px-4">
                  <EmptyRow>{t("updatesPage.history.empty")}</EmptyRow>
                </TableCell>
              </TableRow>
            ) : null}
            {rows.map((e, i) => (
              <TableRow key={`${e.at}-${e.kind}-${e.object}-${e.result}-${i}`}>
                <TableCell className="text-sm whitespace-nowrap">
                  <span title={formatDate(e.at)}>{formatDateTime(e.at)}</span>
                </TableCell>
                <TableCell>
                  <span className="flex min-w-0 items-center gap-2">
                    <Dynamic
                      is={itemIcon({ kind: e.kind, name: e.object })}
                      className="text-muted-foreground size-3.5 shrink-0"
                    />
                    <span className="break-words">{objectName(e)}</span>
                  </span>
                </TableCell>
                <TableCell className="max-w-[320px]">{change(e)}</TableCell>
                <TableCell>{who(e)}</TableCell>
                <TableCell>
                  <StatusBadge tone={tones[e.result] ?? "off"}>
                    {tx(`updatesPage.history.results.${e.result}`)}
                  </StatusBadge>
                </TableCell>
                <TableCell>
                  {e.job_id ? (
                    <TextLink to={`/jobs/${e.job_id}`} muted className="font-mono">
                      {e.job_id.slice(-8)}
                    </TextLink>
                  ) : null}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
        {q.hasNextPage ? (
          <div className="flex justify-center border-t p-2.5">
            <Button
              variant="outline"
              disabled={q.isFetchingNextPage}
              onClick={() => void q.fetchNextPage()}
            >
              {q.isFetchingNextPage ? <Spinner /> : null}
              {t("updatesPage.history.more")}
            </Button>
          </div>
        ) : null}
      </ListCard>
    </div>
  );
}

function objectName(e: UpdateEntry) {
  if (e.kind === "panel" || e.kind === "os" || e.kind === "docker")
    return tx(`updatesPage.names.${e.kind}`);
  return e.object;
}

function change(e: UpdateEntry) {
  if (e.kind === "os") {
    const n = e.to ? e.to.split(" ").length : 0;
    return (
      <div className="flex flex-col gap-0.5">
        {n ? <span title={e.to}>{tx("updatesPage.packages", { count: n })}</span> : null}
        {e.error ? <span className="text-destructive-fg break-words">{e.error}</span> : null}
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-0.5">
      {e.from || e.to ? (
        <span className="flex flex-wrap items-center gap-1 font-mono">
          {e.from ? <span className="text-muted-foreground">{e.from}</span> : null}
          {e.from && e.to ? <ArrowRight className="text-muted-foreground size-3" /> : null}
          {e.to ? <span>{e.to}</span> : null}
        </span>
      ) : null}
      {e.error ? (
        <span
          className={cn(
            "line-clamp-2 break-words",
            e.result === "rollback" ? "text-warning-fg" : "text-destructive-fg",
          )}
          title={e.error}
        >
          {e.error}
        </span>
      ) : null}
    </div>
  );
}

function who(e: UpdateEntry) {
  if (!e.actor || e.actor === "system" || e.actor === "auto")
    return <span className="text-muted-foreground">{tx("updatesPage.history.auto")}</span>;
  if (e.actor === "guard")
    return <span className="text-muted-foreground">{tx("updatesPage.history.guard")}</span>;
  return e.actor;
}
