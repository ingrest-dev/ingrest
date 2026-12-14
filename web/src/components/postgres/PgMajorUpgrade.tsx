import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { ArchiveRestore, CircleAlert, Rocket, Undo2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  checkPgMajorUpgrade,
  keepPgMajor,
  rollbackPgMajor,
  upgradePgMajor,
  type PgInstance,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemFooter,
  ItemMedia,
  ItemTitle,
} from "@/components/ui/item";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { describeError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { formatBytes } from "./pg";

type Props = {
  instance: PgInstance;
};
export default function PgMajorUpgrade({ instance }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const majors = instance.majors ?? [];
  const [picked, setTarget] = useState(majors.at(-1) ?? 0);
  const target = majors.includes(picked) ? picked : (majors.at(-1) ?? 0);
  const majorOptions = majors.map((m) => ({
    value: m,
    label: `PostgreSQL ${m}`,
  }));
  const [open, setOpen] = useState(false);
  const check = useQuery({
    queryKey: ["pg-major-check", id, target],
    queryFn: async () =>
      (
        await checkPgMajorUpgrade({
          path: {
            id: id,
          },
          query: {
            major: target,
          },
        })
      ).data,
    enabled: open,
    staleTime: 0,
  });
  const ready = !!check.data && !check.data.problems.length;
  const [job, setJob] = useState<string>();
  const [running, setRunning] = useState(false);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  function refresh() {
    setRunning(false);
    void qc.invalidateQueries({
      queryKey: ["postgres"],
    });
    void qc.invalidateQueries({
      queryKey: ["pg-settings", id],
    });
  }
  async function start() {
    setBusy("upgrade");
    setError("");
    try {
      const { data } = await withSudo(() =>
        upgradePgMajor({
          path: {
            id: id,
          },
          body: {
            major: target,
          },
        }),
      );
      setJob(data.job_id);
      setRunning(true);
      setOpen(false);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  const [confirmRollback, setConfirmRollback] = useState(false);
  const [confirmKeep, setConfirmKeep] = useState(false);
  async function rollback() {
    setBusy("rollback");
    setError("");
    try {
      const { data } = await withSudo(() =>
        rollbackPgMajor({
          path: {
            id: id,
          },
        }),
      );
      setJob(data.job_id);
      setRunning(true);
      setConfirmRollback(false);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  async function keep() {
    setBusy("keep");
    setError("");
    try {
      await withSudo(() =>
        keepPgMajor({
          path: {
            id: id,
          },
        }),
      );
      setConfirmKeep(false);
      setJob(undefined);
      notifySuccess(
        t("postgres.major.kept", {
          v: instance.major,
        }),
      );
      refresh();
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      {instance.previous ? (
        <Item variant="outline" className="items-start">
          <ItemMedia variant="icon">
            <ArchiveRestore />
          </ItemMedia>
          <ItemContent className="min-w-0">
            <ItemTitle>
              {t("postgres.major.previousTitle", {
                from: instance.previous.major,
                to: instance.major,
              })}
            </ItemTitle>
            <ItemDescription className="text-xs text-pretty">
              {t("postgres.major.previousHint", {
                volume: instance.previous.volume,
                v: instance.previous.major,
              })}
            </ItemDescription>
          </ItemContent>
          <ItemActions className="flex-wrap">
            <Button
              size="sm"
              variant="outline"
              disabled={!!busy || running}
              onClick={() => {
                setConfirmRollback(true);
              }}
            >
              <Undo2 />
              {t("postgres.major.rollback", {
                v: instance.previous.major,
              })}
            </Button>
            <Button
              size="sm"
              disabled={!!busy || running}
              onClick={() => {
                setConfirmKeep(true);
              }}
            >
              {t("postgres.major.keep")}
            </Button>
          </ItemActions>
          {job ? (
            <ItemFooter className="block">
              <JobLog jobId={job} maxHeight="280px" onFinished={refresh} />
            </ItemFooter>
          ) : null}
        </Item>
      ) : instance.kind === "managed" && (majors.length || job) ? (
        <Item variant="outline" className="items-start">
          <ItemMedia variant="icon">
            <Rocket />
          </ItemMedia>
          <ItemContent className="min-w-0">
            <ItemTitle>{t("postgres.major.title")}</ItemTitle>
            <ItemDescription className="text-xs text-pretty">
              {t("postgres.major.hint")}
            </ItemDescription>
          </ItemContent>
          {majors.length ? (
            <ItemActions className="flex-wrap">
              {majors.length > 1 ? (
                <SegmentedControl
                  value={target}
                  onValueChange={setTarget}
                  options={majorOptions}
                  size="sm"
                />
              ) : null}
              <Button
                size="sm"
                disabled={running || instance.state !== "running"}
                onClick={() => {
                  setOpen(true);
                }}
              >
                {t("postgres.major.upgradeTo", {
                  v: target,
                })}
              </Button>
            </ItemActions>
          ) : null}
          {job ? (
            <ItemFooter className="block">
              <JobLog jobId={job} maxHeight="280px" onFinished={refresh} />
            </ItemFooter>
          ) : null}
        </Item>
      ) : null}
      {error && !open ? <ErrorAlert>{error}</ErrorAlert> : null}
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-[520px]">
          <DialogHeader>
            <DialogTitle>
              {t("postgres.major.dialogTitle", {
                from: instance.major,
                to: target,
              })}
            </DialogTitle>
            <DialogDescription className="text-pretty">
              {t("postgres.major.dialogHint")}
            </DialogDescription>
          </DialogHeader>
          {check.isPending ? (
            <Skeleton className="h-28" />
          ) : check.isError ? (
            <ErrorAlert>{describeError(check.error)}</ErrorAlert>
          ) : check.data ? (
            <div className="flex flex-col gap-3 text-xs">
              <div className="grid grid-cols-3 gap-2">
                <div className="flex flex-col rounded-lg border px-3 py-2">
                  <span className="text-muted-foreground text-xs">{t("postgres.major.data")}</span>
                  <span className="font-medium tabular-nums">
                    {formatBytes(check.data.data_size)}
                  </span>
                </div>
                <div className="flex flex-col rounded-lg border px-3 py-2">
                  <span className="text-muted-foreground text-xs">
                    {t("postgres.major.needed")}
                  </span>
                  <span className="font-medium tabular-nums">{formatBytes(check.data.needed)}</span>
                </div>
                <div className="flex flex-col rounded-lg border px-3 py-2">
                  <span className="text-muted-foreground text-xs">{t("postgres.major.free")}</span>
                  <span
                    className={cn([
                      "font-medium tabular-nums",
                      check.data.free < check.data.needed && "text-destructive-fg",
                    ])}
                  >
                    {formatBytes(check.data.free)}
                  </span>
                </div>
              </div>
              {check.data.extensions.length ? (
                <span className="text-muted-foreground text-xs">
                  {t("postgres.major.extensions", {
                    list: check.data.extensions.join(", "),
                  })}
                </span>
              ) : null}
              <ul className="text-muted-foreground flex list-disc flex-col gap-1 pl-4 text-xs">
                <li>{t("postgres.major.stepDowntime")}</li>
                <li>{t("postgres.major.stepKeep")}</li>
                <li>{t("postgres.major.stepBackup")}</li>
                {check.data.pitr ? (
                  <>
                    <li>{t("postgres.major.stepPitr")}</li>
                    <li>{t("postgres.major.stepPitrOld")}</li>
                    <li>{t("postgres.major.stepPitrRollback")}</li>
                  </>
                ) : null}
                <li>{t("postgres.major.stepApps")}</li>
                {(check.data.notes ?? []).map((n) => (
                  <li key={n}>{n}</li>
                ))}
              </ul>
              {check.data.problems.length ? (
                <Alert variant="destructive">
                  <CircleAlert />
                  <AlertDescription className="flex flex-col">
                    {check.data.problems.map((p) => (
                      <span key={p}>{p}</span>
                    ))}
                  </AlertDescription>
                </Alert>
              ) : null}
            </div>
          ) : null}
          {error ? <ErrorAlert>{error}</ErrorAlert> : null}
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setOpen(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button disabled={!ready || busy === "upgrade"} onClick={start}>
              {busy === "upgrade" ? <Spinner /> : null}
              {t("postgres.major.upgradeTo", {
                v: target,
              })}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={confirmRollback}
        onOpenChange={setConfirmRollback}
        title={t("postgres.major.rollbackTitle", {
          v: instance.previous?.major ?? "",
        })}
        message={t("postgres.major.rollbackHint", {
          v: instance.major,
        })}
        confirmText={instance.name}
        action={t("postgres.major.rollback", {
          v: instance.previous?.major ?? "",
        })}
        busy={busy === "rollback"}
        error={error}
        onConfirm={rollback}
      />
      <ConfirmDialog
        open={confirmKeep}
        onOpenChange={setConfirmKeep}
        title={t("postgres.major.keepTitle", {
          v: instance.major,
        })}
        message={t("postgres.major.keepHint", {
          volume: instance.previous?.volume ?? "",
          v: instance.previous?.major ?? "",
        })}
        action={t("postgres.major.keep")}
        busy={busy === "keep"}
        error={error}
        onConfirm={keep}
      />
    </>
  );
}
