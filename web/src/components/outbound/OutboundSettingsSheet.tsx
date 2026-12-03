import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { currentLocale } from "@/i18n";
import { useQueryClient } from "@tanstack/react-query";
import {
  updateOutboundConnectionSettings,
  type OutboundConnSettings,
  type OutboundStatus,
} from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import ClearOutboundData from "@/components/outbound/ClearOutboundData";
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
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";

type Props = {
  status?: OutboundStatus;
} & {
  open: boolean;
  onOpenChange?: (value: boolean) => void;
  onToggle?: (enable: boolean) => void;
};
export default function OutboundSettingsSheet({ status, open, onOpenChange, onToggle }: Props) {
  const { t } = useTranslation();
  const n = (v: number) => new Intl.NumberFormat(currentLocale()).format(v);
  const qc = useQueryClient();
  const [conn, updateConn] = useImmer<OutboundConnSettings>({
    retention_days: 30,
    learn_days: 7,
  });
  const [connErrors, setConnErrors] = useState<Record<string, string>>({});
  const [savingConn, setSavingConn] = useState(false);
  function load() {
    const c = status?.connections.settings;
    if (c)
      updateConn((d) => {
        Object.assign(d, c);
      });
    setConnErrors({});
  }
  const loadKey = `${open}:${!!status}`;
  const [loadedKey, setLoadedKey] = useState("");
  if (loadedKey !== loadKey) {
    setLoadedKey(loadKey);
    if (open && status) load();
  }
  const connDirty =
    conn.retention_days !== status?.connections.settings.retention_days ||
    conn.learn_days !== status?.connections.settings.learn_days;
  async function saveConn() {
    setSavingConn(true);
    setConnErrors({});
    try {
      await updateOutboundConnectionSettings({
        body: conn,
      });
      await qc.invalidateQueries({
        queryKey: ["outbound"],
      });
      notifySuccess(t("common.saved"));
    } catch (err) {
      const fields = fieldErrors(err).fields;
      setConnErrors(fields);
      if (!Object.keys(fields).length) notifyError(err);
    } finally {
      setSavingConn(false);
    }
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>{t("outbound.settings.title")}</SheetTitle>
          <SheetDescription>{t("outbound.settings.subtitle")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <SheetSection title={t("outbound.settings.connections")}>
            <div className="-mx-4 flex flex-col divide-y">
              <SettingRow
                label={t("outbound.settings.tracking")}
                hint={t("outbound.settings.trackingHint")}
              >
                <Button
                  variant="outline"
                  onClick={() => {
                    onToggle?.(!status?.connections.enabled);
                  }}
                >
                  {status?.connections.enabled ? t("outbound.turnOff") : t("outbound.turnOn")}
                </Button>
              </SettingRow>
              {status?.connections.enabled ? (
                <SettingRow
                  label={t("outbound.settings.events")}
                  hint={t("outbound.settings.eventsHint")}
                >
                  <span className="text-sm tabular-nums">{n(status.connections.events)}</span>
                </SettingRow>
              ) : null}
              <SettingRow
                label={t("outbound.settings.retentionConn")}
                error={connErrors["retention_days"]}
              >
                <Input
                  value={conn.retention_days}
                  onChange={(e) =>
                    updateConn((d) => {
                      d.retention_days = Number(e.target.value);
                    })
                  }
                  type="number"
                  className="w-24"
                />
              </SettingRow>
              <SettingRow
                label={t("outbound.settings.learn")}
                hint={t("outbound.settings.learnHint")}
                error={connErrors["learn_days"]}
              >
                <Input
                  value={conn.learn_days}
                  onChange={(e) =>
                    updateConn((d) => {
                      d.learn_days = Number(e.target.value);
                    })
                  }
                  type="number"
                  className="w-24"
                />
              </SettingRow>
            </div>
            <FormFooter
              bare
              dirty={connDirty}
              busy={savingConn}
              onSave={saveConn}
              onCancel={load}
            />
          </SheetSection>
          <SheetSection title={t("outbound.settings.data")}>
            <ClearOutboundData />
          </SheetSection>
        </SheetBody>
      </SheetContent>
    </Sheet>
  );
}
