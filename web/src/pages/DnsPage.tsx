import JobDialog from "@/components/JobDialog";
import { TextButton } from "@/components/kit/text-button";
import { useDebounced } from "@/lib/hooks";
import { currentLocale } from "@/i18n";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import {
  ArrowUpRight,
  Ban,
  CircleAlert,
  Globe,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { deleteOutboundRule, restartOutboundPending, type OutboundRule } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import KpiStrip from "@/components/KpiStrip";
import ListCard from "@/components/ListCard";
import DnsSettingsSheet from "@/components/outbound/DnsSettingsSheet";
import { type OutboundRange } from "@/components/outbound/outbound";
import OutboundPlanDialog from "@/components/outbound/OutboundPlanDialog";
import OutboundRuleSheet from "@/components/outbound/OutboundRuleSheet";
import WorkloadLabel from "@/components/outbound/WorkloadLabel";
import FeatureOffCard from "@/components/FeatureOffCard";
import { OutboundHeader } from "@/components/outbound/OutboundFrame";
import { usePlanToggle } from "@/composables/planToggle";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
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
import { notifyError } from "@/composables/feedback";
import { queries } from "@/queries";
import SearchInput from "@/components/SearchInput";

const OTHER_NAMES = "*";

type Props = Record<string, never>;
export default function DnsPage(_props: Props) {
  const { t } = useTranslation();
  const n = (v: number) => new Intl.NumberFormat(currentLocale()).format(v);
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const status = useQuery(queries.outbound());
  const st = status.data;
  const dnsOn = !!st?.dns.enabled;
  const [range, setRange] = useState<OutboundRange>("24h");
  const [search, setSearch] = useState("");
  const q = useDebounced(search, 250);
  const summary = useQuery({
    ...queries.outboundSummary(range),
    enabled: dnsOn,
  });
  const names = useQuery({
    ...queries.outboundNames(range, q),
    enabled: dnsOn,
  });
  const rules = useQuery({
    ...queries.outboundRules(),
    enabled: dnsOn,
  });
  const rawOn = dnsOn && !!st?.dns.settings.log_raw;
  const tabs = rawOn ? ["names", "rules", "queries"] : ["names", "rules"];
  const tab = (() => {
    const h = route.hash.slice(1);
    return tabs.includes(h) ? h : "names";
  })();
  const setTab = (v: string) => router.patch({}, `#${v}`);
  const raw = useQuery({
    ...queries.outboundQueries(q),
    enabled: rawOn && tab === "queries",
    refetchInterval: 5_000,
  });
  const workloads = summary.data?.workloads ?? [];
  const workloadKeys = workloads.map((w) => w.workload);
  const kpis = (() => {
    const sum = (pick: (w: (typeof workloads)[number]) => number) =>
      workloads.reduce((a, w) => a + pick(w), 0);
    const asked = sum((w) => w.queries);
    const hit = asked ? Math.round((sum((w) => w.cached) / asked) * 100) : 0;
    return [
      {
        label: t("outbound.kpi.queries"),
        value: n(asked),
        sub: t("outbound.kpi.cache", { n: hit }),
      },
      {
        label: t("outbound.kpi.nxdomain"),
        value: n(sum((w) => w.nxdomain + w.servfail)),
        sub: t("outbound.kpi.blocked", { n: sum((w) => w.blocked) }),
      },
    ];
  })();
  const { settingsOpen, setSettingsOpen, plan, planDialog } = usePlanToggle();
  function viewWorkload(workload: string) {
    void router.push({
      path: "/outbound",
      query: {
        workload,
      },
      hash: "#workloads",
    });
  }
  const [restartJob, setRestartJob] = useState<string>();
  const [restartOpen, setRestartOpen] = useState(false);
  const [restarting, setRestarting] = useState(false);
  async function restartPending() {
    setRestarting(true);
    try {
      const res = await restartOutboundPending();
      setRestartJob(res.data.job_id);
      setRestartOpen(true);
    } catch (err) {
      notifyError(err);
    } finally {
      setRestarting(false);
    }
  }
  const pending = st?.dns.pending ?? [];
  const stale = st?.dns.stale_daemons ?? [];
  const [ruleOpen, setRuleOpen] = useState(false);
  const [ruleEdit, setRuleEdit] = useState<OutboundRule>();
  const [ruleName, setRuleName] = useState<string>();
  const [ruleWorkload, setRuleWorkload] = useState<string>();
  function addRule(name?: string, workload?: string) {
    setRuleEdit(undefined);
    setRuleName(name);
    setRuleWorkload(workload);
    setRuleOpen(true);
  }
  function editRule(r: OutboundRule) {
    setRuleEdit(r);
    setRuleOpen(true);
  }
  const [ruleDelete, setRuleDelete] = useState<OutboundRule>();
  const ruleDeleteOpen = !!ruleDelete;
  const setRuleDeleteOpen = (v: boolean) => {
    if (!v) setRuleDelete(undefined);
  };
  const [deleting, setDeleting] = useState(false);
  async function removeRule() {
    if (!ruleDelete) return;
    setDeleting(true);
    try {
      await deleteOutboundRule({
        path: {
          id: ruleDelete.id,
        },
      });
      await qc.invalidateQueries({
        queryKey: ["outbound"],
      });
      setRuleDelete(undefined);
    } catch (err) {
      notifyError(err);
    } finally {
      setDeleting(false);
    }
  }
  return (
    <div className="flex flex-col gap-6">
      <OutboundHeader
        title={t("dns.title")}
        subtitle={t("dns.subtitle")}
        range={dnsOn ? range : undefined}
        onRange={setRange}
        onSettings={() => setSettingsOpen(true)}
      />
      {status.isPending ? (
        <div className="grid gap-6 xl:grid-cols-2">
          <Skeleton className="h-44" />
        </div>
      ) : st ? (
        <>
          {st.dns.passthrough || (dnsOn && (pending.length || stale.length)) ? (
            <Alert>
              <CircleAlert />
              <AlertDescription>
                {st.dns.passthrough ? <p>{t("outbound.passthrough")}</p> : null}
                {stale.length ? (
                  <p>
                    {t("outbound.stale", {
                      list: stale.join(", "),
                    })}
                  </p>
                ) : null}
                {pending.length ? (
                  <p>
                    {t("outbound.pending", { count: pending.length })}{" "}
                    <span className="text-muted-foreground break-words">
                      {pending.map((c) => c.name).join(", ")}
                    </span>
                  </p>
                ) : null}
              </AlertDescription>
              {pending.length || stale.length ? (
                <AlertAction>
                  <Button variant="outline" disabled={restarting} onClick={restartPending}>
                    <RefreshCw />
                    {t(stale.length ? "outbound.restartAll" : "outbound.restartPending")}
                  </Button>
                </AlertAction>
              ) : null}
            </Alert>
          ) : null}
          {dnsOn && !st.dns.running ? <ErrorAlert>{t("outbound.dnsDown")}</ErrorAlert> : null}
          {!dnsOn ? (
            <FeatureOffCard
              title={t("outbound.dnsCard.title")}
              icon={Globe}
              text={t("outbound.dnsCard.text")}
              more={t("outbound.dnsCard.more")}
            >
              <Button
                variant="outline"
                disabled={!!st.prereq.dns}
                onClick={() => {
                  plan(true);
                }}
              >
                {t("outbound.turnOn")}
              </Button>
            </FeatureOffCard>
          ) : (
            <>
              <KpiStrip items={kpis} />
              <Tabs value={tab} onValueChange={setTab} className="gap-5">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <TabsList variant="line">
                    <TabsTrigger value="names">
                      {t("outbound.tabs.names")}{" "}
                      <span className="text-muted-foreground">{names.data?.length ?? 0}</span>
                    </TabsTrigger>
                    <TabsTrigger value="rules">
                      {t("outbound.tabs.rules")}{" "}
                      <span className="text-muted-foreground">{rules.data?.length ?? 0}</span>
                    </TabsTrigger>
                    {tabs.includes("queries") ? (
                      <TabsTrigger value="queries">
                        {t("outbound.tabs.queries")}{" "}
                        {raw.data ? (
                          <span className="text-muted-foreground">{raw.data.length}</span>
                        ) : null}
                      </TabsTrigger>
                    ) : null}
                  </TabsList>
                  {tab !== "rules" ? (
                    <SearchInput
                      className="w-[280px] max-w-full"
                      value={search}
                      onValueChange={setSearch}
                      placeholder={t("outbound.search")}
                    />
                  ) : null}
                  {tab === "rules" ? (
                    <Button
                      variant="outline"
                      onClick={() => {
                        addRule();
                      }}
                    >
                      <Plus />
                      {t("outbound.rules.add")}
                    </Button>
                  ) : null}
                </div>
                <TabsContent value="names">
                  <ListCard>
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>{t("outbound.col.name")}</TableHead>
                          <TableHead>{t("outbound.col.workload")}</TableHead>
                          <TableHead className="text-right">
                            {t("outbound.col.queriesTotal")}
                          </TableHead>
                          <TableHead className="text-right">
                            {t("outbound.col.failedTotal")}
                          </TableHead>
                          <TableHead className="text-right">{t("outbound.col.lastSeen")}</TableHead>
                          <TableHead className="w-10" />
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {names.data && !names.data.length ? (
                          <TableRow>
                            <TableCell colSpan={6}>
                              <EmptyRow>{t("outbound.empty.names")}</EmptyRow>
                            </TableCell>
                          </TableRow>
                        ) : null}
                        {(names.data ?? []).map((r) => (
                          <TableRow key={r.id}>
                            <TableCell className="max-w-[360px]">
                              <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                                {r.name === OTHER_NAMES ? (
                                  <span className="text-muted-foreground">
                                    {t("outbound.otherNames")}
                                  </span>
                                ) : (
                                  <span className="min-w-0 font-mono break-all">{r.name}</span>
                                )}
                                {r.category ? (
                                  <Badge variant="outline">
                                    {t(`outbound.category.${r.category}`)}
                                  </Badge>
                                ) : null}
                              </div>
                            </TableCell>
                            <TableCell className="max-w-[220px]">
                              <TextButton
                                onClick={() => {
                                  viewWorkload(r.workload);
                                }}
                              >
                                <WorkloadLabel workload={r.workload} />
                              </TextButton>
                            </TableCell>
                            <TableCell className="text-right">{n(r.queries)}</TableCell>
                            <TableCell className="text-muted-foreground text-right">
                              {n(r.nxdomain + r.servfail)}
                            </TableCell>
                            <TableCell className="text-muted-foreground text-right whitespace-nowrap">
                              {formatRelative(r.last_seen)}
                            </TableCell>
                            <TableCell className="text-right">
                              {r.name === OTHER_NAMES ? null : (
                                <DropdownMenu>
                                  <ActionsTrigger />
                                  <DropdownMenuContent align="end">
                                    <DropdownMenuItem
                                      onClick={() => {
                                        addRule(r.name, r.workload);
                                      }}
                                    >
                                      <Ban />
                                      {t("outbound.rules.fromName")}
                                    </DropdownMenuItem>
                                  </DropdownMenuContent>
                                </DropdownMenu>
                              )}
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </ListCard>
                </TabsContent>
                <TabsContent value="rules">
                  <ListCard>
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>{t("outbound.col.name")}</TableHead>
                          <TableHead>{t("outbound.col.action")}</TableHead>
                          <TableHead>{t("outbound.col.workload")}</TableHead>
                          <TableHead className="w-10" />
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {rules.data && !rules.data.length ? (
                          <TableRow>
                            <TableCell colSpan={4}>
                              <EmptyRow>{t("outbound.empty.rules")}</EmptyRow>
                            </TableCell>
                          </TableRow>
                        ) : null}
                        {(rules.data ?? []).map((r) => (
                          <TableRow key={r.id}>
                            <TableCell className="max-w-[360px] font-mono break-all">
                              {r.name}
                            </TableCell>
                            <TableCell className="max-w-[240px] break-words">
                              {r.action === "block" ? (
                                <span>{t("outbound.rules.block")}</span>
                              ) : (
                                <span>
                                  <ArrowUpRight className="text-muted-foreground mr-1 inline size-3.5" />
                                  {r.answers.join(", ")}
                                </span>
                              )}
                            </TableCell>
                            <TableCell className="max-w-[240px]">
                              {r.workload ? (
                                <WorkloadLabel workload={r.workload} />
                              ) : (
                                <span className="text-muted-foreground">
                                  {t("outbound.rules.everyone")}
                                </span>
                              )}
                            </TableCell>
                            <TableCell className="text-right">
                              <DropdownMenu>
                                <ActionsTrigger />
                                <DropdownMenuContent align="end">
                                  <DropdownMenuItem
                                    onClick={() => {
                                      editRule(r);
                                    }}
                                  >
                                    <Pencil />
                                    {t("common.edit")}
                                  </DropdownMenuItem>
                                  <DropdownMenuItem
                                    variant="destructive"
                                    onClick={() => {
                                      setRuleDelete(r);
                                    }}
                                  >
                                    <Trash2 />
                                    {t("common.delete")}
                                  </DropdownMenuItem>
                                </DropdownMenuContent>
                              </DropdownMenu>
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </ListCard>
                </TabsContent>
                <TabsContent value="queries">
                  <ListCard>
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>{t("outbound.col.time")}</TableHead>
                          <TableHead>{t("outbound.col.name")}</TableHead>
                          <TableHead>{t("outbound.col.workload")}</TableHead>
                          <TableHead>{t("outbound.col.answer")}</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {raw.data && !raw.data.length ? (
                          <TableRow>
                            <TableCell colSpan={4}>
                              <EmptyRow>
                                {q ? t("outbound.empty.queriesFound") : t("outbound.empty.queries")}
                              </EmptyRow>
                            </TableCell>
                          </TableRow>
                        ) : null}
                        {(raw.data ?? []).map((r) => (
                          <TableRow key={r.at + r.name + r.type + r.source}>
                            <TableCell className="text-muted-foreground whitespace-nowrap">
                              {formatRelative(r.at)}
                            </TableCell>
                            <TableCell className="max-w-[360px] font-mono break-all">
                              {r.name} <span className="text-muted-foreground">{r.type}</span>
                            </TableCell>
                            <TableCell className="max-w-[220px]">
                              <WorkloadLabel workload={r.workload} />
                            </TableCell>
                            <TableCell className="text-muted-foreground">{r.rcode}</TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </ListCard>
                </TabsContent>
              </Tabs>
            </>
          )}
        </>
      ) : null}
      <OutboundPlanDialog {...planDialog} feature="dns" />
      <DnsSettingsSheet
        open={settingsOpen}
        onOpenChange={setSettingsOpen}
        status={st}
        onToggle={plan}
      />
      <OutboundRuleSheet
        open={ruleOpen}
        onOpenChange={setRuleOpen}
        rule={ruleEdit}
        name={ruleName}
        workload={ruleWorkload}
        workloads={workloadKeys}
      />
      <ConfirmDialog
        open={ruleDeleteOpen}
        onOpenChange={setRuleDeleteOpen}
        destructive
        title={t("outbound.rules.deleteTitle")}
        message={t("outbound.rules.deleteText", {
          name: ruleDelete?.name ?? "",
        })}
        confirmText={t("common.delete")}
        busy={deleting}
        onConfirm={removeRule}
      />
      <JobDialog
        open={restartOpen}
        onOpenChange={setRestartOpen}
        title={t("outbound.restartPending")}
        jobId={restartJob}
      />
    </div>
  );
}
