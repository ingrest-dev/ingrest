type Props = {
  values: number[];
  width?: number;
  height?: number;
};
export default function SparkBars({ values, width = 64, height = 20 }: Props) {
  const bars = (() => {
    const max = Math.max(0, ...values);
    const slot = width / Math.max(1, values.length);
    return values.map((v, i) => {
      const h = max > 0 && v > 0 ? Math.max(1.5, (v / max) * height) : 0;
      return {
        x: i * slot + slot * 0.2,
        w: slot * 0.6,
        y: height - h,
        h,
      };
    });
  })();
  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      aria-hidden="true"
      className="block shrink-0"
    >
      {bars.map((b, i) => (
        <rect
          key={i}
          x={b.x}
          y={b.y}
          width={b.w}
          height={b.h}
          rx="0.5"
          className="fill-muted-foreground/60"
        />
      ))}
    </svg>
  );
}
