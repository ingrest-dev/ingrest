import type { ElementType } from "react";
import {
  Boxes,
  Cpu,
  FileCode2,
  Globe,
  KeyRound,
  ScanSearch,
  ServerCog,
  SquareTerminal,
} from "lucide-react";
import type { RuntimeCustomRule, RuntimeSettings } from "@/api/gen";
import { tx } from "@/i18n";

export const runtimeRanges = ["24h", "7d", "30d", "all"] as const;
export type RuntimeRange = (typeof runtimeRanges)[number];

export const runtimeRules = [
  "web_shell",
  "code_write",
  "host_persistence",
  "kernel_load",
  "edge_exec",
  "app_shell",
  "host_shell",
] as const;
export type RuntimeRule = (typeof runtimeRules)[number];

export const optInRules: readonly RuntimeRule[] = ["app_shell", "host_shell"];

export function isOptIn(rule: string) {
  return (optInRules as readonly string[]).includes(rule);
}

export function ruleOn(settings: Pick<RuntimeSettings, "disabled" | "enabled">, rule: RuntimeRule) {
  if (isOptIn(rule)) return (settings.enabled ?? []).includes(rule as never);
  return !settings.disabled.includes(rule as never);
}

export const severities = ["info", "warning", "critical"] as const;
export type Severity = (typeof severities)[number];

export const defaultSeverity: Record<RuntimeRule, Severity> = {
  web_shell: "critical",
  code_write: "warning",
  host_persistence: "critical",
  kernel_load: "critical",
  edge_exec: "critical",
  app_shell: "warning",
  host_shell: "warning",
};

export const ruleIcons: Record<string, ElementType> = {
  web_shell: SquareTerminal,
  code_write: FileCode2,
  host_persistence: KeyRound,
  kernel_load: Cpu,
  edge_exec: Globe,
  app_shell: Boxes,
  host_shell: ServerCog,
};

export const kindIcons: Record<RuntimeCustomRule["kind"], ElementType> = {
  exec: SquareTerminal,
  write: FileCode2,
};

export const customIcon = ScanSearch;

export function isBuiltin(rule: string): rule is RuntimeRule {
  return (runtimeRules as readonly string[]).includes(rule);
}

export function ruleTitle(rule: string, name?: string) {
  if (isBuiltin(rule)) return tx(`runtime.rule.${rule}.title`);
  return name || rule;
}

export function targetText(target: string) {
  return target === "*" ? tx("runtime.otherTargets") : target;
}

export function customSummary(r: RuntimeCustomRule) {
  if (r.kind === "exec") {
    const bins = (r.binaries ?? []).join(", ");
    const parents = (r.parents ?? []).join(", ");
    return (parents ? `${parents} → ${bins || "*"}` : bins) + (r.args ? ` "${r.args}"` : "");
  }
  const pre = r.prefixes ?? [];
  const suf = r.suffixes ?? [];
  if (pre.length && suf.length) return `${pre.join(", ")} … ${suf.join(", ")}`;
  return [...pre.map((p) => `${p}…`), ...suf.map((x) => `…${x}`)].join(", ");
}

export function baseName(path: string) {
  const i = path.lastIndexOf("/");
  return i < 0 ? path : path.slice(i + 1);
}
