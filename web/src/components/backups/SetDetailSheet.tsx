import { useTranslation } from "react-i18next";
import { useEffect, useRef, useState } from "react";
import { Dynamic } from "@/lib/dynamic";
import { useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";
import {
  ArrowLeft,
  CircleX,
  Download,
  History,
  Pause,
  Play,
  Settings2,
  ShieldCheck,
  Stethoscope,
  Trash2,
  TriangleAlert,
  Unplug,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getBackupSnapshotContents,
  listBackupSnapshots,
  runBackupSet,
  setBackupSetEnabled,
  type BackupDeviceState,
  type BackupItem,
  type BackupSet,
  type BackupSnapshot,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import JobLog from "@/components/JobLog";
import SegmentedControl from "@/components/SegmentedControl";
import { formatBytes } from "@/components/containers/ctr";
import { formatRun } from "@/components/cron/cron";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatServerTime, validLocalInput } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { cutShort, sourceIcons, storageNames } from "./backups";
import RunsView from "./RunsView";
import { downloadBackup } from "./download";
import { panelOnly, panelRestoreTo } from "./restore";
import { setSource } from "./restoreSource";
import RestoreView from "./RestoreView";
import SkeletonRows from "@/components/SkeletonRows";

type Props = {
  set: BackupSet;
  device?: BackupDeviceState;
} & {
  open: boolean;
  onOpenChange?: (value: boolean) => void;
  onEdit?: () => void;
  onDelete?: () => void;
};
export default function SetDetailSheet({
  set,
  device,
  open,
  onOpenChange,
  onEdit,
  onDelete,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [view, setView] = useState<"detail" | "runs" | "restore">("detail");
  const [restoreSnap, setRestoreSnap] = useState("");
  const [routing, setRouting] = useState("");
  const pending = useRef("");
  const clicks = useRef(0);
  const router = useRouter();
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) setView("detail");
  }
  const [storage, setStorage] = useState(set.repos[0]?.storage_id ?? "");
  const repoOptions = set.repos.map((r) => ({
    value: r.storage_id,
    label: r.storage_name,
  }));
  const repo = set.repos.find((r) => r.storage_id === storage);
  const [asOf, setAsOf] = useState("");
  const [draft, setDraft] = useState("");
  const at = repo?.history && asOf ? new Date(asOf).toISOString() : undefined;
  const scope = `${set.id}/${storage}/${at ?? ""}`;
  useEffect(() => {
    if (!open || view !== "detail" || !pending.current.startsWith(`${scope}/`)) {
      pending.current = "";
    }
  });
  useEffect(
    () => () => {
      pending.current = "";
    },
    [],
  );
  const snaps = useQuery({
    queryKey: ["backup-snapshots", set.id, storage, at, ...(device ? [device.connected] : [])],
    queryFn: async () =>
      (
        await listBackupSnapshots({
          path: {
            id: set.id,
          },
          query: {
            storage: storage,
            at,
          },
        })
      ).data.items,
    enabled: !!storage,
    staleTime: 30_000,
  });
  const away = !!device && !device.connected;
  const last = set.last_run;
  const failed = !set.running && last && (last.status === "failed" || last.status === "partial");
  const errorLines = (last?.error ?? "").split("\n").filter(Boolean);
  const lostRepo =
    last?.kind === "backup" && (last.error ?? "").includes("missing although it held");
  const [confirmNew, setConfirmNew] = useState(false);
  const [seenLostRepo, setSeenLostRepo] = useState(lostRepo);
  if (seenLostRepo !== lostRepo) {
    setSeenLostRepo(lostRepo);
    setConfirmNew(false);
  }
  function newRepo() {
    setConfirmNew(false);
    void run("backup", true);
  }
  const [starting, setStarting] = useState("");
  async function run(kind: "backup" | "check" | "test", fresh = false) {
    setStarting(kind);
    try {
      await runBackupSet({
        path: {
          id: set.id,
        },
        body: {
          kind,
          new_repository: fresh || undefined,
        },
      });
      notifySuccess(
        t(`backups.run.started.${kind}`, {
          name: set.name,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["backups"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setStarting("");
    }
  }
  async function toggleEnabled() {
    try {
      await setBackupSetEnabled({
        path: {
          id: set.id,
        },
        body: {
          enabled: !set.enabled,
        },
      });
      void qc.invalidateQueries({
        queryKey: ["backups"],
      });
    } catch (err) {
      notifyError(err);
    }
  }
  function finished() {
    void qc.invalidateQueries({
      queryKey: ["backups"],
    });
    void qc.invalidateQueries({
      queryKey: ["backup-snapshots", set.id],
    });
  }
  const [setId, setSetId] = useState(set.id);
  if (setId !== set.id) {
    setSetId(set.id);
    setView("detail");
    setStorage(set.repos[0]?.storage_id ?? "");
    setAsOf("");
    setDraft("");
  }
  async function openRestore(s: BackupSnapshot) {
    if (panelOnly(set)) {
      const src = setSource(set, storage, at);
      const token = `${rowKey(s)}:${++clicks.current}`;
      pending.current = token;
      setRouting(token);
      const items = await qc
        .fetchQuery({
          queryKey: src.contentsKey(s.id),
          queryFn: () => src.contents(s.id),
          staleTime: Infinity,
          retry: false,
        })
        .catch(() => undefined);
      setRouting((cur) => (cur === token ? "" : cur));
      if (pending.current !== token) return;
      pending.current = "";
      if (items?.length && items.every((i) => i.kind === "panel")) {
        void router.push(panelRestoreTo(set.id, storage, s.id, at));
        return;
      }
    }
    setRestoreSnap(s.id);
    setView("restore");
  }
  function rowKey(s: BackupSnapshot) {
    return `${scope}/${s.id}`;
  }
  function changeView(next: { storage?: string; asOf?: string }) {
    if (next.storage !== undefined) setStorage(next.storage);
    setAsOf(next.asOf ?? "");
    setDraft(next.asOf ?? "");
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        {view === "restore" ? (
          <RestoreView
            set={set}
            storage={storage}
            at={at}
            snapshot={restoreSnap}
            onBack={() => {
              finished();
              setView("detail");
            }}
            onClose={() => onOpenChange?.(false)}
          />
        ) : view === "runs" ? (
          <>
            <SheetHeader>
              <SheetTitle className="truncate">
                {t("backups.runs.title")}
                {" · "}
                {set.name}
              </SheetTitle>
              <SheetDescription>{t("backups.runs.hint")}</SheetDescription>
            </SheetHeader>
            <SheetBody>
              <RunsView set={set} />
            </SheetBody>
            <SheetFooter>
              <Button variant="outline" onClick={() => setView("detail")}>
                <ArrowLeft />
                {t("common.back")}
              </Button>
            </SheetFooter>
          </>
        ) : (
          <>
            <SheetHeader>
              <div className="flex items-start gap-3">
                <div className="flex min-w-0 flex-1 flex-col gap-1">
                  <SheetTitle className="truncate">{set.name}</SheetTitle>
                  <SheetDescription className="truncate">
                    {storageNames(set)}
                    {" · "}
                    {t("backups.snapshots", { count: repo?.snapshots ?? 0 })}
                  </SheetDescription>
                </div>
                <div className="flex shrink-0 gap-1">
                  <Button
                    variant="outline"
                    onClick={() => {
                      onEdit?.();
                    }}
                  >
                    <Settings2 />
                    {t("backups.panel.edit")}
                  </Button>
                  <DropdownMenu>
                    <ActionsTrigger header />
                    <DropdownMenuContent align="end">
                      <DropdownMenuItem
                        disabled={!!set.running}
                        onClick={() => {
                          void run("backup");
                        }}
                      >
                        <Play />
                        {t("backups.run.now")}
                      </DropdownMenuItem>
                      {device ? null : (
                        <>
                          <DropdownMenuItem
                            disabled={!!set.running}
                            onClick={() => {
                              void run("check");
                            }}
                          >
                            <Stethoscope />
                            {set.spec.format === "archive"
                              ? t("backups.run.checkArchive")
                              : t("backups.run.check")}
                          </DropdownMenuItem>
                          <DropdownMenuItem
                            disabled={!!set.running}
                            onClick={() => {
                              void run("test");
                            }}
                          >
                            <ShieldCheck />
                            {t("backups.run.test")}
                          </DropdownMenuItem>
                        </>
                      )}
                      <DropdownMenuItem
                        onClick={() => {
                          setView("runs");
                        }}
                      >
                        <History />
                        {t("backups.runs.title")}
                      </DropdownMenuItem>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem onClick={toggleEnabled}>
                        <Dynamic is={set.enabled ? Pause : Play} />
                        {set.enabled ? t("backups.panel.pause") : t("backups.panel.resume")}
                      </DropdownMenuItem>
                      <DropdownMenuItem
                        variant="destructive"
                        disabled={!!set.running}
                        onClick={() => {
                          onDelete?.();
                        }}
                      >
                        <Trash2 />
                        {t("common.delete")}
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                </div>
              </div>
            </SheetHeader>
            <SheetBody>
              {set.running ? (
                <div className="flex flex-col gap-2 border-b px-5 py-4">
                  <span className="flex items-center gap-1.5 text-xs font-medium">
                    <Spinner className="size-3.5" />
                    {t(`backups.run.running.${set.running.kind}`)}
                  </span>
                  <JobLog
                    serverTime
                    jobId={set.running.job_id}
                    maxHeight="220px"
                    onFinished={finished}
                  />
                </div>
              ) : cutShort(last) ? (
                <Alert className="mx-5 mt-5 w-auto">
                  <Unplug />
                  <AlertTitle>{t("backups.device.cutTitle")}</AlertTitle>
                  <AlertDescription>{t("backups.device.cutHint")}</AlertDescription>
                </Alert>
              ) : failed ? (
                <Alert
                  variant={last!.status === "failed" ? "destructive" : "warning"}
                  className="mx-5 mt-5 w-auto"
                >
                  <Dynamic is={last!.status === "failed" ? CircleX : TriangleAlert} />
                  <AlertTitle>
                    {last!.status === "failed"
                      ? t(`backups.panel.failed.${last!.kind}`)
                      : t("backups.panel.partial")}
                  </AlertTitle>
                  <AlertDescription>
                    <div className="bg-muted/50 max-h-32 w-full overflow-y-auto rounded-md border p-2 font-mono text-xs leading-relaxed">
                      {errorLines.map((l, i) => (
                        <div key={i} className="break-words">
                          {l}
                        </div>
                      ))}
                    </div>
                    <div className="mt-2 flex flex-wrap items-center gap-2">
                      <Button
                        variant="outline"
                        disabled={!!starting}
                        onClick={() => {
                          void run(last!.kind === "restore" ? "backup" : (last!.kind as "backup"));
                        }}
                      >
                        {starting ? <Spinner /> : null}
                        {t("backups.panel.retry")}
                      </Button>
                      {lostRepo ? (
                        <Button
                          variant="outline"
                          disabled={!!starting}
                          onClick={() => {
                            setConfirmNew(true);
                          }}
                        >
                          {t("backups.panel.newRepo")}
                        </Button>
                      ) : null}
                      <ConfirmDialog
                        open={confirmNew}
                        onOpenChange={setConfirmNew}
                        title={t("backups.panel.newRepoTitle")}
                        message={t("backups.panel.newRepoConfirm")}
                        action={t("backups.panel.newRepoSure")}
                        busy={!!starting}
                        onConfirm={newRepo}
                      />
                    </div>
                  </AlertDescription>
                </Alert>
              ) : null}
              {set.repos.length > 1 ? (
                <div className="border-b px-5 py-2.5">
                  <SegmentedControl
                    value={storage}
                    onValueChange={(v) => {
                      changeView({ storage: v });
                    }}
                    options={repoOptions}
                  />
                </div>
              ) : null}
              {repo?.history ? (
                <Field className="border-b px-5 py-3">
                  <FieldLabel htmlFor="bs-as-of">{t("backups.asOf.label")}</FieldLabel>
                  <form
                    className="flex flex-wrap items-center gap-2"
                    onSubmit={(e) => {
                      e.preventDefault();
                      if (validLocalInput(draft)) changeView({ asOf: draft });
                    }}
                  >
                    <Input
                      id="bs-as-of"
                      type="datetime-local"
                      step={1}
                      value={draft}
                      onChange={(e) => {
                        setDraft(e.target.value);
                      }}
                      className="min-w-60 flex-1 tabular-nums"
                    />
                    {draft !== asOf || !asOf ? (
                      <Button type="submit" variant="outline" disabled={!validLocalInput(draft)}>
                        {t("backups.asOf.show")}
                      </Button>
                    ) : null}
                    {asOf ? (
                      <Button
                        variant="outline"
                        onClick={() => {
                          changeView({});
                        }}
                      >
                        {t("backups.asOf.now")}
                      </Button>
                    ) : null}
                  </form>
                  <FieldDescription>
                    {asOf ? t("backups.asOf.viewing") : t("backups.asOf.hint")}
                  </FieldDescription>
                </Field>
              ) : null}
              {away ? (
                <EmptyRow>{t("backups.device.away")}</EmptyRow>
              ) : snaps.isError ? (
                <ErrorAlert className="m-5 w-auto">{describeError(snaps.error)}</ErrorAlert>
              ) : snaps.isPending ? (
                <SkeletonRows count={4} className="gap-3 p-5" row="h-11" />
              ) : !snaps.data?.length ? (
                <EmptyRow>{at ? t("backups.asOf.empty") : t("backups.panel.noSnapshots")}</EmptyRow>
              ) : (
                <div className="px-5 py-4">
                  {snaps.data.map((s, i) => (
                    <div key={s.id} className="flex gap-3">
                      <div className="flex w-2.5 flex-col items-center">
                        <span
                          className={cn([
                            "mt-1.5 size-2.5 shrink-0 rounded-full",
                            i === 0
                              ? "bg-foreground"
                              : "border-muted-foreground/40 bg-background border-2",
                          ])}
                        />
                        {i < snaps.data.length - 1 ? (
                          <span className="bg-border w-px flex-1" />
                        ) : null}
                      </div>
                      <div className="flex min-w-0 flex-1 items-center gap-2 pb-4">
                        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                          <span
                            title={formatServerTime(s.time)}
                            className="flex items-center gap-1 text-sm font-medium"
                          >
                            {formatRun(s.time)}
                            {s.verified ? (
                              <ShieldCheck
                                aria-label={t("backups.panel.verified")}
                                className="text-success size-3"
                              />
                            ) : null}
                          </span>
                          <span className="text-muted-foreground font-mono text-xs">
                            {s.short_id}
                            {set.spec.format === "archive" ? " · " : " · +"}
                            {formatBytes(s.added)}
                          </span>
                        </div>
                        <SnapshotDownload set={set} storage={storage} snap={s} at={at} />
                        <Button
                          variant="outline"
                          disabled={!!set.running}
                          onClick={() => {
                            void openRestore(s);
                          }}
                          className="shrink-0"
                        >
                          {routing.startsWith(`${rowKey(s)}:`) ? <Spinner /> : null}
                          {t("backups.panel.restore")}
                        </Button>
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </SheetBody>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}

function SnapshotDownload({
  set,
  storage,
  snap,
  at,
}: {
  set: BackupSet;
  storage: string;
  snap: BackupSnapshot;
  at?: string;
}) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const items = useQuery({
    queryKey: ["backup-contents", set.id, storage, snap.id, at],
    queryFn: async () =>
      (
        await getBackupSnapshotContents({
          path: { id: set.id, snapshot: snap.id },
          query: { storage, at },
        })
      ).data.items,
    enabled: open,
    staleTime: Infinity,
  });
  const archive = set.spec.format === "archive";
  function format(it: BackupItem) {
    if (archive && it.file) {
      const name = it.file.split("/").pop() ?? it.file;
      const ext = name.includes(".") ? name.slice(name.indexOf(".") + 1) : name;
      return it.size != null ? `${ext} · ${formatBytes(it.size)}` : ext;
    }
    if (it.kind === "pg") return t("backups.download.dump");
    return it.kind === "path" ? t("backups.download.fileOrArchive") : "tar.gz";
  }
  function download(key: string) {
    void downloadBackup({ set: set.id, storage, snapshot: snap.id, item: key, at });
  }
  return (
    <DropdownMenu open={open} onOpenChange={setOpen}>
      <DropdownMenuTrigger
        render={
          <Button
            variant="outline"
            className="shrink-0"
            aria-label={t("backups.download.button")}
          />
        }
      >
        <Download />
        <span className="max-sm:hidden">{t("backups.download.button")}</span>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-56">
        <DropdownMenuGroup>
          <DropdownMenuLabel>{t("backups.download.title")}</DropdownMenuLabel>
          {items.isPending ? (
            <div className="px-2 py-1.5">
              <Skeleton className="h-6" />
            </div>
          ) : items.isError ? (
            <div className="text-destructive-fg px-2 py-1.5 text-xs break-words">
              {describeError(items.error)}
            </div>
          ) : (
            items.data.map((it) => (
              <DropdownMenuItem key={it.key} onClick={() => download(it.key)}>
                <Dynamic is={sourceIcons[it.kind]} />
                <span
                  className={cn([
                    "min-w-0 flex-1 truncate",
                    it.kind === "panel" ? "" : "font-mono",
                  ])}
                >
                  {it.label}
                </span>
                <span className="text-muted-foreground ml-auto pl-3 text-xs">{format(it)}</span>
              </DropdownMenuItem>
            ))
          )}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
