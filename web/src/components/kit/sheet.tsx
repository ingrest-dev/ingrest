import * as React from "react";

import { XIcon } from "lucide-react";
import { Drawer as DrawerPrimitive } from "@base-ui/react/drawer";
import { Button } from "@/components/ui/button";
import { Drawer, DrawerContent } from "@/components/ui/drawer";
import {
  Sheet as StockSheet,
  SheetClose,
  SheetContent as StockSheetContent,
  SheetDescription,
  SheetFooter as StockSheetFooter,
  SheetHeader as StockSheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet";
import { cn } from "@/lib/utils";
import { PhoneOverlay, useOverlayRoot } from "./phone";

const widths = {
  sm: "data-[side=left]:sm:max-w-[560px] data-[side=right]:sm:max-w-[560px]",
  md: "data-[side=left]:sm:max-w-[640px] data-[side=right]:sm:max-w-[640px]",
  lg: "data-[side=left]:sm:max-w-[760px] data-[side=right]:sm:max-w-[760px]",
  xl: "data-[side=left]:sm:max-w-[920px] data-[side=right]:sm:max-w-[920px]",
};

type RootProps = React.ComponentProps<typeof StockSheet>;

function Sheet({ open, defaultOpen, onOpenChange, ...props }: RootProps) {
  const root = useOverlayRoot(open, defaultOpen, onOpenChange);
  return (
    <PhoneOverlay value={root.phone}>
      {root.phone ? (
        <Drawer
          {...(props as React.ComponentProps<typeof Drawer>)}
          open={root.open}
          onOpenChange={root.onOpenChange as React.ComponentProps<typeof Drawer>["onOpenChange"]}
          showSwipeHandle
        />
      ) : (
        <StockSheet {...props} open={root.open} onOpenChange={root.onOpenChange} />
      )}
    </PhoneOverlay>
  );
}

function SheetContent({
  className,
  size = "sm",
  initialFocus,
  showCloseButton = true,
  side: _side,
  children,
  ...props
}: React.ComponentProps<typeof StockSheetContent> & { size?: keyof typeof widths }) {
  const popup = React.useRef<HTMLDivElement>(null);
  const phone = React.useContext(PhoneOverlay);
  const focus = initialFocus ?? ((type: string) => (type === "keyboard" ? true : popup.current));
  if (phone)
    return (
      <DrawerContent
        ref={popup}
        data-slot="sheet-content"
        data-size={size}
        initialFocus={focus}
        className={cn(
          "h-[calc(100dvh-2.5rem)] max-h-none pb-[env(safe-area-inset-bottom,0px)] outline-none",
          className,
        )}
        {...(props as React.ComponentProps<typeof DrawerContent>)}
      >
        {children}
        {showCloseButton && (
          <DrawerPrimitive.Close
            data-slot="sheet-close"
            render={<Button variant="ghost" className="absolute top-6.5 right-3" size="icon-sm" />}
          >
            <XIcon />
            <span className="sr-only">Close</span>
          </DrawerPrimitive.Close>
        )}
      </DrawerContent>
    );
  return (
    <StockSheetContent
      ref={popup}
      data-size={size}
      initialFocus={focus}
      showCloseButton={showCloseButton}
      className={cn(
        widths[size],
        "data-[side=left]:max-sm:w-full data-[side=right]:max-sm:w-full",
        "outline-none",
        className,
      )}
      {...props}
    >
      {children}
    </StockSheetContent>
  );
}

function SheetHeader({ className, ...props }: React.ComponentProps<typeof StockSheetHeader>) {
  return <StockSheetHeader className={cn("pr-12", className)} {...props} />;
}

function SheetFooter({ className, ...props }: React.ComponentProps<typeof StockSheetFooter>) {
  return (
    <StockSheetFooter
      className={cn("flex-row flex-wrap items-center justify-end border-t px-5", className)}
      {...props}
    />
  );
}

export {
  Sheet,
  SheetClose,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
};
