import type { BadgeVariant } from "@/components/kit/badge";

export type StatusTone = "ok" | "warn" | "err" | "off" | "busy";

export const toneBadge: Record<StatusTone, BadgeVariant> = {
  ok: "outline",
  warn: "warning",
  err: "danger",
  off: "muted",
  busy: "outline",
};
