import * as React from "react";
import { XIcon } from "lucide-react";

import { cn } from "@/lib/utils";

interface TagsInputContextValue {
  value: string[];
  add: (text: string) => boolean;
  remove: (index: number) => void;
  keydown: (event: React.KeyboardEvent<HTMLInputElement>) => void;
  selected: HTMLElement | undefined;
  select: (element: HTMLElement | undefined) => void;
  register: (element: HTMLElement, value: string) => () => void;
  invalid: boolean;
  setInvalid: (invalid: boolean) => void;
  addOnPaste: boolean;
  addOnTab: boolean;
  addOnBlur: boolean;
  disabled: boolean;
  delimiter: string | RegExp;
  id: string | undefined;
  displayValue: (value: string) => string;
}

const TagsInputContext = React.createContext<TagsInputContextValue | null>(null);

function useTagsInput() {
  const context = React.useContext(TagsInputContext);
  if (!context) throw new Error("TagsInput parts must be inside <TagsInput>");
  return context;
}

interface TagsInputItemContextValue {
  value: string;
  selected: boolean;
  disabled: boolean;
  textId: string;
}

const TagsInputItemContext = React.createContext<TagsInputItemContextValue | null>(null);

function useTagsInputItem() {
  const context = React.useContext(TagsInputItemContext);
  if (!context) throw new Error("TagsInputItem parts must be inside <TagsInputItem>");
  return context;
}

function TagsInput({
  className,
  value: controlled,
  defaultValue,
  onValueChange,
  addOnPaste = false,
  addOnTab = false,
  addOnBlur = false,
  disabled = false,
  delimiter = ",",
  max = 0,
  id,
  dir = "ltr",
  convertValue,
  displayValue = String,
  onInvalid,
  onAddTag,
  onRemoveTag,
  onFocus,
  onBlur,
  ...props
}: Omit<React.ComponentProps<"div">, "defaultValue" | "onInvalid" | "dir"> & {
  value?: string[] | null;
  defaultValue?: string[];
  onValueChange?: (value: string[]) => void;
  addOnPaste?: boolean;
  addOnTab?: boolean;
  addOnBlur?: boolean;
  disabled?: boolean;
  delimiter?: string | RegExp;
  max?: number;
  id?: string;
  dir?: "ltr" | "rtl";
  convertValue?: (value: string) => string;
  displayValue?: (value: string) => string;
  onInvalid?: (value: string) => void;
  onAddTag?: (value: string) => void;
  onRemoveTag?: (value: string) => void;
}) {
  const [own, setOwn] = React.useState<string[]>(defaultValue ?? []);
  const value = React.useMemo(
    () => (controlled === undefined ? own : (controlled ?? [])),
    [controlled, own],
  );
  const latest = React.useRef(value);
  React.useLayoutEffect(() => {
    latest.current = value;
  }, [value]);
  const [selected, select] = React.useState<HTMLElement>();
  const [invalid, setInvalid] = React.useState(false);
  const [focused, setFocused] = React.useState(false);
  const items = React.useRef(new Map<HTMLElement, string>());

  const update = (next: string[]) => {
    latest.current = next;
    if (controlled === undefined) setOwn(next);
    onValueChange?.(next);
  };

  const add = (text: string) => {
    const array = [...latest.current];
    const payload = convertValue ? convertValue(text) : text;
    if (max && array.length >= max) {
      onInvalid?.(payload);
      return false;
    }
    if (!array.includes(payload)) {
      update([...array, payload]);
      onAddTag?.(payload);
      return true;
    }
    setInvalid(true);
    onInvalid?.(payload);
    return false;
  };

  const remove = (index: number) => {
    if (index === -1) return;
    const removed = latest.current[index];
    update(latest.current.filter((_, i) => i !== index));
    if (removed !== undefined) onRemoveTag?.(removed);
  };

  const collection = () =>
    [...items.current.keys()]
      .filter((element) => element.dataset.disabled !== "")
      .sort((a, b) => (a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1));

  const keydown = (event: React.KeyboardEvent<HTMLInputElement>) => {
    const target = event.currentTarget;
    const list = collection();
    if (!list.length) return;
    const last = list.at(-1);
    const atStart = target.selectionStart === 0 && target.selectionEnd === 0;
    switch (event.key) {
      case "Delete":
      case "Backspace": {
        if (!atStart) break;
        if (selected) {
          const index = list.indexOf(selected);
          const item = items.current.get(selected);
          remove(item === undefined ? -1 : latest.current.indexOf(item));
          select(selected === last ? list.at(index - 1) : list.at(index + 1));
          event.preventDefault();
        } else if (event.key === "Backspace") {
          select(last);
          event.preventDefault();
        }
        break;
      }
      case "Home":
      case "End":
      case "ArrowRight":
      case "ArrowLeft": {
        if (!atStart) break;
        const right =
          (event.key === "ArrowRight" && dir === "ltr") ||
          (event.key === "ArrowLeft" && dir === "rtl");
        if (!right && !selected) {
          select(last);
          event.preventDefault();
        } else if (right && last && selected === last) {
          select(undefined);
          event.preventDefault();
        } else if (selected) {
          const index = list.indexOf(selected);
          const next =
            event.key === "Home"
              ? list[0]
              : event.key === "End"
                ? last
                : list[Math.min(Math.max(index + (right ? 1 : -1), 0), list.length - 1)];
          if (next) select(next);
          event.preventDefault();
        }
        break;
      }
      case "ArrowUp":
      case "ArrowDown": {
        if (selected) event.preventDefault();
        break;
      }
      default:
        select(undefined);
    }
  };

  const register = (element: HTMLElement, item: string) => {
    items.current.set(element, item);
    return () => {
      items.current.delete(element);
    };
  };

  const context: TagsInputContextValue = {
    value,
    add,
    remove,
    keydown,
    selected,
    select,
    register,
    invalid,
    setInvalid,
    addOnPaste,
    addOnTab,
    addOnBlur,
    disabled,
    delimiter,
    id,
    displayValue,
  };

  return (
    <TagsInputContext.Provider value={context}>
      <div
        data-slot="tags-input"
        dir={dir}
        data-invalid={invalid ? "" : undefined}
        data-disabled={disabled ? "" : undefined}
        data-focused={focused ? "" : undefined}
        onFocus={(event) => {
          setFocused(true);
          onFocus?.(event);
        }}
        onBlur={(event) => {
          if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setFocused(false);
          onBlur?.(event);
        }}
        className={cn(
          "flex min-h-8 w-full min-w-0 flex-wrap items-center gap-1 rounded-lg border border-input bg-transparent p-0.75 text-base transition-colors outline-none md:text-sm dark:bg-input/30",
          "focus-within:border-ring focus-within:ring-ring/50 focus-within:ring-3",
          "aria-invalid:ring-destructive/20 dark:aria-invalid:ring-destructive/40 aria-invalid:border-destructive",
          className,
        )}
        {...props}
      />
    </TagsInputContext.Provider>
  );
}

function TagsInputItem({
  className,
  value,
  disabled: own = false,
  ...props
}: React.ComponentProps<"div"> & { value: string; disabled?: boolean }) {
  const context = useTagsInput();
  const [element, setElement] = React.useState<HTMLDivElement | null>(null);
  const textId = React.useId();
  const selected = element !== null && context.selected === element;
  const disabled = own || context.disabled;
  const { register } = context;

  React.useEffect(() => {
    if (!element) return;
    return register(element, value);
  }, [element, value, register]);

  return (
    <TagsInputItemContext.Provider value={{ value, selected, disabled, textId }}>
      <div
        ref={setElement}
        data-slot="tags-input-item"
        aria-labelledby={textId}
        aria-current={selected}
        data-disabled={disabled ? "" : undefined}
        data-state={selected ? "active" : "inactive"}
        className={cn(
          "flex h-6 max-w-full min-w-0 items-center gap-0.5 rounded-sm bg-secondary pr-1 data-[state=active]:ring-ring data-[state=active]:ring-2 data-[state=active]:ring-offset-2 ring-offset-background",
          className,
        )}
        {...props}
      />
    </TagsInputItemContext.Provider>
  );
}

function TagsInputItemText({ className, children, ...props }: React.ComponentProps<"span">) {
  const context = useTagsInput();
  const item = useTagsInputItem();

  return (
    <span
      id={item.textId}
      className={cn("truncate rounded bg-transparent pl-1.5 text-xs", className)}
      {...props}
    >
      {children ?? context.displayValue(item.value)}
    </span>
  );
}

function TagsInputItemDelete({
  className,
  children,
  onClick,
  ...props
}: React.ComponentProps<"button">) {
  const context = useTagsInput();
  const item = useTagsInputItem();

  return (
    <button
      type="button"
      tabIndex={-1}
      aria-labelledby={item.textId}
      aria-current={item.selected}
      data-state={item.selected ? "active" : "inactive"}
      data-disabled={item.disabled ? "" : undefined}
      onClick={(event) => {
        onClick?.(event);
        if (item.disabled) return;
        context.remove(context.value.indexOf(item.value));
      }}
      className={cn(
        "text-muted-foreground hover:text-foreground flex shrink-0 rounded bg-transparent",
        className,
      )}
      {...props}
    >
      {children ?? <XIcon className="size-3.5" />}
    </button>
  );
}

function TagsInputInput({
  className,
  autoFocus,
  onInput,
  onKeyDown,
  onBlur,
  onPaste,
  onCompositionStart,
  onCompositionEnd,
  ...props
}: React.ComponentProps<"input">) {
  const context = useTagsInput();
  const composing = React.useRef(false);
  const ref = React.useRef<HTMLInputElement>(null);

  React.useEffect(() => {
    if (!autoFocus) return;
    const timer = setTimeout(() => ref.current?.focus(), 1);
    return () => clearTimeout(timer);
  }, [autoFocus]);

  const commit = (target: HTMLInputElement) => {
    if (!target.value.trim()) {
      target.value = "";
      return false;
    }
    if (context.add(target.value)) target.value = "";
    return true;
  };

  return (
    <input
      ref={ref}
      id={context.id}
      type="text"
      autoComplete="off"
      autoCorrect="off"
      autoCapitalize="off"
      disabled={context.disabled}
      data-invalid={context.invalid ? "" : undefined}
      onInput={(event) => {
        onInput?.(event);
        if (composing.current) return;
        context.setInvalid(false);
        const data = (event.nativeEvent as InputEvent).data;
        if (data === null) return;
        const { delimiter } = context;
        const matches = delimiter === data || (delimiter instanceof RegExp && delimiter.test(data));
        if (!matches) return;
        const target = event.currentTarget;
        target.value = target.value.replace(delimiter, "");
        if (target.value.trim() === "") {
          target.value = "";
          return;
        }
        commit(target);
      }}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (composing.current || event.nativeEvent.isComposing) return;
        if (
          (event.key === "Enter" || (event.key === "Tab" && context.addOnTab)) &&
          !event.defaultPrevented
        ) {
          if (commit(event.currentTarget)) event.preventDefault();
        }
        context.keydown(event);
      }}
      onBlur={(event) => {
        onBlur?.(event);
        context.select(undefined);
        if (!context.addOnBlur) return;
        const target = event.currentTarget;
        const controls = target.getAttribute("aria-controls");
        const related = event.relatedTarget as HTMLElement | null;
        if (controls && related?.closest(`#${CSS.escape(controls)}`)) return;
        commit(target);
      }}
      onPaste={(event) => {
        onPaste?.(event);
        if (!context.addOnPaste) return;
        event.preventDefault();
        const text = event.clipboardData.getData("text");
        if (context.delimiter)
          text
            .split(context.delimiter)
            .filter((part) => part.trim() !== "")
            .forEach((part) => context.add(part));
        else context.add(text);
      }}
      onCompositionStart={(event) => {
        composing.current = true;
        onCompositionStart?.(event);
      }}
      onCompositionEnd={(event) => {
        onCompositionEnd?.(event);
        setTimeout(() => {
          composing.current = false;
        });
      }}
      className={cn(
        "placeholder:text-muted-foreground placeholder-shown:font-sans placeholder-shown:text-sm h-6 min-w-16 flex-1 bg-transparent px-1.5 focus:outline-none",
        className,
      )}
      {...props}
    />
  );
}

export { TagsInput, TagsInputInput, TagsInputItem, TagsInputItemDelete, TagsInputItemText };
