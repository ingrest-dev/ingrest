import { useTranslation } from "react-i18next";
import type { BrowserCache } from "@/api/gen";
import FormSection from "@/components/FormSection";
import BrowserTerm from "@/components/sites/BrowserTerm";
import { produce } from "immer";
import { useSiteEditor } from "@/components/sites/editor";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Switch } from "@/components/ui/switch";

const kinds = ["html", "assets", "media"] as const;
type Kind = (typeof kinds)[number];
export default function SiteBrowserCache() {
  const { t } = useTranslation();
  const { draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  const servesFiles = draft.type === "static";
  function set(k: Kind, v: string | undefined) {
    const next: BrowserCache = { ...spec.browser_cache, [k]: v };
    setDraft(
      produce((d) => {
        d.spec.browser_cache =
          next.html || next.assets || next.media || next.immutable ? next : undefined;
      }),
    );
  }
  function setImmutable(v: boolean) {
    setDraft(
      produce((d) => {
        if (d.spec.browser_cache) d.spec.browser_cache.immutable = v || undefined;
        else if (v) d.spec.browser_cache = { immutable: true };
      }),
    );
  }
  return (
    <FormSection title={t("sites.browser.title")} description={t("sites.browser.hint")}>
      <FieldGroup className="gap-5">
        {!servesFiles && (
          <p className="text-muted-foreground text-sm">{t("sites.browser.noFiles")}</p>
        )}
        <div className="grid gap-4 sm:grid-cols-3">
          {kinds.map((k) => (
            <Field key={k} data-invalid={!!errors[`spec.browser_cache.${k}`] || undefined}>
              <FieldLabel htmlFor={`b-${k}`}>{t(`sites.browser.${k}`)}</FieldLabel>
              <BrowserTerm
                id={`b-${k}`}
                value={spec.browser_cache?.[k]}
                onValueChange={(v) => set(k, v)}
              />
              <FieldDescription>{t(`sites.browser.${k}Hint`)}</FieldDescription>
              {errors[`spec.browser_cache.${k}`] && (
                <FieldError>{errors[`spec.browser_cache.${k}`]}</FieldError>
              )}
            </Field>
          ))}
        </div>
        <Field orientation="horizontal">
          <FieldContent>
            <FieldLabel htmlFor="b-immutable">{t("sites.browser.immutable")}</FieldLabel>
            <FieldDescription>{t("sites.browser.immutableHint")}</FieldDescription>
          </FieldContent>
          <Switch
            id="b-immutable"
            checked={!!spec.browser_cache?.immutable}
            onCheckedChange={setImmutable}
          />
        </Field>
        {errors["spec.browser_cache"] && <FieldError>{errors["spec.browser_cache"]}</FieldError>}
      </FieldGroup>
    </FormSection>
  );
}
