import { useTranslation } from "react-i18next";
import { PickerButton } from "@/components/kit/picker-button";
import type { ComponentProps, ReactNode } from "react";
import {
  Combobox,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxTrigger,
} from "@/components/ui/combobox";
import type { SearchOption } from "@/composables/suggest";
import { cn } from "@/lib/utils";

type Props<T extends SearchOption> = Omit<
  ComponentProps<typeof ComboboxTrigger>,
  "value" | "children" | "render"
> & {
  options: T[];
  placeholder?: string;
  size?: "sm" | "default";
  mono?: boolean;
  disabled?: boolean;
  className?: string;
  value?: string;
  onValueChange?: (value: string) => void;
  option?: (props: { option: T }) => ReactNode;
};

export default function SearchSelect<T extends SearchOption>({
  options,
  placeholder,
  size,
  mono,
  disabled,
  className,
  value: model,
  onValueChange,
  option,
  ...rest
}: Props<T>) {
  const { t } = useTranslation();
  const current = options.find((o) => o.value === model) ?? null;
  return (
    <Combobox<T>
      items={options}
      value={current}
      onValueChange={(o) => {
        if (o) onValueChange?.(o.value);
      }}
      itemToStringLabel={(o) => `${o.label} ${o.hint ?? ""}`}
      isItemEqualToValue={(a, b) => a.value === b.value}
      disabled={disabled}
    >
      <ComboboxTrigger
        {...rest}
        render={
          <PickerButton
            size={size === "sm" ? "sm" : "default"}
            mono={mono}
            className={className ?? "w-full"}
          />
        }
        data-placeholder={current ? undefined : ""}
      >
        <span className={cn("min-w-0 truncate", !current && "text-muted-foreground")}>
          {current?.label ?? placeholder ?? ""}
        </span>
      </ComboboxTrigger>
      <ComboboxContent className="min-w-56">
        <ComboboxInput showTrigger={false} placeholder={t("common.search")} />
        <ComboboxEmpty>{t("common.noResults")}</ComboboxEmpty>
        <ComboboxList className="max-h-60">
          {(o: T) => (
            <ComboboxItem key={o.value} value={o}>
              {option?.({ option: o }) ?? (
                <>
                  <span className={cn("min-w-0 truncate", mono && "font-mono")}>{o.label}</span>
                  {o.hint && (
                    <span className="text-muted-foreground ml-auto truncate">{o.hint}</span>
                  )}
                </>
              )}
            </ComboboxItem>
          )}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  );
}
