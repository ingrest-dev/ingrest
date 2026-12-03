import * as React from "react";
import { XIcon } from "lucide-react";
import { Drawer as DrawerPrimitive } from "@base-ui/react/drawer";
import { Button } from "@/components/ui/button";
import {
  Dialog as StockDialog,
  DialogClose,
  DialogContent as StockDialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Drawer, DrawerContent } from "@/components/ui/drawer";
import { cn } from "@/lib/utils";
import { PhoneOverlay, useOverlayRoot } from "./phone";

const DrawerOpen = React.createContext(false);

function useClosingHold(children: React.ReactNode) {
  const open = React.useContext(DrawerOpen);
  const [held, setHeld] = React.useState(children);
  if (open && held !== children) setHeld(children);
  return open ? children : held;
}

function Dialog({
  open,
  defaultOpen,
  onOpenChange,
  ...props
}: React.ComponentProps<typeof StockDialog>) {
  const root = useOverlayRoot(open, defaultOpen, onOpenChange);
  return (
    <PhoneOverlay value={root.phone}>
      {root.phone ? (
        <DrawerOpen value={!!root.open}>
          <Drawer
            {...(props as React.ComponentProps<typeof Drawer>)}
            open={root.open}
            onOpenChange={root.onOpenChange as React.ComponentProps<typeof Drawer>["onOpenChange"]}
            showSwipeHandle
          />
        </DrawerOpen>
      ) : (
        <StockDialog {...props} open={root.open} onOpenChange={root.onOpenChange} />
      )}
    </PhoneOverlay>
  );
}

function DialogContent({
  className,
  children,
  showCloseButton = true,
  top = false,
  ...props
}: React.ComponentProps<typeof StockDialogContent> & { top?: boolean }) {
  const phone = React.useContext(PhoneOverlay);
  const shown = useClosingHold(children);
  const layer = top ? "top" : undefined;
  if (!phone) {
    const parts = React.Children.toArray(children);
    const head = parts[0];
    const foot = parts.at(-1);
    const split =
      parts.length > 1 &&
      React.isValidElement(head) &&
      head.type === DialogHeader &&
      React.isValidElement(foot) &&
      foot.type === DialogFooter;
    return (
      <StockDialogContent
        data-layer={layer}
        className={cn(
          "max-h-[calc(100dvh-2rem)] scroll-py-4 overflow-y-auto",
          split && "flex flex-col",
          top && "z-[60]",
          className,
        )}
        showCloseButton={showCloseButton}
        {...props}
      >
        {split ? (
          <>
            {head}
            {parts.length > 2 && (
              <div
                data-slot="dialog-body"
                className="-mx-4 -my-1 flex min-h-0 scroll-py-4 flex-col gap-4 overflow-y-auto px-4 py-1 *:shrink-0"
              >
                {parts.slice(1, -1)}
              </div>
            )}
            {foot}
          </>
        ) : (
          parts
        )}
      </StockDialogContent>
    );
  }
  return (
    <DrawerContent
      data-slot="dialog-content"
      data-layer={layer}
      {...(props as React.ComponentProps<typeof DrawerContent>)}
    >
      <div
        className={cn(
          "grid min-h-0 scroll-py-4 gap-4 overflow-y-auto p-4 pb-[calc(1rem+env(safe-area-inset-bottom,0px))]",
          className,
          "w-full max-w-none",
        )}
      >
        {shown}
      </div>
      {showCloseButton && (
        <DrawerPrimitive.Close
          data-slot="dialog-close"
          render={<Button variant="ghost" className="absolute top-4 right-2" size="icon-sm" />}
        >
          <XIcon />
          <span className="sr-only">Close</span>
        </DrawerPrimitive.Close>
      )}
    </DrawerContent>
  );
}

export {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
};
