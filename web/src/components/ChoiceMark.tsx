import { Check } from "lucide-react";
import { cn } from "@/lib/utils";

type Props = {
  on: boolean;
  className?: string;
};

export default function ChoiceMark({ on, className }: Props) {
  return (
    <span
      aria-hidden="true"
      className={cn(
        "pointer-events-none absolute top-2.5 right-2.5 flex size-4 items-center justify-center rounded-full border transition-colors",
        on ? "border-foreground bg-foreground text-background" : "border-foreground/20",
        className,
      )}
    >
      {on && <Check strokeWidth={3.5} className="size-2.5" />}
    </span>
  );
}
