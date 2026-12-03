import { cn } from "@/lib/utils";
import type { StatusTone } from "./status";

type Props = {
  tone: StatusTone;
  className?: string;
};
export default function StatusDot({ tone, className }: Props) {
  const colors: Record<StatusTone, string> = {
    ok: "bg-success",
    warn: "bg-warning",
    err: "bg-destructive",
    off: "bg-muted-foreground/40",
    busy: "bg-info animate-pulse",
  };
  return (
    <span className={cn("inline-block size-2 shrink-0 rounded-full", colors[tone], className)} />
  );
}
