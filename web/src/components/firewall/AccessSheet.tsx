import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { queries } from "@/queries";
import { tx } from "@/i18n";
import FormActions from "@/components/FormActions";
import SourceTags from "@/components/SourceTags";
import { countryName } from "@/components/shield/shield";
import { TextButton, TextLink } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import type { IpList, Port } from "@/api/gen";
import { asnTag, ruleSourceLists, sourceGroups, sourceSuggestions, tagLabel } from "./fw";

function callerSource(ip?: string) {
  if (!ip || ip === "::1" || ip.startsWith("127.") || ip.includes("%")) return "";
  return ip;
}

type Props = {
  service: string;
  ports: Port[];
  sources: string[];
  lists?: IpList[];
  serverError?: string;
  trustedOff?: boolean;
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSave?: (service: string, sources: string[]) => void;
};

export default function AccessSheet({
  service,
  ports,
  sources,
  lists = [],
  serverError = "",
  trustedOff = false,
  open = false,
  onOpenChange,
  onSave,
}: Props) {
  const { t } = useTranslation();
  const [value, setValue] = useState<string[]>([]);
  const [touched, setTouched] = useState(false);
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setValue([...sources]);
      setTouched(false);
    }
  }
  const panel = service === "panel";
  const site = service === "web" || service.startsWith("site:");
  const containersPass = site && ports.some((p) => !p.interfaces?.length);
  const geo = site && value.some((s) => s.startsWith("@country:") || s.startsWith("@asn:"));
  const caller = useQuery({ ...queries.controllerAccess(), enabled: open && service !== "nodes" });
  const mine = service === "nodes" ? "" : callerSource(caller.data?.client_ip);
  const asn = mine ? (caller.data?.client_asn ?? 0) : 0;
  const network = asn ? `@asn:${asn}` : "";
  const add = (source: string) => {
    setValue((v) => [...v, source]);
    setTouched(true);
  };
  const suggestions = sourceSuggestions(ruleSourceLists(lists), sourceGroups(tx), countryName);
  const portList = ports.map((p) => `${p.port}/${p.protocol}`).join(", ");
  const reason = ports[0]?.reason ?? service;
  const error = touched ? "" : serverError;
  function save(next: string[]) {
    onSave?.(service, next);
    onOpenChange?.(false);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="sm">
        <SheetHeader>
          <SheetTitle>{t("firewall.access.title", { name: reason })}</SheetTitle>
          <SheetDescription>{t("firewall.access.hint", { ports: portList })}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="fw-access"
            onSubmit={(e) => {
              e.preventDefault();
              save(value);
            }}
            className="contents"
          >
            <SheetSection>
              <Field data-invalid={!!error || undefined}>
                <FieldLabel>{t("firewall.access.sources")}</FieldLabel>
                <SourceTags
                  value={value}
                  onValueChange={(v) => {
                    setValue(v);
                    setTouched(true);
                  }}
                  aria-label={t("firewall.access.sources")}
                  options={suggestions}
                  label={(s) => tagLabel(s, lists, countryName)}
                  convert={asnTag}
                  placeholder={t("firewall.anySource")}
                />
                <FieldDescription>
                  {panel ? t("firewall.access.panelHint") : t("firewall.access.sourcesHint")}
                </FieldDescription>
                {error ? <FieldError>{error}</FieldError> : null}
                {(mine && !value.includes(mine)) || (network && !value.includes(network)) ? (
                  <div className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
                    {mine && !value.includes(mine) ? (
                      <TextButton type="button" onClick={() => add(mine)}>
                        {t("firewall.access.addMine", { ip: mine })}
                      </TextButton>
                    ) : null}
                    {network && !value.includes(network) ? (
                      <TextButton type="button" onClick={() => add(network)}>
                        {t("firewall.access.addNetwork", {
                          asn,
                          org: caller.data?.client_asn_org ?? "",
                        }).trim()}
                      </TextButton>
                    ) : null}
                  </div>
                ) : null}
              </Field>
              {geo ? (
                <p data-testid="access-trusted-bots" className="text-muted-foreground text-sm">
                  {t(trustedOff ? "firewall.access.trustedOff" : "firewall.access.trustedOn")}{" "}
                  <TextLink to="/firewall#lists" onClick={() => onOpenChange?.(false)}>
                    {t("firewall.access.trustedSettings")}
                  </TextLink>
                </p>
              ) : null}
              {containersPass ? (
                <p className="text-muted-foreground text-sm">
                  {t("firewall.access.containersPass")}
                </p>
              ) : null}
              {panel ? (
                <p className="text-muted-foreground text-sm">
                  {t("firewall.access.panelIfaces")}{" "}
                  <TextLink to="/settings#panel">{t("firewall.access.panelSettings")}</TextLink>
                </p>
              ) : null}
              {sources.length ? (
                <div>
                  <Button type="button" variant="outline" onClick={() => save([])}>
                    {t("firewall.access.openAll")}
                  </Button>
                </div>
              ) : null}
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions form="fw-access" onCancel={() => onOpenChange?.(false)}>
            {t("firewall.rule.toDraft")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
