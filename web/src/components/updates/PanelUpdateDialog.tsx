import { useEffect, useEffectEvent } from "react";
import { useTranslation } from "react-i18next";
import { Check, Circle, CircleAlert } from "lucide-react";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { LinkButton } from "@/components/kit/link-button";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { notifyAction, notifyError } from "@/composables/feedback";
import { useJobLog } from "@/composables/jobs";
import { LOCAL_NODE, useNode } from "@/composables/node";
import { useStore } from "@/lib/store";
import { cn } from "@/lib/utils";
import { finished, hidePanelRun, panelRun, type PanelRun } from "./panelUpdate";

type StepState = "done" | "active" | "waiting" | "failed";

function Step({ state, label, hint }: { state: StepState; label: string; hint?: string }) {
  return (
    <li className="flex items-start gap-3" data-state={state}>
      <span className="flex h-5 shrink-0 items-center">
        {state === "active" ? (
          <Spinner />
        ) : state === "done" ? (
          <Check className="text-success size-4" />
        ) : state === "failed" ? (
          <CircleAlert className="text-destructive size-4" />
        ) : (
          <Circle className="text-muted-foreground size-4" />
        )}
      </span>
      <div className="flex min-w-0 flex-col gap-0.5">
        <span className={cn("text-sm", state === "waiting" && "text-muted-foreground")}>
          {label}
        </span>
        {hint ? <span className="text-muted-foreground text-sm break-words">{hint}</span> : null}
      </div>
    </li>
  );
}

function Progress({ run }: { run: PanelRun }) {
  const { t } = useTranslation();
  const { lines } = useJobLog(run.jobId);
  const last = lines.at(-1)?.line;
  const over = finished(run.phase);
  const prepare: StepState =
    run.phase === "prepare" ? "active" : run.phase === "failed" ? "failed" : "done";
  const restart: StepState =
    run.phase === "restart"
      ? "active"
      : run.phase === "done"
        ? "done"
        : run.phase === "reverted" || run.phase === "stuck"
          ? "failed"
          : "waiting";
  return (
    <div className="flex flex-col gap-4">
      <ol className="flex flex-col gap-3" aria-live="polite">
        {run.rollback ? null : (
          <Step
            state={prepare}
            label={t("updatesPage.progress.prepare")}
            hint={prepare === "active" ? last || t("updatesPage.progress.prepareHint") : undefined}
          />
        )}
        <Step
          state={restart}
          label={t("updatesPage.progress.restart")}
          hint={restart === "active" ? t("updatesPage.progress.restartHint") : undefined}
        />
      </ol>
      {run.slow && !over ? (
        <Alert variant="warning">
          <CircleAlert />
          <AlertDescription>
            {run.rollback
              ? t("updatesPage.progress.slowRollback")
              : t("updatesPage.progress.slow", { version: run.from })}
          </AlertDescription>
        </Alert>
      ) : null}
      {run.phase === "failed" ? (
        <ErrorAlert>{run.error || t("updatesPage.progress.failed")}</ErrorAlert>
      ) : null}
      {run.phase === "reverted" ? (
        <ErrorAlert>
          {run.rollback
            ? t("updatesPage.progress.rollbackFailed", { version: run.from })
            : t("updatesPage.progress.reverted", { version: run.from })}
        </ErrorAlert>
      ) : null}
      {run.phase === "stuck" ? (
        <ErrorAlert>
          {t(run.rollback ? "updatesPage.progress.stuckRollback" : "updatesPage.progress.stuck")}
        </ErrorAlert>
      ) : null}
    </div>
  );
}

const badTitle = (run: PanelRun) =>
  run.rollback
    ? "updatesPage.progress.rollbackBad"
    : run.phase === "stuck"
      ? "updatesPage.progress.stuckTitle"
      : "updatesPage.progress.badTitle";

export default function PanelUpdateDialog() {
  const { t } = useTranslation();
  const node = useNode();
  const run = useStore(panelRun);
  const phase = run?.phase;
  const local = run?.node === LOCAL_NODE;
  const announce = useEffectEvent(() => {
    if (!run || run.open || !finished(run.phase)) return;
    if (run.phase !== "done") {
      notifyError(
        new Error(run.error || t("updatesPage.progress.badHint", { version: run.from })),
        t(badTitle(run)),
      );
      hidePanelRun();
    } else if (local) {
      notifyAction(t("updatesPage.progress.doneTitle", { version: run.version ?? run.to }), {
        label: t("app.reload"),
        onClick: hidePanelRun,
      });
    }
  });
  useEffect(() => {
    if (phase && finished(phase)) announce();
  }, [phase]);
  if (!run) return null;
  const over = finished(run.phase);
  const title =
    run.phase === "done"
      ? t("updatesPage.progress.doneTitle", { version: run.version ?? run.to })
      : over
        ? t(badTitle(run))
        : t(run.rollback ? "updatesPage.progress.rollbackTitle" : "updatesPage.progress.title", {
            version: run.to,
          });
  const description =
    run.phase === "done"
      ? local
        ? t("updatesPage.progress.doneHint")
        : t("updatesPage.progress.doneNode")
      : over
        ? t("updatesPage.progress.badHint", { version: run.from })
        : t("updatesPage.progress.hint");
  return (
    <Dialog open={run.open && node === run.node} onOpenChange={(v) => !v && hidePanelRun()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <Progress run={run} />
        <DialogFooter>
          {run.jobId && run.phase !== "restart" && run.phase !== "done" ? (
            <LinkButton variant="outline" to={`/jobs/${run.jobId}`} onClick={hidePanelRun}>
              {t("updatesPage.jobLog")}
            </LinkButton>
          ) : null}
          <Button variant={over ? "default" : "outline"} onClick={hidePanelRun}>
            {run.phase === "done" && local
              ? t("app.reload")
              : over
                ? t("common.close")
                : t("updatesPage.progress.hide")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
