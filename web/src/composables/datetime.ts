import { currentLocale, t } from "@/i18n";
import { localStore } from "@/lib/store";

export type HourPref = "24" | "12";
export type DatePref = "auto" | "dmy" | "ymd" | "mdy";

type When = Date | string | number;

export const hourPref = localStore<HourPref>(
  "ingrest.hours",
  "24",
  (v): v is HourPref => v === "24" || v === "12",
);
export const datePref = localStore<DatePref>("ingrest.dates", "auto", (v): v is DatePref =>
  ["auto", "dmy", "ymd", "mdy"].includes(v),
);

const dateLocales: Record<Exclude<DatePref, "auto">, string> = {
  dmy: "ru",
  ymd: "sv",
  mdy: "en-US",
};
const formats = new Map<string, Intl.DateTimeFormat>();

function formatter(locale: string, options: Intl.DateTimeFormatOptions) {
  const key = `${locale}|${JSON.stringify(options)}`;
  let format = formats.get(key);
  if (!format) {
    format = new Intl.DateTimeFormat(locale, options);
    formats.set(key, format);
  }
  return format;
}

function uiLocale() {
  return currentLocale();
}

function dateLocale() {
  const pref = datePref.get();
  if (pref !== "auto") return dateLocales[pref];
  return uiLocale() === "ru" ? "ru" : navigator.language;
}

export function formatTime(value: When, options: { seconds?: boolean; millis?: boolean } = {}) {
  return formatter(uiLocale(), {
    hour: "2-digit",
    minute: "2-digit",
    second: options.seconds || options.millis ? "2-digit" : undefined,
    fractionalSecondDigits: options.millis ? 3 : undefined,
    hourCycle: hourPref.get() === "12" ? "h12" : "h23",
  }).format(new Date(value));
}

export function formatDay(value: When, options: { year?: boolean } = {}) {
  return formatter(dateLocale(), {
    day: "2-digit",
    month: "2-digit",
    year: options.year === false ? undefined : "numeric",
  }).format(new Date(value));
}

export function formatDateTime(value: When, options: { year?: boolean; seconds?: boolean } = {}) {
  return `${formatDay(value, options)} ${formatTime(value, { seconds: options.seconds !== false })}`;
}

export function formatMonthDay(value: When) {
  return formatter(uiLocale(), { day: "numeric", month: "short" }).format(new Date(value));
}

export function formatMonthDayTime(value: When) {
  return `${formatMonthDay(value)} ${formatTime(value)}`;
}

const numbers = new Map<string, Intl.NumberFormat>();
const relatives = new Map<string, Intl.RelativeTimeFormat>();

function amount(n: number, unit: string) {
  const key = `${uiLocale()}|${unit}`;
  let format = numbers.get(key);
  if (!format) {
    format = new Intl.NumberFormat(uiLocale(), { style: "unit", unit, unitDisplay: "narrow" });
    numbers.set(key, format);
  }
  return format.format(n);
}

function span(big: number, bigUnit: string, small: number, smallUnit: string) {
  return small ? `${amount(big, bigUnit)} ${amount(small, smallUnit)}` : amount(big, bigUnit);
}

export function formatSeconds(total: number) {
  const s = Math.max(0, Math.round(total));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (h) return span(h, "hour", m, "minute");
  if (m) return span(m, "minute", s % 60, "second");
  return amount(s % 60, "second");
}

export function formatDuration(from?: string | null): string {
  if (!from) return "—";
  const total = Math.max(0, Math.floor((Date.now() - Date.parse(from)) / 60_000));
  const days = Math.floor(total / 1440);
  const hours = Math.floor((total % 1440) / 60);
  if (days) return span(days, "day", hours, "hour");
  if (hours) return span(hours, "hour", total % 60, "minute");
  return amount(total % 60, "minute");
}

const relativeUnits: [Intl.RelativeTimeFormatUnit, number][] = [
  ["year", 31_536_000],
  ["month", 2_592_000],
  ["day", 86_400],
  ["hour", 3_600],
  ["minute", 60],
];

export function formatRelative(value?: string | null): string {
  if (!value) return t("common.never");
  const diff = (Date.parse(value) - Date.now()) / 1000;
  let rtf = relatives.get(uiLocale());
  if (!rtf) {
    rtf = new Intl.RelativeTimeFormat(uiLocale(), { numeric: "auto" });
    relatives.set(uiLocale(), rtf);
  }
  for (const [unit, sec] of relativeUnits) {
    if (Math.abs(diff) >= sec) return rtf.format(Math.round(diff / sec), unit);
  }
  return rtf.format(0, "minute");
}

export function formatDate(value?: string | null): string {
  if (!value) return t("common.never");
  return formatDateTime(value);
}

export function daysUntil(value?: string | null): number | undefined {
  if (!value) return undefined;
  return Math.floor((Date.parse(value) - Date.now()) / 86_400_000);
}

export function formatWeekday(value: When) {
  return formatter(uiLocale(), { weekday: "short" }).format(new Date(value));
}

let serverZone = "";

export function setServerZone(tz: string) {
  try {
    new Intl.DateTimeFormat("en", { timeZone: tz });
    serverZone = tz;
  } catch {
    serverZone = "";
  }
}

export function wallClock(d: Date): Date {
  if (!serverZone) return new Date(d);
  const parts = Object.fromEntries(
    new Intl.DateTimeFormat("en-US", {
      timeZone: serverZone,
      hourCycle: "h23",
      year: "numeric",
      month: "numeric",
      day: "numeric",
      hour: "numeric",
      minute: "numeric",
      second: "numeric",
    })
      .formatToParts(d)
      .map((p) => [p.type, +p.value]),
  );
  return new Date(
    parts.year,
    parts.month - 1,
    parts.day,
    parts.hour,
    parts.minute,
    parts.second,
    d.getMilliseconds(),
  );
}

export function serverZoneMark(value: When): string {
  const d = new Date(value);
  const diff = Math.round((wallClock(d).getTime() - d.getTime()) / 60_000);
  if (!diff) return "";
  const offset = diff - d.getTimezoneOffset();
  if (!offset) return "UTC";
  const abs = Math.abs(offset);
  const minutes = abs % 60 ? `:${String(abs % 60).padStart(2, "0")}` : "";
  return `UTC${offset < 0 ? "−" : "+"}${Math.floor(abs / 60)}${minutes}`;
}

export function formatServerTime(value?: string | null): string {
  if (!value) return t("common.never");
  const mark = serverZoneMark(value);
  const text = formatDateTime(wallClock(new Date(value)));
  return mark ? `${text} ${mark}` : text;
}

export function toLocalInput(iso: string) {
  const d = new Date(iso);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function validLocalInput(v: string) {
  const d = new Date(v);
  return !!v && !Number.isNaN(d.getTime()) && d.getFullYear() >= 2000;
}
