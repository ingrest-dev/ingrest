import { useTranslation } from "react-i18next";
import { useQuery } from "@tanstack/react-query";
import { ArrowUpRight, Copy, Trash2, TriangleAlert } from "lucide-react";
import { getCrash, type CrashEntry } from "@/api/gen";
import CodeView from "@/components/CodeView";
import FactGrid from "@/components/FactGrid";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifySuccess, writeText } from "@/composables/feedback";
import { tx } from "@/i18n";
import { crashKindVariant, crashesKey } from "./crashes";

type Props = {
  entry: CrashEntry | null;
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onDelete?: () => void;
};
export default function CrashSheet({ entry, open = false, onOpenChange, onDelete }: Props) {
  const { t } = useTranslation();
  const id = entry?.id ?? "";
  const detail = useQuery({
    queryKey: [...crashesKey, id],
    queryFn: async () => (await getCrash({ path: { id } })).data,
    enabled: open && !!id,
  });
  const d = detail.data;
  const facts = entry
    ? [
        {
          k: t("settings.crashes.facts.first"),
          v: formatRelative(entry.created_at),
          title: formatDate(entry.created_at),
        },
        {
          k: t("settings.crashes.facts.last"),
          v: formatRelative(entry.last_seen),
          title: formatDate(entry.last_seen),
        },
        { k: t("settings.crashes.facts.count"), v: entry.count },
        { k: t("settings.crashes.facts.version"), v: entry.version, mono: true },
      ]
    : [];
  async function copy() {
    if (d && (await writeText(d.report))) notifySuccess(t("settings.crashes.copied"));
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="lg">
        <SheetHeader>
          <div className="flex flex-wrap items-start gap-3">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <div className="flex flex-wrap items-center gap-2">
                <SheetTitle>{t("settings.crashes.sheetTitle")}</SheetTitle>
                {entry ? (
                  <Badge variant={crashKindVariant(entry.kind)}>
                    {tx(`settings.crashes.kinds.${entry.kind}`)}
                  </Badge>
                ) : null}
              </div>
              <SheetDescription className="truncate font-mono text-xs">
                {entry?.source}
              </SheetDescription>
            </div>
            {entry ? (
              <div className="flex items-center gap-2">
                <Button
                  variant="outline"
                  disabled={!d}
                  render={<a href={d?.issue_url} target="_blank" rel="noopener noreferrer" />}
                  nativeButton={false}
                >
                  <ArrowUpRight />
                  {t("settings.crashes.issue")}
                </Button>
                <DropdownMenu>
                  <ActionsTrigger header />
                  <DropdownMenuContent align="end">
                    <DropdownMenuItem
                      disabled={!d}
                      onClick={() => {
                        void copy();
                      }}
                    >
                      <Copy />
                      {t("settings.crashes.copy")}
                    </DropdownMenuItem>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem variant="destructive" onClick={onDelete}>
                      <Trash2 />
                      {t("common.delete")}
                    </DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
              </div>
            ) : null}
          </div>
        </SheetHeader>
        <FactGrid items={facts} />
        <SheetBody>
          <SheetSection className="gap-3">
            <Alert variant="warning">
              <TriangleAlert />
              <AlertTitle>{t("settings.crashes.publicTitle")}</AlertTitle>
              <AlertDescription>{t("settings.crashes.publicText")}</AlertDescription>
            </Alert>
          </SheetSection>
          <SheetSection title={t("settings.crashes.message")} className="gap-3">
            <CodeView text={entry?.message ?? ""} lineNumbers={false} wrap maxHeight="none" />
          </SheetSection>
          <SheetSection
            title={t("settings.crashes.stack")}
            description={t(
              entry?.kind === "ui" ? "settings.crashes.stackHintUi" : "settings.crashes.stackHint",
            )}
            className="gap-3"
          >
            {detail.isPending ? (
              <Skeleton className="h-40" />
            ) : detail.isError ? (
              <ErrorAlert>{describeError(detail.error)}</ErrorAlert>
            ) : (
              <CodeView
                text={d?.stack ?? ""}
                empty={t("settings.crashes.noStack")}
                lineNumbers={false}
                wrap
                maxHeight="none"
              />
            )}
          </SheetSection>
        </SheetBody>
      </SheetContent>
    </Sheet>
  );
}
