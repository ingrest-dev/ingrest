import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import { setExternalAddress, type ExternalAddress } from "@/api/gen";
import { Button } from "@/components/ui/button";
import { notifyError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import ExternalAddressSheet from "./ExternalAddressSheet";
import { needsExternalAddress } from "./externalAddress";

type Props = { view?: ExternalAddress; suggested: string };
export default function ExternalAddressHint({ view, suggested }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  async function dismiss() {
    setBusy(true);
    try {
      await withSudo(() => setExternalAddress({ body: { address: "", dismissed: true } }));
      await qc.invalidateQueries({ queryKey: ["external-address"] });
    } catch (e) {
      if (!isSudoCanceled(e)) notifyError(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {view?.interface_address && needsExternalAddress(view) ? (
        <div className="flex flex-col gap-2.5 px-4 py-3 text-xs">
          <p className="text-muted-foreground">
            {t("dashboard.external.text", { address: view.interface_address })}
          </p>
          <div className="flex flex-wrap gap-2">
            <Button variant="outline" onClick={() => setOpen(true)}>
              {t("dashboard.external.set")}
            </Button>
            <Button variant="ghost" disabled={busy} onClick={() => void dismiss()}>
              {t("dashboard.external.none")}
            </Button>
          </div>
        </div>
      ) : null}
      <ExternalAddressSheet view={view} suggested={suggested} open={open} onOpenChange={setOpen} />
    </>
  );
}
