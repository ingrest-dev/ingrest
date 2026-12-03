import { Bot, KeyRound, Server, SquareTerminal, UserRound, type LucideIcon } from "lucide-react";
import type { AuditItem } from "@/api/gen";
import { formatMonthDayTime, formatTime } from "@/composables/datetime";

export const sourceIcons: Record<string, LucideIcon> = {
  ui: UserRound,
  token: KeyRound,
  mcp: Bot,
  cli: SquareTerminal,
  panel: Server,
};

export function auditSubject(e: AuditItem): string {
  const d = (e.details ?? {}) as Record<string, unknown>;
  const hit = ["name", "host", "domain", "cidr", "username"]
    .map((k) => d[k])
    .find((v) => typeof v === "string" && v);
  return (hit as string | undefined) ?? e.target;
}

export function shortTime(value: string): string {
  const d = new Date(value);
  return d.toDateString() === new Date().toDateString() ? formatTime(d) : formatMonthDayTime(d);
}
