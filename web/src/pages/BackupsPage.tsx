import { startDownload } from "@/composables/download";
import { useTranslation } from "react-i18next";
import { RouterLink, useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  ArrowRight,
  Archive,
  History,
  KeyRound,
  Lock,
  ShieldCheck,
  Pause,
  Pencil,
  Play,
  PlugZap,
  Plus,
  Server,
  Trash2,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  checkBackupStorage,
  deleteBackupSet,
  deleteBackupStorage,
  dismissFailedPanelRestore,
  getBackupExport,
  getSafetySnapshots,
  listBackupRestoreCopies,
  resumeBackupSchedules,
  listPgInstances,
  runBackupSet,
  type BackupSet,
  type BackupStorage,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import BackupExportDialog, {
  type BackupExportKind,
  type BackupExportView,
} from "@/components/backups/BackupExportDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import CopiesTab from "@/components/backups/CopiesTab";
import SetDetailSheet from "@/components/backups/SetDetailSheet";
import SetSheet from "@/components/backups/SetSheet";
import StorageSheet from "@/components/backups/StorageSheet";
import { protectionSummary } from "@/components/backups/StorageProtection";
import {
  keepLabel,
  cutShort,
  kindIcons,
  ownStorages,
  runIcons,
  runTones,
  setDevice,
  setSummary,
  storageNames,
} from "@/components/backups/backups";
import { formatBytes } from "@/components/containers/ctr";
import { describeSchedule, formatRun } from "@/components/cron/cron";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { useCrumbs } from "@/composables/crumbs";
import { formatDate } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess, notifyWarning } from "@/composables/feedback";
import { requestSudo, withSudo } from "@/composables/sudo";
import { ApiError } from "@/api/http";
import { session } from "@/session";
import { queries } from "@/queries";
import { LOCAL_NODE, useNode } from "@/composables/node";
import { LinkButton } from "@/components/kit/link-button";
import StatusBadge from "@/components/StatusBadge";
import SkeletonRows from "@/components/SkeletonRows";

type Tab = "sets" | "storages" | "safety";
type Props = Record<string, never>;
export default function BackupsPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const data = useQuery(queries.backups());
  const safety = useQuery({
    queryKey: ["backups", "safety"],
    queryFn: async () => (await getSafetySnapshots()).data,
  });
  const copies = useQuery({
    queryKey: ["backup-copies"],
    queryFn: async () => (await listBackupRestoreCopies()).data,
    retry: false,
  });
  const tab = (() => {
    const key = route.hash.slice(1) as Tab;
    return ["sets", "storages", "safety"].includes(key) ? key : "sets";
  })();
  const setTab = (v: string) => router.patch({}, `#${v}`);
  const sets = data.data?.sets ?? [];
  const storages = data.data?.storages ?? [];
  const own = ownStorages(storages);
  const pg = useQuery({
    queryKey: ["postgres"],
    queryFn: async () => (await listPgInstances()).data,
    enabled: sets.some((s) => s.spec.sources.some((x) => x.kind === "pg")),
  });
  const instances: Record<string, string> = Object.fromEntries(
    (pg.data?.items ?? []).map((i) => [i.id, i.name]),
  );
  const selectedId = String(route.query.set ?? "");
  const setSelectedId = (v: string) => router.patch({ set: v || undefined });
  const current = sets.find((s) => s.id === selectedId) ?? null;
  const detailOpen = !!current;
  const setDetailOpen = (v: boolean) => {
    if (!v) void setSelectedId("");
  };
  useCrumbs([current?.name]);
  const keysWarn = sets.length > 0 && !!data.data?.keys.stale;
  const access = data.data?.access;
  const accessWarn = sets.length > 0 && !!access?.needed && access.stale;
  const [exportView, setExportView] = useState<BackupExportView | null>(null);
  const hold = data.data?.restore_hold;
  const failed = data.data?.restore_failed;
  const local = useNode() === LOCAL_NODE;
  const [dismissing, setDismissing] = useState(false);
  async function dismissFailed() {
    setDismissing(true);
    try {
      await dismissFailedPanelRestore();
      void qc.invalidateQueries({ queryKey: ["backups"] });
    } catch (err) {
      notifyError(err);
    } finally {
      setDismissing(false);
    }
  }
  const [resume, setResume] = useState({ open: false, busy: false, error: "" });
  async function doResume() {
    setResume((r) => ({ ...r, busy: true, error: "" }));
    try {
      await resumeBackupSchedules();
      setResume({ open: false, busy: false, error: "" });
      notifySuccess(t("backups.hold.resumed"));
      void qc.invalidateQueries({ queryKey: ["backups"] });
    } catch (err) {
      setResume((r) => ({ ...r, busy: false, error: describeError(err) }));
    }
  }
  async function showExport(kind: BackupExportKind) {
    try {
      const { data: out } = await withSudo(() => getBackupExport({ path: { kind } }));
      setExportView({ ...out, kind });
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        void exportFile(
          kind === "keys" ? "/api/v1/backups/keys" : "/api/v1/backups/storage-access",
        );
        return;
      }
      notifyError(err);
    }
  }
  async function exportFile(path: string) {
    try {
      if (session().sudoUntil <= Date.now()) await requestSudo();
      await startDownload(path);
      setTimeout(
        () =>
          qc.invalidateQueries({
            queryKey: ["backups"],
          }),
        1500,
      );
    } catch (err) {
      notifyError(err);
    }
  }
  function storageStatus(s: BackupStorage) {
    if (s.device)
      return {
        text: s.device.connected ? t("backups.device.connected") : t("backups.device.offline"),
        tone: s.device.connected ? ("ok" as const) : ("off" as const),
        failed: false,
      };
    if (s.auth)
      return {
        text: t("backups.storage.connect.badge"),
        tone: "err" as const,
        failed: true,
      };
    if (s.check_error)
      return {
        text: s.check_error.length > 24 ? t("backups.storage.error") : s.check_error,
        tone: "err" as const,
        failed: true,
      };
    if (s.protected && s.protection?.state === "failed")
      return {
        text: t("backups.protection.badgeFailed"),
        tone: "err" as const,
        failed: true,
      };
    if (s.protected && s.protection?.state !== "ok")
      return {
        text: t("backups.protection.state.error"),
        tone: "warn" as const,
        failed: false,
      };
    if (s.checked_at)
      return {
        text: t("backups.storage.ok"),
        tone: "ok" as const,
        failed: false,
      };
    return {
      text: t("backups.storage.unchecked"),
      tone: "off" as const,
      failed: false,
    };
  }
  function protectionIssues(s: BackupStorage) {
    if (!s.protected || s.protection?.state !== "failed") return "";
    return s.protection.problems
      .filter((p) => p.blocker)
      .map((p) => t(`backups.protection.problems.${p.code}`, { detail: p.detail ?? "" }))
      .join("\n");
  }
  function storageNote(s: BackupStorage) {
    if (s.kind === "local" && s.free != null)
      return (
        t("backups.storage.free", {
          free: formatBytes(s.free),
        }) + (s.same_disk ? ` · ${t("backups.storage.sameDisk")}` : "")
      );
    const q = s.quota;
    if (q?.free != null && q.total != null)
      return t("backups.storage.freeOf", {
        free: formatBytes(q.free),
        total: formatBytes(q.total),
      });
    if (q?.free != null) return t("backups.storage.free", { free: formatBytes(q.free) });
    if (q?.used != null) return t("backups.storage.used", { used: formatBytes(q.used) });
    if (s.protected && s.protection?.state === "ok") return protectionSummary(t, s.protection);
    if (s.raw_size)
      return t("backups.storage.raw", {
        size: formatBytes(s.raw_size),
      });
    return t("backups.storage.sets", { count: s.sets });
  }
  const [checking, setChecking] = useState("");
  async function check(s: BackupStorage) {
    setChecking(s.id);
    try {
      const { data: st } = await checkBackupStorage({
        path: {
          id: s.id,
        },
      });
      if (st.check_error) notifyError(new Error(st.check_error));
      else if (st.protected && st.protection?.state !== "ok")
        notifyWarning(
          st.protection?.state === "failed"
            ? t("backups.protection.checkFailed", { name: s.name })
            : t("backups.protection.checkUnchecked", { name: s.name }),
        );
      else
        notifySuccess(
          t("backups.storage.checkOk", {
            name: s.name,
          }),
        );
      void qc.invalidateQueries({
        queryKey: ["backups"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setChecking("");
    }
  }
  function lastLine(s: BackupSet) {
    const r = s.running ?? s.last_run;
    if (!r)
      return {
        tone: "text-muted-foreground",
        text: t("backups.table.never"),
        spin: false,
      };
    if (s.running)
      return {
        icon: runIcons.running,
        tone: runTones.running,
        text: t(`backups.run.running.${s.running.kind}`),
        spin: true,
      };
    const when = formatRun(r.started_at);
    if (cutShort(r))
      return {
        tone: "text-muted-foreground",
        text: `${when} · ${t("backups.device.cut")}`,
        spin: false,
      };
    let detail: string;
    if (r.status === "failed") detail = (r.error ?? "").split("\n")[0] ?? "";
    else if (r.status === "partial" || r.warnings.length)
      detail = t("backups.table.warnings", { count: r.warnings.length || 1 });
    else detail = `+${formatBytes(r.added)}`;
    return {
      icon: runIcons[r.status],
      tone: runTones[r.status],
      text: `${when} · ${detail}`,
      spin: false,
    };
  }
  const [starting, setStarting] = useState("");
  async function runNow(s: BackupSet) {
    setStarting(s.id);
    try {
      await runBackupSet({
        path: {
          id: s.id,
        },
        body: {
          kind: "backup",
        },
      });
      notifySuccess(
        t("backups.run.started.backup", {
          name: s.name,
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
  const [storageDialog, updateStorageDialog] = useImmer({
    open: false,
    storage: null as BackupStorage | null,
  });
  const [setSheet, updateSetSheet] = useImmer({
    open: false,
    set: null as BackupSet | null,
  });
  function savedSet(s: BackupSet) {
    void qc.invalidateQueries({
      queryKey: ["backups"],
    });
    void setSelectedId(s.id);
  }
  const [removeSet, updateRemoveSet] = useImmer({
    open: false,
    set: null as BackupSet | null,
    busy: false,
    error: "",
  });
  async function doRemoveSet() {
    const s = removeSet.set;
    if (!s) return;
    updateRemoveSet((d) => {
      d.busy = true;
    });
    updateRemoveSet((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        deleteBackupSet({
          path: {
            id: s.id,
          },
        }),
      );
      updateRemoveSet((d) => {
        d.open = false;
      });
      notifySuccess(
        t("backups.set.deleted", {
          name: s.name,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["backups"],
      });
    } catch (err) {
      updateRemoveSet((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateRemoveSet((d) => {
        d.busy = false;
      });
    }
  }
  const [removeStorage, updateRemoveStorage] = useImmer({
    open: false,
    storage: null as BackupStorage | null,
    busy: false,
    error: "",
  });
  async function doRemoveStorage() {
    const s = removeStorage.storage;
    if (!s) return;
    updateRemoveStorage((d) => {
      d.busy = true;
    });
    updateRemoveStorage((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        deleteBackupStorage({
          path: {
            id: s.id,
          },
        }),
      );
      updateRemoveStorage((d) => {
        d.open = false;
      });
      notifySuccess(
        t("backups.storage.deleted", {
          name: s.name,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["backups"],
      });
    } catch (err) {
      updateRemoveStorage((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateRemoveStorage((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      <PageHeader title={t("nav.backups")} subtitle={t("backups.subtitle")}>
        {tab === "storages" || !own.length ? (
          <Button
            onClick={() => {
              updateStorageDialog({
                open: true,
                storage: null,
              });
            }}
          >
            <Plus />
            {t("backups.addStorage")}
          </Button>
        ) : tab === "sets" ? (
          <Button
            onClick={() => {
              updateSetSheet({
                open: true,
                set: null,
              });
            }}
          >
            <Plus />
            {t("backups.newSet")}
          </Button>
        ) : null}
        <DropdownMenu>
          <ActionsTrigger header />
          <DropdownMenuContent align="end">
            <DropdownMenuItem onClick={() => void showExport("keys")}>
              <KeyRound />
              {t("backups.export.keysMenu")}
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => void showExport("storage-access")}>
              <Server />
              {t("backups.export.accessMenu")}
            </DropdownMenuItem>
            {local && (
              <>
                <DropdownMenuSeparator />
                <DropdownMenuItem render={<RouterLink to="/backups/restore" />}>
                  <History />
                  {t("backups.panelRestore.menu")}
                </DropdownMenuItem>
              </>
            )}
          </DropdownMenuContent>
        </DropdownMenu>
      </PageHeader>
      <ConfirmDialog
        open={resume.open}
        onOpenChange={(v) => setResume((r) => ({ ...r, open: v }))}
        title={t("backups.hold.confirmTitle")}
        message={t("backups.hold.confirmText")}
        action={t("backups.hold.resume")}
        destructive={false}
        busy={resume.busy}
        error={resume.error}
        onConfirm={() => void doResume()}
      />
      <BackupExportDialog
        view={exportView}
        onOpenChange={(open) => {
          if (!open) setExportView(null);
        }}
      />
      {data.isError ? <ErrorAlert>{describeError(data.error)}</ErrorAlert> : null}
      {failed ? (
        <Alert variant="destructive">
          <History />
          <AlertTitle className="line-clamp-none">
            {t("backups.panelRestore.failed.title")}
          </AlertTitle>
          <AlertDescription className="wrap-anywhere">
            {failed.set
              ? t("backups.panelRestore.failed.hint", {
                  snapshot: failed.snapshot ?? "",
                  set: failed.set,
                  at: formatRun(failed.at),
                  error: failed.error,
                })
              : failed.error}
          </AlertDescription>
          <AlertAction>
            <Button variant="outline" disabled={dismissing} onClick={() => void dismissFailed()}>
              {dismissing && <Spinner />}
              {t("backups.panelRestore.failed.dismiss")}
            </Button>
          </AlertAction>
        </Alert>
      ) : null}
      {hold ? (
        <Alert variant="warning">
          <Pause />
          <AlertTitle className="line-clamp-none">{t("backups.hold.title")}</AlertTitle>
          <AlertDescription>
            <p>
              {[
                t("backups.hold.hint", {
                  snapshot: hold.snapshot,
                  set: hold.set,
                  taken: formatRun(hold.taken),
                }),
                hold.items?.length
                  ? t("backups.hold.items", { items: hold.items.map((i) => i.label).join(", ") })
                  : "",
                t("backups.hold.next"),
              ]
                .filter(Boolean)
                .join(" ")}
            </p>
          </AlertDescription>
          <AlertAction>
            {sets.some((s) => s.id === hold.set_id) ? (
              <Button variant="outline" onClick={() => setSelectedId(hold.set_id)}>
                {t("backups.hold.open")}
              </Button>
            ) : null}
            <Button
              variant="outline"
              onClick={() => setResume({ open: true, busy: false, error: "" })}
            >
              <Play />
              {t("backups.hold.resume")}
            </Button>
          </AlertAction>
        </Alert>
      ) : null}
      {keysWarn ? (
        <Alert variant="warning">
          <KeyRound />
          <AlertTitle className="line-clamp-none">
            {data.data?.keys.exported_at ? t("backups.keys.staleTitle") : t("backups.keys.title")}
          </AlertTitle>
          <AlertDescription>{t("backups.keys.hint")}</AlertDescription>
          <AlertAction>
            <Button variant="outline" onClick={() => void showExport("keys")}>
              <KeyRound />
              {t("backups.keys.save")}
            </Button>
          </AlertAction>
        </Alert>
      ) : null}
      {accessWarn ? (
        <Alert variant="warning">
          <Server />
          <AlertTitle className="line-clamp-none">
            {access?.exported_at ? t("backups.access.staleTitle") : t("backups.access.title")}
          </AlertTitle>
          <AlertDescription>{t("backups.access.hint")}</AlertDescription>
          <AlertAction>
            <Button variant="outline" onClick={() => void showExport("storage-access")}>
              <Server />
              {t("backups.access.save")}
            </Button>
          </AlertAction>
        </Alert>
      ) : null}
      {data.isPending ? (
        <ListCard>
          <SkeletonRows className="gap-3 p-4" />
        </ListCard>
      ) : !storages.length ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <Archive />
            </EmptyMedia>
            <EmptyTitle>{t("backups.empty")}</EmptyTitle>
            <EmptyDescription>{t("backups.emptyHint")}</EmptyDescription>
          </EmptyHeader>
          {local && (
            <EmptyContent>
              <LinkButton variant="outline" to="/backups/restore">
                <History />
                {t("backups.panelRestore.menu")}
              </LinkButton>
            </EmptyContent>
          )}
        </Empty>
      ) : (
        <Tabs value={tab} onValueChange={setTab} className="gap-5">
          <TabsList variant="line">
            <TabsTrigger value="sets">
              {t("backups.sections.sets")}
              <span className="text-muted-foreground text-xs tabular-nums">{sets.length}</span>
            </TabsTrigger>
            <TabsTrigger value="storages">
              {t("backups.sections.storages")}
              <span className="text-muted-foreground text-xs tabular-nums">{storages.length}</span>
            </TabsTrigger>
            <TabsTrigger value="safety">
              {t("backups.safety.tab")}
              <span className="text-muted-foreground text-xs tabular-nums">
                {safety.data
                  ? safety.data.snapshots.length + (copies.data?.copies.length ?? 0)
                  : ""}
              </span>
            </TabsTrigger>
          </TabsList>
          <TabsContent value="sets" className="flex flex-col gap-3">
            <p className="text-muted-foreground px-1 text-sm">{t("backups.sections.setsHint")}</p>
            <ListCard>
              {!sets.length ? (
                <EmptyRow
                  action={
                    <Button
                      variant="outline"
                      onClick={() => {
                        updateSetSheet({
                          open: true,
                          set: null,
                        });
                      }}
                    >
                      <Plus />
                      {t("backups.newSet")}
                    </Button>
                  }
                >
                  {t("backups.noSetsHint")}
                </EmptyRow>
              ) : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead className="pl-4">{t("backups.table.set")}</TableHead>
                      <TableHead>{t("backups.table.schedule")}</TableHead>
                      <TableHead>{t("backups.table.last")}</TableHead>
                      <TableHead>{t("backups.table.keep")}</TableHead>
                      <TableHead className="w-12 pr-4" />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {sets.map((s) => (
                      <TableRow
                        key={s.id}
                        data-state={s.id === selectedId ? "selected" : undefined}
                        onActivate={() => {
                          void setSelectedId(s.id);
                        }}
                        className="cursor-pointer"
                      >
                        <TableCell className="max-w-[320px] pl-4">
                          <div className="flex flex-col gap-0.5">
                            <span className="flex items-start gap-1.5 font-medium">
                              {s.name}
                              {!s.enabled ? (
                                <Pause
                                  aria-label={t("backups.table.paused")}
                                  className="text-muted-foreground mt-1 size-3 shrink-0"
                                />
                              ) : null}
                            </span>
                            <span className="text-muted-foreground text-xs whitespace-normal">
                              {setSummary(s, instances)}
                            </span>
                          </div>
                        </TableCell>
                        <TableCell>
                          <div className="flex flex-col gap-0.5 text-xs">
                            <span
                              title={
                                s.next_run
                                  ? t("backups.table.next", {
                                      when: formatRun(s.next_run),
                                    })
                                  : undefined
                              }
                            >
                              {s.spec.schedule
                                ? describeSchedule(s.spec.schedule)
                                : t("backups.set.schedules.manual")}
                            </span>
                            {setDevice(s, storages) ? (
                              <StatusBadge
                                tone={setDevice(s, storages)?.connected ? "ok" : "off"}
                                className="mt-0.5 self-start"
                              >
                                {setDevice(s, storages)?.connected
                                  ? t("backups.device.connected")
                                  : t("backups.device.offline")}
                              </StatusBadge>
                            ) : (
                              <span className="text-muted-foreground inline-flex items-center gap-1 text-xs">
                                <ArrowRight className="size-3" />
                                {storageNames(s)}
                              </span>
                            )}
                          </div>
                        </TableCell>
                        <TableCell className="max-w-[260px]">
                          <span
                            title={s.last_run?.error || s.last_run?.warnings.join("\n")}
                            className={cn([
                              "inline-flex max-w-full items-center gap-1.5 text-xs",
                              lastLine(s).tone,
                            ])}
                          >
                            <Dynamic
                              is={lastLine(s).icon}
                              className={cn([
                                "size-3.5 shrink-0",
                                lastLine(s).spin ? "animate-spin" : "",
                              ])}
                            />
                            <span className="truncate">{lastLine(s).text}</span>
                          </span>
                        </TableCell>
                        <TableCell
                          className={cn(
                            "text-muted-foreground text-xs whitespace-nowrap",
                            !setDevice(s, storages) && "font-mono",
                          )}
                        >
                          {setDevice(s, storages)
                            ? t("backups.device.keep")
                            : keepLabel(s.spec.keep)}
                        </TableCell>
                        <TableCell className="pr-4">
                          <Button
                            variant="ghost"
                            size="icon-sm"
                            title={t("backups.run.now")}
                            aria-label={t("backups.run.now")}
                            disabled={!!s.running || starting === s.id}
                            onClick={(e) => {
                              e.stopPropagation();
                              void runNow(s);
                            }}
                          >
                            {starting === s.id || s.running ? <Spinner swap /> : <Play />}
                          </Button>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
            </ListCard>
          </TabsContent>
          <TabsContent value="storages" className="flex flex-col gap-3">
            <p className="text-muted-foreground px-1 text-sm">{t("backups.storage.hint")}</p>
            <ListCard>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="pl-4">{t("backups.sections.storage")}</TableHead>
                    <TableHead>{t("backups.sections.used")}</TableHead>
                    <TableHead>{t("backups.sections.status")}</TableHead>
                    <TableHead className="w-12 pr-4" />
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {storages.map((s) => (
                    <TableRow key={s.id}>
                      <TableCell className="max-w-[360px] pl-4">
                        <div className="flex items-center gap-3">
                          <Dynamic
                            is={kindIcons[s.kind]}
                            className="text-muted-foreground size-4 shrink-0"
                          />
                          <div className="flex min-w-0 flex-col gap-0.5">
                            <span className="flex min-w-0 items-center gap-1.5">
                              <span className="truncate font-medium">{s.name}</span>
                              {s.protected && s.protection?.state === "ok" ? (
                                <ShieldCheck
                                  role="img"
                                  aria-label={t("backups.protection.badge")}
                                  className="text-muted-foreground size-3 shrink-0"
                                >
                                  <title>{t("backups.protection.badge")}</title>
                                </ShieldCheck>
                              ) : null}
                              {s.encrypt ? (
                                <Lock
                                  role="img"
                                  aria-label={t("backups.providers.encrypted")}
                                  className="text-muted-foreground size-3 shrink-0"
                                >
                                  <title>{t("backups.providers.encrypted")}</title>
                                </Lock>
                              ) : null}
                            </span>
                            <span
                              title={s.url}
                              className={cn(
                                "text-muted-foreground truncate text-xs",
                                !s.device && "font-mono",
                              )}
                            >
                              {s.device
                                ? t(`backups.device.platforms.${s.device.platform}`)
                                : s.url}
                            </span>
                          </div>
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-col gap-0.5">
                          <span className="text-xs font-medium tabular-nums">
                            {formatBytes(s.size)}
                          </span>
                          <span
                            className="text-muted-foreground text-xs"
                            title={
                              s.quota
                                ? t("backups.storage.quotaAt", {
                                    at: formatDate(s.quota.checked_at),
                                  })
                                : undefined
                            }
                          >
                            {storageNote(s)}
                          </span>
                        </div>
                      </TableCell>
                      <TableCell className="max-w-[280px]">
                        <StatusBadge
                          tone={storageStatus(s).tone}
                          title={
                            s.check_error ||
                            protectionIssues(s) ||
                            (s.checked_at ? formatDate(s.checked_at) : undefined)
                          }
                          className="max-w-full"
                        >
                          <span className="truncate">{storageStatus(s).text}</span>
                        </StatusBadge>
                      </TableCell>
                      <TableCell className="pr-4">
                        {s.device ? null : (
                          <DropdownMenu>
                            <ActionsTrigger busy={checking === s.id} />
                            <DropdownMenuContent align="end">
                              <DropdownMenuItem
                                onClick={() => {
                                  void check(s);
                                }}
                              >
                                <PlugZap />
                                {t("backups.storage.check")}
                              </DropdownMenuItem>
                              <DropdownMenuItem
                                onClick={() => {
                                  updateStorageDialog({
                                    open: true,
                                    storage: s,
                                  });
                                }}
                              >
                                <Pencil />
                                {t("common.edit")}
                              </DropdownMenuItem>
                              <DropdownMenuSeparator />
                              <DropdownMenuItem
                                variant="destructive"
                                onClick={() => {
                                  updateRemoveStorage({
                                    open: true,
                                    storage: s,
                                    busy: false,
                                    error: "",
                                  });
                                }}
                              >
                                <Trash2 />
                                {t("common.delete")}
                              </DropdownMenuItem>
                            </DropdownMenuContent>
                          </DropdownMenu>
                        )}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </ListCard>
          </TabsContent>
          <TabsContent value="safety">
            <CopiesTab />
          </TabsContent>
        </Tabs>
      )}
      {current ? (
        <SetDetailSheet
          open={detailOpen}
          onOpenChange={setDetailOpen}
          set={current}
          device={setDevice(current, storages)}
          onEdit={() => {
            updateSetSheet({
              open: true,
              set: current,
            });
            void setSelectedId("");
          }}
          onDelete={() => {
            updateRemoveSet({
              open: true,
              set: current,
              busy: false,
              error: "",
            });
          }}
        />
      ) : null}
      <StorageSheet
        open={storageDialog.open}
        onOpenChange={(v) =>
          updateStorageDialog((d) => {
            d.open = v;
          })
        }
        storage={storageDialog.storage}
        onSaved={() => {
          void qc.invalidateQueries({
            queryKey: ["backups"],
          });
        }}
      />
      <SetSheet
        open={setSheet.open}
        onOpenChange={(v) =>
          updateSetSheet((d) => {
            d.open = v;
          })
        }
        set={setSheet.set}
        storages={storages}
        onSaved={savedSet}
      />
      <ConfirmDialog
        open={removeSet.open}
        onOpenChange={(v) =>
          updateRemoveSet((d) => {
            d.open = v;
          })
        }
        title={t("backups.set.deleteTitle", {
          name: removeSet.set?.name ?? "",
        })}
        message={
          removeSet.set && setDevice(removeSet.set, storages)
            ? t("backups.device.deleteWarn")
            : t("backups.set.deleteWarn")
        }
        confirmText={removeSet.set?.name}
        busy={removeSet.busy}
        error={removeSet.error}
        onConfirm={doRemoveSet}
      />
      <ConfirmDialog
        open={removeStorage.open}
        onOpenChange={(v) =>
          updateRemoveStorage((d) => {
            d.open = v;
          })
        }
        title={t("backups.storage.deleteTitle", {
          name: removeStorage.storage?.name ?? "",
        })}
        message={t("backups.storage.deleteWarn")}
        busy={removeStorage.busy}
        error={removeStorage.error}
        onConfirm={doRemoveStorage}
      />
    </>
  );
}
