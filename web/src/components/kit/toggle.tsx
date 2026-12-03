import * as React from "react";

import { Toggle as StockToggle, toggleVariants } from "@/components/ui/toggle";
import { cn } from "@/lib/utils";

const iconSizes = {
  icon: "size-8 min-w-0 px-0",
  "icon-sm":
    "size-7 min-w-0 px-0 rounded-[min(var(--radius-md),12px)] [&_svg:not([class*='size-'])]:size-3.5",
  "icon-xs":
    "size-6 min-w-0 px-0 rounded-[min(var(--radius-md),10px)] [&_svg:not([class*='size-'])]:size-3",
};

type StockSize = NonNullable<React.ComponentProps<typeof StockToggle>["size"]>;

function Toggle({
  size,
  className,
  ...props
}: Omit<React.ComponentProps<typeof StockToggle>, "size"> & {
  size?: StockSize | keyof typeof iconSizes;
}) {
  if (size && size in iconSizes)
    return (
      <StockToggle
        className={cn(iconSizes[size as keyof typeof iconSizes], className)}
        {...props}
      />
    );
  return <StockToggle size={size as StockSize | undefined} className={className} {...props} />;
}

export { Toggle, toggleVariants };
