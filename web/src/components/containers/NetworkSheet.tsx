import FactGrid from "@/components/FactGrid";
import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { RouterLink } from "@/lib/nav";
import { Copy, Trash2 } from "lucide-react";
import type { NetworkItem } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { runtimeLabel } from "@/components/containers/ctr";
import { Badge } from "@/components/kit/badge";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { formatDate, formatRelative } from "@/composables/datetime";
import { copyText } from "@/composables/feedback";
import { containerDot } from "./ctr";

type Props = {
  network: NetworkItem | null;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onRemove?: (n: NetworkItem) => void;
};
export default function NetworkSheet({ network, open = false, onOpenChange, onRemove }: Props) {
  const { t } = useTranslation();
  const n = network;
  const facts = (() => {
    const x = n;
    if (!x) return [];
    return [
      {
        k: t("networks.subnet"),
        v: x.subnets.map((s) => s.subnet).join(", ") || "—",
        mono: true,
      },
      {
        k: t("networks.gateway"),
        v:
          x.subnets
            .map((s) => s.gateway)
            .filter(Boolean)
            .join(", ") || "—",
        mono: true,
      },
      {
        k: t("networks.access"),
        v: x.internal ? t("networks.internal") : t("networks.external"),
      },
      {
        k: t("networks.createdAt"),
        v: x.created_at ? formatRelative(x.created_at) : "—",
        title: x.created_at ? formatDate(x.created_at) : undefined,
      },
    ];
  })();
  const removable = !!n && !n.system && !n.containers.length;
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        <SheetHeader>
          <div className="flex items-start gap-3">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <div className="flex flex-wrap items-center gap-2">
                <SheetTitle className="truncate font-mono">{n?.name}</SheetTitle>
                {n?.system && <Badge variant="outline">{t("networks.system")}</Badge>}
                {n?.ipv6 && <Badge variant="outline">IPv6</Badge>}
              </div>
              {n && (
                <SheetDescription className="flex min-w-0 items-center gap-1.5 text-sm">
                  <RuntimeIcon kind={n.runtime} className="size-3 shrink-0" />
                  <span className="truncate">
                    {runtimeLabel(n.runtime)}
                    {" · "}
                    {n.driver}
                    {n.stack && (
                      <>
                        {" · "}
                        {n.stack}
                      </>
                    )}
                  </span>
                </SheetDescription>
              )}
            </div>
            {n && (
              <DropdownMenu>
                <ActionsTrigger header />
                <DropdownMenuContent align="end">
                  <DropdownMenuItem
                    onClick={() => {
                      void copyText(n.id);
                    }}
                  >
                    <Copy />
                    {t("images.copyId")}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem
                    variant="destructive"
                    disabled={!removable}
                    onClick={() => {
                      onRemove?.(n);
                    }}
                  >
                    <Trash2 />
                    {t("common.delete")}
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            )}
          </div>
        </SheetHeader>
        <FactGrid items={facts} />
        <SheetBody>
          <SheetSection
            title={t("networks.containers")}
            description={n?.system ? t("networks.systemHint") : undefined}
            className="gap-3 pb-0"
          >
            <div className="-mx-5 divide-y border-t">
              {(n?.containers ?? []).map((c) => (
                <RouterLink
                  key={c.id}
                  to={{
                    path: "/containers",
                    query: {
                      c: c.id,
                    },
                  }}
                  className="hover:bg-muted/50 flex items-center gap-3 px-5 py-2.5"
                >
                  <span className={cn(["size-1.5 shrink-0 rounded-full", containerDot(c.state)])} />
                  <span className="min-w-0 flex-1 truncate text-sm font-medium">{c.name}</span>
                  <span className="text-muted-foreground shrink-0 font-mono text-xs">
                    {n?.driver === "host" ? "host" : c.ip || "—"}
                  </span>
                </RouterLink>
              ))}
              {!n?.containers.length && <EmptyRow>{t("networks.noContainers")}</EmptyRow>}
            </div>
          </SheetSection>
        </SheetBody>
      </SheetContent>
    </Sheet>
  );
}
