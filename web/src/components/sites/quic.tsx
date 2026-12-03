import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { queries } from "@/queries";

export function useQuicAllowed() {
  const tuning = useQuery(queries.webServerTuning());
  return tuning.data?.quic;
}

export function Http3Hint({ allowed }: { allowed: boolean | undefined }) {
  const { t } = useTranslation();
  if (allowed !== false) return <>{t("sites.tls.http3Hint")}</>;
  return (
    <>
      {t("sites.tls.http3Off")}{" "}
      <RouterLink to="/webserver#network" className="underline underline-offset-2">
        {t("sites.tls.http3OffLink")}
      </RouterLink>
    </>
  );
}
