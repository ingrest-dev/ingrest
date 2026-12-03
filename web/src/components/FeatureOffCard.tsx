import type { ElementType, ReactNode } from "react";
import ListCard from "@/components/ListCard";

export default function FeatureOffCard({
  title,
  icon: Icon,
  text,
  more,
  children,
}: {
  title: string;
  icon: ElementType;
  text: string;
  more: string;
  children: ReactNode;
}) {
  return (
    <div className="grid gap-6 xl:grid-cols-2">
      <ListCard subgrid title={title}>
        <div className="flex flex-1 flex-col gap-3 p-4">
          <div className="flex gap-3">
            <Icon className="text-muted-foreground mt-0.5 size-4 shrink-0" />
            <div className="flex min-w-0 flex-1 flex-col gap-2 text-sm">
              <p>{text}</p>
              <p className="text-muted-foreground">{more}</p>
            </div>
          </div>
          <div className="mt-auto flex justify-end">{children}</div>
        </div>
      </ListCard>
    </div>
  );
}
