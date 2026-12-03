import * as React from "react";
import { Tabs as TabsPrimitive } from "@base-ui/react/tabs";

import {
  Tabs as StockTabs,
  TabsContent as StockTabsContent,
  TabsList as StockTabsList,
  TabsTrigger,
} from "@/components/ui/tabs";
import { cn } from "@/lib/utils";
import { useHeld, type Held } from "@/composables/navigation";

const HeldTabs = React.createContext<Held<string | undefined> | null>(null);

function Tabs({
  className,
  value,
  defaultValue,
  onValueChange,
  hold = true,
  ...props
}: Omit<React.ComponentProps<typeof StockTabs>, "value" | "defaultValue" | "onValueChange"> & {
  value?: string;
  defaultValue?: string;
  onValueChange?: (value: string, eventDetails: TabsPrimitive.Root.ChangeEventDetails) => void;
  hold?: boolean;
}) {
  const [own, setOwn] = React.useState(defaultValue);
  const active = value ?? own;
  const held = useHeld(hold ? active : undefined);
  const Root = props.orientation === "vertical" ? TabsPrimitive.Root : StockTabs;

  return (
    <HeldTabs.Provider value={hold ? held : null}>
      <Root
        value={active ?? null}
        className={cn("max-w-full min-w-0", className)}
        onValueChange={(next: string, details) => {
          if (value === undefined) setOwn(next);
          onValueChange?.(next, details);
        }}
        {...props}
      />
    </HeldTabs.Provider>
  );
}

function TabsList({
  activateOnFocus = true,
  variant,
  className,
  ...props
}: React.ComponentProps<typeof StockTabsList>) {
  return (
    <StockTabsList
      activateOnFocus={activateOnFocus}
      variant={variant}
      className={cn(
        "max-w-full scroll-px-1 overflow-x-auto overflow-y-hidden [scrollbar-width:none]",
        variant === "line" &&
          "[--tabs-bleed:--spacing(1)] -ml-(--tabs-bleed) w-[calc(100%+var(--tabs-bleed))] max-w-none justify-start gap-4 group-data-horizontal/tabs:h-auto overflow-x-auto overflow-y-hidden px-(--tabs-bleed) pb-1 *:data-[slot=tabs-trigger]:flex-none *:data-[slot=tabs-trigger]:border-x-0 *:data-[slot=tabs-trigger]:px-0 *:data-[slot=tabs-trigger]:h-full bg-[linear-gradient(var(--border),var(--border))] bg-[length:calc(100%-var(--tabs-bleed))_1px] bg-right-bottom bg-no-repeat [scrollbar-width:none]",
        className,
      )}
      {...props}
    />
  );
}

function TabsContent({
  className,
  value,
  keepMounted,
  style,
  ...props
}: Omit<React.ComponentProps<typeof StockTabsContent>, "className" | "style"> & {
  className?: string;
  style?: React.CSSProperties;
}) {
  const held = React.useContext(HeldTabs);
  const shown = !held || held.shown === value;
  const live = shown || held?.pending === value;
  if (!live) return null;
  return (
    <StockTabsContent
      value={value}
      keepMounted={held ? true : keepMounted}
      {...(held && { hidden: !shown, inert: !shown })}
      style={shown ? style : { ...style, display: "none" }}
      className={cn("[&[inert]]:hidden", shown && held?.dim && "opacity-60", className)}
      {...props}
    />
  );
}

export { Tabs, TabsContent, TabsList, TabsTrigger };
