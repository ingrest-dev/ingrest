import * as React from "react";

import { Badge as StockBadge, badgeVariants } from "@/components/ui/badge";
import { cn } from "@/lib/utils";

type Variant =
  | NonNullable<React.ComponentProps<typeof StockBadge>["variant"]>
  | "warning"
  | "success"
  | "info"
  | "danger"
  | "muted";

const baseline = "items-baseline pt-px [&>svg]:self-center";

const aliases: Partial<Record<Variant, React.ComponentProps<typeof StockBadge>["variant"]>> = {
  danger: "destructive",
  muted: "secondary",
};

function Badge({
  variant,
  className,
  ...props
}: Omit<React.ComponentProps<typeof StockBadge>, "variant"> & { variant?: Variant | null }) {
  if (variant === "warning")
    return (
      <StockBadge
        variant="secondary"
        data-variant="warning"
        className={cn(baseline, "bg-warning-bg text-warning-fg", className)}
        {...props}
      />
    );
  if (variant === "success" || variant === "info")
    return (
      <StockBadge
        variant="secondary"
        data-variant={variant}
        className={cn(
          baseline,
          variant === "success"
            ? "bg-success/10 text-[color-mix(in_oklch,var(--success),black_25%)] dark:bg-success/20 dark:text-success"
            : "bg-info/10 text-[color-mix(in_oklch,var(--info),black_25%)] dark:bg-info/20 dark:text-info",
          className,
        )}
        {...props}
      />
    );
  const mapped = variant
    ? (aliases[variant] ?? (variant as React.ComponentProps<typeof StockBadge>["variant"]))
    : variant;
  return <StockBadge variant={mapped} className={cn(baseline, className)} {...props} />;
}

export { Badge, badgeVariants };
export type { Variant as BadgeVariant };
