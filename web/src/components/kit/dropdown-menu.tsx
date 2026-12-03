import type * as React from "react";
import { Ellipsis } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import {
  DropdownMenuContent as StockDropdownMenuContent,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { cn } from "@/lib/utils";

export {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuPortal,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuShortcut,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";

export function DropdownMenuContent({
  className,
  ...props
}: React.ComponentProps<typeof StockDropdownMenuContent>) {
  return (
    <StockDropdownMenuContent
      className={cn(
        "w-max max-w-(--available-width) min-w-[max(var(--anchor-width),--spacing(32))]",
        className,
      )}
      {...props}
    />
  );
}

export function ActionsTrigger({
  label,
  busy = false,
  header = false,
}: {
  label?: string;
  busy?: boolean;
  header?: boolean;
}) {
  const { t } = useTranslation();
  return (
    <DropdownMenuTrigger
      render={
        <Button
          variant={header ? "outline" : "ghost"}
          size={header ? "icon" : "icon-sm"}
          aria-label={label ?? t("common.actions")}
        />
      }
    >
      {busy ? <Spinner swap /> : <Ellipsis />}
    </DropdownMenuTrigger>
  );
}
