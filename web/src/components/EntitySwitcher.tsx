import { Check, ChevronsUpDown } from "lucide-react";
import { RouterLink, type To } from "@/lib/nav";
import StatusDot from "@/components/StatusDot";
import type { StatusTone } from "@/components/status";
import { PickerButton } from "@/components/kit/picker-button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/kit/dropdown-menu";

interface EntitySwitcherItem {
  key: string;
  label: string;
  meta?: string;
  tone?: StatusTone;
}
type Props = {
  label: string;
  items: EntitySwitcherItem[];
  value: string;
  subtitle?: string;
  to: (key: string) => To;
};
export default function EntitySwitcher({ label, items, value, subtitle, to }: Props) {
  const current = items.find((i) => i.key === value);
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <PickerButton
            aria-label={label}
            data-slot="entity-switcher"
            className="h-auto w-full gap-2 rounded-lg px-2.5 py-2 text-left"
          />
        }
      >
        {current?.tone && <StatusDot tone={current.tone} className="size-1.5" />}
        <span className="flex min-w-0 flex-1 flex-col leading-tight">
          <span className="truncate font-semibold">{current?.label ?? value}</span>
          {subtitle && <span className="text-muted-foreground truncate text-xs">{subtitle}</span>}
        </span>
        <ChevronsUpDown className="text-muted-foreground" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" sideOffset={4} className="min-w-(--anchor-width)">
        {items.map((i) => (
          <DropdownMenuItem key={i.key} render={<RouterLink to={to(i.key)} />} className="gap-2">
            {i.tone && <StatusDot tone={i.tone} className="size-1.5" />}
            <span className="min-w-0 flex-1 truncate">{i.label}</span>
            {i.meta && <span className="text-muted-foreground font-mono text-xs">{i.meta}</span>}
            <Check className={i.key === value ? "size-4" : "invisible size-4"} />
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
