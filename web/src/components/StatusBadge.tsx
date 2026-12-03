import { Badge, type BadgeVariant } from "@/components/kit/badge";
import { cn } from "@/lib/utils";
import StatusDot from "./StatusDot";
import type { StatusTone } from "./status";

const variants: Record<StatusTone, BadgeVariant> = {
  ok: "outline",
  warn: "warning",
  err: "danger",
  off: "outline",
  busy: "outline",
};

type Props = {
  tone: StatusTone;
  children: React.ReactNode;
  detail?: React.ReactNode;
  title?: string;
  className?: string;
};
export default function StatusBadge({ tone, children, detail, title, className }: Props) {
  return (
    <Badge
      variant={variants[tone]}
      data-status={tone}
      title={title}
      className={cn("gap-1.5", className)}
    >
      <StatusDot tone={tone} className="size-1.5" />
      {children}
      {detail ? <span className="font-mono opacity-75">{detail}</span> : null}
    </Badge>
  );
}
