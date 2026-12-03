import { Button as ButtonPrimitive } from "@base-ui/react/button";

import { RouterLink } from "@/lib/nav";
import { cn } from "@/lib/utils";

function textButtonClass(muted: boolean, className?: string) {
  return cn(
    "inline-flex items-baseline gap-1 rounded-sm text-left underline-offset-4 outline-none hover:underline focus-visible:ring-3 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-50 [font-size:inherit] [font-weight:inherit] [&_svg]:pointer-events-none [&_svg]:shrink-0 [&>svg]:self-center [&_svg:not([class*='size-'])]:size-3.5",
    muted ? "text-muted-foreground hover:text-foreground" : "text-primary",
    className,
  );
}

function TextButton({
  className,
  muted = false,
  ...props
}: ButtonPrimitive.Props & { muted?: boolean; className?: string }) {
  return (
    <ButtonPrimitive
      data-slot="text-button"
      className={textButtonClass(muted, className)}
      {...props}
    />
  );
}

function TextLink({
  className,
  muted = false,
  ...props
}: React.ComponentProps<typeof RouterLink> & { muted?: boolean }) {
  return (
    <RouterLink data-slot="text-link" className={textButtonClass(muted, className)} {...props} />
  );
}

export { TextButton, TextLink };
