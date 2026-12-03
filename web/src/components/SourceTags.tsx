import { useId, useRef, useState, type ComponentProps, type FormEvent } from "react";
import SuggestList from "@/components/SuggestList";
import { AnchoredPopover, PopoverAnchor } from "@/components/kit/anchored-popover";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { matchSuggestions, useSuggest, type Suggestion } from "@/composables/suggest";

type Props = Omit<ComponentProps<typeof TagsInputInput>, "value" | "placeholder"> & {
  options: Suggestion[];
  placeholder?: string;
  label: (value: string) => string;
  convert?: (value: string) => string;
  value: string[];
  onValueChange?: (value: string[]) => void;
};

export default function SourceTags({
  options,
  placeholder,
  label,
  convert,
  value: model,
  onValueChange,
  ...rest
}: Props) {
  const listId = useId();
  const [query, setQuery] = useState("");
  const root = useRef<HTMLDivElement | null>(null);
  const free = options.filter((o) => !model.includes(o.value));
  const suggest = useSuggest(
    free,
    query,
    (s) => {
      onValueChange?.([...model, s.value]);
      setQuery("");
      const input = root.current?.querySelector("input");
      if (input) input.value = "";
    },
    !!query.trim(),
  );

  function update(next: string[]) {
    onValueChange?.(next);
    setQuery("");
    suggest.setDismissed(true);
  }

  function input(e: FormEvent<HTMLDivElement>) {
    const el = e.target as HTMLInputElement;
    const event = e.nativeEvent as InputEvent;
    if (event.data === " " && matchSuggestions(free, el.value).length) e.stopPropagation();
    setQuery(el.value);
    suggest.reopen();
  }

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
          <TagsInput
            ref={root}
            value={model}
            onValueChange={update}
            addOnBlur
            addOnPaste
            delimiter={/[\s,]+/}
            convertValue={(v: string) => (convert ? convert(v.trim()) : v.trim())}
            displayValue={(v) => label(String(v))}
            onClick={(e) => {
              if ((e.target as Element).closest("button")) {
                root.current?.querySelector("input")?.focus();
                return;
              }
              suggest.setDismissed(false);
            }}
            onFocus={() => suggest.setFocused(true)}
            onBlur={() => suggest.setFocused(false)}
            onInputCapture={input}
            onKeyDownCapture={(e) => suggest.keydown(e)}
            className="font-mono text-xs"
          />
        }
      >
        {model.map((s) => (
          <TagsInputItem key={s} value={s}>
            <TagsInputItemText />
            <TagsInputItemDelete />
          </TagsInputItem>
        ))}
        <TagsInputInput
          {...rest}
          placeholder={model.length ? "" : placeholder}
          role="combobox"
          aria-autocomplete="list"
          aria-expanded={suggest.visible}
          aria-controls={listId}
          autoComplete="off"
        />
      </PopoverAnchor>
      <SuggestList suggest={suggest} listId={listId} />
    </AnchoredPopover>
  );
}
