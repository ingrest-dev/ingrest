import { useTranslation } from "react-i18next";
import CodeView from "@/components/CodeView";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Spinner } from "@/components/kit/spinner";
import { Alert, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { TriangleAlert } from "lucide-react";

type Props = {
  open: boolean;
  onOpenChange: (value: boolean) => void;
  title: string;
  hint?: string;
  diff?: string;
  file?: string;
  empty?: string;
  notes?: string[];
  warnings?: { title: string; hint?: string; items: string[] };
  action?: string;
  busy?: boolean;
  requireDiff?: boolean;
  onConfirm: () => void;
};
export default function DiffReviewDialog({
  open,
  onOpenChange,
  title,
  hint,
  diff = "",
  file,
  empty,
  notes,
  warnings,
  action,
  busy,
  requireDiff,
  onConfirm,
}: Props) {
  const { t } = useTranslation();
  return (
    <Dialog
      open={open}
      onOpenChange={(v) => {
        if (v || !busy) onOpenChange(v);
      }}
    >
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {hint && <DialogDescription>{hint}</DialogDescription>}
        </DialogHeader>
        {!!notes?.length && (
          <ul className="text-foreground/80 flex flex-col gap-1 text-sm">
            {notes.map((note) => (
              <li key={note}>{note}</li>
            ))}
          </ul>
        )}
        {warnings?.items.length ? (
          <Alert variant="warning" data-slot="review-warnings">
            <TriangleAlert />
            <AlertTitle>{warnings.title}</AlertTitle>
            <AlertDescription>
              {warnings.hint ? <p>{warnings.hint}</p> : null}
              <ul className="list-disc pl-4">
                {warnings.items.map((item) => (
                  <li key={item}>{item}</li>
                ))}
              </ul>
            </AlertDescription>
          </Alert>
        ) : null}
        <CodeView
          text={diff}
          diff
          title={file}
          maxHeight="55vh"
          empty={empty ?? t("config.noChanges")}
        />
        <DialogFooter>
          <Button
            variant="outline"
            disabled={busy}
            onClick={() => {
              onOpenChange(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          <Button disabled={busy || (requireDiff && !diff)} onClick={onConfirm}>
            {busy && <Spinner />}
            {action ?? t("common.apply")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
