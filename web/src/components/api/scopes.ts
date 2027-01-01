export type Level = "none" | "read" | "write";

export interface Area {
  key: string;
  write: boolean;
}

export const DESTRUCTIVE = "mcp:destructive";
export const SUDO = "sudo";
export const DEVICE_BACKUPS = "backups:device";
const ROOT_AREAS = new Set(["ssh", "firewall", "system", "panel", "runtime"]);

export function areasOf(scopes: string[]): Area[] {
  const map = new Map<string, Area>();
  for (const s of scopes) {
    const [area, level] = s.split(":");
    if (!area || !level || area === "*" || s === DESTRUCTIVE || s === DEVICE_BACKUPS) continue;
    const a = map.get(area) ?? { key: area, write: false };
    if (level === "write") a.write = true;
    map.set(area, a);
  }
  return [...map.values()].sort((x, y) => x.key.localeCompare(y.key));
}

export function levelsFrom(scopes: string[], areas: Area[]): Record<string, Level> {
  const out: Record<string, Level> = {};
  const all: Level =
    scopes.includes("*") || scopes.includes("*:write")
      ? "write"
      : scopes.includes("*:read")
        ? "read"
        : "none";
  for (const a of areas) {
    const own: Level = scopes.includes(`${a.key}:write`)
      ? "write"
      : scopes.includes(`${a.key}:read`)
        ? "read"
        : "none";
    const best = rank(own) >= rank(all) ? own : all;
    out[a.key] = best === "write" && !a.write ? "read" : best;
  }
  return out;
}

export function scopesFrom(
  levels: Record<string, Level>,
  areas: Area[],
  destructive: boolean,
  sudo: boolean,
  device = false,
): string[] {
  const values = areas.map((a) => levels[a.key] ?? "none");
  let out: string[];
  if (values.length && areas.every((a) => levels[a.key] === (a.write ? "write" : "read")))
    out = ["*:write"];
  else if (values.length && values.every((v) => v === "read")) out = ["*:read"];
  else out = areas.flatMap((a, i) => (values[i] === "none" ? [] : [`${a.key}:${values[i]}`]));
  if (destructive) out.push(DESTRUCTIVE);
  if (sudo) out.push(SUDO);
  if (device) out.push(DEVICE_BACKUPS);
  return out;
}

export function rootAccess(levels: Record<string, Level>) {
  return [...ROOT_AREAS].some((k) => levels[k] === "write");
}

export function scopeTone(scope: string) {
  if (["*", "*:write", DESTRUCTIVE, SUDO, DEVICE_BACKUPS].includes(scope))
    return "bg-destructive-bg text-destructive-fg";
  if (scope.endsWith(":write")) return "bg-warning-bg text-warning-fg";
  return "bg-muted text-foreground/80";
}

function rank(l: Level) {
  return l === "write" ? 2 : l === "read" ? 1 : 0;
}
