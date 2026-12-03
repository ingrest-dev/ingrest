import * as React from "react";
import { cn } from "@/lib/utils";

function CountBadge({
  count,
  max = 99,
  className,
  ...props
}: Omit<React.ComponentProps<"span">, "children"> & { count: number; max?: number }) {
  if (count <= 0) return null;
  return (
    <span
      data-slot="count-badge"
      className={cn(
        "bg-destructive text-destructive-foreground inline-flex h-4.5 min-w-4.5 items-center justify-center rounded-full px-1 text-xs leading-none font-semibold tabular-nums",
        className,
      )}
      {...props}
    >
      {count > max ? `${max}+` : count}
    </span>
  );
}

export { CountBadge };
