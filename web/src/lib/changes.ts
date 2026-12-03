export function changedPaths(a: unknown, b: unknown, at = ""): string[] {
  if (JSON.stringify(a) === JSON.stringify(b)) return [];
  const obj = (v: unknown) => !!v && typeof v === "object";
  if (!obj(a) || !obj(b) || Array.isArray(a) !== Array.isArray(b)) return [at];
  const ra = a as Record<string, unknown>;
  const rb = b as Record<string, unknown>;
  const keys = new Set([...Object.keys(ra), ...Object.keys(rb)]);
  return [...keys].flatMap((k) =>
    changedPaths(ra[k], rb[k], Array.isArray(a) ? `${at}[${k}]` : at ? `${at}.${k}` : k),
  );
}

export function countChanges(a: unknown, b: unknown): number {
  return changedPaths(a, b).length;
}
