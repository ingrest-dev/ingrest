import { useElementSize } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useRef, useState, Fragment, type PointerEvent } from "react";
import { cn } from "@/lib/utils";
import { formatMonthDay, formatMonthDayTime, formatTime } from "@/composables/datetime";
import { niceMax, type Point } from "./metrics";

export interface ChartSeries {
  label: string;
  points: Point[];
  tone: "primary" | "info";
}
type Props = {
  series: ChartSeries[];
  from: number;
  to: number;
  step: number;
  max?: number;
  threshold?: number;
  thresholdLabel?: string;
  height?: number;
  format: (v: number) => string;
  axis?: boolean;
  onHover?: (ts: number | null) => void;
};
export default function MetricChart({
  series,
  from,
  to,
  step,
  max,
  threshold,
  thresholdLabel,
  height = 120,
  format,
  axis = true,
  onHover,
}: Props) {
  const { t } = useTranslation();
  const box = useRef<HTMLDivElement | null>(null);
  const { width } = useElementSize(box);
  const [hover, setHover] = useState<number | null>(null);
  const left = axis ? 36 : 0;
  const bottom = axis ? 16 : 0;
  const plotW = Math.max(1, width - left);
  const plotH = height - bottom - 4;
  const yMax = (() => {
    if (max) return max;
    const vals = series.flatMap((s) => s.points.map((p) => p[1]));
    return niceMax(Math.max(...vals, (threshold ?? 0) * 1.15, 1));
  })();
  const x = (ts: number) => left + ((ts - from) / Math.max(1, to - from)) * plotW;
  const y = (v: number) => 4 + plotH - (Math.min(v, yMax) / yMax) * plotH;
  function segments(points: Point[]) {
    const out: Point[][] = [];
    let cur: Point[] = [];
    for (const p of points) {
      const prev = cur[cur.length - 1];
      if (prev && p[0] - prev[0] > step * 2.5) {
        out.push(cur);
        cur = [];
      }
      cur.push(p);
    }
    if (cur.length) out.push(cur);
    return out;
  }
  const paths = series.map((s, i) => {
    const segs = segments(s.points);
    const line = segs
      .map((seg) =>
        seg.map((p, j) => `${j ? "L" : "M"}${x(p[0]).toFixed(1)},${y(p[1]).toFixed(1)}`).join(""),
      )
      .join("");
    const area =
      i === 0
        ? segs
            .filter((seg) => seg.length > 1)
            .map(
              (seg) =>
                `M${x(seg[0]![0]).toFixed(1)},${y(0)}` +
                seg.map((p) => `L${x(p[0]).toFixed(1)},${y(p[1]).toFixed(1)}`).join("") +
                `L${x(seg[seg.length - 1]![0]).toFixed(1)},${y(0)}Z`,
            )
            .join("")
        : "";
    return {
      line,
      area,
      tone: s.tone,
      single: segs.filter((seg) => seg.length === 1).map((seg) => seg[0]!),
    };
  });
  const yTicks = [yMax, yMax / 2, 0];
  const xTicks = (() => {
    const span = to - from;
    const n = width < 360 ? 3 : 5;
    return Array.from(
      {
        length: n,
      },
      (_, i) => {
        const ts = from + (span * i) / (n - 1);
        return {
          x: x(ts),
          label:
            i === n - 1
              ? t("metrics.now")
              : span > 2 * 86400
                ? formatMonthDay(ts * 1000)
                : formatTime(ts * 1000),
          anchor: (i === 0 ? "start" : i === n - 1 ? "end" : "middle") as
            | "start"
            | "end"
            | "middle",
        };
      },
    );
  })();
  const tones = {
    primary: "stroke-foreground",
    info: "stroke-info",
  };
  const dots = {
    primary: "fill-foreground",
    info: "fill-info",
  };
  const base = series[0]?.points ?? [];
  function move(e: PointerEvent<HTMLDivElement>) {
    const rect = box.current?.getBoundingClientRect();
    if (!rect || !base.length) return;
    const ts = from + ((e.clientX - rect.left - left) / plotW) * (to - from);
    let best = 0;
    for (let i = 1; i < base.length; i++)
      if (Math.abs(base[i]![0] - ts) < Math.abs(base[best]![0] - ts)) best = i;
    setHover(base[best]![0]);
    onHover?.(base[best]![0]);
  }
  const mark = (() => {
    if (hover === null) return null;
    const ts = hover;
    const rows = series.map((s) => {
      const p = s.points.find((q) => q[0] === ts);
      return {
        label: s.label,
        tone: s.tone,
        value: p ? format(p[1]) : "—",
        y: p ? y(p[1]) : null,
      };
    });
    const px = x(ts);
    return {
      x: px,
      time: formatMonthDayTime(ts * 1000),
      rows,
      right: px > left + plotW / 2,
    };
  })();
  const tip = onHover ? null : mark;
  const thresholdShown = threshold !== undefined && threshold <= yMax;
  return (
    <div
      ref={box}
      onPointerMove={move}
      onPointerLeave={() => {
        setHover(null);
        onHover?.(null);
      }}
      className="relative w-full touch-none select-none"
      style={{ height: `${height}px` }}
    >
      {width ? (
        <svg width={width} height={height} aria-hidden="true" className="block overflow-visible">
          {axis ? (
            <g className="fill-muted-foreground/70 text-xs">
              {yTicks.map((v) => (
                <Fragment key={v}>
                  <line
                    x1={left}
                    x2={width}
                    y1={y(v)}
                    y2={y(v)}
                    strokeWidth="1"
                    strokeDasharray="3 3"
                    className="stroke-border"
                  />
                  <text x={left - 6} y={y(v) + 3} textAnchor="end">
                    {format(v)}
                  </text>
                </Fragment>
              ))}
              {xTicks.map((tk) => (
                <text key={tk.x} x={tk.x} y={height - 2} textAnchor={tk.anchor}>
                  {tk.label}
                </text>
              ))}
            </g>
          ) : null}
          {thresholdShown ? (
            <line
              x1={left}
              x2={width}
              y1={y(threshold)}
              y2={y(threshold)}
              strokeWidth="1.5"
              strokeDasharray="4 4"
              className="stroke-warning"
            />
          ) : null}
          {paths.map((p, i) =>
            p.area ? <path key={i} d={p.area} className="fill-foreground/5" /> : null,
          )}
          {paths.toReversed().map((p, i) => (
            <Fragment key={i}>
              <path
                d={p.line}
                fill="none"
                strokeWidth="1.75"
                strokeLinejoin="round"
                strokeLinecap="round"
                className={cn(tones[p.tone])}
              />
              {p.single.map((pt) => (
                <circle
                  key={pt[0]}
                  cx={x(pt[0])}
                  cy={y(pt[1])}
                  r="2"
                  className={cn(dots[p.tone])}
                />
              ))}
            </Fragment>
          ))}
          {mark ? (
            <g>
              <line
                x1={mark.x}
                x2={mark.x}
                y1={4}
                y2={4 + plotH}
                strokeWidth="1"
                className="stroke-muted-foreground/50"
              />
              {mark.rows.map((r, i) => (
                <Fragment key={i}>
                  {r.y !== null ? (
                    <circle
                      cx={mark.x}
                      cy={r.y}
                      r="3.5"
                      strokeWidth="2"
                      className={cn([dots[r.tone], "stroke-background"])}
                    />
                  ) : null}
                </Fragment>
              ))}
            </g>
          ) : null}
        </svg>
      ) : null}
      {thresholdShown && thresholdLabel && width ? (
        <span
          className={cn([
            "bg-card text-warning-fg pointer-events-none absolute right-0 px-0.5 text-xs",
            y(threshold ?? 0) < 20 ? "translate-y-[20%]" : "-translate-y-[120%]",
          ])}
          style={{ top: `${y(threshold ?? 0)}px` }}
        >
          {thresholdLabel}
        </span>
      ) : null}
      {tip ? (
        <div
          className="bg-popover text-popover-foreground pointer-events-none absolute top-0 z-10 flex min-w-32 flex-col gap-0.5 rounded-md border px-2.5 py-1.5 text-xs shadow-md"
          style={tip.right ? { right: `${width - tip.x + 8}px` } : { left: `${tip.x + 8}px` }}
        >
          <span className="text-muted-foreground">{tip.time}</span>
          {tip.rows.map((r) => (
            <span key={r.label} className="flex items-center justify-between gap-3">
              <span className="flex items-center gap-1.5">
                <span
                  className={cn([
                    "h-0.5 w-2.5 rounded",
                    r.tone === "info" ? "bg-info" : "bg-foreground",
                  ])}
                />
                {r.label}
              </span>
              <span className="font-medium tabular-nums">{r.value}</span>
            </span>
          ))}
        </div>
      ) : null}
    </div>
  );
}
