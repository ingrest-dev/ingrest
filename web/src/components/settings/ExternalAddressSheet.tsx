import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import { setExternalAddress, type ExternalAddress } from "@/api/gen";
import FormActions from "@/components/FormActions";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type Props = {
  view?: ExternalAddress;
  suggested: string;
  open: boolean;
  onOpenChange: (value: boolean) => void;
};
export default function ExternalAddressSheet({ view, suggested, open, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [address, setAddress] = useState("");
  const { busy, errors, message, run, clear } = useSubmit({ known: ["address"] });
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setAddress(view?.address || suggested);
      clear();
    }
  }
  const current = view?.address ?? "";
  const next = address.trim();
  async function save() {
    await run(async () => {
      await withSudo(() => setExternalAddress({ body: { address: next } }));
      await qc.invalidateQueries();
      notifySuccess(t(next ? "settings.external.saved" : "settings.external.removed"));
      onOpenChange(false);
    });
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("settings.external.title")}</SheetTitle>
          <SheetDescription>{t("settings.external.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          <form
            id="external-address-form"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <Field data-invalid={!!errors.address}>
              <FieldLabel htmlFor="external-address">{t("settings.external.label")}</FieldLabel>
              <Input
                id="external-address"
                value={address}
                onChange={(e) => setAddress(e.target.value)}
                maxLength={15}
                autoComplete="off"
                spellCheck={false}
                className="font-mono"
              />
              <FieldDescription>
                {t(
                  !current && suggested && next === suggested
                    ? "settings.external.guess"
                    : "settings.external.rules",
                )}
              </FieldDescription>
              {errors.address ? <FieldError>{errors.address}</FieldError> : null}
            </Field>
          </form>
          {message ? <ErrorAlert>{message}</ErrorAlert> : null}
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="external-address-form"
            busy={busy}
            disabled={next === current}
            onCancel={() => onOpenChange(false)}
          >
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
