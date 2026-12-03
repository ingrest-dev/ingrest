import { useTranslation } from "react-i18next";
import { RouterLink, useRoute, useRouter } from "@/lib/nav";
import { useEffect, useEffectEvent, useState } from "react";
import { Dynamic } from "@/lib/dynamic";
import { deployRuntimes } from "@/components/containers/ctr";
import {
  FolderTree,
  GitBranch,
  GitPullRequest,
  Package,
  Plus,
  Tag,
  TrainFront,
  Webhook,
} from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { convertGitHubApp, type App } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import StatusBadge from "@/components/StatusBadge";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import AppSheet from "@/components/deploy/AppSheet";
import ProviderIcon from "@/components/deploy/ProviderIcon";
import { appTones, isPrebuilt, originLabel, useAppEvents, useApps } from "@/components/deploy/app";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatRelative } from "@/composables/datetime";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { useNewQuery } from "@/composables/newQuery";
import { useCurrentNode } from "@/composables/node";
import SearchInput from "@/components/SearchInput";
import SkeletonRows from "@/components/SkeletonRows";

type Filter = "all" | "live" | "failed" | "other";
type Props = Record<string, never>;
export default function DeployPage(_props: Props) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const qc = useQueryClient();
  const convertApp = useEffectEvent(() => {
    void (async () => {
      const state = route.query.github_state;
      const code = route.query.code;
      if (typeof state !== "string" || typeof code !== "string") return;
      router.patch({ github_state: undefined, code: undefined, state: undefined });
      try {
        const { data } = await withSudo(() =>
          convertGitHubApp({
            body: {
              code,
              state,
            },
          }),
        );
        await qc.invalidateQueries({
          queryKey: ["github-app"],
        });
        if (data.install_url) location.assign(data.install_url);
        else
          notifySuccess(
            t("deploy.github.created", {
              name: data.name ?? "",
            }),
          );
      } catch (err) {
        notifyError(err);
      }
    })();
  });
  useEffect(() => {
    convertApp();
  }, []);
  useAppEvents();
  const list = useApps();
  const node = useCurrentNode();
  const runtimes = deployRuntimes(node.data?.runtimes);
  const all = list.data?.items ?? [];
  const items = all.filter((a) => !a.parent_id);
  const previewsOf = (id: string) =>
    all
      .filter((a) => a.parent_id === id)
      .sort((a, b) => (b.preview?.number ?? 0) - (a.preview?.number ?? 0));
  const [q, setQ] = useState("");
  const [filter, setFilter] = useState<Filter>("all");
  const counts = {
    live: items.filter((a) => a.status === "live").length,
    failed: items.filter((a) => a.status === "failed").length,
  };
  const filters = [
    {
      value: "all" as Filter,
      label: t("deploy.filters.all"),
      count: items.length,
    },
    {
      value: "live" as Filter,
      label: t("deploy.status.live"),
      count: counts.live,
    },
    {
      value: "failed" as Filter,
      label: t("deploy.status.failed"),
      count: counts.failed,
    },
    {
      value: "other" as Filter,
      label: t("deploy.filters.other"),
      count: items.length - counts.live - counts.failed,
    },
  ];
  const rows = (() => {
    const needle = q.trim().toLowerCase();
    return items.filter((a) => {
      if (filter === "live" && a.status !== "live") return false;
      if (filter === "failed" && a.status !== "failed") return false;
      if (filter === "other" && ["live", "failed"].includes(a.status)) return false;
      return (
        !needle ||
        [a.name, originLabel(a.spec), a.spec.run.domain ?? "", a.spec.source.branch].some((x) =>
          (x ?? "").toLowerCase().includes(needle),
        )
      );
    });
  })();
  const legacyApp = useEffectEvent(() => {
    if (typeof route.query.app === "string")
      void router.replace({
        path: `/deploy/${route.query.app}`,
        hash: route.hash,
      });
  });
  useEffect(() => {
    legacyApp();
  }, []);
  function open(id: string, tab?: string) {
    router.push({
      path: `/deploy/${id}`,
      hash: tab ? `#${tab}` : "",
    });
  }
  const [sheetOpen, setSheetOpen] = useState(false);
  const [sheetKey, setSheetKey] = useState(0);
  function openNew() {
    setSheetKey((k) => k + 1);
    setSheetOpen(true);
  }
  function created(id: string) {
    open(id, "log");
  }
  function builderLabel(a: App) {
    const b = a.spec.build;
    if (b.builder === "image") return t("deploy.form.builderImage");
    if (b.builder === "static") return `Static · ${(b.image ?? "").split(":")[0].split("/").pop()}`;
    if (b.builder === "compose") return "Compose";
    return b.builder === "railpack" ? "Railpack" : "Dockerfile";
  }
  function lastActivity(a: App) {
    return a.latest?.created_at ?? a.updated_at;
  }
  useNewQuery(() => openNew());
  return (
    <>
      <PageHeader title={t("deploy.title")} subtitle={t("deploy.subtitle")}>
        <Button disabled={list.isPending} onClick={openNew}>
          <Plus />
          {t("deploy.new")}
        </Button>
      </PageHeader>
      {list.isError && <ErrorAlert>{list.error?.message}</ErrorAlert>}
      {items.length > 0 && (
        <div className="flex flex-wrap items-center gap-3">
          <SearchInput
            className="w-full sm:w-72"
            value={q}
            onValueChange={setQ}
            placeholder={t("deploy.search")}
          />
          <SegmentedControl value={filter} onValueChange={setFilter} options={filters} />
        </div>
      )}
      <ListCard>
        {list.isPending ? (
          <SkeletonRows className="p-4" />
        ) : !items.length ? (
          <EmptyRow>{t("deploy.emptyHint")}</EmptyRow>
        ) : (
          <div className="overflow-x-auto">
            <Table className="min-w-[900px]">
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="pl-4">{t("deploy.cols.app")}</TableHead>
                  <TableHead>{t("deploy.cols.status")}</TableHead>
                  <TableHead>{t("deploy.fact.branch")}</TableHead>
                  <TableHead>{t("deploy.fact.builder")}</TableHead>
                  <TableHead>{t("deploy.cols.domain")}</TableHead>
                  <TableHead className="pr-4">{t("deploy.cols.release")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((a) => (
                  <TableRow
                    key={a.id}
                    onActivate={() => {
                      open(a.id);
                    }}
                    className="cursor-pointer"
                  >
                    <TableCell className="pl-4">
                      <div className="flex min-w-0 items-center gap-3">
                        <span className="bg-muted flex size-8 shrink-0 items-center justify-center rounded-lg">
                          {isPrebuilt(a.spec) ? (
                            <Package className="size-4" />
                          ) : (
                            <ProviderIcon
                              provider={a.spec.source.provider ?? "git"}
                              className="size-4"
                            />
                          )}
                        </span>
                        <span className="flex min-w-0 flex-col">
                          <span className="flex items-center gap-2 text-sm font-medium">
                            <RouterLink
                              to={`/deploy/${a.id}`}
                              onClick={(e) => {
                                e.stopPropagation();
                              }}
                              className="truncate hover:underline"
                            >
                              {a.name}
                            </RouterLink>
                            {previewsOf(a.id).length > 0 && (
                              <Badge variant="secondary" className="gap-1">
                                <GitPullRequest className="size-3" />
                                {previewsOf(a.id).length}
                              </Badge>
                            )}
                          </span>
                          <span className="text-muted-foreground max-w-[280px] truncate font-mono text-xs">
                            {originLabel(a.spec)}
                          </span>
                        </span>
                      </div>
                    </TableCell>
                    <TableCell>
                      <span className="flex items-center gap-1.5 whitespace-nowrap">
                        <StatusBadge tone={appTones[a.status]}>
                          {t(`deploy.status.${a.status}`)}
                        </StatusBadge>
                        {a.paused && <Badge variant="secondary">{t("deploy.paused")}</Badge>}
                      </span>
                    </TableCell>
                    <TableCell>
                      <span className="flex max-w-[180px] items-center gap-1.5">
                        {isPrebuilt(a.spec) ? (
                          <>
                            <Webhook className="text-muted-foreground size-3.5 shrink-0" />
                            <span className="truncate text-xs">
                              {t(`deploy.triggerMode.${a.spec.source.trigger ?? "manual"}`)}
                            </span>
                          </>
                        ) : (
                          <>
                            <Dynamic
                              is={a.spec.source.trigger === "tag" ? Tag : GitBranch}
                              className="text-muted-foreground size-3.5 shrink-0"
                            />
                            <span className="truncate font-mono text-xs">
                              {a.spec.source.trigger === "tag"
                                ? t("deploy.tags", {
                                    p: a.spec.source.branch ?? "",
                                  })
                                : a.spec.source.branch}
                            </span>
                          </>
                        )}
                      </span>
                    </TableCell>
                    <TableCell className="whitespace-nowrap">
                      <span className="flex items-center gap-1.5">
                        {a.spec.build.builder === "static" ? (
                          <FolderTree className="text-muted-foreground size-3.5" />
                        ) : a.spec.build.builder === "image" ? (
                          <Package className="text-muted-foreground size-3.5" />
                        ) : a.spec.build.builder === "railpack" ? (
                          <TrainFront className="text-muted-foreground size-3.5" />
                        ) : (
                          <RuntimeIcon kind="docker" className="size-3.5" />
                        )}
                        {builderLabel(a)}
                      </span>
                    </TableCell>
                    <TableCell className="text-muted-foreground max-w-[220px] truncate">
                      {a.spec.run.domain || "—"}
                    </TableCell>
                    <TableCell className="text-muted-foreground pr-4 whitespace-nowrap">
                      {a.latest ? (
                        <>
                          <span className="text-foreground font-mono text-xs">#{a.latest.seq}</span>
                          {a.latest.commit && (
                            <span className="ml-1.5 font-mono text-xs">
                              {a.latest.commit.slice(0, 7)}
                            </span>
                          )}
                          {" · "}
                          {formatRelative(lastActivity(a))}
                        </>
                      ) : (
                        <>—</>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
                {!rows.length && (
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={6} className="p-0">
                      <EmptyRow>{t("shell.nothingFound")}</EmptyRow>
                    </TableCell>
                  </TableRow>
                )}
              </TableBody>
            </Table>
          </div>
        )}
      </ListCard>
      <AppSheet
        key={sheetKey}
        open={sheetOpen}
        onOpenChange={setSheetOpen}
        runtimes={runtimes}
        onCreated={created}
      />
    </>
  );
}
