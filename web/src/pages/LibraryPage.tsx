import { Tile } from "@/components/kit/tile";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState, Fragment } from "react";
import { Dynamic } from "@/lib/dynamic";
import { tx } from "@/i18n";
import {
  ArrowUpCircle,
  Database,
  ExternalLink,
  FileText,
  FileUp,
  GitFork,
  MemoryStick,
  Search,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { listLibraryCatalogs, type LibraryApp } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import StatusBadge from "@/components/StatusBadge";
import StatusDot from "@/components/StatusDot";
import CatalogsSheet from "@/components/library/CatalogsSheet";
import ImportSheet from "@/components/library/ImportSheet";
import InstallSheet from "@/components/library/InstallSheet";
import InstalledSheet from "@/components/library/InstalledSheet";
import { appIcon, formatMemory, installTone } from "@/components/library/library";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { formatRelative } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { queries } from "@/queries";
import SearchInput from "@/components/SearchInput";

type Tab = "catalog" | "installed";
type Props = Record<string, never>;
export default function LibraryPage(_props: Props) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const apps = useQuery(queries.libraryApps());
  const installs = useQuery(queries.libraryInstalls());
  const catalogs = useQuery({
    queryKey: ["library-catalogs"],
    queryFn: async () => (await listLibraryCatalogs()).data.items,
  });
  const installed = installs.data ?? [];
  const gitCatalogs = (catalogs.data ?? []).filter((c) => c.kind === "git");
  const updates = installed.filter((i) => i.latest).length;
  const tab: Tab = route.hash === "#installed" ? "installed" : "catalog";
  const setTab = (v: string) =>
    router.replace({
      query: {},
      hash: `#${v}`,
    });
  const [q, setQ] = useState("");
  const [category, setCategory] = useState("all");
  const categories = (() => {
    const used = new Set((apps.data?.items ?? []).map((a) => a.manifest.category));
    return ["all", ...(apps.data?.categories ?? []).filter((c) => used.has(c))];
  })();
  const filtered = (() => {
    const needle = q.trim().toLowerCase();
    return (apps.data?.items ?? []).filter(
      (a) =>
        (category === "all" || a.manifest.category === category) &&
        (!needle ||
          `${a.manifest.name} ${a.manifest.description} ${a.manifest.slug}`
            .toLowerCase()
            .includes(needle)),
    );
  })();
  const appKey = (a: LibraryApp) => `${a.catalog}/${a.manifest.slug}`;
  const selectedApp = (() => {
    const k = typeof route.query.app === "string" ? route.query.app : "";
    return (apps.data?.items ?? []).find((a) => appKey(a) === k) ?? null;
  })();
  const installOpen = !!selectedApp;
  const setInstallOpen = (v: boolean) => {
    if (!v) void router.patch({ app: undefined });
  };
  function openApp(a: LibraryApp) {
    void router.patch({ app: appKey(a) });
  }
  const selectedInstall = typeof route.query.i === "string" ? route.query.i : null;
  const installedOpen = !!selectedInstall;
  const setInstalledOpen = (v: boolean) => {
    if (!v) void router.patch({ i: undefined });
  };
  function openInstall(id: string) {
    void router.replace({
      query: {
        i: id,
      },
      hash: "#installed",
    });
  }
  const [catalogsOpen, setCatalogsOpen] = useState(false);
  const [importOpen, setImportOpen] = useState(false);
  const [editSlug, setEditSlug] = useState<string | null>(null);
  function startImport() {
    setEditSlug(null);
    setImportOpen(true);
  }
  function editLocal(slug: string) {
    setInstallOpen(false);
    setEditSlug(slug);
    setImportOpen(true);
  }
  function onSaved(slug: string) {
    void router.replace({
      query: {
        app: `local/${slug}`,
      },
      hash: "#catalog",
    });
  }
  return (
    <>
      <PageHeader title={t("library.title")} subtitle={t("library.subtitle")}>
        <Button
          variant="outline"
          onClick={() => {
            setCatalogsOpen(true);
          }}
        >
          <GitFork />
          {t("library.catalogs.button")}
          {gitCatalogs.length > 0 && (
            <Badge variant="secondary" className="ml-0.5">
              {gitCatalogs.length}
            </Badge>
          )}
        </Button>
        <Button variant="outline" onClick={startImport}>
          <FileUp />
          {t("library.import.button")}
        </Button>
      </PageHeader>
      <Tabs value={tab} onValueChange={setTab} className="gap-5">
        <TabsList variant="line">
          <TabsTrigger value="catalog">
            {t("library.tabs.catalog")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {apps.data?.items.length ?? ""}
            </span>
          </TabsTrigger>
          <TabsTrigger value="installed">
            {t("library.tabs.installed")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {installed.length || ""}
            </span>
            {updates > 0 && (
              <span className="text-info text-xs">
                {t("library.updatesCount", { count: updates })}
              </span>
            )}
          </TabsTrigger>
        </TabsList>
        <TabsContent value="catalog" className="flex flex-col gap-5">
          <div className="flex flex-wrap items-center gap-2">
            <SearchInput
              className="w-[280px] max-w-full"
              value={q}
              onValueChange={setQ}
              placeholder={t("library.search")}
            />
            <Select value={category} onValueChange={setCategory}>
              <SelectTrigger aria-label={t("library.all")} className="min-w-[160px]">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {categories.map((c) => (
                  <SelectItem key={c} value={c}>
                    {c === "all"
                      ? t("library.all")
                      : tx(`library.categories.${c}`, { defaultValue: c })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          {apps.isError ? (
            <ErrorAlert>{describeError(apps.error)}</ErrorAlert>
          ) : apps.isPending ? (
            <div className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,280px),1fr))] gap-4">
              {Array.from({ length: 9 }, (_, i) => i + 1).map((i) => (
                <Skeleton key={i} className="h-[150px] rounded-lg" />
              ))}
            </div>
          ) : !filtered.length ? (
            <Empty className="border">
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <Search />
                </EmptyMedia>
                <EmptyTitle>{t("library.empty")}</EmptyTitle>
                <EmptyDescription>{t("library.emptyHint")}</EmptyDescription>
              </EmptyHeader>
            </Empty>
          ) : (
            <div className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,280px),1fr))] gap-4">
              {filtered.map((a) => (
                <Tile
                  key={appKey(a)}
                  className="hover:border-input cursor-pointer gap-3 p-5 text-left transition-colors"
                  render={
                    <button
                      type="button"
                      onClick={() => {
                        openApp(a);
                      }}
                    />
                  }
                >
                  <div className="flex items-start gap-3">
                    <div className="bg-muted/50 flex size-10 shrink-0 items-center justify-center rounded-lg border">
                      <Dynamic is={appIcon(a.manifest.icon)} className="size-5" />
                    </div>
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="truncate font-semibold">{a.manifest.name}</span>
                      <span className="text-muted-foreground truncate text-xs">
                        {tx(`library.categories.${a.manifest.category}`, {
                          defaultValue: a.manifest.category,
                        })}
                        {" · "}
                        {a.manifest.version}
                      </span>
                    </div>
                    {a.installed && (
                      <StatusBadge tone="ok">{t("library.installedBadge")}</StatusBadge>
                    )}
                  </div>
                  <p className="text-muted-foreground line-clamp-3 flex-1 text-sm leading-normal">
                    {a.manifest.description}
                  </p>
                  <div className="text-foreground/80 flex flex-wrap gap-1.5 text-xs">
                    {!!a.manifest.requirements.memory && (
                      <Badge variant="secondary" className="gap-1">
                        <MemoryStick className="size-3" />
                        {formatMemory(a.manifest.requirements.memory)}
                      </Badge>
                    )}
                    {a.manifest.needs?.includes("postgres") && (
                      <Badge variant="secondary" className="gap-1">
                        <Database className="size-3" />
                        postgres
                      </Badge>
                    )}
                    {a.manifest.web_logs && (
                      <Badge variant="secondary" className="gap-1">
                        <FileText className="size-3" />
                        {t("library.webLogs")}
                      </Badge>
                    )}
                    {a.manifest.web?.websocket && <Badge variant="secondary">WebSocket</Badge>}
                    {a.catalog !== "builtin" && <Badge variant="secondary">{a.catalog_name}</Badge>}
                  </div>
                </Tile>
              ))}
            </div>
          )}
          <span className="text-muted-foreground text-xs">
            {t("library.footer", { count: apps.data?.items.length ?? 0 })}
            {gitCatalogs.map((c) => (
              <Fragment key={c.id}>
                {" · "}
                {c.name}
                {": "}
                {c.error ? (
                  <span className="text-destructive-fg">{t("library.catalogs.error")}</span>
                ) : c.synced_at ? (
                  t("library.catalogs.verified", {
                    when: formatRelative(c.synced_at),
                  })
                ) : (
                  t("library.catalogs.never")
                )}
              </Fragment>
            ))}
          </span>
        </TabsContent>
        <TabsContent value="installed">
          {installs.isError ? (
            <ErrorAlert>{describeError(installs.error)}</ErrorAlert>
          ) : (
            <ListCard>
              <Table className="min-w-[760px]">
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="pl-4">{t("library.installed.app")}</TableHead>
                    <TableHead>{t("library.installed.address")}</TableHead>
                    <TableHead>{t("library.installed.version")}</TableHead>
                    <TableHead>{t("library.installed.resources")}</TableHead>
                    <TableHead className="pr-4 text-right">
                      {t("library.installed.updated")}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {installs.isPending ? (
                    Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                      <TableRow key={i}>
                        <TableCell colSpan={5} className="px-4">
                          <Skeleton className="h-9" />
                        </TableCell>
                      </TableRow>
                    ))
                  ) : !installed.length ? (
                    <TableRow className="hover:bg-transparent">
                      <TableCell colSpan={5} className="p-0">
                        <EmptyRow>
                          {t("library.installed.empty")}
                          {". "}
                          {t("library.installed.emptyHint")}
                        </EmptyRow>
                      </TableCell>
                    </TableRow>
                  ) : (
                    installed.map((i) => (
                      <TableRow
                        key={i.id}
                        onActivate={() => {
                          openInstall(i.id);
                        }}
                        className="cursor-pointer"
                      >
                        <TableCell className="pl-4">
                          <div className="flex items-center gap-3">
                            <div className="bg-muted/50 flex size-8 shrink-0 items-center justify-center rounded-lg border">
                              <Dynamic is={appIcon(i.icon)} className="size-4" />
                            </div>
                            <div className="flex min-w-0 flex-col gap-0.5">
                              <span className="flex items-center gap-2 font-medium">
                                <StatusDot tone={installTone(i)} />
                                {i.name}
                              </span>
                              <span className="text-muted-foreground text-xs">
                                {i.app_name}
                                {" · "}
                                {t(`library.status.${i.status}`)}
                              </span>
                            </div>
                          </div>
                        </TableCell>
                        <TableCell>
                          {i.status === "installed" ? (
                            <a
                              href={i.url + (i.path ?? "")}
                              target="_blank"
                              rel="noopener"
                              onClick={(e) => {
                                e.stopPropagation();
                              }}
                              className="inline-flex items-center gap-1 font-mono text-xs hover:underline"
                            >
                              {i.domain || `127.0.0.1:${i.port}`}
                              <ExternalLink className="size-3" />
                            </a>
                          ) : (
                            <span className="text-muted-foreground font-mono text-xs">
                              {i.domain || `127.0.0.1:${i.port}`}
                            </span>
                          )}
                        </TableCell>
                        <TableCell>
                          <span className="font-mono text-xs">{i.version}</span>
                          {i.latest && (
                            <Badge variant="info" className="ml-2 gap-1">
                              <ArrowUpCircle className="size-3" />
                              {i.latest}
                            </Badge>
                          )}
                        </TableCell>
                        <TableCell className="text-muted-foreground text-xs">
                          {[
                            i.runtime,
                            i.pg_database && `pg ${i.pg_database}`,
                            i.backup_set && t("library.installed.backup"),
                          ]
                            .filter(Boolean)
                            .join(" · ")}
                        </TableCell>
                        <TableCell className="text-muted-foreground pr-4 text-right text-xs whitespace-nowrap">
                          {formatRelative(i.updated_at)}
                        </TableCell>
                      </TableRow>
                    ))
                  )}
                </TableBody>
              </Table>
            </ListCard>
          )}
        </TabsContent>
      </Tabs>
      <InstallSheet
        open={installOpen}
        onOpenChange={setInstallOpen}
        app={selectedApp}
        onInstalled={() => {
          void setTab("installed");
        }}
        onEdit={editLocal}
      />
      <InstalledSheet id={selectedInstall} open={installedOpen} onOpenChange={setInstalledOpen} />
      <CatalogsSheet open={catalogsOpen} onOpenChange={setCatalogsOpen} />
      <ImportSheet
        open={importOpen}
        onOpenChange={setImportOpen}
        slug={editSlug}
        categories={apps.data?.categories ?? []}
        onSaved={onSaved}
      />
    </>
  );
}
