import type { BadgeVariant } from "@/components/kit/badge";

export const crashesKey = ["panel", "crashes"] as const;

export function crashKindVariant(kind: string): BadgeVariant {
  if (kind === "fatal") return "danger";
  if (kind === "panic") return "warning";
  return "muted";
}
