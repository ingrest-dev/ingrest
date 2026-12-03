import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

type Fact = { k: string; v: ReactNode; title?: string; mono?: boolean };

export default function FactGrid({ items, columns = 4 }: { items: Fact[]; columns?: 4 | 5 }) {
  return (
    <dl
      data-slot="fact-grid"
      className={cn(
        "grid shrink-0 gap-x-6 gap-y-3 border-b px-5 py-3",
        columns === 5 ? "grid-cols-3 sm:grid-cols-5" : "grid-cols-2 sm:grid-cols-4",
      )}
    >
      {items.map((f) => (
        <div key={f.k} className="flex min-w-0 flex-col gap-0.5">
          <dt className="text-muted-foreground truncate text-xs">{f.k}</dt>
          <dd
            title={
              f.title ??
              (typeof f.v === "string" || typeof f.v === "number" ? String(f.v) : undefined)
            }
            className={cn("truncate text-sm tabular-nums", f.mono && "font-mono text-xs leading-5")}
          >
            {f.v}
          </dd>
        </div>
      ))}
    </dl>
  );
}
