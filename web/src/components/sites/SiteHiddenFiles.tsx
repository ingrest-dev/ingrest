import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { produce } from "immer";
import { ExternalLink } from "lucide-react";
import FormSection from "@/components/FormSection";
import { LinkButton } from "@/components/kit/link-button";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { useSiteEditor } from "@/components/sites/editor";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Switch } from "@/components/ui/switch";
import { queries } from "@/queries";

export default function SiteHiddenFiles() {
  const { t } = useTranslation();
  const { draft, setDraft, errors } = useSiteEditor();
  const hidden = draft.spec.hidden;
  const allow = hidden?.allow ?? [];
  const custom = !!draft.spec.custom;
  const kernel = useQuery(queries.webServerKernel());
  const files = useQuery(queries.webServerFiles());
  const guarded =
    !hidden?.off && !!files.data && !files.data.hidden.off && kernel.data?.state === "active";
  function update(off: boolean, next: string[]) {
    setDraft(
      produce((d) => {
        d.spec.hidden =
          off || next.length
            ? { off: off || undefined, allow: next.length ? next : undefined }
            : undefined;
      }),
    );
  }
  const allowError = Object.entries(errors).find(([k]) => k.startsWith("spec.hidden.allow"));
  const bad = allowError ? allow[Number(/\[(\d+)\]/.exec(allowError[0])?.[1] ?? -1)] : undefined;
  return (
    <FormSection
      title={t("sites.hidden.title")}
      description={
        <>
          {custom ? t("sites.hidden.custom") : t("sites.hidden.hint")}
          {guarded && ` ${t("sites.hidden.kernel")}`}
        </>
      }
      action={
        <LinkButton variant="outline" to="/webserver#files">
          <ExternalLink />
          {t("sites.hidden.open")}
        </LinkButton>
      }
    >
      <Field orientation="horizontal">
        <FieldContent>
          <FieldLabel htmlFor="site-hidden">{t("sites.hidden.hide")}</FieldLabel>
          <FieldDescription>{t("sites.hidden.hideHint")}</FieldDescription>
        </FieldContent>
        <Switch
          id="site-hidden"
          checked={!hidden?.off}
          onCheckedChange={(v) => {
            update(!v, allow);
          }}
        />
      </Field>
      <Field data-invalid={!!allowError || undefined}>
        <FieldLabel htmlFor="site-hidden-allow">{t("sites.hidden.allow")}</FieldLabel>
        <TagsInput
          value={allow}
          onValueChange={(v) => {
            update(!!hidden?.off, v);
          }}
          addOnBlur={true}
          addOnPaste={true}
          delimiter={/[\s,]+/}
          disabled={!!hidden?.off}
          className="font-mono text-xs"
        >
          {allow.map((p) => (
            <TagsInputItem key={p} value={p}>
              <TagsInputItemText />
              <TagsInputItemDelete />
            </TagsInputItem>
          ))}
          <TagsInputInput id="site-hidden-allow" placeholder="env.local *.map /.well-known/app/" />
        </TagsInput>
        <FieldDescription>{t("sites.hidden.allowHint")}</FieldDescription>
        {allowError && <FieldError>{bad ? `${bad}: ${allowError[1]}` : allowError[1]}</FieldError>}
      </Field>
    </FormSection>
  );
}
