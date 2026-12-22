import type { App, BackupSet, BackupSource } from "@/api/gen";
import { composeDir } from "@/components/deploy/app";
import type { Subpaths } from "./restore";
import type { RestoreStart } from "./RestoreView";

export type BackupTarget =
  | { kind: "path"; path: string }
  | { kind: "volume"; name: string }
  | { kind: "volumes"; prefix: string }
  | { kind: "pg"; instance: string; database: string };

export type Covered = RestoreStart & { items: string[]; subpaths: Subpaths; last?: string };

function trimSlash(p: string) {
  return p.length > 1 ? p.replace(/\/+$/, "") : p;
}

function under(base: string, p: string): string | undefined {
  const b = trimSlash(base);
  const q = trimSlash(p);
  if (q === b) return "";
  const prefix = b === "/" ? "/" : `${b}/`;
  return q.startsWith(prefix) ? q.slice(prefix.length) : undefined;
}

function pathMatch(sources: BackupSource[], path: string) {
  let best: { src: BackupSource; rel: string } | undefined;
  for (const src of sources) {
    if (src.kind !== "path" || !src.path) continue;
    const rel = under(src.path, path);
    if (rel === undefined) continue;
    if (!best || trimSlash(src.path).length > trimSlash(best.src.path!).length) best = { src, rel };
  }
  return best;
}

export function coverage(sets: BackupSet[], targets: BackupTarget[]): Covered[] {
  const out: Covered[] = [];
  for (const set of sets) {
    const items: string[] = [];
    const subpaths: Subpaths = {};
    const add = (key: string, rel = "") => {
      if (!items.includes(key)) items.push(key);
      if (rel) subpaths[key] = [...new Set([...(subpaths[key] ?? []), rel])].sort();
    };
    const whole = new Set<string>();
    for (const target of targets) {
      if (target.kind === "path") {
        const hit = pathMatch(set.spec.sources, target.path);
        if (!hit) continue;
        const key = `path:${hit.src.path}`;
        if (!hit.rel) whole.add(key);
        add(key, hit.rel);
        continue;
      }
      for (const src of set.spec.sources) {
        if (src.kind === "volume" && src.runtime === "docker" && src.volume) {
          const hit =
            target.kind === "volume"
              ? src.volume === target.name
              : target.kind === "volumes" && src.volume.startsWith(target.prefix);
          if (hit) add(`volume:docker/${src.volume}`);
        }
        if (
          src.kind === "pg" &&
          target.kind === "pg" &&
          src.instance === target.instance &&
          src.database === target.database
        )
          add(`pg:${src.instance}/${src.database}`);
      }
    }
    if (!items.length) continue;
    for (const key of whole) delete subpaths[key];
    const repo = set.repos.find((r) => r.snapshots > 0) ?? set.repos[0];
    out.push({
      set,
      storage: repo?.storage_id ?? "",
      items,
      subpaths,
      last: set.last_run?.kind === "backup" ? set.last_run.finished_at : undefined,
    });
  }
  return out.sort((a, b) => (b.last ?? "").localeCompare(a.last ?? ""));
}

export function snapshotsOf(c: Pick<Covered, "set" | "storage">) {
  return c.set.repos.find((r) => r.storage_id === c.storage)?.snapshots ?? 0;
}

export function appTargets(
  app: Pick<App, "name" | "spec" | "dir">,
  compose: boolean,
): BackupTarget[] {
  if (compose)
    return [
      { kind: "path", path: `${composeDir(app)}/shared` },
      { kind: "volumes", prefix: `ingrest-app-${app.name}_` },
    ];
  return (app.spec.run.volumes ?? []).map((v) => ({
    kind: "volume",
    name: `ingrest-app-${app.name}-${v.name}`,
  }));
}
