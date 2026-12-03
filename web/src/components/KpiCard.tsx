import type { ReactNode } from "react";
import { Toggle } from "@base-ui/react/toggle";
import { cn } from "@/lib/utils";

type Props = {
  label: string;
  value: ReactNode;
  title?: string;
  sub?: string;
  tone?: "default" | "success" | "warning" | "destructive";
  dense?: boolean;
  mark?: string;
  pressed?: boolean;
  onPress?: () => void;
  className?: string;
};

const tones = {
  default: "text-muted-foreground",
  success: "text-success",
  warning: "text-warning-fg",
  destructive: "text-destructive-fg",
};

export default function KpiCard({
  label,
  value,
  title,
  sub,
  tone = "default",
  dense,
  mark,
  pressed,
  onPress,
  className,
}: Props) {
  const plain = typeof value === "string" || typeof value === "number";
  const cls = cn(
    "bg-card flex min-w-0 flex-col text-left",
    dense ? "gap-0.5 px-3 py-2.5" : "gap-1 px-5 py-4",
    onPress &&
      "hover:bg-muted/40 focus-visible:ring-ring/50 data-pressed:item-on outline-none transition-colors focus-visible:ring-3 focus-visible:ring-inset",
    className,
  );
  const content = (
    <>
      <span className="text-muted-foreground flex min-w-0 items-center gap-1.5 text-xs">
        {mark ? <span className={cn("size-2 shrink-0 rounded-xs", mark)} /> : null}
        <span className="truncate">{label}</span>
      </span>
      <span
        title={title ?? (plain ? String(value) : undefined)}
        className={cn(
          "min-w-0 truncate font-semibold tabular-nums",
          !plain && "flex items-center gap-2",
          dense ? "text-sm" : "text-lg",
        )}
      >
        {value}
      </span>
      {sub && <span className={cn("truncate text-xs", tones[tone])}>{sub}</span>}
    </>
  );
  if (onPress)
    return (
      <Toggle pressed={!!pressed} onPressedChange={() => onPress()} className={cls}>
        {content}
      </Toggle>
    );
  return <div className={cls}>{content}</div>;
}
