import type { ShieldRuleItem, SiteRecommendation } from "@/api/gen";
import type { Section, SiteDraft } from "@/components/sites/editor";

type Fix = NonNullable<SiteRecommendation["fix"]>;

export const fixSection: Record<Exclude<Fix, "shield_preset">, Section> = {
  compression: "performance",
  browser_immutable: "performance",
  http3: "tls",
  proxy_cache: "performance",
};

const termSeconds: Record<string, number> = {
  s: 1,
  m: 60,
  h: 3600,
  d: 86400,
  w: 7 * 86400,
  M: 30 * 86400,
  y: 365 * 86400,
};

function longTerm(term: string | undefined): boolean {
  if (term === "max") return true;
  const m = /^(\d+)([smhdwMy])$/.exec(term ?? "");
  return !!m && Number(m[1]) * (termSeconds[m[2]!] ?? 0) >= 7 * 86400;
}

export function applyFix(d: SiteDraft, fix: Fix): void {
  const spec = d.spec;
  switch (fix) {
    case "compression":
      spec.compression = true;
      break;
    case "browser_immutable":
      spec.browser_cache = {
        ...spec.browser_cache,
        assets: longTerm(spec.browser_cache?.assets) ? spec.browser_cache?.assets : "1y",
        immutable: true,
      };
      break;
    case "http3":
      if (spec.tls) spec.tls.http3 = true;
      break;
    case "proxy_cache":
      spec.cache ??= {};
      break;
    case "shield_preset":
      break;
  }
}

export function fixApplied(d: SiteDraft, fix: Fix): boolean {
  const spec = d.spec;
  switch (fix) {
    case "compression":
      return !!spec.compression;
    case "browser_immutable":
      return !!spec.browser_cache?.immutable && longTerm(spec.browser_cache.assets);
    case "http3":
      return !!spec.tls?.http3;
    case "proxy_cache":
      return !!spec.cache;
    case "shield_preset":
      return false;
  }
}

export function presetScope(
  rules: ShieldRuleItem[],
  preset: string,
  site: string,
): { all: true } | { sites: string[] } {
  const own = rules.filter((r) => !r.orphaned && r.managed?.split("/")[0] === preset);
  if (own.some((r) => !r.sites?.length)) return { all: true };
  const sites = new Set(own.flatMap((r) => r.sites ?? []));
  sites.add(site);
  return { sites: [...sites].sort() };
}
