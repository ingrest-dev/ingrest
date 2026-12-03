import { useTranslation } from "react-i18next";
import { Settings2 } from "lucide-react";
import PageHeader from "@/components/PageHeader";
import { Button } from "@/components/ui/button";
import type { OutboundRange } from "./outbound";
import OutboundRangeSelect from "./OutboundRangeSelect";

export function OutboundHeader({
  title,
  subtitle,
  range,
  onRange,
  onSettings,
}: {
  title: string;
  subtitle: string;
  range?: OutboundRange;
  onRange: (value: OutboundRange) => void;
  onSettings: () => void;
}) {
  const { t } = useTranslation();
  return (
    <PageHeader title={title} subtitle={subtitle}>
      {range ? <OutboundRangeSelect value={range} onChange={onRange} /> : null}
      <Button variant="outline" onClick={onSettings}>
        <Settings2 />
        {t("nav.settings")}
      </Button>
    </PageHeader>
  );
}
