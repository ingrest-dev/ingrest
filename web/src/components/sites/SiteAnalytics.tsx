import { useState } from "react";
import { useTranslation } from "react-i18next";
import ChartLegend from "@/components/ChartLegend";
import { ChartColumn } from "lucide-react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { getSiteAnalytics, type AnalyticsTotals } from "@/api/gen";
import FormSection from "@/components/FormSection";
import KpiStrip from "@/components/KpiStrip";
import SegmentedControl from "@/components/SegmentedControl";
import { formatBytes } from "@/components/containers/ctr";
import { compact } from "@/components/shield/shield";
import AnalyticsBars from "@/components/sites/AnalyticsBars";
import AnalyticsBreakdown, { sharePct } from "@/components/sites/AnalyticsBreakdown";
import { useSiteEditor } from "@/components/sites/editor";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { describeError } from "@/composables/feedback";

type Range = "24h" | "7d" | "30d" | "90d";
export default function SiteAnalytics() {
  const { t } = useTranslation();
  const { site } = useSiteEditor();
  const [range, setRange] = useState<Range>("7d");
  const ranges: Range[] = ["24h", "7d", "30d", "90d"];
  const query = useQuery({
    queryKey: ["sites", site.id, "analytics", range],
    queryFn: async () =>
      (
        await getSiteAnalytics({
          path: {
            id: site.id,
          },
          query: {
            range: range,
          },
        })
      ).data,
    placeholderData: keepPreviousData,
    refetchInterval: 60_000,
  });
  const data = query.data;
  function pct(v: number, total: number) {
    return sharePct(total ? v / total : 0);
  }
  function delta(cur: number, prev: number) {
    if (!prev)
      return {
        sub: t("sites.analytics.noPrevious"),
        tone: "default" as const,
      };
    const d = ((cur - prev) / prev) * 100;
    const v = Math.abs(d) < 10 ? d.toFixed(1) : Math.round(d).toString();
    return {
      sub: t("sites.analytics.vsPrevious", {
        v: `${d >= 0 ? "+" : ""}${v}%`,
      }),
      tone: d >= 0 ? ("success" as const) : ("default" as const),
    };
  }
  function ms(v?: number) {
    return v === undefined
      ? "—"
      : t("sites.analytics.ms", { n: v < 10 ? v.toFixed(1) : Math.round(v) });
  }
  const kpis = (() => {
    const d = data;
    if (!d) return [];
    const c: AnalyticsTotals = d.totals;
    const p = d.previous;
    const items: {
      label: string;
      value: string;
      sub?: string;
      tone?: "default" | "success" | "warning" | "destructive";
    }[] = [
      {
        label: t("sites.analytics.requests"),
        value: compact(c.requests),
        ...delta(c.requests, p.requests),
      },
      {
        label: t("sites.analytics.visitors"),
        value: compact(c.visitors),
        ...delta(c.visitors, p.visitors),
      },
      {
        label: "p95",
        value: ms(c.p95),
        sub:
          c.p50 !== undefined
            ? `p50 ${ms(c.p50)} · p99 ${ms(c.p99)}`
            : t("sites.analytics.noLatency"),
      },
      {
        label: t("sites.analytics.errors5xx"),
        value: pct(c.s5xx, c.requests),
        sub: t("sites.analytics.count", { n: compact(c.s5xx) }),
        tone: c.requests && c.s5xx / c.requests > 0.01 ? "destructive" : "default",
      },
      {
        label: t("sites.analytics.traffic"),
        value: formatBytes(c.bytes),
        sub: c.requests
          ? t("sites.analytics.perRequest", {
              v: formatBytes(c.bytes / c.requests),
            })
          : undefined,
      },
      {
        label: t("sites.analytics.blocked"),
        value: compact(c.blocked),
        sub: t("sites.analytics.ofRequests", {
          v: pct(c.blocked, c.requests),
        }),
      },
      {
        label: t("sites.analytics.bots"),
        value: compact(c.bots),
        sub: t("sites.analytics.ofRequests", {
          v: pct(c.bots, c.requests),
        }),
      },
    ];
    items.push({
      label: t("sites.analytics.cache"),
      value: c.cache_ratio !== undefined ? pct(c.cache_ratio, 1) : "—",
      sub:
        c.cache_ratio !== undefined ? t("sites.analytics.cacheHint") : t("sites.analytics.noCache"),
    });
    return items;
  })();
  const legend = [
    {
      key: "ok",
      cls: "bg-primary/85",
    },
    {
      key: "w4",
      cls: "bg-warning",
    },
    {
      key: "e5",
      cls: "bg-destructive",
    },
    {
      key: "shield",
      cls: "bg-input",
    },
  ] as const;
  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="text-muted-foreground text-sm">{t("sites.analytics.hint")}</p>
        <SegmentedControl
          value={range}
          onValueChange={setRange}
          options={ranges.map((r) => ({
            value: r,
            label: t(`sites.analytics.ranges.${r}`),
          }))}
        />
      </div>
      {query.isError ? (
        <ErrorAlert>{describeError(query.error)}</ErrorAlert>
      ) : !data ? (
        <>
          <Skeleton className="h-24" />
          <Skeleton className="h-48" />
        </>
      ) : !data.totals.requests && !data.previous.requests ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <ChartColumn />
            </EmptyMedia>
            <EmptyTitle>{t("sites.analytics.empty")}</EmptyTitle>
            <EmptyDescription>{t("sites.analytics.emptyHint")}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <>
          <KpiStrip items={kpis} className="grid-cols-2! md:grid-cols-4!" />
          <FormSection
            className="gap-4"
            title={
              <>
                {t("sites.analytics.requests")}
                {" · "}
                {t(`sites.analytics.ranges.${data.range}`)}
              </>
            }
            action={
              <ChartLegend
                items={legend.map((l) => ({
                  label: t(`sites.analytics.legend.${l.key}`),
                  cls: l.cls,
                }))}
              />
            }
          >
            <AnalyticsBars points={data.series} step={data.step} height={160} />
          </FormSection>
          <AnalyticsBreakdown data={data} />
        </>
      )}
    </>
  );
}
