import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import {
  listAppReleases,
  type App,
  type AppEnvItem,
  type AppRelease,
  type AppSpec,
} from "@/api/gen";
import type { StatusTone } from "@/components/status";
import { useSubscription } from "@/composables/realtime";
import { queries } from "@/queries";

export type Provider = NonNullable<AppSpec["source"]["provider"]>;
export type Builder = NonNullable<AppSpec["build"]["builder"]>;
export type EnvScope = AppEnvItem["scope"];

export const appTones: Record<App["status"], StatusTone> = {
  new: "off",
  building: "busy",
  live: "ok",
  failed: "err",
  stopped: "off",
};

export const activeRelease = new Set<AppRelease["status"]>(["queued", "building", "deploying"]);

export function useApps() {
  return useQuery(queries.apps());
}

export function useReleases(id: string) {
  return useQuery({
    queryKey: ["app-releases", id],
    queryFn: async () => (await listAppReleases({ path: { id } })).data.items,
  });
}

export function useAppEvents() {
  const qc = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  useSubscription("apps", () => {
    clearTimeout(timer.current);
    timer.current = setTimeout(() => {
      void qc.invalidateQueries({ queryKey: ["apps"] });
      void qc.invalidateQueries({ queryKey: ["app-releases"] });
    }, 200);
  });
  useEffect(() => () => clearTimeout(timer.current), []);
}

export function composeDir(app: Pick<App, "name" | "dir">) {
  return app.dir || `/srv/apps/${app.name}`;
}

export function isPrebuilt(spec: AppSpec) {
  return spec.build.builder === "image";
}

export function originLabel(spec: AppSpec) {
  return isPrebuilt(spec) ? (spec.build.image ?? "") : repoLabel(spec.source.url ?? "");
}

export function nameFromImage(image: string): string {
  const base = (image.trim().split("@")[0].split("/").pop() ?? "").split(":")[0];
  return base
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");
}

export function repoLabel(url: string): string {
  const scp = /^[^@/]+@([^:]+):(.+)$/.exec(url);
  const s = scp ? `${scp[1]}/${scp[2]}` : url.replace(/^[a-z]+:\/\//, "").replace(/^[^@/]+@/, "");
  return s.replace(/\.git$/, "");
}

export function nameFromUrl(url: string): string {
  const base = repoLabel(url.trim()).split("/").pop() ?? "";
  return base
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 40)
    .replace(/-+$/, "");
}

export function releaseDuration(r: Pick<AppRelease, "started_at" | "finished_at">): string {
  if (!r.started_at) return "";
  const end = r.finished_at ? Date.parse(r.finished_at) : Date.now();
  const sec = Math.max(0, Math.round((end - Date.parse(r.started_at)) / 1000));
  return `${Math.floor(sec / 60)}:${String(sec % 60).padStart(2, "0")}`;
}

export function formatMemory(mib?: number): string {
  if (!mib) return "";
  return mib >= 1024 && mib % 1024 === 0 ? `${mib / 1024} GB` : `${mib} MB`;
}

export interface EnvRow {
  key: string;
  value: string;
  scope: EnvScope;
  secret: boolean;
  stored?: boolean;
  preview?: boolean;
}

const secretRe = /SECRET|PASSWORD|PASSWD|TOKEN|PRIVATE|_KEY$|^KEY$|DSN|DATABASE_URL|CREDENTIALS/i;
const buildRe =
  /^(NUXT_PUBLIC_|VITE_|NEXT_PUBLIC_|PUBLIC_|REACT_APP_|RAILPACK_)|_VERSION$|^DB_CONNECTION$/;

export function guessEnv(key: string): Pick<EnvRow, "scope" | "secret"> {
  if (secretRe.test(key)) return { scope: "runtime", secret: true };
  if (buildRe.test(key)) return { scope: "both", secret: false };
  return { scope: "runtime", secret: false };
}

function quoted(value: string) {
  return (
    value.length >= 2 &&
    ((value.startsWith('"') && value.endsWith('"')) ||
      (value.startsWith("'") && value.endsWith("'")))
  );
}

function needsQuotes(value: string) {
  return value !== value.trim() || quoted(value) || value.startsWith('"') || /[\r\n]/.test(value);
}

function escapeEnv(value: string) {
  return value
    .replace(/\\/g, "\\\\")
    .replace(/"/g, '\\"')
    .replace(/\n/g, "\\n")
    .replace(/\r/g, "\\r");
}

function unescapeEnv(value: string) {
  const codes: Record<string, string> = { n: "\n", r: "\r" };
  return value.replace(/\\([\\"nr])/g, (_, c: string) => codes[c] ?? c);
}

export function envLines(items: Pick<AppEnvItem, "key" | "value" | "secret">[]): string {
  return items
    .map((e) => {
      const value = e.secret ? "" : (e.value ?? "");
      return `${e.key}=${needsQuotes(value) ? `"${escapeEnv(value)}"` : value}`;
    })
    .join("\n");
}

const CLOSING_QUOTE = /(^|[^\\])(\\\\)*"\s*$/;
const ASSIGNMENT = /^\s*(export\s+)?[A-Za-z_][A-Za-z0-9_]*=/;

function closingLine(lines: string[], from: number) {
  for (let at = from; at < lines.length; at++) {
    if (ASSIGNMENT.test(lines[at]!)) return -1;
    if (CLOSING_QUOTE.test(lines[at]!)) return at;
  }
  return -1;
}

export function parseEnv(text: string): { key: string; value: string }[] {
  const out = new Map<string, string>();
  const lines = text.replace(/\r\n/g, "\n").split("\n");
  for (let n = 0; n < lines.length; n++) {
    const line = lines[n]!.trim().replace(/^export\s+/, "");
    if (!line || line.startsWith("#")) continue;
    const i = line.indexOf("=");
    if (i <= 0) continue;
    const key = line.slice(0, i).trim();
    let value = line.slice(i + 1).trim();
    if (value.startsWith('"') && !quoted(value)) {
      const end = closingLine(lines, n + 1);
      if (end > 0) {
        value = [value, ...lines.slice(n + 1, end + 1)].join("\n").trimEnd();
        n = end;
      }
    }
    if (quoted(value)) {
      value = value.startsWith('"') ? unescapeEnv(value.slice(1, -1)) : value.slice(1, -1);
    }
    if (/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) out.set(key, value);
  }
  return [...out].map(([key, value]) => ({ key, value }));
}

export function mergeRows(rows: EnvRow[], parsed: { key: string; value: string }[]): EnvRow[] {
  const byKey = new Map(rows.map((r) => [r.key, r]));
  for (const p of parsed) {
    const prev = byKey.get(p.key);
    if (prev?.stored && !p.value) continue;
    byKey.set(
      p.key,
      prev
        ? { ...prev, value: p.value, stored: false }
        : { key: p.key, value: p.value, ...guessEnv(p.key) },
    );
  }
  return [...byKey.values()];
}

export function envRows(items: AppEnvItem[]): EnvRow[] {
  return items.map((e) => ({
    key: e.key,
    value: e.value ?? "",
    scope: e.scope,
    secret: e.secret,
    stored: e.secret,
    preview: e.preview,
  }));
}

export function envRowsOut(
  text: string,
  meta: Record<string, Pick<EnvRow, "scope" | "secret">>,
): EnvRow[] {
  return parseEnv(text).map((p) => {
    const m = meta[p.key] ?? guessEnv(p.key);
    return { ...p, ...m, preview: !m.secret };
  });
}

export function envInput(rows: EnvRow[]) {
  return rows.map((r) => ({
    key: r.key,
    scope: r.scope,
    secret: r.secret,
    value: r.stored && !r.value ? undefined : r.value,
    preview: r.preview,
  }));
}
