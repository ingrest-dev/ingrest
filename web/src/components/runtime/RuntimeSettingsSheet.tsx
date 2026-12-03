import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { clearRuntimeFindings, updateRuntimeSettings, type RuntimeStatus } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import FormFooter from "@/components/FormFooter";
import SettingRow from "@/components/SettingRow";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { formatRelative } from "@/composables/datetime";
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { currentLocale } from "@/i18n";
import { queries } from "@/queries";

type Props = {
  status: RuntimeStatus;
  open: boolean;
  onOpenChange: (value: boolean) => void;
  onTurnOff: () => void;
};

export default function RuntimeSettingsSheet({ status, open, onOpenChange, onTurnOff }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const settings = useQuery({ ...queries.runtimeSettings(), enabled: open });
  const saved = settings.data?.retention_days;
  const [retention, setRetention] = useState("");
  const { busy, errors, run, setErrors } = useSubmit();
  const [clearOpen, setClearOpen] = useState(false);
  const [clearing, setClearing] = useState(false);
  const loadKey = `${open}:${saved ?? ""}`;
  const [loadedKey, setLoadedKey] = useState("");
  if (loadedKey !== loadKey) {
    setLoadedKey(loadKey);
    if (open && saved !== undefined) {
      setRetention(String(saved));
      setErrors({});
    }
  }
  const n = (v: number) => new Intl.NumberFormat(currentLocale()).format(v);
  const a = status.agent;
  const dirty = saved !== undefined && retention !== String(saved);

  async function save() {
    await run(
      async () => {
        const current = await qc.fetchQuery({ ...queries.runtimeSettings(), staleTime: 0 });
        await updateRuntimeSettings({ body: { ...current, retention_days: Number(retention) } });
        notifySuccess(t("common.saved"));
        await qc.invalidateQueries({ queryKey: ["runtime"] });
      },
      (err) => {
        if (fieldErrors(err).fields.retention_days) return false;
        notifyError(err);
        return true;
      },
    );
  }

  async function clear() {
    setClearing(true);
    try {
      await clearRuntimeFindings();
      await qc.invalidateQueries({ queryKey: ["runtime"] });
      setClearOpen(false);
    } catch (err) {
      notifyError(err);
    } finally {
      setClearing(false);
    }
  }

  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="md">
          <SheetHeader>
            <SheetTitle>{t("runtime.settings.title")}</SheetTitle>
            <SheetDescription>{t("runtime.settings.subtitle")}</SheetDescription>
          </SheetHeader>
          <SheetBody>
            <SheetSection title={t("runtime.settings.agent")}>
              <div className="-mx-4 flex flex-col divide-y">
                <SettingRow
                  label={t("runtime.settings.protection")}
                  hint={t("runtime.settings.protectionHint")}
                >
                  <Button variant="outline" onClick={onTurnOff}>
                    {t("runtime.turnOff")}
                  </Button>
                </SettingRow>
                <SettingRow
                  label={t("runtime.agent.image")}
                  below={
                    <span className="text-muted-foreground font-mono text-xs break-all">
                      {a.image}
                    </span>
                  }
                />
                <SettingRow label={t("runtime.kpi.kernel")}>
                  <span className="font-mono text-xs">{a.kernel || "—"}</span>
                </SettingRow>
                <SettingRow label={t("runtime.agent.stream")} hint={status.stream.error}>
                  <span className="text-sm">
                    {status.stream.connected
                      ? t("runtime.agent.connected")
                      : t("runtime.agent.disconnected")}
                  </span>
                </SettingRow>
                <SettingRow label={t("runtime.agent.events")} hint={t("runtime.agent.eventsHint")}>
                  <span className="text-sm tabular-nums">{n(status.stream.events)}</span>
                </SettingRow>
                <SettingRow
                  label={t("runtime.agent.dropped")}
                  hint={t("runtime.agent.droppedHint")}
                >
                  <span className="text-sm tabular-nums">{n(status.stream.dropped)}</span>
                </SettingRow>
                <SettingRow label={t("runtime.agent.lastEvent")}>
                  <span className="text-sm">
                    {status.stream.last_event ? formatRelative(status.stream.last_event) : "—"}
                  </span>
                </SettingRow>
              </div>
            </SheetSection>
            <SheetSection title={t("runtime.settings.findings")}>
              <div className="-mx-4 flex flex-col divide-y">
                <SettingRow
                  htmlFor="runtime-retention"
                  label={t("runtime.settings.retention")}
                  hint={t("runtime.settings.retentionHint")}
                  error={errors.retention_days}
                >
                  <Input
                    id="runtime-retention"
                    type="number"
                    min={1}
                    max={365}
                    className="w-24"
                    value={retention}
                    onChange={(e) => {
                      setRetention(e.target.value);
                      setErrors({});
                    }}
                  />
                </SettingRow>
              </div>
              <FormFooter
                bare
                dirty={dirty}
                busy={busy}
                onSave={save}
                onCancel={() => setRetention(String(saved ?? ""))}
              />
            </SheetSection>
            <SheetSection title={t("runtime.settings.data")}>
              <div className="-mx-4 flex flex-col divide-y">
                <SettingRow
                  label={t("runtime.settings.clear")}
                  hint={t("runtime.settings.clearHint")}
                >
                  <Button variant="outline" onClick={() => setClearOpen(true)}>
                    {t("common.delete")}
                  </Button>
                </SettingRow>
              </div>
            </SheetSection>
          </SheetBody>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={clearOpen}
        onOpenChange={setClearOpen}
        destructive
        title={t("runtime.settings.clearTitle")}
        message={t("runtime.settings.clearHint")}
        action={t("common.delete")}
        busy={clearing}
        onConfirm={clear}
      />
    </>
  );
}
