import { LinkButton } from "@/components/kit/link-button";
import { InverseButton } from "@/components/kit/inverse-button";
import { DisabledHint } from "@/components/kit/disabled-hint";
import { TextButton } from "@/components/kit/text-button";
import { useIntervalFn, useNow } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState, useEffect } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { Badge } from "@/components/kit/badge";
import { withSudo } from "@/composables/sudo";
import { currentNode, NODE_HEADER } from "@/composables/node";
import {
  ArrowUp,
  CircleAlert,
  CircleArrowUp,
  Columns3,
  Globe,
  Layers,
  Lock,
  Play,
  Plus,
  RotateCw,
  Square,
  Trash2,
  Unlink,
  X,
  Settings2,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { containerAction, deleteContainer, type ContainerSummary } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import ContainerFormSheet from "@/components/containers/ContainerFormSheet";
import ContainerSheet from "@/components/containers/ContainerSheet";
import ContainerStatus from "@/components/containers/ContainerStatus";
import PruneDialog from "@/components/containers/PruneDialog";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import UpdatesDialog from "@/components/containers/UpdatesDialog";
import { updateTarget } from "@/components/containers/UpdatePolicy";
import {
  formatBytes,
  isLive,
  isPublic,
  portText,
  uniquePorts,
  updatesQuery,
  uptime,
  useContainerStats,
  streamBadge,
  useRuntimeEvents,
  runtimeLabel,
} from "@/components/containers/ctr";
import { isProblem, statusOf } from "@/components/containers/status";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { useColumns } from "@/composables/columns";
import { formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { queries } from "@/queries";
import { useCurrentNode } from "@/composables/node";
import { imageRef } from "@/components/containers/image";
import SearchInput from "@/components/SearchInput";

type StatusFilter = "all" | "running" | "stopped" | "problems";
type RuntimeFilter = string;
type Action = "start" | "stop" | "restart" | "pause" | "unpause" | "kill";
type Props = Record<string, never>;
export default function ContainersPage(_props: Props) {
  const { t } = useTranslation();
  const OPTIONAL_COLS = [
    "runtime",
    "cpu",
    "memory",
    "ports",
    "stack",
    "uptime",
    "created",
  ] as const;
  const cols = useColumns("containers", OPTIONAL_COLS, ["created"]);
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const list = useQuery(queries.containers());
  const warnings = useQuery({
    queryKey: ["containers", "warnings"],
    queryFn: () => [] as string[],
    enabled: false,
    staleTime: Infinity,
  });
  const node = useCurrentNode();
  const { stats, history, at } = useContainerStats();

  const updates = useQuery(updatesQuery());
  const updateById = new Map(
    (updates.data?.items ?? [])
      .filter((i) => i.status === "update" || i.status === "pulled")
      .map((i) => [i.id, i]),
  );
  const [updatesOpen, setUpdatesOpen] = useState(false);
  const [updatesOnly, setUpdatesOnly] = useState<string>();
  function openUpdates(only?: string) {
    setUpdatesOnly(only);
    setUpdatesOpen(true);
  }
  useEffect(() => {
    const h = route.hash;
    if (h !== "#updates") return;
    openUpdates();
    void router.patch({}, "");
  }, [route.hash, router]);
  useRuntimeEvents();
  const [now, setNow] = useState(() => Date.now());
  useIntervalFn(() => {
    setNow(Date.now());
  }, 30_000);
  const [q, setQ] = useState("");
  const [status, setStatusRaw] = useState<StatusFilter>("all");
  const [runtime, setRuntimeRaw] = useState<RuntimeFilter>(
    typeof route.query.runtime === "string" ? route.query.runtime : "all",
  );
  const [picked, updateSelected] = useImmer(new Set<string>());
  const items = list.data ?? [];
  const itemIds = new Set(items.map((c) => c.id));
  const selected = new Set([...picked].filter((id) => itemIds.has(id)));
  function clearSelected() {
    updateSelected((d) => {
      d.clear();
    });
  }
  function setStatus(v: StatusFilter) {
    if (v !== status) clearSelected();
    setStatusRaw(v);
  }
  function setRuntime(v: RuntimeFilter) {
    if (v !== runtime) clearSelected();
    setRuntimeRaw(v);
  }
  function unselect(list: ContainerSummary[]) {
    updateSelected((d) => {
      list.forEach((c) => d.delete(c.id));
    });
  }
  const runtimes = (node.data?.runtimes ?? []).filter((r) => r.kind);
  const subtitle = !node.data
    ? ""
    : runtimes.length
      ? t("containers.subtitle")
      : t("containers.subtitleNone");
  function matchStatus(c: ContainerSummary, f: StatusFilter) {
    const s = statusOf(c);
    if (f === "running") return s === "running" || s === "unhealthy";
    if (f === "stopped") return s === "stopped" || s === "paused" || s === "created";
    if (f === "problems") return isProblem(c);
    return true;
  }
  const byRuntime = items.filter((c) => runtime === "all" || c.runtime === runtime);
  const filtered = (() => {
    const needle = q.trim().toLowerCase();
    return byRuntime.filter(
      (c) =>
        matchStatus(c, status) &&
        (!needle ||
          c.name.toLowerCase().includes(needle) ||
          c.image.toLowerCase().includes(needle) ||
          (c.stack ?? "").toLowerCase().includes(needle)),
    );
  })();
  const statusOptions = (["all", "running", "stopped", "problems"] as StatusFilter[]).map((v) => ({
    value: v,
    label: t(`containers.filter.${v}`),
    count: byRuntime.filter((c) => matchStatus(c, v)).length,
  }));
  const runtimeOptions = [
    {
      value: "all" as RuntimeFilter,
      label: t("containers.filter.all"),
    },
    ...[...new Set([...runtimes.map((r) => r.name ?? ""), ...items.map((c) => c.runtime)])]
      .filter(Boolean)
      .sort()
      .map((name) => ({
        value: name,
        label: runtimeLabel(name),
        icon: () => <RuntimeIcon kind={name} />,
        count: items.filter((c) => c.runtime === name).length,
      })),
  ];
  const showRuntimes = new Set(items.map((c) => c.runtime)).size > 1 || runtimes.length > 1;

  const selectable = filtered.filter((c) => !c.system);
  const allState: boolean | "indeterminate" = (() => {
    const n = selectable.filter((c) => selected.has(c.id)).length;
    return n === 0 ? false : n === selectable.length ? true : "indeterminate";
  })();
  function toggleAll(v: boolean | "indeterminate") {
    if (v === true)
      updateSelected((d) => {
        selectable.forEach((c) => d.add(c.id));
      });
    else clearSelected();
  }
  function toggle(id: string, v: boolean | "indeterminate") {
    if (v === true)
      updateSelected((d) => {
        d.add(id);
      });
    else
      updateSelected((d) => {
        d.delete(id);
      });
  }
  const selectedItems = items.filter((c) => selected.has(c.id));
  function names(list: ContainerSummary[]) {
    return list.length <= 2
      ? list.map((c) => c.name).join(", ")
      : t("containers.count", { count: list.length });
  }
  function failedNames(list: ContainerSummary[], results: PromiseSettledResult<unknown>[]) {
    return list
      .filter((_, i) => results[i]!.status === "rejected")
      .map((c) => c.name)
      .join(", ");
  }
  const [busy, setBusy] = useState(false);
  const [pruneOpen, setPruneOpen] = useState(false);
  const [formOpen, setFormOpen] = useState(false);
  const [formReplace, setFormReplace] = useState<string>();
  const [formImage, setFormImage] = useState<string>();
  function openForm(replace?: string, image?: string) {
    setFormReplace(replace);
    setFormImage(image);
    setFormOpen(true);
  }
  useEffect(() => {
    const v = route.query.create;
    if (typeof v !== "string") return;
    openForm(undefined, v || undefined);
    void router.patch({ create: undefined });
  }, [route.query, router]);
  function formDone(name: string) {
    setFormOpen(false);
    void router.replace({
      query: {
        c: name,
      },
    });
  }
  async function run(action: Action, list: ContainerSummary[]) {
    if (!list.length) return;
    setBusy(true);
    const headers = { [NODE_HEADER]: currentNode.get() };
    const results = await Promise.allSettled(
      list.map((c) =>
        containerAction({
          path: {
            id: c.id,
            action,
          },
          headers,
        }),
      ),
    );
    setBusy(false);
    const failed = results.filter((r) => r.status === "rejected") as PromiseRejectedResult[];
    const done = list.filter((_, i) => results[i]!.status === "fulfilled");
    if (failed.length) notifyError(failed[0]!.reason, failedNames(list, results));
    if (done.length)
      notifySuccess(
        t(`containers.done.${action}`, {
          names: names(done),
        }),
      );
    unselect(done);
    await qc.invalidateQueries({
      queryKey: ["containers"],
    });
  }
  const [removeTarget, setRemoveTarget] = useState<ContainerSummary[]>([]);
  const [removeOpen, setRemoveOpen] = useState(false);
  const [removeVolumes, setRemoveVolumes] = useState(false);
  const [removeError, setRemoveError] = useState("");
  const [removeNode, setRemoveNode] = useState("");
  function askRemove(list: ContainerSummary[]) {
    const target = list.filter((c) => !c.system);
    setRemoveTarget(target);
    if (!target.length) return;
    setRemoveNode(currentNode.get());
    setRemoveVolumes(false);
    setRemoveError("");
    setRemoveOpen(true);
  }
  async function remove() {
    setBusy(true);
    setRemoveError("");
    const list = removeTarget;
    const del = (c: ContainerSummary) =>
      deleteContainer({
        path: {
          id: c.id,
        },
        query: {
          volumes: removeVolumes,
        },
        headers: { [NODE_HEADER]: removeNode },
      });
    const first = await Promise.allSettled([
      removeVolumes ? withSudo(() => del(list[0]!)) : del(list[0]!),
    ]);
    const results = [...first, ...(await Promise.allSettled(list.slice(1).map(del)))];
    setBusy(false);
    const failed = results.filter((r) => r.status === "rejected") as PromiseRejectedResult[];
    const removed = list.filter((_, i) => results[i]!.status === "fulfilled");
    unselect(removed);
    if (failed.length) {
      setRemoveError(`${failedNames(list, results)}: ${describeError(failed[0]!.reason)}`);
      setRemoveTarget(list.filter((_, i) => results[i]!.status === "rejected"));
    } else {
      setRemoveOpen(false);
      notifySuccess(
        list.length === 1
          ? t("containers.remove.doneOne", {
              name: list[0]!.name,
            })
          : t("containers.remove.doneMany", { n: list.length }),
      );
    }
    await qc.invalidateQueries({
      queryKey: ["containers"],
    });
  }
  const sheetId = typeof route.query.c === "string" ? route.query.c : null;
  const sheetKey = (() => {
    const id = sheetId;
    return id
      ? items.find((c) => c.id === id || c.name === id || c.id.startsWith(id))?.id
      : undefined;
  })();
  const sheetTab = typeof route.query.tab === "string" ? route.query.tab : "overview";
  const sheetOpen = !!sheetId;
  const setSheetOpen = (v: boolean) => {
    if (!v)
      void router.replace({
        query: {},
      });
  };
  function open(c: ContainerSummary, tab = "overview") {
    void router.replace({
      query: {
        c: c.id,
        ...(tab !== "overview"
          ? {
              tab,
            }
          : {}),
      },
    });
  }
  function setTab(tab: string) {
    void router.patch({ tab: tab === "overview" ? undefined : tab });
  }
  function cpuOf(c: ContainerSummary) {
    return isLive(c) ? stats.get(c.id)?.cpu : undefined;
  }
  function memOf(c: ContainerSummary) {
    return isLive(c) || c.state === "paused" ? stats.get(c.id)?.memory : undefined;
  }
  function memPct(c: ContainerSummary) {
    const s = stats.get(c.id);
    if (!s || !s.memory_limit || memOf(c) === undefined) return 0;
    return Math.min(100, (s.memory / (c.memory_limit || s.memory_limit)) * 100);
  }
  function resetFilters() {
    setQ("");
    setStatus("all");
    setRuntime("all");
  }
  return (
    <>
      <PageHeader title={t("containers.title")} subtitle={subtitle}>
        <LinkButton variant="outline" to="/settings#runtimes">
          <Settings2 />
          {t("nav.containerSettings")}
        </LinkButton>
        <Button
          variant="outline"
          onClick={() => {
            openUpdates();
          }}
        >
          <CircleArrowUp />
          {t("updates.button")}
          {updateById.size > 0 && (
            <Badge variant="secondary" className="min-w-5 justify-center tabular-nums">
              {updateById.size}
            </Badge>
          )}
        </Button>
        <Button
          variant="outline"
          onClick={() => {
            setPruneOpen(true);
          }}
        >
          <Unlink />
          {t("prune.button")}
        </Button>
        <DisabledHint reason={runtimes.length ? undefined : t("dashboard.containers.noRuntime")}>
          <Button
            disabled={!runtimes.length}
            onClick={() => {
              openForm();
            }}
          >
            <Plus />
            {t("containers.form.open")}
          </Button>
        </DisabledHint>
      </PageHeader>
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput
          className="w-full sm:w-[280px]"
          value={q}
          onValueChange={setQ}
          placeholder={t("containers.search")}
        />
        <SegmentedControl value={status} onValueChange={setStatus} options={statusOptions} />
        {showRuntimes && (
          <SegmentedControl value={runtime} onValueChange={setRuntime} options={runtimeOptions} />
        )}
        <StreamBadge at={at} />
      </div>
      {selected.size > 0 && (
        <div className="bg-primary text-primary-foreground flex flex-wrap items-center gap-2 rounded-lg py-2 pr-2 pl-4">
          <span className="mr-auto text-sm font-medium">
            {t("containers.selected", { n: selected.size })}
          </span>
          <InverseButton
            tone="outline"
            disabled={busy}
            onClick={() => {
              void run("start", selectedItems);
            }}
          >
            <Play />
            {t("containers.actions.start")}
          </InverseButton>
          <InverseButton
            tone="outline"
            disabled={busy}
            onClick={() => {
              void run("restart", selectedItems);
            }}
          >
            <RotateCw />
            {t("containers.actions.restart")}
          </InverseButton>
          <InverseButton
            tone="outline"
            disabled={busy}
            onClick={() => {
              void run("stop", selectedItems);
            }}
          >
            <Square />
            {t("containers.actions.stop")}
          </InverseButton>
          <InverseButton
            tone="outline"
            disabled={busy}
            onClick={() => {
              askRemove(selectedItems);
            }}
          >
            <Trash2 />
            {t("common.delete")}
          </InverseButton>
          <InverseButton
            tone="ghost"
            size="icon"
            aria-label={t("common.close")}
            onClick={clearSelected}
          >
            <X />
          </InverseButton>
        </div>
      )}
      {list.isError ? (
        <ErrorAlert>{describeError(list.error)}</ErrorAlert>
      ) : (
        !!warnings.data?.length && (
          <Alert>
            <CircleAlert />
            <AlertTitle>{t("containers.partial")}</AlertTitle>
            <AlertDescription>
              {warnings.data.map((w) => (
                <p key={w} className="font-mono text-xs break-all">
                  {w}
                </p>
              ))}
            </AlertDescription>
          </Alert>
        )
      )}
      <ListCard>
        <Table className={cn(cols.visible.length > 4 ? "min-w-[1040px]" : "min-w-[720px]")}>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="w-10 pl-3.5">
                <Checkbox
                  checked={allState === true}
                  indeterminate={allState === "indeterminate"}
                  disabled={!selectable.length}
                  aria-label={t("containers.selectAll")}
                  onCheckedChange={toggleAll}
                />
              </TableHead>
              <TableHead>{t("containers.col.container")}</TableHead>
              {cols.shown("runtime") && <TableHead>{t("containers.col.runtime")}</TableHead>}
              <TableHead>{t("containers.col.state")}</TableHead>
              {cols.shown("cpu") && <TableHead className="w-28">CPU</TableHead>}
              {cols.shown("memory") && (
                <TableHead className="w-36">{t("containers.col.memory")}</TableHead>
              )}
              {cols.shown("ports") && <TableHead>{t("containers.col.ports")}</TableHead>}
              {cols.shown("stack") && <TableHead>{t("containers.col.stack")}</TableHead>}
              {cols.shown("uptime") && <TableHead>{t("containers.col.uptime")}</TableHead>}
              {cols.shown("created") && <TableHead>{t("containers.col.created")}</TableHead>}
              <TableHead className="w-10 pr-3">
                <DropdownMenu>
                  <DropdownMenuTrigger
                    render={
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("containers.columns")}
                        title={t("containers.columns")}
                      />
                    }
                  >
                    <Columns3 />
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end">
                    <DropdownMenuGroup>
                      <DropdownMenuLabel className="text-xs">
                        {t("containers.columns")}
                      </DropdownMenuLabel>
                      {OPTIONAL_COLS.map((k) => (
                        <DropdownMenuCheckboxItem
                          key={k}
                          checked={cols.shown(k)}

                          onCheckedChange={(v) => {
                            cols.toggle(k, v === true);
                          }}
                        >
                          {k === "cpu" ? "CPU" : t(`containers.col.${k}`)}
                        </DropdownMenuCheckboxItem>
                      ))}
                    </DropdownMenuGroup>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem
                      onClick={() => {
                        cols.reset();
                      }}
                    >
                      {t("containers.columnsReset")}
                    </DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              Array.from({ length: 5 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={cols.visible.length + 4}>
                    <Skeleton className="h-8" />
                  </TableCell>
                </TableRow>
              ))
            ) : !filtered.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={cols.visible.length + 4} className="p-0">
                  <EmptyRow
                    action={
                      <>
                        {items.length ? (
                          <Button variant="outline" onClick={resetFilters}>
                            {t("containers.resetFilters")}
                          </Button>
                        ) : (
                          node.isSuccess &&
                          !runtimes.length && (
                            <LinkButton variant="outline" to="/settings#runtimes">
                              {t("containers.installRuntime")}
                            </LinkButton>
                          )
                        )}
                      </>
                    }
                  >
                    {items.length ? t("containers.emptyFilter") : t("containers.empty")}
                    {!items.length && t("containers.emptyHint")}
                  </EmptyRow>
                </TableCell>
              </TableRow>
            ) : (
              filtered.map((c) => (
                <TableRow key={c.id} data-state={selected.has(c.id) ? "selected" : undefined}>
                  <TableCell className="pl-3.5">
                    {c.system ? (
                      <Tooltip>
                        <TooltipTrigger
                          render={<Lock className="text-muted-foreground/70 size-3.5" />}
                        />
                        <TooltipContent>{t("containers.systemHint")}</TooltipContent>
                      </Tooltip>
                    ) : (
                      <Checkbox
                        checked={selected.has(c.id)}
                        aria-label={c.name}
                        onCheckedChange={(v) => {
                          toggle(c.id, v);
                        }}
                      />
                    )}
                  </TableCell>
                  <TableCell className="max-w-[300px] text-sm">
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <span className="flex items-center gap-1.5 font-medium">
                        <TextButton
                          onClick={() => {
                            open(c);
                          }}
                          className="text-foreground truncate"
                        >
                          {c.name}
                        </TextButton>
                        {c.system && <Badge variant="outline">{t("containers.system")}</Badge>}
                      </span>
                      <span className="flex min-w-0 items-center gap-1.5">
                        <span className="text-muted-foreground truncate font-mono text-xs">
                          {imageRef(c.image)}
                        </span>
                        {updateById.get(c.id) && (
                          <Tooltip>
                            <TooltipTrigger
                              render={
                                <TextButton
                                  aria-label={t("updates.availableTo", {
                                    target: updateTarget(updateById.get(c.id)!),
                                  })}
                                  onClick={() => {
                                    openUpdates(c.id);
                                  }}
                                  className="text-warning-fg gap-0.5 font-mono"
                                />
                              }
                            >
                              <ArrowUp className="size-3" />
                              <span className="text-xs">{updateTarget(updateById.get(c.id)!)}</span>
                            </TooltipTrigger>
                            <TooltipContent>{t("updates.available")}</TooltipContent>
                          </Tooltip>
                        )}
                      </span>
                    </div>
                  </TableCell>
                  {cols.shown("runtime") && (
                    <TableCell>
                      <span className="text-foreground/80 flex items-center gap-1.5 text-xs">
                        <RuntimeIcon kind={c.runtime} className="size-3.5" />
                        {runtimeLabel(c.runtime)}
                      </span>
                    </TableCell>
                  )}
                  <TableCell>
                    <ContainerStatus container={c} />
                  </TableCell>
                  {cols.shown("cpu") && (
                    <TableCell>
                      <span
                        className={cn([
                          "text-xs tabular-nums",
                          cpuOf(c) === undefined && "text-muted-foreground",
                        ])}
                      >
                        {cpuOf(c) === undefined ? "—" : `${cpuOf(c)!.toFixed(1)}%`}
                      </span>
                      <div className="bg-accent mt-1 h-0.75 rounded-full">
                        <div
                          className="bg-foreground h-0.75 rounded-full transition-[width]"
                          style={{
                            width: `${Math.min(100, (cpuOf(c) ?? 0) / (c.cpu_limit || 1))}%`,
                          }}
                        />
                      </div>
                    </TableCell>
                  )}
                  {cols.shown("memory") && (
                    <TableCell>
                      <span className="flex items-baseline justify-between gap-2 text-xs tabular-nums">
                        <span className={cn(memOf(c) === undefined && "text-muted-foreground")}>
                          {memOf(c) === undefined ? "—" : formatBytes(memOf(c)!)}
                        </span>
                        <span className="text-muted-foreground text-xs">
                          {c.memory_limit
                            ? t("containers.of", { n: formatBytes(c.memory_limit) })
                            : t("containers.noLimit")}
                        </span>
                      </span>
                      <div className="bg-accent mt-1 h-0.75 rounded-full">
                        <div
                          className={cn([
                            "h-0.75 rounded-full transition-[width]",
                            memPct(c) > 85 ? "bg-warning" : "bg-foreground",
                          ])}
                          style={{ width: `${memPct(c)}%` }}
                        />
                      </div>
                    </TableCell>
                  )}
                  {cols.shown("ports") && (
                    <TableCell>
                      {c.host_network ? (
                        <Badge variant="secondary" className="gap-1 font-mono">
                          <Globe className="size-3" />
                          host
                        </Badge>
                      ) : uniquePorts(c.ports).length ? (
                        <span className="flex items-center gap-1.5">
                          <Badge variant="secondary" className="gap-1 font-mono">
                            {isPublic(uniquePorts(c.ports)[0]!) && <Globe className="size-3" />}
                            {portText(uniquePorts(c.ports)[0]!)}
                          </Badge>
                          {uniquePorts(c.ports).length > 1 && (
                            <Tooltip>
                              <TooltipTrigger
                                render={
                                  <span className="text-muted-foreground cursor-default text-xs" />
                                }
                              >
                                +{uniquePorts(c.ports).length - 1}
                              </TooltipTrigger>
                              <TooltipContent className="flex flex-col font-mono text-xs">
                                {uniquePorts(c.ports)
                                  .slice(1)
                                  .map((p) => (
                                    <span key={portText(p)}>{portText(p)}</span>
                                  ))}
                              </TooltipContent>
                            </Tooltip>
                          )}
                        </span>
                      ) : (
                        <span className="text-muted-foreground text-xs">
                          {t("containers.noPorts")}
                        </span>
                      )}
                    </TableCell>
                  )}
                  {cols.shown("stack") && (
                    <TableCell>
                      {c.stack ? (
                        <TextButton
                          onClick={() => {
                            setQ(c.stack!);
                          }}
                          className="text-foreground/80 gap-1.5"
                        >
                          <Layers />
                          {c.stack}
                        </TextButton>
                      ) : (
                        <span className="text-muted-foreground">—</span>
                      )}
                    </TableCell>
                  )}
                  {cols.shown("uptime") && (
                    <TableCell className="text-muted-foreground text-xs whitespace-nowrap">
                      {uptime(c, now)}
                    </TableCell>
                  )}
                  {cols.shown("created") && (
                    <TableCell className="text-muted-foreground text-xs whitespace-nowrap">
                      {formatRelative(c.created_at)}
                    </TableCell>
                  )}
                  <TableCell className="pr-3">
                    <DropdownMenu>
                      <ActionsTrigger label={t("containers.menu")} />
                      <DropdownMenuContent align="end">
                        <DropdownMenuGroup>
                          <DropdownMenuLabel className="truncate font-mono text-xs font-normal">
                            {c.id.slice(0, 12)}
                            {" · "}
                            {c.name}
                          </DropdownMenuLabel>
                          <DropdownMenuItem
                            onClick={() => {
                              open(c);
                            }}
                          >
                            {t("containers.tabs.overview")}
                          </DropdownMenuItem>
                          <DropdownMenuItem
                            onClick={() => {
                              open(c, "logs");
                            }}
                          >
                            {t("containers.tabs.logs")}
                          </DropdownMenuItem>
                          <DropdownMenuItem
                            onClick={() => {
                              open(c, "inspect");
                            }}
                          >
                            Inspect
                          </DropdownMenuItem>
                        </DropdownMenuGroup>
                        <DropdownMenuSeparator />
                        {c.system ? (
                          <DropdownMenuItem
                            onClick={() => {
                              void run("restart", [c]);
                            }}
                          >
                            {t("containers.actions.restart")}
                          </DropdownMenuItem>
                        ) : c.state === "paused" ? (
                          <>
                            <DropdownMenuItem
                              onClick={() => {
                                void run("unpause", [c]);
                              }}
                            >
                              {t("containers.actions.unpause")}
                            </DropdownMenuItem>
                            <DropdownMenuItem
                              onClick={() => {
                                void run("stop", [c]);
                              }}
                            >
                              {t("containers.actions.stop")}
                            </DropdownMenuItem>
                          </>
                        ) : isLive(c) ? (
                          <>
                            <DropdownMenuItem
                              onClick={() => {
                                void run("restart", [c]);
                              }}
                            >
                              {t("containers.actions.restart")}
                            </DropdownMenuItem>
                            {c.state === "running" && (
                              <DropdownMenuItem
                                onClick={() => {
                                  void run("pause", [c]);
                                }}
                              >
                                {t("containers.actions.pause")}
                              </DropdownMenuItem>
                            )}
                            <DropdownMenuItem
                              onClick={() => {
                                void run("stop", [c]);
                              }}
                            >
                              {t("containers.actions.stop")}
                            </DropdownMenuItem>
                            <DropdownMenuItem
                              onClick={() => {
                                void run("kill", [c]);
                              }}
                            >
                              {t("containers.actions.kill")}
                            </DropdownMenuItem>
                          </>
                        ) : (
                          <DropdownMenuItem
                            onClick={() => {
                              void run("start", [c]);
                            }}
                          >
                            {t("containers.actions.start")}
                          </DropdownMenuItem>
                        )}
                        {updateById.get(c.id) && (
                          <DropdownMenuItem
                            onClick={() => {
                              openUpdates(c.id);
                            }}
                          >
                            {t("updates.menu")}
                          </DropdownMenuItem>
                        )}
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          variant="destructive"
                          disabled={c.system}
                          onClick={() => {
                            askRemove([c]);
                          }}
                        >
                          {t("common.delete")}
                          {c.system && (
                            <span className="text-muted-foreground ml-auto text-xs">
                              {t("containers.system")}
                            </span>
                          )}
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </ListCard>
      {items.length > 0 && (
        <span className="text-muted-foreground text-xs">
          {t("containers.footer", {
            selected: selected.size,
            total: items.length,
            shown: filtered.length,
          })}
        </span>
      )}
      <ConfirmDialog
        open={removeOpen}
        onOpenChange={setRemoveOpen}
        title={
          removeTarget.length === 1
            ? t("containers.remove.titleOne", {
                name: removeTarget[0]?.name,
              })
            : t("containers.remove.titleMany", { count: removeTarget.length })
        }
        message={t("containers.remove.hint")}
        action={t("common.delete")}
        busy={busy}
        error={removeError}
        onConfirm={remove}
      >
        <label className="flex items-start gap-2 text-xs">
          <Checkbox
            checked={removeVolumes}
            onCheckedChange={(v) => {
              setRemoveVolumes(v === true);
            }}
            className="mt-0.5"
          />
          {t("containers.remove.volumes")}
        </label>
      </ConfirmDialog>
      <ContainerSheet
        id={sheetId}
        open={sheetOpen}
        onOpenChange={setSheetOpen}
        tab={sheetTab}
        history={sheetKey ? history.get(sheetKey) : undefined}
        stats={sheetKey ? stats.get(sheetKey) : undefined}
        onTab={setTab}
        onAction={(a, c) => run(a, [c])}
        onRecreate={(c) => openForm(c.id)}
      />
      <PruneDialog open={pruneOpen} onOpenChange={setPruneOpen} />
      <UpdatesDialog open={updatesOpen} onOpenChange={setUpdatesOpen} only={updatesOnly} />
      <ContainerFormSheet
        open={formOpen}
        onOpenChange={setFormOpen}
        replace={formReplace}
        image={formImage}
        onDone={formDone}
      />
    </>
  );
}

function StreamBadge({ at }: { at: number | undefined }) {
  const { t } = useTranslation();
  const [since] = useState(() => Date.now());
  const badge = streamBadge(at, since, useNow(1000));
  return (
    <span
      className="text-muted-foreground ml-auto flex items-center gap-1.5 text-xs"
      hidden={!badge}
    >
      <span
        className={cn([
          "size-1.5 rounded-full",
          badge === "live" ? "bg-success" : "bg-muted-foreground/40",
        ])}
      />
      {badge === "live" ? t("containers.live") : t("containers.connecting")}
    </span>
  );
}
