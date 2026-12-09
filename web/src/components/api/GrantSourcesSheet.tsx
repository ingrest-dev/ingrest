import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { updateOAuthGrant, type Grant } from "@/api/gen";
import FormActions from "@/components/FormActions";
import SourcesFields from "@/components/api/SourcesFields";
import { queries } from "@/queries";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { FieldError } from "@/components/ui/field";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type Props = {
  grant: Grant | null;
  onOpenChange?: (value: boolean) => void;
};

export default function GrantSourcesSheet({ grant, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const open = !!grant;
  const [sources, setSources] = useState<string[]>([]);
  const [blocked, setBlocked] = useState<string[]>([]);
  const [shown, setShown] = useState<Grant | null>(null);
  const { busy, errors, message, run, clear } = useSubmit();
  if (grant !== shown) {
    setShown(grant);
    if (grant) {
      setSources(grant.sources);
      setBlocked(grant.blocked_sources);
      clear();
    }
  }
  async function save() {
    if (!grant) return;
    const id = grant.id;
    const ok = await run(() =>
      withSudo(() =>
        updateOAuthGrant({ path: { id }, body: { sources, blocked_sources: blocked } }),
      ),
    );
    if (!ok) return;
    notifySuccess(t("oauth.connections.saved"));
    await qc.invalidateQueries({ queryKey: queries.oauthGrants().queryKey });
    onOpenChange?.(false);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="sm">
        <SheetHeader>
          <SheetTitle>
            {t("oauth.connections.limitTitle", { client: grant?.client_name ?? "" })}
          </SheetTitle>
          <SheetDescription>{t("oauth.connections.limitHint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="grant-sources"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
            className="contents"
          >
            <SheetSection>
              <SourcesFields
                id="grant"
                enabled={open}
                sources={sources}
                blocked={blocked}
                onSourcesChange={setSources}
                onBlockedChange={setBlocked}
                errors={{ sources: errors.sources, blocked: errors.blocked_sources }}
              />
              {message ? <FieldError>{message}</FieldError> : null}
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions form="grant-sources" busy={busy} onCancel={() => onOpenChange?.(false)}>
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
