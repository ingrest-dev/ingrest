import { useState } from "react";
import { useTranslation } from "react-i18next";
import FormActions from "@/components/FormActions";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { useSubmit } from "@/composables/submit";
import { cn } from "@/lib/utils";

type Props = {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  id: string;
  title: string;
  hint: string;
  label: string;
  rules?: string;
  mono?: boolean;
  current: string;
  unchanged?: (name: string) => boolean;
  onSave: (name: string) => Promise<unknown>;
};
export default function NameSheet({
  open = false,
  onOpenChange,
  id,
  title,
  hint,
  label,
  rules,
  mono,
  current,
  unchanged = (name) => name === current,
  onSave,
}: Props) {
  const { t } = useTranslation();
  const [name, setName] = useState("");
  const { busy, errors, message, run, clear } = useSubmit({ known: ["name"] });
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setName(current);
      clear();
    }
  }
  const trimmed = name.trim();
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription>{hint}</SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          <form
            id={`${id}-form`}
            onSubmit={(e) => {
              e.preventDefault();
              void run(async () => {
                await onSave(trimmed);
                onOpenChange?.(false);
              });
            }}
          >
            <Field data-invalid={!!errors.name}>
              <FieldLabel htmlFor={id}>{label}</FieldLabel>
              <Input
                id={id}
                value={name}
                onChange={(e) => setName(e.target.value)}
                maxLength={64}
                autoComplete="off"
                spellCheck={mono ? false : undefined}
                className={cn(mono && "font-mono")}
              />
              {rules ? <FieldDescription>{rules}</FieldDescription> : null}
              {errors.name ? <FieldError>{errors.name}</FieldError> : null}
            </Field>
          </form>
          {message ? <ErrorAlert>{message}</ErrorAlert> : null}
        </SheetBody>
        <SheetFooter>
          <FormActions
            form={`${id}-form`}
            busy={busy}
            disabled={!trimmed || unchanged(trimmed)}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
