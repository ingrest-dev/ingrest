import type { VariantProps } from "class-variance-authority";

import { buttonVariants } from "@/components/ui/button";
import { RouterLink } from "@/lib/nav";
import { cn } from "@/lib/utils";

function LinkButton({
  className,
  variant,
  size,
  ...props
}: React.ComponentProps<typeof RouterLink> & VariantProps<typeof buttonVariants>) {
  return (
    <RouterLink
      data-slot="button"
      className={cn(buttonVariants({ variant, size }), className)}
      {...props}
    />
  );
}

export { LinkButton };
