import { produce } from "immer";
import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { useSiteEditor } from "@/components/sites/editor";
import { Card, CardContent } from "@/components/ui/card";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Switch } from "@/components/ui/switch";

export default function SiteState() {
  const { t } = useTranslation();
  const { draft, setDraft } = useSiteEditor();
  const spec = draft.spec;
  return (
    <Card>
      <CardContent>
        <FieldGroup className="gap-5">
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor="s-enabled">{t("sites.enabled")}</FieldLabel>
              <FieldDescription>{t("sites.enabledHint")}</FieldDescription>
            </FieldContent>
            <Switch
              id="s-enabled"
              checked={draft.enabled}
              onCheckedChange={(v) =>
                setDraft(
                  produce((d) => {
                    d.enabled = v;
                  }),
                )
              }
            />
          </Field>
          {draft.type !== "stream" && (
            <>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="s-maint">{t("sites.maintenance")}</FieldLabel>
                  <FieldDescription>{t("sites.maintenanceHint")}</FieldDescription>
                </FieldContent>
                <Switch
                  id="s-maint"
                  checked={!!spec.maintenance}
                  onCheckedChange={(v) =>
                    setDraft(
                      produce((d) => {
                        d.spec.maintenance = v;
                      }),
                    )
                  }
                />
              </Field>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="s-errors">{t("sites.ownErrors")}</FieldLabel>
                  <FieldDescription>
                    {t("sites.ownErrorsHint")}{" "}
                    <RouterLink to="/webserver#stubs" className="underline underline-offset-2">
                      {t("sites.stubsLink")}
                    </RouterLink>
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="s-errors"
                  checked={!!spec.own_error_pages}
                  onCheckedChange={(v) =>
                    setDraft(
                      produce((d) => {
                        d.spec.own_error_pages = v;
                      }),
                    )
                  }
                />
              </Field>
            </>
          )}
        </FieldGroup>
      </CardContent>
    </Card>
  );
}
