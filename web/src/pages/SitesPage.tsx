import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { useRouter } from "@/lib/nav";
import { useState } from "react";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import {
  ArrowUpRight,
  ChevronRight,
  Globe,
  Lock,
  LockOpen,
  Plus,
  Server,
  ShieldAlert,
  ShieldCheck,
  ShieldEllipsis,
  ShieldOff,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  listSiteTraffic,
  updateSite,
  type ShieldSiteItem,
  type Site,
  type SiteBody,
} from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import KpiStrip from "@/components/KpiStrip";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import StatusDot from "@/components/StatusDot";
import { compact } from "@/components/shield/shield";
import SiteWizard from "@/components/sites/SiteWizard";
import {
  hasIssue,
  primaryDomain,
  siteTone,
  siteUrl,
  sourceText,
  tlsState,
  typeIcons,
  type TlsState,
} from "@/components/sites/site";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge, type BadgeVariant } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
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
import { formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { useNewQuery } from "@/composables/newQuery";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import SearchInput from "@/components/SearchInput";

type Filter = "all" | "issues" | SiteBody["type"];
type Props = Record<string, never>;
export default function SitesPage(_props: Props) {
  const { t } = useTranslation();
  const router = useRouter();
  const sites = useQuery(queries.sites());
  const certs = useQuery(queries.certificates());
  const shield = useQuery({
    ...queries.shield(),
    retry: false,
  });
  const traffic = useQuery({
    queryKey: ["site-traffic"],
    queryFn: async () => (await listSiteTraffic()).data.items,
    refetchInterval: 60_000,
    retry: false,
  });
  const [q, setQ] = useState("");
  const [filter, setFilter] = useState<Filter>("all");
  const [wizard, setWizard] = useState(false);
  const [toggling, setToggling] = useState(new Set<string>());
  const qc = useQueryClient();
  const certMap = new Map((certs.data ?? []).map((c) => [c.id, c]));
  const shieldModes = new Map((shield.data?.sites ?? []).map((s) => [s.id, s.mode]));
  const trafficMap = new Map((traffic.data ?? []).map((x) => [x.site, x]));
  const shieldIcons: Record<ShieldSiteItem["mode"], typeof ShieldCheck> = {
    off: ShieldOff,
    log: ShieldEllipsis,
    on: ShieldCheck,
    challenge: ShieldAlert,
  };
  const shieldTones: Record<ShieldSiteItem["mode"], string> = {
    off: "text-muted-foreground",
    log: "text-foreground",
    on: "text-foreground",
    challenge: "text-warning-fg",
  };
  function spark(site: Site) {
    const x = trafficMap.get(site.name);
    if (!x) return [];
    const max = Math.max(1, ...x.hours);
    return x.hours.map((n, i) => ({
      h: `${Math.max(8, (n / max) * 100)}%`,
      err: x.errors[i] * 20 > n && x.errors[i] > 0,
      n,
      e: x.errors[i],
    }));
  }
  const rows = (sites.data ?? []).map((site) => {
    const tls = tlsState(site, certMap);
    return {
      site,
      tls,
      tone: siteTone(site, tls),
      domain: primaryDomain(site),
      source: sourceText(site),
      issue: hasIssue(site, tls),
    };
  });
  function matches(r: (typeof rows)[number], f: Filter) {
    if (f === "all") return true;
    if (f === "issues") return r.issue;
    return r.site.type === f;
  }
  const filters = (["all", "issues", "proxy", "static", "redirect", "stream"] as Filter[])
    .map((value) => ({
      value,
      label:
        value === "all"
          ? t("sites.filters.all")
          : value === "issues"
            ? t("sites.filters.issues")
            : t(`sites.typesShort.${value}`),
      count: rows.filter((r) => matches(r, value)).length,
    }))
    .filter((f) => f.value === "all" || f.value === "issues" || f.count > 0);
  const visible = (() => {
    const needle = q.trim().toLowerCase();
    return rows.filter(
      (r) =>
        matches(r, filter) &&
        (!needle ||
          [r.site.name, r.source, ...(r.site.spec.domains ?? [])].some((s) =>
            s.toLowerCase().includes(needle),
          )),
    );
  })();
  const kpis = (() => {
    const all = rows;
    const enabled = all.filter((r) => r.site.enabled).length;
    const http = all.filter((r) => r.site.type !== "stream");
    const secured = http.filter((r) => r.site.spec.tls?.certificate).length;
    const expiring = http.filter((r) => r.tls?.tone === "warn" || r.tls?.tone === "err").length;
    const issues = all.filter((r) => r.issue);
    const last = [...all].sort((a, b) => b.site.updated_at.localeCompare(a.site.updated_at))[0];
    return [
      {
        label: t("sites.kpi.sites"),
        value: all.length,
        sub: t("sites.kpi.sitesSub", {
          on: enabled,
          off: all.length - enabled,
        }),
      },
      {
        label: "HTTPS",
        value: `${secured}/${http.length}`,
        sub: expiring ? t("sites.kpi.expiring", { count: expiring }) : t("sites.kpi.tlsOk"),
        tone: expiring ? ("warning" as const) : ("default" as const),
      },
      {
        label: t("sites.kpi.issues"),
        value: issues.length,
        sub: issues.length ? issues.map((r) => r.domain).join(", ") : t("sites.kpi.noIssues"),
        tone: issues.length ? ("destructive" as const) : ("success" as const),
      },
      {
        label: t("sites.kpi.changed"),
        value: last ? formatRelative(last.site.updated_at) : "—",
        sub: last?.domain,
      },
    ];
  })();
  function tlsVariant(tls: TlsState): BadgeVariant {
    if (tls.tone === "warn") return "warning";
    if (tls.tone === "err") return "danger";
    return "outline";
  }
  function aliases(site: Site) {
    const extra = (site.spec.domains?.length ?? 0) - 1;
    if (!site.enabled) return t("sites.off");
    if (site.spec.maintenance) return t("sites.maintenance");
    if (extra > 0) return t("sites.moreDomains", { count: extra });
    return site.name;
  }
  function siteURL(r: (typeof rows)[number]) {
    return siteUrl(r.site) ?? "";
  }
  async function toggle(site: Site, enabled: boolean) {
    setToggling((prev) => new Set(prev).add(site.id));
    try {
      await withSudo(() =>
        updateSite({
          path: {
            id: site.id,
          },
          body: {
            type: site.type,
            enabled,
            spec: site.spec,
            base_updated_at: site.updated_at,
          },
        }),
      );
      notifySuccess(enabled ? t("sites.enabledToast") : t("sites.disabledToast"));
    } catch (err) {
      notifyError(err);
    } finally {
      setToggling((prev) => {
        const next = new Set(prev);
        next.delete(site.id);
        return next;
      });
      await qc.invalidateQueries({
        queryKey: ["sites"],
      });
    }
  }
  useNewQuery(() => {
    setWizard(true);
  });
  return (
    <>
      <PageHeader title={t("sites.title")} subtitle={t("sites.subtitle")}>
        <LinkButton variant="outline" to="/webserver">
          <Server />
          {t("nav.webServer")}
        </LinkButton>
        <Button
          onClick={() => {
            setWizard(true);
          }}
        >
          <Plus />
          {t("sites.add")}
        </Button>
      </PageHeader>
      <KpiStrip pending={sites.isPending} items={kpis} />
      <div className="flex flex-wrap items-center gap-3">
        <SearchInput
          className="w-full sm:w-72"
          value={q}
          onValueChange={setQ}
          placeholder={t("sites.search")}
        />
        <SegmentedControl value={filter} onValueChange={setFilter} options={filters} />
      </div>
      {sites.isError ? (
        <ErrorAlert>{describeError(sites.error)}</ErrorAlert>
      ) : sites.isSuccess && !rows.length ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <Globe />
            </EmptyMedia>
            <EmptyTitle>{t("sites.emptyTitle")}</EmptyTitle>
            <EmptyDescription>{t("sites.emptyHint")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <ListCard>
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">{t("sites.domain")}</TableHead>
                <TableHead>{t("sites.source")}</TableHead>
                <TableHead>TLS</TableHead>
                <TableHead>Shield</TableHead>
                <TableHead className="hidden w-[180px] md:table-cell">
                  {t("sites.traffic24h")}
                </TableHead>
                <TableHead className="hidden text-right lg:table-cell">p95</TableHead>
                <TableHead className="w-16">{t("sites.enabled")}</TableHead>
                <TableHead className="w-10" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {sites.isPending &&
                Array.from({ length: 4 }, (_, i) => i + 1).map((i) => (
                  <TableRow key={i}>
                    <TableCell colSpan={8} className="px-4">
                      <Skeleton className="h-8 w-full" />
                    </TableCell>
                  </TableRow>
                ))}
              {visible.map((r) => (
                <TableRow
                  key={r.site.id}
                  onActivate={() => {
                    void router.push(`/sites/${r.site.id}`);
                  }}
                  className="cursor-pointer"
                >
                  <TableCell className="pl-4">
                    <div className="flex items-center gap-2.5">
                      <StatusDot tone={r.tone} />
                      <div className="flex min-w-0 flex-col">
                        <span className="flex min-w-0 items-center gap-1.5 font-medium">
                          <span className="truncate">{r.domain}</span>
                          {siteURL(r) && (
                            <a
                              href={siteURL(r)}
                              target="_blank"
                              rel="noopener noreferrer"
                              title={siteURL(r)}
                              onClick={(e) => {
                                e.stopPropagation();
                              }}
                              className="text-muted-foreground/70 hover:text-foreground shrink-0"
                            >
                              <ArrowUpRight className="size-3" />
                            </a>
                          )}
                        </span>
                        <span className="text-muted-foreground truncate text-xs">
                          {aliases(r.site)}
                        </span>
                      </div>
                    </div>
                  </TableCell>
                  <TableCell>
                    <span className="text-muted-foreground inline-flex max-w-[280px] items-center gap-1.5 font-mono text-xs">
                      <Dynamic is={typeIcons[r.site.type]} className="size-3.5 shrink-0" />
                      <span className="text-foreground truncate">{r.source}</span>
                    </span>
                  </TableCell>
                  <TableCell>
                    {r.tls ? (
                      <Badge variant={tlsVariant(r.tls)} className="gap-1">
                        {r.tls.tone === "off" ? (
                          <LockOpen className="size-3" />
                        ) : (
                          <Lock className="size-3" />
                        )}
                        {r.tls.label}
                      </Badge>
                    ) : (
                      <span className="text-muted-foreground text-xs">—</span>
                    )}
                  </TableCell>
                  <TableCell>
                    {r.site.type !== "stream" && shieldModes.get(r.site.id) ? (
                      <span
                        className={cn([
                          "inline-flex items-center gap-1.5 text-xs whitespace-nowrap",
                          shieldTones[shieldModes.get(r.site.id)!],
                        ])}
                      >
                        <Dynamic
                          is={shieldIcons[shieldModes.get(r.site.id)!]}
                          className="size-3.5"
                        />
                        {t(`shield.modes.${shieldModes.get(r.site.id)!}`)}
                      </span>
                    ) : (
                      <span className="text-muted-foreground text-xs">—</span>
                    )}
                  </TableCell>
                  <TableCell className="hidden md:table-cell">
                    {trafficMap.get(r.site.name) ? (
                      <div className="flex items-center gap-2">
                        <div className="flex h-5 w-24 items-end gap-px">
                          {spark(r.site).map((b, i) => (
                            <span
                              key={i}
                              title={b.e ? `${b.n} · 5xx ${b.e}` : String(b.n)}
                              className={cn([
                                "flex-1 rounded-xs",
                                b.err ? "bg-destructive" : "bg-input",
                              ])}
                              style={{ height: b.h }}
                            />
                          ))}
                        </div>
                        <span className="text-muted-foreground text-xs whitespace-nowrap tabular-nums">
                          {compact(trafficMap.get(r.site.name)!.requests)}
                        </span>
                      </div>
                    ) : (
                      <span className="text-muted-foreground text-xs">—</span>
                    )}
                  </TableCell>
                  <TableCell className="hidden text-right tabular-nums lg:table-cell">
                    {trafficMap.get(r.site.name)?.p95 != null ? (
                      <span
                        className={cn(
                          trafficMap.get(r.site.name)!.p95! > 300 ? "text-destructive-fg" : "",
                        )}
                      >
                        {t("sites.ms", { n: Math.round(trafficMap.get(r.site.name)!.p95!) })}
                      </span>
                    ) : (
                      <span className="text-muted-foreground text-xs">—</span>
                    )}
                  </TableCell>
                  <TableCell
                    onClick={(e) => {
                      e.stopPropagation();
                    }}
                  >
                    <Switch
                      checked={r.site.enabled}
                      disabled={toggling.has(r.site.id)}
                      aria-label={t("sites.enabled")}
                      onCheckedChange={(v) => void toggle(r.site, v)}
                    />
                  </TableCell>
                  <TableCell className="pr-3">
                    <ChevronRight className="text-muted-foreground size-4" />
                  </TableCell>
                </TableRow>
              ))}
              {sites.isSuccess && !visible.length && (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={8} className="p-0">
                    <EmptyRow>{t("shell.nothingFound")}</EmptyRow>
                  </TableCell>
                </TableRow>
              )}
            </TableBody>
          </Table>
        </ListCard>
      )}
      <SiteWizard
        open={wizard}
        onOpenChange={setWizard}
        sites={sites.data ?? []}
        onCreated={(id) => router.push(`/sites/${id}`)}
      />
    </>
  );
}
