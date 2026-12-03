import type { ElementType } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { Tabs, TabsList, TabsTrigger } from "@/components/kit/tabs";

interface SegmentOption<V> {
  value: V;
  label: string;
  count?: number;
  icon?: ElementType;
  disabled?: boolean;
  title?: string;
}
type Props<T extends string | number> = {
  options: SegmentOption<T>[];
  disabled?: boolean;
  size?: "sm" | "default";
  full?: boolean;
  value: T;
  onValueChange?: (value: T) => void;
  className?: string;
};
export default function SegmentedControl<T extends string | number>({
  options,
  disabled,
  size,
  full,
  value: model,
  onValueChange,
  className,
}: Props<T>) {
  return (
    <Tabs
      value={String(model)}
      onValueChange={(v) => {
        const hit = options.find((o) => String(o.value) === v);
        if (hit) onValueChange?.(hit.value);
      }}
      className={cn("max-w-full", className)}
    >
      <TabsList
        activateOnFocus={false}
        className={cn(
          "max-w-full justify-start overflow-x-auto",
          size === "sm" && "group-data-horizontal/tabs:h-7",
          full && "w-full",
        )}
      >
        {options.map((o) => (
          <TabsTrigger
            key={String(o.value)}
            value={String(o.value)}
            disabled={disabled || o.disabled}
            aria-label={o.title}
            title={o.title}
            className={cn(full ? "flex-1" : "flex-none", "px-2.5")}
          >
            {o.icon && <Dynamic is={o.icon} />}
            {o.label}
            {o.count !== undefined && (
              <span className="text-muted-foreground tabular-nums">{o.count}</span>
            )}
          </TabsTrigger>
        ))}
      </TabsList>
    </Tabs>
  );
}
