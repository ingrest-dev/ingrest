import { useTranslation } from "react-i18next";
import type { Static } from "@/api/gen";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";

export type Fallback = "none" | "spa" | "php";

const FALLBACKS: Fallback[] = ["none", "spa", "php"];

export function fallbackOf(st?: Static): Fallback {
  if (st?.front_controller) return "php";
  return st?.spa ? "spa" : "none";
}

export function withFallback(st: Static, f: Fallback): Static {
  return { ...st, spa: f === "spa" || undefined, front_controller: f === "php" || undefined };
}

type Props = {
  id: string;
  value: Fallback;
  phpReady: boolean;
  error?: string;
  onValueChange: (value: Fallback) => void;
};

export default function FallbackField({ id, value, phpReady, error, onValueChange }: Props) {
  const { t } = useTranslation();
  return (
    <Field data-invalid={!!error || undefined}>
      <FieldLabel htmlFor={id}>{t("sites.fallback.label")}</FieldLabel>
      <Select<Fallback>
        value={value}
        onValueChange={(v) => {
          onValueChange(v);
        }}
      >
        <SelectTrigger id={id} className="w-full">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {FALLBACKS.map((f) => (
            <SelectItem
              key={f}
              value={f}
              disabled={f === "php" && !phpReady && value !== "php"}
              hint={f === "php" && !phpReady ? t("sites.fallback.needsPhp") : undefined}
            >
              {t(`sites.fallback.${f}`)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <FieldDescription>{t(`sites.fallback.${value}Hint`)}</FieldDescription>
      {error && <FieldError>{error}</FieldError>}
    </Field>
  );
}
