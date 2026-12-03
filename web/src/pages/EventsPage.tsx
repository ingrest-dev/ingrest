import { useTranslation } from "react-i18next";
import { Badge, type BadgeVariant } from "@/components/kit/badge";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { RouterLink } from "@/lib/nav";
import { RefreshCw, SearchX } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { listContainerEvents, type ContainerEvent } from "@/api/gen";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { runtimeLabel } from "@/components/containers/ctr";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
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
import { useSubscription } from "@/composables/realtime";
import { imageRef } from "@/components/containers/image";
import SearchInput from "@/components/SearchInput";

type Kind = "" | ContainerEvent["type"];
type Props = Record<string, never>;
export default function EventsPage(_props: Props) {
  const { t } = useTranslation();
  const [range, setRange] = useState(24);
  const [type, setType] = useState<Kind>("");
  const [q, setQ] = useState("");
  const [live, setLive] = useState<ContainerEvent[]>([]);
  const list = useQuery({
    queryKey: ["container-events", range, type],
    queryFn: async () => {
      const since = new Date(Date.now() - range * 3600_000).toISOString();
      return (
        await listContainerEvents({
          query: {
            since,
            type: type || undefined,
          },
        })
      ).data;
    },
    staleTime: 0,
  });
  const [liveFor, setLiveFor] = useState(list.data);
  if (liveFor !== list.data) {
    setLiveFor(list.data);
    setLive([]);
  }
  useSubscription("containers", (_, e) => {
    if (type && e.type !== type) return;
    setLive((l) => [e, ...l].slice(0, 500));
  });
  const items = (() => {
    const all = [...live, ...(list.data?.items ?? [])];
    const needle = q.trim().toLowerCase();
    return all.filter(
      (e) =>
        !needle || [e.name, e.action, e.image, e.id].some((v) => v?.toLowerCase().includes(needle)),
    );
  })();
  const rangeOptions = [
    {
      value: "1",
      label: t("events.range.h1"),
    },
    {
      value: "24",
      label: t("events.range.h24"),
    },
    {
      value: "168",
      label: t("events.range.d7"),
    },
  ];
  const typeOptions = (["", "container", "image", "network", "volume"] as Kind[]).map((v) => ({
    value: v,
    label: t(`events.type.${v || "all"}`),
  }));
  function tone(e: ContainerEvent): BadgeVariant {
    const a = e.action.split(":")[0];
    if (
      a === "oom" ||
      a === "kill" ||
      (a === "die" && e.exit_code) ||
      e.action.includes("unhealthy")
    )
      return "danger";
    if (a === "start" || a === "unpause" || a === "pull" || e.action.includes(": healthy"))
      return "success";
    if (a === "destroy" || a === "delete" || a === "remove" || a === "untag") return "muted";
    return "outline";
  }
  function objectName(e: ContainerEvent) {
    if (e.name) return e.name;
    return e.id.replace(/^sha256:/, "").slice(0, 12);
  }
  return (
    <>
      <PageHeader title={t("events.title")} subtitle={t("events.subtitle")}>
        <Button
          variant="outline"
          disabled={list.isFetching}
          onClick={() => {
            void list.refetch();
          }}
        >
          <RefreshCw className={cn(list.isFetching && "animate-spin")} />
          {t("common.refresh")}
        </Button>
      </PageHeader>
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput
          className="w-full sm:w-[260px]"
          value={q}
          onValueChange={setQ}
          placeholder={t("events.search")}
        />
        <SegmentedControl value={type} onValueChange={setType} options={typeOptions} />
        <SegmentedControl
          value={String(range)}
          onValueChange={(v) => {
            setRange(Number(v));
          }}
          options={rangeOptions}
          className="sm:ml-auto"
        />
      </div>
      {list.isError && <ErrorAlert>{describeError(list.error)}</ErrorAlert>}
      <ListCard>
        <Table className="min-w-[760px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="w-[170px] pl-4">{t("events.col.time")}</TableHead>
              <TableHead className="w-[130px]">{t("events.col.event")}</TableHead>
              <TableHead>{t("events.col.object")}</TableHead>
              <TableHead>{t("events.col.runtime")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              Array.from({ length: 6 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={4}>
                    <Skeleton className="h-6" />
                  </TableCell>
                </TableRow>
              ))
            ) : !items.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={4} className="p-0">
                  <Empty className="py-10">
                    <EmptyHeader>
                      <EmptyMedia variant="icon">
                        <SearchX />
                      </EmptyMedia>
                      <EmptyTitle>{t("events.empty")}</EmptyTitle>
                      <EmptyDescription>{t("events.emptyHint")}</EmptyDescription>
                    </EmptyHeader>
                  </Empty>
                </TableCell>
              </TableRow>
            ) : (
              items.map((e, i) => (
                <TableRow key={`${e.at}-${e.id}-${e.action}-${i}`}>
                  <TableCell className="text-muted-foreground pl-4 font-mono text-xs whitespace-nowrap">
                    {formatDate(e.at)}
                  </TableCell>
                  <TableCell>
                    <Badge variant={tone(e)} title={e.action} className="max-w-[200px]">
                      <span className="truncate">{e.action}</span>
                    </Badge>
                  </TableCell>
                  <TableCell className="max-w-[420px]">
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <span className="flex min-w-0 items-center gap-1.5 text-xs">
                        <span className="text-muted-foreground shrink-0 text-xs">
                          {t(`events.type.${e.type}`)}
                        </span>
                        {e.type === "container" && !e.action.startsWith("destroy") ? (
                          <RouterLink
                            to={{
                              path: "/containers",
                              query: {
                                c: e.id,
                              },
                            }}
                            className="truncate font-medium hover:underline"
                          >
                            {objectName(e)}
                          </RouterLink>
                        ) : (
                          <span title={e.id} className="truncate font-medium">
                            {objectName(e)}
                          </span>
                        )}
                        {e.exit_code !== undefined && (
                          <span
                            className={cn([
                              "shrink-0 font-mono text-xs",
                              e.exit_code ? "text-destructive-fg" : "text-muted-foreground",
                            ])}
                          >
                            {"exit "}
                            {e.exit_code}
                          </span>
                        )}
                      </span>
                      {e.image && (
                        <span className="text-muted-foreground truncate font-mono text-xs">
                          {imageRef(e.image)}
                        </span>
                      )}
                    </div>
                  </TableCell>
                  <TableCell>
                    <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                      <RuntimeIcon kind={e.runtime} className="size-3.5" />
                      {runtimeLabel(e.runtime)}
                    </span>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </ListCard>
      {list.data?.truncated && (
        <span className="text-muted-foreground text-xs">{t("events.truncated")}</span>
      )}
    </>
  );
}
