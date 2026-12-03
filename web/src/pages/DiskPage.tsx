import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { RouterLink, useRoute, useRouter } from "@/lib/nav";
import { useRef, useState, Fragment } from "react";
import { cn } from "@/lib/utils";
import { ChevronRight, Eraser, FolderOpen, RefreshCw } from "lucide-react";
import { queries } from "@/queries";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { listDiskDirs, type DiskPart } from "@/api/gen";
import CleanupDialog from "@/components/disk/CleanupDialog";
import FilesystemList from "@/components/disk/FilesystemList";
import { alertsQuery, diskThreshold } from "@/components/alerts/alerts";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import SegmentBar from "@/components/SegmentBar";
import PageHeader from "@/components/PageHeader";
import { formatBytes } from "@/components/containers/ctr";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { describeError } from "@/composables/feedback";
import { tx } from "@/i18n";
import { RowButton } from "@/components/kit/row-button";

type PartKey = DiskPart["key"];
type Props = Record<string, never>;
export default function DiskPage(_props: Props) {
  const partTone: Record<PartKey, string> = {
    images: "bg-primary",
    volumes: "bg-info",
    build_cache: "bg-warning",
    containers: "bg-foreground/90",
    container_logs: "bg-muted-foreground/40",
    web_logs: "bg-muted-foreground/40",
    journal: "bg-muted-foreground/40",
    var_log: "bg-muted-foreground/40",
    backups: "bg-success",
    recordings: "bg-input",
    trash: "bg-input",
    panel: "bg-foreground/80",
    apt_cache: "bg-input",
  };
  const partLinks: Partial<Record<PartKey, string>> = {
    images: "/images",
    volumes: "/volumes",
    build_cache: "/images",
    containers: "/containers",
    backups: "/backups",
    recordings: "/terminal",
  };
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const overview = useQuery(queries.disk());
  const alerts = useQuery(alertsQuery());
  const [dirPath, setDirPath] = useState(
    typeof route.query.path === "string" && route.query.path.startsWith("/")
      ? route.query.path
      : "/",
  );
  const dirsBox = useRef<HTMLDivElement>(null);
  function openDir(p: string) {
    if (p === dirPath) return;
    setDirPath(p);
    void router.patch({ path: p === "/" ? undefined : p });
  }
  const dirs = useQuery({
    queryKey: ["disk-dirs", dirPath],
    queryFn: async () =>
      (
        await listDiskDirs({
          query: {
            path: dirPath,
          },
        })
      ).data,
    refetchOnWindowFocus: false,
    staleTime: 60_000,
  });
  const crumbs = (() => {
    const segs = dirPath.split("/").filter(Boolean);
    return [
      {
        name: "/",
        path: "/",
      },
      ...segs.map((s, i) => ({
        name: s,
        path: "/" + segs.slice(0, i + 1).join("/"),
      })),
    ];
  })();
  const dirMax = Math.max(1, ...(dirs.data?.entries ?? []).map((e) => e.size));
  const parts = [
    ...(overview.data?.parts ?? [])
      .filter((p) => p.size > 0 || p.error)
      .map((p) => ({
        id: p.key,
        label: t(`disk.parts.${p.key}`),
        path: p.path,
        size: p.size,
        bound: p.partial ? "≥ " : "",
        error: p.error,
        tone: partTone[p.key],
        link: partLinks[p.key],
      })),
    ...(overview.data?.filesystems ?? [])
      .filter((f) => !f.stale && f.uncounted > 0)
      .map((f) => ({
        id: `uncounted:${f.mount}`,
        label: t("disk.uncounted"),
        path: f.mount,
        size: f.uncounted,
        bound: f.uncounted_max ? "≤ " : "",
        error: undefined,
        tone: "bg-muted-foreground/20",
        link: undefined,
      })),
  ].sort((a, b) => b.size - a.size);
  const partsTotal = parts.reduce((n, p) => n + p.size, 0);
  const partSegments = parts
    .filter((p) => p.size / partsTotal > 0.005)
    .map((p) => ({
      key: p.id,
      value: p.size,
      cls: p.tone,
      label: p.path && p.id.startsWith("uncounted:") ? `${p.label} ${p.path}` : p.label,
      text: formatBytes(p.size),
    }));
  const filesystems = (overview.data?.filesystems ?? []).map((f) => ({
    ...f,
    parts: f.parts.map((k) => tx(`disk.parts.${k}`)),
  }));
  function refresh() {
    for (const k of ["disk", "disk-dirs", "cleanup-preview"])
      void qc.invalidateQueries({
        queryKey: [k],
      });
  }
  const [cleanupOpen, setCleanupOpen] = useState(false);
  return (
    <>
      <div className="flex flex-col gap-6">
        <PageHeader title={t("disk.title")} subtitle={t("disk.subtitle")}>
          <Button variant="outline" disabled={overview.isFetching} onClick={refresh}>
            <RefreshCw className={cn(overview.isFetching && "animate-spin")} /> {t("disk.rescan")}
          </Button>
          <Button
            onClick={() => {
              setCleanupOpen(true);
            }}
          >
            <Eraser />
            {t("disk.cleanupOpen")}
          </Button>
        </PageHeader>
        {overview.isError ? <ErrorAlert>{describeError(overview.error)}</ErrorAlert> : null}
        <FilesystemList
          items={filesystems}
          limit={diskThreshold(alerts.data?.rules)}
          loading={overview.isPending}
          onOpen={(mount) => {
            openDir(mount);
            dirsBox.current?.scrollIntoView({ block: "nearest", behavior: "smooth" });
          }}
        />
        <div className="grid gap-6 xl:grid-cols-2 xl:gap-y-2">
          <ListCard subgrid title={t("disk.whatTitle")} description={t("disk.whatHint")}>
            <div className="flex flex-col gap-4 p-4 pb-0.5">
              {overview.isPending ? (
                <div className="flex flex-col gap-3 pb-3.5">
                  <Skeleton className="h-2" />
                  {Array.from({ length: 6 }, (_, i) => i + 1).map((i) => (
                    <Skeleton key={i} className="h-6" />
                  ))}
                </div>
              ) : (
                <>
                  {partsTotal ? <SegmentBar parts={partSegments} /> : null}
                  <div className="flex flex-col">
                    {parts.map((p) => (
                      <div
                        key={p.id}
                        data-slot="disk-part"
                        className="border-accent flex h-11 items-center gap-2.5 border-b text-xs last:border-0"
                      >
                        <span className={cn(["size-2 shrink-0 rounded-full", p.tone])} />
                        <span className="min-w-0 flex-1 truncate">
                          {p.label}{" "}
                          {p.path ? (
                            <span className="text-muted-foreground ml-1 font-mono text-xs">
                              {p.path}
                            </span>
                          ) : null}
                        </span>
                        {p.error ? (
                          <span title={p.error} className="text-destructive-fg truncate text-xs">
                            {t("disk.partError")}
                          </span>
                        ) : null}
                        <span className="shrink-0 tabular-nums">
                          {p.bound}
                          {formatBytes(p.size)}
                        </span>
                        <span className="text-muted-foreground w-10 shrink-0 text-right text-xs tabular-nums">
                          {partsTotal ? Math.round((p.size / partsTotal) * 100) : 0}%
                        </span>
                        <span className="flex w-8 shrink-0 justify-end">
                          {p.path ? (
                            <Button
                              variant="ghost"
                              size="icon"
                              title={t("disk.openDir")}
                              onClick={() => {
                                if (p.path) openDir(p.path);
                              }}
                            >
                              <FolderOpen />
                            </Button>
                          ) : p.link ? (
                            <Button
                              variant="ghost"
                              size="icon"
                              render={<RouterLink to={p.link} title={t("disk.openPage")} />}
                              nativeButton={false}
                            >
                              <ChevronRight />
                            </Button>
                          ) : null}
                        </span>
                      </div>
                    ))}
                  </div>
                </>
              )}
            </div>
          </ListCard>
          <ListCard
            subgrid
            title={t("disk.dirsTitle")}
            description={t("disk.dirsHint")}
            action={
              <Button
                variant="outline"
                render={
                  <RouterLink
                    to={{
                      path: "/files",
                      query: {
                        path: dirPath,
                      },
                    }}
                  />
                }
                nativeButton={false}
              >
                <FolderOpen />
                {t("disk.inFiles")}
              </Button>
            }
          >
            <div ref={dirsBox} className="flex scroll-mt-4 flex-col gap-3 p-4">
              <div className="flex flex-wrap items-center gap-0.5 font-mono text-xs">
                {crumbs.map((c, i) => (
                  <Fragment key={c.path}>
                    {i > 1 ? <ChevronRight className="text-muted-foreground size-3" /> : null}
                    <TextButton
                      onClick={() => {
                        openDir(c.path);
                      }}
                      className={cn(
                        i === crumbs.length - 1 ? "text-foreground" : "text-muted-foreground",
                      )}
                    >
                      {c.name}
                    </TextButton>
                  </Fragment>
                ))}
                {dirs.data ? (
                  <span className="text-muted-foreground ml-auto font-sans text-xs tabular-nums">
                    {dirs.data.partial ? "≥ " : ""}
                    {formatBytes(dirs.data.size)}
                  </span>
                ) : null}
              </div>
              {dirs.isFetching && !dirs.data ? (
                <div className="text-muted-foreground flex items-center gap-2 py-8 text-sm">
                  <Spinner />
                  {t("disk.scanning")}
                </div>
              ) : dirs.isError ? (
                <ErrorAlert className="my-4">{describeError(dirs.error)}</ErrorAlert>
              ) : dirs.data ? (
                <div
                  className={cn([
                    "flex max-h-[460px] flex-col overflow-y-auto",
                    dirs.isFetching && "opacity-60",
                  ])}
                >
                  {!dirs.data.entries.length ? <EmptyRow>{t("disk.emptyDir")}</EmptyRow> : null}
                  {dirs.data.entries.map((e) => (
                    <RowButton
                      key={e.path}
                      nativeButton={e.dir}
                      render={e.dir ? undefined : <div />}
                      disabled={!e.dir}
                      onClick={() => {
                        openDir(e.path);
                      }}
                      className={cn([
                        "border-accent grid grid-cols-[minmax(0,1fr)_90px_80px] items-center gap-3 border-b py-1.5 text-xs last:border-0",
                        e.dir && "hover:bg-muted/50",
                      ])}
                    >
                      <span
                        className={cn([
                          "truncate font-mono text-xs",
                          !e.dir && "text-muted-foreground",
                        ])}
                      >
                        {e.name}
                        {e.dir ? "/" : ""}
                      </span>
                      {e.mount && e.fs_used ? (
                        <span data-slot="mount-point" className="col-span-2 flex justify-end gap-3">
                          <span className="text-muted-foreground truncate">
                            {t("disk.wholeFilesystem")}
                          </span>
                          <span className="w-20 shrink-0 text-right tabular-nums">
                            {formatBytes(e.fs_used)}
                          </span>
                        </span>
                      ) : e.mount ? (
                        <span
                          data-slot="mount-point"
                          className="text-muted-foreground col-span-2 truncate text-right"
                        >
                          {e.fs && e.fs !== e.path
                            ? t("disk.partOf", { fs: e.fs })
                            : t("disk.mountPoint")}
                        </span>
                      ) : (
                        <>
                          <span className="bg-muted h-1.5 overflow-hidden rounded-full">
                            <span
                              className="bg-primary block h-full rounded-full"
                              style={{ width: `${(e.size / dirMax) * 100}%` }}
                            />
                          </span>
                          <span className="text-right tabular-nums">
                            {e.partial ? "≥ " : ""}
                            {formatBytes(e.size)}
                          </span>
                        </>
                      )}
                    </RowButton>
                  ))}
                  {dirs.data.other ? (
                    <span className="text-muted-foreground pt-2 text-xs">
                      {t("disk.otherEntries", {
                        size: formatBytes(dirs.data.other),
                      })}
                    </span>
                  ) : null}
                  {dirs.data.partial ? (
                    <span className="text-warning-fg pt-2 text-xs">{t("disk.partialScan")}</span>
                  ) : null}
                </div>
              ) : null}
            </div>
          </ListCard>
        </div>
      </div>
      <CleanupDialog open={cleanupOpen} onOpenChange={setCleanupOpen} onCleaned={refresh} />
    </>
  );
}
