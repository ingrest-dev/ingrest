import { Fragment, use, useEffect, useRef, type ElementType, type ReactNode } from "react";
import { PencilLine } from "lucide-react";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { RowButton } from "@/components/kit/row-button";
import { EntityColumnContext } from "@/components/EntityLayout";

export interface SectionNavItem<K extends string = string> {
  key: K;
  icon: ElementType;
  label: string;
  count?: number;
  group?: boolean;
  heading?: string;
  hint?: string;
  disabled?: boolean;
  title?: string;
}
type Props<K extends string> = {
  label: string;
  items: SectionNavItem<K>[];
  value: K;
  onSelect: (key: K) => void;
  mark?: (key: K) => ReactNode;
  className?: string;
};
export function SectionMark({
  kind,
}: {
  kind?: "error" | "dirty" | "drift" | "ok" | "off" | false;
}) {
  if (kind === "error") return <span className="bg-destructive size-1.5 rounded-full" />;
  if (kind === "dirty") return <span className="bg-warning size-1.5 rounded-full" />;
  if (kind === "ok") return <span className="bg-success size-1.5 rounded-full" />;
  if (kind === "off") return <span className="bg-muted-foreground/40 size-1.5 rounded-full" />;
  if (kind === "drift") return <PencilLine className="text-muted-foreground size-3.5 shrink-0" />;
  return null;
}

export default function SectionNav<K extends string>({
  label,
  items,
  value,
  onSelect,
  mark,
  className,
}: Props<K>) {
  const column = use(EntityColumnContext);
  const ref = useRef<HTMLElement>(null);
  useEffect(() => {
    const nav = ref.current;
    const active = nav?.querySelector<HTMLElement>(`[data-key="${value}"]`);
    if (!nav || !active || nav.scrollWidth <= nav.clientWidth) return;
    nav.scrollTo({ left: active.offsetLeft - nav.clientWidth / 2 + active.offsetWidth / 2 });
  }, [value]);
  return (
    <nav
      ref={ref}
      aria-label={label}
      className={cn(
        "scrollbar-none max-md:scroll-fade-x relative -mx-1 flex gap-1 overflow-x-auto px-1 md:flex-col",
        !column && "md:sticky md:top-20 md:self-start",
        className,
      )}
    >
      {items.map((s, i) => (
        <Fragment key={s.key}>
          {(s.group || s.heading) && i > 0 && (
            <span
              aria-hidden
              className={cn(
                "bg-border mx-1 w-px shrink-0 md:mx-2.5 md:my-2 md:h-px md:w-auto",
                s.heading && "md:hidden",
              )}
            />
          )}
          {s.heading && (
            <span
              className={cn(
                "text-muted-foreground hidden px-2.5 pb-1 text-xs font-medium md:block",
                i > 0 && "md:pt-3",
              )}
            >
              {s.heading}
            </span>
          )}
          <RowButton
            data-key={s.key}
            aria-current={value === s.key ? "page" : undefined}
            disabled={s.disabled}
            title={s.title}
            onClick={() => {
              onSelect(s.key);
            }}
            className={cn([
              "flex shrink-0 items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left text-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50 disabled:opacity-50",
              value === s.key
                ? "bg-muted font-medium"
                : "text-muted-foreground hover:bg-muted/60 hover:text-foreground",
            ])}
          >
            <Dynamic is={s.icon} className="size-4 shrink-0" />
            <span className="flex min-w-0 flex-1 items-baseline gap-1.5">
              <span className="truncate">{s.label}</span>
              {s.hint && (
                <span className="text-muted-foreground truncate font-mono text-xs font-normal max-md:hidden">
                  {s.hint}
                </span>
              )}
            </span>
            {s.count !== undefined && s.count > 0 && (
              <span className="text-muted-foreground text-xs tabular-nums">{s.count}</span>
            )}
            {mark?.(s.key)}
          </RowButton>
        </Fragment>
      ))}
    </nav>
  );
}
