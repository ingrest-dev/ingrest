import { useTranslation } from "react-i18next";
import { Tabs as TabsPrimitive } from "@base-ui/react/tabs";
import { ArrowUpCircle, CalendarClock, Package, Server } from "lucide-react";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { Dynamic } from "@/lib/dynamic";
import PolicySettings from "./PolicySettings";
import { OsSettings, PanelSettings, WebServerSettings } from "./SourceSettings";

export const SETTINGS_TABS = ["policy", "panel", "webserver", "os"] as const;
export type UpdateSettingsTab = (typeof SETTINGS_TABS)[number];

const icons = { policy: CalendarClock, panel: ArrowUpCircle, webserver: Server, os: Package };

type Props = {
  tab: UpdateSettingsTab | undefined;
  onTabChange: (value: UpdateSettingsTab | undefined) => void;
};
export default function UpdateSettingsSheet({ tab, onTabChange }: Props) {
  const { t } = useTranslation();
  return (
    <Sheet
      open={!!tab}
      onOpenChange={(v) => {
        if (!v) onTabChange(undefined);
      }}
    >
      <SheetContent size="xl">
        <SheetHeader>
          <SheetTitle>{t("updatesPage.settings.title")}</SheetTitle>
          <SheetDescription>{t("updatesPage.settings.subtitle")}</SheetDescription>
        </SheetHeader>
        <TabsPrimitive.Root
          value={tab ?? "policy"}
          onValueChange={(v) => onTabChange(v as UpdateSettingsTab)}
          orientation="vertical"
          className="grid min-h-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[auto_minmax(0,1fr)] md:grid-cols-[200px_minmax(0,1fr)] md:grid-rows-1"
        >
          <TabsPrimitive.List
            activateOnFocus
            className="flex scroll-px-3 gap-1 overflow-x-auto border-b p-3 [scrollbar-width:none] md:flex-col md:border-r md:border-b-0"
          >
            {SETTINGS_TABS.map((x) => (
              <TabsPrimitive.Tab
                key={x}
                value={x}
                className="text-muted-foreground hover:bg-muted/60 hover:text-foreground data-active:bg-muted data-active:text-foreground flex shrink-0 items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left text-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50 data-active:font-medium"
              >
                <Dynamic is={icons[x]} className="size-4 shrink-0" />
                {t(`updatesPage.settings.tabs.${x}`)}
              </TabsPrimitive.Tab>
            ))}
          </TabsPrimitive.List>
          {SETTINGS_TABS.map((x) => (
            <TabsPrimitive.Panel
              key={x}
              value={x}
              className="min-h-0 overflow-y-auto text-sm outline-none [&[inert]]:hidden"
            >
              {x === "policy" ? (
                <PolicySettings />
              ) : x === "panel" ? (
                <PanelSettings />
              ) : x === "webserver" ? (
                <WebServerSettings />
              ) : (
                <OsSettings />
              )}
            </TabsPrimitive.Panel>
          ))}
        </TabsPrimitive.Root>
      </SheetContent>
    </Sheet>
  );
}
