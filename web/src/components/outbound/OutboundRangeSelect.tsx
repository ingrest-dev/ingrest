import { useTranslation } from "react-i18next";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { ranges, type OutboundRange } from "@/components/outbound/outbound";

type Props = {
  value: OutboundRange;
  onChange: (v: OutboundRange) => void;
};
export default function OutboundRangeSelect({ value, onChange }: Props) {
  const { t } = useTranslation();
  return (
    <Select value={value} onValueChange={(v) => onChange(v as OutboundRange)}>
      <SelectTrigger aria-label={t("outbound.rangeLabel")} className="w-[170px]">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {ranges.map((r) => (
          <SelectItem key={r} value={r}>
            {t(`outbound.range.${r}`)}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}
