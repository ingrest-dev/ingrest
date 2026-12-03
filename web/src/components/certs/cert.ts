import type { Ca, CertSpec, Certificate, Credential } from "@/api/gen";
import type { StatusTone } from "@/components/status";
import { daysUntil } from "@/composables/datetime";
import { t } from "@/i18n";

export const EXPIRY_WARN_DAYS = 14;

const DAY_MS = 86_400_000;

export type KeyType = NonNullable<CertSpec["key_type"]>;

export const keyTypes: KeyType[] = ["ec256", "ec384", "rsa2048", "rsa4096"];

export const keyLabels: Record<KeyType, string> = {
  ec256: "ECDSA P-256",
  ec384: "ECDSA P-384",
  rsa2048: "RSA 2048",
  rsa4096: "RSA 4096",
};

export function certDomains(c: Certificate): string[] {
  return c.subjects.length ? c.subjects : (c.spec.domains ?? []);
}

export function certCovers(c: Certificate, domain: string): boolean {
  return certDomains(c).some((n) => {
    if (n === domain) return true;
    if (!n.startsWith("*.")) return false;
    const dot = domain.indexOf(".");
    return dot > 0 && domain.slice(dot + 1) === n.slice(2);
  });
}

export function certTitle(c: Certificate): string {
  return certDomains(c)[0] ?? c.name;
}

export function certDays(c: Certificate): number | undefined {
  return daysUntil(c.not_after);
}

export function lifetimeDays(c: Certificate): number | undefined {
  if (!c.not_before || !c.not_after) return undefined;
  return Math.max(1, Math.round((Date.parse(c.not_after) - Date.parse(c.not_before)) / DAY_MS));
}

export function certTone(c: Certificate): StatusTone {
  if (c.status === "pending") return "busy";
  if (c.status === "revoked") return "err";
  if (c.status === "failed" && !c.not_after) return "err";
  const days = certDays(c);
  if (c.status === "expired" || (days !== undefined && days < 0)) return "err";
  if (c.status === "failed") return "warn";
  if (days === undefined) return "ok";
  if (c.source !== "acme") return days < EXPIRY_WARN_DAYS ? "warn" : "ok";
  const overdue =
    !c.spec.manual_renew && !!c.renew_at && Date.now() - Date.parse(c.renew_at) > DAY_MS;
  return overdue || days < 2 ? "warn" : "ok";
}

export function challengeLabel(c: Certificate): string {
  if (c.source === "acme") return c.spec.challenge === "dns" ? "DNS-01" : "HTTP-01";
  return c.source === "upload" ? t("certs.manual") : t("certs.sources.selfsigned");
}

export function caName(c: Certificate, cas: Ca[]): string {
  if (c.source !== "acme") return t(`certs.sources.${c.source}`);
  if (c.spec.ca === "custom")
    return c.spec.directory_url ? new URL(c.spec.directory_url).host : t("certs.customCA");
  return cas.find((x) => x.code === c.spec.ca)?.name ?? c.spec.ca ?? "";
}

export function hasWildcard(domains: string[]): boolean {
  return domains.some((d) => d.startsWith("*."));
}

export function initials(name: string): string {
  const words = name.split(/[^A-Za-z0-9]+/).filter(Boolean);
  return (words.length > 1 ? words[0]![0]! + words[1]![0]! : name.slice(0, 2)).toUpperCase();
}

function inZone(domain: string, zone: string): boolean {
  const d = domain.trim().toLowerCase().replace(/^\*\./, "").replace(/\.$/, "");
  return d === zone || d.endsWith(`.${zone}`);
}

export function zoneCredential(list: Credential[], domains: string[]): string {
  const clean = domains.map((d) => d.trim()).filter(Boolean);
  if (!clean.length) return "";
  let best = "";
  let bestLen = 0;
  for (const c of list) {
    for (const z of c.zones ?? []) {
      if (z.length <= bestLen) continue;
      if (clean.every((d) => inZone(d, z))) {
        best = c.id;
        bestLen = z.length;
      }
    }
  }
  return best;
}
