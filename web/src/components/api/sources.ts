import { useTranslation } from "react-i18next";
import { useQuery } from "@tanstack/react-query";
import type { IpList } from "@/api/gen";
import { tagLabel } from "@/components/firewall/fw";
import { countryName } from "@/components/shield/shield";
import { queries } from "@/queries";

export function needsGeo(entries: string[]) {
  return entries.some((s) => s.startsWith("@country:") || s.startsWith("@asn:"));
}

export function sourcesSummary(
  sources: string[],
  blocked: string[],
  lists: IpList[],
  country: (code: string) => string,
  words: { only: string; never: string },
) {
  const label = (s: string) => tagLabel(s, lists, country);
  const parts: string[] = [];
  if (sources.length) parts.push(`${words.only} ${sources.map(label).join(", ")}`);
  if (blocked.length) parts.push(`${words.never} ${blocked.map(label).join(", ")}`);
  return parts.join(" · ");
}

export function useSourcesSummary() {
  const { t } = useTranslation();
  const firewall = useQuery(queries.controllerFirewall());
  const lists = (firewall.data?.pending?.config ?? firewall.data?.config)?.lists ?? [];
  return (sources: string[], blocked: string[]) =>
    sourcesSummary(sources, blocked, lists, countryName, {
      only: t("apiPage.sources.only"),
      never: t("apiPage.sources.never"),
    });
}
