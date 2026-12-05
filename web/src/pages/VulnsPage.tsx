import KpiStrip from "@/components/KpiStrip";
import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { useRoute, useRouter, RouterLink } from "@/lib/nav";
import { useState, useEffect, useRef, Fragment } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  ArrowDown,
  ArrowUp,
  Bug,
  CirclePause,
  CalendarOff,
  CircleCheck,
  Clock,
  Container,
  Pencil,
  Plus,
  RefreshCw,
  Settings2,
  Skull,
  Sparkles,
  Trash2,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  controlVulnResponse,
  deleteVulnIgnore,
  getVulnAdvisor,
  getVulnImages,
  getVulnResponse,
  listVulnIgnores,
  listSystemTasks,
  listVulnResponses,
  scanVulns,
  setSystemTaskPaused,
  updateVulnResponse,
  updateVulnSources,
  type VulnAdvisory,
  type VulnImageCheck,
  type VulnIgnore,
  type VulnPolicy,
  type VulnResponse,
  type VulnResponseSettings,
  getVulnSources,
} from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ConfirmDialog from "@/components/ConfirmDialog";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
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
import AdvisorySheet from "@/components/vulns/AdvisorySheet";
import ImageCheckSheet from "@/components/vulns/ImageCheckSheet";
import VulnEngineDialog from "@/components/vulns/VulnEngineDialog";
import VulnSettingsSheet, { type VulnSettingsTab } from "@/components/vulns/VulnSettingsSheet";
import AiVerdict from "@/components/vulns/AiVerdict";
import PolicySheet from "@/components/vulns/PolicySheet";
import {
  actionIcon,
  checkResultTone,
  checkSummary,
  controls,
  epssText,
  kindIcons,
  noteText,
  severityDot,
  severityVariant,
  sourcesBody,
  stateTile,
  stateVariant,
  subjectLink,
  targetIcons,
  vulnSeverities,
  type ControlOp,
} from "@/components/vulns/vulns";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { duration } from "@/components/settings/ua";
import { imageRef } from "@/components/containers/image";
import StatusBadge from "@/components/StatusBadge";
import SearchInput from "@/components/SearchInput";
import SkeletonRows from "@/components/SkeletonRows";

type Tab = "advisories" | "responses" | "targets" | "policies" | "ignored" | "checks";
type Props = Record<string, never>;
export default function VulnsPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const status = useQuery({
    ...queries.vulns(),
    refetchInterval: (q): number | false => (q.state.data?.running ? 5_000 : false),
  });
  const advisories = useQuery(queries.vulnAdvisories());
  const live = useQuery(queries.vulnResponses());
  const history = useQuery({
    queryKey: ["vuln-responses", "all"],
    queryFn: async () => (await listVulnResponses()).data.items,
  });
  const settings = useQuery({
    queryKey: ["vuln-response-settings"],
    queryFn: async () => (await getVulnResponse()).data,
  });
  const advisor = useQuery({
    queryKey: ["vuln-advisor"],
    queryFn: async () => (await getVulnAdvisor()).data,
  });
  const advisorOn = !!advisor.data?.enabled && !!advisor.data.ready;
  const images = useQuery({
    queryKey: ["vuln-images"],
    queryFn: async () => (await getVulnImages()).data,
    refetchInterval: 60_000,
  });
  const checks = images.data?.checks ?? [];
  const checkId = typeof route.query.check === "string" ? route.query.check : undefined;
  const openCheck = checks.find((c) => c.id === checkId);
  const checkOpen = !!checkId;
  const setCheckOpen = (v: boolean) => {
    if (!v) void router.patch({ check: undefined });
  };
  function showCheck(c: VulnImageCheck) {
    void router.patch({ check: c.id });
  }
  const ignores = useQuery({
    queryKey: ["vuln-ignores"],
    queryFn: async () => (await listVulnIgnores()).data.items,
  });
  const sites = useQuery(queries.sites());
  const system = useQuery({
    queryKey: ["cron", "system"],
    queryFn: async () => (await listSystemTasks()).data.items,
  });
  const scheduleOff = !!system.data?.find((x) => x.key === "vulns.scan")?.paused;
  const sources = useQuery({
    queryKey: ["vuln-sources"],
    queryFn: async () => (await getVulnSources()).data,
  });
  const every = { d: duration((sources.data?.check_minutes ?? 60) * 60) };
  const [enabling, setEnabling] = useState(false);
  const st = status.data;
  const running = !!st?.running;
  const tabs: Tab[] = ["advisories", "responses", "targets", "policies", "ignored", "checks"];
  const settingsKeys: VulnSettingsTab[] = ["sources", "images", "responses"];
  const settingsTab = settingsKeys.find((k) => k === route.query.settings);
  const setSettingsTab = (v: VulnSettingsTab | undefined) => void router.patch({ settings: v });
  useEffect(() => {
    if (route.hash === "#images" || route.hash === "#sources")
      void router.replace({
        query: {
          settings: route.hash.slice(1),
        },
        hash: "",
      });
  }, [route.hash, router]);
  const tab = (() => {
    if (typeof route.query.r === "string") return "responses";
    const key = route.hash.slice(1) as Tab;
    return tabs.includes(key) ? key : "advisories";
  })();
  const setTab = (v: string) => void router.patch({ r: undefined }, `#${v}`);
  const engineLink = (() => {
    if (st?.engine === "osv")
      return {
        href: "https://osv.dev",
        label: "OSV.dev",
      };
    if (st?.engine === "trivy")
      return {
        href: "https://trivy.dev",
        label: `Trivy ${st.trivy_version}`,
      };
    return undefined;
  })();
  const [starting, setStarting] = useState(false);
  const [choosing, setChoosing] = useState(false);
  async function scan() {
    if (!st?.engine) {
      setChoosing(true);
      return;
    }
    setStarting(true);
    try {
      await scanVulns();
      await qc.invalidateQueries({
        queryKey: ["vulns"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setStarting(false);
    }
  }
  const scannerOff = !!st?.disabled;
  const [turningOn, setTurningOn] = useState(false);
  async function turnScannerOn() {
    const s = sources.data;
    if (!s) return;
    setTurningOn(true);
    try {
      await withSudo(() => updateVulnSources({ body: { ...sourcesBody(s), disabled: false } }));
      await qc.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith("vuln") });
      notifySuccess(t("vulns.engine.turnedOn"));
      await scanVulns();
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setTurningOn(false);
    }
  }
  async function enableSchedule() {
    setEnabling(true);
    try {
      await withSudo(() =>
        setSystemTaskPaused({
          path: {
            key: "vulns.scan",
          },
          body: {
            paused: false,
          },
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["cron", "system"],
      });
      notifySuccess(t("vulns.schedule.enabled"));
    } catch (err) {
      notifyError(err);
    } finally {
      setEnabling(false);
    }
  }
  const prevRunning = useRef(running);
  useEffect(() => {
    const before = prevRunning.current;
    prevRunning.current = running;
    if (before && !running)
      void Promise.all(
        ["vuln-advisories", "vuln-responses"].map((k) =>
          qc.invalidateQueries({
            queryKey: [k],
          }),
        ),
      );
  }, [running, qc]);
  const lastScan = (() => {
    const s = st;
    if (!s?.last_scan) return t("vulns.neverScanned");
    return t("vulns.lastScan", {
      when: formatRelative(s.last_scan),
      took: s.duration ? `${Math.round(s.duration)} s` : "—",
    });
  })();
  const dbLine = (() => {
    const s = st;
    if (!s) return "";
    return [
      s.db_updated_at
        ? t("vulns.dbUpdated", {
            when: formatRelative(s.db_updated_at),
          })
        : "",
      s.intel_at
        ? t("vulns.intelUpdated", {
            when: formatRelative(s.intel_at),
          })
        : "",
    ]
      .filter(Boolean)
      .join(" · ");
  })();
  const [scope, setScope] = useState<"runtime" | "host" | "all">("runtime");
  const [sevFilter, setSevFilter] = useState<VulnAdvisory["severity"] | "kev" | null>(null);
  const [search, setSearch] = useState("");
  const items = advisories.data ?? [];
  const onHost = (a: VulnAdvisory) => a.affected.some((f) => f.target_kind === "host");
  const hostItems = items.filter(onHost);
  if (!hostItems.length && scope === "host") setScope("runtime");
  const scoped = (() => {
    if (scope === "runtime") return items.filter((a) => a.runtime);
    return scope === "host" ? hostItems : items;
  })();
  const kpis = [
    ...vulnSeverities.map((s) => ({
      key: s,
      label: t(`vulns.sev.${s}`),
      n:
        scope === "host"
          ? hostItems.filter((a) => a.severity === s).length
          : (st?.open_runtime?.[s] ?? 0),
      total: st?.open?.[s] ?? 0,
      dot: severityDot[s],
    })),
    {
      key: "kev" as const,
      label: "KEV",
      n: scoped.filter((a) => a.intel.kev).length,
      total: st?.kev ?? 0,
      dot: "bg-destructive",
    },
  ];
  const rows = (() => {
    const q = search.trim().toLowerCase();
    return scoped.filter((a) => {
      if (sevFilter === "kev" ? !a.intel.kev : sevFilter && a.severity !== sevFilter) return false;
      if (!q) return true;
      return (
        a.id.toLowerCase().includes(q) ||
        a.title?.toLowerCase().includes(q) ||
        a.affected.some(
          (f) => f.pkg.toLowerCase().includes(q) || f.target_name.toLowerCase().includes(q),
        )
      );
    });
  })();
  const scopeOptions = [
    {
      value: "runtime" as const,
      label: t("vulns.scope.runtime"),
      count: items.filter((a) => a.runtime).length,
    },
    ...(hostItems.length
      ? [
          {
            value: "host" as const,
            label: t("vulns.scope.host"),
            count: hostItems.length,
          },
        ]
      : []),
    {
      value: "all" as const,
      label: t("vulns.scope.all"),
      count: items.length,
    },
  ];
  function pkgs(a: VulnAdvisory) {
    const names = [...new Set(a.affected.map((f) => f.pkg))];
    return names.length > 2
      ? `${names.slice(0, 2).join(", ")} +${names.length - 2}`
      : names.join(", ");
  }
  function where(a: VulnAdvisory) {
    const names = [
      ...new Set(
        a.affected.flatMap((f) => (f.sites.length ? f.sites.map((s) => s.name) : [f.target_name])),
      ),
    ];
    return names.length > 3
      ? `${names.slice(0, 3).join(", ")} +${names.length - 3}`
      : names.join(", ");
  }
  const selected = typeof route.query.v === "string" ? route.query.v : undefined;
  const sheetOpen = !!selected;
  const setSheetOpen = (v: boolean) => {
    if (!v) void router.patch({ v: undefined });
  };
  function openAdvisory(id: string) {
    void router.patch({ v: id });
  }
  const highlight = typeof route.query.r === "string" ? route.query.r : "";
  const liveItems = live.data ?? [];
  const pastItems = (history.data ?? [])
    .filter((r) => !liveItems.some((l) => l.id === r.id))
    .slice(0, 30);
  function responseTitle(r: VulnResponse) {
    return t(`vulns.response.title.${r.kind}`, {
      name: r.subject_name,
    });
  }
  function responseMeta(r: VulnResponse) {
    const parts: string[] = [];
    if (r.state === "pending" && r.due_at)
      parts.push(
        t("vulns.response.dueAt", {
          at: formatDate(r.due_at),
          rel: formatRelative(r.due_at),
        }),
      );
    if (r.state === "active" && r.acted_at)
      parts.push(
        t("vulns.response.actedAt", {
          rel: formatRelative(r.acted_at),
        }),
      );
    if (r.closed_at) parts.push(formatRelative(r.closed_at));
    if (r.policy_name) parts.push(r.policy_name);
    if (r.actor && r.actor !== "vulns") parts.push(r.actor);
    return parts.join(" · ");
  }
  const [busyOp, setBusyOp] = useState("");
  const [confirmAct, setConfirmAct] = useState<VulnResponse | null>(null);
  const [confirmOpen, setConfirmOpen] = useState(false);
  async function control(r: VulnResponse, op: ControlOp, minutes?: number) {
    if (op === "act" && !confirmOpen) {
      setConfirmAct(r);
      setConfirmOpen(true);
      return;
    }
    setBusyOp(`${r.id}:${op}`);
    try {
      await withSudo(() =>
        controlVulnResponse({
          path: {
            id: r.id,
            op,
          },
          body: minutes
            ? {
                minutes,
              }
            : undefined,
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["vuln-responses"],
      });
      notifySuccess(
        t(`vulns.response.done.${op}`, {
          name: r.subject_name,
        }),
      );
      setConfirmOpen(false);
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setBusyOp("");
    }
  }
  const sitesById = new Map((sites.data ?? []).map((s) => [s.id, s]));
  const policies = settings.data?.policies ?? [];
  const [savingSettings, setSavingSettings] = useState(false);
  const [policyErrors, setPolicyErrors] = useState<Record<string, string>>({});
  async function saveSettings(next: VulnResponseSettings, ok?: string) {
    setSavingSettings(true);
    try {
      await withSudo(() =>
        updateVulnResponse({
          body: next,
        }),
      );
      await Promise.all(
        ["vuln-response-settings", "vuln-responses"].map((k) =>
          qc.invalidateQueries({
            queryKey: [k],
          }),
        ),
      );
      if (ok) notifySuccess(ok);
      return true;
    } catch (err) {
      const fe = fieldErrors(err);
      setPolicyErrors(
        Object.fromEntries(
          Object.entries(fe.fields).map(([k, v]) => [k.replace(/^policies\[\d+\]\./, ""), v]),
        ),
      );
      if (fe.message || !Object.keys(fe.fields).length) notifyError(err);
      return false;
    } finally {
      setSavingSettings(false);
    }
  }
  function withPolicies(list: VulnPolicy[]): VulnResponseSettings {
    const s = settings.data!;
    return {
      ...s,
      policies: list,
    };
  }
  async function toggle(p: VulnPolicy, enabled: boolean) {
    await saveSettings(
      withPolicies(
        policies.map((x) =>
          x.id === p.id
            ? {
                ...x,
                enabled,
              }
            : x,
        ),
      ),
    );
  }
  async function move(i: number, d: -1 | 1) {
    const list = [...policies];
    const [p] = list.splice(i, 1);
    list.splice(i + d, 0, p!);
    await saveSettings(withPolicies(list));
  }
  const [editing, setEditing] = useState<VulnPolicy | null>(null);
  const [policyOpen, setPolicyOpen] = useState(false);
  function editPolicy(p: VulnPolicy | null) {
    setEditing(p);
    setPolicyErrors({});
    setPolicyOpen(true);
  }
  async function savePolicy(p: VulnPolicy) {
    const list = editing ? policies.map((x) => (x.id === editing!.id ? p : x)) : [...policies, p];
    if (
      await saveSettings(
        withPolicies(list),
        t("vulns.policy.saved", {
          name: p.name,
        }),
      )
    )
      setPolicyOpen(false);
  }
  const [deleting, setDeleting] = useState<VulnPolicy | null>(null);
  const [deleteOpen, setDeleteOpen] = useState(false);
  function askDelete(p: VulnPolicy) {
    setDeleting(p);
    setDeleteOpen(true);
  }
  async function removePolicy() {
    if (!deleting) return;
    if (
      await saveSettings(
        withPolicies(policies.filter((x) => x.id !== deleting!.id)),
        t("common.deleted"),
      )
    )
      setDeleteOpen(false);
  }
  function policySummary(p: VulnPolicy) {
    const parts: string[] = [
      t("vulns.policy.sum.severity", {
        s: t(`vulns.sev.${p.min_severity}`),
      }),
    ];
    const sig: string[] = [];
    if (p.signals.kev) sig.push("KEV");
    if (p.signals.epss) sig.push(`EPSS ≥ ${epssText(p.signals.epss)}`);
    if (p.signals.new_hours) sig.push(t("vulns.policy.sum.new", { n: p.signals.new_hours }));
    parts.push(sig.length ? sig.join(t("vulns.policy.sum.or")) : t("vulns.policy.sum.anySignal"));
    parts.push(p.roles.map((r) => tx(`vulns.role.${r}`)).join(", "));
    if (p.include_dev) parts.push(t("vulns.policy.sum.dev"));
    if (p.exposure === "public") parts.push(t("vulns.policy.sum.public"));
    if (p.sites.length) parts.push(p.sites.map((id) => sitesById.get(id)?.name ?? id).join(", "));
    return parts.join(" · ");
  }
  function policyAction(p: VulnPolicy) {
    const a = t(`vulns.action.${p.action}`);
    if (p.action === "notify") return a;
    return `${a} · ${t("vulns.policy.sum.grace", { n: p.grace_minutes })}`;
  }
  const targets = st?.targets ?? [];
  async function unignore(i: VulnIgnore) {
    try {
      await deleteVulnIgnore({
        path: {
          id: i.id,
        },
      });
      await Promise.all(
        ["vuln-ignores", "vuln-advisories", "vulns"].map((k) =>
          qc.invalidateQueries({
            queryKey: [k],
          }),
        ),
      );
      notifySuccess(
        t("vulns.ignore.removed", {
          id: i.vuln_id,
        }),
      );
    } catch (err) {
      notifyError(err);
    }
  }
  function targetName(id?: string) {
    if (!id) return t("vulns.ignore.everywhere");
    return targets.find((x) => x.id === id)?.name ?? id;
  }
  return (
    <div className="flex flex-col gap-5">
      <PageHeader
        title={t("vulns.title")}
        subtitle={t("vulns.subtitle")}
        tag={engineLink?.label}
        tagHref={engineLink?.href}
      >
        <Button
          variant="outline"
          onClick={() => {
            setSettingsTab("sources");
          }}
        >
          <Settings2 />
          {t("vulns.settings.button")}
        </Button>
        {tab === "policies" ? (
          <Button
            variant="outline"
            disabled={!settings.data}
            onClick={() => {
              editPolicy(null);
            }}
          >
            <Plus />
            {t("vulns.policy.add")}
          </Button>
        ) : null}
        <Button disabled={running || starting || scannerOff} onClick={scan}>
          {running || starting ? <Spinner swap /> : <RefreshCw />}
          {running ? t("vulns.scanning") : t("vulns.scan")}
        </Button>
      </PageHeader>
      {scannerOff ? (
        <Alert>
          <CirclePause />
          <AlertTitle>{t("vulns.engine.offBanner")}</AlertTitle>
          <AlertDescription>{t("vulns.engine.offHint")}</AlertDescription>
          <AlertAction>
            <Button variant="outline" disabled={turningOn || !sources.data} onClick={turnScannerOn}>
              {turningOn ? <Spinner /> : null}
              {t("vulns.engine.turnOn")}
            </Button>
          </AlertAction>
        </Alert>
      ) : scheduleOff ? (
        <Alert>
          <CalendarOff />
          <AlertTitle>{t("vulns.schedule.off")}</AlertTitle>
          <AlertDescription>{t("vulns.schedule.hint", every)}</AlertDescription>
          <AlertAction>
            <Button variant="outline" disabled={enabling} onClick={enableSchedule}>
              {enabling ? <Spinner /> : null}
              {t("vulns.schedule.enable")}
            </Button>
          </AlertAction>
        </Alert>
      ) : null}
      {status.isError ? (
        <ErrorAlert>{describeError(status.error)}</ErrorAlert>
      ) : st?.last_error ? (
        <ErrorAlert>{st.last_error}</ErrorAlert>
      ) : null}
      <Tabs value={tab} onValueChange={setTab} className="gap-5">
        <TabsList variant="line">
          <TabsTrigger value="advisories">
            {t("vulns.tabs.advisories")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {items.filter((a) => a.runtime).length}
            </span>
          </TabsTrigger>
          <TabsTrigger value="responses">
            {t("vulns.tabs.responses")}{" "}
            <span className="text-muted-foreground text-xs tabular-nums">{liveItems.length}</span>
            {liveItems.some((r) => r.state === "active" || r.state === "pending") ? (
              <span className="bg-destructive size-1.5 rounded-full" />
            ) : null}
          </TabsTrigger>
          <TabsTrigger value="targets">
            {t("vulns.tabs.targets")}
            <span className="text-muted-foreground text-xs tabular-nums">{targets.length}</span>
          </TabsTrigger>
          <TabsTrigger value="policies">
            {t("vulns.tabs.policies")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {policies.filter((p) => p.enabled).length}
            </span>
          </TabsTrigger>
          <TabsTrigger value="ignored">
            {t("vulns.tabs.ignored")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {ignores.data?.length ?? 0}
            </span>
          </TabsTrigger>
          <TabsTrigger value="checks">
            {t("vulns.tabs.checks")}
            <span className="text-muted-foreground text-xs tabular-nums">{checks.length}</span>
          </TabsTrigger>
        </TabsList>
        <TabsContent value="advisories" className="flex flex-col gap-5">
          <KpiStrip
            items={kpis.map((k) => ({
              label: k.label,
              mark: k.dot,
              value: k.n,
              sub: k.total > k.n ? t("vulns.kpiTotal", { n: k.total }) : t("vulns.kpiRuntimeOnly"),
              pressed: sevFilter === k.key,
              onPress: () => setSevFilter(sevFilter === k.key ? null : k.key),
            }))}
          />
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-3">
              <SegmentedControl value={scope} onValueChange={setScope} options={scopeOptions} />
              <SearchInput
                className="w-64 max-w-full"
                value={search}
                onValueChange={setSearch}
                placeholder={t("vulns.search")}
              />
            </div>
            <span className="text-muted-foreground text-xs">
              {lastScan}
              {dbLine ? (
                <>
                  {" · "}
                  {dbLine}
                </>
              ) : null}
            </span>
          </div>
          <ListCard>
            {advisories.isPending ? (
              <SkeletonRows count={4} className="p-4" />
            ) : !scoped.length ? (
              <Empty className="py-12">
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <Bug />
                  </EmptyMedia>
                  <EmptyTitle>
                    {st && !st.engine
                      ? t("vulns.engine.emptyTitle")
                      : st?.last_scan
                        ? t("vulns.cleanTitle")
                        : t("vulns.emptyTitle")}
                  </EmptyTitle>
                  <EmptyDescription>
                    {st && !st.engine
                      ? t("vulns.engine.emptyHint")
                      : st?.last_scan
                        ? t(`vulns.cleanHint.${scope}`)
                        : t("vulns.emptyHint", every)}
                  </EmptyDescription>
                </EmptyHeader>
                {st && !st.engine ? (
                  <Button
                    onClick={() => {
                      setChoosing(true);
                    }}
                  >
                    {t("vulns.engine.choose")}
                  </Button>
                ) : null}
              </Empty>
            ) : (
              <div className="overflow-x-auto">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead className="w-[88px] pl-4">{t("vulns.col.severity")}</TableHead>
                      <TableHead>{t("vulns.col.advisory")}</TableHead>
                      <TableHead>{t("vulns.col.packages")}</TableHead>
                      <TableHead>{t("vulns.col.where")}</TableHead>
                      <TableHead className="text-right">EPSS</TableHead>
                      <TableHead className="pr-4 text-right">{t("vulns.col.fix")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {rows.map((a) => (
                      <TableRow
                        key={a.id}
                        onActivate={() => {
                          openAdvisory(a.id);
                        }}
                        className="cursor-pointer"
                      >
                        <TableCell className="pl-4">
                          <Badge variant={severityVariant[a.severity]} className="capitalize">
                            {a.severity}
                          </Badge>
                        </TableCell>
                        <TableCell className="max-w-[360px]">
                          <div className="flex flex-col gap-0.5">
                            <span className="flex items-center gap-2">
                              <code className="font-mono text-xs font-medium">{a.id}</code>
                              {a.intel.kev ? (
                                <Badge variant="destructive" className="gap-0.5">
                                  <Skull className="size-2.5" />
                                  KEV
                                </Badge>
                              ) : null}
                              {!a.runtime && !onHost(a) ? (
                                <Badge variant="outline">{t("vulns.notRuntime")}</Badge>
                              ) : null}
                            </span>
                            <span
                              title={a.title}
                              className="text-muted-foreground truncate text-xs"
                            >
                              {a.title}
                            </span>
                          </div>
                        </TableCell>
                        <TableCell className="max-w-[220px]">
                          <code className="block truncate font-mono text-xs">{pkgs(a)}</code>
                        </TableCell>
                        <TableCell className="max-w-[220px]">
                          <span className="block truncate text-xs">{where(a)}</span>
                        </TableCell>
                        <TableCell className="text-right font-mono text-xs tabular-nums">
                          {epssText(a.intel.epss)}
                        </TableCell>
                        <TableCell className="pr-4 text-right">
                          <span
                            className={cn([
                              "text-xs whitespace-nowrap",
                              a.fixable ? "text-success" : "text-muted-foreground",
                            ])}
                          >
                            {a.fixable ? t("vulns.fixable") : t("vulns.noFix")}
                          </span>
                        </TableCell>
                      </TableRow>
                    ))}
                    {!rows.length ? (
                      <TableRow>
                        <TableCell colSpan={6} className="p-0">
                          <EmptyRow>{t("vulns.noneInFilter")}</EmptyRow>
                        </TableCell>
                      </TableRow>
                    ) : null}
                  </TableBody>
                </Table>
              </div>
            )}
          </ListCard>
        </TabsContent>
        <TabsContent value="responses">
          <ListCard>
            {live.isPending ? (
              <SkeletonRows count={2} className="gap-3 p-4" />
            ) : (
              <div className="divide-y">
                {!liveItems.length ? (
                  <EmptyRow
                    icon={<CircleCheck className="text-success" />}
                    title={t("vulns.response.none")}
                  />
                ) : null}
                {liveItems.map((r) => (
                  <div
                    key={r.id}
                    className={cn([
                      "flex flex-col gap-3 px-4 py-3.5 sm:flex-row sm:items-start",
                      highlight === r.id && "bg-muted/50",
                    ])}
                  >
                    <span
                      className={cn([
                        "flex size-8 shrink-0 items-center justify-center rounded-lg border",
                        stateTile[r.state],
                      ])}
                    >
                      <Dynamic is={kindIcons[r.kind]} className="size-4" />
                    </span>
                    <div className="flex min-w-0 flex-1 flex-col gap-1">
                      <div className="flex flex-wrap items-baseline gap-2">
                        {subjectLink(r) ? (
                          <RouterLink
                            to={subjectLink(r)!}
                            className="text-sm font-semibold hover:underline"
                          >
                            {responseTitle(r)}
                          </RouterLink>
                        ) : (
                          <span className="text-sm font-semibold">{responseTitle(r)}</span>
                        )}
                        <Badge variant={stateVariant[r.state]}>{t(`vulns.state.${r.state}`)}</Badge>
                      </div>
                      {r.note ? (
                        <span className="text-muted-foreground text-xs break-words">
                          {noteText(tx, r.note)}
                        </span>
                      ) : null}
                      <span className="text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                        {responseMeta(r) ? <span>{responseMeta(r)}</span> : null}
                        <span className="flex flex-wrap items-center gap-1">
                          <Bug className="size-3" />
                          {r.vulns.slice(0, 6).map((id, k) => (
                            <Fragment key={id}>
                              <TextButton
                                muted
                                onClick={() => {
                                  openAdvisory(id);
                                }}
                                className="font-mono"
                              >
                                {id}
                              </TextButton>
                              {k < Math.min(r.vulns.length, 6) - 1 ? <>,</> : null}
                            </Fragment>
                          ))}
                          {r.vulns.length > 6 ? (
                            <span>{t("vulns.response.more", { n: r.vulns.length - 6 })}</span>
                          ) : null}
                        </span>
                      </span>
                      {r.ai ? <AiVerdict verdict={r.ai} className="mt-1" /> : null}
                    </div>
                    <div className="flex shrink-0 flex-wrap gap-2">
                      {controls(r, advisorOn).map((op) => (
                        <Fragment key={op}>
                          {op === "postpone" ? (
                            <DropdownMenu>
                              <DropdownMenuTrigger
                                render={<Button variant="outline" size="sm" disabled={!!busyOp} />}
                              >
                                <Clock />
                                {t("vulns.response.op.postpone")}
                              </DropdownMenuTrigger>
                              <DropdownMenuContent align="end">
                                <DropdownMenuGroup>
                                  <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">
                                    {t("vulns.response.postponeBy")}
                                  </DropdownMenuLabel>
                                  {[30, 60, 240, 1440].map((m) => (
                                    <DropdownMenuItem
                                      key={m}
                                      onClick={() => {
                                        void control(r, "postpone", m);
                                      }}
                                    >
                                      {m < 60
                                        ? t("vulns.response.minutes", { n: m })
                                        : t("vulns.response.hours", { n: m / 60 })}
                                    </DropdownMenuItem>
                                  ))}
                                </DropdownMenuGroup>
                              </DropdownMenuContent>
                            </DropdownMenu>
                          ) : (
                            <Button
                              variant={
                                op === "act"
                                  ? "destructive"
                                  : op === "restore"
                                    ? "default"
                                    : "outline"
                              }
                              size="sm"
                              disabled={!!busyOp}
                              onClick={() => {
                                void control(r, op);
                              }}
                            >
                              {busyOp === `${r.id}:${op}` ? (
                                <Spinner swap />
                              ) : op === "advise" ? (
                                <Sparkles />
                              ) : null}
                              {t(`vulns.response.op.${op}`, {
                                action: t(`vulns.action.${r.kind}`),
                              })}
                            </Button>
                          )}
                        </Fragment>
                      ))}
                    </div>
                  </div>
                ))}
                {pastItems.length ? (
                  <>
                    <div className="bg-muted/50 text-muted-foreground flex h-9 items-center px-4 text-xs font-medium">
                      {t("vulns.response.history")}
                    </div>
                    {pastItems.map((r) => (
                      <div key={r.id} className="flex items-center gap-3 px-4 py-2.5 text-xs">
                        <Dynamic
                          is={kindIcons[r.kind]}
                          className="text-muted-foreground size-4 shrink-0"
                        />
                        <span
                          title={r.note ? noteText(tx, r.note) : undefined}
                          className="min-w-0 flex-1 truncate"
                        >
                          {responseTitle(r)}
                        </span>
                        <Badge
                          variant={stateVariant[r.state]}
                          className="hidden shrink-0 sm:inline-flex"
                        >
                          {t(`vulns.state.${r.state}`)}
                        </Badge>
                        <span
                          title={formatDate(r.closed_at ?? r.updated_at)}
                          className="text-muted-foreground w-24 shrink-0 text-right text-xs"
                        >
                          {formatRelative(r.closed_at ?? r.updated_at)}
                        </span>
                      </div>
                    ))}
                  </>
                ) : null}
              </div>
            )}
          </ListCard>
        </TabsContent>
        <TabsContent value="targets">
          <ListCard>
            {!targets.length ? (
              <Empty className="py-12">
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <Container />
                  </EmptyMedia>
                  <EmptyTitle>{t("vulns.targets.empty")}</EmptyTitle>
                  <EmptyDescription>{t("vulns.targets.emptyHint")}</EmptyDescription>
                </EmptyHeader>
              </Empty>
            ) : (
              <div className="overflow-x-auto">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead className="pl-4">{t("vulns.targets.name")}</TableHead>
                      <TableHead>{t("vulns.targets.sites")}</TableHead>
                      <TableHead>{t("vulns.targets.exposure")}</TableHead>
                      <TableHead className="text-right">{t("vulns.targets.packages")}</TableHead>
                      <TableHead>{t("vulns.targets.open")}</TableHead>
                      <TableHead className="pr-4 text-right">
                        {t("vulns.targets.scanned")}
                      </TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {targets.map((x) => (
                      <TableRow key={x.id} className={cn(x.gone && "opacity-50")}>
                        <TableCell className="max-w-[320px] pl-4">
                          <div className="flex items-start gap-2">
                            <Dynamic
                              is={targetIcons[x.kind]}
                              className="text-muted-foreground mt-0.5 size-3.5 shrink-0"
                            />
                            <div className="flex min-w-0 flex-col gap-0.5">
                              <span className="truncate text-sm font-medium">
                                {x.name}
                                {x.runtime && x.runtime !== "docker" ? (
                                  <span className="text-muted-foreground ml-1.5 font-mono text-xs font-normal">
                                    {x.runtime}
                                  </span>
                                ) : null}
                              </span>
                              <code
                                title={x.image || x.kernel || x.path}
                                className="text-muted-foreground truncate font-mono text-xs"
                              >
                                {x.kind === "host"
                                  ? x.kernel || t("vulns.targets.noKernel")
                                  : x.image || x.path}
                                {x.os ? (
                                  <>
                                    {" · "}
                                    {x.os}
                                  </>
                                ) : null}
                              </code>
                              {x.error ? (
                                <span
                                  title={x.error}
                                  className="text-destructive-fg truncate text-xs"
                                >
                                  {x.error}
                                </span>
                              ) : null}
                            </div>
                          </div>
                        </TableCell>
                        <TableCell className="max-w-[200px]">
                          <span className="block truncate text-xs">
                            {x.sites.map((s) => s.name).join(", ") || "—"}
                          </span>
                        </TableCell>
                        <TableCell>
                          <span
                            className={cn([
                              "text-xs",
                              x.exposed ? "text-warning-fg" : "text-muted-foreground",
                            ])}
                          >
                            {x.exposed
                              ? t("vulns.targets.public")
                              : x.kind === "image"
                                ? t("vulns.targets.notRunning")
                                : t("vulns.targets.internal")}
                          </span>
                        </TableCell>
                        <TableCell className="text-right font-mono text-xs tabular-nums">
                          {x.packages}
                        </TableCell>
                        <TableCell>
                          <span className="flex gap-2 font-mono text-xs tabular-nums">
                            {vulnSeverities.map((s) => (
                              <span
                                key={s}
                                title={t(`vulns.sev.${s}`)}
                                className={cn([
                                  "inline-flex items-center gap-1",
                                  !x.open[s] && "text-muted-foreground/70",
                                ])}
                              >
                                <span className={cn(["size-1.5 rounded-full", severityDot[s]])} />
                                {x.open[s]}
                              </span>
                            ))}
                          </span>
                        </TableCell>
                        <TableCell className="text-muted-foreground pr-4 text-right text-xs whitespace-nowrap">
                          {x.scanned_at ? formatRelative(x.scanned_at) : "—"}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            )}
          </ListCard>
        </TabsContent>
        <TabsContent value="policies" className="flex flex-col gap-3">
          <p className="text-muted-foreground px-1 text-sm">{t("vulns.policy.listHint")}</p>
          <ListCard>
            {settings.isPending ? (
              <SkeletonRows count={2} className="p-4" />
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-8">#</TableHead>
                    <TableHead>{t("vulns.policy.cols.policy")}</TableHead>
                    <TableHead>{t("vulns.policy.cols.action")}</TableHead>
                    <TableHead className="hidden md:table-cell">
                      {t("vulns.policy.cols.ai")}
                    </TableHead>
                    <TableHead className="w-0" />
                    <TableHead className="w-0" />
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {policies.map((p, i) => (
                    <TableRow
                      key={p.id}
                      onActivate={() => {
                        editPolicy(p);
                      }}
                      className="cursor-pointer"
                    >
                      <TableCell className="text-muted-foreground font-mono text-xs tabular-nums">
                        {i + 1}
                      </TableCell>
                      <TableCell className={cn(["max-w-[480px]", !p.enabled && "opacity-60"])}>
                        <div className="flex flex-col gap-0.5">
                          <span className="truncate text-sm font-medium">{p.name}</span>
                          <span className="text-muted-foreground text-xs text-pretty">
                            {policySummary(p)}
                          </span>
                        </div>
                      </TableCell>
                      <TableCell className={cn(!p.enabled && "opacity-60")}>
                        <span
                          className={cn([
                            "inline-flex items-center gap-1 text-xs whitespace-nowrap",
                            p.action === "notify" ? "text-muted-foreground" : "text-destructive-fg",
                          ])}
                        >
                          <Dynamic is={actionIcon[p.action]} className="size-3.5" />
                          {policyAction(p)}
                        </span>
                      </TableCell>
                      <TableCell
                        className={cn([
                          "text-muted-foreground hidden text-xs whitespace-nowrap md:table-cell",
                          !p.enabled && "opacity-60",
                        ])}
                      >
                        {p.ai !== "off" ? (
                          <span className="inline-flex items-center gap-1">
                            <Sparkles className="size-3.5" />
                            {t(`vulns.policy.ai.${p.ai}`)}
                          </span>
                        ) : (
                          <>—</>
                        )}
                      </TableCell>
                      <TableCell
                        onClick={(e) => {
                          e.stopPropagation();
                        }}
                      >
                        <Switch
                          checked={p.enabled}
                          disabled={savingSettings}
                          aria-label={p.name}
                          onCheckedChange={(v) => toggle(p, v)}
                        />
                      </TableCell>
                      <TableCell
                        onClick={(e) => {
                          e.stopPropagation();
                        }}
                      >
                        <DropdownMenu>
                          <ActionsTrigger />
                          <DropdownMenuContent align="end">
                            <DropdownMenuItem
                              onClick={() => {
                                editPolicy(p);
                              }}
                            >
                              <Pencil />
                              {t("common.edit")}
                            </DropdownMenuItem>
                            <DropdownMenuItem
                              disabled={i === 0 || savingSettings}
                              onClick={() => {
                                void move(i, -1);
                              }}
                            >
                              <ArrowUp />
                              {t("vulns.policy.up")}
                            </DropdownMenuItem>
                            <DropdownMenuItem
                              disabled={i === policies.length - 1 || savingSettings}
                              onClick={() => {
                                void move(i, 1);
                              }}
                            >
                              <ArrowDown />
                              {t("vulns.policy.down")}
                            </DropdownMenuItem>
                            <DropdownMenuSeparator />
                            <DropdownMenuItem
                              variant="destructive"
                              onClick={() => {
                                askDelete(p);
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
                  {!policies.length ? (
                    <TableRow>
                      <TableCell colSpan={6}>
                        <EmptyRow>{t("vulns.policy.none")}</EmptyRow>
                      </TableCell>
                    </TableRow>
                  ) : null}
                </TableBody>
              </Table>
            )}
          </ListCard>
        </TabsContent>
        <TabsContent value="ignored">
          <ListCard>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("vulns.ignore.cols.advisory")}</TableHead>
                  <TableHead>{t("vulns.ignore.cols.where")}</TableHead>
                  <TableHead>{t("vulns.ignore.cols.reason")}</TableHead>
                  <TableHead className="hidden lg:table-cell">
                    {t("vulns.ignore.cols.added")}
                  </TableHead>
                  <TableHead>{t("vulns.ignore.cols.until")}</TableHead>
                  <TableHead className="w-0" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {(ignores.data ?? []).map((i) => (
                  <TableRow key={i.id}>
                    <TableCell className="whitespace-nowrap">
                      <TextButton
                        onClick={() => {
                          openAdvisory(i.vuln_id);
                        }}
                        className="text-foreground font-mono"
                      >
                        {i.vuln_id}
                      </TextButton>
                    </TableCell>
                    <TableCell className="max-w-[220px]">
                      <span className="block truncate text-xs">
                        {[i.pkg, targetName(i.target_id)].filter(Boolean).join(" · ")}
                      </span>
                    </TableCell>
                    <TableCell className="max-w-[320px]">
                      <span title={i.reason} className="block truncate text-xs">
                        {i.reason || "—"}
                      </span>
                    </TableCell>
                    <TableCell
                      title={formatDate(i.created_at)}
                      className="text-muted-foreground hidden text-xs whitespace-nowrap lg:table-cell"
                    >
                      {[i.actor, formatRelative(i.created_at)].filter(Boolean).join(" · ")}
                    </TableCell>
                    <TableCell className="text-muted-foreground text-xs whitespace-nowrap">
                      {i.expires_at ? formatDate(i.expires_at) : t("vulns.ignore.forever")}
                    </TableCell>
                    <TableCell>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("vulns.ignore.remove")}
                        title={t("vulns.ignore.remove")}
                        onClick={() => {
                          void unignore(i);
                        }}
                      >
                        <Trash2 />
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
                {!ignores.data?.length ? (
                  <TableRow>
                    <TableCell colSpan={6}>
                      <EmptyRow>
                        {t("vulns.ignore.none")} {t("vulns.ignore.noneHint")}
                      </EmptyRow>
                    </TableCell>
                  </TableRow>
                ) : null}
              </TableBody>
            </Table>
          </ListCard>
        </TabsContent>
        <TabsContent value="checks" className="flex flex-col gap-3">
          <p className="text-muted-foreground px-1 text-sm">{t("vulns.images.checks.hint")}</p>
          <ListCard>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("vulns.images.checks.image")}</TableHead>
                  <TableHead>{t("vulns.images.checks.check")}</TableHead>
                  <TableHead>{t("vulns.images.checks.result")}</TableHead>
                  <TableHead className="hidden md:table-cell">
                    {t("vulns.images.checks.found_")}
                  </TableHead>
                  <TableHead className="text-right">{t("vulns.images.checks.when")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {checks.map((c) => (
                  <TableRow
                    key={c.id}
                    onActivate={() => {
                      showCheck(c);
                    }}
                    className="cursor-pointer"
                  >
                    <TableCell className="max-w-[320px]">
                      <div className="flex flex-col gap-0.5">
                        <span title={c.image} className="truncate font-mono text-xs">
                          {imageRef(c.image)}
                        </span>
                        {c.subject ? (
                          <span className="text-muted-foreground truncate text-xs">
                            {c.subject}
                          </span>
                        ) : null}
                      </div>
                    </TableCell>
                    <TableCell className="text-xs whitespace-nowrap">
                      {t(`vulns.images.checks.kind.${c.kind}`)}
                    </TableCell>
                    <TableCell>
                      <StatusBadge tone={checkResultTone[c.result]}>
                        {t(`vulns.images.result.${c.result}`)}
                      </StatusBadge>
                    </TableCell>
                    <TableCell className="hidden md:table-cell">
                      {c.kind === "gate" && c.result !== "error" ? (
                        <span className="flex gap-2 font-mono text-xs tabular-nums">
                          {vulnSeverities.map((sv) => (
                            <span
                              key={sv}
                              className={cn([
                                "inline-flex items-center gap-1",
                                !c.counts[sv] && "text-muted-foreground/70",
                              ])}
                            >
                              <span className={cn(["size-1.5 rounded-full", severityDot[sv]])} />
                              {c.counts[sv] ?? 0}
                            </span>
                          ))}
                        </span>
                      ) : (
                        <span
                          title={checkSummary(tx, c)}
                          className="text-muted-foreground block max-w-[260px] truncate text-xs"
                        >
                          {checkSummary(tx, c)}
                        </span>
                      )}
                    </TableCell>
                    <TableCell
                      title={formatDate(c.at)}
                      className="text-muted-foreground text-right text-xs whitespace-nowrap"
                    >
                      {formatRelative(c.at)}
                    </TableCell>
                  </TableRow>
                ))}
                {!checks.length ? (
                  <TableRow>
                    <TableCell colSpan={5}>
                      <EmptyRow>
                        {t("vulns.images.checks.empty")} {t("vulns.images.checks.emptyHint")}
                      </EmptyRow>
                    </TableCell>
                  </TableRow>
                ) : null}
              </TableBody>
            </Table>
          </ListCard>
        </TabsContent>
      </Tabs>
      <AdvisorySheet id={selected} open={sheetOpen} onOpenChange={setSheetOpen} />
      <ImageCheckSheet open={checkOpen} onOpenChange={setCheckOpen} check={openCheck} />
      <VulnSettingsSheet tab={settingsTab} onTabChange={setSettingsTab} />
      <VulnEngineDialog open={choosing} onOpenChange={setChoosing} />
      <PolicySheet
        open={policyOpen}
        onOpenChange={setPolicyOpen}
        policy={editing}
        sites={sites.data ?? []}
        busy={savingSettings}
        errors={policyErrors}
        onSave={savePolicy}
      />
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        title={
          confirmAct
            ? t(`vulns.response.confirm.${confirmAct.kind}`, {
                name: confirmAct.subject_name,
              })
            : ""
        }
        message={confirmAct ? t(`vulns.response.confirmHint.${confirmAct.kind}`) : ""}
        icon={confirmAct ? kindIcons[confirmAct.kind] : undefined}
        action={
          confirmAct
            ? t("vulns.response.op.act", {
                action: t(`vulns.action.${confirmAct.kind}`),
              })
            : ""
        }
        busy={!!busyOp}
        onConfirm={() => {
          if (confirmAct) void control(confirmAct, "act");
        }}
      />
      <ConfirmDialog
        open={deleteOpen}
        onOpenChange={setDeleteOpen}
        title={t("vulns.policy.deleteTitle", {
          name: deleting?.name ?? "",
        })}
        message={t("vulns.policy.deleteHint")}
        action={t("common.delete")}
        busy={savingSettings}
        onConfirm={removePolicy}
      />
    </div>
  );
}
