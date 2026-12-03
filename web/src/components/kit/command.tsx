import * as React from "react";
import { Autocomplete } from "@base-ui/react/autocomplete";
import { SearchIcon } from "lucide-react";

import { cn } from "@/lib/utils";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";

function useCommandFilter(search: string) {
  const filter = Autocomplete.useFilter();
  const tokens = search.trim().split(/\s+/).filter(Boolean);
  return (text: string) => tokens.every((token) => filter.contains(text, token));
}

interface CommandContextValue {
  search: string;
  setSearch: (value: string) => void;
  setBound: (value: string | undefined) => void;
  listener: React.RefObject<((value: string) => void) | undefined>;
  matches: (text: string) => boolean;
}

const CommandContext = React.createContext<CommandContextValue | null>(null);

function useCommand() {
  const context = React.useContext(CommandContext);
  if (!context) throw new Error("Command parts must be inside <Command>");
  return context;
}

function Command({ className, ...props }: React.ComponentProps<"div">) {
  const [own, setOwn] = React.useState("");
  const [bound, setBound] = React.useState<string | undefined>(undefined);
  const listener = React.useRef<((value: string) => void) | undefined>(undefined);
  const search = bound ?? own;
  const matches = useCommandFilter(search);

  const setSearch = React.useCallback((next: string) => {
    setOwn(next);
    listener.current?.(next);
  }, []);

  return (
    <CommandContext.Provider value={{ search, setSearch, setBound, listener, matches }}>
      <Autocomplete.Root
        inline
        open
        autoHighlight="always"
        keepHighlight
        value={search}
        onValueChange={(next, details) => {
          setSearch(details.reason === "item-press" ? "" : next);
        }}
      >
        <div
          data-slot="command"
          className={cn(
            "bg-popover text-popover-foreground flex h-full w-full flex-col overflow-hidden rounded-md",
            className,
          )}
          {...props}
        />
      </Autocomplete.Root>
    </CommandContext.Provider>
  );
}

function CommandDialog({
  title = "Command Palette",
  description = "Search for a command to run...",
  children,
  ...props
}: Omit<React.ComponentProps<typeof Dialog>, "children"> & {
  children?: React.ReactNode;
  title?: string;
  description?: string;
}) {
  return (
    <Dialog {...props}>
      <DialogContent
        showCloseButton={false}
        className="top-[12vh] translate-y-0 gap-0 overflow-hidden rounded-xl p-0 sm:max-w-[640px] **:data-[slot=command-group]:px-2 **:data-[slot=command-group]:py-1 **:data-[slot=command-input]:h-12 **:data-[slot=command-input-wrapper]:h-12 **:data-[slot=command-input-wrapper]:gap-3 **:data-[slot=command-input-wrapper]:px-4 **:data-[slot=command-list]:max-h-[min(420px,60vh)]"
      >
        <DialogHeader className="sr-only">
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <Command>{children}</Command>
      </DialogContent>
    </Dialog>
  );
}

function CommandInput({
  className,
  children,
  value,
  onValueChange,
  autoFocus = true,
  ...props
}: Omit<
  Autocomplete.Input.Props,
  "value" | "defaultValue" | "onValueChange" | "className" | "children"
> & {
  className?: string;
  children?: React.ReactNode;
  value?: string;
  onValueChange?: (value: string) => void;
}) {
  const { setBound, listener } = useCommand();

  React.useLayoutEffect(() => {
    listener.current = onValueChange;
    return () => {
      listener.current = undefined;
    };
  }, [listener, onValueChange]);

  React.useLayoutEffect(() => {
    setBound(value);
    return () => setBound(undefined);
  }, [setBound, value]);

  return (
    <div data-slot="command-input-wrapper" className="flex h-9 items-center gap-2 border-b px-3">
      <SearchIcon className="text-muted-foreground size-4 shrink-0" />
      <Autocomplete.Input
        data-slot="command-input"
        autoFocus={autoFocus}
        className={cn(
          "placeholder:text-muted-foreground flex h-10 w-full rounded-md bg-transparent py-3 text-sm outline-hidden disabled:cursor-not-allowed disabled:opacity-50",
          className,
        )}
        {...props}
      />
      {children}
    </div>
  );
}

function CommandList({
  className,
  ...props
}: Omit<Autocomplete.List.Props, "className" | "children"> & {
  className?: string;
  children?: React.ReactNode;
}) {
  return (
    <Autocomplete.List
      data-slot="command-list"
      className={cn("max-h-[300px] scroll-py-1 overflow-x-hidden overflow-y-auto", className)}
      {...props}
    />
  );
}

function CommandEmpty({ className, ...props }: React.ComponentProps<"div">) {
  const { search } = useCommand();
  if (!search) return null;

  return (
    <div
      data-slot="command-empty"
      role="status"
      className={cn(
        "py-6 text-center text-sm [[data-slot=command]:has([data-slot=command-item])_&]:hidden",
        className,
      )}
      {...props}
    />
  );
}

function CommandGroup({
  className,
  heading,
  children,
  ...props
}: Omit<Autocomplete.Group.Props, "className"> & {
  className?: string;
  heading?: React.ReactNode;
}) {
  return (
    <Autocomplete.Group
      data-slot="command-group"
      className={cn(
        "text-foreground overflow-hidden p-1 not-has-[[data-slot=command-item]]:hidden",
        className,
      )}
      {...props}
    >
      {heading ? (
        <Autocomplete.GroupLabel
          data-slot="command-group-heading"
          className="text-muted-foreground px-2 py-1.5 text-xs font-medium"
        >
          {heading}
        </Autocomplete.GroupLabel>
      ) : null}
      {children}
    </Autocomplete.Group>
  );
}

function CommandSeparator({
  className,
  ...props
}: Omit<Autocomplete.Separator.Props, "className"> & { className?: string }) {
  const { search } = useCommand();
  if (search) return null;

  return (
    <Autocomplete.Separator
      data-slot="command-separator"
      className={cn("bg-border -mx-1 h-px", className)}
      {...props}
    />
  );
}

const commandItemClass =
  "data-highlighted:bg-accent data-highlighted:text-accent-foreground [&_svg:not([class*='text-'])]:text-muted-foreground relative flex cursor-default items-center gap-2 rounded-sm px-2 py-1.5 text-sm outline-hidden select-none data-disabled:pointer-events-none data-disabled:opacity-50 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4";

function CommandItem({
  className,
  value,
  keywords,
  disabled,
  onSelect,
  onClick,
  ...props
}: Omit<React.ComponentProps<"div">, "onSelect"> & {
  value: string;
  keywords?: string[];
  disabled?: boolean;
  onSelect?: (value: string) => void;
}) {
  const { matches } = useCommand();
  if (!matches([value, ...(keywords ?? [])].join(" "))) return null;

  if (disabled) {
    return (
      <div
        data-slot="command-item"
        data-disabled=""
        role="option"
        aria-disabled="true"
        aria-selected="false"
        className={cn(commandItemClass, className)}
        {...props}
      />
    );
  }

  return (
    <Autocomplete.Item
      data-slot="command-item"
      value={value}
      className={cn(commandItemClass, className)}
      onClick={(event) => {
        onClick?.(event);
        onSelect?.(value);
      }}
      {...props}
    />
  );
}

function CommandShortcut({ className, ...props }: React.ComponentProps<"span">) {
  return (
    <span
      data-slot="command-shortcut"
      className={cn("text-muted-foreground ml-auto text-xs tracking-widest", className)}
      {...props}
    />
  );
}

export {
  Command,
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
  CommandShortcut,
  useCommandFilter,
};
