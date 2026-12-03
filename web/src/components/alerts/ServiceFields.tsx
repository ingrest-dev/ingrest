import { useTranslation } from "react-i18next";
import { ChevronDown } from "lucide-react";
import type { ChannelService, ChannelServiceField } from "@/api/gen";
import PasswordInput from "@/components/PasswordInput";
import { TextButton } from "@/components/kit/text-button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { fieldHint, fieldLabel, primaryFields } from "./channels";

type Props = {
  service: ChannelService;
  values: Record<string, string>;
  stored: string[];
  cleared: string[];
  errors: Record<string, string>;
  onChange: (key: string, value: string) => void;
  onClear: (key: string, cleared: boolean) => void;
};

const yes = (v: string) => ["yes", "true", "1"].includes(v.toLowerCase());

export default function ServiceFields({
  service,
  values,
  stored,
  cleared,
  errors,
  onChange,
  onClear,
}: Props) {
  const { t } = useTranslation();
  const scheme = service.scheme;
  const primary = primaryFields[scheme] ?? [];
  const isMain = (f: ChannelServiceField) => f.required || primary.includes(f.key);
  const rank = (f: ChannelServiceField) => {
    const i = primary.indexOf(f.key);
    return i < 0 ? primary.length : i;
  };
  const main = service.fields.filter(isMain).sort((a, b) => rank(a) - rank(b));
  const more = service.fields.filter((f) => !isMain(f));
  function render(f: ChannelServiceField) {
    const id = `ac-f-${f.key}`;
    const err = errors[`fields.${f.key}`];
    const value = values[f.key] ?? "";
    const set = (v: string) => onChange(f.key, v);
    const hint = fieldHint(scheme, f);
    if (f.type === "bool")
      return (
        <Field key={f.key} orientation="horizontal" data-invalid={!!err || undefined}>
          <Switch
            id={id}
            checked={yes(value || f.default || "")}
            onCheckedChange={(v) => set(v ? "Yes" : "No")}
          />
          <FieldLabel htmlFor={id} className="flex-col items-start gap-0.5">
            <span>{fieldLabel(scheme, f)}</span>
            {hint ? (
              <span className="text-muted-foreground text-xs font-normal">{hint}</span>
            ) : null}
          </FieldLabel>
        </Field>
      );
    const kept = stored.includes(f.key);
    const removing = kept && cleared.includes(f.key);
    let control;
    if (f.secret)
      control = (
        <PasswordInput
          id={id}
          value={value}
          onValueChange={set}
          autoComplete="new-password"
          placeholder={
            removing ? t("alerts.channel.removing") : kept ? t("alerts.channel.keep") : ""
          }
        />
      );
    else if (f.options?.length)
      control = (
        <Select value={value || f.default || ""} onValueChange={(v) => set(String(v ?? ""))}>
          <SelectTrigger id={id} className="w-full" aria-label={fieldLabel(scheme, f)}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {f.options.map((o) => (
              <SelectItem key={o} value={o}>
                {o}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      );
    else
      control = (
        <Input
          id={id}
          className="font-mono"
          value={value}
          onChange={(e) => set(e.target.value)}
          placeholder={f.default ?? ""}
          autoComplete="off"
        />
      );
    return (
      <Field key={f.key} data-invalid={!!err || undefined}>
        <div className="flex items-center justify-between gap-2">
          <FieldLabel htmlFor={id}>
            {fieldLabel(scheme, f)}
            {f.required ? null : (
              <span className="text-muted-foreground font-normal">
                {"· "}
                {t("alerts.channel.optional")}
              </span>
            )}
          </FieldLabel>
          {f.secret && kept && !f.required ? (
            <TextButton
              type="button"
              muted
              aria-label={`${removing ? t("alerts.channel.undoRemove") : t("alerts.channel.remove")} · ${fieldLabel(scheme, f)}`}
              onClick={() => onClear(f.key, !removing)}
            >
              {removing ? t("alerts.channel.undoRemove") : t("alerts.channel.remove")}
            </TextButton>
          ) : null}
        </div>
        {control}
        {hint || f.type === "list" ? (
          <FieldDescription>
            {[hint, f.type === "list" ? t("alerts.channel.listHint") : ""]
              .filter(Boolean)
              .join(" ")}
          </FieldDescription>
        ) : null}
        {err ? <FieldError>{err}</FieldError> : null}
      </Field>
    );
  }
  return (
    <>
      {main.map(render)}
      {more.length ? (
        <Collapsible defaultOpen={more.some((f) => !!values[f.key] || !!errors[`fields.${f.key}`])}>
          <CollapsibleTrigger className="group flex items-center gap-1.5 text-sm font-medium">
            {t("alerts.channel.more")}
            <ChevronDown className="size-4 transition-transform group-data-panel-open:rotate-180" />
          </CollapsibleTrigger>
          <CollapsibleContent>
            <FieldGroup className="mt-4">{more.map(render)}</FieldGroup>
          </CollapsibleContent>
        </Collapsible>
      ) : null}
    </>
  );
}
