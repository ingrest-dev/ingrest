import { useTranslation } from "react-i18next";
import { produce, type Draft } from "immer";
import type { Spec } from "@/api/gen";
import { tx } from "@/i18n";
import { useQuery } from "@tanstack/react-query";
import FormSection from "@/components/FormSection";
import ListenPicker from "@/components/ListenPicker";
import SegmentedControl from "@/components/SegmentedControl";
import { useSiteEditor } from "@/components/sites/editor";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { queries } from "@/queries";

type Props = Record<string, never>;
function wideRange(range: string): boolean {
  const [addr, bits] = range.split("/");
  if (bits === undefined) return false;
  return Number(bits) < (addr.includes(":") ? 32 : 16);
}

export default function SiteDomains(_props: Props) {
  const { t } = useTranslation();
  const { draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  const isStream = draft.type === "stream";
  function edit(fn: (s: Draft<Spec>) => void) {
    setDraft(
      produce((d) => {
        fn(d.spec);
      }),
    );
  }
  const domains = spec.domains ?? [];
  const setDomains = (v: string[]) =>
    edit((sp) => {
      sp.domains = v.length ? v : undefined;
      if (sp.canonical && !v.filter((d) => !d.startsWith("*")).includes(sp.canonical))
        sp.canonical = undefined;
    });
  const domainError = Object.entries(errors).find(([k]) => k.startsWith("spec.domains"))?.[1];
  function err(path: string) {
    return errors[path] ?? Object.entries(errors).find(([k]) => k.startsWith(`${path}[`))?.[1];
  }
  const host = useQuery(queries.hostInterfaces());
  const meshIfaces = (() => {
    const list = (host.data ?? [])
      .filter((i) => ["tailscale", "netbird", "wireguard"].includes(i.kind))
      .map((i) => ({
        name: i.name,
        addresses: i.addresses.map((a) => a.address),
      }));
    if (spec.private && !list.some((i) => i.name === spec.private))
      list.push({
        name: spec.private,
        addresses: [],
      });
    return list;
  })();
  function meshLabel(i: { name: string; addresses: string[] }) {
    const name = t("sites.accessMesh", {
      name: i.name,
    });
    if (!host.data) return name;
    return `${name} (${i.addresses[0] ?? t("sites.noAddresses")})`;
  }
  const exposure = spec.private || (spec.listen ? "listen" : "public");
  const setExposure = (v: string) =>
    edit((sp) => {
      sp.private = v === "public" || v === "listen" ? undefined : v;
      if (v !== "listen") sp.listen = undefined;
      else if (!sp.listen) sp.listen = [];
    });
  const listen = spec.listen ?? [];
  const setListen = (v: string[]) =>
    edit((sp) => {
      sp.listen = v;
    });
  const names = (spec.domains ?? []).filter((d) => !d.startsWith("*"));
  const canonical = spec.canonical || "-";
  const setCanonical = (v: string) =>
    edit((sp) => {
      sp.canonical = v === "-" ? undefined : v;
    });
  const realSource = spec.real_ip?.source ?? "none";
  const setRealSource = (v: string) =>
    edit((sp) => {
      if (v === "none") sp.real_ip = undefined;
      else
        sp.real_ip = {
          source: v as "cloudflare",
          ranges: v === "custom" ? (sp.real_ip?.ranges ?? []) : undefined,
          header: sp.real_ip?.header,
        };
    });
  const ranges = spec.real_ip?.ranges ?? [];
  const wideRanges = ranges.some(wideRange);
  const header = spec.real_ip?.header ?? "";
  const headerNoBans =
    spec.real_ip?.source === "cloudflare" &&
    header !== "" &&
    header.toLowerCase() !== "cf-connecting-ip";
  const setRanges = (v: string[]) =>
    edit((sp) => {
      sp.real_ip!.ranges = v;
    });
  return (
    <>
      <FormSection title={t("sites.domainsLabel")} description={t("sites.domainsHint")}>
        <FieldGroup className="gap-5">
          <Field data-invalid={!!domainError || undefined}>
            <TagsInput
              value={domains}
              onValueChange={setDomains}
              aria-label={t("sites.domainsLabel")}
              convertValue={(v: string) => v.trim().toLowerCase()}
              addOnBlur={true}
              addOnPaste={true}
              delimiter={/[\s,]+/}
              className="font-mono text-xs"
            >
              {domains.map((d) => (
                <TagsInputItem key={d} value={d}>
                  <TagsInputItemText />
                  <TagsInputItemDelete />
                </TagsInputItem>
              ))}
              <TagsInputInput placeholder={t("sites.aliasesPlaceholder")} />
            </TagsInput>
            {domainError && <FieldError>{domainError}</FieldError>}
          </Field>
          {!isStream && (
            <Field data-invalid={!!err("spec.canonical") || undefined}>
              <FieldLabel>{t("sites.network.canonical")}</FieldLabel>
              <Select
                value={canonical}
                onValueChange={setCanonical}
                disabled={names.length < 2 && !spec.canonical}
              >
                <SelectTrigger className="w-full sm:w-[360px] font-mono">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="-" className="font-sans">
                    {t("sites.network.canonicalAny")}
                  </SelectItem>
                  {names.map((d) => (
                    <SelectItem key={d} value={d} className="font-mono text-xs">
                      {d}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <FieldDescription>{t("sites.network.canonicalHint")}</FieldDescription>
              {err("spec.canonical") && <FieldError>{err("spec.canonical")}</FieldError>}
            </Field>
          )}
        </FieldGroup>
      </FormSection>
      {!isStream && (
        <FormSection title={t("sites.network.title")} description={t("sites.network.hint")}>
          <FieldGroup className="gap-5">
            <Field data-invalid={!!(err("spec.private") || err("spec.listen")) || undefined}>
              <FieldLabel>{t("sites.access")}</FieldLabel>
              <Select value={exposure} onValueChange={setExposure}>
                <SelectTrigger className="w-full sm:w-[360px]">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="public">{t("sites.accessPublic")}</SelectItem>
                  <SelectItem value="listen">{t("sites.network.listenSome")}</SelectItem>
                  {meshIfaces.map((i) => (
                    <SelectItem key={i.name} value={i.name}>
                      {meshLabel(i)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <FieldDescription>
                {spec.private
                  ? t("sites.accessMeshHint")
                  : exposure === "listen"
                    ? t("sites.network.listenHint")
                    : meshIfaces.length > 0
                      ? t("sites.accessHint")
                      : t("sites.accessNoMesh")}
              </FieldDescription>
              {err("spec.private") && <FieldError>{err("spec.private")}</FieldError>}
            </Field>
            {exposure === "listen" && (
              <Field data-invalid={!!err("spec.listen") || undefined}>
                <FieldLabel>{t("sites.network.listen")}</FieldLabel>
                <ListenPicker
                  mode="address"
                  interfaces={host.data ?? []}
                  value={listen}
                  onValueChange={setListen}
                  custom
                  noAll
                />
                {err("spec.listen") && <FieldError>{err("spec.listen")}</FieldError>}
              </Field>
            )}
            <Field>
              <FieldLabel>{t("sites.network.realIp")}</FieldLabel>
              <SegmentedControl
                value={realSource}
                onValueChange={setRealSource}
                options={["none", "cloudflare", "custom"].map((v) => ({
                  value: v,
                  label: tx(`sites.network.realIpSources.${v}`),
                }))}
              />
              <FieldDescription>{tx(`sites.network.realIpHints.${realSource}`)}</FieldDescription>
              {errors["spec.real_ip"] && <FieldError>{errors["spec.real_ip"]}</FieldError>}
            </Field>
            {spec.real_ip && (
              <>
                {spec.real_ip.source === "custom" && (
                  <Field data-invalid={!!err("spec.real_ip.ranges") || undefined}>
                    <FieldLabel>{t("sites.network.ranges")}</FieldLabel>
                    <TagsInput
                      value={ranges}
                      onValueChange={setRanges}
                      aria-label={t("sites.network.ranges")}
                      addOnBlur={true}
                      addOnPaste={true}
                      delimiter={/[\s,]+/}
                      className="font-mono text-xs"
                    >
                      {ranges.map((r) => (
                        <TagsInputItem key={r} value={r}>
                          <TagsInputItemText />
                          <TagsInputItemDelete />
                        </TagsInputItem>
                      ))}
                      <TagsInputInput placeholder="10.0.0.0/8" />
                    </TagsInput>
                    {wideRanges && (
                      <FieldDescription>{t("sites.network.rangesWide")}</FieldDescription>
                    )}
                    {err("spec.real_ip.ranges") && (
                      <FieldError>{err("spec.real_ip.ranges")}</FieldError>
                    )}
                  </Field>
                )}
                <Field
                  data-invalid={!!err("spec.real_ip.header") || undefined}
                  className="sm:max-w-64"
                >
                  <FieldLabel htmlFor="n-header">real_ip_header</FieldLabel>
                  <Input
                    className="font-mono"
                    id="n-header"
                    value={spec.real_ip.header ?? ""}
                    onChange={(e) =>
                      edit((sp) => {
                        sp.real_ip!.header = e.target.value;
                      })
                    }
                    placeholder={
                      spec.real_ip.source === "cloudflare" ? "CF-Connecting-IP" : "X-Forwarded-For"
                    }
                  />
                  {headerNoBans && (
                    <FieldDescription>{t("sites.network.headerNoBans")}</FieldDescription>
                  )}
                  {err("spec.real_ip.header") && (
                    <FieldError>{err("spec.real_ip.header")}</FieldError>
                  )}
                </Field>
              </>
            )}
          </FieldGroup>
        </FormSection>
      )}
    </>
  );
}
