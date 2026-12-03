import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { createVulnIgnore } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { Button } from "@/components/ui/button";
import { SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Spinner } from "@/components/kit/spinner";
import { Textarea } from "@/components/ui/textarea";
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { useViewFocus } from "@/composables/viewFocus";

type Expiry = "0" | "7" | "30" | "90";
type Props = {
  vulnId: string;
  pkg?: string;
  targetId?: string;
  targetName?: string;
  onBack?: () => void;
};
export default function IgnoreForm({ vulnId, pkg, targetId, targetName, onBack }: Props) {
  const { t } = useTranslation();
  const viewFocus = useViewFocus<HTMLFormElement>();
  const qc = useQueryClient();
  const [reason, setReason] = useState("");
  const [expiry, setExpiry] = useState<Expiry>("30");
  const { busy, errors, run } = useSubmit();
  const expiryOptions = (["7", "30", "90", "0"] as Expiry[]).map((v) => ({
    value: v,
    label: v === "0" ? t("vulns.ignore.forever") : t("vulns.ignore.days", { n: Number(v) }),
  }));
  const scope = (() => {
    if (pkg && targetName)
      return t("vulns.ignore.scopeOne", {
        pkg: pkg,
        target: targetName,
      });
    return t("vulns.ignore.scopeAll");
  })();
  async function submit() {
    await run(
      async () => {
        const days = Number(expiry);
        await withSudo(() =>
          createVulnIgnore({
            body: {
              vuln_id: vulnId,
              pkg: pkg,
              target_id: targetId,
              reason: reason.trim(),
              expires_at: days ? new Date(Date.now() + days * 86_400_000).toISOString() : undefined,
            },
          }),
        );
        await Promise.all(
          ["vulns", "vuln-advisories", "vuln-advisory", "vuln-ignores", "vuln-responses"].map((k) =>
            qc.invalidateQueries({
              queryKey: [k],
            }),
          ),
        );
        notifySuccess(
          t("vulns.ignore.done", {
            id: vulnId,
          }),
        );
        onBack?.();
      },
      (err) => {
        if (!fieldErrors(err).message) return false;
        notifyError(err);
        return true;
      },
    );
  }
  return (
    <>
      <SheetHeader>
        <SheetTitle className="font-mono">
          {t("vulns.ignore.title", {
            id: vulnId,
          })}
        </SheetTitle>
        <SheetDescription>{scope}</SheetDescription>
      </SheetHeader>
      <SheetBody className="gap-4 p-5">
        <form
          ref={viewFocus}
          id="vuln-ignore-form"
          onSubmit={(e) => {
            e.preventDefault();
            if (!busy && reason.trim()) void submit();
          }}
        >
          <FieldGroup>
            <Field data-invalid={!!errors.reason}>
              <FieldLabel htmlFor="vuln-ignore-reason">{t("vulns.ignore.reason")}</FieldLabel>
              <Textarea
                id="vuln-ignore-reason"
                value={reason}
                onChange={(e) => setReason(e.target.value)}
                rows={3}
                maxLength={500}
                placeholder={t("vulns.ignore.reasonPlaceholder")}
              />
              {errors.reason ? <FieldError>{errors.reason}</FieldError> : null}
            </Field>
            <Field>
              <FieldLabel>{t("vulns.ignore.expiry")}</FieldLabel>
              <SegmentedControl
                value={expiry}
                onValueChange={setExpiry}
                options={expiryOptions}
                full
              />
              <FieldDescription>{t("vulns.ignore.hint")}</FieldDescription>
            </Field>
          </FieldGroup>
        </form>
      </SheetBody>
      <SheetFooter>
        <Button
          type="button"
          variant="outline"
          onClick={() => {
            onBack?.();
          }}
        >
          {t("common.back")}
        </Button>
        <Button type="submit" form="vuln-ignore-form" disabled={busy || !reason.trim()}>
          {busy ? <Spinner /> : null}
          {t("vulns.ignore.submit")}
        </Button>
      </SheetFooter>
    </>
  );
}
