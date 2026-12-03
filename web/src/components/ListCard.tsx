import type { ElementType, ReactNode } from "react";
import { Card } from "@/components/ui/card";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";

type Props = {
  title?: ReactNode;
  description?: ReactNode;
  icon?: ElementType;
  subgrid?: boolean;
  className?: string;
  action?: ReactNode;
  children?: ReactNode;
  "data-preview"?: string;
};

export default function ListCard({
  title,
  description,
  icon,
  subgrid,
  className,
  action,
  children,
  "data-preview": preview,
}: Props) {
  const card = (
    <Card
      data-preview={title ? undefined : preview}
      className={cn("gap-0 overflow-hidden py-0", className)}
    >
      {children}
    </Card>
  );
  if (!title) return card;
  return (
    <section
      data-preview={preview}
      className={cn(
        "min-w-0 gap-2",
        subgrid ? "row-span-2 grid grid-rows-subgrid" : "flex flex-col",
      )}
    >
      <header
        className={cn(
          "flex min-h-6 flex-wrap justify-between gap-x-4 gap-y-2 px-1",
          subgrid || icon ? "items-start" : "items-end",
        )}
      >
        <div className="flex min-w-0 flex-[1_1_14rem] gap-3">
          {icon && (
            <span className="bg-muted/50 flex size-9 shrink-0 items-center justify-center rounded-lg border">
              <Dynamic is={icon} className="size-4" />
            </span>
          )}
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            <h3 className="flex min-w-0 flex-wrap items-center gap-2 text-sm leading-5 font-semibold">
              {title}
            </h3>
            {description && (
              <p className="text-muted-foreground max-w-[72ch] text-sm text-pretty">
                {description}
              </p>
            )}
          </div>
        </div>
        {action && (
          <div className="flex max-w-full min-w-0 shrink-0 flex-wrap items-center gap-2">
            {action}
          </div>
        )}
      </header>
      {card}
    </section>
  );
}
