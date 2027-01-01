import { useQuery } from "@tanstack/react-query";
import { Laptop } from "lucide-react";
import { useTranslation } from "react-i18next";
import { listBackupOffers } from "@/api/gen";
import FormSection from "@/components/FormSection";
import StatusBadge from "@/components/StatusBadge";
import type { PanelRestoreTextValue } from "@/components/backups/PanelRestoreText";
import { ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { describeError } from "@/composables/feedback";

type Props = {
  disabled?: boolean;
  busy?: string;
  onUse: (keys: PanelRestoreTextValue) => void;
};

export default function RestoreOffers({ disabled, busy, onUse }: Props) {
  const { t } = useTranslation();
  const offers = useQuery({
    queryKey: ["backups", "offers"],
    queryFn: async () => (await listBackupOffers()).data.items,
    retry: false,
  });
  if (offers.isError) return <ErrorAlert>{describeError(offers.error)}</ErrorAlert>;
  if (!offers.data?.length) return null;
  return (
    <FormSection
      title={t("backups.panelRestore.offers.title")}
      description={t("backups.panelRestore.offers.hint")}
      bodyClass="gap-0 divide-y p-0"
    >
      {offers.data.map((o) => (
        <div key={o.id} className="flex flex-wrap items-center justify-end gap-3 px-4 py-3">
          <div className="flex min-w-0 flex-[1_1_14rem] items-start gap-3">
            <Laptop className="text-muted-foreground mt-0.5 size-4 shrink-0" />
            <div className="flex min-w-0 flex-col gap-0.5">
              <span className="text-sm font-medium wrap-anywhere">{o.name}</span>
              <span className="text-muted-foreground text-xs wrap-anywhere">
                {t("backups.panelRestore.offers.server", { server: o.server })}
              </span>
            </div>
          </div>
          {o.connected ? null : <StatusBadge tone="off">{t("backups.device.offline")}</StatusBadge>}
          <Button
            type="button"
            variant="outline"
            size="sm"
            aria-label={t("backups.panelRestore.offers.find", { name: o.name })}
            disabled={disabled || !o.connected}
            onClick={() => onUse({ text: o.keys, file: o.name })}
          >
            {busy === o.keys && <Spinner />}
            {t("backups.panelRestore.keys.find")}
          </Button>
        </div>
      ))}
    </FormSection>
  );
}
