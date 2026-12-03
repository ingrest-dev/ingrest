import type { MetricsSeries } from "@/api/gen";

export type Point = [number, number];

export const metricRanges = ["1h", "6h", "24h", "7d", "30d"] as const;
export type MetricRange = (typeof metricRanges)[number];

export function pick(series: MetricsSeries[] | undefined, name: string, scale = 1): Point[] {
  const s = series?.find((x) => x.name === name);
  return (s?.points ?? []).map((p) => [p[0] ?? 0, (p[1] ?? 0) * scale]);
}

export function peak(series: MetricsSeries[] | undefined, name: string, scale = 1) {
  const s = series?.find((x) => x.name === name);
  return Math.max(0, ...(s?.points ?? []).map((p) => (p[2] ?? 0) * scale));
}

export function avg(points: Point[]) {
  return points.length ? points.reduce((s, p) => s + p[1], 0) / points.length : 0;
}

export function niceMax(v: number) {
  if (v <= 0) return 1;
  const exp = Math.pow(10, Math.floor(Math.log10(v)));
  for (const m of [1, 2, 2.5, 4, 5, 8, 10]) if (m * exp >= v) return m * exp;
  return 10 * exp;
}

export function round(v: number, digits = 1) {
  if (v >= 100) return Math.round(v).toString();
  if (v >= 10) return (Math.round(v * 10) / 10).toString();
  return (Math.round(v * 10 ** digits) / 10 ** digits).toString();
}

export function mbit(bytesPerSecond: number) {
  return (bytesPerSecond * 8) / 1e6;
}

export function mbytes(bytesPerSecond: number) {
  return bytesPerSecond / 1e6;
}

export function gib(bytes: number) {
  return bytes / 1024 ** 3;
}
