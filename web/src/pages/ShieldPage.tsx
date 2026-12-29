import { LinkButton } from "@/components/kit/link-button";
import { TextButton } from "@/components/kit/text-button";
import { useNow } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useRef, useState } from "react";
import { useImmer } from "use-immer";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { Badge } from "@/components/kit/badge";
import {
  Layers,
  Pause,
  Play,
  Plus,
  Settings2,
  ShieldCheck,
  Siren,
  TriangleAlert,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  listShieldEvents,
  listShieldTopSources,
  orderShieldRules,
  setShieldAttack,
  setShieldPreset,
  setShieldSiteMode,
  type ShieldEvent,
  type ShieldRuleItem,
  type ShieldRuleSpec,
  type ShieldSiteItem,
  type ShieldSource,
} from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import KpiStrip from "@/components/KpiStrip";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import ShieldChart from "@/components/shield/ShieldChart";
import ShieldIpSheet from "@/components/shield/ShieldIpSheet";
import SortableRules from "@/components/shield/SortableRules";
import ShieldRuleSheet from "@/components/shield/ShieldRuleSheet";
import ShieldSettingsSheet from "@/components/shield/ShieldSettingsSheet";
import ShieldWafSheet from "@/components/shield/ShieldWafSheet";
import {
  ago,
  compact,
  countryName,
  eventBadge,
  eventLabel,
  eventRequest,
  eventTone,
  OVERVIEW_HOURS,
  siteModeOptions,
  wafSummary,
} from "@/components/shield/shield";
import { useRuleSheet } from "@/components/shield/useRuleSheet";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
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
import { formatTime } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess, notifyWarning } from "@/composables/feedback";
import { useSubscription } from "@/composables/realtime";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { currentLocale, tx } from "@/i18n";
import { Chip } from "@/components/kit/chip";
import { toneBadge } from "@/components/status";

type Tab = "rules" | "events" | "sites";
type Props = Record<string, never>;
export default function ShieldPage(_props: Props) {
  const HOURS = OVERVIEW_HOURS;
  const MAX_EVENTS = 50;
  const { t, i18n } = useTranslation();
  const locale = currentLocale();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const tab = (() => {
    const key = route.hash.slice(1) as Tab;
    return ["rules", "events", "sites"].includes(key) ? key : "rules";
  })();
  const setTab = (v: string) => void router.patch({}, `#${v}`);
  const [presetsOpen, setPresetsOpen] = useState(false);
  const state = useQuery(queries.shield());
  const overview = useQuery({
    ...queries.shieldOverview(HOURS),
    refetchInterval: 30_000,
  });
  const top = useQuery({
    queryKey: ["shield-top", HOURS],
    queryFn: async () =>
      (
        await listShieldTopSources({
          query: {
            hours: HOURS,
          },
        })
      ).data.items,
    refetchInterval: 60_000,
  });
  const initial = useQuery({
    queryKey: ["shield-events"],
    queryFn: async () =>
      (
        await listShieldEvents({
          query: {
            limit: MAX_EVENTS,
          },
        })
      ).data.items,
  });
  const [events, setEvents] = useState<
    (ShieldEvent & {
      fresh?: boolean;
    })[]
  >(() => (initial.data ? [...initial.data] : []));
  const [seenEvents, setSeenEvents] = useState(initial.data);
  if (seenEvents !== initial.data) {
    setSeenEvents(initial.data);
    if (initial.data) setEvents([...initial.data]);
  }
  const buffered = useRef<ShieldEvent[]>([]);
  const [live, setLive] = useState(true);
  const now = useNow(5000);
  useSubscription("shield", (_, e) => {
    if (!live) {
      buffered.current.unshift(e);
      buffered.current.splice(MAX_EVENTS);
      return;
    }
    setEvents((list) =>
      [
        {
          ...e,
          fresh: true,
        },
        ...list.filter((x) => x.id !== e.id),
      ].slice(0, MAX_EVENTS),
    );
  });
  function toggleLive() {
    const next = !live;
    setLive(next);
    if (next && buffered.current.length) {
      const fresh = buffered.current.splice(0);
      setEvents((list) => [...fresh, ...list].slice(0, MAX_EVENTS));
    }
  }
  const [rules, updateRules] = useImmer<ShieldRuleItem[]>(() => [...(state.data?.rules ?? [])]);
  const [seenRules, setSeenRules] = useState(state.data?.rules);
  if (seenRules !== state.data?.rules) {
    setSeenRules(state.data?.rules);
    if (state.data?.rules) updateRules([...state.data.rules]);
  }
  const hits = new Map((overview.data?.rule_hits ?? []).map((h) => [h.rule_id, h.hits]));
  const ruleNames = new Map([
    ["challenge", t("shield.challenge.siteRule")],
    ...rules.map((r) => [r.id, r.name] as [string, string]),
  ]);
  const inactive = rules.filter((r) => r.inactive === "geoip" && !r.disabled).length;
  const conflicted = (state.data?.sites ?? []).filter((s) => s.conflict);
  const challenge = state.data?.challenge;
  const attackUntil = challenge?.attack_until;
  const attackEnded = challenge?.attack_ended;
  const [attackBusy, setAttackBusy] = useState(false);
  async function toggleAttack() {
    setAttackBusy(true);
    const on = !attackUntil;
    try {
      await withSudo(() =>
        setShieldAttack({
          body: {
            minutes: on ? 60 : 0,
          },
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["shield"],
      });
      notifySuccess(on ? t("shield.attack.on") : t("shield.attack.off"));
    } catch (err) {
      notifyError(err);
    } finally {
      setAttackBusy(false);
    }
  }
  const kpis = (() => {
    const o = overview.data;
    if (!o) return [];
    const { requests, blocked, limited, logged, challenged, passed } = o.totals;
    const pct = requests
      ? ((blocked / requests) * 100).toLocaleString(locale, {
          maximumFractionDigits: 2,
        })
      : "0";
    return [
      {
        label: t("shield.kpi.requests"),
        value: compact(requests),
        sub: t("shield.kpi.requestsSub", {
          n: HOURS,
        }),
      },
      {
        label: t("shield.kpi.blocked"),
        value: compact(blocked),
        sub: t("shield.kpi.blockedSub", {
          pct,
        }),
      },
      {
        label: t("shield.kpi.limited"),
        value: compact(limited),
        sub: logged
          ? t("shield.kpi.logged", {
              n: compact(logged),
            })
          : t("shield.kpi.limitedSub"),
      },
      ...(challenged ||
      attackUntil ||
      state.data?.sites.some((s) => s.mode === "challenge") ||
      rules.some((r) => r.action === "challenge")
        ? [
            {
              label: t("shield.kpi.challenged"),
              value: compact(challenged),
              sub: challenged
                ? t("shield.kpi.passed", {
                    pct: Math.min(100, Math.round((passed / challenged) * 100)),
                  })
                : t("shield.kpi.challengedSub"),
            },
          ]
        : []),
      {
        label: t("shield.kpi.banned"),
        value: String(o.banned),
        sub: o.autoban.enabled
          ? t("shield.kpi.autobanOn", {
              ttl: ttlText(o.autoban.ban_ttl),
            })
          : t("shield.kpi.autobanOff"),
        tone: o.autoban.enabled ? ("default" as const) : ("warning" as const),
      },
    ];
  })();
  function ttlText(s: number) {
    if (s % 86400 === 0)
      return t("shield.ttl.d", {
        n: s / 86400,
      });
    if (s % 3600 === 0)
      return t("shield.ttl.h", {
        n: s / 3600,
      });
    return t("shield.ttl.m", {
      n: Math.round(s / 60),
    });
  }
  const topItems = (() => {
    const items = (top.data ?? []).slice().sort((a, b) => b.events - a.events);
    const max = Math.max(1, ...items.map((i) => i.events));
    return items.slice(0, 8).map((i) => ({
      ...i,
      sub:
        i.kind === "asn"
          ? [i.name, i.country].filter(Boolean).join(" · ")
          : `${countryName(i.key)} · ${t("shield.top.ips", {
              count: i.ips,
            })}`,
      width: `${(i.events / max) * 100}%`,
    }));
  })();
  const modeOptions = siteModeOptions();
  function patchMode(id: string, mode: ShieldSiteItem["mode"]) {
    qc.setQueryData(
      queries.shield().queryKey,
      (old) =>
        old && {
          ...old,
          sites: old.sites.map((x) =>
            x.id === id
              ? {
                  ...x,
                  mode,
                }
              : x,
          ),
        },
    );
  }
  async function setMode(s: ShieldSiteItem, mode: ShieldSiteItem["mode"]) {
    const prev = s.mode;
    patchMode(s.id, mode);
    try {
      const { data } = await withSudo(() =>
        setShieldSiteMode({
          path: {
            id: s.id,
          },
          body: {
            mode,
          },
        }),
      );
      if (data?.conflicts.length) {
        notifyWarning(
          t("shield.sites.conflictNote", {
            sites: data.conflicts.map((c) => c.name).join(", "),
          }),
        );
      }
      await qc.invalidateQueries({
        queryKey: ["shield"],
      });
    } catch (err) {
      patchMode(s.id, prev);
      notifyError(err);
    }
  }
  const [presetBusy, setPresetBusy] = useState("");
  const [presetTarget, setPresetTarget] = useState<{
    key: string;
    name: string;
  } | null>(null);
  const presetDialog = !!presetTarget;
  const setPresetDialog = (v: boolean) => {
    if (!v) setPresetTarget(null);
  };
  const [presetScope, setPresetScope] = useState<"all" | "some">("some");
  const [presetSites, setPresetSites] = useState<string[]>([]);
  const presetScopes = [
    {
      value: "some" as const,
      label: t("shield.rule.someSites"),
    },
    {
      value: "all" as const,
      label: t("shield.rule.allSites"),
    },
  ];
  async function applyPreset(
    key: string,
    body: {
      enabled: boolean;
      all?: boolean;
      sites?: string[];
    },
  ) {
    setPresetBusy(key);
    try {
      await withSudo(() =>
        setShieldPreset({
          path: {
            key,
          },
          body,
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["shield"],
      });
      setPresetTarget(null);
    } catch (err) {
      notifyError(err);
    } finally {
      setPresetBusy("");
    }
  }
  function togglePreset(
    p: {
      key: string;
      name: string;
    },
    enabled: boolean,
  ) {
    if (!enabled)
      return applyPreset(p.key, {
        enabled,
      });
    setPresetScope("some");
    setPresetSites([]);
    setPresetTarget(p);
  }
  function enablePreset() {
    if (!presetTarget) return;
    const all = presetScope === "all";
    return applyPreset(presetTarget.key, {
      enabled: true,
      all,
      sites: all ? [] : presetSites,
    });
  }
  function presetText(p: { key: string; rules: number; enabled: boolean }) {
    const base = i18n.exists(`shield.presets.items.${p.key}`)
      ? tx(`shield.presets.items.${p.key}`)
      : t("shield.presets.rules", {
          count: p.rules,
        });
    if (!p.enabled) return base;
    const scope = rules.find((r) => r.managed?.startsWith(`${p.key}/`))?.sites?.length ?? 0;
    const where = scope
      ? t("shield.presets.onSites", {
          count: scope,
        })
      : t("shield.presets.onAllSites");
    return `${base} · ${where}`;
  }
  function moveRules(next: typeof rules) {
    const before = rules;
    updateRules(next);
    withSudo(() =>
      orderShieldRules({
        body: {
          ids: next.map((r) => r.id),
        },
      }),
    ).catch((err: unknown) => {
      updateRules(before);
      notifyError(err);
    });
  }
  const {
    open: ruleOpen,
    setOpen: setRuleOpen,
    editing,
    show: showRule,
  } = useRuleSheet(state.data?.rules);
  const [preset, setPreset] = useState<Partial<ShieldRuleSpec> | null>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [wafOpen, setWafOpen] = useState(false);
  const [wafPrefill, setWafPrefill] = useState<{
    rule: number;
    site?: string;
    path?: string;
  } | null>(null);
  const waf = state.data?.waf;
  const wafRow = (() => {
    const w = waf;
    if (!w?.available) return null;
    const profiles = Object.values(w.sites);
    const blocking = profiles.filter((p) => p.mode === "block");
    const first = blocking[0] ?? profiles[0];
    return {
      on: profiles.length > 0,
      expr: first
        ? t("shield.waf.expr", {
            score: first.inbound,
            pl: first.paranoia,
            count: profiles.length,
          })
        : t("shield.waf.notConfigured"),
      action: blocking.length ? t("shield.actions.block") : t("shield.waf.modes.detect"),
      tone: blocking.length
        ? "bg-destructive-bg text-destructive-fg"
        : "bg-muted text-muted-foreground",
      inactive: w.inactive ? t(`shield.waf.inactive.${w.inactive}`) : "",
    };
  })();
  function openWaf(
    prefill: {
      rule: number;
      site?: string;
      path?: string;
    } | null = null,
  ) {
    const name = prefill?.site;
    if (prefill && name)
      prefill = {
        ...prefill,
        site: state.data?.sites.find((x) => x.name === name)?.id,
      };
    setWafPrefill(prefill);
    setIpOpen(false);
    setWafOpen(true);
  }
  const [ipOpen, setIpOpen] = useState(false);
  const [ip, setIp] = useState<string | null>(null);
  function openRule(r: ShieldRuleItem | null, p: Partial<ShieldRuleSpec> | null = null) {
    setPreset(p);
    showRule(r);
  }
  function openIp(addr: string) {
    setIp(addr);
    setIpOpen(true);
  }
  function blockSource(s: ShieldSource) {
    const field = s.kind === "asn" ? "asn" : "country";
    const value = s.kind === "asn" ? s.key.replace(/^AS/, "") : s.key;
    openRule(null, {
      name: t("shield.top.ruleName", {
        key: s.kind === "asn" ? s.key : countryName(s.key),
      }),
      action: "block",
      conditions: [
        {
          field,
          op: "in",
          values: [value],
        },
      ],
    });
  }
  return (
    <>
      <PageHeader title="Shield" subtitle={t("shield.subtitle")}>
        {challenge && (
          <Button
            variant={attackUntil ? "destructive" : "outline"}
            disabled={attackBusy}
            onClick={() => void toggleAttack()}
          >
            <Siren />
            {attackUntil ? t("shield.attack.stop") : t("shield.attack.start")}
          </Button>
        )}
        <Button
          variant="outline"
          onClick={() => {
            setSettingsOpen(true);
          }}
        >
          <Settings2 />
          {t("shield.settings.button")}
        </Button>
        {tab === "events" && (
          <Button variant="outline" onClick={toggleLive}>
            <Dynamic is={live ? Pause : Play} />
            {live ? t("shield.events.pause") : t("shield.events.live")}
          </Button>
        )}
        {tab === "rules" && (
          <>
            <Button
              variant="outline"
              onClick={() => {
                setPresetsOpen(true);
              }}
            >
              <Layers />
              {t("shield.presets.button")}
            </Button>
            <Button
              onClick={() => {
                openRule(null);
              }}
            >
              <Plus />
              {t("shield.rule.add")}
            </Button>
          </>
        )}
      </PageHeader>
      {state.isError && <ErrorAlert>{describeError(state.error)}</ErrorAlert>}
      {attackUntil && (
        <Alert variant="destructive">
          <Siren />
          <AlertDescription>
            <span>
              <b className="font-semibold">{t("shield.attack.banner")}</b>{" "}
              {t("shield.attack.bannerHint", {
                at: formatTime(attackUntil),
              })}
            </span>
          </AlertDescription>
        </Alert>
      )}
      {attackEnded && !attackUntil && (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription>
            {t("shield.attack.stuck", {
              at: formatTime(attackEnded),
            })}
          </AlertDescription>
        </Alert>
      )}
      {conflicted.length > 0 && (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription>
            {t("shield.sites.conflictNote", {
              sites: conflicted.map((c) => c.domain || c.name).join(", "),
            })}
          </AlertDescription>
        </Alert>
      )}
      {!state.isError && inactive > 0 && (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription>
            {t("shield.inactive", {
              count: inactive,
            })}
          </AlertDescription>
          <AlertAction>
            <LinkButton variant="outline" to="/settings#geoip">
              {t("settings.sections.geoip")}
            </LinkButton>
          </AlertAction>
        </Alert>
      )}
      {overview.isPending ? (
        <KpiStrip pending />
      ) : overview.isError ? (
        <ErrorAlert>{describeError(overview.error)}</ErrorAlert>
      ) : (
        overview.data && (
          <>
            <KpiStrip items={kpis} />
            <ShieldChart buckets={overview.data.buckets} hours={HOURS} />
          </>
        )
      )}
      <Tabs value={tab} onValueChange={setTab} className="gap-5">
        <TabsList variant="line">
          <TabsTrigger value="rules">
            {t("shield.tabs.rules")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {state.data ? rules.length + (wafRow ? 1 : 0) : ""}
            </span>
          </TabsTrigger>
          <TabsTrigger value="events">
            <span
              className={cn([
                "size-1.5 rounded-full",
                live ? "bg-success" : "bg-muted-foreground/40",
              ])}
            />
            {t("shield.tabs.events")}
          </TabsTrigger>
          <TabsTrigger value="sites">
            {t("shield.tabs.sites")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {state.data?.sites.length ?? ""}
            </span>
          </TabsTrigger>
        </TabsList>
        <TabsContent value="rules" className="flex flex-col gap-3">
          <p className="text-muted-foreground px-1 text-sm">{t("shield.rulesHint")}</p>
          <ListCard>
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="w-8" />
                  <TableHead>{t("shield.cols.rule")}</TableHead>
                  <TableHead className="hidden text-right sm:table-cell">
                    {t("shield.cols.hits")}
                  </TableHead>
                  <TableHead>{t("shield.cols.action")}</TableHead>
                  <TableHead className="w-14" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {state.isPending ? (
                  Array.from({ length: 4 }, (_, i) => i + 1).map((i) => (
                    <TableRow key={i}>
                      <TableCell colSpan={5}>
                        <Skeleton className="h-9" />
                      </TableCell>
                    </TableRow>
                  ))
                ) : (
                  <>
                    {wafRow && (
                      <TableRow
                        onActivate={() => {
                          openWaf();
                        }}
                        className={cn(["cursor-pointer", !wafRow.on && "opacity-60"])}
                      >
                        <TableCell className="w-0 pr-0">
                          <span className="flex size-6 items-center justify-center">
                            <ShieldCheck className="text-muted-foreground size-3" />
                          </span>
                        </TableCell>
                        <TableCell className="max-w-0 w-full text-sm">
                          <div className="flex min-w-0 flex-col gap-0.5">
                            <span className="flex min-w-0 items-center gap-1.5 font-medium">
                              <span className="truncate">OWASP CRS · SQLi / XSS</span>
                              <Badge variant="outline">{t("shield.managed")}</Badge>
                              {wafRow.inactive && (
                                <Badge variant="warning">{wafRow.inactive}</Badge>
                              )}
                            </span>
                            <code className="text-muted-foreground truncate font-mono text-xs">
                              {wafRow.expr}
                            </code>
                          </div>
                        </TableCell>
                        <TableCell className="text-muted-foreground hidden text-right text-xs tabular-nums sm:table-cell">
                          {compact(hits.get("waf") ?? 0)}
                        </TableCell>
                        <TableCell>
                          <span
                            className={cn([
                              "inline-flex h-5.5 items-center rounded-md px-2 text-xs font-medium",
                              wafRow.tone,
                            ])}
                          >
                            {wafRow.action}
                          </span>
                        </TableCell>
                        <TableCell>
                          <Switch
                            checked={wafRow.on}
                            aria-label={t("shield.ruleEnabled")}
                            onClick={(e) => {
                              e.stopPropagation();
                              e.preventDefault();
                              openWaf();
                            }}
                          />
                        </TableCell>
                      </TableRow>
                    )}
                    {!rules.length && !wafRow && (
                      <TableRow className="hover:bg-transparent">
                        <TableCell colSpan={5} className="p-0">
                          <EmptyRow>
                            {t("shield.noRules")}
                            {". "}
                            {t("shield.noRulesHint")}
                          </EmptyRow>
                        </TableCell>
                      </TableRow>
                    )}
                    <SortableRules
                      rules={rules}
                      hits={(id) => compact(hits.get(id) ?? 0)}
                      onOpen={openRule}
                      onMove={moveRules}
                    />
                  </>
                )}
              </TableBody>
            </Table>
          </ListCard>
        </TabsContent>
        <TabsContent value="events" className="flex flex-col gap-3">
          <div className="flex flex-wrap items-center gap-1.5 px-1">
            <span className="text-muted-foreground mr-1 text-xs">{t("shield.top.short")}</span>
            {top.isPending ? (
              <Skeleton className="h-7 w-64" />
            ) : (
              !topItems.length && (
                <span className="text-muted-foreground text-xs">
                  {"— "}
                  {t("shield.top.empty")}
                </span>
              )
            )}
            {topItems.map((s) => (
              <Chip
                key={s.kind + s.key}
                title={`${s.sub} · ${t("shield.top.block")}`}
                onClick={() => {
                  blockSource(s);
                }}
              >
                <span className="font-mono">{s.key}</span>
                <span className="text-muted-foreground tabular-nums">
                  {s.events.toLocaleString(locale)}
                </span>
              </Chip>
            ))}
          </div>
          <ListCard>
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="w-20">{t("shield.events.cols.time")}</TableHead>
                  <TableHead>{t("shield.events.cols.ip")}</TableHead>
                  <TableHead>{t("shield.events.cols.result")}</TableHead>
                  <TableHead>{t("shield.events.cols.request")}</TableHead>
                  <TableHead className="hidden lg:table-cell">
                    {t("shield.events.cols.rule")}
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {initial.isPending
                  ? Array.from({ length: 5 }, (_, i) => i + 1).map((i) => (
                      <TableRow key={i}>
                        <TableCell colSpan={5}>
                          <Skeleton className="h-6" />
                        </TableCell>
                      </TableRow>
                    ))
                  : !events.length && (
                      <TableRow className="hover:bg-transparent">
                        <TableCell colSpan={5} className="p-0">
                          <EmptyRow>{t("shield.events.empty")}</EmptyRow>
                        </TableCell>
                      </TableRow>
                    )}
                {events.map((e) => (
                  <TableRow
                    key={e.id}
                    onActivate={() => {
                      openIp(e.ip);
                    }}
                    className={cn([
                      "cursor-pointer",
                      e.fresh && "animate-[shield-new_1.5s_ease-out]",
                    ])}
                  >
                    <TableCell className="text-muted-foreground text-xs tabular-nums">
                      {ago(e.at, now)}
                    </TableCell>
                    <TableCell>
                      <span className="flex items-center gap-1.5 text-xs">
                        <span className="font-mono font-medium">{e.ip}</span>
                        <span className="text-muted-foreground">{e.country}</span>
                      </span>
                    </TableCell>
                    <TableCell>
                      <Badge variant={toneBadge[eventBadge[eventTone(e)]]}>{eventLabel(e)}</Badge>
                    </TableCell>
                    <TableCell className="max-w-0 w-full">
                      <code className="text-foreground/90 block truncate font-mono text-xs">
                        {eventRequest(e, ruleNames)}
                      </code>
                    </TableCell>
                    <TableCell className="text-muted-foreground hidden max-w-60 truncate text-xs lg:table-cell">
                      {e.rule_id && ruleNames.get(e.rule_id)
                        ? ruleNames.get(e.rule_id)
                        : wafSummary(e) || "—"}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </ListCard>
        </TabsContent>
        <TabsContent value="sites" className="flex flex-col gap-3">
          <p className="text-muted-foreground px-1 text-sm">{t("shield.sites.hint")}</p>
          <ListCard>
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>{t("shield.sites.cols.site")}</TableHead>
                  <TableHead>{t("shield.sites.cols.mode")}</TableHead>
                  {waf?.available && <TableHead>{t("shield.sites.cols.waf")}</TableHead>}
                </TableRow>
              </TableHeader>
              <TableBody>
                {state.data && !state.data.sites.length && (
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={3} className="p-0">
                      <EmptyRow>{t("shield.sites.empty")}</EmptyRow>
                    </TableCell>
                  </TableRow>
                )}
                {(state.data?.sites ?? []).map((s) => (
                  <TableRow key={s.id} className="hover:bg-transparent">
                    <TableCell
                      className={cn([" font-medium", !s.enabled && "text-muted-foreground"])}
                    >
                      <span className="flex items-center gap-2">
                        {s.domain || s.name}
                        {s.inactive && <Badge variant="warning">{t("shield.sites.custom")}</Badge>}
                        {s.conflict && (
                          <Badge variant="warning">{t("shield.sites.conflict")}</Badge>
                        )}
                      </span>
                    </TableCell>
                    <TableCell className="w-0">
                      <SegmentedControl
                        value={s.mode}
                        options={modeOptions}
                        disabled={!!s.inactive && s.mode === "off"}
                        size="sm"
                        onValueChange={(v) => void setMode(s, v)}
                      />
                    </TableCell>
                    {waf?.available && (
                      <TableCell className="w-0 text-xs">
                        <TextButton
                          muted
                          onClick={() => {
                            openWaf();
                          }}
                        >
                          {waf.sites[s.id]
                            ? `${t(`shield.waf.modes.${waf.sites[s.id]!.mode}`)} · PL${waf.sites[s.id]!.paranoia}`
                            : t("shield.sites.wafNone")}
                        </TextButton>
                      </TableCell>
                    )}
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </ListCard>
        </TabsContent>
      </Tabs>
      <Sheet open={presetsOpen} onOpenChange={setPresetsOpen}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>{t("shield.presets.title")}</SheetTitle>
            <SheetDescription>{t("shield.presets.hint")}</SheetDescription>
          </SheetHeader>
          <SheetBody className="divide-y">
            {(state.data?.presets ?? []).map((p) => (
              <label
                key={p.key}
                className="hover:bg-muted/50 flex cursor-pointer items-start gap-3 px-5 py-3"
              >
                <div className="flex min-w-0 flex-1 flex-col">
                  <span className="truncate text-sm font-medium">{p.name}</span>
                  <span className="text-muted-foreground text-xs">{presetText(p)}</span>
                </div>
                <Switch
                  checked={p.enabled}
                  disabled={presetBusy === p.key}
                  onCheckedChange={(v) => void togglePreset(p, v)}
                  className="mt-0.5"
                />
              </label>
            ))}
          </SheetBody>
        </SheetContent>
      </Sheet>
      <Dialog open={presetDialog} onOpenChange={setPresetDialog}>
        <DialogContent className="sm:max-w-[560px]">
          <DialogHeader>
            <DialogTitle>
              {t("shield.presets.enable", {
                name: presetTarget?.name ?? "",
              })}
            </DialogTitle>
            <DialogDescription>{t("shield.presets.scopeHint")}</DialogDescription>
          </DialogHeader>
          <div className="flex min-w-0 flex-col gap-3">
            <div>
              <SegmentedControl
                value={presetScope}
                onValueChange={setPresetScope}
                options={presetScopes}
              />
            </div>
            {presetScope === "some" && (
              <div className="flex max-h-64 flex-col divide-y overflow-y-auto rounded-lg border">
                {(state.data?.sites ?? []).map((s) => (
                  <label
                    key={s.id}
                    className="hover:bg-muted/50 flex cursor-pointer items-center gap-2.5 px-3 py-2 text-xs"
                  >
                    <Checkbox
                      checked={presetSites.includes(s.id)}
                      onCheckedChange={(v) => {
                        setPresetSites(
                          v ? [...presetSites, s.id] : presetSites.filter((x) => x !== s.id),
                        );
                      }}
                    />
                    <span className="truncate">{s.domain || s.name}</span>
                  </label>
                ))}
                {!state.data?.sites?.length && (
                  <EmptyRow className="py-4">{t("shield.sites.empty")}</EmptyRow>
                )}
              </div>
            )}
          </div>
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setPresetDialog(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button
              disabled={!!presetBusy || (presetScope === "some" && !presetSites.length)}
              onClick={() => void enablePreset()}
            >
              {t("shield.presets.turnOn")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ShieldRuleSheet
        open={ruleOpen}
        onOpenChange={setRuleOpen}
        rule={editing}
        preset={preset}
        sites={state.data?.sites ?? []}
        hits={editing ? (hits.get(editing.id) ?? 0) : undefined}
        geoip={
          state.data?.geoip ?? {
            country: false,
            asn: false,
          }
        }
        fingerprints={!!state.data?.fingerprints}
      />
      <ShieldIpSheet
        open={ipOpen}
        onOpenChange={setIpOpen}
        ip={ip}
        rules={rules}
        onExclude={openWaf}
      />
      <ShieldWafSheet
        open={wafOpen}
        onOpenChange={setWafOpen}
        waf={waf}
        sites={state.data?.sites ?? []}
        prefill={wafPrefill}
      />
      <ShieldSettingsSheet open={settingsOpen} onOpenChange={setSettingsOpen} />
    </>
  );
}
