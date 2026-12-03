import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { RouterLink } from "@/lib/nav";
import { Check, ChevronsUpDown, Server, Settings2 } from "lucide-react";
import type { NodeItem } from "@/api/gen";
import StatusDot from "@/components/StatusDot";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/kit/dropdown-menu";
import { SidebarMenu, SidebarMenuButton, SidebarMenuItem } from "@/components/ui/sidebar";
import { nodeLabel, useCurrentNode, useNode } from "@/composables/node";
import { useNodes, useNodeTitle, useSwitchNode } from "@/composables/nodeSwitch";

export default function NodeSwitcher() {
  const { t } = useTranslation();
  const currentNode = useNode();
  const node = useCurrentNode();
  const nodes = useNodes();
  const switchNode = useSwitchNode();
  const title = useNodeTitle();
  const hostLine = (() => {
    const h = node.data?.host;
    return h
      ? [h.platform && `${h.platform} ${h.version}`.trim(), h.arch].filter(Boolean).join(" · ")
      : "";
  })();
  function line(n: NodeItem) {
    if (n.remote && !n.online) return n.error || t("nodes.offline");
    const host = n.host.hostname === nodeLabel(n) ? "" : n.host.hostname;
    return [host, n.address].filter(Boolean).join(" · ");
  }
  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <DropdownMenu>
          <DropdownMenuTrigger
            render={
              <SidebarMenuButton
                size="lg"
                aria-label={title}
                title={title}
                className="data-popup-open:bg-sidebar-accent data-popup-open:text-sidebar-accent-foreground group-data-[collapsible=icon]:justify-center"
              />
            }
          >
            <Server className="text-muted-foreground" />
            <span
              aria-hidden={!node.data || undefined}
              className={cn([
                "grid flex-1 text-left leading-tight group-data-[collapsible=icon]:hidden",
                node.data && "fade-in",
              ])}
            >
              <span
                className={cn([
                  "truncate text-xs font-semibold",
                  !node.data && "bg-muted w-24 rounded text-transparent",
                ])}
              >
                {node.data ? title : "\u00a0"}
              </span>
              <span
                className={cn([
                  "truncate text-xs",
                  node.data ? "text-muted-foreground" : "bg-muted w-32 rounded text-transparent",
                ])}
              >
                {(node.data && hostLine) || "\u00a0"}
              </span>
            </span>
            <ChevronsUpDown className="text-muted-foreground ml-auto group-data-[collapsible=icon]:hidden" />
          </DropdownMenuTrigger>
          <DropdownMenuContent
            align="start"
            side="bottom"
            sideOffset={4}
            className="w-(--anchor-width) min-w-60 rounded-lg"
          >
            <DropdownMenuGroup>
              <DropdownMenuLabel className="text-muted-foreground flex items-center gap-3 text-xs font-medium">
                <span className="shrink-0">{t("nodes.title")}</span>
                {node.data?.version && (
                  <span
                    data-slot="node-version"
                    title={`ingrest ${node.data.version}`}
                    className="text-muted-foreground/70 ml-auto min-w-0 truncate font-mono text-xs font-normal"
                  >
                    {node.data.version}
                  </span>
                )}
              </DropdownMenuLabel>
              {(nodes.data ?? []).map((n) => (
                <DropdownMenuItem
                  key={n.id}
                  onClick={() => {
                    void switchNode(n.id);
                  }}
                  className="gap-2"
                >
                  <StatusDot tone={n.online ? "ok" : "err"} />
                  <span className="flex min-w-0 flex-1 flex-col leading-tight">
                    <span className="truncate text-xs font-medium">{nodeLabel(n)}</span>
                    <span className="text-muted-foreground truncate text-xs">{line(n)}</span>
                  </span>
                  {n.id === currentNode && <Check className="size-4" />}
                </DropdownMenuItem>
              ))}
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuItem render={<RouterLink to="/nodes" />}>
              <Settings2 />
              {t("nodes.manage")}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarMenuItem>
    </SidebarMenu>
  );
}
