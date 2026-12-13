import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import type { Redirect, Static } from "@/api/gen";
import { tx } from "@/i18n";
import FormActions from "@/components/FormActions";
import FallbackField, { fallbackOf, withFallback } from "@/components/sites/FallbackField";
import SegmentedControl from "@/components/SegmentedControl";
import { useSiteEditor } from "@/components/sites/editor";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";

type Value = { static?: Static; redirect?: Redirect };

type Props = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSave: (value: Value) => void;
};

export default function RootSheet({ open, onOpenChange, onSave }: Props) {
  const { t } = useTranslation();
  const { draft, errors } = useSiteEditor();
  const [value, setValue] = useImmer<Value>({
    static: draft.spec.static,
    redirect: draft.spec.redirect,
  });
  const st = value.static;
  const phpReady =
    (draft.spec.locations ?? []).some((l) => l.action === "fastcgi") ||
    /\bfastcgi_pass\b/.test(draft.spec.raw ?? "");
  const rd = value.redirect;
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md" initialFocus>
        <SheetHeader>
          <SheetTitle>{t("sites.routes.root.title")}</SheetTitle>
          <SheetDescription>
            {rd ? t("sites.routes.root.redirectHint") : t("sites.routes.root.staticHint")}
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="root-form"
            className="contents"
            onSubmit={(e) => {
              e.preventDefault();
              onSave(value);
            }}
          >
            <SheetSection>
              {st && (
                <>
                  <FallbackField
                    id="root-fallback"
                    value={fallbackOf(st)}
                    phpReady={phpReady}
                    error={errors["spec.static.front_controller"]}
                    onValueChange={(f) => {
                      setValue((d) => {
                        d.static = withFallback(d.static!, f);
                      });
                    }}
                  />
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="root-listing">{t("sites.listing")}</FieldLabel>
                      <FieldDescription>{t("sites.listingHint")}</FieldDescription>
                    </FieldContent>
                    <Switch
                      id="root-listing"
                      checked={!!st.listing}
                      onCheckedChange={(v) => {
                        setValue((d) => {
                          d.static!.listing = v || undefined;
                        });
                      }}
                    />
                  </Field>
                </>
              )}
              {rd && (
                <>
                  <Field data-invalid={!!errors["spec.redirect.url"] || undefined}>
                    <FieldLabel htmlFor="root-url">{t("sites.url")}</FieldLabel>
                    <Input
                      id="root-url"
                      className="font-mono"
                      value={rd.url}
                      required
                      spellCheck="false"
                      onChange={(e) => {
                        setValue((d) => {
                          d.redirect!.url = e.target.value;
                        });
                      }}
                    />
                    {errors["spec.redirect.url"] && (
                      <FieldError>{errors["spec.redirect.url"]}</FieldError>
                    )}
                  </Field>
                  <Field>
                    <FieldLabel>{t("sites.status")}</FieldLabel>
                    <SegmentedControl
                      value={rd.status ?? 301}
                      options={([301, 302, 307, 308] as const).map((c) => ({
                        value: c,
                        label: tx(`sites.redirectCodes.${c}`),
                      }))}
                      onValueChange={(v) => {
                        setValue((d) => {
                          d.redirect!.status = v;
                        });
                      }}
                    />
                  </Field>
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor="root-preserve">{t("sites.preservePath")}</FieldLabel>
                      <FieldDescription>{t("sites.preservePathHint")}</FieldDescription>
                    </FieldContent>
                    <Switch
                      id="root-preserve"
                      checked={!!rd.preserve_path}
                      onCheckedChange={(v) => {
                        setValue((d) => {
                          d.redirect!.preserve_path = v || undefined;
                        });
                      }}
                    />
                  </Field>
                </>
              )}
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="root-form"
            onCancel={() => {
              onOpenChange(false);
            }}
          >
            {t("sites.routes.done")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
