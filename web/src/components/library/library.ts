import {
  Activity,
  BellRing,
  BookOpen,
  Bookmark,
  ChartArea,
  ChartLine,
  ChartNoAxesColumn,
  ChartPie,
  ChartSpline,
  Database,
  DatabaseZap,
  GitBranch,
  HardDrive,
  KeyRound,
  Mail,
  Mails,
  Megaphone,
  NotebookPen,
  Package,
  RadioTower,
  ScrollText,
  Search,
  Wallet,
  Workflow,
  Wrench,
  type LucideIcon,
} from "lucide-react";
import type { LibraryConfigure, LibraryInstall, LibraryParam } from "@/api/gen";
import type { StatusTone } from "@/components/status";

const icons: Record<string, LucideIcon> = {
  activity: Activity,
  "bell-ring": BellRing,
  "book-open": BookOpen,
  bookmark: Bookmark,
  "chart-area": ChartArea,
  "chart-line": ChartLine,
  "chart-no-axes-column": ChartNoAxesColumn,
  "chart-pie": ChartPie,
  "chart-spline": ChartSpline,
  database: Database,
  "database-zap": DatabaseZap,
  "git-branch": GitBranch,
  "hard-drive": HardDrive,
  "key-round": KeyRound,
  mail: Mail,
  mails: Mails,
  megaphone: Megaphone,
  "notebook-pen": NotebookPen,
  "radio-tower": RadioTower,
  "scroll-text": ScrollText,
  search: Search,
  wallet: Wallet,
  workflow: Workflow,
  wrench: Wrench,
};

export function appIcon(name?: string): LucideIcon {
  return (name && icons[name]) || Package;
}

export function formatMemory(mib?: number): string {
  if (!mib) return "";
  return mib >= 1024 ? `${+(mib / 1024).toFixed(1)} GB` : `${mib} MB`;
}

export const busyStatuses = new Set(["installing", "upgrading", "removing"]);

export function installTone(i: LibraryInstall): StatusTone {
  if (busyStatuses.has(i.status)) return "busy";
  if (i.status === "failed") return "err";
  if (i.error) return "warn";
  return "ok";
}

export function paramDefault(p: LibraryParam): string | boolean {
  if (p.type === "boolean") return p.default === true || p.default === "true";
  if (p.default === undefined || p.default === null) return "";
  return String(p.default);
}

export function paramValues(
  params: LibraryParam[],
  values: Record<string, string | boolean>,
): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const p of params) {
    const v = values[p.name];
    if (v === undefined) continue;
    if (p.type === "boolean") out[p.name] = !!v;
    else if (v !== "" || !p.secret) out[p.name] = String(v);
  }
  return out;
}

export const slugify = (s: string) =>
  s
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");

export function configureBody(
  a: LibraryInstall,
  values: Record<string, string | boolean>,
  domain: string,
  pooled: boolean,
): LibraryConfigure {
  const changed: Record<string, unknown> = {};
  const all = paramValues(a.schema, values);
  for (const p of a.schema) {
    if (!(p.name in all)) continue;
    const cur = p.type === "boolean" ? a.params[p.name] === "true" : a.params[p.name];
    if (p.secret ? all[p.name] !== "" : all[p.name] !== cur) changed[p.name] = all[p.name];
  }
  const body: LibraryConfigure = { params: changed };
  if (domain.trim() !== (a.domain ?? "")) body.domain = domain.trim();
  if (pooled !== !!a.pg_pooled) body.pooled = pooled;
  return body;
}
