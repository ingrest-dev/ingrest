import { useBlocker } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Dynamic } from "@/lib/dynamic";
import { Archive, Copy, FileCode2, Gauge, History, Network, ShieldCheck } from "lucide-react";
import { Tabs } from "@base-ui/react/tabs";
import type { PgInstance } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import PgConfig from "./PgConfig";
import PgHbaSettings from "./PgHbaSettings";
import PgPendingAlert from "./PgPendingAlert";
import PgPitrSettings from "./PgPitrSettings";
import PgPoolerSettings from "./PgPoolerSettings";
import { isStandby } from "./pg";
import PgReplicationSettings from "./PgReplicationSettings";
import PgSettings from "./PgSettings";
import PgVersion from "./PgVersion";

export type PgSettingsTab =
  | "version"
  | "tuning"
  | "config"
  | "pitr"
  | "pooler"
  | "replication"
  | "access";
type Props = {
  instance: PgInstance;
} & { tab: PgSettingsTab | undefined; onTabChange?: (value: PgSettingsTab | undefined) => void };
export default function PgSettingsSheet({ instance, tab, onTabChange }: Props) {
  const { t } = useTranslation();
  const managed = instance.kind === "managed";
  const primary = managed && !isStandby(instance);
  const items = [
    ...(managed
      ? [
          {
            value: "version" as const,
            label: t("postgres.settings.nav.version"),
            icon: History,
          },
        ]
      : []),
    {
      value: "tuning" as const,
      label: t("postgres.settings.nav.tuning"),
      icon: Gauge,
    },
    ...(managed
      ? [
          {
            value: "config" as const,
            label: t("postgres.settings.nav.config"),
            icon: FileCode2,
          },
        ]
      : []),
    ...(primary
      ? [
          {
            value: "pitr" as const,
            label: t("postgres.tabs.pitr"),
            icon: Archive,
          },
          {
            value: "pooler" as const,
            label: t("postgres.tabs.pooler"),
            icon: Network,
          },
          {
            value: "replication" as const,
            label: t("postgres.tabs.replication"),
            icon: Copy,
          },
        ]
      : []),
    ...(managed
      ? [
          {
            value: "access" as const,
            label: t("postgres.hba.title"),
            icon: ShieldCheck,
          },
        ]
      : []),
  ];
  const [dirty, setDirty] = useState(false);
  const [leaving, setLeaving] = useState<{
    to: PgSettingsTab | undefined;
  } | null>(null);
  function go(to: PgSettingsTab | undefined) {
    if (dirty)
      setLeaving({
        to,
      });
    else onTabChange?.(to);
  }
  function leave() {
    setDirty(false);
    onTabChange?.(leaving?.to);
    setLeaving(null);
  }
  function hold(to: PgSettingsTab | undefined) {
    if (!dirty) return true;
    setLeaving({
      to,
    });
    return false;
  }
  useBlocker({
    disabled: !dirty,
    enableBeforeUnload: false,
    shouldBlockFn: ({ current, next }) => {
      if (current.routeId !== next.routeId) return !hold(undefined);
      const from = (current.search as Record<string, unknown>).settings;
      const to = (next.search as Record<string, unknown>).settings;
      return from !== to && !hold(to as PgSettingsTab | undefined);
    },
  });
  const current = items.some((x) => x.value === tab) ? tab! : items[0]!.value;
  return (
    <>
      <Sheet
        open={!!tab}
        onOpenChange={(v) => {
          if (!v) go(undefined);
        }}
      >
        <SheetContent size="xl">
          <SheetHeader>
            <SheetTitle>
              {t("postgres.settings.title", {
                name: instance.name,
              })}
            </SheetTitle>
            <SheetDescription>{t("postgres.settings.subtitle")}</SheetDescription>
          </SheetHeader>
          <Tabs.Root
            value={current}
            onValueChange={(v) => go(v as PgSettingsTab)}
            orientation="vertical"
            className="grid min-h-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[auto_minmax(0,1fr)] md:grid-cols-[224px_minmax(0,1fr)] md:grid-rows-1"
          >
            <Tabs.List
              activateOnFocus
              className="flex scroll-px-3 gap-1 overflow-x-auto border-b p-3 [scrollbar-width:none] md:flex-col md:border-r md:border-b-0"
            >
              {items.map((x) => (
                <Tabs.Tab
                  key={x.value}
                  value={x.value}
                  className="text-muted-foreground hover:bg-muted/60 hover:text-foreground data-active:bg-muted data-active:text-foreground flex shrink-0 items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left text-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50 data-active:font-medium"
                >
                  <Dynamic is={x.icon} className="size-4 shrink-0" />
                  {x.label}
                </Tabs.Tab>
              ))}
            </Tabs.List>
            {items.map((x) => (
              <Tabs.Panel
                key={x.value}
                value={x.value}
                className={
                  x.value === "pitr" ||
                  x.value === "pooler" ||
                  x.value === "replication" ||
                  x.value === "access" ||
                  x.value === "tuning"
                    ? "flex min-h-0 flex-col text-sm outline-none [&[inert]]:hidden"
                    : "min-h-0 overflow-y-auto text-sm outline-none [&[inert]]:hidden"
                }
              >
                {x.value === "pitr" ? (
                  <PgPitrSettings instance={instance} onDirtyChange={setDirty}>
                    <PgPendingAlert instance={instance} />
                  </PgPitrSettings>
                ) : x.value === "pooler" ? (
                  <PgPoolerSettings instance={instance} onDirtyChange={setDirty}>
                    <PgPendingAlert instance={instance} />
                  </PgPoolerSettings>
                ) : x.value === "replication" ? (
                  <PgReplicationSettings
                    instance={instance}
                    onDirtyChange={setDirty}
                    onAccess={() => go("access")}
                  >
                    <PgPendingAlert instance={instance} />
                  </PgReplicationSettings>
                ) : x.value === "access" ? (
                  <PgHbaSettings instanceId={instance.id} onDirtyChange={setDirty}>
                    <PgPendingAlert instance={instance} />
                  </PgHbaSettings>
                ) : x.value === "tuning" ? (
                  <PgSettings instance={instance}>
                    <PgPendingAlert instance={instance} />
                  </PgSettings>
                ) : (
                  <SheetBody className="gap-4 p-5">
                    <PgPendingAlert instance={instance} />
                    {x.value === "version" ? (
                      <PgVersion instance={instance} />
                    ) : (
                      <PgConfig onDirtyChange={setDirty} instance={instance} />
                    )}
                  </SheetBody>
                )}
              </Tabs.Panel>
            ))}
          </Tabs.Root>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={!!leaving}
        title={t("postgres.config.leaveTitle")}
        message={current === "config" ? t("postgres.config.leaveHint") : undefined}
        action={t("common.dontSave")}
        onOpenChange={(v) => {
          if (!v) setLeaving(null);
        }}
        onConfirm={leave}
      />
    </>
  );
}
