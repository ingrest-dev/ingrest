import type { ComponentProps } from "react";
import { useTranslation } from "react-i18next";
import SegmentedControl from "@/components/SegmentedControl";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";

type PortProps<P extends string> = {
  id: string;
  label: string;
  value: string;
  onChange: (value: string) => void;
  protocol: P;
  protocols: { value: P; label: string }[];
  onProtocol: (value: P) => void;
  error?: string;
  input?: Omit<ComponentProps<typeof Input>, "id" | "value" | "onChange">;
};
export function PortProtocolFields<P extends string>({
  id,
  label,
  value,
  onChange,
  protocol,
  protocols,
  onProtocol,
  error,
  input,
}: PortProps<P>) {
  const { t } = useTranslation();
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto] gap-3">
      <Field data-invalid={!!error || undefined}>
        <FieldLabel htmlFor={id}>{label}</FieldLabel>
        <Input
          {...input}
          className="font-mono"
          id={id}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          aria-invalid={!!error}
        />
      </Field>
      <Field>
        <FieldLabel>{t("firewall.protocol")}</FieldLabel>
        <SegmentedControl value={protocol} onValueChange={onProtocol} options={protocols} />
      </Field>
      {error ? <FieldError className="col-span-2 -mt-1">{error}</FieldError> : null}
    </div>
  );
}

type CommentProps = {
  id: string;
  comment: string;
  onComment: (value: string) => void;
  enabled: boolean;
  onEnabled: (value: boolean) => void;
  placeholder?: string;
  error?: string;
};
export function CommentEnabledFields({
  id,
  comment,
  onComment,
  enabled,
  onEnabled,
  placeholder,
  error,
}: CommentProps) {
  const { t } = useTranslation();
  return (
    <>
      <Field data-invalid={!!error || undefined}>
        <FieldLabel htmlFor={`${id}-comment`}>{t("firewall.comment")}</FieldLabel>
        <Input
          id={`${id}-comment`}
          value={comment}
          onChange={(e) => onComment(e.target.value)}
          maxLength={128}
          placeholder={placeholder}
        />
        {error ? <FieldError>{error}</FieldError> : null}
      </Field>
      <Field orientation="horizontal">
        <Switch id={`${id}-enabled`} checked={enabled} onCheckedChange={onEnabled} />
        <FieldLabel htmlFor={`${id}-enabled`} className="font-normal">
          {t("firewall.ruleEnabled")}
        </FieldLabel>
      </Field>
    </>
  );
}
