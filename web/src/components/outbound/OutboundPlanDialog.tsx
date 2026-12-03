import { useTranslation } from "react-i18next";
import { useState, useEffect, useEffectEvent } from "react";
import { CircleAlert } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  applyOutboundConnections,
  applyOutboundDns,
  planOutboundConnections,
  planOutboundDns,
  type OutboundPlan,
  type OutboundPlanItem,
} from "@/api/gen";
import PlanDialog, { planLine } from "@/components/PlanDialog";
import SettingRow from "@/components/SettingRow";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { describeError, notifyError } from "@/composables/feedback";

type Props = {
  feature: "dns" | "connections";
  enable: boolean;
} & { open: boolean; onOpenChange?: (value: boolean) => void };
export default function OutboundPlanDialog({ feature, enable, open, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [plan, setPlan] = useState<OutboundPlan>();
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [jobId, setJobId] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [subnet, setSubnet] = useState("10.253.0.0/24");
  const [restart, setRestart] = useState(false);
  const [host, setHost] = useState(false);
  function body() {
    return {
      enable: enable,
      subnet: subnet,
      restart: restart,
      host: host,
    };
  }
  async function load() {
    setLoading(true);
    setError("");
    try {
      setPlan(
        feature === "dns"
          ? (
              await planOutboundDns({
                body: body(),
              })
            ).data
          : (
              await planOutboundConnections({
                body: {
                  enable: enable,
                },
              })
            ).data,
      );
    } catch (err) {
      setPlan(undefined);
      setError(describeError(err));
    } finally {
      setLoading(false);
    }
  }
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setJobId(undefined);
      setRestart(false);
      setHost(false);
    }
  }
  const loadKey = open ? (feature === "dns" ? `dns:${subnet}:${host}` : "conn") : "";
  const reload = useEffectEvent(() => void load());
  useEffect(() => {
    if (loadKey) reload();
  }, [loadKey]);
  const line = (p: OutboundPlanItem) =>
    p.code === "dns_restore_docker" && !p.args[0]
      ? t("outbound.plan.dns_clear_docker")
      : planLine("outbound.plan", p);
  const title = t(`outbound.plan.title.${feature}.${enable ? "on" : "off"}`);
  async function apply() {
    setBusy(true);
    try {
      const res =
        feature === "dns"
          ? await applyOutboundDns({
              body: body(),
            })
          : await applyOutboundConnections({
              body: {
                enable: enable,
              },
            });
      setJobId(res.data.job_id);
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  function done() {
    void qc.invalidateQueries({
      queryKey: ["outbound"],
    });
  }
  return (
    <PlanDialog
      open={open}
      onOpenChange={onOpenChange}
      title={title}
      subtitle={t("outbound.plan.subtitle")}
      checking={t("outbound.plan.checking")}
      changesLabel={t("outbound.plan.changes")}
      notesLabel={t("outbound.plan.notes")}
      action={enable ? t("outbound.turnOn") : t("outbound.turnOff")}
      plan={plan && { ...plan, notes: plan.conflicts }}
      loading={loading}
      error={error}
      line={line}
      busy={busy}
      jobId={jobId}
      onApply={() => void apply()}
      onFinished={done}
      before={
        feature === "dns" && enable ? (
          <div className="grid gap-4">
            <Field>
              <FieldLabel htmlFor="outbound-subnet">{t("outbound.plan.subnet")}</FieldLabel>
              <Input
                className="font-mono"
                id="outbound-subnet"
                value={subnet}
                onChange={(e) => setSubnet(e.target.value)}
              />
              <FieldDescription>{t("outbound.plan.subnetHint")}</FieldDescription>
            </Field>
          </div>
        ) : null
      }
    >
      {plan ? (
        <>
          {feature === "dns" && (enable || plan.daemons.length) ? (
            <div className="-mx-4 flex flex-col divide-y border-y">
              {enable ? (
                <SettingRow
                  label={t("outbound.plan.hostLabel")}
                  hint={
                    plan.host_dns === "resolved"
                      ? t("outbound.plan.hostHint")
                      : t("outbound.plan.hostNone")
                  }
                >
                  <Switch
                    checked={host}
                    onCheckedChange={setHost}
                    disabled={plan.host_dns !== "resolved"}
                  />
                </SettingRow>
              ) : null}
              {plan.daemons.length ? (
                <SettingRow
                  label={t("outbound.plan.restartLabel")}
                  hint={t("outbound.plan.restartHint", {
                    daemons: plan.daemons.join(", "),
                  })}
                >
                  <Switch checked={restart} onCheckedChange={setRestart} />
                </SettingRow>
              ) : null}
            </div>
          ) : null}
          {plan.restart.length ? (
            <div className="flex flex-col gap-2">
              <p className="text-sm font-medium">
                {t("outbound.plan.containers", { n: plan.restart.length })}
              </p>
              <p className="text-muted-foreground text-sm break-words">{plan.restart.join(", ")}</p>
            </div>
          ) : null}
          {feature === "dns" && enable ? (
            <Alert>
              <CircleAlert />
              <AlertDescription>{t("outbound.plan.spof")}</AlertDescription>
            </Alert>
          ) : null}
        </>
      ) : null}
    </PlanDialog>
  );
}
