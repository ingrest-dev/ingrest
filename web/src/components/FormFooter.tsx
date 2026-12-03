import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import type { ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";

type Props = {
  dirty: boolean;
  busy?: boolean;
  form?: string;
  bare?: boolean;
  disabled?: boolean;
  saveLabel?: string;
  cancelLabel?: string;
  onSave?: () => void;
  onCancel?: () => void;
  children?: ReactNode;
  className?: string;
};
export default function FormFooter({
  dirty,
  busy,
  form,
  bare,
  disabled,
  saveLabel,
  cancelLabel,
  onCancel,
  onSave,
  children,
  className,
}: Props) {
  const { t } = useTranslation();
  return (
    <div
      className={cn(
        "flex flex-wrap items-center justify-end gap-2",
        !bare && "border-t px-4 py-3",
        className,
      )}
    >
      <div className="text-muted-foreground mr-auto min-w-0 text-sm text-pretty empty:hidden">
        {children}
      </div>
      {dirty && (
        <Button
          type="button"
          variant="ghost"
          disabled={busy}
          onClick={() => {
            onCancel?.();
          }}
        >
          {cancelLabel ?? t("common.cancel")}
        </Button>
      )}
      <Button
        type={form ? "submit" : "button"}
        form={form}
        disabled={!dirty || busy || disabled}
        onClick={() => {
          if (!form) onSave?.();
        }}
      >
        {busy && <Spinner />}
        {saveLabel ?? t("common.save")}
      </Button>
    </div>
  );
}
