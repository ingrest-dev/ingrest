import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import EmptyRow from "@/components/EmptyRow";
import { HardDrive, RotateCcw, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deleteSafetySnapshot,
  getSafetySnapshots,
  restoreSafetySnapshot,
  type SafetySnapshot,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { formatBytes } from "@/components/containers/ctr";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

type Props = Record<string, never>;
export default function SafetyCard(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const data = useQuery({
    queryKey: ["backups", "safety"],
    queryFn: async () => (await getSafetySnapshots()).data,
  });
  const snaps = data.data?.snapshots ?? [];
  const [restore, updateRestore] = useImmer({
    open: false,
    snap: null as SafetySnapshot | null,
    volume: "",
    mode: "new" as "new" | "original",
    name: "",
    busy: false,
    error: "",
    job: "",
  });
  const [remove, updateRemove] = useImmer({
    open: false,
    snap: null as SafetySnapshot | null,
    busy: false,
    error: "",
  });
  function reason(r: string) {
    const [kind, ...rest] = r.split(":");
    const target = rest.join(":");
    if (kind === "update" || kind === "stack")
      return t(`backups.safety.reasons.${kind}`, {
        target,
      });
    return r || "—";
  }
  function openRestore(snap: SafetySnapshot, volume: string) {
    updateRestore({
      open: true,
      snap,
      volume,
      mode: "new",
      name: "",
      busy: false,
      error: "",
      job: "",
    });
  }
  const defaultName = `${restore.volume.split("/").slice(1).join("/")}-restored-${restore.snap?.short_id ?? ""}`;
  async function doRestore() {
    const r = restore;
    if (!r.snap) return;
    const snapId = r.snap.id;
    updateRestore((d) => {
      d.busy = true;
    });
    updateRestore((d) => {
      d.error = "";
    });
    try {
      const { data } = await withSudo(() =>
        restoreSafetySnapshot({
          path: {
            snapshot: snapId,
          },
          body: {
            volume: r.volume,
            mode: r.mode,
            name: r.mode === "new" ? r.name.trim() || undefined : undefined,
          },
        }),
      );
      updateRestore((d) => {
        d.job = data.job_id;
      });
    } catch (err) {
      updateRestore((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateRestore((d) => {
        d.busy = false;
      });
    }
  }
  async function doRemove() {
    const r = remove;
    if (!r.snap) return;
    const snapId = r.snap.id;
    updateRemove((d) => {
      d.busy = true;
    });
    updateRemove((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        deleteSafetySnapshot({
          path: {
            snapshot: snapId,
          },
        }),
      );
      updateRemove((d) => {
        d.open = false;
      });
      void qc.invalidateQueries({
        queryKey: ["backups", "safety"],
      });
    } catch (err) {
      updateRemove((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateRemove((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      <div className="flex flex-col gap-3">
        <p className="text-muted-foreground px-1 text-sm">
          {t("backups.safety.hint")}{" "}
          {data.data?.size ? (
            <>
              {"· "}
              {formatBytes(data.data.size)}
            </>
          ) : null}
        </p>
        <ListCard>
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
                  <TableHead className="pl-4">{t("backups.safety.when")}</TableHead>
                  <TableHead>{t("backups.safety.reason")}</TableHead>
                  <TableHead>{t("backups.safety.volumes")}</TableHead>
                  <TableHead>{t("backups.safety.size")}</TableHead>
                  <TableHead className="w-12 pr-4" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {snaps.map((s) => (
                  <TableRow key={s.id}>
                    <TableCell className="pl-4">
                      <div className="flex flex-col gap-0.5">
                        <span title={formatDate(s.time)} className="text-xs">
                          {formatRelative(s.time)}
                        </span>
                        <span className="text-muted-foreground font-mono text-xs">
                          {s.short_id}
                        </span>
                      </div>
                    </TableCell>
                    <TableCell>
                      <Badge variant="secondary">{reason(s.reason)}</Badge>
                    </TableCell>
                    <TableCell>
                      <div className="flex flex-wrap gap-1.5">
                        {s.volumes.map((v) => (
                          <Button
                            key={v.runtime + v.name}
                            variant="outline"
                            size="sm"
                            title={t("backups.safety.restore")}
                            onClick={() => {
                              openRestore(s, `${v.runtime}/${v.name}`);
                            }}
                            className="font-mono"
                          >
                            <RuntimeIcon kind={v.runtime} className="size-3" />
                            {v.name}
                            <RotateCcw className="text-muted-foreground size-3" />
                          </Button>
                        ))}
                      </div>
                    </TableCell>
                    <TableCell className="text-muted-foreground text-xs whitespace-nowrap tabular-nums">
                      {formatBytes(s.total)}
                      {" · +"}
                      {formatBytes(s.added)}
                    </TableCell>
                    <TableCell className="pr-4">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("common.delete")}
                        onClick={() => {
                          updateRemove({
                            open: true,
                            snap: s,
                            busy: false,
                            error: "",
                          });
                        }}
                      >
                        <Trash2 />
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </ListCard>
      </div>
      <Dialog
        open={restore.open}
        onOpenChange={(v) =>
          updateRestore((d) => {
            d.open = v;
          })
        }
      >
        <DialogContent className="sm:max-w-[520px]">
          <DialogHeader>
            <DialogTitle>
              {t("backups.safety.restoreTitle", {
                volume: restore.volume.split("/").slice(1).join("/"),
              })}
            </DialogTitle>
            <DialogDescription>
              {t("backups.safety.restoreHint", {
                when: restore.snap ? formatDate(restore.snap.time) : "",
              })}
            </DialogDescription>
          </DialogHeader>
          {restore.job ? (
            <JobLog jobId={restore.job} maxHeight="40vh" />
          ) : (
            <div className="flex flex-col gap-4">
              <SegmentedControl
                value={restore.mode}
                onValueChange={(v) =>
                  updateRestore((d) => {
                    d.mode = v;
                  })
                }
                full
                options={[
                  {
                    value: "new",
                    label: t("backups.safety.modes.new"),
                  },
                  {
                    value: "original",
                    label: t("backups.safety.modes.original"),
                  },
                ]}
              />
              {restore.mode === "new" ? (
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="safety-name">{t("backups.safety.name")}</Label>
                  <Input
                    className="font-mono"
                    id="safety-name"
                    value={restore.name}
                    onChange={(e) =>
                      updateRestore((d) => {
                        d.name = e.target.value;
                      })
                    }
                    placeholder={defaultName}
                    maxLength={128}
                  />
                  <span className="text-muted-foreground text-sm">
                    {t("backups.safety.newHint")}
                  </span>
                </div>
              ) : (
                <Alert variant="warning">
                  <HardDrive />
                  <AlertDescription>{t("backups.safety.originalHint")}</AlertDescription>
                </Alert>
              )}
              {restore.error ? <ErrorAlert>{restore.error}</ErrorAlert> : null}
            </div>
          )}
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                updateRestore((d) => {
                  d.open = false;
                });
              }}
            >
              {restore.job ? t("common.close") : t("common.cancel")}
            </Button>
            {!restore.job ? (
              <Button
                variant={restore.mode === "original" ? "destructive" : "default"}
                disabled={restore.busy}
                onClick={doRestore}
              >
                {restore.busy ? <Spinner swap /> : <RotateCcw />}
                {t("backups.safety.restore")}
              </Button>
            ) : null}
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={remove.open}
        onOpenChange={(v) =>
          updateRemove((d) => {
            d.open = v;
          })
        }
        title={t("backups.safety.deleteTitle", {
          id: remove.snap?.short_id ?? "",
        })}
        message={t("backups.safety.deleteHint")}
        busy={remove.busy}
        error={remove.error}
        onConfirm={doRemove}
      />
    </>
  );
}
