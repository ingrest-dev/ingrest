import { useTranslation } from "react-i18next";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";

type Props = {
  id?: string;
  offValue?: string;
} & { value?: string | undefined; onValueChange?: (value: string | undefined) => void };
export default function BrowserTerm({ id, offValue, value: model, onValueChange }: Props) {
  const { t } = useTranslation();
  const OFF = "__off";
  const presets = ["no-cache", "1h", "1d", "7d", "30d", "1y"];
  const options =
    model && model !== offValue && !presets.includes(model) ? [...presets, model] : presets;
  const value = !model || model === offValue ? OFF : model;
  const setValue = (v: string) => {
    onValueChange?.(v === OFF ? offValue : v);
  };
  function label(v: string) {
    return v === "no-cache" ? t("sites.browser.noCache") : v;
  }
  return (
    <Select value={value} onValueChange={setValue}>
      <SelectTrigger id={id} className="w-full">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value={OFF}>{t("sites.browser.off")}</SelectItem>
        {options.map((o) => (
          <SelectItem key={o} value={o}>
            {label(o)}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}
