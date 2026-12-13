import { useTranslation } from "react-i18next";
import type { Location, Spec, Static } from "@/api/gen";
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

const FRONT_SCRIPT = "/index.php";

function servesFront(l: Location): boolean {
  if (l.action !== "fastcgi") return false;
  if (l.match === "exact") return l.path === FRONT_SCRIPT;
  if (l.match === "regex") {
    try {
      return new RegExp(l.path).test(FRONT_SCRIPT);
    } catch {
      return true;
    }
  }
  return FRONT_SCRIPT.startsWith(l.path);
}

function passesFastCGI(text = ""): boolean {
  return text.split("\n").some((line) => line.split("#")[0].includes("fastcgi_pass"));
}

export function frontReady(spec: Spec): boolean {
  return (
    (spec.locations ?? []).some(servesFront) ||
    passesFastCGI(spec.raw) ||
    passesFastCGI(spec.custom)
  );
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
      <Select<Fallback> value={value} onValueChange={onValueChange}>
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
