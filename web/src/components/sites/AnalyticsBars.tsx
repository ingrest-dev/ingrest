import { useState } from "react";
import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import type { AnalyticsPoint } from "@/api/gen";
import { compact } from "@/components/shield/shield";
import { formatMonthDay, formatMonthDayTime, formatTime } from "@/composables/datetime";

type Props = {
  points: AnalyticsPoint[];
  step: number;
  height?: number;
  className?: string;
};
export default function AnalyticsBars({ points, step, height = 110, className }: Props) {
  const { t } = useTranslation();
  const [hover, setHover] = useState<number | null>(null);
  const parts = [
    {
      key: "ok",
      cls: "bg-primary/85",
    },
    {
      key: "w4",
      cls: "bg-warning",
    },
    {
      key: "e5",
      cls: "bg-destructive",
    },
    {
      key: "shield",
      cls: "bg-input",
    },
  ] as const;
  const bars = (() => {
    const max = Math.max(1, ...points.map((p) => p.requests));
    return points.map((p) => {
      const w4 = Math.max(0, p.s4xx - p.blocked);
      const v = {
        ok: Math.max(0, p.requests - p.s4xx - p.s5xx),
        w4,
        e5: p.s5xx,
        shield: p.blocked,
      };
      return {
        p,
        v,
        h: Object.fromEntries(parts.map((x) => [x.key, `${(v[x.key] / max) * 100}%`])) as Record<
          (typeof parts)[number]["key"],
          string
        >,
      };
    });
  })();
  const label = (at: number | string) =>
    step >= 86400 ? formatMonthDay(at) : formatMonthDayTime(at);
  const ticks = (() => {
    const n = points.length;
    if (!n) return [];
    return [0, Math.floor(n / 2), n - 1].map((i) => {
      const at = points[i]!.t;
      return step >= 86400 || n > 24 ? formatMonthDay(at) : formatTime(at);
    });
  })();
  const tip = (() => {
    if (hover === null) return null;
    const b = bars[hover];
    if (!b) return null;
    return {
      time: label(b.p.t),
      total: b.p.requests,
      rows: parts.map((x) => ({
        key: x.key,
        cls: x.cls,
        value: b.v[x.key],
      })),
      pos: (hover + 0.5) / bars.length,
    };
  })();
  return (
    <div className={cn("flex flex-col gap-1.5", className)}>
      <div
        onPointerLeave={() => {
          setHover(null);
        }}
        className="relative flex items-end gap-0.5"
        style={{ height: `${height}px` }}
      >
        {bars.map((b, i) => (
          <div
            key={b.p.t}
            onPointerEnter={() => {
              setHover(i);
            }}
            className={cn([
              "flex h-full min-w-0 flex-1 flex-col-reverse gap-px rounded-sm",
              hover === i && "bg-muted",
            ])}
          >
            {parts.map((x) => (
              <span
                hidden={!(b.v[x.key] > 0)}
                key={x.key}
                className={cn(["min-h-px rounded-xs", x.cls])}
                style={{ height: b.h[x.key] }}
              />
            ))}
          </div>
        ))}
        {tip && (
          <div
            className="bg-popover text-popover-foreground pointer-events-none absolute top-0 z-10 flex min-w-36 flex-col gap-0.5 rounded-md border px-2.5 py-1.5 text-xs shadow-md"
            style={
              tip.pos > 0.5
                ? { right: `${(1 - tip.pos) * 100 + 1}%` }
                : { left: `${tip.pos * 100 + 1}%` }
            }
          >
            <span className="text-muted-foreground">{tip.time}</span>
            <span className="flex justify-between gap-3 font-medium">
              <span>{t("sites.analytics.requests")}</span>
              <span className="tabular-nums">{compact(tip.total)}</span>
            </span>
            {tip.rows.map((r) => (
              <span key={r.key} className="flex items-center justify-between gap-3">
                <span className="flex items-center gap-1.5">
                  <span className={cn(["size-2 rounded-xs", r.cls])} />
                  {t(`sites.analytics.legend.${r.key}`)}
                </span>
                <span className="tabular-nums">{compact(r.value)}</span>
              </span>
            ))}
          </div>
        )}
      </div>
      <div className="text-muted-foreground/70 flex justify-between text-xs">
        {ticks.map((l, i) => (
          <span key={i}>{l}</span>
        ))}
      </div>
    </div>
  );
}
