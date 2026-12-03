import { useTranslation } from "react-i18next";
import FormActions from "@/components/FormActions";
import { CommentEnabledFields, PortProtocolFields } from "./RuleFields";
import { useImmer } from "use-immer";
import { useState } from "react";
import { tx } from "@/i18n";
import { countryName } from "@/components/shield/shield";
import { TriangleAlert } from "lucide-react";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Input } from "@/components/ui/input";
import SourceTags from "@/components/SourceTags";
import {
  newKey,
  nftPreview,
  keptOnly,
  ruleErrors,
  ruleSourceLists,
  ruleWarnings,
  asnTag,
  sourceGroups,
  sourceSuggestions,
  tagLabel,
  touchesDbPort,
  type RuleAction,
  type RuleDraft,
  type RuleFamily,
  type RuleProtocol,
} from "./fw";
import type { IpList, Port } from "@/api/gen";

type Props = {
  rule?: RuleDraft | null;
  baseRule?: RuleDraft | null;
  serverErrors?: Record<string, string>;
  presetIface?: string;
  lists?: IpList[];
  geo?: string[];
  exceptions?: string[];
  essentials?: Port[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onSave?: (rule: RuleDraft) => void };
export default function RuleSheet({
  rule = null,
  baseRule = null,
  serverErrors = {},
  presetIface = "",
  lists = [],
  geo = [],
  exceptions = [],
  essentials = [],
  open = false,
  onOpenChange,
  onSave,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    action: "accept" as RuleAction,
    family: "any" as RuleFamily,
    protocol: "tcp" as RuleProtocol,
    ports: "",
    sources: [] as string[],
    iface: "",
    comment: "",
    enabled: true,
  });
  const [touched, setTouched] = useState(false);
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      const r = rule;
      updateForm((d) => {
        Object.assign(d, {
          action: r?.action ?? "accept",
          family: r?.family ?? "any",
          protocol: r?.protocol ?? (presetIface ? "any" : "tcp"),
          ports: r?.ports ?? "",
          sources: [...(r?.sources ?? [])],
          iface: r?.iface ?? presetIface,
          comment: r?.comment ?? "",
          enabled: !r?.disabled,
        });
      });
      setTouched(false);
    }
  }
  function edit(fn: (d: typeof form) => void) {
    updateForm(fn);
    if (open) setTouched(true);
  }
  const actions = (["accept", "only", "drop", "reject"] as RuleAction[]).map((a) => ({
    value: a,
    label: t(`firewall.actions.${a}`),
  }));
  const protocols = [
    {
      value: "tcp" as RuleProtocol,
      label: "TCP",
    },
    {
      value: "udp" as RuleProtocol,
      label: "UDP",
    },
    {
      value: "any" as RuleProtocol,
      label: t("firewall.any"),
    },
  ];
  const families = [
    { value: "any" as RuleFamily, label: t("firewall.bothFamilies") },
    { value: "ipv4" as RuleFamily, label: "IPv4" },
    { value: "ipv6" as RuleFamily, label: "IPv6" },
  ];
  const errors = ruleErrors(
    form,
    tx,
    touched ? {} : serverErrors,
    keptOnly(baseRule, form) ? [] : essentials,
  );
  const dbWarn =
    form.action === "accept" &&
    !form.sources.length &&
    !!form.ports.trim() &&
    touchesDbPort(form.ports);
  const preview = nftPreview(form);
  const warnings = ruleWarnings(form, {
    geo: geo,
    exceptions: exceptions,
    essentials: essentials,
  });
  const suggestions = sourceSuggestions(ruleSourceLists(lists), sourceGroups(tx), countryName, [
    "@allowlist",
    "@blocklist",
  ]);
  function save() {
    if (Object.keys(errors).length) return;
    onSave?.({
      key: rule?.key ?? newKey(),
      id: rule?.id,
      disabled: !form.enabled,
      family: form.family,
      protocol: form.protocol,
      ports: form.ports.replace(/\s+/g, ""),
      sources: form.sources,
      iface: form.iface.trim(),
      action: form.action,
      comment: form.comment.trim(),
      removed: false,
    });
    onOpenChange?.(false);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="sm" initialFocus>
        <SheetHeader>
          <SheetTitle>
            {rule ? t("firewall.rule.editTitle") : t("firewall.rule.newTitle")}
          </SheetTitle>
          <SheetDescription>{t("firewall.rule.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="fw-rule"
            onSubmit={(e) => {
              e.preventDefault();
              save();
            }}
            className="contents"
          >
            <SheetSection>
              <Field>
                <FieldLabel>{t("firewall.action")}</FieldLabel>
                <div>
                  <SegmentedControl
                    value={form.action}
                    onValueChange={(v) =>
                      edit((d) => {
                        d.action = v;
                      })
                    }
                    options={actions}
                  />
                </div>
              </Field>
              <PortProtocolFields
                id="fw-ports"
                label={t("firewall.rule.ports")}
                value={form.ports}
                onChange={(v) =>
                  edit((d) => {
                    d.ports = v;
                  })
                }
                protocol={form.protocol}
                protocols={protocols}
                onProtocol={(v) =>
                  edit((d) => {
                    d.protocol = v;
                  })
                }
                error={errors.ports}
                input={{ placeholder: t("firewall.rule.portsPlaceholder") }}
              />
              <Field data-invalid={!!errors.family || undefined}>
                <FieldLabel>{t("firewall.rule.family")}</FieldLabel>
                <div>
                  <SegmentedControl
                    value={form.family}
                    onValueChange={(v) =>
                      edit((d) => {
                        d.family = v;
                      })
                    }
                    options={families}
                  />
                </div>
                <FieldDescription>{t("firewall.rule.familyHint")}</FieldDescription>
                {errors.family ? <FieldError>{errors.family}</FieldError> : null}
              </Field>
              <Field data-invalid={!!errors.sources || undefined}>
                <FieldLabel>{t("firewall.sources")}</FieldLabel>
                <SourceTags
                  value={form.sources}
                  onValueChange={(v) =>
                    edit((d) => {
                      d.sources = v;
                    })
                  }
                  aria-label={t("firewall.sources")}
                  options={suggestions}
                  label={(s) => tagLabel(s, lists, countryName)}
                  convert={asnTag}
                  placeholder={t("firewall.anySource")}
                />
                <FieldDescription>{t("firewall.rule.sourcesHint")}</FieldDescription>
                {errors.sources ? <FieldError>{errors.sources}</FieldError> : null}
              </Field>
              <Field data-invalid={!!errors.interface || undefined}>
                <FieldLabel htmlFor="fw-iface">{t("firewall.rule.iface")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="fw-iface"
                  value={form.iface}
                  onChange={(e) =>
                    edit((d) => {
                      d.iface = e.target.value;
                    })
                  }
                  maxLength={15}
                  placeholder={t("firewall.rule.ifaceAny")}
                />
                <FieldDescription>{t("firewall.rule.ifaceHint")}</FieldDescription>
                {errors.interface ? <FieldError>{errors.interface}</FieldError> : null}
              </Field>
            </SheetSection>
            <SheetSection>
              <CommentEnabledFields
                id="fw"
                comment={form.comment}
                onComment={(v) =>
                  edit((d) => {
                    d.comment = v;
                  })
                }
                enabled={form.enabled}
                onEnabled={(v) =>
                  updateForm((d) => {
                    d.enabled = v;
                  })
                }
                placeholder={t("firewall.rule.commentPlaceholder")}
                error={errors.comment}
              />
            </SheetSection>
            <SheetSection>
              {dbWarn ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("firewall.rule.dbWarn")}</AlertDescription>
                </Alert>
              ) : null}
              {warnings.map((w) => (
                <Alert key={w} variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t(`firewall.rule.warn.${w}`)}</AlertDescription>
                </Alert>
              ))}
              {form.action === "only" ? (
                <p className="text-muted-foreground text-sm">{t("firewall.rule.onlyHint")}</p>
              ) : null}
              {errors.rule ? <FieldError>{errors.rule}</FieldError> : null}
              <div className="bg-muted/50 text-foreground/90 rounded-lg border px-3 py-2.5 font-mono text-xs whitespace-pre-wrap [overflow-wrap:anywhere]">
                {preview}
              </div>
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="fw-rule"
            disabled={Object.keys(errors).length > 0}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("firewall.rule.toDraft")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
