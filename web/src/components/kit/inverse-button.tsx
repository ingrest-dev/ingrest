import * as React from "react";

import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

const tones = {
  solid: "bg-primary-foreground text-primary hover:bg-primary-foreground/90",
  outline:
    "text-primary-foreground hover:bg-primary-foreground/10 hover:text-primary-foreground border-primary-foreground/30 bg-transparent dark:border-primary-foreground/30 dark:bg-transparent",
  ghost: "hover:bg-primary-foreground/10 hover:text-primary-foreground",
};

function InverseButton({
  tone = "solid",
  className,
  ...props
}: Omit<React.ComponentProps<typeof Button>, "variant"> & { tone?: keyof typeof tones }) {
  return (
    <Button
      variant={tone === "solid" ? "default" : tone}
      data-tone={tone}
      className={cn(tones[tone], className)}
      {...props}
    />
  );
}

export { InverseButton };
