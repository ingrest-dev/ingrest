import { cn } from "@/lib/utils";

interface Segment {
  key: string;
  value: number;
  cls: string;
  label: string;
  text?: string;
}
type Props = {
  parts: Segment[];
  legend?: Segment[];
  total?: number;
  className?: string;
};
export default function SegmentBar({ parts, legend, total, className }: Props) {
  const whole = total || parts.reduce((sum, part) => sum + part.value, 0) || 1;
  return (
    <div className={cn("flex min-w-0 flex-col gap-3", className)}>
      <div className="bg-accent flex h-2 gap-0.5 overflow-hidden rounded-full">
        {parts
          .filter((x) => x.value > 0)
          .map((p) => (
            <div
              key={p.key}
              title={p.text ? `${p.label}: ${p.text}` : p.label}
              className={cn("h-full", p.cls)}
              style={{ width: `${(p.value / whole) * 100}%` }}
            />
          ))}
      </div>
      {!!legend?.length && (
        <div className="text-muted-foreground flex flex-wrap gap-x-4 gap-y-2.5 text-xs leading-none">
          {legend.map((p) => (
            <span key={p.key} className="flex items-center gap-1.5">
              <span className={cn("size-2 rounded-full", p.cls)} />
              <span className="[text-box:trim-both_cap_alphabetic]">
                {p.label} {p.text && <span className="text-foreground tabular-nums">{p.text}</span>}
              </span>
            </span>
          ))}
        </div>
      )}
    </div>
  );
}
