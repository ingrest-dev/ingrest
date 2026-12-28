import { keepPreviousData, queryOptions } from "@tanstack/react-query";
import type { OutboundRange } from "@/components/outbound/outbound";
import type { RuntimeRange } from "@/components/runtime/runtime";
import { setServerZone } from "@/composables/datetime";
import { LOCAL_NODE, NODE_HEADER } from "@/composables/node";
import { queryClient } from "@/queryClient";
import {
  getWebServerFiles,
  getWebServerKernel,
  getWebServerKernelDenials,
  getAccount,
  listSessions,
  getAppBuildCache,
  listGitHubBranches,
  getPgPoolerStats,
  getPanelAccess,
  getPanelLicenses,
  getPanelSystem,
  getOsAutoUpdates,
  getUpdates,
  getUpdatePolicy,
  getMcpSettings,
  listMcpApprovals,
  listMcpTools,
  listMcpWindows,
  listOAuthGrants,
  getContainerSettings,
  getEngineConfigs,
  getWebServer,
  getWebServerTuning,
  getLogStorage,
  getBackups,
  listBackupProviders,
  getDiskOverview,
  getFirewall,
  getGeoIp,
  getSsh,
  getExternalAddress,
  getHostInterfaces,
  getMesh,
  getOutbound,
  getOutboundSummary,
  getRootless,
  getRuntime,
  getRuntimeSettings,
  listRuntimeFindings,
  getVulns,
  listVulnAdvisories,
  listVulnResponses,
  getShield,
  getShieldOverview,
  getSite,
  listApps,
  listCertificates,
  listContainers,
  listCronJobs,
  listDnsCredentials,
  listImages,
  listLibraryApps,
  listLibraryInstalls,
  listMeshPeers,
  listOutboundDestinations,
  listOutboundNames,
  listOutboundPolicies,
  searchLogs,
  listOutboundQueries,
  type RawQuery,
  listOutboundRules,
  listNetworks,
  listPgInstances,
  listProcesses,
  listPgActivity,
  getPgPooler,
  getPgReplication,
  listPgPoolerPools,
  listPgDatabases,
  listPgDumps,
  listPgLinks,
  listPgRoles,
  listSites,
  listSiteRecommendations,
  listStacks,
  listTokens,
  listVolumes,
  getFail2Ban,
  getTerminalSettings,
  listTerminalCandidates,
  listTerminalUsers,
} from "@/api/gen";

export const SITE_LOG_LINES = 200;

function siteLogParams(name: string) {
  return { sources: ["web" as const], only: true, q: `who:=${name}` };
}

export const queries = {
  account: () =>
    queryOptions({ queryKey: ["account"], queryFn: async () => (await getAccount()).data }),
  sessions: () =>
    queryOptions({
      queryKey: ["sessions"],
      queryFn: async () => (await listSessions()).data.items,
    }),
  githubBranches: (repo: string) =>
    queryOptions({
      queryKey: ["github-app", "branches", repo],
      queryFn: async () => (await listGitHubBranches({ query: { repo } })).data.items,
    }),
  appBuildCache: () =>
    queryOptions({
      queryKey: ["apps", "build-cache"],
      queryFn: async () => (await getAppBuildCache()).data,
    }),
  pgDatabases: (id: string) =>
    queryOptions({
      queryKey: ["pg-databases", id],
      queryFn: async () => (await listPgDatabases({ path: { id } })).data.items,
    }),
  pgRoles: (id: string) =>
    queryOptions({
      queryKey: ["pg-roles", id],
      queryFn: async () => (await listPgRoles({ path: { id } })).data.items,
    }),
  pgLinks: (id: string) =>
    queryOptions({
      queryKey: ["pg-links", id],
      queryFn: async () => (await listPgLinks({ path: { id } })).data.items,
    }),
  pgDumps: (id: string) =>
    queryOptions({
      queryKey: ["pg-dumps", id],
      queryFn: async () => (await listPgDumps({ path: { id } })).data.items,
    }),
  pgPooler: (id: string) =>
    queryOptions({
      queryKey: ["pg-pooler", id],
      queryFn: async () => (await getPgPooler({ path: { id } })).data,
    }),
  pgReplication: (id: string) =>
    queryOptions({
      queryKey: ["pg-replication", id],
      queryFn: async () => (await getPgReplication({ path: { id } })).data,
    }),
  pgPools: (id: string) =>
    queryOptions({
      queryKey: ["pg-pools", id],
      queryFn: async () => (await listPgPoolerPools({ path: { id } })).data,
    }),
  pgPoolerStats: (id: string, range: "1h" | "24h" | "7d") =>
    queryOptions({
      queryKey: ["pg-pooler-stats", id, range],
      queryFn: async () => (await getPgPoolerStats({ path: { id }, query: { range } })).data,
      placeholderData: keepPreviousData,
    }),
  pgActivity: (id: string) =>
    queryOptions({
      queryKey: ["pg-activity", id],
      queryFn: async () => (await listPgActivity({ path: { id } })).data.items,
    }),
  sites: () =>
    queryOptions({ queryKey: ["sites"], queryFn: async () => (await listSites()).data.items }),
  site: (id: string) =>
    queryOptions({
      queryKey: ["sites", id],
      queryFn: async () => (await getSite({ path: { id } })).data,
      retry: false,
    }),
  siteRecommendations: (id: string) =>
    queryOptions({
      queryKey: ["sites", id, "recommendations"],
      queryFn: async () => (await listSiteRecommendations({ path: { id } })).data,
      staleTime: 60_000,
    }),
  panelAccess: () =>
    queryOptions({
      queryKey: ["panel", "access"],
      queryFn: async () => (await getPanelAccess()).data,
    }),
  panelSystem: () =>
    queryOptions({
      queryKey: ["panel", "system"],
      queryFn: async () => (await getPanelSystem()).data,
    }),
  panelLicenses: () =>
    queryOptions({
      queryKey: ["panel", "licenses"],
      queryFn: async () => (await getPanelLicenses()).data,
      staleTime: Infinity,
    }),
  controllerAccess: () =>
    queryOptions({
      queryKey: ["panel", "access", "controller"],
      queryFn: async () => (await getPanelAccess({ headers: { [NODE_HEADER]: LOCAL_NODE } })).data,
    }),
  certificates: () =>
    queryOptions({
      queryKey: ["certificates"],
      queryFn: async () => (await listCertificates()).data.items,
    }),
  dnsCredentials: () =>
    queryOptions({
      queryKey: ["dns-credentials"],
      queryFn: async () => (await listDnsCredentials()).data.items,
    }),
  shield: () =>
    queryOptions({ queryKey: ["shield"], queryFn: async () => (await getShield()).data }),
  shieldOverview: (hours: number) =>
    queryOptions({
      queryKey: ["shield-overview", hours],
      queryFn: async () => (await getShieldOverview({ query: { hours } })).data,
    }),
  siteLogs: (name: string) =>
    queryOptions({
      queryKey: ["site-logs", name],
      queryFn: async () =>
        (
          await searchLogs({
            query: { ...siteLogParams(name), range: "24h", limit: SITE_LOG_LINES },
          })
        ).data,
      refetchOnWindowFocus: false,
      staleTime: 0,
    }),
  siteLogsTail: (name: string, after: () => string) =>
    queryOptions({
      queryKey: ["site-logs-tail", name],
      queryFn: async () =>
        (
          await searchLogs({
            query: { ...siteLogParams(name), after: after(), limit: SITE_LOG_LINES },
          })
        ).data,
      refetchInterval: 10_000,
      gcTime: 0,
    }),
  apps: () => queryOptions({ queryKey: ["apps"], queryFn: async () => (await listApps()).data }),
  containers: () =>
    queryOptions({
      queryKey: ["containers"],
      queryFn: async () => {
        const { data } = await listContainers();
        queryClient.setQueryData(["containers", "warnings"], data.warnings);
        return data.items;
      },
    }),
  images: () =>
    queryOptions({ queryKey: ["images"], queryFn: async () => (await listImages()).data.items }),
  stacks: () =>
    queryOptions({ queryKey: ["stacks"], queryFn: async () => (await listStacks()).data }),
  networks: () =>
    queryOptions({
      queryKey: ["networks"],
      queryFn: async () => (await listNetworks()).data.items,
    }),
  volumes: () =>
    queryOptions({ queryKey: ["volumes"], queryFn: async () => (await listVolumes()).data.items }),
  containerSettings: () =>
    queryOptions({
      queryKey: ["container-settings"],
      queryFn: async () => (await getContainerSettings()).data,
    }),
  engineConfigs: () =>
    queryOptions({
      queryKey: ["engine-configs"],
      queryFn: async () => (await getEngineConfigs()).data.items,
      refetchInterval: (q) => (q.state.data?.some((c) => c.restarting) ? 3000 : false),
    }),
  rootless: () =>
    queryOptions({
      queryKey: ["rootless"],
      queryFn: async () => (await getRootless()).data,
      refetchInterval: 15_000,
    }),
  logStorage: () =>
    queryOptions({ queryKey: ["log-storage"], queryFn: async () => (await getLogStorage()).data }),
  libraryApps: () =>
    queryOptions({
      queryKey: ["library-apps"],
      queryFn: async () => (await listLibraryApps()).data,
    }),
  libraryInstalls: () =>
    queryOptions({
      queryKey: ["library-installs"],
      queryFn: async () => (await listLibraryInstalls()).data.items,
    }),
  webServer: () =>
    queryOptions({ queryKey: ["webserver"], queryFn: async () => (await getWebServer()).data }),
  webServerTuning: () =>
    queryOptions({
      queryKey: ["webserver", "tuning"],
      queryFn: async () => (await getWebServerTuning()).data,
    }),
  webServerFiles: () =>
    queryOptions({
      queryKey: ["webserver", "files"],
      queryFn: async () => (await getWebServerFiles()).data,
    }),
  webServerKernel: () =>
    queryOptions({
      queryKey: ["webserver", "kernel"],
      queryFn: async () => (await getWebServerKernel()).data,
      retry: false,
    }),
  webServerKernelDenials: (site?: string) =>
    queryOptions({
      queryKey: ["webserver", "kernel", "denials", site ?? ""],
      queryFn: async () =>
        (await getWebServerKernelDenials({ query: { site, limit: 200 } })).data.items,
      refetchInterval: 30_000,
      retry: false,
    }),
  postgres: () =>
    queryOptions({ queryKey: ["postgres"], queryFn: async () => (await listPgInstances()).data }),
  backups: () =>
    queryOptions({
      queryKey: ["backups"],
      queryFn: async () => {
        const { data } = await getBackups();
        if (data.timezone) setServerZone(data.timezone);
        return data;
      },
    }),
  backupProviders: () =>
    queryOptions({
      queryKey: ["backup-providers"],
      queryFn: async () => (await listBackupProviders()).data.items,
      staleTime: Infinity,
    }),
  disk: () =>
    queryOptions({
      queryKey: ["disk"],
      queryFn: async () => (await getDiskOverview()).data,
      staleTime: 60_000,
    }),
  updates: () =>
    queryOptions({
      queryKey: ["updates"],
      queryFn: async () => (await getUpdates()).data,
    }),
  updatePolicy: () =>
    queryOptions({
      queryKey: ["updates", "policy"],
      queryFn: async () => (await getUpdatePolicy()).data,
    }),
  osAutoUpdates: () =>
    queryOptions({
      queryKey: ["os-updates", "auto"],
      queryFn: async () => (await getOsAutoUpdates()).data,
    }),
  vulns: () => queryOptions({ queryKey: ["vulns"], queryFn: async () => (await getVulns()).data }),
  vulnAdvisories: () =>
    queryOptions({
      queryKey: ["vuln-advisories"],
      queryFn: async () => (await listVulnAdvisories()).data.items,
    }),
  vulnResponses: () =>
    queryOptions({
      queryKey: ["vuln-responses", "live"],
      queryFn: async () => (await listVulnResponses({ query: { live: true } })).data.items,
    }),
  fail2ban: () =>
    queryOptions({
      queryKey: ["fail2ban"],
      queryFn: async () => (await getFail2Ban()).data,
      refetchInterval: 60_000,
    }),
  runtime: () =>
    queryOptions({
      queryKey: ["runtime", "status"],
      queryFn: async () => (await getRuntime()).data,
    }),
  runtimeFindings: (range: RuntimeRange, q: string) =>
    queryOptions({
      queryKey: ["runtime", "findings", range, q],
      queryFn: async () =>
        (await listRuntimeFindings({ query: { range, q: q || undefined } })).data.items,
    }),
  runtimeSettings: () =>
    queryOptions({
      queryKey: ["runtime", "settings"],
      queryFn: async () => (await getRuntimeSettings()).data,
    }),
  outbound: () =>
    queryOptions({
      queryKey: ["outbound", "status"],
      queryFn: async () => (await getOutbound()).data,
    }),
  outboundSummary: (range: OutboundRange) =>
    queryOptions({
      queryKey: ["outbound", "summary", range],
      queryFn: async () => (await getOutboundSummary({ query: { range: range } })).data,
    }),
  outboundDestinations: (range: OutboundRange, q: string) =>
    queryOptions({
      queryKey: ["outbound", "destinations", range, q],
      placeholderData: keepPreviousData,
      queryFn: async () =>
        (await listOutboundDestinations({ query: { range: range, q: q } })).data.items,
    }),
  outboundNames: (range: OutboundRange, q: string) =>
    queryOptions({
      queryKey: ["outbound", "names", range, q],
      placeholderData: keepPreviousData,
      queryFn: async () => (await listOutboundNames({ query: { range: range, q: q } })).data.items,
    }),
  outboundRules: () =>
    queryOptions({
      queryKey: ["outbound", "rules"],
      queryFn: async () => (await listOutboundRules()).data.items,
    }),
  outboundPolicies: () =>
    queryOptions({
      queryKey: ["outbound", "policies"],
      queryFn: async () => (await listOutboundPolicies()).data.items,
    }),
  outboundQueries: (search: string) =>
    queryOptions({
      queryKey: ["outbound", "queries", search],
      queryFn: async ({ client, queryKey }) => {
        const shown = client.getQueryData<RawQuery[]>(queryKey) ?? [];
        const limit = 2000;
        const { items, reset } = (
          await listOutboundQueries({
            query: { q: search || undefined, limit, after: shown[0]?.at },
          })
        ).data;
        return reset || !shown.length ? items : [...items, ...shown].slice(0, limit);
      },
    }),
  mesh: () => queryOptions({ queryKey: ["mesh"], queryFn: async () => (await getMesh()).data }),
  hostInterfaces: () =>
    queryOptions({
      queryKey: ["host-interfaces"],
      queryFn: async () => (await getHostInterfaces()).data.items,
      staleTime: 30_000,
    }),
  externalAddress: () =>
    queryOptions({
      queryKey: ["external-address"],
      queryFn: async () => (await getExternalAddress()).data,
      staleTime: 60_000,
      retry: false,
    }),
  controllerExternalAddress: () =>
    queryOptions({
      queryKey: ["external-address", "controller"],
      queryFn: async () =>
        (await getExternalAddress({ headers: { [NODE_HEADER]: LOCAL_NODE } })).data,
      staleTime: 60_000,
      retry: false,
    }),
  controllerInterfaces: () =>
    queryOptions({
      queryKey: ["host-interfaces", "controller"],
      queryFn: async () =>
        (await getHostInterfaces({ headers: { [NODE_HEADER]: LOCAL_NODE } })).data.items,
      staleTime: 30_000,
    }),
  meshPeers: () =>
    queryOptions({
      queryKey: ["mesh-peers"],
      queryFn: async () => (await listMeshPeers()).data.items,
    }),
  processes: () =>
    queryOptions({
      queryKey: ["processes"],
      queryFn: async () => (await listProcesses()).data.items,
    }),
  cron: () =>
    queryOptions({ queryKey: ["cron"], queryFn: async () => (await listCronJobs()).data }),
  firewall: () =>
    queryOptions({ queryKey: ["firewall"], queryFn: async () => (await getFirewall()).data }),
  controllerFirewall: () =>
    queryOptions({
      queryKey: ["firewall", "controller"],
      queryFn: async () => (await getFirewall({ headers: { [NODE_HEADER]: LOCAL_NODE } })).data,
    }),
  controllerGeoip: () =>
    queryOptions({
      queryKey: ["geoip", "controller"],
      queryFn: async () =>
        (await getGeoIp({ headers: { [NODE_HEADER]: LOCAL_NODE }, throwOnError: true })).data,
      retry: false,
    }),
  ssh: () =>
    queryOptions({
      queryKey: ["ssh"],
      queryFn: async () => (await getSsh()).data,
      refetchInterval: (q) => (q.state.data?.pending ? 3000 : false),
    }),
  terminalUsers: () =>
    queryOptions({
      queryKey: ["terminal-users"],
      queryFn: async () => (await listTerminalUsers()).data.items,
    }),
  terminalSettings: () =>
    queryOptions({
      queryKey: ["terminal-settings"],
      queryFn: async () => (await getTerminalSettings()).data,
    }),
  terminalCandidates: () =>
    queryOptions({
      queryKey: ["terminal-candidates"],
      queryFn: async () => (await listTerminalCandidates()).data.items,
    }),
  tokens: () =>
    queryOptions({ queryKey: ["tokens"], queryFn: async () => (await listTokens()).data.items }),
  mcpTools: () =>
    queryOptions({
      queryKey: ["mcp-tools"],
      queryFn: async () => (await listMcpTools()).data,
      staleTime: Infinity,
    }),
  mcpSettings: () =>
    queryOptions({
      queryKey: ["mcp-settings"],
      queryFn: async () => (await getMcpSettings()).data,
    }),
  mcpApprovals: () =>
    queryOptions({
      queryKey: ["mcp-approvals"],
      queryFn: async () => (await listMcpApprovals({ query: { limit: 20 } })).data.items,
      refetchInterval: 15_000,
    }),
  mcpWindows: () =>
    queryOptions({
      queryKey: ["mcp-windows"],
      queryFn: async () => (await listMcpWindows()).data.items,
      refetchInterval: 30_000,
    }),
  oauthGrants: () =>
    queryOptions({
      queryKey: ["oauth-grants"],
      queryFn: async () => (await listOAuthGrants()).data.items,
    }),
};
