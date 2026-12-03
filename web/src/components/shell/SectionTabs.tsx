import { useRoute, RouterLink } from "@/lib/nav";
import { Dynamic } from "@/lib/dynamic";
import { tx } from "@/i18n";
import { Tabs, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { isActive, sectionTabs } from "./nav";

export default function SectionTabs() {
  const route = useRoute();
  const tabs = sectionTabs(route.path);
  const active = tabs?.find((x) => isActive(route.path, x.to))?.to;
  return (
    tabs && (
      <Tabs value={active} hold={false} className="shrink-0 px-4 pt-3 md:px-6 lg:px-8">
        <TabsList variant="line">
          {tabs.map((x) => (
            <TabsTrigger
              key={x.to}
              value={x.to}
              render={<RouterLink to={x.to} />}
              nativeButton={false}
            >
              <Dynamic is={x.icon} />
              {tx(x.label)}
            </TabsTrigger>
          ))}
        </TabsList>
      </Tabs>
    )
  );
}
