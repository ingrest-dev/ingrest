import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { applyRuntimeAgent, planRuntimeAgent } from "@/api/gen";
import PlanDialog, { planLine } from "@/components/PlanDialog";
import { describeError, notifyError } from "@/composables/feedback";

type Props = { enable: boolean; open: boolean; onOpenChange?: (value: boolean) => void };

export default function RuntimePlanDialog({ enable, open, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [jobId, setJobId] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setJobId(undefined);
    }
  }
  const planQuery = useQuery({
    queryKey: ["runtime", "plan", enable],
    queryFn: async () => (await planRuntimeAgent({ body: { enable } })).data,
    enabled: open && !jobId,
    staleTime: 0,
    gcTime: 0,
  });
  async function apply() {
    setBusy(true);
    try {
      setJobId((await applyRuntimeAgent({ body: { enable } })).data.job_id);
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <PlanDialog
      open={open}
      onOpenChange={onOpenChange}
      title={t(`runtime.plan.title.${enable ? "on" : "off"}`)}
      subtitle={t("runtime.plan.subtitle")}
      checking={t("runtime.plan.checking")}
      changesLabel={t("runtime.plan.changes")}
      notesLabel={t("runtime.plan.notes")}
      action={enable ? t("runtime.turnOn") : t("runtime.turnOff")}
      plan={planQuery.data}
      loading={planQuery.isPending}
      error={planQuery.error ? describeError(planQuery.error) : ""}
      line={(p) => planLine("runtime.plan", p)}
      busy={busy}
      jobId={jobId}
      onApply={() => void apply()}
      onFinished={() => void qc.invalidateQueries({ queryKey: ["runtime"] })}
    />
  );
}
