import type { EngineUse, HostServices } from "@/api/gen";

export type ServiceAction = "start" | "stop" | "restart" | "reboot";
export type ServiceTarget = string;

export interface ServiceDialog {
  title: string;
  items: { key: string; params?: Record<string, string | number> }[];
  destructive: boolean;
  typed: boolean;
}

const K = "settings.services.dialog";

function engineItems(
  action: ServiceAction,
  list: EngineUse[],
  sites: number,
): ServiceDialog["items"] {
  const root = list.find((e) => !e.user);
  const users = list.filter((e) => e.user);
  const items: ServiceDialog["items"] = [];
  const stopping = action === "stop";
  if (root && stopping)
    items.push(
      root.live_restore
        ? { key: `${K}.stopLive`, params: { n: root.running } }
        : { key: `${K}.stopDown`, params: { sites } },
    );
  if (root && !stopping)
    items.push({
      key: root.live_restore ? `${K}.restartKept` : `${K}.restartOutage`,
      params: { n: root.running },
    });
  for (const e of users)
    items.push({
      key: stopping ? `${K}.stopUser` : `${K}.restartUser`,
      params: { user: e.user ?? "", n: e.running },
    });
  items.push({ key: stopping ? `${K}.staysStopped` : `${K}.comesBack` });
  return items;
}

export function serviceDialog(
  action: ServiceAction,
  target: ServiceTarget,
  facts: HostServices,
): ServiceDialog {
  const jobs = facts.jobs ? [{ key: `${K}.jobs`, params: { n: facts.jobs } }] : [];
  if (target === "panel") {
    if (action === "restart")
      return {
        title: `${K}.panelRestart`,
        items: [{ key: `${K}.panelDrop` }, ...jobs, { key: `${K}.comesBack` }],
        destructive: false,
        typed: false,
      };
    return {
      title: `${K}.panelStop`,
      items: [
        { key: `${K}.panelSites` },
        { key: `${K}.panelLoops` },
        ...jobs,
        { key: `${K}.panelNext` },
      ],
      destructive: true,
      typed: true,
    };
  }
  if (target === "server")
    return {
      title: `${K}.reboot`,
      items: [
        { key: `${K}.rebootDown` },
        ...jobs,
        { key: `${K}.rebootBack` },
        { key: `${K}.rebootManual` },
      ],
      destructive: true,
      typed: true,
    };
  const list = target === "all" ? facts.engines : facts.engines.filter((e) => e.runtime === target);
  return {
    title: action === "stop" ? `${K}.engineStop` : `${K}.engineRestart`,
    items: engineItems(action, list, facts.sites),
    destructive: action === "stop",
    typed: action === "stop",
  };
}
