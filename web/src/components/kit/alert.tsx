import * as React from "react";
import { CircleAlert } from "lucide-react";

import {
  Alert as StockAlert,
  AlertAction as StockAlertAction,
  AlertDescription,
  AlertTitle,
} from "@/components/ui/alert";
import { cn } from "@/lib/utils";

const layout =
  "@container/alert not-has-data-[slot=alert-title]:*:[svg]:row-span-1 has-data-[slot=alert-action]:pr-2 has-data-[slot=alert-action]:gap-x-2 has-data-[slot=alert-action]:grid-cols-[minmax(0,1fr)_auto] has-[>svg]:has-data-[slot=alert-action]:grid-cols-[auto_minmax(0,1fr)_auto] has-data-[slot=alert-action]:*:data-[slot=alert-title]:col-[-3/-2] has-data-[slot=alert-action]:*:data-[slot=alert-description]:col-[-3/-2] not-has-data-[slot=alert-title]:has-data-[slot=alert-action]:*:@md/alert:self-baseline";

function Alert({
  variant,
  className,
  ...props
}: Omit<React.ComponentProps<typeof StockAlert>, "variant"> & {
  variant?: "default" | "destructive" | "warning" | null;
}) {
  if (variant !== "warning")
    return <StockAlert variant={variant} className={cn(layout, className)} {...props} />;
  return (
    <StockAlert
      data-variant="warning"
      className={cn(
        layout,
        "text-warning-fg *:data-[slot=alert-description]:text-warning-fg/90",
        className,
      )}
      {...props}
    />
  );
}

function AlertAction({ className, ...props }: React.ComponentProps<typeof StockAlertAction>) {
  return (
    <StockAlertAction
      className={cn(
        "static col-[-2/-1] row-start-1 row-end-[span_2] flex flex-wrap items-center justify-end gap-2 self-center @max-md/alert:col-[1/-1] @max-md/alert:row-start-3 @max-md/alert:row-end-auto group-not-has-data-[slot=alert-title]/alert:row-end-auto group-not-has-data-[slot=alert-title]/alert:@max-md/alert:row-start-2 @max-md/alert:mt-1.5 @max-md/alert:justify-start @max-md/alert:self-start group-has-[>svg]/alert:@max-md/alert:col-[2/-1]",
        className,
      )}
      {...props}
    />
  );
}

function ErrorAlert({
  children,
  ...props
}: Omit<React.ComponentProps<typeof StockAlert>, "variant">) {
  return (
    <Alert variant="destructive" {...props}>
      <CircleAlert />
      <AlertDescription className="wrap-anywhere whitespace-pre-wrap">{children}</AlertDescription>
    </Alert>
  );
}

export { Alert, AlertAction, AlertDescription, AlertTitle, ErrorAlert };
