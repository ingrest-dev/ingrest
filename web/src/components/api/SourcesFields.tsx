import { useTranslation } from "react-i18next";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlert } from "lucide-react";
import SourceTags from "@/components/SourceTags";
import { countryName } from "@/components/shield/shield";
import { Alert, AlertAction, AlertDescription } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { TextButton } from "@/components/kit/text-button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { tx } from "@/i18n";
import { queries } from "@/queries";
import {
  asnTag,
  callerSource,
  ruleSourceLists,
  sourceGroups,
  sourceSuggestions,
  tagLabel,
} from "@/components/firewall/fw";
import { needsGeo } from "./sources";

type Props = {
  id: string;
  sources: string[];
  blocked: string[];
  onSourcesChange: (value: string[]) => void;
  onBlockedChange: (value: string[]) => void;
  errors?: { sources?: string; blocked?: string };
  enabled?: boolean;
};

export default function SourcesFields({
  id,
  sources,
  blocked,
  onSourcesChange,
  onBlockedChange,
  errors = {},
  enabled = true,
}: Props) {
  const { t } = useTranslation();
  const firewall = useQuery({ ...queries.controllerFirewall(), enabled });
  const caller = useQuery({ ...queries.controllerAccess(), enabled });
  const geo = useQuery({
    ...queries.controllerGeoip(),
    enabled: enabled && needsGeo([...sources, ...blocked]),
  });
  const lists = (firewall.data?.pending?.config ?? firewall.data?.config)?.lists ?? [];
  const suggestions = sourceSuggestions(ruleSourceLists(lists), sourceGroups(tx), countryName);
  const label = (s: string) => tagLabel(s, lists, countryName);
  const mine = callerSource(caller.data?.client_ip);
  const asn = mine ? (caller.data?.client_asn ?? 0) : 0;
  const network = asn ? `@asn:${asn}` : "";
  const present = (db: string) =>
    geo.data?.databases.some((d) => d.name === db && d.present) ?? true;
  const entries = [...sources, ...blocked];
  const geoMissing =
    geo.isSuccess &&
    ((entries.some((s) => s.startsWith("@country:")) && !present("country")) ||
      (entries.some((s) => s.startsWith("@asn:")) && !present("asn")));
  return (
    <div className="flex flex-col gap-4">
      <Field data-invalid={!!errors.sources || undefined} className="gap-1.5">
        <FieldLabel htmlFor={`${id}-sources`} className="text-sm">
          {t("apiPage.sources.allowed")}
        </FieldLabel>
        <SourceTags
          id={`${id}-sources`}
          value={sources}
          onValueChange={onSourcesChange}
          aria-label={t("apiPage.sources.allowed")}
          options={suggestions}
          label={label}
          convert={asnTag}
          placeholder={t("apiPage.sources.anywhere")}
        />
        <FieldDescription>{t("apiPage.sources.allowedHint")}</FieldDescription>
        {errors.sources ? <FieldError>{errors.sources}</FieldError> : null}
        {(mine && !sources.includes(mine)) || (network && !sources.includes(network)) ? (
          <div className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
            {mine && !sources.includes(mine) ? (
              <TextButton type="button" onClick={() => onSourcesChange([...sources, mine])}>
                {t("firewall.access.addMine", { ip: mine })}
              </TextButton>
            ) : null}
            {network && !sources.includes(network) ? (
              <TextButton type="button" onClick={() => onSourcesChange([...sources, network])}>
                {t("firewall.access.addNetwork", {
                  asn,
                  org: caller.data?.client_asn_org ?? "",
                }).trim()}
              </TextButton>
            ) : null}
          </div>
        ) : null}
      </Field>
      <Field data-invalid={!!errors.blocked || undefined} className="gap-1.5">
        <FieldLabel htmlFor={`${id}-blocked`} className="text-sm">
          {t("apiPage.sources.blocked")}
        </FieldLabel>
        <SourceTags
          id={`${id}-blocked`}
          value={blocked}
          onValueChange={onBlockedChange}
          aria-label={t("apiPage.sources.blocked")}
          options={suggestions}
          label={label}
          convert={asnTag}
          placeholder={t("apiPage.sources.nothing")}
        />
        <FieldDescription>{t("apiPage.sources.blockedHint")}</FieldDescription>
        {errors.blocked ? <FieldError>{errors.blocked}</FieldError> : null}
      </Field>
      {geoMissing ? (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription>{t("apiPage.sources.geoMissing")}</AlertDescription>
          <AlertAction>
            <LinkButton variant="outline" to="/settings#geoip">
              {t("settings.sections.geoip")}
            </LinkButton>
          </AlertAction>
        </Alert>
      ) : null}
    </div>
  );
}
