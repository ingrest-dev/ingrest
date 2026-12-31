import type { TFunction } from "i18next";
import type { SearchOption, Suggestion } from "@/composables/suggest";
import { COUNTRY_CODES } from "@/lib/countries";
import { familyName } from "@/lib/family";
import type {
  Config,
  Exposure,
  ExposureListen,
  Fail2BanStatus,
  Forward,
  IpList,
  NetworkItem,
  OutboundDeny,
  Port,
  Rule,
  Trace,
  TraceStep,
} from "@/api/gen";

export type RuleAction = Rule["action"];
export type RuleProtocol = Rule["protocol"];
export type RuleFamily = NonNullable<Rule["family"]>;

export interface RuleDraft {
  key: string;
  id?: string;
  disabled: boolean;
  family: RuleFamily;
  protocol: RuleProtocol;
  ports: string;
  sources: string[];
  iface: string;
  action: RuleAction;
  comment: string;
  removed: boolean;
}

export type FwSettings = Omit<Config, "rules" | "forwards" | "outbound">;

export type RuleState = "new" | "changed" | "removed" | undefined;

const DB_PORTS = [3306, 5432, 6379, 9200, 27017];

export const PORTS_RE = /^\s*\d{1,5}(\s*-\s*\d{1,5})?(\s*,\s*\d{1,5}(\s*-\s*\d{1,5})?)*\s*$/;

export function validPorts(text: string) {
  if (!PORTS_RE.test(text)) return false;
  return text.split(",").every((part) => {
    const [from, to = from] = part.split("-").map(Number);
    return from! >= 1 && to! <= 65535 && from! <= to!;
  });
}

let seq = 0;

export function newKey() {
  seq += 1;
  return `new-${seq}`;
}

export function toDraft(r: Rule): RuleDraft {
  return {
    key: r.id ?? newKey(),
    id: r.id,
    disabled: !!r.disabled,
    family: r.family ?? "any",
    protocol: r.protocol,
    ports: r.ports ?? "",
    sources: [...(r.sources ?? [])],
    iface: r.interface ?? "",
    action: r.action,
    comment: r.comment ?? "",
    removed: false,
  };
}

export function toRule(d: RuleDraft): Rule {
  return {
    id: d.id,
    disabled: d.disabled || undefined,
    family: d.family,
    protocol: d.protocol,
    ports: d.ports.replace(/\s+/g, "") || undefined,
    sources: d.sources,
    interface: d.iface.trim() || undefined,
    action: d.action,
    comment: d.comment.trim() || undefined,
  };
}

export function ruleKey(r: Rule) {
  return JSON.stringify([
    !!r.disabled,
    r.family ?? "any",
    r.protocol,
    r.ports ?? "",
    r.sources ?? [],
    r.interface ?? "",
    r.action,
    r.comment ?? "",
  ]);
}

export function settingsOf(c: Config): FwSettings {
  return {
    enabled: c.enabled,
    policy: c.policy,
    allow_ping: c.allow_ping,
    containers: c.containers,
    ssh_rate: c.ssh_rate,
    drop_log: c.drop_log ?? false,
    trusted_bots_off: c.trusted_bots_off ?? false,
    geo_block: [...(c.geo_block ?? [])],
    asn_block: [...(c.asn_block ?? [])],
    exceptions: [...(c.exceptions ?? [])],
    lists: (c.lists ?? []).map((l) => ({ ...l })),
    access: (c.access ?? []).map((a) => ({ service: a.service, sources: [...a.sources] })),
  };
}

export function accessSources(s: Pick<FwSettings, "access">, service: string) {
  return s.access?.find((a) => a.service === service)?.sources ?? [];
}

export function withAccess(access: FwSettings["access"], service: string, sources: string[]) {
  const rest = (access ?? []).filter((a) => a.service !== service);
  if (!sources.length) return rest;
  const i = (access ?? []).findIndex((a) => a.service === service);
  const next = { service, sources: [...sources] };
  if (i < 0) return [...rest, next];
  return [...rest.slice(0, i), next, ...rest.slice(i)];
}

function essentialAt(
  d: { protocol?: RuleProtocol; ports: string },
  essentials: Port[] = [],
): Port | undefined {
  const ranges = d.ports
    .replace(/\s+/g, "")
    .split(",")
    .filter(Boolean)
    .map((p) => {
      const [lo, hi] = p.split("-").map(Number);
      return [lo!, hi ?? lo!] as const;
    });
  return essentials.find(
    (e) =>
      (!d.protocol || d.protocol === "any" || d.protocol === e.protocol) &&
      ranges.some(([lo, hi]) => e.port >= lo && e.port <= hi),
  );
}

export function touchesDbPort(ports: string) {
  return ports
    .split(",")
    .map((p) => p.split("-").map((n) => Number(n.trim())))
    .some(([lo, hi]) => DB_PORTS.some((d) => d >= lo! && d <= (hi ?? lo!)));
}

export const IFACE_RE = /^[A-Za-z0-9_.-]{1,15}$/;

function isV6Source(s: string) {
  return !s.startsWith("@") && s.includes(":");
}

export function effectiveFamily(family: RuleFamily, sources: string[] = []): RuleFamily {
  if (family !== "any" || !sources.length || sources.some((s) => s.startsWith("@"))) return family;
  const v6 = sources.filter(isV6Source).length;
  if (v6 === sources.length) return "ipv6";
  return v6 === 0 ? "ipv4" : "any";
}

function familyMismatch(family: RuleFamily, sources: string[]) {
  if (family === "any") return false;
  return sources.some((s) => !s.startsWith("@") && isV6Source(s) !== (family === "ipv6"));
}

export function keptOnly(
  rule: RuleDraft | null | undefined,
  form: Pick<RuleDraft, "action" | "family" | "ports" | "iface"> & {
    protocol?: RuleProtocol;
    enabled: boolean;
  },
) {
  return (
    !!rule &&
    !rule.disabled &&
    form.enabled &&
    rule.action === "only" &&
    form.action === rule.action &&
    form.protocol === rule.protocol &&
    samePorts(form.ports, rule.ports) &&
    form.iface.trim() === rule.iface.trim() &&
    form.family === rule.family
  );
}

function samePorts(a: string, b: string) {
  const norm = (s: string) =>
    s
      .replace(/\s+/g, "")
      .split(",")
      .filter(Boolean)
      .sort((x, y) => parseInt(x, 10) - parseInt(y, 10))
      .join(",");
  return norm(a) === norm(b);
}

export function ruleErrors(
  form: Pick<RuleDraft, "action" | "family" | "ports" | "sources" | "iface" | "comment"> & {
    protocol?: RuleProtocol;
  },
  t: (key: string) => string,
  server: Record<string, string> = {},
  essentials: Port[] = [],
) {
  const e: Record<string, string> = {};
  if (form.ports.trim() && !validPorts(form.ports)) e.ports = t("firewall.rule.portsInvalid");
  else if (form.action === "only" && essentialAt(form, essentials))
    e.ports = t("firewall.rule.onlyEssential");
  if (form.action !== "accept" && !form.ports.trim() && !form.sources.length && !form.iface.trim())
    e.rule = t("firewall.rule.dropNeedsMatch");
  if (form.action === "only" && (!form.ports.trim() || !form.sources.length))
    e.rule = t("firewall.rule.onlyNeedsMatch");
  if (familyMismatch(form.family, form.sources)) e.sources = t("firewall.rule.familySource");
  if (form.comment.length > 128) e.comment = t("firewall.rule.commentLong");
  if (form.iface.trim() && !IFACE_RE.test(form.iface.trim()))
    e.interface = t("firewall.rule.ifaceInvalid");
  for (const [k, v] of Object.entries(server)) {
    const field = k === "" ? "rule" : k.startsWith("sources") ? "sources" : k;
    e[field] ??= v;
  }
  return e;
}

export function nftPreview(
  d: Pick<RuleDraft, "family" | "protocol" | "ports" | "sources" | "iface" | "action">,
) {
  const match: string[] = [];
  if (d.family !== "any") match.push(`meta nfproto ${d.family}`);
  if (d.iface.trim()) match.push(`iifname "${d.iface.trim()}"`);
  const ports = d.ports.replace(/\s+/g, "");
  const portSet = ports.includes(",") ? `{ ${ports.split(",").join(", ")} }` : ports;
  if (ports)
    match.push(
      d.protocol === "any"
        ? `meta l4proto { tcp, udp } th dport ${portSet}`
        : `${d.protocol} dport ${portSet}`,
    );
  else if (d.protocol !== "any") match.push(`meta l4proto ${d.protocol}`);
  const open = match.join(" ");
  if (d.action === "only")
    return nftLines(d.sources, `${open} accept`.trim(), d.family) + `\n${open} drop`;
  match.push(d.action);
  return nftLines(d.sources, match.join(" "), d.family);
}

function nftLines(sources: string[], tail: string, family: RuleFamily) {
  const four = family !== "ipv6";
  const six = family !== "ipv4";
  const v4 = sources.filter((s) => !s.startsWith("@") && !isV6Source(s));
  const v6 = sources.filter(isV6Source);
  const sets = sources
    .filter((s) => s.startsWith("@"))
    .map((s) => {
      if (s.startsWith("@country:")) return `@country_${s.slice(9).toLowerCase()}`;
      if (s.startsWith("@asn:")) return `@asn_${s.slice(5)}_`;
      return s.startsWith("@list:") ? "@list_" : s;
    });
  if (!sources.length) return tail;
  const lines: string[] = [];
  for (const s of sets) {
    if (four) lines.push(`ip saddr ${s}4 ${tail}`);
    if (six) lines.push(`ip6 saddr ${s}6 ${tail}`);
  }
  if (four && v4.length)
    lines.push(`ip saddr ${v4.length > 1 ? `{ ${v4.join(", ")} }` : v4[0]} ${tail}`);
  if (six && v6.length)
    lines.push(`ip6 saddr ${v6.length > 1 ? `{ ${v6.join(", ")} }` : v6[0]} ${tail}`);
  return lines.join("\n");
}

type Prefix = { bits: bigint; len: number; width: number };

function v4Bits(a: string) {
  const parts = a.split(".");
  if (parts.length !== 4 || parts.some((x) => !/^\d{1,3}$/.test(x) || Number(x) > 255)) return;
  return parts.reduce((acc, x) => (acc << 8n) | BigInt(x), 0n);
}

function v6Bits(a: string) {
  if (!a.includes(":") || a.includes("%")) return;
  let host: string;
  try {
    host = new URL(`http://[${a}]/`).hostname.slice(1, -1);
  } catch {
    return;
  }
  const [head = "", tail] = host.split("::");
  const h = head ? head.split(":") : [];
  const t = tail ? tail.split(":") : [];
  const groups = tail === undefined ? h : [...h, ...Array(8 - h.length - t.length).fill("0"), ...t];
  if (groups.length !== 8) return;
  return groups.reduce((acc, g) => (acc << 16n) | BigInt(parseInt(g, 16)), 0n);
}

function prefixOf(s: string): Prefix | undefined {
  const parts = s.split("/");
  if (parts.length > 2) return;
  const [addr = "", len] = parts;
  const width = addr.includes(":") ? 128 : 32;
  const bits = width === 32 ? v4Bits(addr) : v6Bits(addr);
  if (bits === undefined || (len !== undefined && !/^\d{1,3}$/.test(len))) return;
  const n = len === undefined ? width : Number(len);
  return n <= width ? { bits, len: n, width } : undefined;
}

function inSources(source: string, sources: string[]) {
  const inner = prefixOf(source);
  return sources.some((s) => {
    if (s === source) return true;
    const outer = prefixOf(s);
    if (!inner || !outer || inner.width !== outer.width || outer.len > inner.len) return false;
    const shift = BigInt(outer.width - outer.len);
    return inner.bits >> shift === outer.bits >> shift;
  });
}

export function ruleWarnings(
  d: Pick<RuleDraft, "action" | "protocol" | "ports" | "sources">,
  ctx: { geo?: string[]; asns?: number[]; exceptions?: string[]; essentials?: Port[] },
) {
  const out: ("country" | "asn" | "essential" | "limited")[] = [];
  if (d.action !== "accept" && d.action !== "only") return out;
  const passes = (s: string) =>
    !s.startsWith("@country:") ||
    !ctx.geo?.includes(s.slice(9)) ||
    ctx.exceptions?.includes(s) === true;
  if (!d.sources.every(passes)) out.push("country");
  const blockedAsn = (s: string) =>
    s.startsWith("@asn:") &&
    ctx.asns?.includes(Number(s.slice(5))) === true &&
    !ctx.exceptions?.includes(s);
  if (d.sources.some(blockedAsn)) out.push("asn");
  const onEssential = !!essentialAt(
    d,
    ctx.essentials?.filter((e) => !e.interfaces?.length && !e.sources?.length),
  );
  if (d.action === "accept" && d.sources.length && onEssential) out.push("essential");
  const limited =
    ctx.essentials?.filter(
      (e) =>
        e.interfaces?.length ||
        (e.sources?.length &&
          !(d.sources.length && d.sources.every((s) => inSources(s, e.sources!)))),
    ) ?? [];
  const onLimited = d.ports.trim()
    ? !!essentialAt(d, limited)
    : limited.some((e) => !d.protocol || d.protocol === "any" || d.protocol === e.protocol);
  if (d.action === "accept" && onLimited) out.push("limited");
  return out;
}

export function fail2banBans(st?: Fail2BanStatus) {
  return (st?.jails ?? []).flatMap((j) => (j.bans ?? []).map((b) => ({ ...b, jail: j.name })));
}

export type OrderCounts = Partial<Record<TraceStep["step"], number | string>>;

const ORDER: { step: TraceStep["step"]; tab: string }[] = [
  { step: "fail2ban", tab: "fail2ban" },
  { step: "allowlist", tab: "addresses" },
  { step: "bans", tab: "addresses" },
  { step: "intel", tab: "lists" },
  { step: "ssh_rate", tab: "inbound" },
  { step: "rules", tab: "inbound" },
  { step: "essential", tab: "ports" },
  { step: "policy", tab: "inbound" },
];

export function orderSteps(counts: OrderCounts, trace?: Trace) {
  return ORDER.map((s) => {
    const hit = trace?.steps.find((x) => x.step === s.step);
    return { ...s, count: counts[s.step], verdict: hit?.verdict, why: hit?.detail || hit?.field };
  });
}

export function stepTone(verdict?: TraceStep["verdict"]) {
  if (verdict === "drop") return "err" as const;
  if (verdict === "accept") return "ok" as const;
  if (verdict === "limit") return "warn" as const;
  if (verdict === "pass") return "off" as const;
  return undefined;
}

export function callerSource(ip?: string) {
  if (!ip || ip === "::1" || ip.startsWith("127.") || ip.includes("%")) return "";
  return ip;
}

export function sourceLabel(source: string, lists: IpList[] = []) {
  if (!source.startsWith("@list:")) return source;
  const id = source.slice("@list:".length);
  return lists.find((l) => l.id === id)?.name ?? source;
}

export function tagLabel(source: string, lists: IpList[], country: (code: string) => string) {
  if (source.startsWith("@country:")) return country(source.slice("@country:".length));
  return sourceLabel(source, lists);
}

export function asnTag(value: string) {
  const m = /^as(\d+)$/i.exec(value);
  return m ? `@asn:${m[1]}` : value;
}

export function asnNumber(value: string) {
  const n = Number(/^(?:@asn:)?(?:as)?(\d{1,10})$/i.exec(value.trim())?.[1]);
  return n >= 1 && n <= 4294967295 ? n : undefined;
}

export function sourceSuggestions(
  lists: IpList[],
  groups: { special: string; lists: string; countries: string },
  country: (code: string) => string,
  special: string[] = [],
): Suggestion[] {
  const countries = COUNTRY_CODES.map((code) => ({
    value: `@country:${code}`,
    label: country(code),
    hint: code,
    group: groups.countries,
  })).sort((a, b) => a.label.localeCompare(b.label));
  return [
    ...special.map((value) => ({ value, group: groups.special })),
    ...lists.map((l) => ({ value: `@list:${l.id}`, label: l.name, group: groups.lists })),
    ...countries,
  ];
}

export function denyNetworks(networks: NetworkItem[] = []): SearchOption[] {
  return networks
    .filter((n) => n.runtime === "docker" && n.driver === "bridge")
    .map((n) => ({
      value: n.name,
      label: n.name,
      hint: n.subnets.map((x) => x.subnet).join(", "),
    }));
}

export function withCurrent(options: SearchOption[], current: string) {
  if (!current || options.some((o) => o.value === current)) return options;
  return [...options, { value: current, label: current }];
}

export function sourceGroups(t: (key: string) => string) {
  return {
    special: t("firewall.rule.groups.special"),
    lists: t("firewall.rule.groups.lists"),
    countries: t("firewall.rule.groups.countries"),
  };
}

export function ruleSourceLists(lists: IpList[] = []) {
  return lists.filter((l) => l.id && !l.disabled && l.use === "source");
}

export function fwTtls(t: (key: string) => string) {
  return [
    { value: 3600, label: t("firewall.ttl.hour") },
    { value: 86400, label: t("firewall.ttl.day") },
    { value: 604800, label: t("firewall.ttl.week") },
    { value: 0, label: t("firewall.ttl.forever") },
  ];
}

export function banTtls(
  t: TFunction,
  current: number,
  custom: string,
  lead: { value: number; label: string }[] = [],
) {
  const list = [
    ...lead,
    { value: 3600, label: t("firewall.ttl.hour") },
    { value: 86400, label: t("firewall.ttl.day") },
    { value: 604800, label: t("firewall.ttl.week") },
    { value: 2592000, label: t("shield.settings.month") },
  ];
  if (!list.some((o) => o.value === current)) list.unshift({ value: current, label: custom });
  return list;
}

export interface ForwardDraft {
  key: string;
  id?: string;
  disabled: boolean;
  protocol: Forward["protocol"];
  port: number | undefined;
  iface: string;
  targetAddr: string;
  targetPort: number | undefined;
  comment: string;
  removed: boolean;
}

export function toForwardDraft(f: Forward): ForwardDraft {
  return {
    key: f.id ?? newKey(),
    id: f.id,
    disabled: !!f.disabled,
    protocol: f.protocol,
    port: f.port,
    iface: f.interface ?? "",
    targetAddr: f.target_addr ?? "",
    targetPort: f.target_port,
    comment: f.comment ?? "",
    removed: false,
  };
}

export function toForward(d: ForwardDraft): Forward {
  return {
    id: d.id,
    disabled: d.disabled || undefined,
    protocol: d.protocol,
    port: d.port ?? 0,
    interface: d.iface.trim() || undefined,
    target_addr: d.targetAddr.trim() || undefined,
    target_port: d.targetPort ?? 0,
    comment: d.comment.trim() || undefined,
  };
}

export function forwardKey(f: Forward) {
  return JSON.stringify([
    !!f.disabled,
    f.protocol,
    f.port,
    f.interface ?? "",
    f.target_addr ?? "",
    f.target_port,
    f.comment ?? "",
  ]);
}

export function forwardTarget(f: Pick<ForwardDraft, "targetAddr" | "targetPort">) {
  const addr = f.targetAddr.trim();
  if (!addr) return `:${f.targetPort ?? ""}`;
  return addr.includes(":") ? `[${addr}]:${f.targetPort ?? ""}` : `${addr}:${f.targetPort ?? ""}`;
}

const validPort = (n: number | undefined) =>
  Number.isInteger(n) && (n as number) >= 1 && (n as number) <= 65535;

export function forwardErrors(
  form: Pick<ForwardDraft, "port" | "targetPort" | "targetAddr" | "iface" | "comment"> & {
    remote: boolean;
  },
  t: (key: string) => string,
  server: Record<string, string> = {},
) {
  const e: Record<string, string> = {};
  if (form.port !== undefined && !validPort(form.port)) e.port = t("firewall.forward.portInvalid");
  if (form.targetPort !== undefined && !validPort(form.targetPort))
    e.target_port = t("firewall.forward.portInvalid");
  if (!form.remote && form.port !== undefined && form.port === form.targetPort)
    e.target_port = t("firewall.forward.samePort");
  if (form.iface.trim() && !IFACE_RE.test(form.iface.trim()))
    e.interface = t("firewall.rule.ifaceInvalid");
  if (form.comment.length > 128) e.comment = t("firewall.rule.commentLong");
  for (const [k, v] of Object.entries(server)) e[k === "" ? "forward" : k] ??= v;
  return e;
}

export type DenyKind = OutboundDeny["target"]["kind"];

export interface DenyDraft {
  key: string;
  id?: string;
  disabled: boolean;
  kind: DenyKind;
  name: string;
  destinations: string[];
  protocol: OutboundDeny["protocol"];
  ports: string;
  action: OutboundDeny["action"];
  comment: string;
  removed: boolean;
}

const PRIVATE_NETWORKS = [
  "10.0.0.0/8",
  "172.16.0.0/12",
  "192.168.0.0/16",
  "100.64.0.0/10",
  "fc00::/7",
];

export const DENY_PRESETS = ["metadata", "private", "smtp", "cutoff"] as const;
export type DenyPreset = (typeof DENY_PRESETS)[number];

export function denyPreset(preset: DenyPreset): Partial<DenyDraft> {
  switch (preset) {
    case "metadata":
      return { destinations: ["169.254.169.254"], protocol: "any", ports: "" };
    case "private":
      return { destinations: [...PRIVATE_NETWORKS], protocol: "any", ports: "" };
    case "smtp":
      return { destinations: [], protocol: "tcp", ports: "25" };
    case "cutoff":
      return { kind: "container", destinations: [], protocol: "any", ports: "" };
  }
}

export function denyPresetAllowed(preset: DenyPreset, kind: DenyKind) {
  if (preset === "private") return kind !== "host";
  if (preset === "cutoff") return kind === "container" || kind === "network" || kind === "user";
  return true;
}

export function denyActions(kind: DenyKind): DenyDraft["action"][] {
  return kind === "all" || kind === "host" ? ["drop", "reject"] : ["drop", "reject", "only"];
}

export function toDenyDraft(r: OutboundDeny): DenyDraft {
  return {
    key: r.id ?? newKey(),
    id: r.id,
    disabled: !!r.disabled,
    kind: r.target.kind,
    name: r.target.name ?? "",
    destinations: [...(r.destinations ?? [])],
    protocol: r.protocol,
    ports: r.ports ?? "",
    action: r.action,
    comment: r.comment ?? "",
    removed: false,
  };
}

export function toDeny(d: DenyDraft): OutboundDeny {
  const named = d.kind === "container" || d.kind === "network" || d.kind === "user";
  return {
    id: d.id,
    disabled: d.disabled || undefined,
    target: { kind: d.kind, name: named ? d.name.trim() : undefined },
    destinations: d.destinations,
    protocol: d.protocol,
    ports: d.ports.replace(/\s+/g, "") || undefined,
    action: d.action,
    comment: d.comment.trim() || undefined,
  };
}

export function denyKey(r: OutboundDeny) {
  return JSON.stringify([
    !!r.disabled,
    r.target.kind,
    r.target.name ?? "",
    r.destinations ?? [],
    r.protocol,
    r.ports ?? "",
    r.action,
    r.comment ?? "",
  ]);
}

export function denyErrors(
  form: Pick<DenyDraft, "kind" | "name" | "destinations" | "ports" | "comment"> &
    Partial<Pick<DenyDraft, "action">>,
  t: (key: string) => string,
  server: Record<string, string> = {},
) {
  const e: Record<string, string> = {};
  const named = form.kind === "container" || form.kind === "network" || form.kind === "user";
  if (form.ports.trim() && !validPorts(form.ports)) e.ports = t("firewall.rule.portsInvalid");
  if (!named && !form.destinations.length && !form.ports.trim())
    e.deny = t("firewall.deny.needsLimit");
  if (form.action === "only" && !form.destinations.length) e.deny = t("firewall.deny.onlyNeeds");
  if (form.comment.length > 128) e.comment = t("firewall.rule.commentLong");
  for (const [k, v] of Object.entries(server)) {
    const field =
      k === "" ? "deny" : k.startsWith("destinations") ? "destinations" : k.replace("target.", "");
    e[field] ??= v;
  }
  return e;
}

export function listenParts(l: ExposureListen, all: string) {
  const wildcard = l.address === "0.0.0.0" || l.address === "::";
  const where = l.interfaces.length ? l.interfaces.join(", ") : wildcard ? all : "";
  return [l.address, l.families.map(familyName).join(" + "), where].filter(Boolean);
}

export function familyGroups(e: Pick<Exposure, "status" | "via" | "families">) {
  const groups: { status: Exposure["status"]; via: string; families: string[] }[] = [];
  if (!e.families?.length) return [{ status: e.status, via: e.via, families: [] as string[] }];
  for (const f of e.families) {
    const g = groups.find((x) => x.status === f.status && x.via === f.via);
    if (g) g.families.push(familyName(f.family));
    else groups.push({ status: f.status, via: f.via, families: [familyName(f.family)] });
  }
  return groups;
}

export type ListRef =
  | { kind: "access"; name: string }
  | { kind: "rule"; n: number }
  | { kind: "outbound" }
  | { kind: "exceptions" };

export type ListRefs = {
  rules?: { sources: string[]; removed?: boolean }[];
  access?: { service: string; sources?: string[] }[];
  outbound?: { destinations: string[]; removed?: boolean }[];
  exceptions?: string[];
};

export function listRefs(id: string, refs: ListRefs): ListRef[] {
  const tag = `@list:${id}`;
  const out: ListRef[] = [];
  for (const a of refs.access ?? [])
    if (a.sources?.includes(tag))
      out.push({ kind: "access", name: a.service.replace(/^site:/, "") });
  (refs.rules ?? []).forEach((r, i) => {
    if (!r.removed && r.sources.includes(tag)) out.push({ kind: "rule", n: i + 1 });
  });
  if ((refs.outbound ?? []).some((r) => !r.removed && r.destinations.includes(tag)))
    out.push({ kind: "outbound" });
  if (refs.exceptions?.includes(tag)) out.push({ kind: "exceptions" });
  return out;
}
