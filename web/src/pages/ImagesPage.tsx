import { TextButton } from "@/components/kit/text-button";
import { useIntervalFn } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { useRouter } from "@/lib/nav";
import { useState } from "react";
import { Badge } from "@/components/kit/badge";
import {
  CircleArrowUp,
  CircleCheck,
  Download,
  HardDrive,
  Lock,
  Server,
  Unlink,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { deleteImage, getDiskUsage, type ImageItem, type ImageUpdateItem } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import SegmentBar from "@/components/SegmentBar";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import PruneDialog from "@/components/containers/PruneDialog";
import PullDialog from "@/components/containers/PullDialog";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import {
  formatBytes,
  shortDuration,
  updatesQuery,
  useRuntimeEvents,
} from "@/components/containers/ctr";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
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
import { copyText, describeError, notifySuccess } from "@/composables/feedback";
import { queries } from "@/queries";
import { imageParts, shortImageId } from "@/components/containers/image";
import SearchInput from "@/components/SearchInput";

type Filter = "all" | "used" | "unused" | "dangling" | "updates";
type Props = Record<string, never>;
export default function ImagesPage(_props: Props) {
  const { t } = useTranslation();
  const router = useRouter();
  const qc = useQueryClient();
  useRuntimeEvents();
  const list = useQuery(queries.images());
  const disk = useQuery({
    queryKey: ["disk-usage"],
    queryFn: async () => (await getDiskUsage()).data.items,
  });
  const updates = useQuery(updatesQuery());
  const checks = (() => {
    const m = new Map<string, ImageUpdateItem>();
    for (const it of updates.data?.images ?? []) {
      if (!it.image_id) continue;
      const key = `${it.runtime}:${it.image_id}`;
      if (!m.has(key) || it.status === "update") m.set(key, it);
    }
    return m;
  })();
  function checkOf(i: ImageItem) {
    return checks.get(`${i.runtime}:${i.id}`);
  }
  const [now, setNow] = useState(() => Date.now());
  useIntervalFn(() => {
    setNow(Date.now());
  }, 60_000);
  const [q, setQ] = useState("");
  const [filter, setFilter] = useState<Filter>("all");
  const [pullOpen, setPullOpen] = useState(false);
  const [pullImage, setPullImage] = useState<string>();
  const [pullRuntime, setPullRuntime] = useState<string>();
  const [pruneOpen, setPruneOpen] = useState(false);
  const items = list.data ?? [];
  function matches(i: ImageItem, f: Filter) {
    if (f === "used") return i.containers.length > 0;
    if (f === "unused") return i.containers.length === 0;
    if (f === "dangling") return i.dangling;
    if (f === "updates") return checkOf(i)?.status === "update";
    return true;
  }
  const filterOptions = (["all", "used", "unused", "dangling", "updates"] as Filter[]).map((v) => ({
    value: v,
    label: t(`images.filter.${v}`),
    count: items.filter((i) => matches(i, v)).length,
  }));
  const filtered = (() => {
    const needle = q.trim().toLowerCase();
    return items.filter(
      (i) =>
        matches(i, filter) &&
        (!needle ||
          i.tags.some((tag) => tag.toLowerCase().includes(needle)) ||
          i.id.includes(needle)),
    );
  })();
  function parts(i: ImageItem) {
    return imageParts(
      i.tags[0] ?? "",
      i.containers.map((c) => c.image ?? ""),
    );
  }
  const suggestions = [
    ...new Set(items.filter((i) => !i.system && !i.local).flatMap((i) => i.tags)),
  ].slice(0, 3);
  const diskParts = (() => {
    const d = disk.data ?? [];
    const sum = (k: "images" | "build_cache" | "volumes" | "containers") =>
      d.reduce((a, x) => a + (x[k] ?? 0), 0);
    return [
      {
        key: "images",
        value: sum("images"),
        cls: "bg-primary",
      },
      {
        key: "build_cache",
        value: sum("build_cache"),
        cls: "bg-foreground/80",
      },
      {
        key: "volumes",
        value: sum("volumes"),
        cls: "bg-muted-foreground/40",
      },
      {
        key: "containers",
        value: sum("containers"),
        cls: "bg-input",
      },
    ];
  })();
  const fs = (() => {
    const seen = new Map<
      number,
      {
        total: number;
        roots: string[];
      }
    >();
    for (const d of disk.data ?? []) {
      if (!d.fs_total) continue;
      const e = seen.get(d.fs_total) ?? {
        total: d.fs_total,
        roots: [],
      };
      e.roots.push(d.root);
      seen.set(d.fs_total, e);
    }
    const list = [...seen.values()];
    return {
      total: list.reduce((a, e) => a + e.total, 0),
      roots: list.flatMap((e) => e.roots),
    };
  })();
  const diskUsed = diskParts.reduce((a, p) => a + p.value, 0);
  const diskBar = diskParts.map((p) => ({
    ...p,
    label: tx(`images.disk.${p.key}`),
    text: disk.data ? formatBytes(p.value) : undefined,
  }));
  function pull(i?: ImageItem, image?: string) {
    setPullImage(image ?? i?.tags[0]);
    setPullRuntime(i?.runtime);
    setPullOpen(true);
  }
  const [removeTarget, setRemoveTarget] = useState<ImageItem | null>(null);
  const [removeOpen, setRemoveOpen] = useState(false);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [removeError, setRemoveError] = useState("");
  function askRemove(i: ImageItem) {
    setRemoveTarget(i);
    setRemoveError("");
    setRemoveOpen(true);
  }
  async function remove() {
    const i = removeTarget;
    if (!i) return;
    setRemoveBusy(true);
    setRemoveError("");
    try {
      await deleteImage({
        path: {
          id: i.id,
        },
        query: {
          runtime: i.runtime,
          force: i.containers.length > 0,
        },
      });
      setRemoveOpen(false);
      notifySuccess(
        t("images.removed", {
          name: i.tags[0] ?? shortImageId(i.id),
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["images"],
      });
      void qc.invalidateQueries({
        queryKey: ["disk-usage"],
      });
    } catch (err) {
      setRemoveError(describeError(err));
    } finally {
      setRemoveBusy(false);
    }
  }
  return (
    <>
      <PageHeader title={t("images.title")} subtitle={t("images.subtitle")}>
        <Button
          variant="outline"
          onClick={() => {
            setPruneOpen(true);
          }}
        >
          <Unlink />
          {t("prune.button")}
        </Button>
        <Button
          onClick={() => {
            pull();
          }}
        >
          <Download />
          {t("images.pull.title")}
        </Button>
      </PageHeader>
      <FormSection
        title={t("images.disk.title")}
        description={
          disk.data
            ? fs.total
              ? t("images.disk.of", {
                  used: formatBytes(diskUsed),
                  total: formatBytes(fs.total),
                  roots: fs.roots.join(t("containers.and")),
                })
              : formatBytes(diskUsed)
            : undefined
        }
      >
        <SegmentBar parts={diskBar} legend={diskBar} total={fs.total || diskUsed} />
      </FormSection>
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput
          className="w-full sm:w-[280px]"
          value={q}
          onValueChange={setQ}
          placeholder={t("images.search")}
        />
        <SegmentedControl value={filter} onValueChange={setFilter} options={filterOptions} />
      </div>
      {list.isError && <ErrorAlert>{describeError(list.error)}</ErrorAlert>}
      <ListCard>
        <Table className="min-w-[900px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-4">{t("images.col.image")}</TableHead>
              <TableHead>ID</TableHead>
              <TableHead>{t("images.col.used")}</TableHead>
              <TableHead>{t("images.col.registry")}</TableHead>
              <TableHead className="text-right">{t("images.col.size")}</TableHead>
              <TableHead>{t("images.col.created")}</TableHead>
              <TableHead className="w-10" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              Array.from({ length: 5 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={7}>
                    <Skeleton className="h-7" />
                  </TableCell>
                </TableRow>
              ))
            ) : !filtered.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={7} className="p-0">
                  <EmptyRow>{items.length ? t("images.emptyFilter") : t("images.empty")}</EmptyRow>
                </TableCell>
              </TableRow>
            ) : (
              filtered.map((i) => (
                <TableRow key={`${i.runtime}:${i.id}`}>
                  <TableCell className="max-w-[380px] pl-4">
                    <span className="flex min-w-0 items-center gap-2 font-mono text-xs">
                      <RuntimeIcon
                        kind={i.runtime}
                        className="text-muted-foreground size-3.5 shrink-0"
                      />
                      {i.tags.length ? (
                        <span className="truncate">
                          <span className="text-muted-foreground">{parts(i).prefix}</span>
                          <span className="font-medium">{parts(i).name}</span>
                          {parts(i).version && (
                            <>
                              <span className="text-muted-foreground">:</span>
                              <span className="font-medium">{parts(i).version}</span>
                            </>
                          )}
                        </span>
                      ) : (
                        <span className="text-muted-foreground">{"<none>"}</span>
                      )}
                      {i.tags.length > 1 && (
                        <Tooltip>
                          <TooltipTrigger
                            render={
                              <span className="text-muted-foreground shrink-0 cursor-default font-sans text-xs" />
                            }
                          >
                            +{i.tags.length - 1}
                          </TooltipTrigger>
                          <TooltipContent className="flex flex-col font-mono text-xs">
                            {i.tags.slice(1).map((tag) => (
                              <span key={tag}>{tag}</span>
                            ))}
                          </TooltipContent>
                        </Tooltip>
                      )}
                    </span>
                  </TableCell>
                  <TableCell className="text-muted-foreground font-mono text-xs">
                    {shortImageId(i.id)}
                  </TableCell>
                  <TableCell>
                    {i.containers.length ? (
                      <Tooltip>
                        <TooltipTrigger render={<span className="cursor-default text-xs" />}>
                          {t("containers.count", { count: i.containers.length })}
                        </TooltipTrigger>
                        <TooltipContent className="flex flex-col text-xs">
                          {i.containers.map((c) => (
                            <span key={c.id}>
                              {c.name}
                              {" · "}
                              {c.state}
                            </span>
                          ))}
                        </TooltipContent>
                      </Tooltip>
                    ) : (
                      <Badge variant="outline">
                        {i.dangling ? t("images.dangling") : t("images.unused")}
                      </Badge>
                    )}
                  </TableCell>
                  <TableCell>
                    <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                      {i.system ? (
                        <>
                          <Lock className="size-3.5" />
                          {t("containers.system")}
                        </>
                      ) : i.local ? (
                        <>
                          <HardDrive className="size-3.5" />
                          {t("images.local")}
                        </>
                      ) : checkOf(i)?.status === "update" ? (
                        <TextButton
                          title={t("images.pullNew")}
                          onClick={() => {
                            pull(i, checkOf(i)!.image);
                          }}
                          className="text-warning-fg gap-1.5"
                        >
                          <CircleArrowUp />
                          {t("images.newDigest")}
                        </TextButton>
                      ) : checkOf(i)?.status === "current" ? (
                        <>
                          <CircleCheck className="size-3.5" />
                          <span title={i.registry}>{t("images.current")}</span>
                        </>
                      ) : (
                        <>
                          <Server className="size-3.5" />
                          {i.registry}
                        </>
                      )}
                    </span>
                  </TableCell>
                  <TableCell className="text-right tabular-nums">{formatBytes(i.size)}</TableCell>
                  <TableCell className="text-muted-foreground whitespace-nowrap">
                    {shortDuration(i.created_at, now)}
                  </TableCell>
                  <TableCell className="pr-3">
                    <DropdownMenu>
                      <ActionsTrigger label={t("containers.menu")} />
                      <DropdownMenuContent align="end">
                        <DropdownMenuGroup>
                          <DropdownMenuLabel className="truncate font-mono text-xs font-normal">
                            {shortImageId(i.id)}
                          </DropdownMenuLabel>
                          {i.tags.length > 0 && !i.system && (
                            <DropdownMenuItem
                              onClick={() => {
                                void router.push({
                                  path: "/containers",
                                  query: {
                                    create: i.tags[0],
                                  },
                                });
                              }}
                            >
                              {t("containers.form.open")}
                            </DropdownMenuItem>
                          )}
                          {checkOf(i)?.status === "update" ? (
                            <DropdownMenuItem
                              onClick={() => {
                                pull(i, checkOf(i)!.image);
                              }}
                            >
                              {t("images.pullNew")}
                            </DropdownMenuItem>
                          ) : (
                            i.tags.length > 0 &&
                            !i.local && (
                              <DropdownMenuItem
                                onClick={() => {
                                  pull(i);
                                }}
                              >
                                {t("images.repull")}
                              </DropdownMenuItem>
                            )
                          )}
                          <DropdownMenuItem
                            onClick={() => {
                              void copyText(i.id);
                            }}
                          >
                            {t("images.copyId")}
                          </DropdownMenuItem>
                          {i.digests.length > 0 && (
                            <DropdownMenuItem
                              onClick={() => {
                                void copyText(i.digests[0]!);
                              }}
                            >
                              {t("images.copyDigest")}
                            </DropdownMenuItem>
                          )}
                        </DropdownMenuGroup>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          variant="destructive"
                          disabled={i.system}
                          onClick={() => {
                            askRemove(i);
                          }}
                        >
                          {t("common.delete")}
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
      <ConfirmDialog
        open={removeOpen}
        onOpenChange={setRemoveOpen}
        title={t("images.removeTitle", {
          name: removeTarget?.tags[0] ?? shortImageId(removeTarget?.id ?? ""),
        })}
        message={
          removeTarget?.containers.length
            ? t("images.removeUsed", {
                names: removeTarget.containers.map((c) => c.name).join(", "),
              })
            : t("images.removeHint")
        }
        busy={removeBusy}
        error={removeError}
        onConfirm={remove}
      />
      <PullDialog
        open={pullOpen}
        onOpenChange={setPullOpen}
        image={pullImage}
        runtime={pullRuntime}
        suggestions={suggestions}
      />
      <PruneDialog open={pruneOpen} onOpenChange={setPruneOpen} />
    </>
  );
}
