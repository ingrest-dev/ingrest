import type {
  ShieldCondition,
  ShieldEvent,
  ShieldLimit,
  ShieldRule,
  ShieldRuleSpec,
} from "@/api/gen";
import { currentLocale, t, tx } from "@/i18n";
import type { StatusTone } from "@/components/status";

export type ShieldField = ShieldCondition["field"];
export type ShieldOp = ShieldCondition["op"];
export type ShieldAction = ShieldRule["action"];

export interface CondDraft {
  key: number;
  field: ShieldField;
  op: ShieldOp;
  header: string;
  values: string[];
}

export interface ShieldRuleForm {
  name: string;
  conditions: CondDraft[];
  action: ShieldAction;
  ban: boolean;
  requests: number;
  per: "second" | "minute";
  limitKey: NonNullable<ShieldLimit["key"]>;
  limitHeader: string;
  logOnly: boolean;
  scope: "all" | "some";
  sites: string[];
}

export function ruleSpec(form: ShieldRuleForm, disabled?: boolean): ShieldRuleSpec {
  return {
    name: form.name.trim(),
    disabled,
    log_only: form.logOnly,
    action: form.action,
    ban: form.action === "block" ? form.ban : undefined,
    limit:
      form.action === "limit"
        ? {
            requests: Number(form.requests),
            per: form.per,
            key: form.limitKey,
            header: form.limitKey === "header" ? form.limitHeader : undefined,
          }
        : undefined,
    sites: form.scope === "some" ? form.sites : [],
    conditions: form.conditions.map((c) => ({
      field: c.field,
      op: c.op,
      header: c.field === "header" ? c.header.trim() : undefined,
      values: c.values,
    })),
  };
}

export const fields: ShieldField[] = [
  "path",
  "host",
  "method",
  "ip",
  "country",
  "asn",
  "user_agent",
  "header",
  "bot",
  "tls",
  "ja4",
];

const BOT_VALUES = [
  "search",
  "ai",
  "seo",
  "social",
  "monitor",
  "tool",
  "verified",
  "fake",
  "spoofed",
  "human",
];

const TLS_VALUES = [
  "chromium",
  "firefox",
  "safari",
  "openssl",
  "python",
  "gnutls",
  "go",
  "java",
  "node",
  "php",
  "unknown",
  "none",
];

export const chipValues: Partial<Record<ShieldField, string[]>> = {
  bot: BOT_VALUES,
  tls: TLS_VALUES,
  file: ["hidden"],
};

export function usesFingerprints(conditions: Pick<ShieldCondition, "field" | "values">[]) {
  return conditions.some(
    (c) =>
      c.field === "ja4" || c.field === "tls" || (c.field === "bot" && c.values.includes("spoofed")),
  );
}

export const fieldOps: Record<ShieldField, ShieldOp[]> = {
  ip: ["in", "not_in"],
  country: ["in", "not_in"],
  asn: ["in", "not_in"],
  method: ["in", "not_in"],
  host: ["eq", "ne", "starts", "contains", "matches", "not_matches"],
  path: ["eq", "ne", "starts", "contains", "matches", "not_matches"],
  user_agent: ["eq", "ne", "contains", "matches", "not_matches"],
  header: ["eq", "ne", "starts", "contains", "matches", "not_matches"],
  bot: ["in", "not_in"],
  ja4: ["in", "not_in", "starts", "contains", "matches", "not_matches"],
  tls: ["in", "not_in"],
  file: ["in", "not_in"],
};

export const listFields = new Set<ShieldField>([
  "ip",
  "country",
  "asn",
  "method",
  "bot",
  "tls",
  "file",
]);
export const geoFields = new Set<ShieldField>(["country", "asn"]);

const opText: Record<ShieldOp, string> = {
  in: "in",
  not_in: "not in",
  eq: "eq",
  ne: "ne",
  starts: "starts",
  contains: "contains",
  matches: "matches",
  not_matches: "not matches",
};

export function opLabel(op: ShieldOp) {
  return opText[op];
}

function fieldText(c: ShieldCondition) {
  return c.field === "header" ? `header["${c.header ?? ""}"]` : c.field;
}

function conditionText(c: ShieldCondition) {
  const values = listFields.has(c.field)
    ? `{${c.values.join(", ")}}`
    : c.values.map((v) => `"${v}"`).join(" | ");
  return `${fieldText(c)} ${opText[c.op]} ${values}`;
}

export function exprOf(r: Pick<ShieldRule, "conditions">) {
  return r.conditions.length
    ? r.conditions.map(conditionText).join(" and ")
    : t("shield.anyRequest");
}

export const actionTones: Record<ShieldAction, string> = {
  allow: "bg-success/10 text-success",
  challenge: "bg-warning-bg text-warning-fg",
  block: "bg-destructive-bg text-destructive-fg",
  limit: "bg-warning-bg text-warning-fg",
};

export const OVERVIEW_HOURS = 24;

export function siteModeOptions() {
  return (["off", "log", "on", "challenge"] as const).map((value) => ({
    value,
    label: t(`shield.modes.${value}`),
  }));
}

export function actionLabel(r: Pick<ShieldRule, "action" | "ban" | "limit">) {
  if (r.action === "limit" && r.limit)
    return `${t("shield.actions.limit")} ${r.limit.requests} / ${t(`shield.per.${r.limit.per}`)}`;
  if (r.action === "block" && r.ban) return t("shield.actions.ban");
  return t(`shield.actions.${r.action}`);
}

export function wafSummary(e: ShieldEvent) {
  return e.action === "waf" && e.detail ? e.detail.split("\n")[0] : "";
}

export type EventTone = "block" | "limit" | "allow" | "log";

export function eventTone(e: ShieldEvent): EventTone {
  if (e.log_only) return "log";
  if (e.action === "limit" || e.action === "challenge") return "limit";
  if (e.action === "allow") return "allow";
  return "block";
}

export const eventBadge: Record<EventTone, StatusTone> = {
  block: "err",
  limit: "warn",
  allow: "ok",
  log: "off",
};

export function eventLabel(e: ShieldEvent) {
  if (e.action === "waf")
    return e.log_only ? t("shield.events.logged", { action: "OWASP CRS" }) : "OWASP CRS";
  return e.log_only
    ? t("shield.events.logged", { action: tx(`shield.events.actions.${e.action}`) })
    : tx(`shield.events.actions.${e.action}`);
}

export function eventRequest(e: ShieldEvent, names?: Map<string, string>) {
  if (e.action === "autoban")
    return (e.detail ?? "").replace(/rule ([0-9a-f-]{36})/, (m, id: string) =>
      names?.has(id) ? `«${names.get(id)}»` : m,
    );
  return `${e.method && e.method !== "GET" ? `${e.method} ` : ""}${e.uri ?? ""}`;
}

export function compact(n: number) {
  return new Intl.NumberFormat(currentLocale(), {
    notation: "compact",
    maximumFractionDigits: 1,
  }).format(n);
}

export function ago(at: string, now: number) {
  const s = Math.max(0, Math.round((now - Date.parse(at)) / 1000));
  if (s < 60) return t("shield.ago.s", { n: s });
  if (s < 3600) return t("shield.ago.m", { n: Math.floor(s / 60) });
  if (s < 86400) return t("shield.ago.h", { n: Math.floor(s / 3600) });
  return t("shield.ago.d", { n: Math.floor(s / 86400) });
}

export function countryName(code?: string) {
  if (!code) return "";
  try {
    return new Intl.DisplayNames([currentLocale()], { type: "region" }).of(code) ?? code;
  } catch {
    return code;
  }
}
