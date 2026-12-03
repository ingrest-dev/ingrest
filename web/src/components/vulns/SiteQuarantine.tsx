import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { ShieldOff } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { controlVulnResponse } from "@/api/gen";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { formatRelative } from "@/composables/datetime";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

type Props = {
  siteId: string;
};
export default function SiteQuarantine({ siteId }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const responses = useQuery(queries.vulnResponses());
  const r = (responses.data ?? []).find(
    (x) =>
      x.kind === "quarantine" &&
      x.subject === `site:${siteId}` &&
      (x.state === "active" || x.state === "pending"),
  );
  const vulns = (() => {
    const v = r?.vulns ?? [];
    return v.length > 3
      ? `${v.slice(0, 3).join(", ")} ${t("vulns.response.more", { n: v.length - 3 })}`
      : v.join(", ");
  })();
  const [busy, setBusy] = useState(false);
  async function restore() {
    if (!r) return;
    setBusy(true);
    try {
      const id = r.id;
      await withSudo(() =>
        controlVulnResponse({
          path: {
            id,
            op: "restore",
          },
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["vuln-responses"],
      });
      notifySuccess(
        t("vulns.response.done.restore", {
          name: r.subject_name,
        }),
      );
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  return r ? (
    <Alert variant={r.state === "active" ? "destructive" : "warning"}>
      <ShieldOff />
      <AlertTitle>
        {r.state === "active"
          ? t("vulns.quarantine.active", {
              vulns,
            })
          : t("vulns.quarantine.pending", {
              vulns,
              at: formatRelative(r.due_at!),
            })}
      </AlertTitle>
      <AlertDescription>
        {t("vulns.quarantine.hint", {
          policy: r.policy_name ?? "—",
        })}
      </AlertDescription>
      <AlertAction>
        <LinkButton variant="outline" to={`/vulns?r=${r.id}`}>
          {t("vulns.quarantine.open")}
        </LinkButton>
        {r.state === "active" ? (
          <Button disabled={busy} onClick={restore}>
            {busy ? <Spinner /> : null}
            {t("vulns.response.op.restore")}
          </Button>
        ) : null}
      </AlertAction>
    </Alert>
  ) : null;
}
