import { useTranslation } from "react-i18next";
import { asSuggestions } from "@/composables/suggest";
import SuggestInput from "@/components/SuggestInput";
import SegmentedControl from "@/components/SegmentedControl";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { useAppFormState } from "@/components/deploy/editor";

export default function TriggerFields() {
  const { t } = useTranslation();
  const {
    f,
    updateF,
    prebuilt,
    ghBranchSelect,
    ghBranchList,
    branchOptions,
    imageTriggerOptions,
    triggerOptions,
    setTrigger,
    err,
  } = useAppFormState();
  return (
    <>
      {prebuilt ? (
        <Field>
          <FieldLabel>{t("deploy.form.trigger")}</FieldLabel>
          <SegmentedControl
            value={f.imageTrigger}
            onValueChange={(v) =>
              updateF((d) => {
                d.imageTrigger = v;
              })
            }
            options={imageTriggerOptions}
          />
          <FieldDescription>
            {f.imageTrigger === "webhook"
              ? t("deploy.form.imageWebhookHint")
              : t("deploy.hook.onManual")}
          </FieldDescription>
        </Field>
      ) : (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field>
            <FieldLabel>{t("deploy.form.trigger")}</FieldLabel>
            <SegmentedControl
              value={f.trigger}
              onValueChange={setTrigger}
              options={triggerOptions}
            />
          </Field>
          <Field data-invalid={!!err("spec.source.branch") || undefined}>
            <FieldLabel htmlFor="app-branch">
              {f.trigger === "tag" ? t("deploy.form.tagPattern") : t("deploy.form.branch")}
            </FieldLabel>
            {ghBranchSelect ? (
              <Select
                value={f.branch}
                onValueChange={(v) =>
                  updateF((d) => {
                    d.branch = v;
                  })
                }
              >
                <SelectTrigger id="app-branch" className="w-full font-mono">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {ghBranchList.map((b) => (
                    <SelectItem key={b} value={b} className="font-mono">
                      {b}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            ) : (
              <SuggestInput
                mono
                id="app-branch"
                value={f.branch}
                onValueChange={(v) =>
                  updateF((d) => {
                    d.branch = v;
                  })
                }
                options={asSuggestions(branchOptions)}
                spellCheck="false"
                placeholder={f.trigger === "tag" ? "v*" : "main"}
              />
            )}
            {err("spec.source.branch") && <FieldError>{err("spec.source.branch")}</FieldError>}
          </Field>
        </div>
      )}
    </>
  );
}
