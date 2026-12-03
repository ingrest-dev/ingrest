import * as React from "react";
import { mergeProps } from "@base-ui/react/merge-props";
import { Popover as PopoverPrimitive } from "@base-ui/react/popover";
import { useRender } from "@base-ui/react/use-render";

import { cn } from "@/lib/utils";

const AnchorContext = React.createContext<{
  anchor: Element | null;
  setAnchor: (element: Element | null) => void;
} | null>(null);

function AnchoredPopover(props: PopoverPrimitive.Root.Props) {
  const [anchor, setAnchor] = React.useState<Element | null>(null);
  return (
    <AnchorContext.Provider value={{ anchor, setAnchor }}>
      <PopoverPrimitive.Root data-slot="popover" {...props} />
    </AnchorContext.Provider>
  );
}

function PopoverAnchor({ render, ref, ...props }: useRender.ComponentProps<"div">) {
  const context = React.useContext(AnchorContext);
  const refs: React.Ref<HTMLDivElement>[] = [];
  if (context) refs.push(context.setAnchor);
  if (ref) refs.push(ref);
  return useRender({
    defaultTagName: "div",
    render,
    ref: refs,
    props: mergeProps<"div">(
      { "data-slot": "popover-anchor" } as React.ComponentProps<"div">,
      props,
    ),
  });
}

function AnchoredPopoverContent({
  className,
  align = "start",
  alignOffset = 0,
  side = "bottom",
  sideOffset = 4,
  ...props
}: PopoverPrimitive.Popup.Props &
  Pick<PopoverPrimitive.Positioner.Props, "align" | "alignOffset" | "side" | "sideOffset">) {
  const context = React.useContext(AnchorContext);
  return (
    <PopoverPrimitive.Portal>
      <PopoverPrimitive.Positioner
        align={align}
        alignOffset={alignOffset}
        side={side}
        sideOffset={sideOffset}
        anchor={context?.anchor ?? undefined}
        className="isolate z-50"
      >
        <PopoverPrimitive.Popup
          data-slot="popover-content"
          className={cn(
            "z-50 flex w-72 origin-(--transform-origin) flex-col gap-4 rounded-lg bg-popover p-2.5 text-sm text-popover-foreground shadow-md ring-1 ring-foreground/10 outline-hidden duration-100 data-open:animate-in data-open:fade-in-0 data-open:zoom-in-95 data-closed:animate-out data-closed:fade-out-0 data-closed:zoom-out-95",
            className,
          )}
          {...props}
        />
      </PopoverPrimitive.Positioner>
    </PopoverPrimitive.Portal>
  );
}

export { AnchoredPopover, AnchoredPopoverContent, PopoverAnchor };
