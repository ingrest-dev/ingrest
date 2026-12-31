import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { ArrowRight, CircleAlert, RefreshCw } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { checkContainerUpdates, updateContainer } from "@/api/gen";
import JobLog from "@/components/JobLog";
import UpdatePolicy, { UpdateNotes, shortDigest } from "@/components/containers/UpdatePolicy";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { atNode } from "@/composables/node";
import { withSudo } from "@/composables/sudo";
import { updatesQuery } from "./ctr";

type Props = {
  only?: string;
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function UpdatesDialog({ only, open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const updates = useQuery({
    ...updatesQuery(),
    enabled: open,
  });
  const pending = (updates.data?.items ?? []).filter(
    (i) => i.status === "update" || i.status === "pulled",
  );
  const failed = (updates.data?.items ?? []).filter((i) => i.status === "error");
  const [selected, setSelected] = useState(new Set<string>());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [checkJob, setCheckJob] = useState<string>();
  const [snapshot, setSnapshot] = useState(true);
  const data = updates.data;
  const [seen, setSeen] = useState<{ open: boolean; data: typeof data } | null>(null);
  if (!seen || seen.open !== open || seen.data !== data) {
    setSeen({ open, data });
    let next = selected;
    if (seen && seen.open !== open && open) {
      setError("");
      setCheckJob(undefined);
      next = new Set();
    }
    if (open && !next.size)
      next = new Set(
        pending
          .filter((i) => i.updatable && (!only || i.id === only || i.name === only))
          .map((i) => i.id),
      );
    if (next !== selected) setSelected(next);
  }
  function toggle(id: string, on: boolean | "indeterminate") {
    const next = new Set(selected);
    if (on === true) next.add(id);
    else next.delete(id);
    setSelected(next);
  }
  async function check() {
    try {
      setCheckJob((await checkContainerUpdates()).data.job_id);
    } catch (err) {
      notifyError(err);
    }
  }
  function checked() {
    void qc.invalidateQueries({
      queryKey: ["container-updates"],
    });
  }
  function parts(image: string) {
    const at = image.lastIndexOf(":");
    return at > image.lastIndexOf("/")
      ? {
          repo: image.slice(0, at),
          tag: image.slice(at + 1),
        }
      : {
          repo: image,
          tag: "latest",
        };
  }
  async function apply() {
    setBusy(true);
    setError("");
    const seen = new Set<string>();
    const ids = pending.filter((i) => {
      if (!selected.has(i.id)) return false;
      if (!i.stack || !i.service) return true;
      const key = `${i.runtime}/${i.stack}/${i.stack_dir ?? ""}/${i.service}`;
      if (seen.has(key)) return false;
      seen.add(key);
      return true;
    });
    const at = atNode();
    try {
      let n = 0;
      for (const it of ids) {
        await withSudo(() =>
          updateContainer({
            ...at,
            path: {
              id: it.id,
            },
            body: {
              snapshot: snapshot,
              ...(it.kind === "digest" ? { digest: true } : { tag: it.target_tag }),
            },
          }),
        );
        n++;
      }
      notifySuccess(t("updates.started", { count: n }));
      onOpenChange?.(false);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[620px]">
        <DialogHeader>
          <DialogTitle>{t("updates.title")}</DialogTitle>
          <DialogDescription>
            {t("updates.hint")}{" "}
            {updates.data?.checked_at
              ? t("updates.lastCheck", {
                  at: formatRelative(updates.data.checked_at),
                })
              : t("updates.never")}
          </DialogDescription>
        </DialogHeader>
        {!!updates.data?.warnings?.length && (
          <Alert>
            <CircleAlert />
            <AlertTitle>{t("updates.unread")}</AlertTitle>
            <AlertDescription>
              {updates.data.warnings.map((w) => (
                <p key={w} className="font-mono text-xs break-all">
                  {w}
                </p>
              ))}
            </AlertDescription>
          </Alert>
        )}
        {checkJob && (
          <div className="rounded-lg border p-3">
            <JobLog jobId={checkJob} maxHeight="160px" onFinished={checked} />
          </div>
        )}
        <div className="flex max-h-[50vh] flex-col overflow-auto rounded-lg border">
          {updates.isPending
            ? Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                <Skeleton key={i} className="m-3 h-10" />
              ))
            : !pending.length && <EmptyRow>{t("updates.none")}</EmptyRow>}
          {pending.map((it) => (
            <div
              key={it.id}
              className="border-accent flex flex-wrap items-start gap-3 border-b px-3.5 py-3 last:border-b-0"
            >
              <Checkbox
                checked={selected.has(it.id)}
                disabled={!it.updatable}
                aria-label={it.name}
                onCheckedChange={(v) => toggle(it.id, v)}
                className="mt-0.5"
              />
              <div className="flex min-w-[180px] flex-1 flex-col gap-0.5">
                <span className="flex items-center gap-1.5 text-sm font-medium">
                  <RuntimeIcon
                    kind={it.runtime}
                    className="text-muted-foreground size-3.5 shrink-0"
                  />
                  <span className="truncate">{it.name}</span>
                  {it.stack && (
                    <span className="text-muted-foreground truncate text-xs font-normal">
                      {"· "}
                      {it.stack}
                    </span>
                  )}
                </span>
                <span
                  title={it.image}
                  className="text-muted-foreground flex flex-wrap items-center gap-1.5 font-mono text-xs"
                >
                  {it.kind !== "digest" ? (
                    <>
                      <span className="min-w-0 truncate">{parts(it.image).repo}:</span>
                      <span className="line-through">{parts(it.image).tag}</span>
                      <ArrowRight className="size-3" />
                      <span className="text-foreground font-medium">{it.target_tag}</span>
                    </>
                  ) : (
                    <>
                      <span className="min-w-0 truncate">
                        {parts(it.image).repo}:{parts(it.image).tag}
                      </span>
                      <span className="line-through">{shortDigest(it.local_digest)}</span>
                      <ArrowRight className="size-3" />
                      <span className="text-foreground font-medium">
                        {shortDigest(it.remote_digest)}
                      </span>
                    </>
                  )}
                  {it.status === "pulled" && (
                    <span className="font-sans">
                      {"· "}
                      {t("updates.pulled")}
                    </span>
                  )}
                </span>
                {!it.updatable && it.reason && (
                  <span className="text-muted-foreground text-sm">{it.reason}</span>
                )}
                <UpdateNotes item={it} className="text-sm" />
              </div>
              {it.updatable && <UpdatePolicy item={it} window={updates.data?.window} />}
            </div>
          ))}
        </div>
        {failed.length > 0 && (
          <details className="text-xs">
            <summary className="text-muted-foreground cursor-pointer">
              {t("updates.failed", { count: failed.length })}
            </summary>
            <ul className="mt-2 flex flex-col gap-1">
              {failed.map((it) => (
                <li key={it.id} className="flex items-baseline gap-2">
                  <span className="min-w-0 font-medium wrap-anywhere">{it.name}</span>
                  <span className="text-destructive-fg min-w-0 break-words">{it.error}</span>
                </li>
              ))}
            </ul>
          </details>
        )}
        {pending.length > 0 && (
          <label className="flex items-start gap-2.5 text-xs">
            <Checkbox
              checked={snapshot}
              onCheckedChange={(v) => setSnapshot(v === true)}
              className="mt-0.5"
            />
            <span className="flex flex-col gap-0.5">
              <span className="font-medium">{t("updates.snapshot")}</span>
              <span className="text-muted-foreground text-sm">{t("updates.snapshotHint")}</span>
            </span>
          </label>
        )}
        {error && <ErrorAlert>{error}</ErrorAlert>}
        <DialogFooter className="sm:justify-between">
          <Button variant="ghost" disabled={!!checkJob && !updates.isFetching} onClick={check}>
            <RefreshCw />
            {t("updates.checkNow")}
          </Button>
          <div className="flex flex-col-reverse gap-2 sm:flex-row">
            <Button
              variant="outline"
              onClick={() => {
                onOpenChange?.(false);
              }}
            >
              {t("updates.later")}
            </Button>
            <Button disabled={!selected.size || busy} onClick={apply}>
              {busy && <Spinner />}
              {selected.size ? t("updates.applyN", { n: selected.size }) : t("updates.apply")}
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
