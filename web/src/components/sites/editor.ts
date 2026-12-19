import { createContext, createElement, use, type ReactNode } from "react";
import type { Certificate, Site, SiteBody, Spec, Upstream } from "@/api/gen";
export { countChanges } from "@/lib/changes";

export interface SiteDraft {
  type: SiteBody["type"];
  enabled: boolean;
  spec: Spec;
}

export interface SiteEditor {
  site: Site;
  draft: SiteDraft;
  setDraft: (next: SiteDraft | ((prev: SiteDraft) => SiteDraft)) => void;
  errors: Record<string, string>;
  certs: Certificate[];
  busy: boolean;
  confDirty: boolean;
  setConfDirty: (dirty: boolean) => void;
  remove: () => void;
  go: (section: string) => void;
}

export type Section =
  | "overview"
  | "analytics"
  | "recommendations"
  | "domains"
  | "backend"
  | "routes"
  | "performance"
  | "security"
  | "access"
  | "tls"
  | "headers"
  | "logs"
  | "files"
  | "backups"
  | "config";

export const sectionFields: Record<Section, string[]> = {
  overview: ["name", "enabled", "spec.maintenance", "spec.own_error_pages"],
  analytics: [],
  recommendations: [],
  domains: ["spec.domains", "spec.private", "spec.listen", "spec.canonical", "spec.real_ip"],
  backend: ["spec.stream"],
  routes: [
    "type",
    "spec.proxy",
    "spec.static",
    "spec.redirect",
    "spec.upstreams",
    "spec.locations",
    "spec.raw",
  ],
  performance: [
    "spec.compression",
    "spec.compression_algorithms",
    "spec.compression_settings",
    "spec.max_body_size",
    "spec.cache",
    "spec.browser_cache",
  ],
  security: ["spec.security_headers", "spec.hidden"],
  access: ["spec.access", "spec.auth_users"],
  tls: ["spec.tls"],
  headers: ["spec.headers", "spec.request_headers"],
  logs: ["spec.logs"],
  files: ["spec.root", "spec.read", "spec.read_all"],
  backups: [],
  config: ["spec.custom"],
};

export function sectionFieldsFor(key: Section, type: SiteDraft["type"]): string[] {
  if (type !== "stream") return sectionFields[key];
  if (key === "backend") return [...sectionFields.routes, ...sectionFields.backend];
  return key === "routes" ? [] : sectionFields[key];
}

export function sectionOf(field: string, type?: SiteDraft["type"]): Section | undefined {
  let best: Section | undefined;
  let len = 0;
  for (const [section, fields] of Object.entries(sectionFields) as [Section, string[]][]) {
    for (const f of fields) {
      if (
        (field === f || field.startsWith(`${f}.`) || field.startsWith(`${f}[`)) &&
        f.length > len
      ) {
        best = section;
        len = f.length;
      }
    }
  }
  if (type === "stream" && best === "routes") return "backend";
  return best;
}

const SiteEditorContext = createContext<SiteEditor | null>(null);

export function SiteEditorProvider({
  value,
  children,
}: {
  value: SiteEditor;
  children?: ReactNode;
}) {
  return createElement(SiteEditorContext, { value }, children);
}

export function useSiteEditor(): SiteEditor {
  const editor = use(SiteEditorContext);
  if (!editor) throw new Error("site editor is not provided");
  return editor;
}

export function addUpstream(spec: Spec): string {
  const names = new Set((spec.upstreams ?? []).map((u) => u.name));
  let name = "app";
  for (let i = names.size + 1; names.has(name); i++) name = `app${i}`;
  spec.upstreams = [...(spec.upstreams ?? []), { name, servers: [{ address: "" }] }];
  return name;
}

export function draftOf(site: Site): SiteDraft {
  return JSON.parse(
    JSON.stringify({ type: site.type, enabled: site.enabled, spec: site.spec }),
  ) as SiteDraft;
}

function prune(v: unknown): unknown {
  if (v === "" || v === null || v === false) return undefined;
  if (Array.isArray(v)) {
    const list = v.map(prune);
    return list.length ? list : undefined;
  }
  if (typeof v === "object") {
    const out = Object.fromEntries(
      Object.entries(v as Record<string, unknown>).flatMap(([k, x]) => {
        const p = prune(x);
        return p === undefined ? [] : [[k, p]];
      }),
    );
    return Object.keys(out).length ? out : undefined;
  }
  return v;
}

export function normalize(draft: SiteDraft): SiteDraft {
  return {
    type: draft.type,
    enabled: draft.enabled,
    spec: (prune(draft.spec) ?? {}) as SiteDraft["spec"],
  };
}

const typeKeys: (keyof Spec)[] = ["proxy", "static", "redirect", "stream"];
const streamKeys: (keyof Spec)[] = ["domains", "upstreams"];
const folderKeys: (keyof Spec)[] = ["read", "read_all"];

export function retype(spec: Spec, to: SiteDraft["type"]): { spec: Spec; dropped: Section[] } {
  const next = JSON.parse(JSON.stringify(spec)) as Spec;
  const keep = (k: keyof Spec) =>
    typeKeys.includes(k)
      ? k === to
      : to === "stream"
        ? streamKeys.includes(k)
        : to !== "redirect" || !folderKeys.includes(k);
  const dropped = new Set<Section>();
  for (const k of Object.keys(next) as (keyof Spec)[]) {
    if (!keep(k)) {
      if (typeKeys.includes(k)) {
        for (const [sub, v] of Object.entries((next[k] ?? {}) as Record<string, unknown>)) {
          const sec = sub !== "upstream" && prune(v) !== undefined && sectionOf(`spec.${k}.${sub}`);
          if (sec) dropped.add(sec);
        }
      } else if (prune(next[k]) !== undefined) {
        const sec = sectionOf(`spec.${k}`);
        if (sec) dropped.add(sec);
      }
      delete next[k];
    }
  }
  const firstUpstream = () => {
    if (!next.upstreams?.length) next.upstreams = [{ name: "app", servers: [{ address: "" }] }];
    return next.upstreams[0]!.name;
  };
  if (to === "proxy") next.proxy ??= { upstream: firstUpstream() };
  else if (to === "static") next.static ??= {};
  else if (to === "redirect") next.redirect ??= { url: "" };
  else {
    next.upstreams = next.upstreams?.map((u): Upstream => ({
      ...u,
      sticky: undefined,
      keepalive: undefined,
      health: u.health && { ...u.health, path: undefined, host: undefined },
      keepalive_off: undefined,
      balance: u.balance === "ip_hash" ? undefined : u.balance,
    }));
    const passthrough = !!next.domains?.length;
    next.stream ??= {
      upstream: firstUpstream(),
      passthrough,
      port: passthrough ? 443 : undefined,
      protocol: "tcp",
    };
  }
  return { spec: next, dropped: [...dropped] };
}
