import * as React from "react";

import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

function PickerButton({
  className,
  mono,
  ...props
}: Omit<React.ComponentProps<typeof Button>, "variant"> & { mono?: boolean }) {
  return (
    <Button
      type="button"
      variant="outline"
      data-slot="picker-button"
      className={cn("justify-between font-normal", mono && "font-mono", className)}
      {...props}
    />
  );
}

export { PickerButton };
