import { ArrowRightLeft, CornerUpRight, Folder, Route } from "lucide-react";
import type { Certificate, Site, SiteBody, Upstream } from "@/api/gen";
import type { StatusTone } from "@/components/status";
import { certDays, certTone } from "@/components/certs/cert";
import { t } from "@/i18n";

export type SiteType = SiteBody["type"];

export const siteTypes: SiteType[] = ["proxy", "static", "redirect", "stream"];

export const typeIcons = {
  proxy: Route,
  static: Folder,
  redirect: CornerUpRight,
  stream: ArrowRightLeft,
};

export function primaryDomain(site: Pick<Site, "name" | "spec">): string {
  return site.spec.domains?.[0] ?? site.name;
}

function servers(up?: Upstream): string[] {
  return (up?.servers ?? []).map((s) => s.address);
}

export function sourceText(site: Pick<Site, "type" | "spec">): string {
  const spec = site.spec;
  const up = (name?: string) => spec.upstreams?.find((u) => u.name === name);
  switch (site.type) {
    case "proxy": {
      const u = up(spec.proxy?.upstream);
      const list = servers(u);
      if (!list.length) return u?.discovery ? t("sites.discoveryOnly") : "—";
      return list.length > 1 ? `${list[0]} +${list.length - 1}` : list[0]!;
    }
    case "static":
      return spec.root || "public";
    case "redirect":
      return `${spec.redirect?.status || 301} → ${spec.redirect?.url ?? ""}`;
    case "stream": {
      const s = spec.stream;
      const listen = s?.passthrough ? "443 SNI" : `${s?.protocol ?? "tcp"}/${s?.port ?? ""}`;
      const target = servers(up(s?.upstream))[0];
      return target ? `${listen} → ${target}` : listen;
    }
  }
}

export interface TlsState {
  tone: StatusTone;
  label: string;
  days?: number;
}

export function tlsState(
  site: Pick<Site, "type" | "spec">,
  certs: Map<string, Certificate>,
): TlsState | undefined {
  if (site.type === "stream") return undefined;
  const id = site.spec.tls?.certificate;
  if (!id) return { tone: "off", label: t("sites.tlsNone") };
  const cert = certs.get(id);
  if (!cert) return { tone: "err", label: t("sites.tlsMissing") };
  const tone = certTone(cert);
  const days = certDays(cert);
  if (cert.status === "pending") return { tone, label: t("certs.statuses.pending") };
  if (days === undefined) return { tone, label: t(`certs.statuses.${cert.status}`) };
  if (days < 0) return { tone, label: t("certs.statuses.expired"), days };
  return { tone, label: t("sites.days", { count: days }), days };
}

export function siteTone(site: Site, tls?: TlsState): StatusTone {
  if (!site.enabled) return "off";
  if (tls?.tone === "err") return "err";
  if (site.spec.maintenance || tls?.tone === "warn" || tls?.tone === "busy") return "warn";
  return "ok";
}

export function hasIssue(site: Site, tls?: TlsState): boolean {
  const tone = siteTone(site, tls);
  return tone === "warn" || tone === "err";
}

export function slugify(domain: string): string {
  return domain
    .toLowerCase()
    .replace(/^\*\./, "wildcard-")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");
}

export function siteUrl(site: Pick<Site, "type" | "spec">): string | undefined {
  const domain = site.spec.domains?.find((d) => !d.startsWith("*"));
  if (!domain || site.type === "stream") return undefined;
  return `${site.spec.tls?.certificate ? "https" : "http"}://${domain}`;
}
