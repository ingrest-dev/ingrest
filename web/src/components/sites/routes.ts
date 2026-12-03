import type { Location, SiteRouteText, Spec } from "@/api/gen";

export type RouteKind = "proxy" | "fastcgi";

export const NEW_UPSTREAM = "__new";
export const NO_UPSTREAM = "__none";

export function deployRoute(l: Location): boolean {
  return l.action === "proxy" && /^app-r\d+$/.test(l.upstream ?? "");
}

export function matchMark(l: Pick<Location, "match">): string {
  return l.match === "exact" ? "= " : l.match === "regex" ? "~ " : "";
}

export function newRoute(kind: RouteKind, spec: Spec): Location {
  const upstream = spec.upstreams?.[0]?.name ?? NEW_UPSTREAM;
  if (kind === "fastcgi") return { path: "\\.php$", match: "regex", action: "fastcgi", upstream };
  const used = new Set((spec.locations ?? []).map((l) => l.path));
  let path = "/api/";
  for (let i = 2; used.has(path); i++) path = `/api${i}/`;
  return { path, action: "proxy", upstream };
}

export function routeText(routes: SiteRouteText[] | undefined, l: Location): string {
  const match = l.match ?? "prefix";
  return routes?.find((r) => r.match === match && r.path === l.path)?.text ?? "";
}

export function appendRaw(raw: string | undefined, text: string): string {
  const head = (raw ?? "").trimEnd();
  return head ? `${head}\n${text}` : text;
}

export function hasRawRoot(raw: string | undefined): boolean {
  return /(^|[\n;{}])\s*location\s+(\^~\s+)?\/\s*\{/.test(raw ?? "");
}
