import { useTranslation } from "react-i18next";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { formatSeconds } from "@/composables/datetime";

const LENGTHS = [15, 30, 60, 120, 240, 480, 720];

type Props = {
  value: number;
  onChange: (minutes: number) => void;
  disabled?: boolean;
  size?: "sm" | "default";
};

export default function WindowLength({ value, onChange, disabled, size }: Props) {
  const { t } = useTranslation();
  const options = LENGTHS.includes(value) ? LENGTHS : [...LENGTHS, value].sort((a, b) => a - b);
  return (
    <Select value={String(value)} disabled={disabled} onValueChange={(v) => onChange(Number(v))}>
      <SelectTrigger size={size} aria-label={t("apiPage.mcp.windows.length")}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {options.map((m) => (
          <SelectItem key={m} value={String(m)}>
            {formatSeconds(m * 60)}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}
