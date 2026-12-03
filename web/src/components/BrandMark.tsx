type Props = {
  size?: number;
};
export default function BrandMark({ size = 20 }: Props) {
  const box = (() => {
    const t = 48 / (size <= 16 ? 0.75 : 0.7);
    return {
      t,
      p: (48 - t) / 2,
    };
  })();
  return (
    <svg
      width={size}
      height={size}
      viewBox={`${box.p} ${box.p} ${box.t} ${box.t}`}
      aria-hidden="true"
      className="shrink-0"
    >
      <rect
        x={box.p}
        y={box.p}
        width={box.t}
        height={box.t}
        rx={box.t / 4}
        className="fill-primary"
      />
      <g fill="none" strokeWidth="2.6" className="stroke-primary-foreground">
        <rect x="4" y="4" width="40" height="40" rx="8" />
        <rect x="11.02" y="11.02" width="31" height="31" rx="6.2" />
        <rect x="17.26" y="17.26" width="23" height="23" rx="4.6" />
        <rect x="22.72" y="22.72" width="16" height="16" rx="3.2" />
      </g>
      <rect x="27.4" y="27.4" width="10" height="10" rx="2.2" className="fill-primary-foreground" />
    </svg>
  );
}
