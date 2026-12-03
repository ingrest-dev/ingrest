import { RouterLink, useTargetPath } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { tx } from "@/i18n";
import { Dynamic } from "@/lib/dynamic";
import BrandMark from "@/components/BrandMark";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarRail,
} from "@/components/ui/sidebar";
import { useFiringCount } from "@/components/alerts/alerts";
import { useUpdatesCount } from "@/components/updates/updates";
import { itemActive, navGroups } from "./nav";
import NodeSwitcher from "./NodeSwitcher";
import UserMenu from "./UserMenu";

export default function AppSidebar() {
  const path = useTargetPath();
  const firing = useFiringCount();
  const updates = useUpdatesCount();
  const badges = {
    alerts: firing,
    updates,
  };
  return (
    <Sidebar collapsible="icon">
      <SidebarHeader className="gap-1">
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton
              size="lg"
              tooltip="Ingrest"
              className="hover:bg-transparent"
              render={<RouterLink to="/" />}
            >
              <span className="flex size-8 shrink-0 items-center justify-center">
                <BrandMark size={24} />
              </span>
              <span className="text-lg font-semibold tracking-tight">Ingrest</span>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
        <NodeSwitcher />
      </SidebarHeader>
      <SidebarContent className="scroll-py-1 gap-0">
        {navGroups.map((g, i) => (
          <SidebarGroup key={i} className={cn("py-1", i === 0 && "pt-2")}>
            {g.label && <SidebarGroupLabel className="h-7">{tx(g.label)}</SidebarGroupLabel>}
            <SidebarMenu className="gap-0.5">
              {g.items.map((item) => (
                <SidebarMenuItem key={item.to}>
                  <SidebarMenuButton
                    tooltip={tx(item.label)}
                    isActive={itemActive(path, item)}
                    render={<RouterLink to={item.to} />}
                  >
                    <Dynamic is={item.icon} />
                    <span>{tx(item.label)}</span>
                  </SidebarMenuButton>
                  {item.badge && !!badges[item.badge] && (
                    <SidebarMenuBadge>{badges[item.badge]}</SidebarMenuBadge>
                  )}
                </SidebarMenuItem>
              ))}
            </SidebarMenu>
          </SidebarGroup>
        ))}
      </SidebarContent>
      <SidebarFooter>
        <UserMenu />
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  );
}
