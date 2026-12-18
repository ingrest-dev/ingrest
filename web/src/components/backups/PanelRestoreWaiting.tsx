import { useTranslation } from "react-i18next";
import { useEffect, useEffectEvent, useRef, useState } from "react";
import { ExternalLink, TriangleAlert } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { getAuthStatus, getBackups } from "@/api/gen";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import { Alert, AlertAction, AlertDescription } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import type { PanelRestoreApplied } from "@/components/backups/PanelRestoreReport";
import { backupPanelUrl, clearPanelRestore } from "@/composables/panelRestore";
import { endSession } from "@/composables/signOut";
import { useRouter } from "@/lib/nav";
import { refreshSession } from "@/session";

export const restoreTiming = { poll: 2000, slow: 15 * 60_000 };

type Phase = "watch" | "jobFailed";

type Props = {
  applied: PanelRestoreApplied;
  onBack: () => void;
};

export type RestoreOutcome = "pending" | "login" | "done";

export interface RestoreWatch {
  restarted: boolean;
  restartedAt: number;
  jobDoneAt: number;
  fails: number;
}

type Marked = { set_id?: string; snapshot?: string; at?: string } | undefined;

export async function restoreOutcome(
  applied: PanelRestoreApplied,
  watch: RestoreWatch,
): Promise<RestoreOutcome> {
  const before = applied.before;
  let status;
  try {
    status = (await getAuthStatus()).data;
  } catch {
    watch.fails++;
    if (!before.instance && watch.fails >= 2) watch.restarted = true;
    return "pending";
  }
  watch.fails = 0;
  if (status.instance && before.instance && status.instance !== before.instance)
    watch.restarted = true;
  if (watch.restarted) {
    watch.restartedAt ||= Date.now();
    if (!status.authenticated) return "login";
  } else if (!watch.jobDoneAt || !status.authenticated) return "pending";
  const r = applied.report;
  const ours = (x: Marked, at?: string) =>
    !!x &&
    x.at !== at &&
    (!x.set_id || (x.set_id === r.set_id && x.snapshot === r.snapshot.slice(0, 8)));
  try {
    const b = (await getBackups()).data;
    if (ours(b.restore_failed, before.failed)) return "done";
    if (watch.restarted && b.restore_hold?.set_id && ours(b.restore_hold, before.hold))
      return "done";
  } catch {
    return "pending";
  }
  return "pending";
}

export default function PanelRestoreWaiting({ applied, onBack }: Props) {
  const { t } = useTranslation();
  const router = useRouter();
  const qc = useQueryClient();
  const [phase, setPhase] = useState<Phase>("watch");
  const [restarting, setRestarting] = useState(false);
  const [slow, setSlow] = useState(false);
  const watchRef = useRef<RestoreWatch>({
    restarted: false,
    restartedAt: 0,
    jobDoneAt: 0,
    fails: 0,
  });
  const url = applied.keepAddress
    ? ""
    : backupPanelUrl(applied.report.listen, applied.report.entry_path);
  const moved = !applied.keepAddress;
  const finish = useEffectEvent(async (outcome: RestoreOutcome) => {
    if (outcome === "login") {
      if (moved) return false;
      endSession(router.replace);
      return true;
    }
    clearPanelRestore();
    qc.removeQueries({ queryKey: ["panel-restore"] });
    await refreshSession().catch(() => undefined);
    await qc.resetQueries();
    void router.replace("/backups");
    return true;
  });
  useEffect(() => {
    if (phase !== "watch") return;
    const watch = watchRef.current;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const tick = async () => {
      const outcome = await restoreOutcome(applied, watch);
      if (stopped) return;
      if (watch.restarted || watch.fails > 0) setRestarting(true);
      if (outcome !== "pending" && (await finish(outcome))) return;
      const from = watch.restartedAt || watch.jobDoneAt || applied.at;
      if (from && Date.now() - from > restoreTiming.slow) setSlow(true);
      timer = setTimeout(() => void tick(), restoreTiming.poll);
    };
    timer = setTimeout(() => void tick(), restoreTiming.poll);
    return () => {
      stopped = true;
      clearTimeout(timer);
    };
  }, [phase, applied]);
  return (
    <ListCard
      title={t("backups.panelRestore.waiting.title")}
      description={t("backups.panelRestore.waiting.hint")}
    >
      <div className="flex flex-col gap-4 p-4">
        <JobLog
          jobId={applied.job}
          maxHeight="30vh"
          onFinished={(s) => {
            if (s === "succeeded") {
              watchRef.current.jobDoneAt ||= Date.now();
              setRestarting(true);
              return;
            }
            clearPanelRestore();
            setPhase("jobFailed");
          }}
        />
        {restarting && phase === "watch" && (
          <output className="flex items-center gap-2 text-sm">
            <Spinner />
            {t("backups.panelRestore.waiting.restarting")}
          </output>
        )}
        {moved && phase !== "jobFailed" && (
          <Alert>
            <ExternalLink />
            <AlertDescription>
              {url
                ? t("backups.panelRestore.waiting.moved", { url })
                : t("backups.panelRestore.waiting.movedListen", { listen: applied.report.listen })}
            </AlertDescription>
            {url ? (
              <AlertAction>
                <Button
                  variant="outline"
                  render={<a href={url} target="_blank" rel="noopener noreferrer" />}
                  nativeButton={false}
                >
                  {t("backups.panelRestore.waiting.open")}
                </Button>
              </AlertAction>
            ) : null}
          </Alert>
        )}
        {slow && phase === "watch" && (
          <Alert variant="warning">
            <TriangleAlert />
            <AlertDescription>{t("backups.panelRestore.waiting.slow")}</AlertDescription>
            <AlertAction>
              <LinkButton variant="outline" to="/backups">
                {t("backups.panelRestore.waiting.openBackups")}
              </LinkButton>
            </AlertAction>
          </Alert>
        )}
        {phase === "jobFailed" && (
          <div className="flex justify-end">
            <Button variant="outline" onClick={onBack}>
              {t("backups.panelRestore.waiting.back")}
            </Button>
          </div>
        )}
      </div>
    </ListCard>
  );
}
