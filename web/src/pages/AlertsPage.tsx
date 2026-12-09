import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useImmer } from "use-immer";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  BellOff,
  Check,
  Minus,
  CircleCheck,
  Clock,
  Pencil,
  Plus,
  Send,
  Settings2,
  Sparkles,
  Route,
  Trash2,
  X,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ackAlertIncident,
  deleteAlertChannel,
  deleteAlertRule,
  explainAlertIncident,
  muteAlertIncident,
  resolveAlertIncident,
  setAlertRuleEnabled,
  setAlertRulesChannels,
  testStoredAlertChannel,
  type AlertChannel,
  type AlertIncident,
  type AlertRule,
} from "@/api/gen";
import {
  alertAIQuery,
  alertsQuery,
  fallbackIcon,
  kindIcons,
  severityTones,
  severityVariant,
} from "@/components/alerts/alerts";
import AlertSettingsSheet from "@/components/alerts/AlertSettingsSheet";
import ChannelSheet from "@/components/alerts/ChannelSheet";
import { channelIcon, channelSummary } from "@/components/alerts/channels";
import RuleSheet from "@/components/alerts/RuleSheet";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { ruleLabel, ruleScope, ruleTargets } from "@/components/alerts/rules";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import { formatSeconds } from "@/components/cron/cron";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Checkbox } from "@/components/ui/checkbox";
import { InverseButton } from "@/components/kit/inverse-button";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import {
  formatDate,
  formatDuration,
  formatMonthDay,
  formatRelative,
  formatTime,
} from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { tx } from "@/i18n";
import StatusBadge from "@/components/StatusBadge";
import { TextButton } from "@/components/kit/text-button";
import SkeletonRows from "@/components/SkeletonRows";

type Tab = "incidents" | "rules" | "channels";
type Props = Record<string, never>;
export default function AlertsPage(_props: Props) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const qc = useQueryClient();
  const data = useQuery(alertsQuery());
  const aiData = useQuery(alertAIQuery());
  const canExplain = (i: AlertIncident) =>
    !!aiData.data?.settings.explain && !!aiData.data?.explain_allowed.includes(i.rule_kind);
  const tab = (() => {
    const key = route.hash.slice(1) as Tab;
    return ["incidents", "rules", "channels"].includes(key) ? key : "incidents";
  })();
  const setTab = (v: string) =>
    router.replace({
      hash: `#${v}`,
    });
  const severityRank: Record<string, number> = {
    critical: 0,
    warning: 1,
    info: 2,
  };
  const firing = [...(data.data?.firing ?? [])].sort(
    (a, b) =>
      Number(!!a.acked_at) - Number(!!b.acked_at) ||
      (severityRank[a.severity] ?? 3) - (severityRank[b.severity] ?? 3) ||
      b.started_at.localeCompare(a.started_at),
  );
  const resolved = data.data?.resolved ?? [];
  const rules = data.data?.rules ?? [];
  const channels = data.data?.channels ?? [];
  const ruleById = new Map(rules.map((r) => [r.id, r]));
  const [picked, updatePicked] = useImmer(new Set<string>());
  const selected = rules.filter((r) => picked.has(r.id));
  const allState: boolean | "indeterminate" =
    selected.length === 0 ? false : selected.length === rules.length ? true : "indeterminate";
  function clearPicked() {
    updatePicked((d) => {
      d.clear();
    });
  }
  function togglePicked(id: string, on: boolean) {
    updatePicked((d) => {
      if (on) d.add(id);
      else d.delete(id);
    });
  }
  const addable = channels.filter((c) => !selected.every((r) => r.channels.includes(c.id)));
  const removable = channels.filter((c) => selected.some((r) => r.channels.includes(c.id)));
  function bulk(body: { add?: string[]; remove?: string[]; channels_only?: boolean }) {
    const ids = selected.map((r) => r.id);
    void act(
      "bulk",
      () => setAlertRulesChannels({ body: { ids, ...body } }),
      t("alerts.rule.bulkDone", { n: ids.length }),
    );
  }
  const targetsByRule = new Map(rules.map((r) => [r.id, ruleTargets(r, r.severity, channels)]));
  const refresh = () =>
    qc.invalidateQueries({
      queryKey: ["alerts"],
    });
  const [busy, setBusy] = useState<ReadonlySet<string>>(() => new Set());
  function mark(key: string, on: boolean) {
    setBusy((prev) => {
      const next = new Set(prev);
      if (on) next.add(key);
      else next.delete(key);
      return next;
    });
  }
  async function act(key: string, fn: () => Promise<unknown>, done?: string) {
    mark(key, true);
    try {
      await fn();
      if (done) notifySuccess(done);
      await refresh();
    } catch (err) {
      notifyError(err);
    } finally {
      mark(key, false);
    }
  }
  function since(i: AlertIncident) {
    const d = new Date(i.started_at);
    const today = new Date().toDateString() === d.toDateString();
    return t("alerts.incident.since", {
      at: today ? formatTime(d) : formatMonthDay(d),
      dur: formatDuration(i.started_at),
    });
  }
  function lasted(i: AlertIncident) {
    if (!i.resolved_at) return "—";
    const sec = (Date.parse(i.resolved_at) - Date.parse(i.started_at)) / 1000;
    return sec < 1
      ? "—"
      : t("alerts.incident.lasted", {
          dur: formatSeconds(sec),
        });
  }
  function channelNames(i: AlertIncident) {
    const r = ruleById.get(i.rule_id);
    if (!r) return "";
    return ruleTargets(r, i.severity, channels)
      .map((x) => x.channel.name)
      .join(", ");
  }
  function linkLabel(i: AlertIncident) {
    const k = i.rule_kind;
    if (k.startsWith("container") && k !== "container_updates")
      return t("alerts.incident.links.container");
    return tx(
      `alerts.incident.links.${["backup", "cert", "cron", "deploy", "login", "autoban", "metric", "disk", "process", "mesh_peer", "node_offline", "controller_outdated", "os_updates", "library_updates", "mcp_approval", "vuln", "vuln_action", "reboot", "panel_crash", "console_reset", "passkey_fallback", "container_updates", "drift", "egress_new", "egress_no_dns", "egress_block", "runtime", "dns_nxdomain", "dns_entropy", "time_sync", "host_units", "account_change", "ssh_login", "edge_denied", "token_new_ip"].includes(k) ? k : "site"}`,
    );
  }
  const muted = (i: AlertIncident) => !!i.muted_until && Date.parse(i.muted_until) > Date.now();
  const [ruleOpen, setRuleOpen] = useState(false);
  const [editRule, setEditRule] = useState<AlertRule | null>(null);
  function openRule(r: AlertRule | null) {
    setEditRule(r);
    setRuleOpen(true);
  }
  const [channelOpen, setChannelOpen] = useState(false);
  const [editChannel, setEditChannel] = useState<AlertChannel | null>(null);
  function openChannel(c: AlertChannel | null) {
    setEditChannel(c);
    setChannelOpen(true);
  }
  const [confirm, updateConfirm] = useImmer({
    open: false,
    title: "",
    message: "",
    busy: false,
    error: "",
    run: async () => {},
  });
  function ask(title: string, message: string, run: () => Promise<unknown>) {
    updateConfirm((d) => {
      Object.assign(d, {
        open: true,
        title,
        message,
        error: "",
        run: async () => {
          updateConfirm((d) => {
            d.busy = true;
            d.error = "";
          });
          try {
            await run();
            updateConfirm((d) => {
              d.open = false;
            });
            await refresh();
          } catch (err) {
            updateConfirm((d) => {
              d.error = describeError(err);
            });
          } finally {
            updateConfirm((d) => {
              d.busy = false;
            });
          }
        },
      });
    });
  }
  function removeRule(r: AlertRule) {
    ask(
      t("alerts.rule.deleteTitle", {
        name: ruleLabel(tx, r),
      }),
      t("alerts.rule.deleteMessage"),
      () =>
        deleteAlertRule({
          path: {
            id: r.id,
          },
        }),
    );
  }
  function removeChannel(c: AlertChannel) {
    ask(
      t("alerts.channel.deleteTitle", {
        name: c.name,
      }),
      t("alerts.channel.deleteMessage", { n: c.rules }),
      () =>
        withSudo(() =>
          deleteAlertChannel({
            path: {
              id: c.id,
            },
          }),
        ),
    );
  }
  async function testChannel(c: AlertChannel) {
    mark(`test:${c.id}`, true);
    try {
      const { data: res } = await testStoredAlertChannel({
        path: {
          id: c.id,
        },
      });
      if (res.ok)
        notifySuccess(
          t("alerts.channel.testSent", {
            name: c.name,
          }),
        );
      else notifyError(new Error(res.error));
      await refresh();
    } catch (err) {
      notifyError(err);
    } finally {
      mark(`test:${c.id}`, false);
    }
  }
  function channelState(c: AlertChannel) {
    if (!c.enabled)
      return {
        tone: "off" as const,
        label: t("alerts.channel.off"),
      };
    if (c.last_error)
      return {
        tone: "err" as const,
        label: t("alerts.channel.failing"),
      };
    if (c.last_sent_at)
      return {
        tone: "ok" as const,
        label: t("alerts.channel.working"),
      };
    return {
      tone: "off" as const,
      label: t("alerts.channel.unused"),
    };
  }
  const [settingsOpen, setSettingsOpen] = useState(false);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("alerts.title")} subtitle={t("alerts.subtitle")}>
        <Button
          variant="outline"
          onClick={() => {
            setSettingsOpen(true);
          }}
        >
          <Settings2 />
          {t("alerts.settings.title")}
        </Button>
        {tab === "channels" ? (
          <Button
            onClick={() => {
              openChannel(null);
            }}
          >
            <Plus />
            {t("alerts.channel.add")}
          </Button>
        ) : (
          <Button
            onClick={() => {
              openRule(null);
            }}
          >
            <Plus />
            {t("alerts.rule.new")}
          </Button>
        )}
      </PageHeader>
      {data.isError ? <ErrorAlert>{describeError(data.error)}</ErrorAlert> : null}
      <Tabs value={tab} onValueChange={setTab} className="gap-5">
        <TabsList variant="line">
          <TabsTrigger value="incidents">
            {t("alerts.tabs.incidents")}
            <span className="text-muted-foreground text-xs tabular-nums">{firing.length}</span>
          </TabsTrigger>
          <TabsTrigger value="rules">
            {t("alerts.tabs.rules")}
            <span className="text-muted-foreground text-xs tabular-nums">{rules.length}</span>
          </TabsTrigger>
          <TabsTrigger value="channels">
            {t("alerts.tabs.channels")}
            <span className="text-muted-foreground text-xs tabular-nums">{channels.length}</span>
          </TabsTrigger>
        </TabsList>
        <TabsContent value="incidents">
          <ListCard>
            {data.isPending ? (
              <SkeletonRows className="gap-3 p-4" />
            ) : (
              <div className="divide-y">
                {!firing.length ? (
                  <EmptyRow
                    icon={<CircleCheck className="text-success" />}
                    title={t("alerts.incident.none")}
                  >
                    {t("alerts.incident.noneHint", { n: rules.filter((r) => r.enabled).length })}
                  </EmptyRow>
                ) : null}
                {firing.map((i) => (
                  <div
                    key={i.id}
                    className={cn([
                      "flex flex-col gap-3 px-4 py-3.5 sm:flex-row sm:items-start",
                      i.severity === "critical" && !i.acked_at && "bg-destructive-bg/40",
                    ])}
                  >
                    <span
                      className={cn([
                        "flex size-8 shrink-0 items-center justify-center rounded-lg border",
                        severityTones[i.severity],
                      ])}
                    >
                      <Dynamic is={kindIcons[i.rule_kind] ?? fallbackIcon} className="size-4" />
                    </span>
                    <div className="flex min-w-0 flex-1 flex-col gap-1">
                      <div className="flex flex-wrap items-baseline gap-2">
                        <span className="text-sm font-semibold">{i.title}</span>
                        <Badge variant={severityVariant[i.severity]} className="capitalize">
                          {i.severity}
                        </Badge>
                        {i.acked_at ? (
                          <Badge variant="outline" className="gap-1">
                            <Check className="size-3" />
                            {t("alerts.incident.acked", {
                              by: i.acked_by || "—",
                            })}
                          </Badge>
                        ) : null}
                        {muted(i) ? (
                          <Badge variant="outline" className="gap-1">
                            <BellOff className="size-3" />
                            {t("alerts.incident.mutedUntil", {
                              at: formatTime(i.muted_until!),
                            })}
                          </Badge>
                        ) : null}
                        {i.pending ? (
                          <Badge variant="outline">{t("alerts.incident.pending")}</Badge>
                        ) : null}
                      </div>
                      {i.detail ? (
                        <span className="text-muted-foreground text-xs break-words">
                          {i.detail}
                        </span>
                      ) : null}
                      {busy.has(`ai:${i.id}`) ? (
                        <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                          <Spinner className="size-3" />
                          {t("alerts.ai.working")}
                        </span>
                      ) : i.ai?.explain ? (
                        <div
                          data-testid="incident-ai"
                          className="bg-muted/50 flex gap-2 rounded-md px-3 py-2 text-xs"
                        >
                          <Sparkles className="text-muted-foreground mt-0.5 size-3.5 shrink-0" />
                          <div className="flex min-w-0 flex-col gap-1 break-words">
                            <span>
                              {i.ai.explain.summary}{" "}
                              {i.ai.explain.cause ? (
                                <span className="text-muted-foreground">{i.ai.explain.cause}</span>
                              ) : null}
                            </span>
                            {i.ai.explain.checks?.length ? (
                              <ul className="text-muted-foreground list-disc pl-4 text-xs">
                                {i.ai.explain.checks.map((c) => (
                                  <li key={c}>{c}</li>
                                ))}
                              </ul>
                            ) : null}
                            <span className="text-muted-foreground text-xs">
                              {t("alerts.ai.by", {
                                model: i.ai.model || "AI",
                              })}
                            </span>
                          </div>
                        </div>
                      ) : null}
                      {!busy.has(`ai:${i.id}`) && i.ai?.error ? (
                        <span className="text-muted-foreground text-xs">
                          {tx(i.ai.explain ? "alerts.ai.againFailed" : "alerts.ai.failed", {
                            error: i.ai.error === "limit" ? t("alerts.ai.limit") : i.ai.error,
                          })}
                        </span>
                      ) : null}
                      <span className="text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                        <span title={formatDate(i.started_at)} className="flex items-center gap-1">
                          <Clock className="size-3" />
                          {since(i)}
                        </span>
                        <span className="flex items-center gap-1">
                          <Send className="size-3" />
                          {channelNames(i) || t("alerts.incident.panelOnly")}
                        </span>
                        <code className="font-mono">{ruleById.get(i.rule_id)?.expression}</code>
                      </span>
                    </div>
                    <div className="flex shrink-0 flex-wrap gap-2">
                      {i.link ? (
                        <LinkButton variant="outline" size="sm" to={i.link}>
                          {linkLabel(i)}
                        </LinkButton>
                      ) : null}
                      {!i.acked_at ? (
                        <Button
                          variant="outline"
                          size="sm"
                          disabled={busy.has(i.id)}
                          onClick={() => {
                            void act(i.id, () =>
                              ackAlertIncident({
                                path: {
                                  id: i.id,
                                },
                              }),
                            );
                          }}
                        >
                          <Check />
                          {t("alerts.incident.ack")}
                        </Button>
                      ) : null}
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={busy.has(i.id)}
                        onClick={() => {
                          void act(i.id, () =>
                            muteAlertIncident({
                              path: {
                                id: i.id,
                              },
                              body: {
                                minutes: muted(i) ? 0 : 60,
                              },
                            }),
                          );
                        }}
                      >
                        <BellOff />
                        {muted(i) ? t("alerts.incident.unmute") : t("alerts.incident.mute")}
                      </Button>
                      <DropdownMenu>
                        <ActionsTrigger label={t("common.more")} />
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem
                            onClick={() => {
                              void act(i.id, () =>
                                muteAlertIncident({
                                  path: {
                                    id: i.id,
                                  },
                                  body: {
                                    minutes: 24 * 60,
                                  },
                                }),
                              );
                            }}
                          >
                            <BellOff />
                            {t("alerts.incident.muteDay")}
                          </DropdownMenuItem>
                          {canExplain(i) ? (
                            <DropdownMenuItem
                              disabled={busy.has(`ai:${i.id}`)}
                              onClick={() => {
                                void act(`ai:${i.id}`, () =>
                                  explainAlertIncident({
                                    path: {
                                      id: i.id,
                                    },
                                  }),
                                );
                              }}
                            >
                              <Sparkles />
                              {i.ai?.explain ? t("alerts.ai.again") : t("alerts.ai.explainNow")}
                            </DropdownMenuItem>
                          ) : null}
                          {ruleById.get(i.rule_id) ? (
                            <DropdownMenuItem
                              onClick={() => {
                                openRule(ruleById.get(i.rule_id)!);
                              }}
                            >
                              <Pencil />
                              {t("alerts.incident.editRule")}
                            </DropdownMenuItem>
                          ) : null}
                          <DropdownMenuSeparator />
                          <DropdownMenuItem
                            onClick={() => {
                              void act(
                                i.id,
                                () =>
                                  resolveAlertIncident({
                                    path: {
                                      id: i.id,
                                    },
                                  }),
                                t("alerts.incident.closed"),
                              );
                            }}
                          >
                            <X />
                            {t("alerts.incident.close")}
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    </div>
                  </div>
                ))}
                {resolved.length ? (
                  <>
                    <div className="bg-muted/50 text-muted-foreground flex h-9 items-center px-4 text-xs font-medium">
                      {t("alerts.incident.resolved")}
                    </div>
                    {resolved.map((i) => (
                      <div key={i.id} className="flex items-center gap-3 px-4 py-2.5 text-xs">
                        <CircleCheck className="text-success size-4 shrink-0" />
                        <span title={i.detail} className="min-w-0 flex-1 truncate">
                          {i.title}
                        </span>
                        <span className="text-muted-foreground hidden shrink-0 text-xs sm:inline">
                          {lasted(i)}
                        </span>
                        <span
                          title={formatDate(i.resolved_at)}
                          className="text-muted-foreground w-24 shrink-0 text-right text-xs"
                        >
                          {formatRelative(i.resolved_at)}
                        </span>
                      </div>
                    ))}
                  </>
                ) : null}
              </div>
            )}
          </ListCard>
        </TabsContent>
        <TabsContent value="rules">
          {data.isPending ? (
            <ListCard>
              <SkeletonRows count={4} className="gap-3 p-4" />
            </ListCard>
          ) : !rules.length ? (
            <ListCard>
              <EmptyRow
                action={
                  <Button
                    variant="outline"
                    onClick={() => {
                      openRule(null);
                    }}
                  >
                    <Plus />
                    {t("alerts.rule.new")}
                  </Button>
                }
              >
                {t("alerts.rule.empty")} {t("alerts.rule.emptyHint")}
              </EmptyRow>
            </ListCard>
          ) : (
            <div className="flex flex-col gap-3">
              {selected.length > 0 && (
                <div
                  data-testid="rules-selection"
                  className="bg-primary text-primary-foreground flex flex-wrap items-center gap-2 rounded-lg py-2 pr-2 pl-4"
                >
                  <span className="mr-auto text-sm font-medium">
                    {t("alerts.rule.bulkSelected", { n: selected.length })}
                  </span>
                  <DropdownMenu>
                    <DropdownMenuTrigger
                      render={
                        <InverseButton
                          tone="outline"
                          disabled={busy.has("bulk") || !addable.length}
                        />
                      }
                    >
                      <Plus />
                      {t("alerts.rule.bulkAdd")}
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      {addable.map((c) => (
                        <DropdownMenuItem
                          key={c.id}
                          onClick={() => {
                            bulk({ add: [c.id] });
                          }}
                        >
                          <Dynamic is={channelIcon(c.service)} />
                          {c.name}
                        </DropdownMenuItem>
                      ))}
                    </DropdownMenuContent>
                  </DropdownMenu>
                  <DropdownMenu>
                    <DropdownMenuTrigger
                      render={
                        <InverseButton
                          tone="outline"
                          disabled={busy.has("bulk") || !removable.length}
                        />
                      }
                    >
                      <Minus />
                      {t("alerts.rule.bulkRemove")}
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      {removable.map((c) => (
                        <DropdownMenuItem
                          key={c.id}
                          onClick={() => {
                            bulk({ remove: [c.id] });
                          }}
                        >
                          <Dynamic is={channelIcon(c.service)} />
                          {c.name}
                        </DropdownMenuItem>
                      ))}
                    </DropdownMenuContent>
                  </DropdownMenu>
                  <DropdownMenu>
                    <DropdownMenuTrigger
                      render={<InverseButton tone="outline" disabled={busy.has("bulk")} />}
                    >
                      <Route />
                      {t("alerts.rule.bulkRouting")}
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      <DropdownMenuItem
                        onClick={() => {
                          bulk({ channels_only: true });
                        }}
                      >
                        {t("alerts.rule.bulkOnlyOn")}
                      </DropdownMenuItem>
                      <DropdownMenuItem
                        onClick={() => {
                          bulk({ channels_only: false });
                        }}
                      >
                        {t("alerts.rule.bulkOnlyOff")}
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                  <InverseButton
                    tone="ghost"
                    size="icon"
                    aria-label={t("common.close")}
                    onClick={clearPicked}
                  >
                    <X />
                  </InverseButton>
                </div>
              )}
              <ListCard>
                <Table>
                  <TableHeader>
                    <TableRow className="hover:bg-transparent">
                      <TableHead className="w-10 pl-3.5">
                        <Checkbox
                          checked={allState === true}
                          indeterminate={allState === "indeterminate"}
                          aria-label={t("alerts.rule.bulkSelectAll")}
                          onCheckedChange={(v) => {
                            updatePicked((d) => {
                              d.clear();
                              if (v === true) rules.forEach((r) => d.add(r.id));
                            });
                          }}
                        />
                      </TableHead>
                      <TableHead>{t("alerts.rule.rule")}</TableHead>
                      <TableHead>{t("alerts.rule.condition")}</TableHead>
                      <TableHead>{t("alerts.rule.severity")}</TableHead>
                      <TableHead>{t("alerts.rule.channels")}</TableHead>
                      <TableHead className="w-24 pr-4" />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {rules.map((r) => (
                      <TableRow
                        key={r.id}
                        data-state={picked.has(r.id) ? "selected" : undefined}
                        className={cn(!r.enabled && "text-muted-foreground")}
                      >
                        <TableCell className="pl-3.5">
                          <Checkbox
                            checked={picked.has(r.id)}
                            aria-label={ruleLabel(tx, r)}
                            onCheckedChange={(v) => {
                              togglePicked(r.id, v === true);
                            }}
                          />
                        </TableCell>
                        <TableCell className="text-sm">
                          <TextButton
                            onClick={() => {
                              openRule(r);
                            }}
                            className="flex-col items-start gap-0 text-inherit"
                          >
                            <span className="flex items-center gap-1.5 font-medium">
                              {ruleLabel(tx, r)}
                              {r.firing ? (
                                <span
                                  title={t("alerts.rule.firing", { n: r.firing })}
                                  className="bg-destructive size-1.5 rounded-full"
                                />
                              ) : null}
                            </span>
                            <span className="text-muted-foreground text-xs">
                              {ruleScope(tx, r)}
                            </span>
                          </TextButton>
                        </TableCell>
                        <TableCell>
                          <code className="bg-muted rounded px-1.5 py-0.5 font-mono text-xs whitespace-nowrap">
                            {r.expression}
                          </code>
                        </TableCell>
                        <TableCell>
                          <Badge
                            variant={r.enabled ? severityVariant[r.severity] : "outline"}
                            className="capitalize"
                          >
                            {r.severity}
                          </Badge>
                        </TableCell>
                        <TableCell>
                          <span className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs">
                            {(targetsByRule.get(r.id) ?? []).map(({ channel: c, direct }) =>
                              direct ? (
                                <span key={c.id} className="flex items-center gap-1">
                                  <Dynamic is={channelIcon(c.service)} className="size-3.5" />
                                  {c.name}
                                </span>
                              ) : (
                                <Tooltip key={c.id}>
                                  <TooltipTrigger
                                    render={
                                      <span className="text-muted-foreground flex items-center gap-1" />
                                    }
                                  >
                                    <Dynamic is={channelIcon(c.service)} className="size-3.5" />
                                    {c.name}
                                  </TooltipTrigger>
                                  <TooltipContent>
                                    {t("alerts.rule.bySeverityTitle")}
                                  </TooltipContent>
                                </Tooltip>
                              ),
                            )}
                            {!targetsByRule.get(r.id)?.length ? (
                              <span className="text-muted-foreground text-xs">
                                {t("alerts.rule.panelOnly")}
                              </span>
                            ) : null}
                          </span>
                        </TableCell>
                        <TableCell className="pr-4">
                          <span className="flex items-center justify-end gap-1">
                            <Switch
                              checked={r.enabled}
                              disabled={busy.has(r.id)}
                              aria-label={t("alerts.rule.enabled")}
                              onCheckedChange={(v) =>
                                void act(r.id, () =>
                                  setAlertRuleEnabled({
                                    path: {
                                      id: r.id,
                                    },
                                    body: {
                                      enabled: v,
                                    },
                                  }),
                                )
                              }
                            />
                            <DropdownMenu>
                              <ActionsTrigger label={t("common.more")} />
                              <DropdownMenuContent align="end">
                                <DropdownMenuItem
                                  onClick={() => {
                                    openRule(r);
                                  }}
                                >
                                  <Pencil />
                                  {t("common.edit")}
                                </DropdownMenuItem>
                                <DropdownMenuSeparator />
                                <DropdownMenuItem
                                  variant="destructive"
                                  onClick={() => {
                                    removeRule(r);
                                  }}
                                >
                                  <Trash2 />
                                  {t("common.delete")}
                                </DropdownMenuItem>
                              </DropdownMenuContent>
                            </DropdownMenu>
                          </span>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </ListCard>
            </div>
          )}
        </TabsContent>
        <TabsContent value="channels">
          <ListCard>
            {data.isPending ? (
              <SkeletonRows className="gap-3 p-4" />
            ) : !channels.length ? (
              <EmptyRow
                action={
                  <Button
                    variant="outline"
                    onClick={() => {
                      openChannel(null);
                    }}
                  >
                    <Plus />
                    {t("alerts.channel.add")}
                  </Button>
                }
              >
                {t("alerts.channel.none")}
              </EmptyRow>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="pl-4">{t("alerts.channel.channel")}</TableHead>
                    <TableHead>{t("alerts.channel.address")}</TableHead>
                    <TableHead>{t("alerts.channel.status")}</TableHead>
                    <TableHead>{t("alerts.tabs.rules")}</TableHead>
                    <TableHead className="w-24 pr-4" />
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {channels.map((c) => (
                    <TableRow
                      key={c.id}
                      onActivate={() => {
                        openChannel(c);
                      }}
                      className="cursor-pointer"
                    >
                      <TableCell className="pl-4">
                        <span className="flex items-center gap-2.5 font-medium">
                          <Dynamic
                            is={channelIcon(c.service)}
                            className="text-muted-foreground size-4 shrink-0"
                          />
                          {c.name}
                        </span>
                      </TableCell>
                      <TableCell className="max-w-[280px]">
                        <span
                          title={channelSummary(c)}
                          className="text-muted-foreground block truncate font-mono text-xs"
                        >
                          {channelSummary(c)}
                        </span>
                      </TableCell>
                      <TableCell className="max-w-[280px]">
                        <span className="flex flex-col items-start gap-0.5">
                          <StatusBadge tone={channelState(c).tone}>
                            {channelState(c).label}
                          </StatusBadge>
                          {c.last_error ? (
                            <span
                              title={c.last_error}
                              className="text-destructive-fg truncate text-xs"
                            >
                              {c.last_error}
                            </span>
                          ) : c.last_sent_at ? (
                            <span className="text-muted-foreground text-xs">
                              {t("alerts.channel.lastSent", {
                                at: formatRelative(c.last_sent_at),
                              })}
                            </span>
                          ) : null}
                        </span>
                      </TableCell>
                      <TableCell className="text-muted-foreground">{c.rules}</TableCell>
                      <TableCell
                        onClick={(e) => {
                          e.stopPropagation();
                        }}
                        className="pr-4"
                      >
                        <span className="flex items-center justify-end gap-1">
                          <Button
                            variant="ghost"
                            size="icon-sm"
                            title={t("alerts.channel.test")}
                            aria-label={t("alerts.channel.test")}
                            disabled={busy.has(`test:${c.id}`) || !c.enabled}
                            onClick={() => {
                              void testChannel(c);
                            }}
                          >
                            {busy.has(`test:${c.id}`) ? <Spinner swap /> : <Send />}
                          </Button>
                          <DropdownMenu>
                            <ActionsTrigger label={t("common.more")} />
                            <DropdownMenuContent align="end">
                              <DropdownMenuItem
                                onClick={() => {
                                  openChannel(c);
                                }}
                              >
                                <Pencil />
                                {t("alerts.channel.configure")}
                              </DropdownMenuItem>
                              <DropdownMenuSeparator />
                              <DropdownMenuItem
                                variant="destructive"
                                onClick={() => {
                                  removeChannel(c);
                                }}
                              >
                                <Trash2 />
                                {t("common.delete")}
                              </DropdownMenuItem>
                            </DropdownMenuContent>
                          </DropdownMenu>
                        </span>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </ListCard>
        </TabsContent>
      </Tabs>
      <RuleSheet
        open={ruleOpen}
        onOpenChange={setRuleOpen}
        rule={editRule}
        channels={channels}
        onSaved={refresh}
      />
      <ChannelSheet
        open={channelOpen}
        onOpenChange={setChannelOpen}
        channel={editChannel}
        onSaved={refresh}
      />
      <AlertSettingsSheet
        open={settingsOpen}
        onOpenChange={setSettingsOpen}
        settings={data.data?.settings}
        timezone={data.data?.timezone}
        onSaved={refresh}
      />
      <ConfirmDialog
        open={confirm.open}
        onOpenChange={(v) =>
          updateConfirm((d) => {
            d.open = v;
          })
        }
        title={confirm.title}
        message={confirm.message}
        busy={confirm.busy}
        error={confirm.error}
        onConfirm={() => {
          void confirm.run();
        }}
      />
    </div>
  );
}
