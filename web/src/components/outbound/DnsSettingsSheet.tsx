import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { currentLocale } from "@/i18n";
import { Plus, Trash2 } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  updateOutboundDnsSettings,
  type OutboundDnsSettings,
  type OutboundStatus,
} from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import ClearOutboundData from "@/components/outbound/ClearOutboundData";
import SettingRow from "@/components/SettingRow";
import StatusDot from "@/components/StatusDot";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Switch } from "@/components/ui/switch";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";

type Props = {
  status?: OutboundStatus;
} & {
  open: boolean;
  onOpenChange?: (value: boolean) => void;
  onToggle?: (enable: boolean) => void;
};
export default function DnsSettingsSheet({ status, open, onOpenChange, onToggle }: Props) {
  const MAGIC_DNS = "100.100.100.100";
  const { t } = useTranslation();
  const n = (v: number, o?: Intl.NumberFormatOptions) =>
    new Intl.NumberFormat(currentLocale(), o).format(v);
  const qc = useQueryClient();
  const [dns, updateDns] = useImmer<OutboundDnsSettings>({
    upstreams: [],
    fallback: [],
    bootstrap: [],
    routes: [],
    cache: true,
    cache_size: 10000,
    stale_hours: 24,
    log_raw: false,
    retention_days: 30,
  });
  const [dnsBase, setDnsBase] = useState("");
  const [dnsErrors, setDnsErrors] = useState<Record<string, string>>({});
  const [savingDns, setSavingDns] = useState(false);
  function load() {
    const d = status?.dns.settings;
    const next: OutboundDnsSettings = d
      ? {
          ...dns,
          ...d,
          upstreams: [...d.upstreams],
          fallback: [...d.fallback],
          bootstrap: [...d.bootstrap],
          routes: (d.routes ?? []).map((r) => ({
            domain: r.domain,
            upstreams: [...r.upstreams],
          })),
        }
      : dns;
    if (d) updateDns(next);
    setDnsBase(JSON.stringify(next));
    setDnsErrors({});
  }
  const loadKey = `${open}:${!!status}`;
  const [loadedKey, setLoadedKey] = useState("");
  if (loadedKey !== loadKey) {
    setLoadedKey(loadKey);
    if (open && status) load();
  }
  const dnsDirty = JSON.stringify(dns) !== dnsBase;
  const routes = dns.routes ?? [];
  const tailnet = status?.dns.tailnet ?? "";
  function addRoute(domain = "", upstreams: string[] = []) {
    updateDns((d) => {
      d.routes = [
        ...routes,
        {
          domain,
          upstreams,
        },
      ];
    });
  }
  function removeRoute(i: number) {
    updateDns((d) => {
      d.routes = routes.filter((_, x) => x !== i);
    });
  }
  const magicDomain = tailnet || "ts.net";
  const hasMagic = routes.some((r) => r.upstreams.includes(MAGIC_DNS));
  async function saveDns() {
    setSavingDns(true);
    setDnsErrors({});
    try {
      await updateOutboundDnsSettings({
        body: dns,
      });
      setDnsBase(JSON.stringify(dns));
      await qc.invalidateQueries({
        queryKey: ["outbound"],
      });
      notifySuccess(t("common.saved"));
    } catch (err) {
      const fields = Object.fromEntries(
        Object.entries(fieldErrors(err).fields).map(([k, v]) => [k.replace(/\[\d+\]$/, ""), v]),
      );
      setDnsErrors(fields);
      if (!Object.keys(fields).length) notifyError(err);
    } finally {
      setSavingDns(false);
    }
  }
  const upstreams = status?.dns.upstreams ?? [];
  const totals = status?.dns.totals;
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="lg">
        <SheetHeader>
          <SheetTitle>{t("dns.settings.title")}</SheetTitle>
          <SheetDescription>{t("dns.settings.subtitle")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <SheetSection title={t("outbound.settings.dns")}>
            <div className="-mx-4 flex flex-col divide-y">
              <SettingRow
                label={t("outbound.settings.resolver")}
                hint={t("outbound.settings.resolverHint")}
              >
                <Button
                  variant="outline"
                  onClick={() => {
                    onToggle?.(!status?.dns.enabled);
                  }}
                >
                  {status?.dns.enabled ? t("outbound.turnOff") : t("outbound.turnOn")}
                </Button>
              </SettingRow>
              {upstreams.map((u) => (
                <div key={u.address} className="flex items-center gap-3 px-4 py-2.5 text-xs">
                  <StatusDot tone={u.healthy ? "ok" : "err"} />
                  <span className="min-w-0 flex-1 font-mono break-all">{u.address}</span>
                  {u.domain ? (
                    <span className="text-muted-foreground font-mono break-all">{u.domain}</span>
                  ) : null}
                  <span className="text-muted-foreground shrink-0">
                    {u.fallback ? t("outbound.settings.fallbackTag") : ""}{" "}
                    {u.queries
                      ? t("outbound.settings.latency", {
                          ms: n(u.latency_ms, {
                            maximumFractionDigits: 1,
                          }),
                        })
                      : ""}
                  </span>
                </div>
              ))}
            </div>
            {totals && status?.dns.enabled ? (
              <SettingRow
                label={t("outbound.settings.counters")}
                hint={t("outbound.settings.countersHint")}
                className="-mx-4"
              >
                <span className="text-xs text-right">
                  {t("outbound.settings.countersValue", {
                    stale: n(totals.stale),
                    refused: n(totals.refused),
                    failed: n(totals.failures),
                    dropped: n(totals.dropped),
                  })}
                </span>
              </SettingRow>
            ) : null}
            <div className="grid gap-4 pt-2">
              <Field data-invalid={!!dnsErrors["upstreams"] || undefined}>
                <FieldLabel>{t("outbound.settings.upstreams")}</FieldLabel>
                <TagsInput
                  value={dns.upstreams}
                  onValueChange={(v) =>
                    updateDns((d) => {
                      d.upstreams = v;
                    })
                  }
                >
                  {dns.upstreams.map((u) => (
                    <TagsInputItem key={u} value={u}>
                      <TagsInputItemText />
                      <TagsInputItemDelete />
                    </TagsInputItem>
                  ))}
                  <TagsInputInput placeholder="tls://dns.quad9.net" />
                </TagsInput>
                {dnsErrors["upstreams"] ? (
                  <FieldError>{dnsErrors["upstreams"]}</FieldError>
                ) : (
                  <FieldDescription>{t("outbound.settings.upstreamsHint")}</FieldDescription>
                )}
              </Field>
              <Field>
                <FieldLabel>{t("outbound.settings.routes")}</FieldLabel>
                {routes.map((r, i) => (
                  <div
                    key={i}
                    className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]"
                  >
                    <div className="flex min-w-0 flex-col gap-1">
                      <Input
                        className="font-mono"
                        value={r.domain}
                        onChange={(e) =>
                          updateDns((d) => {
                            if (d.routes?.[i]) d.routes[i].domain = e.target.value;
                          })
                        }
                        aria-label={t("outbound.settings.routeDomain")}
                        placeholder="tailnet.ts.net"
                      />
                      {dnsErrors[`routes[${i}].domain`] ? (
                        <FieldError>{dnsErrors[`routes[${i}].domain`]}</FieldError>
                      ) : null}
                    </div>
                    <div className="flex min-w-0 flex-col gap-1">
                      <TagsInput
                        value={r.upstreams}
                        onValueChange={(v) =>
                          updateDns((d) => {
                            if (d.routes?.[i]) d.routes[i].upstreams = v;
                          })
                        }
                      >
                        {r.upstreams.map((u) => (
                          <TagsInputItem key={u} value={u}>
                            <TagsInputItemText />
                            <TagsInputItemDelete />
                          </TagsInputItem>
                        ))}
                        <TagsInputInput placeholder={MAGIC_DNS} />
                      </TagsInput>
                      {dnsErrors[`routes[${i}].upstreams`] ? (
                        <FieldError>{dnsErrors[`routes[${i}].upstreams`]}</FieldError>
                      ) : null}
                    </div>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      aria-label={t("common.delete")}
                      onClick={() => {
                        removeRoute(i);
                      }}
                    >
                      <Trash2 />
                    </Button>
                  </div>
                ))}
                <div className="flex flex-wrap gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    onClick={() => {
                      addRoute();
                    }}
                  >
                    <Plus />
                    {t("outbound.settings.addRoute")}
                  </Button>
                  {!hasMagic ? (
                    <Button
                      type="button"
                      variant="outline"
                      onClick={() => {
                        addRoute(magicDomain, [MAGIC_DNS]);
                      }}
                    >
                      <Plus />
                      MagicDNS
                    </Button>
                  ) : null}
                </div>
                <FieldDescription>
                  {tailnet
                    ? t("outbound.settings.routesTailnet", {
                        domain: tailnet,
                      })
                    : t("outbound.settings.routesHint")}
                </FieldDescription>
              </Field>
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={!!dnsErrors["fallback"] || undefined}>
                  <FieldLabel>{t("outbound.settings.fallback")}</FieldLabel>
                  <TagsInput
                    value={dns.fallback}
                    onValueChange={(v) =>
                      updateDns((d) => {
                        d.fallback = v;
                      })
                    }
                  >
                    {dns.fallback.map((u) => (
                      <TagsInputItem key={u} value={u}>
                        <TagsInputItemText />
                        <TagsInputItemDelete />
                      </TagsInputItem>
                    ))}
                    <TagsInputInput />
                  </TagsInput>
                  {dnsErrors["fallback"] ? (
                    <FieldError>{dnsErrors["fallback"]}</FieldError>
                  ) : (
                    <FieldDescription>{t("outbound.settings.fallbackHint")}</FieldDescription>
                  )}
                </Field>
                <Field data-invalid={!!dnsErrors["bootstrap"] || undefined}>
                  <FieldLabel>{t("outbound.settings.bootstrap")}</FieldLabel>
                  <TagsInput
                    value={dns.bootstrap}
                    onValueChange={(v) =>
                      updateDns((d) => {
                        d.bootstrap = v;
                      })
                    }
                  >
                    {dns.bootstrap.map((u) => (
                      <TagsInputItem key={u} value={u}>
                        <TagsInputItemText />
                        <TagsInputItemDelete />
                      </TagsInputItem>
                    ))}
                    <TagsInputInput />
                  </TagsInput>
                  {dnsErrors["bootstrap"] ? (
                    <FieldError>{dnsErrors["bootstrap"]}</FieldError>
                  ) : (
                    <FieldDescription>{t("outbound.settings.bootstrapHint")}</FieldDescription>
                  )}
                </Field>
              </div>
            </div>
            <div className="-mx-4 flex flex-col divide-y">
              <SettingRow
                label={t("outbound.settings.cache")}
                hint={t("outbound.settings.cacheHint")}
              >
                <Switch
                  checked={dns.cache}
                  onCheckedChange={(v) =>
                    updateDns((d) => {
                      d.cache = v;
                    })
                  }
                />
              </SettingRow>
              {dns.cache ? (
                <SettingRow
                  label={t("outbound.settings.stale")}
                  hint={t("outbound.settings.staleHint")}
                >
                  <Input
                    value={dns.stale_hours}
                    onChange={(e) =>
                      updateDns((d) => {
                        d.stale_hours = Number(e.target.value);
                      })
                    }
                    type="number"
                    className="w-24"
                  />
                </SettingRow>
              ) : null}
              <SettingRow label={t("outbound.settings.raw")} hint={t("outbound.settings.rawHint")}>
                <Switch
                  checked={dns.log_raw}
                  onCheckedChange={(v) =>
                    updateDns((d) => {
                      d.log_raw = v;
                    })
                  }
                />
              </SettingRow>
              <SettingRow
                label={t("outbound.settings.retentionDns")}
                hint={t("outbound.settings.retentionHint")}
                error={dnsErrors["retention_days"]}
              >
                <Input
                  value={dns.retention_days}
                  onChange={(e) =>
                    updateDns((d) => {
                      d.retention_days = Number(e.target.value);
                    })
                  }
                  type="number"
                  className="w-24"
                />
              </SettingRow>
            </div>
            <FormFooter bare dirty={dnsDirty} busy={savingDns} onSave={saveDns} onCancel={load} />
          </SheetSection>
          <SheetSection title={t("outbound.settings.data")}>
            <ClearOutboundData />
          </SheetSection>
        </SheetBody>
      </SheetContent>
    </Sheet>
  );
}
