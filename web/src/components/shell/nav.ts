import {
  History,
  ArrowUpRight,
  Server,
  Waypoints,
  ChartPie,
  FileClock,
  ScanEye,
  ScrollText,
  Activity,
  Archive,
  Bell,
  BookOpen,
  BrickWall,
  Bug,
  CalendarClock,
  CircleArrowUp,
  Boxes,
  Container,
  Cpu,
  Database,
  Folder,
  GitBranch,
  HardDrive,
  Layers,
  Network,
  SlidersHorizontal,
  Globe,
  KeyRound,
  LayoutDashboard,
  LibraryBig,
  ListChecks,
  PanelsTopLeft,
  Settings,
  ShieldCheck,
  ShieldHalf,
  SquareTerminal,
  type LucideIcon,
} from "lucide-react";

export interface NavItem {
  to: string;
  label: string;
  icon: LucideIcon;
  badge?: "alerts" | "updates";
  keywords?: string;
  tabs?: NavItem[];
  match?: string[];
}

export interface NavGroup {
  label?: string;
  items: NavItem[];
}

export const navGroups: NavGroup[] = [
  {
    items: [
      { to: "/", label: "nav.dashboard", icon: LayoutDashboard },
      {
        to: "/sites",
        label: "nav.sites",
        icon: PanelsTopLeft,
        match: ["/webserver"],
        tabs: [
          { to: "/sites", label: "nav.sites", icon: PanelsTopLeft },
          { to: "/certificates", label: "nav.certificates", icon: ShieldCheck },
        ],
      },
    ],
  },
  {
    label: "nav.groupSecurity",
    items: [
      {
        to: "/shield",
        label: "nav.shield",
        icon: ShieldHalf,
        tabs: [
          { to: "/shield", label: "nav.shield", icon: ShieldHalf, keywords: "nav.keywords.shield" },
          { to: "/vulns", label: "nav.vulns", icon: Bug, keywords: "nav.keywords.vulns" },
          {
            to: "/runtime",
            label: "nav.runtime",
            icon: ScanEye,
            keywords: "nav.keywords.runtime",
          },
        ],
      },
      {
        to: "/firewall",
        label: "nav.firewall",
        icon: BrickWall,
        tabs: [
          { to: "/firewall", label: "nav.firewall", icon: BrickWall },
          {
            to: "/outbound",
            label: "nav.outbound",
            icon: ArrowUpRight,
            keywords: "nav.keywords.outbound",
          },
          { to: "/dns", label: "nav.dns", icon: Globe, keywords: "nav.keywords.dns" },
        ],
      },
    ],
  },
  {
    label: "nav.groupApps",
    items: [
      {
        to: "/deploy",
        label: "nav.deploy",
        icon: GitBranch,
        tabs: [
          { to: "/deploy", label: "nav.apps", icon: GitBranch, keywords: "nav.deploy" },
          { to: "/library", label: "nav.library", icon: LibraryBig },
        ],
      },
      {
        to: "/containers",
        label: "nav.containers",
        icon: Container,
        tabs: [
          { to: "/containers", label: "nav.containers", icon: Container },
          { to: "/stacks", label: "nav.stacks", icon: Boxes },
          { to: "/images", label: "nav.images", icon: Layers },
          { to: "/networks", label: "nav.networks", icon: Network },
          { to: "/volumes", label: "nav.volumes", icon: HardDrive },
          { to: "/container-events", label: "nav.events", icon: Activity },
        ],
      },
    ],
  },
  {
    label: "nav.groupData",
    items: [
      {
        to: "/database",
        label: "nav.databases",
        icon: Database,
        keywords: "nav.keywords.databases",
      },
      { to: "/backups", label: "nav.backups", icon: Archive },
    ],
  },
  {
    label: "nav.groupMonitoring",
    items: [
      {
        to: "/metrics",
        label: "nav.metrics",
        icon: Activity,
        tabs: [
          { to: "/metrics", label: "nav.metricsOverview", icon: Activity },
          { to: "/disk", label: "nav.disk", icon: ChartPie },
        ],
      },
      {
        to: "/logs",
        label: "nav.logs",
        icon: ScrollText,
        tabs: [
          { to: "/logs", label: "nav.serverLogs", icon: ScrollText },
          { to: "/audit", label: "nav.audit", icon: FileClock },
          { to: "/jobs", label: "nav.jobs", icon: ListChecks },
        ],
      },
      { to: "/alerts", label: "nav.alerts", icon: Bell, badge: "alerts" },
    ],
  },
  {
    label: "nav.groupSystem",
    items: [
      { to: "/files", label: "nav.files", icon: Folder },
      { to: "/terminal", label: "nav.terminal", icon: SquareTerminal },
      {
        to: "/cron",
        label: "nav.cron",
        icon: CalendarClock,
        tabs: [
          { to: "/cron", label: "nav.cron", icon: CalendarClock },
          { to: "/processes", label: "nav.processes", icon: Cpu },
        ],
      },
      {
        to: "/updates",
        label: "nav.updates",
        icon: CircleArrowUp,
        badge: "updates",
        keywords: "nav.keywords.updates",
      },
      {
        to: "/settings",
        label: "nav.settings",
        icon: Settings,
      },
    ],
  },
];

const navHidden: NavItem[] = [
  {
    to: "/nodes",
    label: "nav.nodes",
    icon: Server,
    tabs: [
      { to: "/nodes", label: "nav.nodes", icon: Server },
      { to: "/mesh", label: "nav.mesh", icon: Waypoints },
    ],
  },
  { to: "/tokens", label: "nav.api", icon: KeyRound },
  { to: "/settings#runtimes", label: "nav.containerSettings", icon: SlidersHorizontal },
  { to: "/webserver", label: "nav.webServer", icon: Globe, keywords: "nav.keywords.webServer" },
  { to: "/api-reference", label: "nav.apiReference", icon: BookOpen },
  { to: "/backups/restore", label: "nav.panelRestore", icon: History },
];

const allItems = () => [...navGroups.flatMap((g) => g.items), ...navHidden];

export function navPages(): NavItem[] {
  return allItems().flatMap((i) => i.tabs ?? [i]);
}

export function isActive(path: string, to: string) {
  return to === "/" ? path === "/" : path === to || path.startsWith(`${to}/`);
}

export function itemActive(path: string, item: NavItem) {
  return [item.to, ...(item.match ?? []), ...(item.tabs ?? []).map((x) => x.to)].some((to) =>
    isActive(path, to),
  );
}

export function sectionTabs(path: string): NavItem[] | undefined {
  return allItems().find((i) => i.tabs?.some((x) => x.to === path))?.tabs;
}
