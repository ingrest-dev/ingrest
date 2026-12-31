import { useTranslation } from "react-i18next";
import { useState } from "react";
import { EyeOff, Trash2 } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { deleteRuntimeFinding, type RuntimeFinding } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import FactGrid from "@/components/FactGrid";
import WorkloadLabel from "@/components/outbound/WorkloadLabel";
import IgnoreDialog from "@/components/runtime/IgnoreDialog";
import { Badge } from "@/components/kit/badge";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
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
import { severityVariant } from "@/components/alerts/alerts";
import { formatDateTime, formatRelative } from "@/composables/datetime";
import { describeError, notifySuccess } from "@/composables/feedback";
import { tx } from "@/i18n";
import { baseName, isBuiltin, isOptIn, ruleTitle, targetText } from "@/components/runtime/runtime";

type Props = {
  finding: RuntimeFinding | null;
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
};

export default function FindingSheet({ finding, open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const f = finding;
  const [ignoreOpen, setIgnoreOpen] = useState(false);
  const [removeOpen, setRemoveOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function remove() {
    if (!f) return;
    setBusy(true);
    setError("");
    try {
      await deleteRuntimeFinding({ path: { id: f.id } });
      setRemoveOpen(false);
      onOpenChange?.(false);
      notifySuccess(t("common.deleted"));
      void qc.invalidateQueries({ queryKey: ["runtime"] });
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  const facts = f
    ? [
        { k: t("runtime.col.workload"), v: <WorkloadLabel workload={f.workload} /> },
        { k: t("runtime.col.count"), v: String(f.count) },
        {
          k: t("runtime.firstSeen"),
          v: formatRelative(f.first_seen),
          title: formatDateTime(f.first_seen, { seconds: true }),
        },
        {
          k: t("runtime.col.lastSeen"),
          v: formatRelative(f.last_seen),
          title: formatDateTime(f.last_seen, { seconds: true }),
        },
      ]
    : [];
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="md">
          <SheetHeader>
            <div className="flex items-start gap-3">
              <div className="flex min-w-0 flex-1 flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <SheetTitle>
                    {f ? ruleTitle(f.rule, f.rule_name || t("runtime.custom.deleted")) : ""}
                  </SheetTitle>
                  {f ? (
                    <Badge variant={severityVariant[f.severity]}>
                      {tx(`alerts.severity.${f.severity}`)}
                    </Badge>
                  ) : null}
                </div>
                <SheetDescription className="font-mono text-xs break-all">
                  {f ? targetText(f.target) : ""}
                </SheetDescription>
              </div>
              {f ? (
                <DropdownMenu>
                  <ActionsTrigger header />
                  <DropdownMenuContent align="end">
                    <DropdownMenuItem onClick={() => setIgnoreOpen(true)}>
                      <EyeOff />
                      {t("runtime.ignore.action")}
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      variant="destructive"
                      onClick={() => {
                        setError("");
                        setRemoveOpen(true);
                      }}
                    >
                      <Trash2 />
                      {t("common.delete")}
                    </DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
              ) : null}
            </div>
          </SheetHeader>
          <FactGrid items={facts} />
          {f ? (
            <SheetBody>
              <SheetSection title={t("runtime.why")}>
                <p className="text-sm">
                  {isBuiltin(f.rule) ? tx(`runtime.rule.${f.rule}.hint`) : t("runtime.custom.why")}
                </p>
              </SheetSection>
              <SheetSection title={t("runtime.process")}>
                <dl className="grid gap-2 text-sm">
                  <div className="flex flex-col gap-0.5">
                    <dt className="text-muted-foreground text-xs">{t("runtime.binary")}</dt>
                    <dd className="font-mono text-xs break-all">{f.binary}</dd>
                  </div>
                  {f.args ? (
                    <div className="flex flex-col gap-0.5">
                      <dt className="text-muted-foreground text-xs">{t("runtime.args")}</dt>
                      <dd className="font-mono text-xs break-all">{f.args}</dd>
                    </div>
                  ) : null}
                  <div className="flex flex-col gap-0.5">
                    <dt className="text-muted-foreground text-xs">{t("runtime.uid")}</dt>
                    <dd className="font-mono text-xs">{f.uid}</dd>
                  </div>
                </dl>
              </SheetSection>
              <SheetSection title={t("runtime.chain")}>
                <ol className="flex flex-col gap-1 font-mono text-xs">
                  {[f.binary, f.parent, ...f.chain].filter(Boolean).map((b, i) => (
                    <li key={`${i}:${b}`} className="flex min-w-0 gap-2">
                      <span className="text-muted-foreground w-4 shrink-0 text-right tabular-nums">
                        {i}
                      </span>
                      <span className="min-w-0 break-all">{b}</span>
                    </li>
                  ))}
                </ol>
              </SheetSection>
            </SheetBody>
          ) : null}
        </SheetContent>
      </Sheet>
      {f ? (
        <IgnoreDialog
          open={ignoreOpen}
          onOpenChange={setIgnoreOpen}
          initial={{
            rule: isBuiltin(f.rule) || f.rule_name ? f.rule : "",
            name: f.rule_name,
            workload: f.workload,
            binary: f.binary,
            parent: isOptIn(f.rule) && f.parent ? baseName(f.parent) : "",
            path: "",
          }}
        />
      ) : null}
      <ConfirmDialog
        open={removeOpen}
        onOpenChange={setRemoveOpen}
        title={t("runtime.removeTitle")}
        message={t("runtime.removeText")}
        confirmText={t("common.delete")}
        destructive
        busy={busy}
        error={error}
        onConfirm={() => void remove()}
      />
    </>
  );
}
