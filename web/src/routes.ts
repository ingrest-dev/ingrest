import { alertsQuery } from "@/components/alerts/alerts";
import { queries } from "@/queries";
import { parseSearch, stringifySearch } from "@/lib/nav";

type Loads = (params: Record<string, string>) => { queryKey: readonly unknown[] }[];

export interface PageRoute {
  path: string;
  page: string;
  title?: string;
  parent?: { title: string; to: string };
  bleed?: boolean;
  load?: Loads;
}

export interface RedirectRoute {
  path: string;
  redirect: string;
  keepHash?: boolean;
}

const containers = { title: "nav.containers", to: "/containers" };

export const pages: PageRoute[] = [
  {
    path: "/",
    page: "DashboardPage",
    title: "nav.dashboard",
    load: () => [queries.sites(), queries.certificates()],
  },
  {
    path: "/sites",
    page: "SitesPage",
    title: "nav.sites",
    load: () => [queries.sites(), queries.certificates()],
  },
  {
    path: "/sites/$id",
    page: "SiteEditPage",
    parent: { title: "nav.sites", to: "/sites" },
    bleed: true,
    load: (p) => [
      queries.site(p.id),
      queries.sites(),
      queries.certificates(),
      queries.vulnResponses(),
    ],
  },
  {
    path: "/certificates",
    page: "CertificatesPage",
    title: "nav.certificates",
    load: () => [queries.certificates(), queries.dnsCredentials()],
  },
  { path: "/shield", page: "ShieldPage", title: "nav.shield", load: () => [queries.shield()] },
  { path: "/deploy", page: "DeployPage", title: "nav.deploy", load: () => [queries.apps()] },
  {
    path: "/deploy/$id",
    page: "DeployAppPage",
    parent: { title: "nav.deploy", to: "/deploy" },
    bleed: true,
    load: () => [queries.apps()],
  },
  {
    path: "/containers",
    page: "ContainersPage",
    title: "nav.containers",
    load: () => [queries.containers()],
  },
  {
    path: "/images",
    page: "ImagesPage",
    title: "nav.images",
    parent: containers,
    load: () => [queries.images()],
  },
  {
    path: "/stacks",
    page: "StacksPage",
    title: "nav.stacks",
    parent: containers,
    load: () => [queries.stacks()],
  },
  {
    path: "/networks",
    page: "NetworksPage",
    title: "nav.networks",
    parent: containers,
    load: () => [queries.networks()],
  },
  {
    path: "/volumes",
    page: "VolumesPage",
    title: "nav.volumes",
    parent: containers,
    load: () => [queries.volumes()],
  },
  { path: "/container-events", page: "EventsPage", title: "nav.events", parent: containers },
  {
    path: "/library",
    page: "LibraryPage",
    title: "nav.library",
    load: () => [queries.libraryApps(), queries.libraryInstalls()],
  },
  {
    path: "/webserver",
    page: "WebServerPage",
    title: "nav.webServer",
    parent: { title: "nav.sites", to: "/sites" },
    load: () => [queries.webServer()],
  },
  { path: "/files", page: "FilesPage", title: "nav.files", bleed: true },
  { path: "/terminal", page: "TerminalPage", title: "nav.terminal", bleed: true },
  {
    path: "/database",
    page: "DatabasesPage",
    title: "nav.databases",
    load: () => [queries.postgres()],
  },
  {
    path: "/database/$id",
    page: "DatabaseInstancePage",
    parent: { title: "nav.databases", to: "/database" },
    bleed: true,
    load: () => [queries.postgres()],
  },
  { path: "/backups", page: "BackupsPage", title: "nav.backups", load: () => [queries.backups()] },
  {
    path: "/backups/restore",
    page: "PanelRestorePage",
    title: "backups.panelRestore.title",
    parent: { title: "nav.backups", to: "/backups" },
  },
  { path: "/metrics", page: "MetricsPage", title: "nav.metrics" },
  { path: "/logs", page: "LogsPage", title: "nav.logs", bleed: true },
  { path: "/disk", page: "DiskPage", title: "nav.disk", load: () => [queries.disk()] },
  {
    path: "/outbound",
    page: "OutboundPage",
    title: "nav.outbound",
    load: () => [queries.outbound()],
  },
  { path: "/dns", page: "DnsPage", title: "nav.dns", load: () => [queries.outbound()] },
  { path: "/alerts", page: "AlertsPage", title: "nav.alerts", load: () => [alertsQuery()] },
  {
    path: "/vulns",
    page: "VulnsPage",
    title: "nav.vulns",
    load: () => [queries.vulns(), queries.vulnAdvisories()],
  },
  { path: "/runtime", page: "RuntimePage", title: "nav.runtime", load: () => [queries.runtime()] },
  {
    path: "/mesh",
    page: "MeshPage",
    title: "nav.mesh",
    load: () => [queries.mesh(), queries.meshPeers()],
  },
  {
    path: "/processes",
    page: "ProcessesPage",
    title: "nav.processes",
    load: () => [queries.processes()],
  },
  { path: "/cron", page: "CronPage", title: "nav.cron", load: () => [queries.cron()] },
  { path: "/updates", page: "UpdatesPage", title: "nav.updates", load: () => [queries.updates()] },
  { path: "/jobs", page: "JobsPage", title: "nav.jobs" },
  { path: "/jobs/$id", page: "JobPage", parent: { title: "nav.jobs", to: "/jobs" } },
  {
    path: "/firewall",
    page: "FirewallPage",
    title: "nav.firewall",
    load: () => [queries.firewall()],
  },
  { path: "/audit", page: "AuditPage", title: "nav.audit" },
  { path: "/tokens", page: "TokensPage", title: "nav.api", load: () => [queries.tokens()] },
  { path: "/ui", page: "UiPage", title: "nav.ui" },
  {
    path: "/api-reference",
    page: "ApiReferencePage",
    title: "nav.apiReference",
    bleed: true,
    parent: { title: "nav.api", to: "/tokens" },
  },
  { path: "/nodes", page: "NodesPage", title: "nav.nodes" },
  { path: "/settings", page: "SettingsPage", title: "nav.settings" },
];

export function redirectHref(r: RedirectRoute, hash: string): string {
  return r.keepHash && hash ? r.redirect.replace(/#.*$/, `#${hash}`) : r.redirect;
}

export const redirects: RedirectRoute[] = [
  { path: "/config", redirect: "/webserver#history" },
  { path: "/engine", redirect: "/settings#defaults" },
  { path: "/registries", redirect: "/settings#registries" },
  { path: "/container-settings", redirect: "/settings#runtimes", keepHash: true },
  { path: "/ssh", redirect: "/settings#ssh" },
  { path: "/account", redirect: "/settings" },
];

export const publicPages = ["/setup", "/login"];

export function legacyPostgresHref(searchStr: string, hash: string): string {
  const query = parseSearch(searchStr);
  const id = query.i;
  delete query.i;
  const tail = `${stringifySearch(query)}${hash ? `#${hash.replace(/^#/, "")}` : ""}`;
  return id ? `/database/${encodeURIComponent(id)}${tail}` : `/database${tail}`;
}
