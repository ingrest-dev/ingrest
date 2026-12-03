import { useTranslation } from "react-i18next";
import { ComboboxChip } from "@/components/kit/combobox-chip";
import {
  Combobox,
  ComboboxChips,
  ComboboxChipsInput,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxItem,
  ComboboxList,
  useComboboxAnchor,
} from "@/components/ui/combobox";
import type { SearchOption } from "@/composables/suggest";
import { cn } from "@/lib/utils";

type Props = {
  id?: string;
  options: SearchOption[];
  value: string[];
  onValueChange: (value: string[]) => void;
  placeholder?: string;
  mono?: boolean;
  disabled?: boolean;
  className?: string;
  "aria-label"?: string;
};

export default function SearchMultiSelect({
  id,
  options,
  value,
  onValueChange,
  placeholder,
  mono,
  disabled,
  className,
  "aria-label": ariaLabel,
}: Props) {
  const { t } = useTranslation();
  const anchor = useComboboxAnchor();
  const selected = value.map((v) => options.find((o) => o.value === v) ?? { value: v, label: v });
  return (
    <Combobox<SearchOption, true>
      multiple
      autoHighlight
      items={options}
      value={selected}
      onValueChange={(next, details) => {
        if (details.reason === "escape-key") {
          details.allowPropagation();
          return;
        }
        onValueChange(next.map((o) => o.value));
      }}
      itemToStringLabel={(o) => `${o.label} ${o.hint ?? ""}`}
      isItemEqualToValue={(a, b) => a.value === b.value}
      disabled={disabled}
    >
      <ComboboxChips ref={anchor} className={cn("w-full", className)}>
        {selected.map((o) => (
          <ComboboxChip
            key={o.value}
            className={cn(mono && "font-mono")}
            removeLabel={t("common.removeItem", { name: o.label })}
          >
            {o.label}
          </ComboboxChip>
        ))}
        <ComboboxChipsInput
          id={id}
          aria-label={ariaLabel}
          placeholder={selected.length ? undefined : placeholder}
        />
      </ComboboxChips>
      <ComboboxContent anchor={anchor}>
        <ComboboxEmpty>{t("common.noResults")}</ComboboxEmpty>
        <ComboboxList className="max-h-60">
          {(o: SearchOption) => (
            <ComboboxItem key={o.value} value={o}>
              <span className={cn("min-w-0 truncate", mono && "font-mono")}>{o.label}</span>
              {o.hint && <span className="text-muted-foreground ml-auto truncate">{o.hint}</span>}
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  );
}
