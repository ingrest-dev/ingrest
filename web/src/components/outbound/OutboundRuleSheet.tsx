import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import SearchSelect from "@/components/SearchSelect";
import { useQueryClient } from "@tanstack/react-query";
import {
  createOutboundRule,
  dryRunOutboundRule,
  updateOutboundRule,
  type OutboundDryRun,
  type OutboundRule,
  type OutboundRuleInput,
} from "@/api/gen";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import WorkloadLabel from "@/components/outbound/WorkloadLabel";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { fieldErrors, notifyError } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { ArrowRightLeft, Ban, CircleAlert } from "lucide-react";

type Props = {
  rule?: OutboundRule;
  name?: string;
  workload?: string;
  workloads: string[];
} & { open: boolean; onOpenChange?: (value: boolean) => void };
export default function OutboundRuleSheet({
  rule,
  name,
  workload,
  workloads,
  open,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const ALL = "__all__";
  const [form, updateForm] = useImmer<OutboundRuleInput>({
    workload: "",
    name: "",
    action: "block",
    answers: [],
    note: "",
    enabled: true,
  });
  const { busy, errors, run, clear } = useSubmit();
  const [preview, setPreview] = useState<OutboundDryRun>();
  const [checked, setChecked] = useState(false);
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      clear();
      setPreview(undefined);
      setChecked(false);
      updateForm((d) => {
        Object.assign(d, {
          workload: rule?.workload ?? workload ?? "",
          name: rule?.name ?? name ?? "",
          action: rule?.action ?? "block",
          answers: [...(rule?.answers ?? [])],
          note: rule?.note ?? "",
          enabled: rule?.enabled ?? true,
        });
      });
    }
  }
  const formKey = JSON.stringify([form.name, form.workload, form.action, form.answers?.length]);
  const [seenKey, setSeenKey] = useState(formKey);
  if (seenKey !== formKey) {
    setSeenKey(formKey);
    setPreview(undefined);
    setChecked(false);
  }
  const scope = form.workload || ALL;
  const setScope = (v: string) => {
    updateForm((d) => {
      d.workload = v === ALL ? "" : v;
    });
  };
  const options = [...new Set([...workloads, form.workload])].filter(Boolean).sort();
  function toastOther(err: unknown) {
    if (Object.keys(fieldErrors(err).fields).length) return false;
    notifyError(err);
    return true;
  }
  function dryRun() {
    return run(async () => {
      setPreview(
        (
          await dryRunOutboundRule({
            body: form,
          })
        ).data,
      );
      setChecked(true);
    }, toastOther);
  }
  function save() {
    return run(async () => {
      if (rule)
        await updateOutboundRule({
          path: {
            id: rule.id,
          },
          body: form,
        });
      else
        await createOutboundRule({
          body: form,
        });
      await qc.invalidateQueries({
        queryKey: ["outbound"],
      });
      onOpenChange?.(false);
    }, toastOther);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="sm" initialFocus>
        <SheetHeader>
          <SheetTitle>{rule ? t("outbound.rules.edit") : t("outbound.rules.add")}</SheetTitle>
          <SheetDescription>{t("outbound.rules.subtitle")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <SheetSection>
            <Field data-invalid={!!errors["name"] || undefined}>
              <FieldLabel htmlFor="rule-name">{t("outbound.rules.name")}</FieldLabel>
              <Input
                className="font-mono"
                id="rule-name"
                value={form.name}
                onChange={(e) =>
                  updateForm((d) => {
                    d.name = e.target.value;
                  })
                }
                placeholder="*.example.com"
              />
              {errors["name"] ? (
                <FieldError>{errors["name"]}</FieldError>
              ) : (
                <FieldDescription>{t("outbound.rules.nameHint")}</FieldDescription>
              )}
            </Field>
            <Field>
              <FieldLabel>{t("outbound.rules.scope")}</FieldLabel>
              <SearchSelect
                value={scope}
                onValueChange={setScope}
                options={[
                  {
                    value: ALL,
                    label: t("outbound.rules.everyone"),
                  },
                  ...options.map((w) => ({
                    value: w,
                    label: w,
                  })),
                ]}
                option={({ option }) =>
                  option.value !== ALL ? (
                    <WorkloadLabel workload={option.value} />
                  ) : (
                    <span>{option.label}</span>
                  )
                }
              />
            </Field>
          </SheetSection>
          <SheetSection>
            <ChoiceGroup
              value={form.action}
              onValueChange={(v) =>
                updateForm((d) => {
                  d.action = v;
                })
              }
              className="sm:grid-cols-2"
            >
              <ChoiceTile
                value="block"
                icon={Ban}
                label={t("outbound.rules.block")}
                sub={t("outbound.rules.blockHint")}
              />
              <ChoiceTile
                value="override"
                icon={ArrowRightLeft}
                label={t("outbound.rules.override")}
                sub={t("outbound.rules.overrideHint")}
              />
            </ChoiceGroup>
            {form.action === "override" ? (
              <Field data-invalid={!!errors["answers"] || undefined}>
                <FieldLabel>{t("outbound.rules.answers")}</FieldLabel>
                <TagsInput
                  value={form.answers}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.answers = v;
                    })
                  }
                >
                  {(form.answers ?? []).map((a) => (
                    <TagsInputItem key={a} value={a}>
                      <TagsInputItemText />
                      <TagsInputItemDelete />
                    </TagsInputItem>
                  ))}
                  <TagsInputInput placeholder="10.0.0.5" />
                </TagsInput>
                {errors["answers"] ? <FieldError>{errors["answers"]}</FieldError> : null}
              </Field>
            ) : null}
          </SheetSection>
          {preview ? (
            <SheetSection>
              <Alert>
                <CircleAlert />
                <AlertDescription>
                  {preview.conflict ? (
                    <span>{t("outbound.rules.conflict")}</span>
                  ) : !preview.hits.length ? (
                    <span>{t("outbound.rules.noHits")}</span>
                  ) : (
                    <span>
                      {t("outbound.rules.hits", { count: preview.hits.length })}{" "}
                      <span className="text-muted-foreground break-words">
                        {preview.hits
                          .slice(0, 8)
                          .map((h) => h.name)
                          .join(", ")}
                      </span>
                    </span>
                  )}
                </AlertDescription>
              </Alert>
            </SheetSection>
          ) : null}
        </SheetBody>
        <SheetFooter>
          <Button
            type="button"
            variant="outline"
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          {!checked && !rule ? (
            <Button type="button" disabled={busy || !form.name} onClick={dryRun}>
              {busy ? <Spinner /> : null}
              {t("outbound.rules.check")}
            </Button>
          ) : (
            <Button type="button" disabled={busy} onClick={save}>
              {busy ? <Spinner /> : null}
              {t("common.save")}
            </Button>
          )}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
