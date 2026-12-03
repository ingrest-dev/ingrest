import { Button as ButtonPrimitive } from "@base-ui/react/button";

import { cn } from "@/lib/utils";

function RowButton({ className, ...props }: ButtonPrimitive.Props & { className?: string }) {
  return (
    <ButtonPrimitive
      data-slot="row-button"
      className={cn(
        "focus-visible:ring-ring/50 cursor-pointer text-left outline-none focus-visible:ring-3 focus-visible:ring-inset disabled:cursor-default",
        className,
      )}
      {...props}
    />
  );
}

export { RowButton };
