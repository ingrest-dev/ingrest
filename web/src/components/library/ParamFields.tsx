import { useTranslation } from "react-i18next";
import { Fragment } from "react";
import type { LibraryParam } from "@/api/gen";
import PasswordInput from "@/components/PasswordInput";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Switch } from "@/components/ui/switch";

type Props = {
  params: LibraryParam[];
  errors?: Record<string, string>;
  stored?: string[];
} & {
  value: Record<string, string | boolean>;
  onValueChange?: (value: Record<string, string | boolean>) => void;
};
export default function ParamFields({
  params,
  errors = {},
  stored = [],
  value: values,
  onValueChange,
}: Props) {
  const { t } = useTranslation();
  function hint(p: LibraryParam) {
    if (p.secret && stored.includes(p.name)) return t("library.params.stored");
    if (p.generate)
      return p.description
        ? `${p.description}. ${t("library.params.generated", { n: p.generate })}`
        : t("library.params.generated", { n: p.generate });
    return p.description ?? "";
  }
  function set(name: string, v: string | boolean) {
    onValueChange?.({
      ...values,
      [name]: v,
    });
  }
  return params.map((p) => (
    <Fragment key={p.name}>
      {p.type === "boolean" ? (
        <Field orientation="horizontal" data-invalid={!!errors[`params.${p.name}`] || undefined}>
          <FieldContent>
            <FieldLabel htmlFor={`lp-${p.name}`}>{p.title || p.name}</FieldLabel>
            {(p.title || p.description) && (
              <FieldDescription>
                {p.title && <span className="font-mono text-xs">{p.name}</span>}
                {p.title && p.description && " · "}
                {p.description}
              </FieldDescription>
            )}
            {errors[`params.${p.name}`] && <FieldError>{errors[`params.${p.name}`]}</FieldError>}
          </FieldContent>
          <Switch
            id={`lp-${p.name}`}
            checked={!!values[p.name]}
            onCheckedChange={(e) => {
              set(p.name, !!e);
            }}
          />
        </Field>
      ) : (
        <Field data-invalid={!!errors[`params.${p.name}`] || undefined}>
          <FieldLabel htmlFor={`lp-${p.name}`} className="flex items-baseline gap-2">
            {p.title || p.name}
            {p.required && !p.generate && <span className="text-destructive-fg">*</span>}
            {p.title && (
              <span className="text-muted-foreground ml-auto font-mono text-xs font-normal">
                {p.name}
              </span>
            )}
          </FieldLabel>
          {p.enum?.length ? (
            <Select
              value={String(values[p.name] ?? "")}
              onValueChange={(e) => {
                set(p.name, String(e));
              }}
            >
              <SelectTrigger id={`lp-${p.name}`} className="w-full font-mono">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {p.enum.map((o) => (
                  <SelectItem key={o} value={o} className="font-mono">
                    {o}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : p.secret ? (
            <PasswordInput
              id={`lp-${p.name}`}
              value={String(values[p.name] ?? "")}
              autoComplete="new-password"
              placeholder={
                stored.includes(p.name) ? "••••••••" : p.generate ? t("library.params.auto") : ""
              }
              invalid={!!errors[`params.${p.name}`]}
              onValueChange={(e) => {
                set(p.name, e);
              }}
              className="font-mono"
            />
          ) : (
            <Input
              className="font-mono"
              id={`lp-${p.name}`}
              value={String(values[p.name] ?? "")}
              type={p.type === "string" ? "text" : "number"}
              aria-invalid={!!errors[`params.${p.name}`] || undefined}
              onChange={(e) => {
                set(p.name, e.target.value);
              }}
            />
          )}
          {hint(p) && <FieldDescription>{hint(p)}</FieldDescription>}
          {errors[`params.${p.name}`] && <FieldError>{errors[`params.${p.name}`]}</FieldError>}
        </Field>
      )}
    </Fragment>
  ));
}
