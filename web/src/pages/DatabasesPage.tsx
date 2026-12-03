import JobDialog from "@/components/JobDialog";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { ChevronRight, Database, Plug, Plus } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { PgInstance } from "@/api/gen";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import StatusDot from "@/components/StatusDot";
import PgInstanceSheet from "@/components/postgres/PgInstanceSheet";
import {
  componentAvailable,
  componentState,
  instanceNote,
  kindLine,
  pgComponents,
  stateTones,
} from "@/components/postgres/instance";
import { formatBytes, isStandby, percent } from "@/components/postgres/pg";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { describeError } from "@/composables/feedback";
import { useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { queries } from "@/queries";

export default function DatabasesPage() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const router = useRouter();
  const list = useQuery(queries.postgres());
  const instances = list.data?.items ?? [];
  const running = instances.filter((i) => i.state === "running").length;
  const [sheet, updateSheet] = useImmer({ open: false, mode: "create" as "create" | "connect" });
  const [job, updateJob] = useImmer({ open: false, id: "", name: "" });
  function open(i: PgInstance) {
    void router.push(`/database/${i.id}`);
  }
  function saved(i: PgInstance, jobId?: string) {
    void qc.invalidateQueries({ queryKey: ["postgres"] });
    if (jobId) updateJob({ open: true, id: jobId, name: i.name });
    else open(i);
  }
  function chips(i: PgInstance) {
    return pgComponents
      .filter((c) => componentAvailable(i, c))
      .map((c) => ({ c, s: componentState(t, i, c) }))
      .filter((x) => x.s.on)
      .map((x) => ({
        key: x.c,
        tone: x.s.tone,
        label:
          x.c === "replication"
            ? t(isStandby(i) ? "postgres.page.chips.standby" : "postgres.page.chips.replicas")
            : t(`postgres.page.chips.${x.c}`),
        title: x.s.status,
      }));
  }
  return (
    <>
      <PageHeader
        title={t("nav.databases")}
        subtitle={
          list.data ? t("postgres.page.summary", { count: instances.length, running }) : undefined
        }
      >
        <Button
          variant="outline"
          onClick={() => {
            updateSheet({ open: true, mode: "connect" });
          }}
        >
          <Plug />
          {t("postgres.connectServer")}
        </Button>
        <Button
          disabled={!list.data?.runtimes.length}
          title={list.data?.runtimes.length ? undefined : t("postgres.noRuntime")}
          onClick={() => {
            updateSheet({ open: true, mode: "create" });
          }}
        >
          <Plus />
          {t("postgres.newInstance")}
        </Button>
      </PageHeader>
      {list.isError ? <ErrorAlert>{describeError(list.error)}</ErrorAlert> : null}
      {list.isError && !instances.length ? null : list.isSuccess && !instances.length ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <Database />
            </EmptyMedia>
            <EmptyTitle>{t("postgres.empty")}</EmptyTitle>
            <EmptyDescription>{t("postgres.emptyHint")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <ListCard>
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">{t("postgres.page.col.instance")}</TableHead>
                <TableHead>{t("postgres.page.col.version")}</TableHead>
                <TableHead className="hidden text-right md:table-cell">
                  {t("postgres.page.col.size")}
                </TableHead>
                <TableHead className="hidden text-right md:table-cell">
                  {t("postgres.page.col.conns")}
                </TableHead>
                <TableHead className="hidden text-right lg:table-cell">
                  {t("postgres.page.col.cacheHit")}
                </TableHead>
                <TableHead className="pl-6">{t("postgres.page.col.components")}</TableHead>
                <TableHead className="w-10" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {list.isPending &&
                Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                  <TableRow key={i}>
                    <TableCell colSpan={7} className="px-4">
                      <Skeleton className="h-8 w-full" />
                    </TableCell>
                  </TableRow>
                ))}
              {instances.map((i) => {
                const up = i.state === "running";
                const note = instanceNote(t, i);
                const comps = chips(i);
                return (
                  <TableRow
                    key={i.id}
                    data-instance={i.name}
                    onActivate={() => {
                      open(i);
                    }}
                    className="cursor-pointer"
                  >
                    <TableCell className="pl-4">
                      <div className="flex items-center gap-2.5">
                        <StatusDot tone={stateTones[i.state]} />
                        <div className="flex min-w-0 flex-col">
                          <span className="truncate font-medium">{i.name}</span>
                          <span
                            title={note?.text}
                            className={cn(
                              "max-w-[320px] truncate text-xs",
                              note?.tone === "err"
                                ? "text-destructive-fg"
                                : "text-muted-foreground",
                            )}
                          >
                            {note?.text ?? kindLine(t, i)}
                          </span>
                        </div>
                      </div>
                    </TableCell>
                    <TableCell>
                      <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                        <span className="font-mono">
                          {i.version || (i.major ? String(i.major) : "")}
                        </span>
                        {i.upgrade && <Badge variant="warning">→ {i.upgrade}</Badge>}
                      </span>
                    </TableCell>
                    <TableCell className="hidden text-right tabular-nums md:table-cell">
                      {up ? formatBytes(i.size) : ""}
                    </TableCell>
                    <TableCell className="hidden text-right tabular-nums md:table-cell">
                      {up ? `${i.connections} / ${i.max_connections}` : ""}
                    </TableCell>
                    <TableCell className="hidden text-right tabular-nums lg:table-cell">
                      {up ? percent(i.cache_hit) : ""}
                    </TableCell>
                    <TableCell className="pl-6">
                      <div className="flex flex-wrap gap-1">
                        {comps.map((c) => (
                          <Badge
                            key={c.key}
                            variant={c.tone === "err" ? "danger" : "secondary"}
                            title={c.title}
                            data-component={c.key}
                            className="gap-1.5"
                          >
                            <StatusDot tone={c.tone} className="size-1.5" />
                            {c.label}
                          </Badge>
                        ))}
                      </div>
                    </TableCell>
                    <TableCell className="pr-3">
                      <ChevronRight className="text-muted-foreground size-4" />
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </ListCard>
      )}
      <PgInstanceSheet
        open={sheet.open}
        onOpenChange={(v) =>
          updateSheet((d) => {
            d.open = v;
          })
        }
        mode={sheet.mode}
        instance={null}
        majors={list.data?.majors ?? []}
        versions={list.data?.versions ?? []}
        defaultMajor={list.data?.default_major ?? 0}
        runtimes={list.data?.runtimes ?? []}
        onSaved={saved}
      />
      <JobDialog
        open={job.open}
        onOpenChange={(v) =>
          updateJob((d) => {
            d.open = v;
          })
        }
        title={t("postgres.instance.creating", { name: job.name })}
        hint={t("postgres.instance.creatingHint")}
        jobId={job.id}
        onFinished={() => {
          void qc.invalidateQueries({ queryKey: ["postgres"] });
        }}
      />
    </>
  );
}
