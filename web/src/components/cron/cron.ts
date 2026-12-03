import {
  Archive,
  Container,
  Eraser,
  Globe,
  Power,
  Server,
  Sparkles,
  type LucideIcon,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { type CronJob, type CronRun, type CronSpec } from "@/api/gen";
import { formatDay, formatTime, formatWeekday, wallClock } from "@/composables/datetime";
import { currentLocale, t } from "@/i18n";
import { queries } from "@/queries";

export type CronKind = CronJob["spec"]["kind"];
export type RunStatus = CronRun["status"];
export type CronMethod = NonNullable<CronSpec["method"]>;

export interface CronForm {
  name: string;
  kind: CronKind;
  command: string;
  user: string;
  dir: string;
  container: string;
  runtime: string;
  method: CronMethod;
  url: string;
  headers: string;
  body: string;
  expect: string;
  expr: string;
  timeout: number;
  overlap: "skip" | "parallel";
  notify: boolean;
  backupSet: string;
  tasks: NonNullable<CronSpec["tasks"]>;
  required: boolean;
  lead: number;
  prompt: string;
  period: "24h" | "7d";
  sources: string[];
  channels: string[];
}

export const aiSources = [
  "alerts",
  "metrics",
  "sites",
  "deploys",
  "audit",
  "drift",
  "updates",
  "backups",
] as const;
export const defaultAISources = ["alerts", "metrics", "sites", "deploys", "updates"];

export const kindIcons: Record<CronKind, LucideIcon> = {
  shell: Server,
  container: Container,
  http: Globe,
  backup: Archive,
  cleanup: Eraser,
  reboot: Power,
  ai: Sparkles,
};

export const statusBars: Record<RunStatus, string> = {
  running: "bg-info",
  succeeded: "bg-success",
  failed: "bg-destructive",
  timeout: "bg-destructive",
  canceled: "bg-muted-foreground/40",
  skipped: "bg-warning",
  missed: "bg-warning",
};

export const statusText: Record<RunStatus, string> = {
  running: "text-foreground",
  succeeded: "text-success",
  failed: "text-destructive-fg",
  timeout: "text-destructive-fg",
  canceled: "text-muted-foreground",
  skipped: "text-warning-fg",
  missed: "text-warning-fg",
};

export const presets = [
  "*/5 * * * *",
  "0 * * * *",
  "0 3 * * *",
  "0 9 * * 1-5",
  "0 4 * * 0",
  "0 6 1 * *",
];

const descriptors: Record<string, string> = {
  "@yearly": "0 0 1 1 *",
  "@annually": "0 0 1 1 *",
  "@monthly": "0 0 1 * *",
  "@weekly": "0 0 * * 0",
  "@daily": "0 0 * * *",
  "@midnight": "0 0 * * *",
  "@hourly": "0 * * * *",
};

export function expand(expr: string): string {
  const e = expr.trim().replace(/\s+/g, " ");
  return descriptors[e.toLowerCase()] ?? e;
}

const monthNames = "jan feb mar apr may jun jul aug sep oct nov dec".split(" ");
const dayNames = "sun mon tue wed thu fri sat".split(" ");

function field(f: string, min: number, max: number, names: string[] = []): Set<number> | null {
  if (f === "*" || f === "?") return null;
  const out = new Set<number>();
  const numeric = f.toLowerCase().replace(/[a-z]+/g, (n) => {
    const i = names.indexOf(n);
    return i < 0 ? n : String(i + min);
  });
  for (const part of numeric.split(",")) {
    const m = part.match(/^(\*|\d+)(?:-(\d+))?(?:\/(\d+))?$/);
    if (!m) throw new Error("bad field");
    const a = m[1] === "*" ? min : +m[1]!;
    const b = m[2] ? +m[2] : m[1] === "*" || m[3] ? max : a;
    const step = m[3] ? +m[3] : 1;
    if (a < min || b > max || step < 1) throw new Error("range");
    for (let i = a; i <= b; i += step) out.add(i);
  }
  return out;
}

const starred = (f: string) => f.split(",").some((x) => /^[*?]/.test(x));

export function nextRuns(
  expr: string,
  count: number,
  from = new Date(),
  horizonMs = 40 * 86_400_000,
): Date[] {
  const p = expand(expr).split(" ");
  if (p.length !== 5) throw new Error("fields");
  const [mi, h, dom, mo, dw] = [
    field(p[0]!, 0, 59),
    field(p[1]!, 0, 23),
    field(p[2]!, 1, 31),
    field(p[3]!, 1, 12, monthNames),
    field(p[4]!, 0, 6, dayNames),
  ];
  const anyDay = starred(p[2]!) || starred(p[4]!);
  const res: Date[] = [];
  const d = new Date(from);
  d.setSeconds(0, 0);
  d.setMinutes(d.getMinutes() + 1);
  const end = from.getTime() + horizonMs;
  while (d.getTime() <= end && res.length < count) {
    if (mo && !mo.has(d.getMonth() + 1)) {
      d.setMonth(d.getMonth() + 1, 1);
      d.setHours(0, 0);
      continue;
    }
    const domOk = !dom || dom.has(d.getDate());
    const dwOk = !dw || dw.has(d.getDay());
    const dayOk = anyDay ? domOk && dwOk : domOk || dwOk;
    if (!dayOk) {
      d.setDate(d.getDate() + 1);
      d.setHours(0, 0);
      continue;
    }
    if (h && !h.has(d.getHours())) {
      d.setHours(d.getHours() + 1, 0);
      continue;
    }
    if (!mi || mi.has(d.getMinutes())) res.push(new Date(d));
    d.setMinutes(d.getMinutes() + 1);
  }
  return res;
}

const pad = (n: number | string) => String(n).padStart(2, "0");

function weekday(n: number) {
  return formatWeekday(new Date(2026, 0, 4 + (n % 7)));
}

function days(f: string) {
  const range = f.match(/^(\d)-(\d)$/);
  if (range) return `${weekday(+range[1]!)}–${weekday(+range[2]!)}`;
  if (/^[\d,]+$/.test(f))
    return f
      .split(",")
      .map((x) => weekday(+x))
      .join(", ");
  return "";
}

export function describeSchedule(expr: string): string {
  const [mi, h, dom, mo, dw] = expand(expr).split(" ");
  if (!mi || !h || !dom || !mo || !dw) return t("cron.human.custom");
  if (mo !== "*") return t("cron.human.custom");
  if ([mi, h, dom, dw].every((x) => x === "*")) return t("cron.human.everyMinute");
  if (/^\*\/\d+$/.test(mi) && h === "*" && dom === "*" && dw === "*")
    return t("cron.human.everyMinutes", { n: +mi.slice(2) });
  if (/^\d+$/.test(mi) && /^\*\/\d+$/.test(h) && dom === "*" && dw === "*")
    return t("cron.human.everyHours", { n: +h.slice(2), m: pad(mi) });
  if (/^\d+$/.test(mi) && h === "*" && dom === "*" && dw === "*")
    return t("cron.human.hourly", { m: pad(mi) });
  if (/^\d+$/.test(mi) && /^\d+$/.test(h)) {
    const time = `${pad(h)}:${pad(mi)}`;
    if (dom === "*" && dw === "*") return t("cron.human.daily", { time });
    if (dom === "*" && days(dw)) return t("cron.human.weekly", { days: days(dw), time });
    if (/^[\d,]+$/.test(dom) && dw === "*") return t("cron.human.monthly", { day: dom, time });
  }
  return t("cron.human.custom");
}

export function upcoming(expr: string, count: number, now: Date, horizonMs: number): Date[] {
  const base = wallClock(now);
  return nextRuns(expr, count, base, horizonMs).map(
    (w) => new Date(now.getTime() + (w.getTime() - base.getTime())),
  );
}

export function formatRun(d: Date | string, current = new Date()): string {
  const real = typeof d === "string" ? new Date(d) : d;
  const at = wallClock(real);
  const now = wallClock(current);
  const time = formatTime(at);
  const ms = real.getTime() - current.getTime();
  if (ms >= 0 && ms < 3_600_000)
    return t("cron.inMinutes", { n: Math.max(Math.round(ms / 60_000), 1), time });
  if (ms < 0 && ms > -60_000) return t("cron.justNow", { time });
  if (ms < 0 && ms > -3_600_000) return t("cron.minutesAgo", { n: Math.round(-ms / 60_000), time });
  if (at.toDateString() === now.toDateString()) return t("cron.today", { time });
  const tomorrow = new Date(now);
  tomorrow.setDate(now.getDate() + 1);
  if (at.toDateString() === tomorrow.toDateString()) return t("cron.tomorrow", { time });
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  if (at.toDateString() === yesterday.toDateString()) return t("cron.yesterday", { time });
  return `${formatWeekday(at)} ${formatDay(at, { year: false })} ${time}`;
}

export function formatSeconds(sec: number): string {
  const fmt = (n: number, unit: string) =>
    new Intl.NumberFormat(currentLocale(), {
      style: "unit",
      unit,
      unitDisplay: "narrow",
      maximumFractionDigits: 1,
    }).format(n);
  if (sec < 1) return fmt(Math.round(sec * 1000), "millisecond");
  if (sec < 60) return fmt(sec, "second");
  if (sec < 3600) return fmt(Math.round(sec / 60), "minute");
  return fmt(Math.round(sec / 360) / 10, "hour");
}

export function commandLine(job: CronJob, sets: Record<string, string> = {}): string {
  const s = job.spec;
  if (s.kind === "backup")
    return `${t("cron.kinds.backup")}: ${sets[s.backup_set ?? ""] ?? s.backup_set ?? ""}`;
  if (s.kind === "cleanup")
    return (s.tasks ?? []).map((k) => t(`disk.tasks.${k}.title` as never)).join(", ");
  if (s.kind === "reboot")
    return t(s.only_required ? "cron.rebootLineRequired" : "cron.rebootLine", {
      count: s.lead ?? 15,
      n: s.lead ?? 15,
    });
  if (s.kind === "ai") {
    const p = (s.prompt ?? "").replace(/\s+/g, " ").trim();
    return `${t(`cron.ai.periods.${s.period ?? "24h"}` as const)} · ${p.length > 80 ? `${p.slice(0, 80)}…` : p}`;
  }
  return s.kind === "http" ? `${s.method ?? "GET"} ${s.url ?? ""}` : (s.command ?? "");
}

export function targetLabel(job: CronJob): string {
  const s = job.spec;
  if (s.kind === "http") return "HTTP";
  if (s.kind === "backup") return t("cron.kinds.backup");
  if (s.kind === "cleanup") return t("cron.kinds.cleanup");
  if (s.kind === "reboot") return t("cron.host");
  if (s.kind === "ai") return t("cron.kinds.ai");
  if (s.kind === "container")
    return [s.runtime?.includes("@") ? `${s.container} (${s.runtime})` : s.container, s.user]
      .filter(Boolean)
      .join(" · ");
  return `${t("cron.host")} · ${s.user || "root"}`;
}

const ansi = new RegExp(
  String.fromCharCode(27) +
    String.raw`\[[0-9;?]*[A-Za-z]|` +
    String.fromCharCode(27) +
    String.raw`\][^\u0007]*\u0007`,
  "g",
);

export function cleanOutput(s: string): string {
  return s.replace(ansi, "").replace(/\r\n/g, "\n").replace(/\r/g, "\n");
}

export function cronSpec(form: CronForm): CronSpec {
  const base = {
    kind: form.kind,
    schedule: form.expr.trim(),
    timeout: form.timeout,
    overlap: form.overlap,
    notify: form.notify,
  };
  if (form.kind === "http") {
    const headers = form.headers
      .split("\n")
      .map((l) => l.trim())
      .filter(Boolean)
      .map((l) => {
        const i = l.indexOf(":");
        return i > 0
          ? { name: l.slice(0, i).trim(), value: l.slice(i + 1).trim() }
          : { name: l, value: "" };
      });
    return {
      ...base,
      method: form.method,
      url: form.url.trim(),
      headers,
      body: form.body || undefined,
      expect: form.expect ? Number(form.expect) : undefined,
    };
  }
  if (form.kind === "backup") return { ...base, backup_set: form.backupSet };
  if (form.kind === "cleanup") return { ...base, tasks: form.tasks };
  if (form.kind === "reboot")
    return {
      kind: form.kind,
      schedule: base.schedule,
      notify: form.notify,
      only_required: form.required || undefined,
      lead: form.lead,
    };
  if (form.kind === "ai")
    return {
      kind: form.kind,
      schedule: base.schedule,
      notify: form.notify,
      prompt: form.prompt.trim(),
      period: form.period,
      sources: [...form.sources] as CronSpec["sources"],
      channels: [...form.channels],
    };
  if (form.kind === "container")
    return {
      ...base,
      command: form.command,
      container: form.container,
      runtime: form.runtime || undefined,
      user: form.user.trim() || undefined,
    };
  return {
    ...base,
    command: form.command,
    user: form.user.trim() || undefined,
    dir: form.dir.trim() || undefined,
  };
}

export const cleanupTasks = [
  "web_logs",
  "container_logs",
  "journal",
  "dangling",
  "build_cache",
  "stopped_containers",
  "recordings",
  "trash",
  "apt_cache",
] as const;

export function useBackupSets() {
  const q = useQuery(queries.backups());
  const sets = q.data?.sets ?? [];
  const names = Object.fromEntries(sets.map((s) => [s.id, s.name])) as Record<string, string>;
  return { query: q, sets, names };
}

export function everyText(sec: number) {
  if (sec === 3600) return t("cron.system.hourly");
  return sec % 3600 === 0
    ? t("cron.system.everyHours", { n: sec / 3600 })
    : t("cron.human.everyMinutes", { n: Math.round(sec / 60) });
}
