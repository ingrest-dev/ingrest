import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { useMatches } from "@tanstack/react-router";
import { useState, Fragment } from "react";
import { Moon, Search, Sun, TriangleAlert } from "lucide-react";
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb";
import { Button } from "@/components/ui/button";
import { PickerButton } from "@/components/kit/picker-button";
import { Kbd } from "@/components/ui/kbd";
import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { useTheme } from "@/composables/theme";
import { useCrumbList } from "@/composables/crumbs";
import { useNodeTitle } from "@/composables/nodeSwitch";
import { useSession } from "@/session";
import { tx } from "@/i18n";
import CommandPalette from "./CommandPalette";
import JobsPopover from "./JobsPopover";
import NotificationsPopover from "./NotificationsPopover";

export default function AppHeader() {
  const { t } = useTranslation();
  const matches = useMatches();
  const crumbs = useCrumbList();
  const session = useSession();
  const theme = useTheme();
  const [palette, setPalette] = useState(false);
  const isMac = navigator.platform.toLowerCase().includes("mac");
  const title = useNodeTitle();
  const trail = (() => {
    const items: {
      label: string;
      to?: string;
    }[] = [
      {
        label: title,
        to: "/",
      },
    ];
    const meta = matches[matches.length - 1]?.staticData ?? {};
    if (meta.parent)
      items.push({
        label: tx(meta.parent.title),
        to: meta.parent.to,
      });
    if (meta.title)
      items.push({
        label: tx(meta.title),
      });
    items.push(
      ...crumbs.map((label) => ({
        label,
      })),
    );
    return items.filter((c) => c.label);
  })();
  return (
    <header className="bg-background/95 supports-[backdrop-filter]:bg-background/80 sticky top-0 z-20 flex h-14 shrink-0 items-center gap-2 border-b px-4 backdrop-blur">
      <SidebarTrigger className="-ml-1 [body:has([data-slot=bottom-nav])_&]:max-sm:hidden" />
      <Separator
        orientation="vertical"
        className="mx-1 data-vertical:h-4 data-vertical:self-auto [body:has([data-slot=bottom-nav])_&]:max-sm:hidden"
      />
      <Breadcrumb className="min-w-0 flex-1">
        <BreadcrumbList className="flex-nowrap">
          {trail.map((c, i) => (
            <Fragment key={i}>
              <BreadcrumbItem className="min-w-0">
                {i === trail.length - 1 ? (
                  <BreadcrumbPage className="truncate">{c.label}</BreadcrumbPage>
                ) : c.to ? (
                  <BreadcrumbLink className="truncate" render={<RouterLink to={c.to} />}>
                    {c.label}
                  </BreadcrumbLink>
                ) : (
                  <span className="truncate">{c.label}</span>
                )}
              </BreadcrumbItem>
              {i < trail.length - 1 && <BreadcrumbSeparator />}
            </Fragment>
          ))}
        </BreadcrumbList>
      </Breadcrumb>
      {session.insecure2fa && (
        <RouterLink
          to="/settings#security"
          title={t("shell.insecure2faHint")}
          aria-label={t("shell.insecure2fa")}
          className="text-warning-fg inline-flex shrink-0 items-center gap-1.5 rounded-sm text-sm font-medium underline-offset-4 outline-none hover:underline focus-visible:ring-3 focus-visible:ring-ring/50"
        >
          <TriangleAlert className="size-4" />
          <span className="hidden md:inline">{t("shell.insecure2fa")}</span>
        </RouterLink>
      )}
      <PickerButton
        aria-label={t("shell.search")}
        onClick={() => {
          setPalette(true);
        }}
        className="w-9 justify-start sm:w-60"
      >
        <Search className="text-muted-foreground" />
        <span className="text-muted-foreground hidden flex-1 text-left sm:inline">
          {t("shell.search")}
        </span>
        <Kbd className="hidden sm:inline-flex">{isMac ? "⌘K" : "Ctrl K"}</Kbd>
      </PickerButton>
      <JobsPopover />
      <Button variant="ghost" size="icon" title={t("nav.theme")} onClick={theme.toggle}>
        {theme.resolved === "dark" ? <Sun /> : <Moon />}
      </Button>
      <NotificationsPopover />
      <CommandPalette open={palette} onOpenChange={setPalette} />
    </header>
  );
}
