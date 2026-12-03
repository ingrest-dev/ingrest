import type { HTMLAttributes, ReactNode } from "react";
import { useHeld } from "@/composables/navigation";
import { cn } from "@/lib/utils";

type Props<T extends string | number> = Omit<HTMLAttributes<HTMLDivElement>, "children"> & {
  value: T;
  children?: (props: { value: T }) => ReactNode;
};

export default function Held<T extends string | number>({
  value,
  children,
  className,
  style,
  ...rest
}: Props<T>) {
  const { shown, pending, dim } = useHeld(value);
  const panes = pending === undefined ? [shown] : [shown, pending];
  return panes.map((v) => (
    <div
      key={v}
      {...rest}
      style={v === shown ? style : { ...style, display: "none" }}
      inert={v !== shown || undefined}
      className={cn(
        "transition-opacity duration-200",
        dim && v === shown && "opacity-60",
        className,
      )}
    >
      {children?.({ value: v })}
    </div>
  ));
}
