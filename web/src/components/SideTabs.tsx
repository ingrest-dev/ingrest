import { Fragment, useEffect, useRef, type ElementType, type ReactNode } from "react";
import { Tabs as TabsPrimitive } from "@base-ui/react/tabs";
import { Dynamic } from "@/lib/dynamic";
import { Tabs } from "@/components/kit/tabs";

interface SideTab<V extends string = string> {
  value: V;
  label: string;
  icon: ElementType;
  group?: string;
}
type Props<T extends string> = {
  items: SideTab<T>[];
  value: T;
  onValueChange?: (value: T) => void;
  mark?: (props: { value: T }) => ReactNode;
  children?: ReactNode;
};
export default function SideTabs<T extends string>({
  items,
  value: model,
  onValueChange,
  mark,
  children,
}: Props<T>) {
  const list = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const el = list.current;
    const tab = el?.querySelector<HTMLElement>(`[data-value="${CSS.escape(model)}"]`);
    if (!el || !tab || el.scrollWidth <= el.clientWidth) return;
    const left = tab.getBoundingClientRect().left - el.getBoundingClientRect().left + el.scrollLeft;
    el.scrollLeft = left - (el.clientWidth - tab.offsetWidth) / 2;
  }, [model]);
  return (
    <Tabs
      value={model}
      onValueChange={(v) => onValueChange?.(v as T)}
      orientation="vertical"
      className="grid grid-cols-[minmax(0,1fr)] gap-6 md:grid-cols-[200px_minmax(0,1fr)] md:gap-8 md:[&>[data-slot=tabs-content]]:col-start-2 md:[&>[data-slot=tabs-content]]:row-start-1"
    >
      <TabsPrimitive.List
        ref={list}
        activateOnFocus
        data-slot="side-tabs"
        className="-m-1 flex scroll-p-1 gap-1 overflow-x-auto p-1 scrollbar-none md:sticky md:top-19 md:max-h-[calc(100svh-5.5rem)] md:flex-col md:self-start md:overflow-y-auto"
      >
        {items.map((x, i) => (
          <Fragment key={x.value}>
            {x.group && x.group !== items[i - 1]?.group ? (
              <span
                data-slot="side-tabs-group"
                className="text-muted-foreground hidden px-2.5 pb-1 text-xs font-medium md:block md:not-first:pt-4"
              >
                {x.group}
              </span>
            ) : null}
            <TabsPrimitive.Tab
              value={x.value}
              data-value={x.value}
              className="text-muted-foreground hover:bg-muted/60 hover:text-foreground data-active:bg-muted data-active:text-foreground flex shrink-0 items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left text-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50 data-active:font-medium"
            >
              <Dynamic is={x.icon} className="size-4 shrink-0" />
              <span className="flex-1">{x.label}</span>
              {mark?.({ value: x.value })}
            </TabsPrimitive.Tab>
          </Fragment>
        ))}
      </TabsPrimitive.List>
      {children}
    </Tabs>
  );
}
