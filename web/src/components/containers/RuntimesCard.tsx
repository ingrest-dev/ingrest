import { useTranslation } from "react-i18next";
import { useState } from "react";
import { tx } from "@/i18n";
import { Dynamic } from "@/lib/dynamic";
import { ArrowUpCircle, Download, RefreshCw, Repeat, ScrollText, ShieldCheck } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { checkRuntimes, getRuntimes, installRuntime, type RuntimeInstall } from "@/api/gen";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { ErrorAlert } from "@/components/kit/alert";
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
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

export default function RuntimesCard() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery({
    queryKey: ["runtimes"],
    queryFn: async () => (await getRuntimes()).data,
  });
  const st = status.data;
  const [checking, setChecking] = useState(false);
  const [target, setTarget] = useState<RuntimeInstall>();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [jobId, setJobId] = useState<string>();
  const actionIcons = {
    install: Download,
    switch: Repeat,
    update: ArrowUpCircle,
  } as const;
  function actionLabel(it: RuntimeInstall) {
    if (!it.action) return "";
    return t(`settings.runtimes.actions.${it.action}`, {
      version: it.latest ?? "",
    });
  }
  const steps = (() => {
    const it = target;
    if (!it?.action) return [];
    const out = [tx(`settings.runtimes.steps.${it.kind}.${it.method}`)];
    if (it.action === "switch")
      out.push(
        t("settings.runtimes.steps.switch", {
          pkg: it.package ?? it.kind,
        }),
      );
    if (it.action !== "install") out.push(tx(`settings.runtimes.steps.restart.${it.kind}`));
    out.push(t("settings.runtimes.steps.keep"));
    return out;
  })();
  async function check() {
    setChecking(true);
    try {
      await checkRuntimes();
      await qc.invalidateQueries({
        queryKey: ["runtimes"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setChecking(false);
    }
  }
  function start(it: RuntimeInstall) {
    setTarget(it);
    setError("");
    setJobId(undefined);
    setOpen(true);
  }
  async function confirm() {
    if (!target || busy) return;
    setBusy(true);
    setError("");
    try {
      const kind = target.kind;
      const res = await withSudo(() =>
        installRuntime({
          path: {
            kind,
          },
        }),
      );
      setJobId(res.data.job_id);
    } catch (err) {
      if (isSudoCanceled(err)) return;
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  function finished() {
    void qc.invalidateQueries({
      queryKey: ["runtimes"],
    });
    void qc.invalidateQueries({
      queryKey: ["nodes"],
    });
  }
  return (
    <>
      <ListCard
        title={t("settings.runtimes.title")}
        description={
          <>
            {st && (
              <>
                {st.os}
                {" · "}
                {st.arch}
                {st.checked_at && (
                  <>
                    {" · "}
                    <span title={formatDate(st.checked_at)}>
                      {t("settings.updates.checked", {
                        when: formatRelative(st.checked_at),
                      })}
                    </span>
                  </>
                )}
              </>
            )}
          </>
        }
        action={
          <Button variant="outline" disabled={checking} onClick={check}>
            {checking ? <Spinner swap /> : <RefreshCw />}
            {t("settings.updates.check")}
          </Button>
        }
      >
        {status.isError ? (
          <div className="p-4">
            <ErrorAlert>{describeError(status.error)}</ErrorAlert>
          </div>
        ) : status.isPending ? (
          <Skeleton className="m-4 h-24" />
        ) : (
          st && (
            <>
              {st.error && <ErrorAlert className="mx-4 mt-4 w-auto">{st.error}</ErrorAlert>}
              {st.items.map((it) => (
                <div
                  key={it.kind}
                  className="flex flex-wrap items-start gap-x-4 gap-y-3 border-b px-4 py-4 last:border-b-0"
                >
                  <span className="bg-muted flex size-9 shrink-0 items-center justify-center rounded-lg">
                    <RuntimeIcon kind={it.kind} className="size-5" />
                  </span>
                  <div className="flex min-w-0 flex-1 basis-60 flex-col gap-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-medium">Docker</span>
                      {it.installed && it.version && (
                        <span className="font-mono text-xs">{it.version}</span>
                      )}
                      {it.source ? (
                        <Badge variant={it.source === it.method ? "secondary" : "warning"}>
                          {t(`settings.runtimes.sources.${it.source}`)}
                        </Badge>
                      ) : (
                        <Badge variant="outline">{t("settings.runtimes.notInstalled")}</Badge>
                      )}
                    </div>
                    <span className="text-muted-foreground text-sm text-pretty">
                      {it.method
                        ? tx(`settings.runtimes.methods.${it.kind}.${it.method}`)
                        : tx(`settings.runtimes.reasons.${it.reason ?? "unsupported_os"}`)}
                      {it.method && it.installed && !it.action && (
                        <>
                          {" · "}
                          {t("settings.runtimes.upToDate")}
                        </>
                      )}
                    </span>
                  </div>
                  {it.action && (
                    <Button
                      variant={it.action === "install" ? "outline" : "default"}
                      onClick={() => {
                        start(it);
                      }}
                    >
                      <Dynamic is={actionIcons[it.action]} />
                      {actionLabel(it)}
                    </Button>
                  )}
                </div>
              ))}
            </>
          )
        )}
      </ListCard>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-[600px]">
          <DialogHeader>
            <DialogTitle>{target ? actionLabel(target) : ""}</DialogTitle>
            <DialogDescription>
              {target
                ? `Docker ${target.version ?? ""} → ${target.latest ?? t("settings.runtimes.latest")}`
                : ""}
            </DialogDescription>
          </DialogHeader>
          {jobId ? (
            <JobLog jobId={jobId} maxHeight="45vh" onFinished={finished} />
          ) : (
            <>
              <ul className="flex flex-col gap-2 rounded-lg border p-3 text-xs">
                {steps.map((s, i) => (
                  <li key={i} className="flex items-start gap-2">
                    <Dynamic
                      is={i === 0 ? ShieldCheck : ScrollText}
                      className="text-muted-foreground mt-0.5 size-3.5 shrink-0"
                    />
                    <span>{s}</span>
                  </li>
                ))}
              </ul>
              {error && <ErrorAlert>{error}</ErrorAlert>}
            </>
          )}
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setOpen(false);
              }}
            >
              {jobId ? t("common.close") : t("common.cancel")}
            </Button>
            {!jobId && target?.action && (
              <Button disabled={busy} onClick={confirm}>
                {busy ? <Spinner swap /> : <Dynamic is={actionIcons[target.action]} />}
                {actionLabel(target)}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
