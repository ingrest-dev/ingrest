import { useTranslation } from "react-i18next";
import { ChevronDown } from "lucide-react";
import type { BackupStorageField, BackupStorageProvider } from "@/api/gen";
import PasswordInput from "@/components/PasswordInput";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { tx } from "@/i18n";

type Props = {
  provider: BackupStorageProvider;
  options: Record<string, string>;
  secrets: Record<string, string>;
  stored: string[];
  errors: Record<string, string>;
  onOption: (name: string, value: string) => void;
  onSecret: (name: string, value: string) => void;
};

function fieldLabel(f: BackupStorageField, provider?: string) {
  const plain = tx(`backups.storage.fields.${f.name}`, { defaultValue: f.help || f.name });
  return provider
    ? tx(`backups.storage.providerFields.${provider}.${f.name}`, { defaultValue: plain })
    : plain;
}

export default function RcloneFields({
  provider,
  options,
  secrets,
  stored,
  errors,
  onOption,
  onSecret,
}: Props) {
  const { t } = useTranslation();
  const fields = provider.fields ?? [];
  const main = fields.filter((f) => !f.advanced);
  const more = fields.filter((f) => f.advanced);
  function render(f: BackupStorageField) {
    const id = `bs-opt-${f.name}`;
    const key = `${f.secret ? "secret_options" : "options"}.${f.name}`;
    const err = errors[key];
    const value = f.secret ? (secrets[f.name] ?? "") : (options[f.name] ?? "");
    const set = (v: string) => (f.secret ? onSecret(f.name, v) : onOption(f.name, v));
    const label = (
      <FieldLabel htmlFor={id}>
        {fieldLabel(f, provider.id)}
        {f.required ? null : (
          <span className="text-muted-foreground font-normal">
            {"· "}
            {t("backups.providers.optional")}
          </span>
        )}
      </FieldLabel>
    );
    if (f.type === "bool")
      return (
        <label key={f.name} className="flex cursor-pointer items-center justify-between gap-4">
          <span className="text-sm">{fieldLabel(f, provider.id)}</span>
          <Switch
            id={id}
            checked={(value || f.default) === "true"}
            onCheckedChange={(v) => set(v ? "true" : "false")}
          />
        </label>
      );
    let control;
    if (f.secret && f.type !== "json")
      control = (
        <PasswordInput
          id={id}
          value={value}
          onValueChange={set}
          autoComplete="new-password"
          placeholder={stored.includes(f.name) ? t("backups.storage.keep") : ""}
        />
      );
    else if (f.type === "json")
      control = (
        <Textarea
          id={id}
          className="font-mono"
          rows={4}
          value={value}
          onChange={(e) => set(e.target.value)}
          placeholder={stored.includes(f.name) ? t("backups.storage.keep") : "{ … }"}
        />
      );
    else if (f.exclusive && f.examples?.length)
      control = (
        <Select value={value || f.default || ""} onValueChange={(v) => set(String(v ?? ""))}>
          <SelectTrigger id={id} className="w-full">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {f.examples.map((e) => (
              <SelectItem key={e.value} value={e.value} hint={e.help}>
                {e.value || t("backups.providers.default")}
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
          inputMode={f.type === "int" ? "numeric" : undefined}
          placeholder={provider.placeholder?.[f.name] || f.default || f.examples?.[0]?.value || ""}
          autoComplete="off"
        />
      );
    return (
      <Field key={f.name} data-invalid={!!err || undefined}>
        {label}
        {control}
        {err ? <FieldError>{err}</FieldError> : null}
      </Field>
    );
  }
  return (
    <>
      {main.map(render)}
      {more.length ? (
        <Collapsible defaultOpen={more.some((f) => !!options[f.name] || stored.includes(f.name))}>
          <CollapsibleTrigger className="group flex items-center gap-1.5 text-sm font-medium">
            {t("backups.providers.more")}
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
