import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Play, Power, RotateCcw, Square } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  controlRuntime,
  getHostServices,
  rebootHost,
  restartPanel,
  stopPanel,
  type EngineUse,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import SettingRow from "@/components/SettingRow";
import StatusDot from "@/components/StatusDot";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { serviceDialog, type ServiceAction, type ServiceTarget } from "./services";

import { tx } from "@/i18n";
type Props = Record<string, never>;
export default function SettingsServices(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const services = useQuery({
    queryKey: ["system", "services"],
    queryFn: async () => (await getHostServices()).data,
  });
  const facts = services.data;
  const engines = facts?.engines ?? [];
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [pending, setPending] = useState<{
    action: ServiceAction;
    target: ServiceTarget;
  }>();
  const [jobId, setJobId] = useState<string>();
  const dialog =
    pending && facts ? serviceDialog(pending.action, pending.target, facts) : undefined;
  function nameOf(target: ServiceTarget) {
    if (target === "all") return t("settings.services.allName");
    const e = engines.find((x) => x.runtime === target);
    return e?.user
      ? t("settings.services.engineUser", {
          user: e.user,
        })
      : "Docker";
  }
  const title =
    dialog && pending
      ? tx(dialog.title, {
          name: nameOf(pending.target),
        })
      : "";
  const items = (dialog?.items ?? []).map((i) => ({
    text: tx(i.key, i.params ?? {}),
  }));
  function ask(action: ServiceAction, target: ServiceTarget) {
    setPending({
      action,
      target,
    });
    setError("");
    setOpen(true);
  }
  async function startEngine(target: string) {
    setPending({
      action: "start",
      target,
    });
    await run();
  }
  async function run() {
    const p = pending;
    if (!p) return;
    setBusy(true);
    setError("");
    try {
      if (p.target === "panel") {
        await withSudo(() => (p.action === "stop" ? stopPanel() : restartPanel()));
        notifySuccess(
          t(
            p.action === "stop"
              ? "settings.services.panelStopping"
              : "settings.services.panelRestarting",
          ),
        );
      } else if (p.target === "server") {
        await withSudo(() => rebootHost());
        notifySuccess(t("settings.services.rebooting"));
      } else {
        const { data } = await withSudo(() =>
          controlRuntime({
            body: {
              runtime: p.target,
              action: p.action as "start" | "stop" | "restart",
            },
          }),
        );
        setJobId(data.job_id);
      }
      setOpen(false);
    } catch (err) {
      if (isSudoCanceled(err)) return;
      if (open) setError(describeError(err));
      else notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  function finished() {
    void qc.invalidateQueries({
      queryKey: ["system", "services"],
    });
  }
  function engineHint(e: EngineUse) {
    return e.active
      ? t("settings.services.running", {
          running: e.running,
          total: e.containers,
        })
      : t("settings.services.stopped");
  }
  return (
    <>
      <ListCard
        title={t("settings.services.title")}
        description={t("settings.services.description")}
      >
        {services.isPending ? (
          <Skeleton className="m-4 h-32" />
        ) : facts ? (
          <div className="divide-y">
            {engines.map((e) => (
              <SettingRow
                key={e.runtime}
                hint={engineHint(e)}
                label={
                  <span className="flex items-center gap-2">
                    <StatusDot tone={e.active ? "ok" : "off"} />
                    {e.user
                      ? t("settings.services.engineUser", {
                          user: e.user,
                        })
                      : "Docker"}
                  </span>
                }
              >
                <div className="flex flex-wrap gap-2">
                  {!e.active ? (
                    <Button
                      variant="outline"
                      disabled={busy}
                      onClick={() => {
                        void startEngine(e.runtime);
                      }}
                    >
                      <Play />
                      {t("settings.services.start")}
                    </Button>
                  ) : (
                    <>
                      <Button
                        variant="outline"
                        disabled={busy}
                        onClick={() => {
                          ask("restart", e.runtime);
                        }}
                      >
                        <RotateCcw />
                        {t("settings.services.restart")}
                      </Button>
                      <Button
                        variant="outline"
                        disabled={busy}
                        onClick={() => {
                          ask("stop", e.runtime);
                        }}
                      >
                        <Square />
                        {t("settings.services.stop")}
                      </Button>
                    </>
                  )}
                </div>
              </SettingRow>
            ))}
            {engines.length > 1 ? (
              <SettingRow label={t("settings.services.all")} hint={t("settings.services.allHint")}>
                <div className="flex flex-wrap gap-2">
                  <Button
                    variant="outline"
                    disabled={busy}
                    onClick={() => {
                      void startEngine("all");
                    }}
                  >
                    <Play />
                    {t("settings.services.start")}
                  </Button>
                  <Button
                    variant="outline"
                    disabled={busy}
                    onClick={() => {
                      ask("restart", "all");
                    }}
                  >
                    <RotateCcw />
                    {t("settings.services.restart")}
                  </Button>
                  <Button
                    variant="outline"
                    disabled={busy}
                    onClick={() => {
                      ask("stop", "all");
                    }}
                  >
                    <Square />
                    {t("settings.services.stop")}
                  </Button>
                </div>
              </SettingRow>
            ) : null}
            <SettingRow
              label={t("settings.services.panel")}
              hint={
                facts.systemd ? t("settings.services.panelHint") : t("settings.services.noSystemd")
              }
            >
              <div className="flex flex-wrap gap-2">
                <Button
                  variant="outline"
                  disabled={busy || !facts.systemd}
                  onClick={() => {
                    ask("restart", "panel");
                  }}
                >
                  <RotateCcw />
                  {t("settings.services.restart")}
                </Button>
                <Button
                  variant="outline"
                  disabled={busy || !facts.systemd}
                  onClick={() => {
                    ask("stop", "panel");
                  }}
                >
                  <Square />
                  {t("settings.services.stop")}
                </Button>
              </div>
            </SettingRow>
            <SettingRow label={t("settings.services.server")} hint={facts.host}>
              <Button
                variant="outline"
                disabled={busy || !facts.systemd}
                onClick={() => {
                  ask("reboot", "server");
                }}
              >
                <Power />
                {t("settings.services.reboot")}
              </Button>
            </SettingRow>
          </div>
        ) : null}
        {jobId ? (
          <div className="border-t p-4">
            <JobLog jobId={jobId} maxHeight="30vh" onFinished={finished} />
          </div>
        ) : null}
      </ListCard>
      {dialog ? (
        <ConfirmDialog
          open={open}
          onOpenChange={setOpen}
          title={title}
          items={items}
          destructive={dialog.destructive}
          icon={dialog.destructive ? Power : RotateCcw}
          confirmText={dialog.typed ? facts?.host : undefined}
          action={
            pending?.action === "reboot"
              ? t("settings.services.reboot")
              : tx(`settings.services.${pending?.action}`)
          }
          busy={busy}
          error={error}
          onConfirm={run}
        />
      ) : null}
    </>
  );
}
