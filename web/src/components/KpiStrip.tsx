import type { ComponentProps } from "react";
import KpiCard from "@/components/KpiCard";
import { cn } from "@/lib/utils";
import { Card } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";

type Props = {
  items?: Omit<ComponentProps<typeof KpiCard>, "dense" | "className">[];
  dense?: boolean;
  pending?: boolean;
  placeholders?: number;
  className?: string;
  "data-preview"?: string;
};

const line = "border-r border-b";

export default function KpiStrip({
  items,
  dense,
  pending,
  placeholders = 4,
  className,
  "data-preview": preview,
}: Props) {
  return (
    <Card
      data-slot="kpi-strip"
      data-preview={preview}
      aria-busy={pending || undefined}
      className="gap-0 overflow-hidden py-0"
    >
      <div
        className={cn(
          "-mr-px -mb-px grid grid-cols-2 sm:grid-cols-[repeat(auto-fit,minmax(160px,1fr))]",
          className,
        )}
      >
        {pending
          ? Array.from({ length: placeholders }, (_, i) => (
              <div key={i} className={cn("relative", line)}>
                <KpiCard
                  label="-"
                  value="-"
                  sub={dense ? undefined : "-"}
                  dense={dense}
                  className="invisible"
                />
                <Skeleton
                  className={cn(
                    "absolute",
                    dense ? "inset-x-3 inset-y-2.5" : "inset-x-5 inset-y-4",
                  )}
                />
              </div>
            ))
          : items?.map((k) => <KpiCard key={k.label} {...k} dense={dense} className={line} />)}
      </div>
    </Card>
  );
}
