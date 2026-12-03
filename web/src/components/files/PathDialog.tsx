import { useState, useRef, type ReactNode } from "react";
import FormActions from "@/components/FormActions";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";

type Props = {
  title: string;
  description?: string;
  label: string;
  hint?: string;
  initial: string;
  action: string;
  busy?: boolean;
  error?: string;
  mono?: boolean;
  select?: "name" | "all";
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSubmit?: (value: string) => void;
  children?: ReactNode;
};
export default function PathDialog({
  title,
  description,
  label,
  hint,
  initial,
  action,
  busy,
  error,
  mono = true,
  select = "all",
  open = false,
  onOpenChange,
  onSubmit,
  children,
}: Props) {
  const [value, setValue] = useState("");
  const input = useRef<HTMLInputElement>(null);
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) setValue(initial);
  }
  function focusInput() {
    const el = input.current;
    if (!el) return true;
    el.focus();
    if (select === "name") {
      const slash = el.value.lastIndexOf("/") + 1;
      const dot = el.value.indexOf(".", slash + 1);
      el.setSelectionRange(slash, dot > slash ? dot : el.value.length);
    } else el.select();
  }
  function submit() {
    const v = value.trim();
    if (v && !busy) onSubmit?.(v);
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className="sm:max-w-[480px]"
        initialFocus={() => {
          focusInput();
          return false;
        }}
      >
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {description ? <DialogDescription>{description}</DialogDescription> : null}
        </DialogHeader>
        <form
          id="path-dialog"
          onSubmit={(e) => {
            e.preventDefault();
            submit();
          }}
        >
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="path-dialog-input">{label}</FieldLabel>
              <Input
                id="path-dialog-input"
                ref={input}
                value={value}
                onChange={(e) => setValue(e.target.value)}
                autoComplete="off"
                spellCheck="false"
                className={mono ? "font-mono" : undefined}
              />
              {hint ? <FieldDescription>{hint}</FieldDescription> : null}
            </Field>
            {children}
          </FieldGroup>
        </form>
        {error ? <ErrorAlert>{error}</ErrorAlert> : null}
        <DialogFooter>
          <FormActions
            form="path-dialog"
            busy={busy}
            disabled={!value.trim()}
            onCancel={() => onOpenChange?.(false)}
          >
            {action}
          </FormActions>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
