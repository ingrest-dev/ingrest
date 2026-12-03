import { useTranslation } from "react-i18next";
import { useState, type ReactNode } from "react";
import { TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { deletePgReplEndpoint, setPgReplEndpoint, type PgInstance } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import SuggestInput from "@/components/SuggestInput";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { DisabledHint } from "@/components/kit/disabled-hint";
import { LinkButton } from "@/components/kit/link-button";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { describeError } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import PgSettingsForm, { useSettingsDraft } from "./PgSettingsForm";

type Form = { advertise: string; slotKeep: string };

type Props = {
  instance: PgInstance;
  children?: ReactNode;
  onDirtyChange?: (value: boolean) => void;
  onAccess?: () => void;
};
export default function PgReplicationSettings({
  instance,
  children,
  onDirtyChange,
  onAccess,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const query = useQuery(queries.pgReplication(instance.id));
  const data = query.data;
  const endpoint = data?.endpoint;
  const base: Form = {
    advertise: endpoint?.advertise ?? data?.addresses[0] ?? "",
    slotKeep: String(endpoint?.slot_keep_mb ?? 4096),
  };
  const { form, dirty, setDraft } = useSettingsDraft(
    base,
    (a, b) => a.advertise === b.advertise && a.slotKeep === b.slotKeep,
    onDirtyChange,
  );
  const { busy, errors, message, run } = useSubmit();
  const [jobId, setJobId] = useState<string>();
  const [off, setOff] = useState({ open: false, busy: false, error: "" });
  const blockers = endpoint ? [] : (data?.blockers ?? []);
  const replicas = data?.replicas.length ?? 0;
  function refresh() {
    void qc.invalidateQueries({ queryKey: ["pg-replication", instance.id] });
    void qc.invalidateQueries({ queryKey: ["postgres"] });
  }
  function submit() {
    return run(async () => {
      const { data: job } = await withSudo(() =>
        setPgReplEndpoint({
          path: { id: instance.id },
          body: {
            advertise: form.advertise.trim(),
            slot_keep_mb: form.slotKeep.trim() === "" ? undefined : Number(form.slotKeep),
          },
        }),
      );
      setDraft(null);
      refresh();
      setJobId(job.job_id);
    });
  }
  async function turnOff() {
    setOff((o) => ({ ...o, busy: true, error: "" }));
    try {
      const { data: job } = await withSudo(() =>
        deletePgReplEndpoint({ path: { id: instance.id } }),
      );
      setOff({ open: false, busy: false, error: "" });
      refresh();
      setJobId(job.job_id);
    } catch (err) {
      setOff((o) => ({
        ...o,
        busy: false,
        error: isSudoCanceled(err) ? "" : describeError(err),
      }));
    }
  }
  return (
    <>
      <PgSettingsForm
        top={children}
        hint={
          jobId
            ? t("postgres.repl.applyHint")
            : endpoint
              ? t("postgres.repl.settingsHint")
              : t("postgres.repl.settingsHintOff")
        }
        jobId={jobId}
        onJobFinished={refresh}
        onBack={() => setJobId(undefined)}
        form="pg-replication"
        busy={busy}
        dirty={dirty}
        onCancel={() => setDraft(null)}
        disabled={!data || blockers.length > 0 || !form.advertise.trim()}
        submit={endpoint ? t("common.save") : t("postgres.repl.enable")}
        actions={
          endpoint && !endpoint.removing ? (
            <DisabledHint reason={replicas ? t("postgres.repl.offBlocked") : null}>
              <Button
                type="button"
                variant="outline"
                disabled={busy || replicas > 0}
                onClick={() => setOff({ open: true, busy: false, error: "" })}
              >
                {t("postgres.repl.disable")}
              </Button>
            </DisabledHint>
          ) : null
        }
      >
        {query.isPending ? (
          <Skeleton className="h-40" />
        ) : query.isError ? (
          <ErrorAlert>{describeError(query.error)}</ErrorAlert>
        ) : (
          <form
            id="pg-replication"
            className="flex flex-col gap-4"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            {blockers.map((b) => (
              <Alert key={b} variant="warning">
                <TriangleAlert />
                <AlertDescription>{t(`postgres.repl.blockers.${b}`)}</AlertDescription>
                <AlertAction>
                  {b === "firewall" ? (
                    <LinkButton variant="outline" to="/firewall">
                      {t("postgres.repl.openFirewall")}
                    </LinkButton>
                  ) : (
                    <Button type="button" variant="outline" onClick={() => onAccess?.()}>
                      {t("postgres.repl.openAccess")}
                    </Button>
                  )}
                </AlertAction>
              </Alert>
            ))}
            <FieldGroup>
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={!!errors.advertise}>
                  <FieldLabel htmlFor="pg-repl-advertise">
                    {t("postgres.repl.advertise")}
                  </FieldLabel>
                  <SuggestInput
                    id="pg-repl-advertise"
                    mono
                    value={form.advertise}
                    onValueChange={(v) => setDraft({ ...form, advertise: v })}
                    options={(data?.addresses ?? []).map((a) => ({ value: a }))}
                    autoComplete="off"
                  />
                  {errors.advertise ? (
                    <FieldError>{errors.advertise}</FieldError>
                  ) : (
                    <FieldDescription>{t("postgres.repl.advertiseHint")}</FieldDescription>
                  )}
                </Field>
                <Field data-invalid={!!errors.slot_keep_mb}>
                  <FieldLabel htmlFor="pg-repl-keep">{t("postgres.repl.slotKeepMb")}</FieldLabel>
                  <Input
                    id="pg-repl-keep"
                    className="tabular-nums"
                    inputMode="numeric"
                    value={form.slotKeep}
                    onChange={(e) => setDraft({ ...form, slotKeep: e.target.value })}
                  />
                  {errors.slot_keep_mb ? (
                    <FieldError>{errors.slot_keep_mb}</FieldError>
                  ) : (
                    <FieldDescription>{t("postgres.repl.slotKeepHint")}</FieldDescription>
                  )}
                </Field>
              </div>
            </FieldGroup>
            {message ? <ErrorAlert>{message}</ErrorAlert> : null}
          </form>
        )}
      </PgSettingsForm>
      <ConfirmDialog
        open={off.open}
        onOpenChange={(v) => setOff((o) => ({ ...o, open: v }))}
        title={t("postgres.repl.disableTitle", { name: instance.name })}
        message={t("postgres.repl.disableWarn")}
        action={t("postgres.repl.disable")}
        busy={off.busy}
        error={off.error}
        onConfirm={turnOff}
      />
    </>
  );
}
