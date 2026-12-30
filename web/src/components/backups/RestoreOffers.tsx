import { useQuery } from "@tanstack/react-query";
import { Laptop } from "lucide-react";
import { useTranslation } from "react-i18next";
import { listBackupOffers } from "@/api/gen";
import FormSection from "@/components/FormSection";
import StatusBadge from "@/components/StatusBadge";
import type { PanelRestoreTextValue } from "@/components/backups/PanelRestoreText";
import { Button } from "@/components/ui/button";

type Props = {
  disabled?: boolean;
  onUse: (keys: PanelRestoreTextValue) => void;
};

export default function RestoreOffers({ disabled, onUse }: Props) {
  const { t } = useTranslation();
  const offers = useQuery({
    queryKey: ["backups", "offers"],
    queryFn: async () => (await listBackupOffers()).data.items,
    retry: false,
  });
  if (!offers.data?.length) return null;
  return (
    <FormSection
      title={t("backups.panelRestore.offers.title")}
      description={t("backups.panelRestore.offers.hint")}
    >
      <ul className="flex flex-col gap-3">
        {offers.data.map((o) => (
          <li key={o.id} className="flex min-w-0 flex-wrap items-center gap-3">
            <Laptop className="text-muted-foreground size-4 shrink-0" />
            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
              <span className="truncate text-sm font-medium">{o.name}</span>
              <span className="text-muted-foreground truncate text-xs">
                {t("backups.panelRestore.offers.server", { server: o.server })}
              </span>
            </div>
            {o.connected ? null : (
              <StatusBadge tone="off">{t("backups.device.offline")}</StatusBadge>
            )}
            <Button
              type="button"
              variant="outline"
              disabled={disabled || !o.connected}
              onClick={() => onUse({ text: o.keys, file: o.name })}
            >
              {t("backups.panelRestore.keys.find")}
            </Button>
          </li>
        ))}
      </ul>
    </FormSection>
  );
}
