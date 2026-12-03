import { useTranslation } from "react-i18next";
import { Dynamic } from "@/lib/dynamic";
import { Database, Layers, ShieldAlert } from "lucide-react";
import { Tabs as TabsPrimitive } from "@base-ui/react/tabs";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import VulnImagesSettings from "./VulnImagesSettings";
import VulnResponseSettings from "./VulnResponseSettings";
import VulnSourcesSettings from "./VulnSourcesSettings";

export type VulnSettingsTab = "sources" | "images" | "responses";
type Props = {
  tab: VulnSettingsTab | undefined;
  onTabChange?: (value: VulnSettingsTab | undefined) => void;
};
export default function VulnSettingsSheet({ tab, onTabChange }: Props) {
  const { t } = useTranslation();
  const open = !!tab;
  const setOpen = (v: boolean) => {
    if (!v) onTabChange?.(undefined);
  };
  const current = tab ?? "sources";
  const setCurrent = (v: string) => {
    onTabChange?.(v as VulnSettingsTab);
  };
  const items = [
    {
      value: "sources" as const,
      label: t("vulns.settings.sources"),
      icon: Database,
    },
    {
      value: "images" as const,
      label: t("vulns.settings.images"),
      icon: Layers,
    },
    {
      value: "responses" as const,
      label: t("vulns.settings.responses"),
      icon: ShieldAlert,
    },
  ];
  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetContent size="xl">
        <SheetHeader>
          <SheetTitle>{t("vulns.settings.title")}</SheetTitle>
          <SheetDescription>{t("vulns.settings.subtitle")}</SheetDescription>
        </SheetHeader>
        <TabsPrimitive.Root
          value={current}
          onValueChange={setCurrent}
          orientation="vertical"
          className="grid min-h-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[auto_minmax(0,1fr)] md:grid-cols-[200px_minmax(0,1fr)] md:grid-rows-1"
        >
          <TabsPrimitive.List
            activateOnFocus
            className="flex scroll-px-3 gap-1 overflow-x-auto border-b p-3 [scrollbar-width:none] md:flex-col md:border-r md:border-b-0"
          >
            {items.map((x) => (
              <TabsPrimitive.Tab
                key={x.value}
                value={x.value}
                className="text-muted-foreground hover:bg-muted/60 hover:text-foreground data-active:bg-muted data-active:text-foreground flex shrink-0 items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left text-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50 data-active:font-medium"
              >
                <Dynamic is={x.icon} className="size-4 shrink-0" />
                {x.label}
              </TabsPrimitive.Tab>
            ))}
          </TabsPrimitive.List>
          {items.map((x) => (
            <TabsPrimitive.Panel
              key={x.value}
              value={x.value}
              className="min-h-0 overflow-y-auto text-sm outline-none [&[inert]]:hidden"
            >
              {x.value === "sources" ? (
                <VulnSourcesSettings />
              ) : x.value === "images" ? (
                <VulnImagesSettings />
              ) : (
                <VulnResponseSettings />
              )}
            </TabsPrimitive.Panel>
          ))}
        </TabsPrimitive.Root>
      </SheetContent>
    </Sheet>
  );
}
