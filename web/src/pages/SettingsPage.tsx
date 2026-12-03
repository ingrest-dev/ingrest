import { useEffect, useEffectEvent } from "react";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import {
  Bomb,
  Boxes,
  Cog,
  Container,
  Gauge,
  Globe,
  Info,
  Key,
  KeyRound,
  MapPin,
  MemoryStick,
  MonitorSmartphone,
  Server,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Terminal,
  UserRound,
  Users,
} from "lucide-react";
import PageHeader from "@/components/PageHeader";
import SideTabs from "@/components/SideTabs";
import ContainerDefaults from "@/components/containers/ContainerDefaults";
import EngineDaemons from "@/components/containers/EngineDaemons";
import RootlessSettings from "@/components/containers/RootlessSettings";
import RuntimesCard from "@/components/containers/RuntimesCard";
import SettingsAbout from "@/components/settings/SettingsAbout";
import SettingsAi from "@/components/settings/SettingsAi";
import SettingsCrashes from "@/components/settings/SettingsCrashes";
import SettingsGeoip from "@/components/settings/SettingsGeoip";
import SettingsPanel from "@/components/settings/SettingsPanel";
import SettingsProfile from "@/components/settings/SettingsProfile";
import SettingsRegistries from "@/components/settings/SettingsRegistries";
import SettingsSecurity from "@/components/settings/SettingsSecurity";
import SettingsServices from "@/components/settings/SettingsServices";
import SettingsSessions from "@/components/settings/SettingsSessions";
import SettingsSwap from "@/components/settings/SettingsSwap";
import SettingsSystem from "@/components/settings/SettingsSystem";
import SettingsTuning from "@/components/settings/SettingsTuning";
import SshKeys from "@/components/ssh/SshKeys";
import SshPendingBar from "@/components/ssh/SshPendingBar";
import SshServer from "@/components/ssh/SshServer";
import { TabsContent } from "@/components/kit/tabs";
import { useCrumbs } from "@/composables/crumbs";
import { tx } from "@/i18n";

const settingsSections = [
  { value: "profile", group: "account", icon: UserRound, component: SettingsProfile },
  { value: "security", group: "account", icon: ShieldCheck, component: SettingsSecurity },
  { value: "sessions", group: "account", icon: MonitorSmartphone, component: SettingsSessions },
  { value: "panel", group: "panel", icon: Globe, component: SettingsPanel },
  { value: "ai", group: "panel", icon: Sparkles, component: SettingsAi },
  { value: "geoip", group: "panel", icon: MapPin, component: SettingsGeoip },
  { value: "crashes", group: "panel", icon: Bomb, component: SettingsCrashes },
  { value: "about", group: "panel", icon: Info, component: SettingsAbout },
  { value: "system", group: "server", icon: Server, component: SettingsSystem },
  {
    value: "services",
    group: "server",
    label: "settings.services.title",
    icon: Cog,
    component: SettingsServices,
  },
  {
    value: "swap",
    group: "server",
    label: "settings.swap.title",
    icon: MemoryStick,
    component: SettingsSwap,
  },
  {
    value: "tuning",
    group: "server",
    label: "settings.tuning.title",
    icon: Gauge,
    component: SettingsTuning,
  },
  { value: "ssh", group: "ssh", icon: Terminal, component: SshServer },
  {
    value: "ssh-keys",
    group: "ssh",
    label: "settings.sections.sshKeys",
    icon: Key,
    component: SshKeys,
  },
  {
    value: "runtimes",
    group: "docker",
    label: "engine.tabs.runtimes",
    icon: Boxes,
    component: RuntimesCard,
  },
  {
    value: "users",
    group: "docker",
    label: "engine.tabs.users",
    icon: Users,
    component: RootlessSettings,
  },
  {
    value: "defaults",
    group: "docker",
    label: "engine.tabs.defaults",
    icon: Container,
    component: ContainerDefaults,
  },
  {
    value: "daemons",
    group: "docker",
    label: "engine.tabs.daemons",
    icon: SlidersHorizontal,
    component: EngineDaemons,
  },
  {
    value: "registries",
    group: "docker",
    label: "engine.tabs.registries",
    icon: KeyRound,
    component: SettingsRegistries,
  },
] as const;

const sectionLabel = (s: (typeof settingsSections)[number]) =>
  tx("label" in s ? s.label : `settings.sections.${s.value}`);

type Props = Record<string, never>;
export default function SettingsPage(_props: Props) {
  const sections = settingsSections;
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const moved: Record<string, string> = {
    "#audit": "/audit",
    "#updates": "/updates",
  };
  const target = moved[route.hash];
  const redirect = useEffectEvent((to: string) => void router.replace(to));
  useEffect(() => {
    if (target) redirect(target);
  }, [target]);
  const current = sections.find((s) => s.value === route.hash.slice(1)) ?? sections[0];
  useCrumbs([sectionLabel(current)]);
  const items = sections.map((s) => ({
    value: s.value as string,
    icon: s.icon,
    label: sectionLabel(s),
    group: tx(`settings.groups.${s.group}`),
  }));
  function select(value: string) {
    void router.replace({
      hash: `#${value}`,
    });
  }
  return (
    <>
      <PageHeader title={t("settings.title")} subtitle={t("settings.subtitle")} />
      <SideTabs value={current.value as string} items={items} onValueChange={select}>
        {sections.map((s) => (
          <TabsContent
            key={s.value}
            value={s.value}
            className="flex max-w-[760px] min-w-0 flex-col gap-6 text-sm"
          >
            <s.component />
          </TabsContent>
        ))}
      </SideTabs>
      {current.group === "ssh" ? <SshPendingBar /> : null}
    </>
  );
}
