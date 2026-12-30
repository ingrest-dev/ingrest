import { useDeadline } from "@/composables/deadline";
import DiffReviewDialog from "@/components/DiffReviewDialog";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useImmer } from "use-immer";
import { useState, useEffect, useEffectEvent, useRef } from "react";
import { cn } from "@/lib/utils";
import {
  Check,
  CircleAlert,
  ListOrdered,
  Plus,
  Settings2,
  ShieldOff,
  Timer,
  TriangleAlert,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  acceptFirewallData,
  applyFirewall,
  confirmFirewall,
  getFirewallCounters,
  getFirewallExposure,
  listFirewallEntries,
  revertFirewall,
  type Config,
  type FirewallLockout,
} from "@/api/gen";
import { ApiError } from "@/api/http";
import KpiStrip from "@/components/KpiStrip";
import PageHeader from "@/components/PageHeader";
import StickyApplyBar from "@/components/StickyApplyBar";
import AddressDialog from "@/components/firewall/AddressDialog";
import EntriesList from "@/components/firewall/EntriesList";
import DenySheet from "@/components/firewall/DenySheet";
import ForwardSheet from "@/components/firewall/ForwardSheet";
import FwExposure from "@/components/firewall/FwExposure";
import FwForwards from "@/components/firewall/FwForwards";
import FwIntel from "@/components/firewall/FwIntel";
import FwOutbound from "@/components/firewall/FwOutbound";
import FwRules from "@/components/firewall/FwRules";
import FwSettingsSheet from "@/components/firewall/FwSettingsSheet";
import FwFail2ban from "@/components/firewall/FwFail2ban";
import FwOrder from "@/components/firewall/FwOrder";
import RuleSheet from "@/components/firewall/RuleSheet";
import AccessSheet from "@/components/firewall/AccessSheet";
import {
  denyKey,
  fail2banBans,
  forwardKey,
  ruleKey,
  accessSources,
  settingsOf,
  withAccess,
  toDeny,
  toDenyDraft,
  toDraft,
  toForward,
  toForwardDraft,
  toRule,
  type DenyDraft,
  type ForwardDraft,
  type FwSettings,
  type RuleDraft,
  type RuleState,
} from "@/components/firewall/fw";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { useDiffReview } from "@/composables/diffReview";
import { describeError, notifyError, notifySuccess, notifyWarning } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

type Tab = "inbound" | "forwarding" | "outbound" | "ports" | "addresses" | "lists" | "fail2ban";
export default function FirewallPage() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const state = useQuery(queries.firewall());
  const exposure = useQuery({
    queryKey: ["firewall-exposure"],
    queryFn: async () => (await getFirewallExposure()).data.items,
  });
  const blocklist = useQuery({
    queryKey: ["firewall-entries", "blocklist"],
    queryFn: async () =>
      (
        await listFirewallEntries({
          path: {
            set: "blocklist",
          },
        })
      ).data.items,
  });
  const allowlist = useQuery({
    queryKey: ["firewall-entries", "allowlist"],
    queryFn: async () =>
      (
        await listFirewallEntries({
          path: {
            set: "allowlist",
          },
        })
      ).data.items,
  });
  const counters = useQuery({
    queryKey: ["firewall-counters", 24],
    queryFn: async () =>
      Object.fromEntries(
        (
          await getFirewallCounters({
            query: {
              hours: 24,
            },
          })
        ).data.items.map((c) => [c.key, c.packets]),
      ),
    refetchInterval: 60_000,
  });
  const [rules, updateRules] = useImmer<RuleDraft[]>([]);
  const [forwards, updateForwards] = useImmer<ForwardDraft[]>([]);
  const [denies, updateDenies] = useImmer<DenyDraft[]>([]);
  const [settings, updateSettings] = useImmer<FwSettings>({
    enabled: false,
    policy: "accept",
    allow_ping: true,
    containers: true,
    ssh_rate: 0,
    drop_log: false,
    trusted_bots_off: false,
    geo_block: [],
    asn_block: [],
    exceptions: [],
    lists: [],
  });
  const [loadedFrom, setLoadedFrom] = useState("");
  const [rowErrors, updateRowErrors] = useImmer<Record<string, Record<string, string>>>({});
  const [forwardFieldErrors, updateForwardFieldErrors] = useImmer<
    Record<string, Record<string, string>>
  >({});
  const [denyFieldErrors, updateDenyFieldErrors] = useImmer<Record<string, Record<string, string>>>(
    {},
  );
  const [generalError, setGeneralError] = useState("");
  const [accessErrors, setAccessErrors] = useState<Record<string, string>>({});
  const fail2ban = useQuery(queries.fail2ban());
  const [accepting, setAccepting] = useState(false);
  async function acceptData() {
    setAccepting(true);
    try {
      await withSudo(() => acceptFirewallData());
      notifySuccess(t("firewall.appliedConfirm"));
      await refresh();
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setAccepting(false);
    }
  }
  const [intelErrors, updateIntelErrors] = useImmer<{
    geo?: string;
    asn?: string;
    exceptions?: string;
    lists: Record<string, string>;
  }>({
    lists: {},
  });
  const [badAsns, setBadAsns] = useState<string[]>([]);
  const base: Config | undefined = state.data?.pending?.config ?? state.data?.config;
  const baseRules = new Map((base?.rules ?? []).map((r) => [r.id, ruleKey(r)]));
  const baseDenies = new Map((base?.outbound ?? []).map((r) => [r.id, denyKey(r)]));
  const baseForwards = new Map((base?.forwards ?? []).map((f) => [f.id, forwardKey(f)]));
  function load(c: Config) {
    updateRules(c.rules.map(toDraft));
    updateForwards((c.forwards ?? []).map(toForwardDraft));
    updateDenies((c.outbound ?? []).map(toDenyDraft));
    updateSettings((d) => {
      Object.assign(d, settingsOf(c));
    });
    setLoadedFrom(JSON.stringify(c));
    setBadAsns([]);
    updateRowErrors({});
    updateForwardFieldErrors({});
    updateDenyFieldErrors({});
    setGeneralError("");
    setAccessErrors({});
    updateIntelErrors({
      lists: {},
    });
  }
  const accessStates = (() => {
    const out: Record<string, RuleState> = {};
    for (const svc of new Set([
      ...(settings.access ?? []).map((a) => a.service),
      ...(base?.access ?? []).map((a) => a.service),
    ])) {
      const now = accessSources(settings, svc);
      const was = base ? accessSources(base, svc) : [];
      if (JSON.stringify(now) !== JSON.stringify(was)) out[svc] = "changed";
    }
    return out;
  })();
  const draftEssentials = (state.data?.essentials ?? []).map((p) => ({
    ...p,
    sources: accessSources(settings, p.service),
  }));
  const denyStates = (() => {
    const out: Record<string, RuleState> = {};
    for (const r of denies) {
      const known = !!r.id && baseDenies.has(r.id);
      if (r.removed) out[r.key] = known ? "removed" : undefined;
      else if (!known) out[r.key] = "new";
      else if (baseDenies.get(r.id) !== denyKey(toDeny(r))) out[r.key] = "changed";
    }
    return out;
  })();
  const forwardStates = (() => {
    const out: Record<string, RuleState> = {};
    for (const f of forwards) {
      const known = !!f.id && baseForwards.has(f.id);
      if (f.removed) out[f.key] = known ? "removed" : undefined;
      else if (!known) out[f.key] = "new";
      else if (baseForwards.get(f.id) !== forwardKey(toForward(f))) out[f.key] = "changed";
    }
    return out;
  })();
  const states = (() => {
    const out: Record<string, RuleState> = {};
    for (const r of rules) {
      if (r.removed) out[r.key] = r.id && baseRules.has(r.id) ? "removed" : undefined;
      else if (!r.id || !baseRules.has(r.id)) out[r.key] = "new";
      else if (baseRules.get(r.id) !== ruleKey(toRule(r))) out[r.key] = "changed";
    }
    return out;
  })();
  const orderChanged = (() => {
    const ids = rules.filter((r) => r.id && !r.removed && baseRules.has(r.id)).map((r) => r.id);
    const was = (base?.rules ?? []).map((r) => r.id).filter((id) => ids.includes(id));
    return ids.join() !== was.join();
  })();
  const settingsChanged =
    !!base &&
    JSON.stringify(
      settingsOf({
        ...settings,
        rules: [],
      }),
    ) !== JSON.stringify(settingsOf(base));
  const changes =
    Object.values(states).filter(Boolean).length +
    Object.values(forwardStates).filter(Boolean).length +
    Object.values(denyStates).filter(Boolean).length +
    (settingsChanged ? 1 : 0) +
    (orderChanged ? 1 : 0);
  const dirty = changes > 0;
  const [seenBase, setSeenBase] = useState<Config | undefined>(undefined);
  if (seenBase !== base) {
    setSeenBase(base);
    if (base && (!dirty || !loadedFrom)) load(base);
  }
  function build(): Config {
    return {
      ...settings,
      asn_block: settings.asn_block?.length ? settings.asn_block : undefined,
      rules: rules.filter((r) => !r.removed).map(toRule),
      forwards: forwards.filter((f) => !f.removed).map(toForward),
      outbound: denies.filter((r) => !r.removed).map(toDeny),
    };
  }
  const tabs = (() => {
    const openContainers = (exposure.data ?? []).filter(
      (e) => e.container && e.status === "public",
    ).length;
    return [
      {
        value: "inbound" as Tab,
        label: t("firewall.tabs.inbound"),
        count: rules.filter((r) => !r.removed).length,
      },
      {
        value: "forwarding" as Tab,
        label: t("firewall.tabs.forwarding"),
        count: forwards.filter((f) => !f.removed).length,
      },
      {
        value: "outbound" as Tab,
        label: t("firewall.tabs.outbound"),
        count: denies.filter((r) => !r.removed).length,
      },
      {
        value: "ports" as Tab,
        label: t("firewall.tabs.ports"),
        count: openContainers
          ? t("firewall.openCount", { n: openContainers })
          : exposure.data?.length,
        warn: openContainers > 0,
      },
      {
        value: "addresses" as Tab,
        label: t("firewall.tabs.addresses"),
        count:
          blocklist.data && allowlist.data
            ? blocklist.data.length + allowlist.data.length + fail2banBans(fail2ban.data).length
            : undefined,
      },
      {
        value: "lists" as Tab,
        label: t("firewall.tabs.lists"),
        count: settings.geo_block!.length + settings.asn_block!.length + settings.lists!.length,
      },
      {
        value: "fail2ban" as Tab,
        label: "fail2ban",
      },
    ];
  })();
  const tab = (() => {
    const hash = route.hash.slice(1);
    const key = (hash === "bans" ? "addresses" : hash) as Tab;
    return tabs.some((x) => x.value === key) ? key : "inbound";
  })();
  const moved = (
    { "#panel": "/settings#panel", "#ssh": "/settings#ssh" } as Record<string, string>
  )[route.hash];
  const toSettings = useEffectEvent((to: string) => void router.replace(to));
  useEffect(() => {
    if (moved) toSettings(moved);
  }, [moved]);
  const setTab = (v: string) =>
    router.replace({
      hash: `#${v}`,
    });
  const orderCounts = {
    fail2ban: fail2banBans(fail2ban.data).length,
    allowlist: allowlist.data?.length,
    bans: blocklist.data?.length,
    intel:
      settings.geo_block!.length +
      settings.asn_block!.length +
      (settings.lists ?? []).filter((l) => l.use !== "source").length,
    rules: rules.filter((r) => !r.removed && !r.disabled).length,
    essential: state.data?.essentials.length,
    policy: settings.policy,
  };
  const summary = (() => {
    const ex = exposure.data ?? [];
    const hostOpen = ex.filter((e) => !e.container && e.status === "public");
    const restricted = ex.filter((e) => e.status === "restricted").length;
    const containers = ex.filter((e) => e.container && e.status === "public").length;
    const s = state.data;
    const ports = [
      ...new Set(hostOpen.map((e) => (e.protocol === "udp" ? `${e.port}/udp` : String(e.port)))),
    ];
    return [
      {
        label: t("firewall.kpi.open"),
        value: exposure.isPending
          ? "…"
          : ports.length
            ? ports.slice(0, 6).join(", ") + (ports.length > 6 ? "…" : "")
            : "0",
        sub: restricted
          ? t("firewall.kpi.restricted", { count: restricted })
          : t("firewall.kpi.noRestricted"),
      },
      {
        label: t("firewall.kpi.containers"),
        value: exposure.isPending ? "…" : containers,
        sub: containers ? t("firewall.kpi.bypass") : t("firewall.kpi.closed"),
        tone: containers ? ("warning" as const) : ("success" as const),
      },
      {
        label: t("firewall.kpi.banned"),
        value: blocklist.data?.length ?? "…",
        sub: t("firewall.kpi.allowed", { count: allowlist.data?.length ?? 0 }),
      },
      {
        label: t("firewall.kpi.state"),
        value: !s ? "…" : s.active ? t("firewall.active") : t("firewall.inactive"),
        sub: !s
          ? ""
          : !s.available
            ? t("firewall.noNftShort")
            : `inet ingrest · ${t("firewall.line.policy", {
                p: s.config.policy,
              })}`,
        tone: s && !s.active ? ("warning" as const) : undefined,
      },
    ];
  })();
  const [accessService, setAccessService] = useState("");
  const [accessOpen, setAccessOpen] = useState(false);
  function openAccess(service: string) {
    setAccessService(service);
    setAccessOpen(true);
  }
  function saveAccess(service: string, sources: string[]) {
    updateSettings((d) => {
      d.access = withAccess(d.access, service, sources);
    });
    setAccessErrors((prev) =>
      Object.fromEntries(Object.entries(prev).filter(([k]) => k !== service)),
    );
  }
  const [ruleOpen, setRuleOpen] = useState(false);
  const [editing, setEditing] = useState<RuleDraft | null>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [orderOpen, setOrderOpen] = useState(false);
  const [addressOpen, setAddressOpen] = useState(false);
  const rowErrorText = Object.fromEntries(
    Object.entries(rowErrors).map(([k, v]) => [k, Object.values(v).join("\n")]),
  );
  const [presetIface, setPresetIface] = useState("");
  const [forwardOpen, setForwardOpen] = useState(false);
  const [editingForward, setEditingForward] = useState<ForwardDraft | null>(null);
  const forwardErrorText = Object.fromEntries(
    Object.entries(forwardFieldErrors).map(([k, v]) => [k, Object.values(v).join("\n")]),
  );
  function openForward(f: ForwardDraft | null) {
    setEditingForward(f);
    setForwardOpen(true);
  }
  function saveForward(f: ForwardDraft) {
    const i = forwards.findIndex((x) => x.key === f.key);
    if (i >= 0)
      updateForwards((d) => {
        d.splice(i, 1, f);
      });
    else
      updateForwards((d) => {
        d.push(f);
      });
    updateForwardFieldErrors((d) => {
      delete d[f.key];
    });
  }
  function removeForward(key: string) {
    const i = forwards.findIndex((x) => x.key === key);
    if (i < 0) return;
    const id = forwards[i]!.id;
    if (!id || !baseForwards.has(id))
      updateForwards((d) => {
        d.splice(i, 1);
      });
    else
      updateForwards((d) => {
        d[i]!.removed = true;
      });
    updateForwardFieldErrors((d) => {
      delete d[key];
    });
  }
  const [denyOpen, setDenyOpen] = useState(false);
  const [editingDeny, setEditingDeny] = useState<DenyDraft | null>(null);
  const [denyPresetDraft, setDenyPresetDraft] = useState<Partial<DenyDraft> | null>(null);
  const denyErrorText = Object.fromEntries(
    Object.entries(denyFieldErrors).map(([k, v]) => [k, Object.values(v).join("\n")]),
  );
  function openDeny(r: DenyDraft | null, preset: Partial<DenyDraft> | null = null) {
    setEditingDeny(r);
    setDenyPresetDraft(preset);
    setDenyOpen(true);
  }
  const cut = route.query.cut;
  const [seenCut, setSeenCut] = useState<string | undefined>(undefined);
  if (seenCut !== cut) {
    setSeenCut(cut);
    if (cut)
      openDeny(null, {
        kind: "container",
        name: cut,
        comment: t("firewall.deny.presets.cutoff"),
      });
  }
  const dropCut = useEffectEvent(() => router.replace({ query: {}, hash: "#outbound" }));
  useEffect(() => {
    if (cut) void dropCut();
  }, [cut]);
  function saveDeny(r: DenyDraft) {
    const i = denies.findIndex((x) => x.key === r.key);
    if (i >= 0)
      updateDenies((d) => {
        d.splice(i, 1, r);
      });
    else
      updateDenies((d) => {
        d.push(r);
      });
    updateDenyFieldErrors((d) => {
      delete d[r.key];
    });
  }
  function removeDeny(key: string) {
    const i = denies.findIndex((x) => x.key === key);
    if (i < 0) return;
    const id = denies[i]!.id;
    if (!id || !baseDenies.has(id))
      updateDenies((d) => {
        d.splice(i, 1);
      });
    else
      updateDenies((d) => {
        d[i]!.removed = true;
      });
    updateDenyFieldErrors((d) => {
      delete d[key];
    });
  }
  function restoreDeny(key: string) {
    updateDenies((d) => {
      const r = d.find((x) => x.key === key);
      if (r) r.removed = false;
    });
  }
  function restoreForward(key: string) {
    updateForwards((d) => {
      const f = d.find((x) => x.key === key);
      if (f) f.removed = false;
    });
  }
  function openRule(r: RuleDraft | null, iface = "") {
    setEditing(r);
    setPresetIface(iface);
    setRuleOpen(true);
    if (tab !== "inbound") void setTab("inbound");
  }
  const queryIface = route.query.iface;
  const [seenIface, setSeenIface] = useState<string | undefined>(undefined);
  if (seenIface !== queryIface) {
    setSeenIface(queryIface);
    if (queryIface) {
      setEditing(null);
      setPresetIface(queryIface);
      setRuleOpen(true);
    }
  }
  const dropIface = useEffectEvent(() => router.replace({ query: {}, hash: "#inbound" }));
  useEffect(() => {
    if (queryIface) void dropIface();
  }, [queryIface]);
  const queryAccess = route.query.access;
  const [seenAccess, setSeenAccess] = useState<string | undefined>(undefined);
  const accessReady = !!state.data;
  if (seenAccess !== queryAccess && (!queryAccess || accessReady)) {
    setSeenAccess(queryAccess);
    if (queryAccess) openAccess(queryAccess);
  }
  const dropAccess = useEffectEvent(() => router.replace({ query: {}, hash: "#inbound" }));
  useEffect(() => {
    if (queryAccess && accessReady) void dropAccess();
  }, [queryAccess, accessReady]);
  function saveRule(r: RuleDraft) {
    const i = rules.findIndex((x) => x.key === r.key);
    if (i >= 0)
      updateRules((d) => {
        d.splice(i, 1, r);
      });
    else
      updateRules((d) => {
        d.push(r);
      });
    updateRowErrors((d) => {
      delete d[r.key];
    });
  }
  function removeRule(key: string) {
    const i = rules.findIndex((x) => x.key === key);
    if (i < 0) return;
    const id = rules[i]!.id;
    if (!id || !baseRules.has(id))
      updateRules((d) => {
        d.splice(i, 1);
      });
    else
      updateRules((d) => {
        d[i]!.removed = true;
      });
    updateRowErrors((d) => {
      delete d[key];
    });
  }
  function restoreRule(key: string) {
    updateRules((d) => {
      const r = d.find((x) => x.key === key);
      if (r) r.removed = false;
    });
  }
  function move(i: number, by: number) {
    const j = i + by;
    if (j < 0 || j >= rules.length) return;
    updateRules((d) => {
      const [r] = d.splice(i, 1);
      d.splice(j, 0, r!);
    });
  }
  function discard() {
    if (base) load(base);
  }
  function enable() {
    updateSettings((d) => {
      d.enabled = true;
    });
  }
  const [ending, setEnding] = useState("");
  function mapErrors(err: unknown) {
    updateRowErrors({});
    updateForwardFieldErrors({});
    updateDenyFieldErrors({});
    setGeneralError("");
    setAccessErrors({});
    updateIntelErrors({
      lists: {},
    });
    if (!(err instanceof ApiError) || !err.problem.errors?.length) {
      setGeneralError(describeError(err));
      return;
    }
    const kept = rules.filter((r) => !r.removed);
    const keptForwards = forwards.filter((f) => !f.removed);
    const keptDenies = denies.filter((r) => !r.removed);
    const rest: string[] = [];
    const nextRows: Record<string, Record<string, string>> = {};
    const nextForwards: Record<string, Record<string, string>> = {};
    const nextDenies: Record<string, Record<string, string>> = {};
    const nextAccess: Record<string, string> = {};
    const nextIntel: {
      geo?: string;
      asn?: string;
      exceptions?: string;
      lists: Record<string, string>;
    } = {
      lists: {},
    };
    let nextTab: Tab | undefined;
    for (const e of err.problem.errors) {
      const loc = (e.location ?? "").replace(/^body\./, "");
      const m = /^rules\[(\d+)\](?:\.(.+))?$/.exec(loc);
      const rule = m ? kept[Number(m[1])] : undefined;
      const list = /^lists\[(\d+)\]/.exec(loc);
      const fwd = /^forwards\[(\d+)\](?:\.(.+))?$/.exec(loc);
      const forward = fwd ? keptForwards[Number(fwd[1])] : undefined;
      const out = /^outbound\[(\d+)\](?:\.(.+))?$/.exec(loc);
      const deny = out ? keptDenies[Number(out[1])] : undefined;
      const acc = /^access\[(\d+)\]/.exec(loc);
      const accService = acc ? settings.access?.[Number(acc[1])]?.service : undefined;
      if (accService) {
        nextAccess[accService] = e.message ?? "";
        const shown =
          settings.enabled && (state.data?.essentials ?? []).some((p) => p.service === accService);
        if (shown) nextTab = "inbound";
        else rest.push(`${accService}: ${e.message ?? ""}`);
        continue;
      }
      if (loc.startsWith("exceptions")) {
        nextIntel.exceptions = e.message ?? "";
        nextTab = "lists";
        continue;
      }
      if (loc.startsWith("geo_block")) {
        nextIntel.geo = e.message ?? "";
        nextTab = "lists";
      } else if (loc.startsWith("asn_block")) {
        nextIntel.asn = e.message ?? "";
        nextTab = "lists";
      } else if (list) {
        nextIntel.lists[list[1]!] = e.message ?? "";
        nextTab = "lists";
      } else if (deny) {
        nextDenies[deny.key] = { ...nextDenies[deny.key], [out![2] ?? ""]: e.message ?? "" };
      } else if (forward) {
        nextForwards[forward.key] = {
          ...nextForwards[forward.key],
          [fwd![2] ?? ""]: e.message ?? "",
        };
      } else if (rule) {
        const field = (m![2] ?? "").replace(/\[\d+\]$/, "");
        nextRows[rule.key] = { ...nextRows[rule.key], [field]: e.message ?? "" };
      } else {
        rest.push(loc ? `${loc}: ${e.message}` : (e.message ?? ""));
      }
    }
    updateRowErrors(nextRows);
    updateForwardFieldErrors(nextForwards);
    updateDenyFieldErrors(nextDenies);
    updateIntelErrors(nextIntel);
    setAccessErrors(nextAccess);
    setGeneralError(
      rest.join("\n") ||
        (err.code === "nft_check_failed" &&
        !Object.keys(nextRows).length &&
        !Object.keys(nextForwards).length &&
        !Object.keys(nextDenies).length
          ? err.message
          : ""),
    );
    if (Object.keys(nextDenies).length) nextTab = "outbound";
    if (Object.keys(nextForwards).length) nextTab = "forwarding";
    if (Object.keys(nextRows).length) nextTab = "inbound";
    if (nextTab) void setTab(nextTab);
  }
  async function refresh() {
    await qc.invalidateQueries({
      queryKey: ["firewall"],
    });
    await qc.invalidateQueries({
      queryKey: ["firewall-exposure"],
    });
    await qc.invalidateQueries({
      queryKey: ["firewall-lists"],
    });
  }
  function lockoutPlace(field: string) {
    const rule = /^rules\[(\d+)\]$/.exec(field);
    if (rule) return t("firewall.lockout.rule", { n: Number(rule[1]) + 1 });
    if (/^access(\[\d+\])?$/.test(field)) return t("firewall.lockout.access");
    if (/^lists\[\d+\]$/.test(field)) return t("firewall.lockout.lists");
    if (field === "geo_block") return t("firewall.lockout.geo");
    if (field === "asn_block") return t("firewall.lockout.asn");
    if (field === "policy") return t("firewall.lockout.policy");
    return t("firewall.lockout.ifaces");
  }
  function lockoutText(l: FirewallLockout) {
    const place = lockoutPlace(l.field);
    return l.port
      ? t("firewall.lockout.port", { address: l.address, port: l.port, place })
      : t("firewall.lockout.panel", { address: l.address, place });
  }
  const finishing = useRef(false);
  const flow = useDiffReview({
    check: async () => {
      if (badAsns.length) {
        notifyWarning(t("firewall.intel.asnInvalid", { value: badAsns[0] }));
        void setTab("lists");
        return null;
      }
      const body = build();
      const { data } = await withSudo(() =>
        applyFirewall({
          query: {
            dry_run: true,
          },
          body,
        }),
      );
      updateRowErrors({});
      updateForwardFieldErrors({});
      updateDenyFieldErrors({});
      setGeneralError("");
      updateIntelErrors({
        lists: {},
      });
      return { diff: data.diff, body, lockouts: (data.lockouts ?? []).map(lockoutText) };
    },
    matches: (review) => JSON.stringify(review.body) === JSON.stringify(build()),
    apply: (review) => withSudo(() => applyFirewall({ body: review.body })),
    applied: async () => {
      setLoadedFrom("");
      notifySuccess(t("firewall.appliedConfirm"));
      await refresh();
    },
    failed: mapErrors,
  });
  const busy = flow.busy || ending;
  async function finish(action: "confirm" | "revert") {
    setEnding(action);
    finishing.current = true;
    try {
      await withSudo(() => (action === "confirm" ? confirmFirewall() : revertFirewall()));
      setLoadedFrom("");
      notifySuccess(action === "confirm" ? t("firewall.confirmed") : t("firewall.reverted"));
    } catch (err) {
      notifyError(err);
    } finally {
      await refresh();
      finishing.current = false;
      setEnding("");
    }
  }
  const pending = state.data?.pending;
  const secondsLeft = useDeadline(pending?.deadline, () => {
    setTimeout(() => void refresh(), 1500);
  });
  const lastPending = useRef(pending);
  useEffect(() => {
    const before = lastPending.current;
    lastPending.current = pending;
    if (before && !pending && !finishing.current) notifyWarning(t("firewall.autoReverted"));
  }, [pending, t]);
  return (
    <>
      <PageHeader title={t("firewall.title")} subtitle={t("firewall.subtitle")}>
        <Button
          variant="outline"
          onClick={() => {
            setOrderOpen(true);
          }}
        >
          <ListOrdered />
          {t("firewall.order.open")}
        </Button>
        <Button
          variant="outline"
          onClick={() => {
            setSettingsOpen(true);
          }}
        >
          <Settings2 />
          {t("firewall.settingsButton")}
        </Button>
        {tab === "addresses" ? (
          <Button
            onClick={() => {
              setAddressOpen(true);
            }}
          >
            <Plus />
            {t("firewall.sets.add")}
          </Button>
        ) : tab === "forwarding" ? (
          <Button
            onClick={() => {
              openForward(null);
            }}
          >
            <Plus />
            {t("firewall.forward.add")}
          </Button>
        ) : tab === "outbound" ? (
          <Button
            onClick={() => {
              openDeny(null);
            }}
          >
            <Plus />
            {t("firewall.deny.add")}
          </Button>
        ) : tab === "inbound" || tab === "ports" ? (
          <Button
            onClick={() => {
              openRule(null);
            }}
          >
            <Plus />
            {t("firewall.rule.add")}
          </Button>
        ) : null}
      </PageHeader>
      {state.isError ? <ErrorAlert>{describeError(state.error)}</ErrorAlert> : null}
      {state.isPending ? (
        <KpiStrip pending />
      ) : state.data ? (
        <>
          {!state.data.available ? <ErrorAlert>{t("firewall.noNft")}</ErrorAlert> : null}
          {state.data.held?.length ? (
            <Alert variant="warning">
              <TriangleAlert />
              <AlertTitle>{t("firewall.held.title")}</AlertTitle>
              <AlertDescription>
                {t("firewall.held.text", {
                  list: state.data.held.join(", "),
                })}
              </AlertDescription>
              <AlertAction>
                <Button variant="outline" disabled={accepting} onClick={acceptData}>
                  {t("firewall.held.accept")}
                </Button>
              </AlertAction>
            </Alert>
          ) : !base?.enabled && !settings.enabled ? (
            <Alert variant="warning">
              <ShieldOff />
              <AlertTitle>{t("firewall.offTitle")}</AlertTitle>
              <AlertDescription>{t("firewall.offHint")}</AlertDescription>
              <AlertAction>
                <Button onClick={enable}>{t("firewall.enable")}</Button>
              </AlertAction>
            </Alert>
          ) : null}
          {state.data.kept_allow_ips?.length ? (
            <Alert variant="warning">
              <TriangleAlert />
              <AlertTitle>{t("firewall.keptAllow.title")}</AlertTitle>
              <AlertDescription>
                {t("firewall.keptAllow.text", { count: state.data.kept_allow_ips.length })}
              </AlertDescription>
            </Alert>
          ) : null}
          <KpiStrip items={summary} />
          <Tabs value={tab} onValueChange={setTab} className="gap-5">
            <TabsList variant="line">
              {tabs.map((x) => (
                <TabsTrigger key={x.value} value={x.value} className="h-10">
                  {x.label}
                  {x.count !== undefined ? (
                    <span
                      className={cn([
                        "text-xs",
                        x.warn ? "text-warning-fg" : "text-muted-foreground",
                      ])}
                    >
                      {x.count}
                    </span>
                  ) : null}
                </TabsTrigger>
              ))}
            </TabsList>
            <TabsContent value="inbound" className="flex flex-col gap-3">
              <FwRules
                rules={rules}
                settings={settings}
                essentials={state.data.essentials}
                system={state.data.system}
                rulesetCommand={state.data.ruleset_command}
                states={states}
                errors={rowErrorText}
                counters={counters.data}
                accessStates={accessStates}
                accessErrors={accessErrors}
                onAccess={openAccess}
                onEdit={openRule}
                onRemove={removeRule}
                onRestore={restoreRule}
                onMove={move}
              />
            </TabsContent>
            <TabsContent value="forwarding">
              <FwForwards
                forwards={forwards}
                states={forwardStates}
                errors={forwardErrorText}
                onEdit={openForward}
                onRemove={removeForward}
                onRestore={restoreForward}
              />
            </TabsContent>
            <TabsContent value="outbound">
              <FwOutbound
                rules={denies}
                states={denyStates}
                errors={denyErrorText}
                counters={counters.data}
                firewallOn={settings.enabled}
                onEdit={openDeny}
                onRemove={removeDeny}
                onRestore={restoreDeny}
              />
            </TabsContent>
            <TabsContent value="ports">
              <FwExposure
                items={exposure.data}
                loading={exposure.isPending}
                error={exposure.isError ? describeError(exposure.error) : undefined}
                rules={base?.rules ?? []}
              />
            </TabsContent>
            <TabsContent value="addresses" className="flex flex-col gap-6">
              <EntriesList set="blocklist" />
              <EntriesList set="allowlist" />
            </TabsContent>
            <TabsContent value="lists" className="flex flex-col gap-6">
              <FwIntel
                geo={settings.geo_block!}
                onGeoChange={(v) =>
                  updateSettings((d) => {
                    d.geo_block = v;
                  })
                }
                asns={settings.asn_block!}
                badAsns={badAsns}
                onAsnsChange={(v, bad) => {
                  setBadAsns(bad);
                  updateSettings((d) => {
                    d.asn_block = v;
                  });
                  updateIntelErrors((d) => {
                    d.asn = undefined;
                  });
                }}
                lists={settings.lists!}
                onListsChange={(v) =>
                  updateSettings((d) => {
                    d.lists = v;
                  })
                }
                exceptions={settings.exceptions!}
                onExceptionsChange={(v) =>
                  updateSettings((d) => {
                    d.exceptions = v;
                  })
                }
                counters={counters.data}
                geoError={intelErrors.geo}
                asnError={intelErrors.asn}
                exceptionsError={intelErrors.exceptions}
                listErrors={intelErrors.lists}
                acmeUntil={state.data?.acme_window_until}
                trustedOff={settings.trusted_bots_off ?? false}
                onTrustedOffChange={(v) =>
                  updateSettings((d) => {
                    d.trusted_bots_off = v;
                  })
                }
                trusted={state.data?.trusted_bots}
                refs={{ rules, access: settings.access, outbound: denies }}
              />
            </TabsContent>
            <TabsContent value="fail2ban" className="flex flex-col gap-6">
              <FwFail2ban />
            </TabsContent>
          </Tabs>
          {generalError ? (
            <Alert variant="destructive">
              <CircleAlert />
              <AlertTitle>{t("firewall.checkFailed")}</AlertTitle>
              <AlertDescription className="font-mono text-xs whitespace-pre-wrap">
                {generalError}
              </AlertDescription>
            </Alert>
          ) : null}
          {pending && secondsLeft > 0 ? (
            <StickyApplyBar
              icon={Timer}
              text={t("firewall.bar.confirmTitle", { n: secondsLeft })}
              sub={t("firewall.bar.confirmSub")}
              progress={secondsLeft / 60}
              discardLabel={t("firewall.revert")}
              action={t("firewall.confirm")}
              actionIcon={Check}
              busy={!!busy}
              onDiscard={() => {
                void finish("revert");
              }}
              onApply={() => {
                void finish("confirm");
              }}
            />
          ) : dirty ? (
            <StickyApplyBar
              text={t("firewall.bar.draft", { count: changes })}
              sub={t("firewall.bar.draftSub")}
              discardLabel={t("firewall.bar.reset")}
              busy={!!busy}
              onDiscard={discard}
              onApply={() => void flow.check()}
            />
          ) : null}
        </>
      ) : null}
      <AccessSheet
        open={accessOpen}
        onOpenChange={setAccessOpen}
        service={accessService}
        ports={(state.data?.essentials ?? []).filter((p) => p.service === accessService)}
        sources={accessSources(settings, accessService)}
        trustedOff={settings.trusted_bots_off ?? false}
        lists={settings.lists}
        serverError={accessErrors[accessService]}
        onSave={saveAccess}
      />
      <RuleSheet
        open={ruleOpen}
        onOpenChange={setRuleOpen}
        rule={editing}
        baseRule={(() => {
          const b = editing?.id ? base?.rules.find((r) => r.id === editing.id) : undefined;
          return b ? toDraft(b) : null;
        })()}
        lists={settings.lists}
        geo={settings.geo_block}
        asns={settings.asn_block}
        exceptions={settings.exceptions}
        essentials={draftEssentials}
        presetIface={presetIface}
        serverErrors={editing ? rowErrors[editing.key] : undefined}
        onSave={saveRule}
      />
      <ForwardSheet
        open={forwardOpen}
        onOpenChange={setForwardOpen}
        forward={editingForward}
        serverErrors={editingForward ? forwardFieldErrors[editingForward.key] : undefined}
        onSave={saveForward}
      />
      <DenySheet
        lists={settings.lists}
        open={denyOpen}
        onOpenChange={setDenyOpen}
        rule={editingDeny}
        preset={denyPresetDraft}
        serverErrors={editingDeny ? denyFieldErrors[editingDeny.key] : undefined}
        onSave={saveDeny}
      />
      <AddressDialog open={addressOpen} onOpenChange={setAddressOpen} />
      <FwOrder open={orderOpen} onOpenChange={setOrderOpen} counts={orderCounts} />
      <FwSettingsSheet
        open={settingsOpen}
        onOpenChange={setSettingsOpen}
        settings={{
          ...settings,
        }}
        essentials={state.data?.essentials ?? []}
        dropLogError={state.data?.drop_log_error}
        onSave={(s) =>
          updateSettings((d) => {
            Object.assign(d, s);
          })
        }
      />
      <DiffReviewDialog
        {...flow.dialog}
        title={t("firewall.review.title")}
        hint={t("firewall.review.hint")}
        file="ingrest.nft"
        warnings={{
          title: t("firewall.lockout.title"),
          hint: t("firewall.lockout.hint"),
          items: flow.review?.lockouts ?? [],
        }}
        empty={t("firewall.noChanges")}
        action={t("firewall.review.apply")}
      />
    </>
  );
}
