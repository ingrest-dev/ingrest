import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { tx } from "@/i18n";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { TriangleAlert } from "lucide-react";
import type { Site, VulnPolicy } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldSeparator,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Switch } from "@/components/ui/switch";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { emptyPolicy } from "./vulns";
import SearchMultiSelect from "@/components/SearchMultiSelect";

type Props = {
  policy: VulnPolicy | null;
  sites: Site[];
  busy?: boolean;
  errors?: Record<string, string>;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSave?: (policy: VulnPolicy) => void;
};
export default function PolicySheet({
  policy,
  sites,
  busy,
  errors,
  open = false,
  onOpenChange,
  onSave,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer<
    VulnPolicy & {
      epssPct: number;
    }
  >({
    ...emptyPolicy(),
    epssPct: 10,
  });
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      const p: VulnPolicy = policy ? JSON.parse(JSON.stringify(policy)) : emptyPolicy();
      updateForm((d) => {
        Object.assign(d, p, {
          signals: {
            ...p.signals,
          },
          roles: [...p.roles],
          sites: [...p.sites],
          packages: [...p.packages],
          epssPct: Math.round(p.signals.epss * 1000) / 10,
        });
      });
    }
  }
  const err = (k: string) => errors?.[k];
  const actionOptions = (["notify", "quarantine", "stop"] as const).map((v) => ({
    value: v,
    label: t(`vulns.action.${v}`),
  }));
  const severityOptions = (["critical", "high", "medium", "low"] as const).map((v) => ({
    value: v,
    label: t(`vulns.sev.${v}`),
  }));
  const exposureOptions = (["public", "any"] as const).map((v) => ({
    value: v,
    label: t(`vulns.policy.exposure.${v}`),
  }));
  const aiOptions = (["off", "advise", "downgrade"] as const).map((v) => ({
    value: v,
    label: t(`vulns.policy.ai.${v}`),
  }));
  function toggle(list: string[], v: string) {
    const i = list.indexOf(v);
    if (i >= 0) list.splice(i, 1);
    else list.push(v);
  }
  function submit() {
    const { epssPct, ...p } = form;
    onSave?.({
      ...p,
      min_cvss: Number(p.min_cvss) || 0,
      grace_minutes: Number(p.grace_minutes) || 0,
      ai_confidence: Number(p.ai_confidence) || 0,
      signals: {
        ...p.signals,
        epss: Math.min(Math.max(Number(epssPct) || 0, 0), 100) / 100,
        new_hours: Number(p.signals.new_hours) || 0,
      },
    });
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>
            {policy ? t("vulns.policy.editTitle") : t("vulns.policy.newTitle")}
          </SheetTitle>
          <SheetDescription>{t("vulns.policy.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody className="p-5">
          <form
            id="vuln-policy"
            onSubmit={(e) => {
              e.preventDefault();
              submit();
            }}
          >
            <FieldGroup className="gap-5">
              <div className="grid grid-cols-[minmax(0,1fr)_auto] items-end gap-3">
                <Field data-invalid={!!err("name") || undefined}>
                  <FieldLabel htmlFor="vp-name">{t("vulns.policy.name")}</FieldLabel>
                  <Input
                    id="vp-name"
                    value={form.name}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.name = e.target.value;
                      })
                    }
                    maxLength={80}
                    required
                  />
                  {err("name") ? <FieldError>{err("name")}</FieldError> : null}
                </Field>
                <Field orientation="horizontal" className="h-9 w-auto">
                  <Switch
                    id="vp-enabled"
                    checked={form.enabled}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.enabled = v;
                      })
                    }
                  />
                  <FieldLabel htmlFor="vp-enabled">{t("vulns.policy.enabled")}</FieldLabel>
                </Field>
              </div>
              <Field>
                <FieldLabel>{t("vulns.policy.action")}</FieldLabel>
                <SegmentedControl
                  value={form.action}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.action = v;
                    })
                  }
                  options={actionOptions}
                  full
                />
                <FieldDescription>{t(`vulns.policy.actionHint.${form.action}`)}</FieldDescription>
              </Field>
              {form.action !== "notify" ? (
                <div className="grid grid-cols-2 gap-3">
                  <Field data-invalid={!!err("grace_minutes") || undefined}>
                    <FieldLabel htmlFor="vp-grace">{t("vulns.policy.grace")}</FieldLabel>
                    <Input
                      id="vp-grace"
                      value={form.grace_minutes}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.grace_minutes = Number(e.target.value);
                        })
                      }
                      type="number"
                      min={0}
                      max={1440}
                    />
                    {err("grace_minutes") ? <FieldError>{err("grace_minutes")}</FieldError> : null}
                  </Field>
                  {form.action === "quarantine" ? (
                    <Field orientation="horizontal" className="items-start self-end pb-2">
                      <Switch
                        id="vp-restore"
                        checked={form.auto_restore}
                        onCheckedChange={(v) =>
                          updateForm((d) => {
                            d.auto_restore = v;
                          })
                        }
                      />
                      <FieldLabel htmlFor="vp-restore">{t("vulns.policy.autoRestore")}</FieldLabel>
                    </Field>
                  ) : null}
                </div>
              ) : null}
              <FieldSeparator />
              <Field>
                <FieldLabel>{t("vulns.policy.minSeverity")}</FieldLabel>
                <SegmentedControl
                  value={form.min_severity}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.min_severity = v;
                    })
                  }
                  options={severityOptions}
                  full
                />
              </Field>
              <div className="grid grid-cols-3 gap-3">
                <Field data-invalid={!!err("min_cvss") || undefined}>
                  <FieldLabel htmlFor="vp-cvss">{t("vulns.policy.minCvss")}</FieldLabel>
                  <Input
                    id="vp-cvss"
                    value={form.min_cvss}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.min_cvss = Number(e.target.value);
                      })
                    }
                    type="number"
                    min={0}
                    max={10}
                    step="0.1"
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="vp-epss">{t("vulns.policy.epss")}</FieldLabel>
                  <Input
                    id="vp-epss"
                    value={form.epssPct}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.epssPct = Number(e.target.value);
                      })
                    }
                    type="number"
                    min={0}
                    max={100}
                    step="0.1"
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="vp-new">{t("vulns.policy.newHours")}</FieldLabel>
                  <Input
                    id="vp-new"
                    value={form.signals.new_hours}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.signals.new_hours = Number(e.target.value);
                      })
                    }
                    type="number"
                    min={0}
                    max={720}
                  />
                </Field>
              </div>
              <Field orientation="horizontal" className="items-start">
                <Switch
                  id="vp-kev"
                  checked={form.signals.kev}
                  onCheckedChange={(v) =>
                    updateForm((d) => {
                      d.signals.kev = v;
                    })
                  }
                />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="vp-kev">{t("vulns.policy.kev")}</FieldLabel>
                  <FieldDescription>{t("vulns.policy.signalsHint")}</FieldDescription>
                </div>
              </Field>
              <FieldSeparator />
              <Field>
                <FieldLabel>{t("vulns.policy.roles")}</FieldLabel>
                <div className="flex flex-col gap-2.5">
                  {["runtime", "build"].map((r) => (
                    <label
                      key={r}
                      htmlFor={`vp-role-${r}`}
                      className="flex items-start gap-2.5 text-sm"
                    >
                      <Checkbox
                        id={`vp-role-${r}`}
                        checked={form.roles.includes(r)}
                        onCheckedChange={() =>
                          updateForm((d) => {
                            toggle(d.roles, r);
                          })
                        }
                        className="mt-0.5"
                      />
                      <span className="flex flex-col gap-0.5">
                        <span>{tx(`vulns.role.${r}`)}</span>
                        <span className="text-muted-foreground text-xs">
                          {tx(`vulns.policy.roleHint.${r}`)}
                        </span>
                      </span>
                    </label>
                  ))}
                </div>
                {err("roles") ? <FieldError>{err("roles")}</FieldError> : null}
              </Field>
              <Field orientation="horizontal" className="items-start">
                <Switch
                  id="vp-dev"
                  checked={form.include_dev}
                  onCheckedChange={(v) =>
                    updateForm((d) => {
                      d.include_dev = v;
                    })
                  }
                />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="vp-dev">{t("vulns.policy.includeDev")}</FieldLabel>
                  <FieldDescription
                    className={cn(
                      form.include_dev && form.action !== "notify" ? "text-warning-fg" : "",
                    )}
                  >
                    {form.include_dev && form.action !== "notify" ? (
                      <TriangleAlert className="mr-1 inline size-3.5 align-[-2px]" />
                    ) : null}
                    {t("vulns.policy.includeDevHint")}
                  </FieldDescription>
                </div>
              </Field>
              <Field orientation="horizontal" className="items-start">
                <Switch
                  id="vp-fix"
                  checked={form.fix_available}
                  onCheckedChange={(v) =>
                    updateForm((d) => {
                      d.fix_available = v;
                    })
                  }
                />
                <FieldLabel htmlFor="vp-fix">{t("vulns.policy.fixAvailable")}</FieldLabel>
              </Field>
              <FieldSeparator />
              <Field>
                <FieldLabel>{t("vulns.policy.exposure.title")}</FieldLabel>
                <SegmentedControl
                  value={form.exposure}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.exposure = v;
                    })
                  }
                  options={exposureOptions}
                  full
                />
                <FieldDescription>
                  {t(`vulns.policy.exposure.hint.${form.exposure}`)}
                </FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="vp-sites">{t("vulns.policy.sites")}</FieldLabel>
                <SearchMultiSelect
                  id="vp-sites"
                  mono
                  options={sites.map((s) => ({ value: s.id, label: s.name }))}
                  value={form.sites}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.sites = v;
                    })
                  }
                  placeholder={t("vulns.policy.sitesAll")}
                />
                <FieldDescription>{t("vulns.policy.sitesHint")}</FieldDescription>
              </Field>
              <Field
                data-invalid={
                  Object.keys(errors ?? {}).some((k) => k.startsWith("packages")) || undefined
                }
              >
                <FieldLabel>{t("vulns.policy.packages")}</FieldLabel>
                <TagsInput
                  value={form.packages}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.packages = v;
                    })
                  }
                  addOnBlur={true}
                  addOnPaste={true}
                  delimiter={/[\s,]+/}
                  className="font-mono text-xs"
                >
                  {form.packages.map((p) => (
                    <TagsInputItem key={p} value={p}>
                      <TagsInputItemText />
                      <TagsInputItemDelete />
                    </TagsInputItem>
                  ))}
                  <TagsInputInput placeholder="openssl, @angular/*" />
                </TagsInput>
                <FieldDescription>{t("vulns.policy.packagesHint")}</FieldDescription>
              </Field>
              <FieldSeparator />
              <Field>
                <FieldLabel>{t("vulns.policy.ai.title")}</FieldLabel>
                <SegmentedControl
                  value={form.ai}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.ai = v;
                    })
                  }
                  options={aiOptions}
                  full
                />
                <FieldDescription>{t(`vulns.policy.ai.hint.${form.ai}`)}</FieldDescription>
              </Field>
              {form.ai === "downgrade" ? (
                <Field className="max-w-[200px]">
                  <FieldLabel htmlFor="vp-conf">{t("vulns.policy.ai.confidence")}</FieldLabel>
                  <Input
                    id="vp-conf"
                    value={form.ai_confidence}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.ai_confidence = Number(e.target.value);
                      })
                    }
                    type="number"
                    min={0}
                    max={1}
                    step="0.05"
                  />
                </Field>
              ) : null}
            </FieldGroup>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="vuln-policy"
            busy={busy}
            disabled={!form.name.trim() || !form.roles.length}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
