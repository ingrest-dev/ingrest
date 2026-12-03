import { useTranslation } from "react-i18next";
import { useState, type ElementType } from "react";
import { Plus, Trash2, TriangleAlert } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { updateRuntimeSettings, type RuntimeSettings } from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import FormSection from "@/components/FormSection";
import SettingRow from "@/components/SettingRow";
import IgnoreDialog from "@/components/runtime/IgnoreDialog";
import RuleSheet, { type RuleTarget } from "@/components/runtime/RuleSheet";
import {
  customIcon,
  customSummary,
  defaultSeverity,
  isOptIn,
  kindIcons,
  optInRules,
  ruleIcons,
  ruleOn,
  ruleTitle,
  runtimeRules,
  type RuntimeRule,
} from "@/components/runtime/runtime";
import { severityVariant } from "@/components/alerts/alerts";
import { Badge } from "@/components/kit/badge";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { tx } from "@/i18n";

type Props = { settings: RuntimeSettings; customError?: string };

export default function RulesTab({ settings, customError }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [draft, setDraft] = useState<RuntimeSettings>(settings);
  const [seen, setSeen] = useState(settings);
  if (seen !== settings) {
    setSeen(settings);
    const edited =
      JSON.stringify({ ...draft, retention_days: 0 }) !==
      JSON.stringify({ ...seen, retention_days: 0 });
    setDraft(edited ? { ...draft, retention_days: settings.retention_days } : settings);
  }
  const { busy, message, run } = useSubmit({ known: [] });
  const [addOpen, setAddOpen] = useState(false);
  const [target, setTarget] = useState<RuleTarget | null>(null);
  const [sheetOpen, setSheetOpen] = useState(false);
  function edit(next: RuleTarget) {
    setTarget(next);
    setSheetOpen(true);
  }
  const dirty = JSON.stringify(draft) !== JSON.stringify(settings);
  function toggle(rule: RuntimeRule, on: boolean) {
    setDraft((d) => {
      if (isOptIn(rule)) {
        const enabled = optInRules.filter((r) => (r === rule ? on : ruleOn(d, r)));
        return { ...d, enabled: enabled as never[] };
      }
      const disabled = d.disabled.filter((r) => r !== rule);
      return { ...d, disabled: on ? disabled : [...disabled, rule as never].sort() };
    });
  }
  function toggleCustom(i: number, on: boolean) {
    setDraft((d) => ({
      ...d,
      custom: d.custom.map((r, j) => (j === i ? { ...r, enabled: on } : r)),
    }));
  }
  async function save() {
    await run(async () => {
      const { data } = await updateRuntimeSettings({ body: draft });
      if (data) setDraft(data);
      notifySuccess(t("common.saved"));
      await qc.invalidateQueries({ queryKey: ["runtime"] });
    });
  }
  return (
    <div className="flex flex-col gap-6">
      <FormSection
        title={t("runtime.rules.title")}
        description={t("runtime.rules.subtitle")}
        action={
          <Button
            variant="outline"
            disabled={draft.custom.length >= 50}
            onClick={() => edit({ custom: "new" })}
          >
            <Plus />
            {t("runtime.custom.add")}
          </Button>
        }
        bodyClass="gap-0 p-0 divide-y"
        footer={
          <FormFooter dirty={dirty} busy={busy} onSave={save} onCancel={() => setDraft(settings)} />
        }
      >
        <div>
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">{t("runtime.ignore.rule")}</TableHead>
                <TableHead>{t("runtime.custom.severity")}</TableHead>
                <TableHead className="w-16 pr-4 text-right">{t("runtime.custom.on")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {runtimeRules.map((r) => {
                const sev = draft.severity[r] || defaultSeverity[r];
                return (
                  <TableRow
                    key={r}
                    className="cursor-pointer"
                    onActivate={() => edit({ builtin: r })}
                  >
                    <TableCell className="w-full max-w-0 pl-4">
                      <RuleCell
                        icon={ruleIcons[r]}
                        title={ruleTitle(r)}
                        sub={tx(`runtime.rule.${r}.hint`)}
                        badge={isOptIn(r) ? t("runtime.rule.noisy") : undefined}
                      />
                    </TableCell>
                    <TableCell>
                      <Badge variant={severityVariant[sev]}>{tx(`alerts.severity.${sev}`)}</Badge>
                    </TableCell>
                    <TableCell className="pr-4 text-right" onClick={(e) => e.stopPropagation()}>
                      <Switch
                        aria-label={ruleTitle(r)}
                        checked={ruleOn(draft, r)}
                        onCheckedChange={(v) => toggle(r, v)}
                      />
                    </TableCell>
                  </TableRow>
                );
              })}
              {draft.custom.map((r, i) => (
                <TableRow
                  key={r.id || `new:${i}`}
                  className="cursor-pointer"
                  onActivate={() => edit({ custom: i })}
                >
                  <TableCell className="w-full max-w-0 pl-4">
                    <RuleCell
                      icon={kindIcons[r.kind] ?? customIcon}
                      title={r.name}
                      sub={[r.workload, customSummary(r)].filter(Boolean).join(" · ")}
                      mono
                      badge={t("runtime.custom.badge")}
                    />
                  </TableCell>
                  <TableCell>
                    <Badge variant={severityVariant[r.severity]}>
                      {tx(`alerts.severity.${r.severity}`)}
                    </Badge>
                  </TableCell>
                  <TableCell className="pr-4 text-right" onClick={(e) => e.stopPropagation()}>
                    <Switch
                      aria-label={r.name}
                      checked={r.enabled}
                      onCheckedChange={(v) => toggleCustom(i, v)}
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
        {customError ? (
          <div className="px-4 py-3">
            <Alert variant="warning">
              <TriangleAlert />
              <AlertDescription className="break-words">
                {t("runtime.custom.refused", { error: customError })}
              </AlertDescription>
            </Alert>
          </div>
        ) : null}
        <SettingRow label={t("runtime.rules.ignores")} hint={t("runtime.rules.ignoresHint")}>
          <Button variant="outline" onClick={() => setAddOpen(true)}>
            <Plus />
            {t("runtime.ignore.add")}
          </Button>
        </SettingRow>
        {draft.ignores.length ? (
          <div className="overflow-x-auto">
            <Table className="min-w-[720px]">
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="pl-4">{t("runtime.ignore.rule")}</TableHead>
                  <TableHead>{t("runtime.col.workload")}</TableHead>
                  <TableHead>{t("runtime.binary")}</TableHead>
                  <TableHead>{t("runtime.ignore.parent")}</TableHead>
                  <TableHead>{t("runtime.ignore.path")}</TableHead>
                  <TableHead className="w-12 pr-4" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {draft.ignores.map((ig, i) => (
                  <TableRow
                    key={`${i}:${ig.rule}:${ig.workload}:${ig.binary}:${ig.parent}:${ig.path}`}
                  >
                    <TableCell className="pl-4">
                      {ig.rule
                        ? ruleTitle(ig.rule, draft.custom.find((c) => c.id === ig.rule)?.name)
                        : t("runtime.ignore.anyRule")}
                    </TableCell>
                    <TableCell className="font-mono text-xs">{ig.workload || "—"}</TableCell>
                    <TableCell className="font-mono text-xs">{ig.binary || "—"}</TableCell>
                    <TableCell className="font-mono text-xs">{ig.parent || "—"}</TableCell>
                    <TableCell className="font-mono text-xs break-all">{ig.path || "—"}</TableCell>
                    <TableCell className="pr-4">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("common.delete")}
                        onClick={() =>
                          setDraft((d) => ({
                            ...d,
                            ignores: d.ignores.filter((_, j) => j !== i),
                          }))
                        }
                      >
                        <Trash2 />
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        ) : null}
        {message ? (
          <div className="px-4 py-3">
            <ErrorAlert>{message}</ErrorAlert>
          </div>
        ) : null}
      </FormSection>
      <RuleSheet
        open={sheetOpen}
        onOpenChange={setSheetOpen}
        settings={draft}
        target={target}
        onApply={setDraft}
      />
      <IgnoreDialog
        custom={draft.custom}
        open={addOpen}
        onOpenChange={setAddOpen}
        onAdd={(ig) => setDraft((d) => ({ ...d, ignores: [...d.ignores, ig] }))}
      />
    </div>
  );
}

function RuleCell({
  icon,
  title,
  sub,
  mono,
  badge,
}: {
  icon: ElementType;
  title: string;
  sub: string;
  mono?: boolean;
  badge?: string;
}) {
  return (
    <div className="flex min-w-0 items-start gap-3">
      <Dynamic is={icon} className="text-muted-foreground mt-0.5 size-4 shrink-0" />
      <div className="flex min-w-0 flex-col gap-0.5">
        <span className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-medium whitespace-normal break-words">{title}</span>
          {badge ? <Badge variant="muted">{badge}</Badge> : null}
        </span>
        <span
          className={cn("text-muted-foreground truncate text-xs", mono && "font-mono")}
          title={sub}
        >
          {sub}
        </span>
      </div>
    </div>
  );
}
