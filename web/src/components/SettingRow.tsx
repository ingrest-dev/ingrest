import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

type Props = {
  label?: ReactNode;
  hint?: ReactNode;
  htmlFor?: string;
  mono?: boolean;
  error?: string;
  note?: string;
  className?: string;
  children?: ReactNode;
  below?: ReactNode;
};

export default function SettingRow({
  label,
  hint,
  htmlFor,
  mono,
  error,
  note,
  className,
  children,
  below,
}: Props) {
  const labelClass = cn("text-sm font-medium", mono && "font-mono font-normal");
  return (
    <div data-slot="setting-row" className={cn("flex flex-col gap-2 px-4 py-3.5", className)}>
      <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
        <div className="flex min-w-0 flex-[1_1_220px] flex-col gap-0.5">
          {htmlFor ? (
            <label htmlFor={htmlFor} className={labelClass}>
              {label}
            </label>
          ) : (
            <span className={labelClass}>{label}</span>
          )}
          {hint && <span className="text-muted-foreground text-sm text-pretty">{hint}</span>}
        </div>
        {children}
      </div>
      {note && <p className="text-warning-fg text-sm">{note}</p>}
      {error && <p className="text-destructive-fg text-sm">{error}</p>}
      {below}
    </div>
  );
}
