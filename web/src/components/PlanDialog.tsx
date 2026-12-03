import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { CircleCheck, TriangleAlert } from "lucide-react";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";
import JobLog from "@/components/JobLog";
import { ErrorAlert } from "@/components/kit/alert";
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

export type PlanItem = { code: string; args: string[] };
type Plan = { blockers: PlanItem[]; changes: PlanItem[]; notes: PlanItem[] };

export function planLine(prefix: string, item: PlanItem) {
  return tx(`${prefix}.${item.code}`).replace(
    /\{(\d+)\}/g,
    (_, i: string) => item.args[Number(i)] ?? "",
  );
}

const key = (item: PlanItem) => `${item.code}:${item.args.join()}`;

function PlanList({
  label,
  items,
  line,
  warn,
}: {
  label: string;
  items: PlanItem[];
  line: (item: PlanItem) => string;
  warn?: boolean;
}) {
  if (!items.length) return null;
  const Icon = warn ? TriangleAlert : CircleCheck;
  return (
    <div className="flex flex-col gap-2">
      <p className="text-sm font-medium">{label}</p>
      <ul className="flex flex-col gap-1.5 text-xs">
        {items.map((c) => (
          <li key={key(c)} className="flex gap-2">
            <Icon
              className={cn(
                "mt-0.5 size-3.5 shrink-0",
                warn ? "text-warning-fg" : "text-muted-foreground",
              )}
            />
            <span className="min-w-0 break-words">{line(c)}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}

type Props = {
  open: boolean;
  onOpenChange?: (value: boolean) => void;
  title: string;
  subtitle: string;
  checking: string;
  changesLabel: string;
  notesLabel: string;
  action: string;
  plan?: Plan;
  loading?: boolean;
  error?: string;
  line: (item: PlanItem) => string;
  busy?: boolean;
  jobId?: string;
  onApply: () => void;
  onFinished?: () => void;
  before?: ReactNode;
  children?: ReactNode;
};
export default function PlanDialog({
  open,
  onOpenChange,
  title,
  subtitle,
  checking,
  changesLabel,
  notesLabel,
  action,
  plan,
  loading,
  error,
  line,
  busy,
  jobId,
  onApply,
  onFinished,
  before,
  children,
}: Props) {
  const { t } = useTranslation();
  const blocked = !plan || plan.blockers.length > 0;
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[640px]">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {!jobId ? <DialogDescription>{subtitle}</DialogDescription> : null}
        </DialogHeader>
        {jobId ? (
          <JobLog jobId={jobId} maxHeight="45vh" onFinished={onFinished} />
        ) : (
          <>
            {error ? <ErrorAlert>{error}</ErrorAlert> : null}
            {before}
            {loading && !plan && !error ? (
              <div className="text-muted-foreground flex items-center gap-2 text-xs">
                <Spinner />
                {checking}
              </div>
            ) : null}
            {plan ? (
              <>
                {plan.blockers.map((b) => (
                  <ErrorAlert key={key(b)}>{line(b)}</ErrorAlert>
                ))}
                <PlanList label={changesLabel} items={plan.changes} line={line} />
                <PlanList label={notesLabel} items={plan.notes} line={line} warn />
                {children}
              </>
            ) : null}
          </>
        )}
        <DialogFooter>
          <Button
            variant="outline"
            disabled={busy}
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {jobId ? t("common.close") : t("common.cancel")}
          </Button>
          {!jobId ? (
            <Button disabled={blocked || busy} onClick={onApply}>
              {busy ? <Spinner /> : null}
              {action}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
