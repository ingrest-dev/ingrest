import { useDebounced } from "@/lib/hooks";
import { currentLocale, tx } from "@/i18n";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Network, TriangleAlert } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import EmptyRow from "@/components/EmptyRow";
import KpiStrip from "@/components/KpiStrip";
import ListCard from "@/components/ListCard";
import { destLabel, waitsForRestart, type OutboundRange } from "@/components/outbound/outbound";
import { baseName } from "@/components/runtime/runtime";
import OutboundPlanDialog from "@/components/outbound/OutboundPlanDialog";
import OutboundSettingsSheet from "@/components/outbound/OutboundSettingsSheet";
import WorkloadLabel from "@/components/outbound/WorkloadLabel";
import WorkloadSheet from "@/components/outbound/WorkloadSheet";
import FeatureOffCard from "@/components/FeatureOffCard";
import { OutboundHeader } from "@/components/outbound/OutboundFrame";
import { usePlanToggle } from "@/composables/planToggle";
import { Alert, AlertAction, AlertDescription } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { formatRelative } from "@/composables/datetime";
import { queries } from "@/queries";
import SearchInput from "@/components/SearchInput";

type Props = Record<string, never>;
export default function OutboundPage(_props: Props) {
  const { t } = useTranslation();
  const n = (v: number) => new Intl.NumberFormat(currentLocale()).format(v);
  const route = useRoute();
  const router = useRouter();
  const status = useQuery(queries.outbound());
  const st = status.data;
  const dnsOn = !!st?.dns.enabled;
  const connOn = !!st?.connections.enabled;
  const anyOn = dnsOn || connOn;
  const [range, setRange] = useState<OutboundRange>("24h");
  const [search, setSearch] = useState("");
  const q = useDebounced(search, 250);
  const summary = useQuery({
    ...queries.outboundSummary(range),
    enabled: anyOn,
  });
  const dests = useQuery({
    ...queries.outboundDestinations(range, q),
    enabled: connOn,
  });
  const policies = useQuery({
    ...queries.outboundPolicies(),
    enabled: anyOn,
  });
  const tabs = connOn ? ["destinations", "workloads"] : ["workloads"];
  const tab = (() => {
    const h = route.hash.slice(1);
    return tabs.includes(h) ? h : (tabs[0] ?? "");
  })();
  const setTab = (v: string) => router.patch({}, `#${v}`);
  const workloads = summary.data?.workloads ?? [];
  const kpis = (() => {
    const list = workloads;
    return [
      {
        label: t("outbound.kpi.connections"),
        value: n(list.reduce((a, w) => a + w.conns, 0)),
      },
      {
        label: t("outbound.kpi.destinations"),
        value: n(dests.data?.length ?? 0),
      },
      {
        label: t("outbound.kpi.workloads"),
        value: n(list.length),
      },
      {
        label: t("outbound.kpi.processes"),
        value: n(new Set((dests.data ?? []).map((d) => d.binary).filter(Boolean)).size),
      },
    ];
  })();
  const { settingsOpen, setSettingsOpen, plan, planDialog } = usePlanToggle();
  const selected = (route.query.workload as string) || undefined;
  const workloadOpen = !!selected;
  const setWorkloadOpen = (v: boolean) => {
    if (!v) void router.patch({ workload: undefined });
  };
  function openWorkload(w: string) {
    void router.patch({ workload: w });
  }
  const selectedPolicy = policies.data?.find((p) => p.workload === selected);
  const pendingStart = !!selected && waitsForRestart(st?.dns.pending ?? [], selected);
  function policyOf(w: string) {
    return policies.data?.find((p) => p.workload === w);
  }
  return (
    <div className="flex flex-col gap-6">
      <OutboundHeader
        title={t("outbound.title")}
        subtitle={t("outbound.subtitle")}
        range={anyOn ? range : undefined}
        onRange={setRange}
        onSettings={() => setSettingsOpen(true)}
      />
      {status.isPending ? (
        <div className="grid gap-6 xl:grid-cols-2">
          <Skeleton className="h-44" />
        </div>
      ) : st ? (
        <>
          {connOn && st.connections.agent !== "running" ? (
            <Alert variant="warning">
              <TriangleAlert />
              <AlertDescription className="break-words">
                {tx(`outbound.agent.${st.connections.agent}`)}
              </AlertDescription>
              <AlertAction>
                <LinkButton variant="outline" to="/runtime">
                  {t("outbound.agent.open")}
                </LinkButton>
              </AlertAction>
            </Alert>
          ) : null}
          {!connOn ? (
            <FeatureOffCard
              title={t("outbound.connCard.title")}
              icon={Network}
              text={t("outbound.connCard.text")}
              more={
                st.prereq.connections
                  ? tx(`outbound.prereq.${st.prereq.connections}`)
                  : t("outbound.connCard.more")
              }
            >
              {st.prereq.connections === "agent" ? (
                <LinkButton variant="outline" to="/runtime">
                  {t("outbound.agent.open")}
                </LinkButton>
              ) : (
                <Button
                  variant="outline"
                  disabled={!!st.prereq.connections}
                  onClick={() => {
                    plan(true);
                  }}
                >
                  {t("outbound.turnOn")}
                </Button>
              )}
            </FeatureOffCard>
          ) : null}
          {anyOn ? (
            <>
              {connOn ? <KpiStrip items={kpis} /> : null}
              <Tabs value={tab} onValueChange={setTab} className="gap-5">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <TabsList variant="line">
                    {connOn ? (
                      <TabsTrigger value="destinations">
                        {t("outbound.tabs.destinations")}{" "}
                        <span className="text-muted-foreground">{dests.data?.length ?? 0}</span>
                      </TabsTrigger>
                    ) : null}
                    <TabsTrigger value="workloads">
                      {t("outbound.tabs.workloads")}{" "}
                      <span className="text-muted-foreground">{workloads.length}</span>
                    </TabsTrigger>
                  </TabsList>
                  {tab === "destinations" ? (
                    <SearchInput
                      className="w-[280px] max-w-full"
                      value={search}
                      onValueChange={setSearch}
                      placeholder={t("outbound.search")}
                    />
                  ) : null}
                </div>
                <TabsContent value="destinations">
                  <ListCard>
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>{t("outbound.col.workload")}</TableHead>
                          <TableHead>{t("outbound.col.destination")}</TableHead>
                          <TableHead>{t("outbound.col.process")}</TableHead>
                          <TableHead>{t("outbound.col.network")}</TableHead>
                          <TableHead className="text-right">
                            {t("outbound.col.connections")}
                          </TableHead>
                          <TableHead className="text-right">{t("outbound.col.lastSeen")}</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {dests.data && !dests.data.length ? (
                          <TableRow>
                            <TableCell colSpan={6}>
                              <EmptyRow>{t("outbound.empty.destinations")}</EmptyRow>
                            </TableCell>
                          </TableRow>
                        ) : null}
                        {(dests.data ?? []).map((d) => (
                          <TableRow
                            key={d.id}
                            onActivate={() => {
                              openWorkload(d.workload);
                            }}
                            className="cursor-pointer"
                          >
                            <TableCell className="max-w-[240px]">
                              <WorkloadLabel workload={d.workload} />
                            </TableCell>
                            <TableCell className="max-w-[320px]">
                              <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                                <span className={cn(["min-w-0 break-all", !d.host && "font-mono"])}>
                                  {destLabel(d)}
                                </span>
                                {d.category ? (
                                  <Badge variant="outline">
                                    {t(`outbound.category.${d.category}`)}
                                  </Badge>
                                ) : null}
                                {d.uncertain ? (
                                  <Badge variant="secondary" title={t("outbound.uncertainHint")}>
                                    {t("outbound.uncertain")}
                                  </Badge>
                                ) : null}
                              </div>
                              <div className="text-muted-foreground font-mono text-xs break-all">
                                {d.host ? `${d.ip}:` : ""}
                                {d.port}/{d.proto}
                              </div>
                            </TableCell>
                            <TableCell
                              className="max-w-[160px] truncate font-mono text-xs"
                              title={d.binary}
                            >
                              {d.binary ? baseName(d.binary) : "—"}
                            </TableCell>
                            <TableCell className="text-muted-foreground max-w-[200px] break-words">
                              {[d.country, d.org].filter(Boolean).join(" · ")}
                            </TableCell>
                            <TableCell className="text-right tabular-nums">{n(d.conns)}</TableCell>
                            <TableCell className="text-muted-foreground text-right whitespace-nowrap">
                              {formatRelative(d.last_seen)}
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </ListCard>
                </TabsContent>
                <TabsContent value="workloads">
                  <ListCard>
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>{t("outbound.col.workload")}</TableHead>
                          <TableHead className="text-right">
                            {t("outbound.col.connections")}
                          </TableHead>
                          <TableHead className="text-right">{t("outbound.col.queries")}</TableHead>
                          <TableHead className="text-right">
                            {t("outbound.col.allowlist")}
                          </TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {!workloads.length ? (
                          <TableRow>
                            <TableCell colSpan={4}>
                              <EmptyRow>{t("outbound.empty.workloads")}</EmptyRow>
                            </TableCell>
                          </TableRow>
                        ) : null}
                        {workloads.map((w) => (
                          <TableRow
                            key={w.workload}
                            onActivate={() => {
                              openWorkload(w.workload);
                            }}
                            className="cursor-pointer"
                          >
                            <TableCell className="max-w-[320px]">
                              <WorkloadLabel workload={w.workload} />
                            </TableCell>
                            <TableCell className="text-right">{n(w.conns)}</TableCell>
                            <TableCell className="text-right">{n(w.queries)}</TableCell>
                            <TableCell className="text-right">
                              {policyOf(w.workload) ? (
                                <Badge variant="outline">
                                  {t(`outbound.allow.modes.${policyOf(w.workload)?.mode ?? "off"}`)}
                                </Badge>
                              ) : null}
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </ListCard>
                </TabsContent>
              </Tabs>
            </>
          ) : null}
        </>
      ) : null}
      <OutboundPlanDialog {...planDialog} feature="connections" />
      <OutboundSettingsSheet
        open={settingsOpen}
        onOpenChange={setSettingsOpen}
        status={st}
        onToggle={plan}
      />
      <WorkloadSheet
        open={workloadOpen}
        onOpenChange={setWorkloadOpen}
        workload={selected}
        policy={selectedPolicy}
        bothOn={dnsOn && connOn}
        pendingStart={pendingStart}
      />
    </div>
  );
}
