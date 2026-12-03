import * as React from "react";
import { ArrowDown, ArrowUp } from "lucide-react";

import {
  Table as StockTable,
  TableBody,
  TableCaption,
  TableCell as StockTableCell,
  TableFooter,
  TableHead as StockTableHead,
  TableHeader as StockTableHeader,
  TableRow as StockTableRow,
} from "@/components/ui/table";
import { cn } from "@/lib/utils";

const scrollBox = [
  "scroll-px-1",
  "outline-none",
  "focus-visible:ring-3",
  "focus-visible:ring-ring/50",
  "focus-visible:ring-inset",
];

function Table(props: React.ComponentProps<typeof StockTable>) {
  const box = React.useRef<HTMLDivElement>(null);
  React.useEffect(() => {
    const container = box.current?.firstElementChild as HTMLElement | null;
    if (!container) return;
    container.classList.add(...scrollBox);
    const sync = () => {
      const scrolls = container.scrollWidth > container.clientWidth;
      if (scrolls) container.tabIndex = 0;
      else container.removeAttribute("tabindex");
    };
    sync();
    const observer = new ResizeObserver(sync);
    observer.observe(container);
    if (container.firstElementChild) observer.observe(container.firstElementChild);
    return () => observer.disconnect();
  }, []);
  return (
    <div ref={box} data-slot="table-box" className="contents">
      <StockTable {...props} />
    </div>
  );
}

function TableRow({
  className,
  onActivate,
  ...props
}: React.ComponentProps<typeof StockTableRow> & { onActivate?: () => void }) {
  return (
    <StockTableRow
      className={cn(
        "focus-visible:ring-ring/50 outline-none focus-visible:ring-3 focus-visible:ring-inset",
        className,
      )}
      {...props}
      {...(onActivate && {
        tabIndex: 0,
        onClick: (e: React.MouseEvent<HTMLTableRowElement>) => {
          props.onClick?.(e);
          onActivate();
        },
        onKeyDown: (e: React.KeyboardEvent<HTMLTableRowElement>) => {
          props.onKeyDown?.(e);
          if (e.defaultPrevented) return;
          if ((e.key !== "Enter" && e.key !== " ") || e.target !== e.currentTarget) return;
          e.preventDefault();
          if (e.key === "Enter" && !e.repeat) onActivate();
        },
        onKeyUp: (e: React.KeyboardEvent<HTMLTableRowElement>) => {
          props.onKeyUp?.(e);
          if (e.defaultPrevented) return;
          if (e.key !== " " || e.target !== e.currentTarget) return;
          e.preventDefault();
          onActivate();
        },
      })}
    />
  );
}

function edges(className?: string) {
  const own = className ?? "";
  return cn(
    !/(^|\s)p[xl]?-/.test(own) && "first:pl-4",
    !/(^|\s)p[xr]?-/.test(own) && "last:pr-4",
    className,
  );
}

function TableHeader({ className, ...props }: React.ComponentProps<typeof StockTableHeader>) {
  return <StockTableHeader className={cn("bg-muted/50", className)} {...props} />;
}

function TableHead({ className, ...props }: React.ComponentProps<typeof StockTableHead>) {
  return (
    <StockTableHead
      className={edges(cn("text-muted-foreground h-9 text-xs", className))}
      {...props}
    />
  );
}

function TableSortHead({
  active,
  dir = "desc",
  onSort,
  className,
  children,
  ...props
}: Omit<React.ComponentProps<typeof StockTableHead>, "onClick"> & {
  active: boolean;
  dir?: "asc" | "desc";
  onSort: () => void;
}) {
  const Arrow = dir === "asc" ? ArrowUp : ArrowDown;
  return (
    <TableHead
      aria-sort={active ? (dir === "asc" ? "ascending" : "descending") : "none"}
      className={className}
      {...props}
    >
      <button
        type="button"
        onClick={onSort}
        className={cn(
          "hover:text-foreground focus-visible:ring-ring/50 -mx-1 inline-flex items-center gap-1 rounded-sm px-1 font-medium outline-none focus-visible:ring-3",
          active && "text-foreground",
        )}
      >
        {children}
        <Arrow aria-hidden="true" className={cn("size-3", !active && "invisible")} />
      </button>
    </TableHead>
  );
}

function TableCell({ className, ...props }: React.ComponentProps<typeof StockTableCell>) {
  const sized = /(^|\s)text-(xs|sm|base|lg)(\s|$)/.test(className ?? "");
  return (
    <StockTableCell className={edges(cn(!sized && "not-first:text-xs", className))} {...props} />
  );
}

export {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFooter,
  TableHead,
  TableHeader,
  TableRow,
  TableSortHead,
};
