import type { BackupItem, BackupRestorePlanItem, BackupRestoreResult, BackupSet } from "@/api/gen";
import { t } from "@/i18n";

export type RestoreMode = "copy" | "original" | "directory";
export type Subpaths = Record<string, string[]>;

type Named = Pick<BackupItem, "kind" | "label" | "paths">;

const roots: [RegExp, "site" | "app" | "stack"][] = [
  [/^\/srv\/sites\/([^/]+)$/, "site"],
  [/^\/srv\/apps\/([^/]+)(\/shared)?$/, "app"],
  [/^\/srv\/stacks\/([^/]+)$/, "stack"],
];

export function itemTitle(it: Named): { title: string; detail: string } {
  switch (it.kind) {
    case "panel":
      return { title: t("backups.restore.items.panel"), detail: "" };
    case "pg": {
      const i = it.label.lastIndexOf("/");
      return {
        title: t("backups.restore.items.database", { name: it.label.slice(i + 1) }),
        detail: i > 0 ? it.label.slice(0, i) : "",
      };
    }
    case "volume":
      return { title: t("backups.restore.items.volume", { name: it.label }), detail: "" };
    default: {
      const p = it.paths[0] ?? it.label;
      return { title: rootTitle(p) ?? t("backups.restore.items.folder"), detail: p };
    }
  }
}

function rootTitle(p: string): string | undefined {
  for (const [re, kind] of roots) {
    const m = re.exec(p);
    if (m) return t(`backups.restore.items.${kind}`, { name: m[1] });
  }
  return undefined;
}

export function keyTitle(key: string): string {
  const i = key.indexOf(":");
  const kind = (i < 0 ? key : key.slice(0, i)) as BackupItem["kind"];
  const rest = i < 0 ? "" : key.slice(i + 1);
  if (kind === "volume")
    return itemTitle({ kind, label: rest.slice(rest.indexOf("/") + 1), paths: [] }).title;
  if (kind === "path") return rootTitle(rest) ?? rest;
  return itemTitle({ kind, label: rest, paths: [] }).title;
}

export function resultTitle(r: Pick<BackupRestoreResult, "key" | "kind" | "label">): string {
  if (!r.label) return keyTitle(r.key);
  if (r.kind === "path") return rootTitle(r.label) ?? r.label;
  return itemTitle({ kind: r.kind, label: r.label, paths: [] }).title;
}

export function withPicks(title: string, picks?: string[]): string {
  return picks?.length ? `${title}: ${picks.join(", ")}` : title;
}

export function browsable(it: Pick<BackupItem, "kind">) {
  return it.kind === "path" || it.kind === "volume";
}

export function defaultItems(items: Pick<BackupItem, "key" | "kind">[]): string[] {
  const data = items.filter((i) => i.kind !== "panel").map((i) => i.key);
  return data.length ? data : items.map((i) => i.key);
}

export function panelOnly(set: Pick<BackupSet, "spec">): boolean {
  const { format, sources } = set.spec;
  return format !== "archive" && sources.length > 0 && sources.every((s) => s.kind === "panel");
}

export function panelRestoreTo(setId: string, storage: string, snapshot: string, at?: string) {
  const q = new URLSearchParams({ set: setId, storage, snapshot, ...(at ? { at } : {}) });
  return `/backups/restore?${q.toString()}`;
}

export function coveredBy(picked: string[], rel: string): string | undefined {
  return picked.find((p) => p !== rel && rel.startsWith(`${p}/`));
}

export function togglePath(picked: string[], rel: string): string[] {
  if (picked.includes(rel)) return picked.filter((p) => p !== rel);
  if (coveredBy(picked, rel)) return picked;
  return [...picked.filter((p) => !p.startsWith(`${rel}/`)), rel].sort();
}

export function joinRel(dir: string, name: string) {
  return dir ? `${dir}/${name}` : name;
}

export function cleanSubpaths(subs: Subpaths, items: string[]): Subpaths | undefined {
  const out: Subpaths = {};
  for (const key of items) if (subs[key]?.length) out[key] = subs[key];
  return Object.keys(out).length ? out : undefined;
}

export function planLine(pi: BackupRestorePlanItem, dir: string): string {
  const target = pi.target;
  const instance =
    (pi.kind === "pg" && itemTitle({ ...pi, paths: [] }).detail) || pi.instance || "";
  switch (pi.kind === "panel" ? "files" : pi.action) {
    case "files":
      return t("backups.restore.plan.files", {
        label: pi.kind === "path" ? target : itemTitle({ ...pi, paths: [] }).title,
        dir,
      });
    case "new":
      if (pi.kind === "pg")
        return pi.owner
          ? t("backups.restore.plan.newDatabase", { target, instance, owner: pi.owner })
          : t("backups.restore.plan.newDatabaseOwnerless", { target, instance });
      if (pi.kind === "volume") return t("backups.restore.plan.newVolume", { target });
      return t("backups.restore.plan.newPath", { target });
    default:
      if (pi.kind === "pg") return t("backups.restore.plan.replaceDatabase", { target, instance });
      if (pi.kind === "volume") return t("backups.restore.plan.replaceVolume", { target });
      return t("backups.restore.plan.replacePath", { target });
  }
}

export type ResultLink = { to: string; label: string };

export function resultLinks(r: BackupRestoreResult): ResultLink[] {
  if (r.error && !r.safety) return [];
  const out: ResultLink[] = [];
  if (!r.error) {
    if (r.action === "files" || (r.kind === "path" && r.target.startsWith("/")))
      out.push({
        to: `/files?path=${encodeURIComponent(r.target)}`,
        label: t("backups.restore.result.openFiles"),
      });
    else if (r.kind === "volume")
      out.push({ to: "/volumes", label: t("backups.restore.result.openVolumes") });
    else if (r.kind === "pg" && r.instance)
      out.push({
        to: `/database/${r.instance}#databases`,
        label: t("backups.restore.result.openDatabase"),
      });
  }
  if (r.safety && r.kind === "pg" && r.instance)
    out.push({ to: `/database/${r.instance}#dumps`, label: t("backups.restore.result.openDumps") });
  else if (r.safety)
    out.push({ to: "/backups#safety", label: t("backups.restore.result.openCopies") });
  return out;
}

export function dbName(label: string) {
  return label.slice(label.lastIndexOf("/") + 1);
}

export function defaultInstance(label: string, locals: { id: string; name: string }[]) {
  const name = label.slice(0, Math.max(label.lastIndexOf("/"), 0));
  return locals.find((i) => i.name === name)?.id ?? (locals.length === 1 ? locals[0]!.id : "");
}
