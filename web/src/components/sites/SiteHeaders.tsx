import { useTranslation } from "react-i18next";
import FormSection from "@/components/FormSection";
import HeadersEditor from "@/components/sites/HeadersEditor";
import RequestHeaders from "@/components/sites/RequestHeaders";
import { produce } from "immer";
import { useSiteEditor } from "@/components/sites/editor";
import { Field, FieldDescription } from "@/components/ui/field";

export default function SiteHeaders() {
  const { t } = useTranslation();
  const { draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  return (
    <>
      <FormSection title={t("sites.edit.headers")} description={t("sites.edit.headersHint")}>
        <Field>
          <HeadersEditor
            value={spec.headers}
            onValueChange={(v) =>
              setDraft(
                produce((d) => {
                  d.spec.headers = v;
                }),
              )
            }
            errorPrefix="spec.headers"
            errors={errors}
          />
          <FieldDescription>{t("sites.responseHeadersHint")}</FieldDescription>
        </Field>
      </FormSection>
      <RequestHeaders />
    </>
  );
}
