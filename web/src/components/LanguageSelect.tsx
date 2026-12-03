import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { locales, type Locale } from "@/i18n";

type Props = {
  value: string;
  onValueChange: (value: Locale) => void;
  id?: string;
  className?: string;
  "aria-label"?: string;
};

export default function LanguageSelect({ value, onValueChange, id, className, ...rest }: Props) {
  return (
    <Select value={value} onValueChange={(v) => v && onValueChange(v as Locale)}>
      <SelectTrigger id={id} aria-label={rest["aria-label"]} className={className}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {locales.map((l) => (
          <SelectItem key={l.code} value={l.code}>
            {l.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}
