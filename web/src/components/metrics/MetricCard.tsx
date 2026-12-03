import { useState } from "react";
import { cn } from "@/lib/utils";
import { formatRelative } from "@/composables/datetime";
import { Card } from "@/components/ui/card";
import MetricChart, { type ChartSeries } from "./MetricChart";

type MetricStat = { label: string; value: string; warn?: boolean };

type Props = {
  title: string;
  value: string;
  unit?: string;
  series: ChartSeries[];
  from: number;
  to: number;
  step: number;
  max?: number;
  threshold?: number;
  thresholdLabel?: string;
  format: (v: number) => string;
  stats: MetricStat[];
  live?: (number | undefined)[];
  total?: boolean;
  loading?: boolean;
};
export default function MetricCard({
  title,
  value,
  unit,
  series,
  from,
  to,
  step,
  max,
  threshold,
  thresholdLabel,
  format,
  stats,
  live,
  total,
  loading,
}: Props) {
  const [at, setAt] = useState<number | null>(null);
  const values = series.map((s, i) =>
    at === null
      ? (live?.[i] ?? s.points[s.points.length - 1]?.[1])
      : s.points.find((p) => p[0] === at)?.[1],
  );
  const shown = (() => {
    if (at === null) return value;
    const v = total ? values.reduce<number>((a, b) => a + (b ?? 0), 0) : values[0];
    return v === undefined ? "—" : format(v);
  })();
  return (
    <Card data-slot="metric-card" className="min-w-0 gap-0 py-0">
      <div className="flex items-start justify-between gap-4 px-4 pt-4">
        <div className="flex min-w-0 flex-col gap-1.5">
          <span className="text-sm font-medium">{title}</span>
          <span className="flex items-baseline gap-1.5">
            <span
              data-slot="metric-value"
              className="text-2xl leading-none font-semibold tracking-tight tabular-nums"
            >
              {shown}
            </span>
            {unit ? <span className="text-muted-foreground text-xs">{unit}</span> : null}
          </span>
        </div>
        <div className="flex min-w-0 flex-col items-end gap-1 pt-0.5 text-xs">
          <span data-slot="metric-when" className="text-muted-foreground h-4 tabular-nums">
            {at === null ? "" : formatRelative(new Date(at * 1000).toISOString())}
          </span>
          <div className="flex flex-wrap justify-end gap-x-3 gap-y-1">
            {series.map((s, i) => (
              <span
                key={s.label}
                data-slot="metric-legend"
                className="flex items-center gap-1.5 whitespace-nowrap"
              >
                <span
                  className={cn([
                    "h-0.5 w-2.5 rounded",
                    s.tone === "info" ? "bg-info" : "bg-foreground",
                  ])}
                />
                <span className="text-muted-foreground">{s.label}</span>
                <span className="min-w-7 text-right font-medium tabular-nums">
                  {values[i] === undefined ? "—" : format(values[i])}
                </span>
              </span>
            ))}
          </div>
        </div>
      </div>
      <div className="mx-4 mt-3">
        {loading ? (
          <div className="bg-muted/50 h-[148px] animate-pulse rounded-md" />
        ) : (
          <MetricChart
            series={series}
            from={from}
            to={to}
            step={step}
            max={max}
            threshold={threshold}
            thresholdLabel={thresholdLabel}
            height={148}
            format={format}
            onHover={setAt}
          />
        )}
      </div>
      <dl className="mt-3.5 grid grid-cols-3 divide-x border-t">
        {stats.map((s) => (
          <div key={s.label} className="flex min-w-0 flex-col gap-0.5 px-4 py-2.5">
            <dt className="text-muted-foreground truncate text-xs">{s.label}</dt>
            <dd
              className={cn([
                "truncate text-sm font-medium tabular-nums",
                s.warn && "text-warning-fg",
              ])}
            >
              {s.value}
            </dd>
          </div>
        ))}
      </dl>
    </Card>
  );
}
