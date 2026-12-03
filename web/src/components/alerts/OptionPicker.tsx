import { useState } from "react";
import { Check, ChevronsUpDown } from "lucide-react";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/kit/command";
import { PickerButton } from "@/components/kit/picker-button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";

type PickerOption = { value: string; label: string; hint: string };
type PickerGroup = { heading?: string; options: PickerOption[] };

type Props = {
  id?: string;
  groups: PickerGroup[];
  value: string;
  placeholder?: string;
  search: string;
  empty: string;
  disabled?: boolean;
  invalid?: boolean;
  onValueChange: (value: string) => void;
};
export default function OptionPicker({
  id,
  groups,
  value,
  placeholder,
  search,
  empty,
  disabled,
  invalid,
  onValueChange,
}: Props) {
  const [open, setOpen] = useState(false);
  const current = groups.flatMap((g) => g.options).find((o) => o.value === value);
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <PickerButton
            id={id}
            role="combobox"
            aria-expanded={open}
            aria-invalid={invalid || undefined}
            disabled={disabled}
            className="w-full"
          />
        }
      >
        {current ? (
          <span className="truncate">{current.label}</span>
        ) : (
          <span className="text-muted-foreground truncate">{placeholder}</span>
        )}
        <ChevronsUpDown className="opacity-50" />
      </PopoverTrigger>
      <PopoverContent align="start" className="w-(--anchor-width) min-w-72 p-0">
        <Command>
          <CommandInput placeholder={search} />
          <CommandList className="max-h-96">
            <CommandEmpty>{empty}</CommandEmpty>
            {groups.map((g, i) => (
              <CommandGroup key={g.heading ?? i} heading={g.heading}>
                {g.options.map((o) => (
                  <CommandItem
                    key={o.value}
                    value={o.value}
                    keywords={[o.label, o.hint, g.heading ?? ""]}
                    onSelect={() => {
                      onValueChange(o.value);
                      setOpen(false);
                    }}
                  >
                    <span className="flex min-w-0 flex-1 flex-col">
                      <span className="truncate">{o.label}</span>
                      {o.hint ? (
                        <span className="text-muted-foreground text-xs">{o.hint}</span>
                      ) : null}
                    </span>
                    {o.value === value ? <Check /> : null}
                  </CommandItem>
                ))}
              </CommandGroup>
            ))}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
