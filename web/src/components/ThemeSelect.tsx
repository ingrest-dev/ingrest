import { useTranslation } from "react-i18next";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { useTheme, type ThemePref } from "@/composables/theme";

export const themeLabels = {
  auto: "shell.themeAuto",
  light: "shell.themeLight",
  dark: "shell.themeDark",
} as const satisfies Record<ThemePref, string>;

export default function ThemeSelect({ id, className }: { id?: string; className?: string }) {
  const { t } = useTranslation();
  const theme = useTheme();
  return (
    <Select value={theme.pref} onValueChange={(v) => v && theme.setPref(v as ThemePref)}>
      <SelectTrigger id={id} className={className}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {(Object.keys(themeLabels) as ThemePref[]).map((v) => (
          <SelectItem key={v} value={v}>
            {t(themeLabels[v])}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}
