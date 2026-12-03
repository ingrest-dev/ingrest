import * as React from "react";
import { useTranslation } from "react-i18next";
import { Select as SelectPrimitive } from "@base-ui/react/select";

import {
  SelectContent as StockSelectContent,
  SelectGroup,
  SelectItem as StockSelectItem,
  SelectLabel,
  SelectScrollDownButton,
  SelectScrollUpButton,
  SelectSeparator,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { cn } from "@/lib/utils";

type SelectItems = { value: unknown; label: React.ReactNode }[];

function collectItems(node: React.ReactNode, items: SelectItems) {
  if (Array.isArray(node)) {
    for (const child of node) collectItems(child, items);
  } else if (React.isValidElement<{ value?: unknown; children?: React.ReactNode }>(node)) {
    if (node.type === SelectItem)
      items.push({ value: node.props.value, label: node.props.children });
    else collectItems(node.props.children, items);
  }
  return items;
}

function Select<Value>({
  items,
  children,
  onValueChange,
  ...props
}: Omit<SelectPrimitive.Root.Props<Value>, "onValueChange"> & {
  onValueChange?: (value: Value, eventDetails: SelectPrimitive.Root.ChangeEventDetails) => void;
}) {
  return (
    <SelectPrimitive.Root<Value>
      items={items ?? collectItems(children, [])}
      onValueChange={onValueChange && ((value, details) => onValueChange(value as Value, details))}
      {...props}
    >
      {children}
    </SelectPrimitive.Root>
  );
}

function SelectItem({
  hint,
  children,
  className,
  ...props
}: React.ComponentProps<typeof StockSelectItem> & { hint?: React.ReactNode }) {
  return (
    <StockSelectItem {...props} className={cn("*:first:min-w-0 *:first:shrink", className)}>
      {React.Children.map(children, (child) =>
        typeof child === "string" || typeof child === "number" ? (
          <span className="min-w-0 truncate">{child}</span>
        ) : (
          child
        ),
      )}
      {hint != null && hint !== false ? (
        <span data-slot="select-item-hint" className="text-muted-foreground min-w-0 truncate">
          <span aria-hidden="true">· </span>
          {hint}
        </span>
      ) : null}
    </StockSelectItem>
  );
}

function hasContent(children: React.ReactNode) {
  return React.Children.toArray(children).some(
    (child) => typeof child !== "string" || child.trim() !== "",
  );
}

function SelectContent({
  children,
  empty,
  className,
  alignItemWithTrigger = false,
  ...props
}: React.ComponentProps<typeof StockSelectContent> & { empty?: string }) {
  const { t } = useTranslation();
  return (
    <StockSelectContent
      alignItemWithTrigger={alignItemWithTrigger}
      className={cn("w-auto max-w-(--available-width) min-w-(--anchor-width) p-1", className)}
      {...props}
    >
      {children}
      {!hasContent(children) && (
        <p className="text-muted-foreground px-2 py-1.5 text-sm">
          {empty ?? t("common.noOptions")}
        </p>
      )}
    </StockSelectContent>
  );
}

export {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectScrollDownButton,
  SelectScrollUpButton,
  SelectSeparator,
  SelectTrigger,
  SelectValue,
};
