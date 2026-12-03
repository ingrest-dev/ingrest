import { useTranslation } from "react-i18next";
import { useQuery } from "@tanstack/react-query";
import { zoneCredential } from "@/components/certs/cert";
import { queries } from "@/queries";

export default function ChallengeNote({ domain }: { domain: string }) {
  const { t } = useTranslation();
  const credentials = useQuery(queries.dnsCredentials());
  const id = zoneCredential(credentials.data ?? [], [domain]);
  const name = credentials.data?.find((c) => c.id === id)?.name;
  return (
    <span className="text-muted-foreground text-xs text-pretty" data-testid="challenge-note">
      {name ? t("certs.auto.dns", { name }) : t("certs.auto.http")}
    </span>
  );
}
