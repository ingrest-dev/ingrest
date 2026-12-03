import { isValidElement, type ElementType, type ReactElement } from "react";
import { Radio } from "@base-ui/react/radio";
import { RadioGroup } from "@base-ui/react/radio-group";
import { Dynamic } from "@/lib/dynamic";
import ChoiceMark from "@/components/ChoiceMark";
import { cn } from "@/lib/utils";

type GroupProps<V extends string> = Omit<
  RadioGroup.Props,
  "value" | "defaultValue" | "onValueChange"
> & {
  value: V;
  onValueChange?: (value: V) => void;
};

export function ChoiceGroup<V extends string>({
  value,
  onValueChange,
  className,
  ...props
}: GroupProps<V>) {
  return (
    <RadioGroup
      value={value}
      onValueChange={(v) => onValueChange?.(v as V)}
      className={cn("grid gap-2", className)}
      {...props}
    />
  );
}

type Props = {
  value: string;
  label: string;
  sub?: string;
  icon?: ElementType | ReactElement;
  iconClass?: string;
  disabled?: boolean;
  className?: string;
};

export default function ChoiceTile({
  value,
  label,
  sub,
  icon,
  iconClass,
  disabled,
  className,
}: Props) {
  return (
    <Radio.Root
      value={value}
      disabled={disabled}
      nativeButton
      render={(props, state) => (
        <button
          type="button"
          {...props}
          className={cn(
            "bg-background choice focus-visible:ring-ring/50 relative flex flex-col items-start gap-1.5 rounded-lg border p-3 text-left outline-none focus-visible:ring-3 disabled:cursor-not-allowed disabled:opacity-50",
            state.checked && "choice-on",
            className,
          )}
        >
          <ChoiceMark on={state.checked} />
          {isValidElement(icon)
            ? icon
            : icon && <Dynamic is={icon} className={cn("size-4", iconClass)} />}
          <span className="pr-5 text-sm font-medium">{label}</span>
          {sub && <span className="text-muted-foreground text-xs leading-snug">{sub}</span>}
        </button>
      )}
    />
  );
}
