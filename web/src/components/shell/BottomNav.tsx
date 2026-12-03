import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Ellipsis } from "lucide-react";
import { useMatches } from "@tanstack/react-router";
import { useFiringCount } from "@/components/alerts/alerts";
import { useUpdatesCount } from "@/components/updates/updates";
import { CountBadge } from "@/components/kit/count-badge";
import { Sheet, SheetContent, SheetHeader, SheetTitle, SheetTrigger } from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { tx } from "@/i18n";
import { Dynamic } from "@/lib/dynamic";
import { RouterLink, useTargetPath } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { itemActive, navGroups, type NavItem } from "./nav";
import NodeSwitcher from "./NodeSwitcher";
import UserMenu from "./UserMenu";

const primary = ["/", "/sites", "/deploy", "/alerts"];
const items = primary.map((to) => navGroups.flatMap((g) => g.items).find((i) => i.to === to)!);

const tab =
  "flex h-full min-w-0 flex-col items-center justify-center gap-1 text-xs outline-none focus-visible:bg-muted";

export default function BottomNav() {
  const { t } = useTranslation();
  const path = useTargetPath();
  const matches = useMatches();
  const firing = useFiringCount();
  const updates = useUpdatesCount();
  const [more, setMore] = useState(false);
  if (matches[matches.length - 1]?.staticData?.bleed) return null;
  const count = (item: NavItem) =>
    item.badge === "alerts" ? firing : item.badge === "updates" ? updates : 0;
  const inMore = !items.some((i) => itemActive(path, i));
  return (
    <nav
      data-slot="bottom-nav"
      aria-label={t("common.sections")}
      className="bg-background/95 supports-backdrop-filter:bg-background/80 fixed inset-x-0 bottom-0 z-40 border-t pb-[env(safe-area-inset-bottom,0px)] backdrop-blur sm:hidden"
    >
      <ul className="grid h-14 grid-cols-5">
        {items.map((item) => {
          const active = itemActive(path, item);
          return (
            <li key={item.to}>
              <RouterLink
                to={item.to}
                aria-current={active ? "page" : undefined}
                className={cn(
                  tab,
                  active ? "text-foreground font-medium" : "text-muted-foreground",
                )}
              >
                <span className="relative">
                  <Dynamic is={item.icon} className="size-5" />
                  <CountBadge
                    count={count(item)}
                    className="ring-background absolute -top-1.5 left-3 ring-2"
                  />
                </span>
                <span className="max-w-full truncate px-1">{tx(item.label)}</span>
              </RouterLink>
            </li>
          );
        })}
        <li>
          <Sheet open={more} onOpenChange={setMore}>
            <SheetTrigger
              className={cn(
                tab,
                "w-full",
                inMore ? "text-foreground font-medium" : "text-muted-foreground",
              )}
            >
              <Ellipsis className="size-5" />
              <span>{t("common.more")}</span>
            </SheetTrigger>
            <SheetContent>
              <SheetHeader>
                <SheetTitle>{t("common.sections")}</SheetTitle>
              </SheetHeader>
              <SheetBody className="gap-4 px-3 pb-4">
                <NodeSwitcher />
                {navGroups.map((g, i) => (
                  <section key={i} className="flex flex-col gap-0.5">
                    {g.label && (
                      <h3 className="text-muted-foreground px-2 pb-1 text-xs font-medium">
                        {tx(g.label)}
                      </h3>
                    )}
                    {g.items.map((item) => {
                      const active = itemActive(path, item);
                      return (
                        <RouterLink
                          key={item.to}
                          to={item.to}
                          aria-current={active ? "page" : undefined}
                          onClick={() => setMore(false)}
                          className={cn(
                            "hover:bg-muted focus-visible:ring-ring/50 flex h-10 items-center gap-3 rounded-md px-2 text-sm outline-none focus-visible:ring-3",
                            active && "bg-muted font-medium",
                          )}
                        >
                          <Dynamic is={item.icon} className="size-4 shrink-0" />
                          <span className="flex-1 truncate">{tx(item.label)}</span>
                          <CountBadge count={count(item)} />
                        </RouterLink>
                      );
                    })}
                  </section>
                ))}
                <UserMenu />
              </SheetBody>
            </SheetContent>
          </Sheet>
        </li>
      </ul>
    </nav>
  );
}
