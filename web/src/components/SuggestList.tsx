import { Fragment, useEffect, useId } from "react";
import { AnchoredPopoverContent } from "@/components/kit/anchored-popover";
import type { Suggest } from "@/composables/suggest";
import { cn } from "@/lib/utils";

type Props = {
  suggest: Suggest;
  listId: string;
};

export default function SuggestList({ suggest, listId }: Props) {
  const base = useId();
  function optionId(i: number) {
    return `${base}-${i}`;
  }
  const active = suggest.active;
  useEffect(() => {
    const frame = requestAnimationFrame(() =>
      document.getElementById(`${base}-${active}`)?.scrollIntoView({ block: "nearest" }),
    );
    return () => cancelAnimationFrame(frame);
  }, [active, base]);
  return (
    <AnchoredPopoverContent
      align="start"
      role="presentation"
      sideOffset={4}
      initialFocus={false}
      finalFocus={false}
      className="w-(--anchor-width) min-w-48 p-0"
    >
      <ul
        id={listId}
        role="listbox"
        onMouseDown={(e) => e.preventDefault()}
        className="scrollbar-thin max-h-60 overflow-y-auto p-1"
      >
        {suggest.matches.map((s, i) => (
          <Fragment key={s.value}>
            {s.group && s.group !== suggest.matches[i - 1]?.group && (
              <li role="presentation" className="text-muted-foreground px-2 py-1.5 text-xs">
                {s.group}
              </li>
            )}
            <li
              id={optionId(i)}
              role="option"
              aria-selected={i === active}
              onClick={() => suggest.choose(s)}
              className={cn(
                "flex cursor-default items-center gap-2 rounded-sm px-2 py-1.5 text-sm select-none hover:bg-accent",
                s.group && "pl-4",
                i === active && "bg-accent text-accent-foreground",
              )}
            >
              <span className="min-w-0 flex-1 truncate">{s.label ?? s.value}</span>
              {s.hint && <span className="text-muted-foreground shrink-0 text-xs">{s.hint}</span>}
            </li>
          </Fragment>
        ))}
      </ul>
    </AnchoredPopoverContent>
  );
}
