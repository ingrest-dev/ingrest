import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useImmer } from "use-immer";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Folder, FolderOpen, HardDrive, RotateCcw } from "lucide-react";
import {
  deleteBackupRestoreCopy,
  deleteSafetySnapshot,
  getJob,
  getSafetySnapshots,
  listBackupRestoreCopies,
  restoreSafetySnapshot,
  type BackupRestoreCopy,
  type BackupRestoreResult,
  type SafetySnapshot,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import StatusBadge from "@/components/StatusBadge";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { formatBytes } from "@/components/containers/ctr";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  ActionsTrigger,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
} from "@/components/kit/dropdown-menu";
import { LinkButton } from "@/components/kit/link-button";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { TextButton, TextLink } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { formatServerTime } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { ApiError } from "@/api/http";
import { resultLinks } from "./restore";

type SafetyPick = { snap: SafetySnapshot; volume?: string; path?: string };

export default function CopiesTab() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const data = useQuery({
    queryKey: ["backups", "safety"],
    queryFn: async () => (await getSafetySnapshots()).data,
  });
  const copies = useQuery({
    queryKey: ["backup-copies"],
    queryFn: async () => (await listBackupRestoreCopies()).data,
    retry: false,
  });
  const noCopies = copies.error instanceof ApiError && copies.error.status === 404;
  const snaps = data.data?.snapshots ?? [];
  const [restore, setRestore] = useState<SafetyPick | null>(null);
  const [remove, setRemove] = useState<SafetySnapshot | null>(null);
  const [drop, setDrop] = useState<BackupRestoreCopy | null>(null);
  const removing = useSubmit();
  const dropping = useSubmit();
  function reason(r: string) {
    const [kind, ...rest] = r.split(":");
    const target = rest.join(":");
    if (kind === "update" || kind === "stack" || kind === "restore")
      return t(`backups.safety.reasons.${kind}`, { target });
    return r || "—";
  }
  function doRemove() {
    const snap = remove;
    if (!snap) return;
    void removing.run(async () => {
      await withSudo(() => deleteSafetySnapshot({ path: { snapshot: snap.id } }));
      setRemove(null);
      void qc.invalidateQueries({ queryKey: ["backups", "safety"] });
    });
  }
  function doDrop() {
    const copy = drop;
    if (!copy) return;
    void dropping.run(async () => {
      await withSudo(() => deleteBackupRestoreCopy({ path: { id: copy.id } }));
      setDrop(null);
      void qc.invalidateQueries({ queryKey: ["backup-copies"] });
    });
  }
  const list = copies.data?.copies ?? [];
  return (
    <>
      <div className="flex flex-col gap-6">
        <ListCard
          title={t("backups.safety.title")}
          description={
            <>
              {t("backups.safety.hint")}
              {data.data?.size ? ` · ${formatBytes(data.data.size)}` : null}
            </>
          }
        >
          {data.isPending ? (
            <div className="p-4">
              <Skeleton className="h-16" />
            </div>
          ) : data.isError ? (
            <ErrorAlert className="m-4 w-auto">{describeError(data.error)}</ErrorAlert>
          ) : !snaps.length ? (
            <EmptyRow>{t("backups.safety.empty")}</EmptyRow>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("backups.safety.when")}</TableHead>
                  <TableHead className="max-sm:hidden">{t("backups.safety.reason")}</TableHead>
                  <TableHead>{t("backups.safety.volumes")}</TableHead>
                  <TableHead className="max-sm:hidden">{t("backups.safety.size")}</TableHead>
                  <TableHead className="w-12" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {snaps.map((s) => (
                  <TableRow key={s.id}>
                    <TableCell className="max-sm:whitespace-normal">
                      <div className="flex flex-col gap-0.5">
                        <span className="font-medium">{formatServerTime(s.time)}</span>
                        <span className="text-muted-foreground font-mono text-xs">
                          {s.short_id}
                          <span className="sm:hidden"> · {formatBytes(s.total)}</span>
                        </span>
                        <span className="text-muted-foreground text-xs break-words sm:hidden">
                          {reason(s.reason)}
                        </span>
                      </div>
                    </TableCell>
                    <TableCell className="whitespace-normal break-words max-sm:hidden">
                      {reason(s.reason)}
                    </TableCell>
                    <TableCell className="whitespace-normal">
                      <ul className="flex flex-col gap-1">
                        {s.volumes.map((v) => (
                          <li
                            key={v.runtime + v.name}
                            className="flex min-w-0 flex-wrap items-center gap-x-1.5"
                          >
                            <RuntimeIcon kind={v.runtime} className="size-3.5 shrink-0" />
                            <span className="font-mono break-words">{v.name}</span>
                            <TextButton
                              className="shrink-0"
                              onClick={() =>
                                setRestore({ snap: s, volume: `${v.runtime}/${v.name}` })
                              }
                            >
                              {t("backups.safety.restore")}
                            </TextButton>
                          </li>
                        ))}
                        {(s.paths ?? []).map((p) => (
                          <li key={p} className="flex min-w-0 flex-wrap items-center gap-x-1.5">
                            <Folder className="text-muted-foreground size-3.5 shrink-0" />
                            <span className="font-mono break-words">{p}</span>
                            <TextButton
                              className="shrink-0"
                              onClick={() => setRestore({ snap: s, path: p })}
                            >
                              {t("backups.safety.restore")}
                            </TextButton>
                          </li>
                        ))}
                      </ul>
                    </TableCell>
                    <TableCell
                      className="tabular-nums max-sm:hidden"
                      title={t("backups.safety.added", { size: formatBytes(s.added) })}
                    >
                      {formatBytes(s.total)}
                    </TableCell>
                    <TableCell className="pr-3">
                      <DropdownMenu>
                        <ActionsTrigger />
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem
                            variant="destructive"
                            onClick={() => {
                              removing.clear();
                              setRemove(s);
                            }}
                          >
                            {t("common.delete")}
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </ListCard>
        {noCopies ? null : (
          <ListCard
            title={t("backups.copies.title")}
            description={t("backups.copies.hint", { keep: copies.data?.keep ?? 3 })}
          >
            {copies.isPending ? (
              <div className="p-4">
                <Skeleton className="h-12" />
              </div>
            ) : copies.isError ? (
              <ErrorAlert className="m-4 w-auto">{describeError(copies.error)}</ErrorAlert>
            ) : !list.length ? (
              <EmptyRow>{t("backups.copies.empty")}</EmptyRow>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="max-sm:hidden">{t("backups.copies.created")}</TableHead>
                    <TableHead>{t("backups.copies.what")}</TableHead>
                    <TableHead className="max-sm:hidden">{t("backups.copies.size")}</TableHead>
                    <TableHead className="w-20" />
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {list.map((c) => (
                    <TableRow key={c.id}>
                      <TableCell className="max-sm:hidden">
                        <div className="flex flex-col gap-0.5">
                          <span className="font-medium">{formatServerTime(c.created)}</span>
                          {c.running ? (
                            <StatusBadge tone="busy">{t("backups.copies.running")}</StatusBadge>
                          ) : null}
                        </div>
                      </TableCell>
                      <TableCell className="whitespace-normal">
                        <div className="flex min-w-0 flex-col gap-0.5">
                          <span className="flex flex-wrap items-center gap-x-2 gap-y-1 font-medium sm:hidden">
                            {formatServerTime(c.created)} · {c.running ? "—" : formatBytes(c.size)}
                            {c.running ? (
                              <StatusBadge tone="busy">{t("backups.copies.running")}</StatusBadge>
                            ) : null}
                          </span>
                          <span className="break-words">
                            {[
                              c.foreign && c.set_name
                                ? t("backups.copies.foreign", { set: c.set_name })
                                : c.set_name ||
                                  t("backups.copies.unknown", { id: c.id.slice(0, 8) }),
                              c.snapshot,
                            ]
                              .filter(Boolean)
                              .join(" · ")}
                          </span>
                          {c.items.length ? (
                            <span className="text-muted-foreground font-mono break-all">
                              {c.items.join(", ")}
                            </span>
                          ) : null}
                          <span className="text-muted-foreground font-mono break-all">
                            {c.path}
                          </span>
                        </div>
                      </TableCell>
                      <TableCell className="tabular-nums max-sm:hidden">
                        {c.running ? "—" : formatBytes(c.size)}
                      </TableCell>
                      <TableCell className="pr-3">
                        <div className="flex justify-end gap-1">
                          <LinkButton
                            variant="ghost"
                            size="icon-sm"
                            aria-label={t("backups.copies.open")}
                            title={t("backups.copies.open")}
                            to={`/files?path=${encodeURIComponent(c.path)}`}
                          >
                            <FolderOpen />
                          </LinkButton>
                          <DropdownMenu>
                            <ActionsTrigger />
                            <DropdownMenuContent align="end">
                              <DropdownMenuItem
                                variant="destructive"
                                disabled={c.running}
                                onClick={() => {
                                  dropping.clear();
                                  setDrop(c);
                                }}
                              >
                                {t("common.delete")}
                              </DropdownMenuItem>
                            </DropdownMenuContent>
                          </DropdownMenu>
                        </div>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </ListCard>
        )}
      </div>
      <SafetyRestoreDialog pick={restore} onClose={() => setRestore(null)} />
      <ConfirmDialog
        open={!!remove}
        onOpenChange={(v) => {
          if (!v) setRemove(null);
        }}
        title={t("backups.safety.deleteTitle", { id: remove?.short_id ?? "" })}
        message={t("backups.safety.deleteHint")}
        busy={removing.busy}
        error={removing.message}
        onConfirm={doRemove}
      />
      <ConfirmDialog
        open={!!drop}
        onOpenChange={(v) => {
          if (!v) setDrop(null);
        }}
        title={t("backups.copies.deleteTitle")}
        message={t("backups.copies.deleteHint", { path: drop?.path ?? "" })}
        busy={dropping.busy}
        error={dropping.message}
        onConfirm={doDrop}
      />
    </>
  );
}

function SafetyRestoreDialog({ pick, onClose }: { pick: SafetyPick | null; onClose: () => void }) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [kept, setKept] = useState(pick);
  const [state, update] = useImmer({
    mode: "new" as "new" | "original",
    name: "",
    job: "",
    result: null as BackupRestoreResult | null,
  });
  if (pick && pick !== kept) {
    setKept(pick);
    update({ mode: "new", name: "", job: "", result: null });
  }
  const { busy, message, run, clear } = useSubmit();
  const snap = kept?.snap;
  const volumeName = kept?.volume?.split("/").slice(1).join("/") ?? "";
  const defaultName = `${volumeName}-restored-${snap?.short_id ?? ""}`;
  const folder = !!kept?.path;
  function start() {
    if (!kept || !snap) return;
    void run(async () => {
      const { data } = await withSudo(() =>
        restoreSafetySnapshot({
          path: { snapshot: snap.id },
          body: kept.path
            ? { item: `path:${kept.path}`, mode: state.mode }
            : {
                volume: kept.volume,
                mode: state.mode,
                name: state.mode === "new" ? state.name.trim() || undefined : undefined,
              },
        }),
      );
      update((d) => {
        d.job = data.job_id;
      });
    });
  }
  async function finished() {
    for (const key of [["backups", "safety"], ["backup-copies"]])
      void qc.invalidateQueries({ queryKey: key });
    try {
      const res = (await getJob({ path: { id: state.job } })).data.result as
        | BackupRestoreResult
        | undefined;
      update((d) => {
        d.result = res ?? null;
      });
    } catch {
      return;
    }
  }
  return (
    <Dialog
      open={!!pick}
      onOpenChange={(v) => {
        if (!v) {
          clear();
          onClose();
        }
      }}
    >
      <DialogContent className="sm:max-w-[520px]">
        <DialogHeader>
          <DialogTitle className="font-mono break-all">
            {folder
              ? t("backups.safety.restoreFolderTitle", { path: kept?.path ?? "" })
              : t("backups.safety.restoreTitle", { volume: volumeName })}
          </DialogTitle>
          <DialogDescription>
            {t("backups.safety.restoreHint", { when: snap ? formatServerTime(snap.time) : "" })}
          </DialogDescription>
        </DialogHeader>
        {state.job ? (
          <div className="flex min-w-0 flex-col gap-3">
            <JobLog
              serverTime
              jobId={state.job}
              maxHeight="40vh"
              onFinished={() => void finished()}
            />
            {state.result && !state.result.error ? (
              <div className="flex flex-wrap gap-x-3 gap-y-1 text-sm">
                {resultLinks(state.result).map((l) => (
                  <TextLink key={l.to} to={l.to}>
                    {l.label}
                  </TextLink>
                ))}
              </div>
            ) : null}
          </div>
        ) : (
          <div className="flex flex-col gap-4">
            <SegmentedControl
              value={state.mode}
              onValueChange={(v) =>
                update((d) => {
                  d.mode = v;
                })
              }
              full
              options={[
                {
                  value: "new" as const,
                  label: folder ? t("backups.safety.modes.copy") : t("backups.safety.modes.new"),
                },
                {
                  value: "original" as const,
                  label: folder
                    ? t("backups.safety.modes.folder")
                    : t("backups.safety.modes.original"),
                },
              ]}
            />
            {state.mode === "new" && !folder ? (
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="safety-name">{t("backups.safety.name")}</Label>
                <Input
                  className="font-mono"
                  id="safety-name"
                  value={state.name}
                  onChange={(e) =>
                    update((d) => {
                      d.name = e.target.value;
                    })
                  }
                  placeholder={defaultName}
                  maxLength={128}
                />
                <span className="text-muted-foreground text-sm">{t("backups.safety.newHint")}</span>
              </div>
            ) : state.mode === "new" ? (
              <p className="text-muted-foreground text-sm">{t("backups.safety.copyHint")}</p>
            ) : (
              <Alert variant="warning">
                <HardDrive />
                <AlertDescription>
                  {folder ? t("backups.safety.folderHint") : t("backups.safety.originalHint")}
                </AlertDescription>
              </Alert>
            )}
            {message ? <ErrorAlert>{message}</ErrorAlert> : null}
          </div>
        )}
        <DialogFooter>
          <Button
            variant="outline"
            onClick={() => {
              clear();
              onClose();
            }}
          >
            {state.job ? t("common.close") : t("common.cancel")}
          </Button>
          {!state.job ? (
            <Button
              variant={state.mode === "original" ? "destructive" : "default"}
              disabled={busy}
              onClick={start}
            >
              {busy ? <Spinner swap /> : <RotateCcw />}
              {t("backups.safety.restore")}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
