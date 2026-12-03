import { cn } from "@/lib/utils";

type Props = { items: { label: string; cls: string }[] };

export default function ChartLegend({ items }: Props) {
  return (
    <div
      data-slot="chart-legend"
      className="text-muted-foreground flex flex-wrap justify-end gap-3 text-xs"
    >
      {items.map((l) => (
        <span key={l.label} className="flex items-center gap-1.5">
          <span className={cn("size-2 rounded-xs", l.cls)} />
          {l.label}
        </span>
      ))}
    </div>
  );
}
