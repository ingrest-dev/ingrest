import type { BadgeVariant } from "@/components/kit/badge";
import {
  Bell,
  CircleOff,
  Container,
  FolderCode,
  Globe,
  Layers,
  type LucideIcon,
  Server,
} from "lucide-react";
import type {
  VulnAdvisory,
  VulnImageCheck,
  VulnPolicy,
  VulnResponse,
  VulnSources,
  VulnSourcesView,
  VulnTarget,
} from "@/api/gen";
import type { StatusTone } from "@/components/status";

export type VulnSeverity = VulnAdvisory["severity"];

export const severityDot: Record<VulnSeverity, string> = {
  critical: "bg-destructive",
  high: "bg-severity-high",
  medium: "bg-warning",
  low: "bg-info",
  unknown: "bg-muted-foreground/40",
};

export const severityVariant: Record<VulnSeverity, BadgeVariant> = {
  critical: "danger",
  high: "warning",
  medium: "outline",
  low: "muted",
  unknown: "muted",
};
export type ResponseState = VulnResponse["state"];

export const vulnSeverities: VulnSeverity[] = ["critical", "high", "medium", "low"];

export function descriptionBlocks(text: string) {
  return text
    .replace(/\r\n?/g, "\n")
    .split(/\n\s*\n/)
    .map((block) =>
      block
        .trim()
        .replace(/[ \t]*\n[ \t]*/g, "\n")
        .replace(/\n(?!(?:[-*•]|\d+[.)])\s)/g, " "),
    )
    .filter(Boolean);
}

export const targetIcons: Record<VulnTarget["kind"], LucideIcon> = {
  container: Container,
  site: FolderCode,
  image: Layers,
  host: Server,
};

export const kindIcons: Record<VulnResponse["kind"], LucideIcon> = {
  notify: Bell,
  quarantine: Globe,
  stop: Container,
};

export const stateVariant: Record<ResponseState, BadgeVariant> = {
  pending: "warning",
  skipped: "warning",
  active: "danger",
  failed: "danger",
  open: "muted",
  canceled: "muted",
  restored: "muted",
  closed: "muted",
  kept: "warning",
};

export const stateTile: Record<ResponseState, string> = {
  pending: "bg-warning-bg text-warning-fg border-warning-border",
  skipped: "bg-warning-bg text-warning-fg border-warning-border",
  active: "bg-destructive-bg text-destructive-fg border-destructive-border",
  failed: "bg-destructive-bg text-destructive-fg border-destructive-border",
  open: "bg-muted text-muted-foreground border-border",
  canceled: "bg-muted text-muted-foreground border-border",
  restored: "bg-muted text-muted-foreground border-border",
  closed: "bg-muted text-muted-foreground border-border",
  kept: "bg-warning-bg text-warning-fg border-warning-border",
};

export type ControlOp = "cancel" | "postpone" | "act" | "restore" | "dismiss" | "advise";

export function controls(r: VulnResponse, advisor = false): ControlOp[] {
  const out: ControlOp[] = [];
  if (r.state === "pending") out.push("act", "postpone", "cancel");
  if (r.state === "skipped") out.push("act", "cancel");
  if (r.state === "active" || r.state === "kept") out.push("restore");
  if (r.state === "open" && r.kind !== "notify") out.push("act");
  if (r.state === "failed" && r.kind !== "notify") out.push("act");
  if (r.state === "open" || r.state === "failed") out.push("dismiss");
  if (advisor && r.advisable) out.push("advise");
  return out;
}

export function subjectLink(r: VulnResponse) {
  if (r.subject.startsWith("site:")) return `/sites/${r.subject_id}`;
  return undefined;
}

export function epssText(v: number) {
  if (!v) return "—";
  const pct = v * 100;
  return `${pct < 1 ? pct.toFixed(2) : pct < 10 ? pct.toFixed(1) : Math.round(pct)}%`;
}

export const emptyPolicy = (): VulnPolicy => ({
  name: "",
  enabled: true,
  min_severity: "critical",
  min_cvss: 0,
  signals: { kev: true, epss: 0.1, new_hours: 48 },
  roles: ["runtime"],
  include_dev: false,
  fix_available: false,
  exposure: "public",
  sites: [],
  packages: [],
  action: "notify",
  grace_minutes: 15,
  auto_restore: true,
  ai: "off",
  ai_confidence: 0.8,
});

export const actionIcon: Record<VulnPolicy["action"], LucideIcon> = {
  notify: Bell,
  quarantine: Globe,
  stop: CircleOff,
};

const notes: [RegExp, string][] = [
  [/^no finding matches any more; restore by hand$/, "vulns.note.goneManual"],
  [/^no finding matches any more$/, "vulns.note.gone"],
  [/^the container no longer exists$/, "vulns.note.containerGone"],
  [/^automatic restore failed: (.*)$/s, "vulns.note.restoreFailed"],
  [/^limit of (\d+) actions per evaluation reached$/, "vulns.note.limit"],
  [/^the AI advisor lowered the action to a notification$/, "vulns.note.lowered"],
  [/^advisories listed in CISA KEV are never lowered by the AI advisor$/, "vulns.note.kevKept"],
];

export function noteText(t: (key: string, values: Record<string, string>) => string, note: string) {
  for (const [re, key] of notes) {
    const m = re.exec(note);
    if (m) return t(key, { v: m[1] ?? "" });
  }
  return note;
}

export const checkResultTone: Record<VulnImageCheck["result"], StatusTone> = {
  passed: "ok",
  warned: "warn",
  blocked: "err",
  error: "err",
};

export function checkSummary(
  t: (k: string, v?: Record<string, unknown>) => string,
  c: VulnImageCheck,
) {
  if (c.kind === "gate" && c.result !== "error") {
    const n = vulnSeverities.reduce((a, s) => a + (c.counts[s] ?? 0), 0) + (c.counts.unknown ?? 0);
    return n ? t("vulns.images.checks.found", { n: n }) : t("vulns.images.checks.clean");
  }
  return c.message ?? "";
}

export type VulnEngine = "trivy" | "osv";

export function sourcesBody(s: VulnSourcesView): VulnSources {
  return {
    engine: s.engine,
    check_minutes: s.check_minutes,
    full_hours: s.full_hours,
    host: s.host,
    osv: s.osv,
    osv_exclude: s.osv_exclude ?? [],
    kev: s.kev,
    epss: s.epss,
    db_repositories: s.db_repositories ?? [],
    disabled: s.disabled ?? false,
  };
}
