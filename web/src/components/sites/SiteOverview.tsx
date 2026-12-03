import EmptyRow from "@/components/EmptyRow";
import { Tile } from "@/components/kit/tile";
import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { ArrowRight, CircleCheck, CircleDashed, CircleX, Lock, Route } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { checkUpstreams, getSiteAnalytics, getSiteLive, listAudit } from "@/api/gen";
import KpiStrip from "@/components/KpiStrip";
import ListCard from "@/components/ListCard";
import StatusDot from "@/components/StatusDot";
import { compact } from "@/components/shield/shield";
import AnalyticsBars from "@/components/sites/AnalyticsBars";
import SiteState from "@/components/sites/SiteState";
import { useSiteEditor } from "@/components/sites/editor";
import { siteTone, sourceText, tlsState } from "@/components/sites/site";
import { Badge } from "@/components/kit/badge";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";

export default function SiteOverview() {
  const { t } = useTranslation();
  const { site, certs, go } = useSiteEditor();
  const certMap = new Map(certs.map((c) => [c.id, c]));
  const tls = tlsState(site, certMap);
  const cert = site.spec.tls ? certMap.get(site.spec.tls.certificate) : undefined;
  const tone = siteTone(site, tls);
  const card =
    "hover:border-input min-w-0 gap-2 px-5 py-4 text-left transition-colors disabled:hover:border-border";
  const hasUpstreams = !!site.spec.upstreams?.length;
  const checks = useQuery({
    queryKey: ["sites", site.id, "check", site.updated_at],
    queryFn: async () =>
      (
        await checkUpstreams({
          body: {
            upstreams: site.spec.upstreams ?? [],
            site: site.name,
            stream: site.type === "stream",
            protocol: site.spec.stream?.protocol,
          },
        })
      ).data.items,
    enabled: hasUpstreams,
    staleTime: 30_000,
  });
  const traffic = useQuery({
    queryKey: ["sites", site.id, "analytics", "24h"],
    queryFn: async () =>
      (
        await getSiteAnalytics({
          path: {
            id: site.id,
          },
          query: {
            range: "24h",
          },
        })
      ).data,
    enabled: site.type !== "stream",
    refetchInterval: 60_000,
    retry: false,
  });
  const live = useQuery({
    queryKey: ["sites", site.id, "live"],
    queryFn: async () =>
      (
        await getSiteLive({
          path: {
            id: site.id,
          },
        })
      ).data,
    enabled: hasUpstreams,
    refetchInterval: 10_000,
    retry: false,
  });
  const peers = (live.data?.upstreams ?? []).flatMap((u) =>
    u.peers.map((p) => ({
      ...p,
      upstream: u.name,
    })),
  );
  function peerTone(state: string) {
    return state === "up"
      ? "ok"
      : state === "down" || state === "unavailable" || state === "unhealthy"
        ? "err"
        : "warn";
  }
  function errors5xx(r: Record<string, number>) {
    return r["5xx"] ?? 0;
  }
  const events = useQuery({
    queryKey: ["audit", "target", site.id],
    queryFn: async () =>
      (
        await listAudit({
          query: {
            target: site.id,
            limit: 8,
          },
        })
      ).data.items,
    retry: false,
  });
  const kpis = (() => {
    const s = site;
    const ok = (checks.data ?? []).filter((c) => c.status === "ok").length;
    const total = checks.data?.length ?? 0;
    return [
      {
        label: t("sites.edit.status"),
        value: !s.enabled
          ? t("sites.off")
          : s.spec.maintenance
            ? t("sites.maintenanceShort")
            : t("sites.on"),
        sub: t(`sites.types.${s.type}`),
        tone:
          tone === "ok"
            ? ("success" as const)
            : tone === "off"
              ? ("default" as const)
              : ("warning" as const),
      },
      {
        label: t("sites.edit.upstreamHealth"),
        value: hasUpstreams ? (checks.isPending ? "…" : `${ok}/${total}`) : "—",
        sub: hasUpstreams ? t("sites.edit.tcpReachable") : sourceText(s),
        tone: total && ok < total ? ("destructive" as const) : ("default" as const),
      },
      {
        label: "TLS",
        value: tls?.days !== undefined ? t("sites.days", { count: tls.days }) : (tls?.label ?? "—"),
        sub: cert?.name ?? (s.type === "stream" ? t("sites.edit.streamNoTls") : undefined),
        tone:
          tls?.tone === "warn"
            ? ("warning" as const)
            : tls?.tone === "err"
              ? ("destructive" as const)
              : ("default" as const),
      },
      {
        label: t("sites.domainsLabel"),
        value: s.spec.domains?.length ?? 0,
        sub: s.spec.domains?.slice(0, 2).join(", "),
      },
    ];
  })();
  function checkIcon(status: string) {
    return status === "ok" ? CircleCheck : status === "failed" ? CircleX : CircleDashed;
  }
  function checkTone(status: string) {
    return status === "ok"
      ? "text-success"
      : status === "failed"
        ? "text-destructive"
        : "text-muted-foreground";
  }
  return (
    <>
      <KpiStrip items={kpis} />
      <div className="grid gap-4 lg:grid-cols-2">
        <Tile
          className={card}
          render={
            <button
              type="button"
              onClick={() => {
                go("backend");
              }}
            />
          }
        >
          <span className="flex items-center gap-2">
            <Route className="text-muted-foreground size-4" />
            <span className="flex-1 text-xs font-semibold">{t("sites.source")}</span>
            <Badge variant="secondary">
              {hasUpstreams ? site.spec.upstreams!.length : t(`sites.types.${site.type}`)}
            </Badge>
            <ArrowRight className="text-muted-foreground/70 size-3.5" />
          </span>
          {hasUpstreams ? (
            <>
              {checks.isPending && <Skeleton className="h-10" />}
              {(checks.data ?? []).map((c, i) => (
                <span key={i} className="flex flex-col gap-0.5">
                  <span className="flex justify-between gap-2.5 text-xs">
                    <span className="text-muted-foreground truncate">{c.upstream}</span>
                    <span className="flex items-center gap-1.5 truncate font-mono text-xs">
                      {c.container ?? c.address}
                      {c.latency_ms !== undefined && (
                        <>
                          {" · "}
                          {c.latency_ms}
                          {" ms"}
                        </>
                      )}
                      <Dynamic
                        is={checkIcon(c.status)}
                        className={cn(["size-3.5 shrink-0", checkTone(c.status)])}
                      />
                    </span>
                  </span>
                  {c.error && <span className="text-destructive-fg text-xs">{c.error}</span>}
                  {c.hint_text && <span className="text-warning-fg text-xs">{c.hint_text}</span>}
                </span>
              ))}
            </>
          ) : (
            <span className="flex justify-between gap-2.5 text-xs">
              <span className="text-muted-foreground">{t(`sites.types.${site.type}`)}</span>
              <span className="truncate font-mono text-xs">{sourceText(site)}</span>
            </span>
          )}
        </Tile>
        <Tile
          className={card}
          render={
            <button
              type="button"
              disabled={site.type === "stream"}
              onClick={() => {
                go("tls");
              }}
            />
          }
        >
          <span className="flex items-center gap-2">
            <Lock className="text-muted-foreground size-4" />
            <span className="flex-1 text-xs font-semibold">{t("sites.tls.certificate")}</span>
            {tls?.days !== undefined && (
              <Badge
                variant={tls.tone === "err" ? "danger" : tls.tone === "warn" ? "warning" : "muted"}
              >
                {t("sites.days", { count: tls.days })}
              </Badge>
            )}
            {site.type !== "stream" && <ArrowRight className="text-muted-foreground/70 size-3.5" />}
          </span>
          {!cert ? (
            <span className="text-muted-foreground text-xs">
              {site.type === "stream" ? t("sites.edit.streamNoTls") : t("sites.edit.noCert")}
            </span>
          ) : (
            <>
              <span className="flex justify-between gap-2.5 text-xs">
                <span className="text-muted-foreground">{t("common.name")}</span>
                <span className="flex min-w-0 items-center gap-2">
                  <StatusDot tone={tls?.tone ?? "off"} />
                  <span className="truncate">{cert.name}</span>
                </span>
              </span>
              <span className="flex justify-between gap-2.5 text-xs">
                <span className="text-muted-foreground">{t("sites.tls.names")}</span>
                <span className="truncate font-mono text-xs">
                  {(cert.subjects.length ? cert.subjects : (cert.spec.domains ?? [])).join(", ")}
                </span>
              </span>
              {cert.not_after && (
                <span className="flex justify-between gap-2.5 text-xs">
                  <span className="text-muted-foreground">{t("sites.tls.expires")}</span>
                  <span className="truncate">{formatDate(cert.not_after)}</span>
                </span>
              )}
              {cert.issuer && (
                <span className="flex justify-between gap-2.5 text-xs">
                  <span className="text-muted-foreground">{t("sites.tls.issuer")}</span>
                  <span className="truncate">{cert.issuer}</span>
                </span>
              )}
            </>
          )}
        </Tile>
      </div>
      <SiteState />
      {!!traffic.data?.totals.requests && (
        <Tile
          className={cn([card, "gap-2.5"])}
          render={
            <button
              type="button"
              onClick={() => {
                go("analytics");
              }}
            />
          }
        >
          <span className="flex w-full items-center gap-2">
            <span className="flex-1 text-xs font-semibold">
              {t("sites.analytics.requests")}
              {" · "}
              {t("sites.analytics.ranges.24h")}
            </span>
            <span className="text-muted-foreground text-xs tabular-nums">
              {compact(traffic.data.totals.requests)}
            </span>
            <ArrowRight className="text-muted-foreground/70 size-3.5" />
          </span>
          <AnalyticsBars points={traffic.data.series} step={traffic.data.step} className="w-full" />
        </Tile>
      )}
      {peers.length > 0 && (
        <ListCard title={t("sites.live.title")} description={t("sites.live.hint")}>
          <div className="overflow-x-auto">
            <table className="w-full text-xs">
              <thead className="text-muted-foreground text-left text-xs">
                <tr className="border-b">
                  <th className="px-4 py-2 font-medium">{t("sites.live.server")}</th>
                  <th className="px-3 py-2 text-right font-medium">{t("sites.live.requests")}</th>
                  <th className="px-3 py-2 text-right font-medium">{t("sites.live.active")}</th>
                  <th className="px-3 py-2 text-right font-medium">5xx</th>
                  <th className="px-3 py-2 text-right font-medium">{t("sites.live.fails")}</th>
                  <th className="px-4 py-2 text-right font-medium">{t("sites.live.response")}</th>
                </tr>
              </thead>
              <tbody>
                {peers.map((p) => (
                  <tr
                    key={`${p.upstream}/${p.server}`}
                    className="border-accent border-b last:border-b-0"
                  >
                    <td className="px-4 py-2">
                      <span title={p.state} className="flex items-center gap-2">
                        <StatusDot tone={peerTone(p.state)} />
                        <span className="truncate font-mono text-xs">{p.server}</span>
                        <span className="text-muted-foreground truncate text-xs">
                          {p.upstream}
                          {p.backup && (
                            <>
                              {" · "}
                              {t("sites.backup")}
                            </>
                          )}
                        </span>
                      </span>
                    </td>
                    <td className="px-3 py-2 text-right tabular-nums">{compact(p.requests)}</td>
                    <td className="px-3 py-2 text-right tabular-nums">{p.active}</td>
                    <td
                      className={cn(
                        "px-3 py-2 text-right tabular-nums",
                        errors5xx(p.responses) ? "text-destructive-fg" : "",
                      )}
                    >
                      {compact(errors5xx(p.responses))}
                    </td>
                    <td
                      className={cn(
                        "px-3 py-2 text-right tabular-nums",
                        p.fails ? "text-warning-fg" : "",
                      )}
                    >
                      {p.fails}
                    </td>
                    <td className="px-4 py-2 text-right tabular-nums">
                      {p.response_time !== undefined ? `${p.response_time} ms` : "—"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </ListCard>
      )}
      <ListCard title={t("sites.edit.events")}>
        {events.isPending ? (
          <div className="p-4">
            <Skeleton className="h-16" />
          </div>
        ) : events.isError ? (
          <p className="text-destructive px-4 py-4 text-sm">{describeError(events.error)}</p>
        ) : !events.data?.length ? (
          <EmptyRow className="py-4">{t("sites.edit.noEvents")}</EmptyRow>
        ) : (
          (events.data ?? []).map((e) => (
            <div
              key={e.id}
              className="border-accent flex items-center gap-2.5 border-b px-4 py-2.5 text-xs last:border-b-0"
            >
              <StatusDot tone={e.status < 400 ? "ok" : "err"} />
              <span className="min-w-0 flex-1 truncate">{e.operation}</span>
              <span
                title={formatDate(e.created_at)}
                className="text-muted-foreground shrink-0 text-xs"
              >
                {e.actor}
                {" · "}
                {formatRelative(e.created_at)}
              </span>
            </div>
          ))
        )}
      </ListCard>
    </>
  );
}
