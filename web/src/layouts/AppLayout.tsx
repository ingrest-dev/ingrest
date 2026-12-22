import { useEffect, useEffectEvent } from "react";
import { useTranslation } from "react-i18next";
import { Outlet, useMatches } from "@tanstack/react-router";
import NodeCompatAlert from "@/components/nodes/NodeCompatAlert";
import AppHeader from "@/components/shell/AppHeader";
import AppSidebar from "@/components/shell/AppSidebar";
import BottomNav from "@/components/shell/BottomNav";
import RouteProgress from "@/components/shell/RouteProgress";
import SectionTabs from "@/components/shell/SectionTabs";
import { sectionTabs } from "@/components/shell/nav";
import PanelUpdateDialog from "@/components/updates/PanelUpdateDialog";
import { SidebarInset, SidebarProvider } from "@/components/ui/sidebar";
import { usePageTransition } from "@/composables/navigation";
import { currentNode, LOCAL_NODE, useNode } from "@/composables/node";
import { usePanelTitle, useSwitchNode } from "@/composables/nodeSwitch";
import { startRealtime, stopRealtime, useLiveInvalidate } from "@/composables/realtime";
import { endSession } from "@/composables/signOut";
import { notifyError } from "@/composables/feedback";
import { useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";

export default function AppLayout() {
  const router = useRouter();
  const { t } = useTranslation();
  const node = useNode();
  const matches = useMatches();
  const bleed = !!matches[matches.length - 1]?.staticData?.bleed;
  const switchNode = useSwitchNode();

  useEffect(() => {
    startRealtime();
    return () => stopRealtime();
  }, []);
  useLiveInvalidate();
  usePanelTitle();

  const onSessionEnded = useEffectEvent(() => endSession(router.replace));
  const onNodeGone = useEffectEvent(() => {
    if (currentNode.get() === LOCAL_NODE) return;
    notifyError(new Error(t("nodes.gone")));
    void switchNode(LOCAL_NODE, "/");
  });
  const onNodeRefused = useEffectEvent(() => {
    if (currentNode.get() === LOCAL_NODE) return;
    notifyError(new Error(t("nodes.refused")));
    void switchNode(LOCAL_NODE, "/");
  });
  useEffect(() => {
    const ended = () => onSessionEnded();
    const gone = () => onNodeGone();
    const refused = () => onNodeRefused();
    window.addEventListener("ingrest:session-ended", ended);
    window.addEventListener("ingrest:node-gone", gone);
    window.addEventListener("ingrest:node-refused", refused);
    return () => {
      window.removeEventListener("ingrest:session-ended", ended);
      window.removeEventListener("ingrest:node-gone", gone);
      window.removeEventListener("ingrest:node-refused", refused);
    };
  }, []);

  const page = usePageTransition();

  return (
    <>
      <RouteProgress />
      <SidebarProvider>
        <AppSidebar />
        <SidebarInset className="min-w-0">
          <AppHeader />
          <SectionTabs />
          {bleed ? (
            <div
              key={`${node}:${page.path}`}
              data-entry={page.entry}
              aria-busy={page.dim || undefined}
              className={cn(
                "page-in flex min-h-0 w-full flex-col transition-opacity duration-200",
                sectionTabs(page.path) ? "h-[calc(100svh-6.25rem)]" : "h-[calc(100svh-3.5rem)]",
                page.dim && "opacity-60",
              )}
            >
              <Outlet />
            </div>
          ) : (
            <div
              key={`${node}:${page.path}`}
              data-entry={page.entry}
              aria-busy={page.dim || undefined}
              className={cn(
                "page page-in flex w-full flex-col gap-6 p-4 pb-[calc(1rem+var(--bottom-nav,0px))] transition-opacity duration-200 md:p-6 lg:p-8",
                page.dim && "opacity-60",
              )}
            >
              <NodeCompatAlert />
              <Outlet />
            </div>
          )}
        </SidebarInset>
        <BottomNav />
      </SidebarProvider>
      <PanelUpdateDialog />
    </>
  );
}
