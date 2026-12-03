import { useTranslation } from "react-i18next";
import { useState } from "react";
import { RouterLink } from "@/lib/nav";
import { Check, CircleX, Copy, ExternalLink, Eye, RefreshCw } from "lucide-react";
import type { PgLinkUpdate } from "@/api/gen";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { writeText } from "@/composables/feedback";

type Props = {
  title: string;
  role: string;
  password: string;
  updates?: PgLinkUpdate[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function PgSecretDialog({
  title,
  role,
  password,
  updates,
  open = false,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    setCopied(false);
  }
  async function copy() {
    if (await writeText(password)) setCopied(true);
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[480px]">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>
            {t("postgres.roles.secretHint", {
              role,
            })}
          </DialogDescription>
        </DialogHeader>
        <Alert variant="warning">
          <Eye />
          <AlertDescription>{t("postgres.roles.shownOnce")}</AlertDescription>
        </Alert>
        <div className="bg-muted/50 flex min-w-0 items-center gap-1 rounded-md border py-1 pr-1 pl-3">
          <code className="min-w-0 flex-1 truncate font-mono text-sm leading-7">{password}</code>
          <Button variant="ghost" size="icon" title={t("common.copy")} onClick={copy}>
            {copied ? <Check className="text-success" /> : <Copy />}
          </Button>
        </div>
        {updates?.length ? (
          <div className="flex flex-col gap-1.5">
            <span className="text-sm font-medium">{t("postgres.roles.updated")}</span>
            {updates.map((u) => (
              <div key={u.kind + u.id} className="flex items-center gap-2 text-xs">
                {u.error ? (
                  <CircleX className="text-destructive-fg size-3.5 shrink-0" />
                ) : (
                  <RefreshCw className="text-muted-foreground size-3.5 shrink-0" />
                )}
                <span className="font-medium">{u.name}</span>
                {u.error ? (
                  <span title={u.error} className="text-destructive-fg min-w-0 truncate text-xs">
                    {u.error}
                  </span>
                ) : u.job_id ? (
                  <RouterLink
                    to={`/jobs/${u.job_id}`}
                    className="text-muted-foreground hover:text-foreground ml-auto inline-flex items-center gap-1 text-xs"
                  >
                    {t("postgres.roles.job")}
                    <ExternalLink className="size-3" />
                  </RouterLink>
                ) : null}
              </div>
            ))}
          </div>
        ) : null}
        <DialogFooter>
          <Button
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.close")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
