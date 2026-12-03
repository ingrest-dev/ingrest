import { Combobox as ComboboxPrimitive } from "@base-ui/react";
import { XIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ComboboxChip as StockChip } from "@/components/ui/combobox";

function ComboboxChip({
  removeLabel,
  children,
  ...props
}: Omit<React.ComponentProps<typeof StockChip>, "showRemove"> & { removeLabel: string }) {
  return (
    <StockChip showRemove={false} {...props}>
      {children}
      <ComboboxPrimitive.ChipRemove
        render={<Button variant="ghost" size="icon-xs" />}
        className="-ml-1 opacity-50 hover:opacity-100"
        data-slot="combobox-chip-remove"
        aria-label={removeLabel}
      >
        <XIcon className="pointer-events-none" />
      </ComboboxPrimitive.ChipRemove>
    </StockChip>
  );
}

export { ComboboxChip };
