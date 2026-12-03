import * as React from "react";

import { cn } from "@/lib/utils";

function SheetBody({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="sheet-body"
      className={cn("flex min-h-0 flex-1 scroll-py-4 flex-col overflow-y-auto", className)}
      {...props}
    />
  );
}

function SheetSection({
  className,
  title,
  description,
  action,
  children,
  ...props
}: Omit<React.ComponentProps<"section">, "title"> & {
  title?: React.ReactNode;
  description?: React.ReactNode;
  action?: React.ReactNode;
}) {
  return (
    <section
      data-slot="sheet-section"
      className={cn("flex flex-col gap-4 border-b px-5 py-5 last:border-b-0", className)}
      {...props}
    >
      {(title || action) && (
        <header className="flex items-start justify-between gap-3">
          <div className="flex min-w-0 flex-col gap-0.5">
            <h3 className="flex items-center gap-2 text-sm font-semibold">{title}</h3>
            {description && <p className="text-muted-foreground text-sm">{description}</p>}
          </div>
          {action && <div className="flex shrink-0 items-center gap-2">{action}</div>}
        </header>
      )}
      {children}
    </section>
  );
}

export { SheetBody, SheetSection };
