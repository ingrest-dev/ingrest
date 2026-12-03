import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { clearOutboundData } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import SettingRow from "@/components/SettingRow";
import { Button } from "@/components/ui/button";
import { notifyError } from "@/composables/feedback";

type Props = Record<string, never>;
export default function ClearOutboundData(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [clearOpen, setClearOpen] = useState(false);
  const [clearing, setClearing] = useState(false);
  async function clear() {
    setClearing(true);
    try {
      await clearOutboundData();
      await qc.invalidateQueries({
        queryKey: ["outbound"],
      });
      setClearOpen(false);
    } catch (err) {
      notifyError(err);
    } finally {
      setClearing(false);
    }
  }
  return (
    <>
      <div className="-mx-4 flex flex-col divide-y">
        <SettingRow label={t("outbound.settings.clear")} hint={t("outbound.settings.clearHint")}>
          <Button
            variant="outline"
            onClick={() => {
              setClearOpen(true);
            }}
          >
            {t("common.delete")}
          </Button>
        </SettingRow>
      </div>
      <ConfirmDialog
        open={clearOpen}
        onOpenChange={setClearOpen}
        destructive
        title={t("outbound.settings.clearTitle")}
        message={t("outbound.settings.clearHint")}
        confirmText={t("common.delete")}
        busy={clearing}
        onConfirm={clear}
      />
    </>
  );
}
