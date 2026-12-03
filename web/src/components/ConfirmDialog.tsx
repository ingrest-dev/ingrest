import { type ElementType, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import I18nT from "@/components/I18nT";
import { CircleAlert, CircleHelp, Trash2 } from "lucide-react";
import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";

interface ConfirmItem {
  icon?: ElementType;
  text: string;
}
type Props = {
  title?: string;
  message?: string;
  items?: ConfirmItem[];
  confirmText?: string;
  action?: string;
  icon?: ElementType;
  destructive?: boolean;
  busy?: boolean;
  error?: string;
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onConfirm?: () => void;
  children?: ReactNode;
};
export default function ConfirmDialog({
  title,
  message,
  items,
  confirmText,
  action,
  icon,
  destructive = true,
  busy,
  error,
  open = false,
  onOpenChange,
  onConfirm,
  children,
}: Props) {
  const { t } = useTranslation();
  const [typed, setTyped] = useState("");
  const ready = !confirmText || typed.trim() === confirmText;
  const [seenOpen, setSeenOpen] = useState(open);
  if (seenOpen !== open) {
    setSeenOpen(open);
    if (open) setTyped("");
  }
  function confirm() {
    if (ready && !busy) onConfirm?.();
  }
  return (
    <AlertDialog open={open} onOpenChange={onOpenChange}>
      <AlertDialogContent className="gap-0 overflow-hidden rounded-xl p-0 data-[size=default]:sm:max-w-[440px]">
        <div className="flex flex-col gap-5 p-6">
          <span
            className={cn(
              "flex size-10 items-center justify-center rounded-lg",
              destructive ? "bg-destructive/10 text-destructive" : "bg-muted text-foreground",
            )}
          >
            {icon ? (
              <Dynamic is={icon} className="size-5" />
            ) : destructive ? (
              <Trash2 className="size-5" />
            ) : (
              <CircleHelp className="size-5" />
            )}
          </span>
          <AlertDialogHeader className="gap-1.5 text-left">
            <AlertDialogTitle className="text-base">
              {title ?? t("common.confirm")}
            </AlertDialogTitle>
            {message && (
              <AlertDialogDescription className="text-pretty">{message}</AlertDialogDescription>
            )}
          </AlertDialogHeader>
          {!!items?.length && (
            <ul className="flex flex-col gap-2 text-sm">
              {items.map((it, i) => (
                <li key={i} className="flex items-start gap-2.5">
                  <Dynamic
                    is={it.icon ?? CircleAlert}
                    className="text-muted-foreground mt-px size-4 shrink-0"
                  />
                  <span className="text-foreground/80">{it.text}</span>
                </li>
              ))}
            </ul>
          )}
          {confirmText && (
            <form
              onSubmit={(e) => {
                e.preventDefault();
                confirm();
              }}
              className="flex flex-col gap-2"
            >
              <label htmlFor="confirm-text" className="text-muted-foreground text-sm">
                <I18nT
                  keypath="common.typeToConfirm"
                  values={{
                    text: (
                      <code className="bg-muted text-foreground rounded px-1 py-0.5 font-mono text-xs">
                        {confirmText}
                      </code>
                    ),
                  }}
                />
              </label>
              <Input
                className="font-mono"
                id="confirm-text"
                value={typed}
                onChange={(e) => setTyped(e.target.value)}
                autoComplete="off"
                spellCheck="false"
                autoFocus
              />
            </form>
          )}
          {children && <div>{children}</div>}
          {error && <ErrorAlert>{error}</ErrorAlert>}
        </div>
        <AlertDialogFooter className="bg-muted/40 m-0 border-t px-6 py-4">
          <Button
            variant="outline"
            disabled={busy}
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          <Button
            variant={destructive ? "destructive" : "default"}
            disabled={!ready || busy}
            onClick={confirm}
          >
            {busy && <Spinner />}
            {action ?? t("common.delete")}
          </Button>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
