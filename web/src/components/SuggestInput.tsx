import { cn } from "@/lib/utils";
import { useId, type ComponentProps } from "react";
import SuggestList from "@/components/SuggestList";
import { Input } from "@/components/ui/input";
import { AnchoredPopover, PopoverAnchor } from "@/components/kit/anchored-popover";
import { useSuggest, type Suggestion } from "@/composables/suggest";

type Props = Omit<ComponentProps<typeof Input>, "value" | "onChange"> & {
  options: Suggestion[];
  mono?: boolean;
  value: string;
  onValueChange?: (value: string) => void;
};

export default function SuggestInput({
  options,
  mono,
  value: model,
  onValueChange,
  ...rest
}: Props) {
  const listId = useId();
  const suggest = useSuggest(options, model, (s) => {
    onValueChange?.(s.value);
  });
  return (
    <AnchoredPopover
      open={suggest.visible}
      onOpenChange={(v, d) => {
        if (!v && (d.reason === "outside-press" || d.reason === "focus-out")) return;
        suggest.setDismissed(!v);
      }}
    >
      <PopoverAnchor
        render={
          <Input
            {...rest}
            className={cn(rest.className, mono && "font-mono")}
            value={model}
            onChange={(e) => {
              onValueChange?.(e.target.value);
              suggest.reopen();
            }}
            autoComplete="off"
            role="combobox"
            aria-autocomplete="list"
            aria-expanded={suggest.visible}
            aria-controls={listId}
            onFocus={() => suggest.setFocused(true)}
            onBlur={() => suggest.setFocused(false)}
            onClick={() => suggest.setDismissed(false)}
            onKeyDownCapture={(e) => suggest.keydown(e)}
          />
        }
      />
      <SuggestList suggest={suggest} listId={listId} />
    </AnchoredPopover>
  );
}
