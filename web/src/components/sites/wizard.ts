import type { Spec, Upstream } from "@/api/gen";
import type { Fallback } from "./FallbackField";
import type { SiteType } from "./site";

export type TlsMode = "auto" | "existing" | "none";

export const blankWizard = () => ({
  name: "",
  nameTouched: false,
  domain: "",
  aliases: [] as string[],
  type: "proxy" as SiteType,
  upstream: { name: "app", servers: [{ address: "" }] } as Upstream,
  readTimeout: undefined as number | undefined,
  root: "",
  fallback: "none" as Fallback,
  phpAddress: "",
  scriptRoot: "",
  listing: false,
  url: "",
  status: 301,
  preservePath: true,
  port: undefined as number | undefined,
  protocol: "tcp" as "tcp" | "udp",
  passthrough: false,
  proxyProtocol: false,
  tlsMode: "auto" as TlsMode,
  certId: "",
  http3: false,
  hsts: false,
  compression: true,
});

export type WizardForm = ReturnType<typeof blankWizard>;

export function wizardDomains(form: Pick<WizardForm, "domain" | "aliases">): string[] {
  return [form.domain.trim().toLowerCase(), ...form.aliases].filter(Boolean);
}

export function wizardSpec(form: WizardForm, withTls: boolean): Spec {
  const isStream = form.type === "stream";
  const s: Spec = {};
  if (!isStream || form.passthrough) s.domains = wizardDomains(form);
  const up = {
    ...form.upstream,
    servers: (form.upstream.servers ?? []).filter((x) => x.address.trim()),
  };
  if (form.type === "proxy") {
    s.upstreams = [up];
    s.proxy = { upstream: up.name, read_timeout: form.readTimeout || undefined };
  } else if (form.type === "static") {
    s.root = form.root || undefined;
    if (form.fallback === "php") {
      s.static = { front_controller: true, listing: form.listing };
      s.upstreams = [{ name: "php", servers: [{ address: form.phpAddress.trim() }] }];
      s.locations = [
        {
          path: "\\.php$",
          match: "regex",
          action: "fastcgi",
          upstream: "php",
          script_root: form.scriptRoot.trim() || undefined,
        },
      ];
    } else {
      s.static = { spa: form.fallback === "spa", listing: form.listing };
    }
  } else if (form.type === "redirect") {
    s.redirect = { url: form.url, status: form.status as 301, preserve_path: form.preservePath };
  } else {
    const protocol = form.passthrough ? "tcp" : form.protocol;
    const health =
      protocol === "udp"
        ? undefined
        : up.health && { ...up.health, path: undefined, host: undefined };
    s.upstreams = [
      {
        ...up,
        sticky: undefined,
        keepalive: undefined,
        keepalive_off: undefined,
        health,
        balance: up.balance === "ip_hash" ? undefined : up.balance,
      },
    ];
    s.stream = {
      upstream: up.name,
      port: form.passthrough ? 443 : form.port,
      protocol,
      passthrough: form.passthrough,
      proxy_protocol: form.proxyProtocol,
    };
  }
  if (!isStream) {
    s.compression = form.compression;
    if (withTls && form.tlsMode === "existing" && form.certId)
      s.tls = { certificate: form.certId, http3: form.http3, hsts: form.hsts };
  }
  return s;
}
