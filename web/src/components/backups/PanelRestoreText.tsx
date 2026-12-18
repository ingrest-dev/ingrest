import { useTranslation } from "react-i18next";
import { useState, type DragEvent } from "react";
import { CircleCheck, Upload } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Textarea } from "@/components/ui/textarea";

export const PANEL_RESTORE_FILE_MAX = 1 << 20;

export interface PanelRestoreTextValue {
  text: string;
  file: string;
}

type Props = {
  id: string;
  label: string;
  hint: string;
  value: PanelRestoreTextValue;
  error?: string;
  disabled?: boolean;
  onChange: (v: PanelRestoreTextValue) => void;
};

export default function PanelRestoreText({
  id,
  label,
  hint,
  value,
  error,
  disabled,
  onChange,
}: Props) {
  const { t } = useTranslation();
  const [fileError, setFileError] = useState("");
  async function load(file?: File | null) {
    if (!file) return;
    if (file.size > PANEL_RESTORE_FILE_MAX) {
      setFileError(t("backups.panelRestore.keys.tooBig", { name: file.name }));
      return;
    }
    setFileError("");
    onChange({ text: await file.text(), file: file.name });
  }
  function onDrop(e: DragEvent<HTMLTextAreaElement>) {
    e.preventDefault();
    void load(e.dataTransfer?.files[0]);
  }
  const shown = fileError || error;
  return (
    <Field data-invalid={!!shown || undefined}>
      <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1.5">
        <FieldLabel htmlFor={id} className="whitespace-nowrap">
          {label}
        </FieldLabel>
        <Button
          type="button"
          variant="outline"
          className="max-w-full"
          disabled={disabled}
          render={<label className="cursor-pointer" />}
          nativeButton={false}
        >
          {value.file ? <CircleCheck className="text-success" /> : <Upload />}
          <span className="truncate">{value.file || t("backups.panelRestore.keys.upload")}</span>
          <input
            type="file"
            accept=".txt,.conf,text/plain"
            disabled={disabled}
            onChange={(e) => {
              const input = e.target as HTMLInputElement;
              void load(input.files?.[0]).finally(() => {
                input.value = "";
              });
            }}
            className="sr-only"
          />
        </Button>
      </div>
      <Textarea
        id={id}
        value={value.text}
        disabled={disabled}
        onChange={(e) => {
          setFileError("");
          onChange({ text: e.target.value, file: "" });
        }}
        onDragOver={(e) => {
          e.preventDefault();
        }}
        onDrop={onDrop}
        rows={6}
        spellCheck={false}
        autoComplete="off"
        autoCorrect="off"
        autoCapitalize="off"
        data-1p-ignore
        placeholder={t("backups.panelRestore.keys.placeholder")}
        className="max-h-64 font-mono"
      />
      <FieldDescription>{hint}</FieldDescription>
      {shown && <FieldError>{shown}</FieldError>}
    </Field>
  );
}
