import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

type Props = {
  title: ReactNode;
  badges?: ReactNode;
  subtitle?: ReactNode;
  mono?: boolean;
  actions?: ReactNode;
  facts?: { k: string; v: ReactNode }[];
};
export default function EntityHeader({ title, badges, subtitle, mono, actions, facts }: Props) {
  return (
    <header data-slot="entity-header" className="flex flex-col gap-4">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="flex flex-wrap items-center gap-2.5 text-2xl font-semibold tracking-tight">
            <span className="truncate">{title}</span>
            {badges}
          </h1>
          {subtitle && (
            <span
              className={cn("text-muted-foreground truncate text-sm", mono && "font-mono text-xs")}
            >
              {subtitle}
            </span>
          )}
        </div>
        {actions && <div className="flex flex-wrap gap-2">{actions}</div>}
      </div>
      {facts && facts.length > 0 && (
        <dl className="flex flex-wrap gap-x-8 gap-y-3">
          {facts.map((f) => (
            <div key={f.k} className="flex min-w-0 flex-col gap-0.5">
              <dt className="text-muted-foreground text-xs">{f.k}</dt>
              <dd className="text-sm font-semibold tabular-nums">{f.v}</dd>
            </div>
          ))}
        </dl>
      )}
    </header>
  );
}
