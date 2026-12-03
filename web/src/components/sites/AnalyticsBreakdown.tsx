import { AppWindow, Bot, Copy, Globe, type LucideIcon } from "lucide-react";
import { useTranslation } from "react-i18next";
import type { SiteAnalytics } from "@/api/gen";
import FormSection from "@/components/FormSection";
import SegmentBar from "@/components/SegmentBar";
import { Badge } from "@/components/kit/badge";
import { TextButton } from "@/components/kit/text-button";
import { compact } from "@/components/shield/shield";
import { copyText } from "@/composables/feedback";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";

type Kind = "paths" | "referrers" | "countries" | "browsers" | "bots" | "tls" | "ja4";
type Row = {
  key: string;
  label: string;
  tag?: string;
  count: number;
  share: number;
  bar: number;
  tone: string;
  other: boolean;
};

const OTHER = "(other)";
const TONES = ["bg-primary", "bg-primary/70", "bg-primary/45", "bg-primary/25"];
const REST_TONE = "bg-input";

export function sharePct(share: number) {
  const p = share * 100;
  if (!p) return "0%";
  return `${p > 0 && p < 0.1 ? "<0.1" : p < 10 ? p.toFixed(1) : Math.round(p)}%`;
}

function breakdown(data: SiteAnalytics, kind: Kind, limit: number, rest = true) {
  const list = (data.tops[kind] ?? []).filter((x) => x.key !== OTHER);
  const total = Math.max(
    data.top_totals?.[kind] ?? 0,
    list.reduce((sum, x) => sum + x.count, 0),
  );
  const shown = list.slice(0, limit);
  const left = total - shown.reduce((sum, x) => sum + x.count, 0);
  const items = shown.map((x, i) => ({ key: x.key, count: x.count, tone: TONES[i] ?? REST_TONE }));
  if (rest && left > 0) items.push({ key: OTHER, count: left, tone: REST_TONE });
  const max = Math.max(1, ...items.map((x) => x.count));
  return {
    total,
    rows: items.map((x) => ({
      ...x,
      share: total ? x.count / total : 0,
      bar: x.count / max,
      other: x.key === OTHER,
    })),
  };
}

export default function AnalyticsBreakdown({ data }: { data: SiteAnalytics }) {
  const { t, i18n } = useTranslation();
  const regions = new Intl.DisplayNames([i18n.language], { type: "region" });
  function naming(kind: Kind, key: string): { label: string; tag?: string } {
    if (key === OTHER) return { label: t("sites.analytics.other") };
    if (key === "(empty)") return { label: t("sites.analytics.emptyUa") };
    if (key === "Other bots") return { label: t("sites.analytics.otherBots") };
    if (key === "Other") return { label: t("sites.analytics.otherBrowser") };
    if (key === "Spoofed browser") return { label: t("sites.analytics.spoofed") };
    if (kind === "tls")
      return {
        label:
          key === "(unknown)" ? t("sites.analytics.unknownTls") : tx(`shield.tlsFamilies.${key}`),
      };
    if (kind === "countries") {
      try {
        const name = regions.of(key);
        if (name && name !== key) return { label: name, tag: key };
      } catch {
        return { label: key };
      }
    }
    return { label: key };
  }
  function top(kind: Kind, limit: number, rest = true) {
    const b = breakdown(data, kind, limit, rest);
    return { ...b, rows: b.rows.map((r): Row => ({ ...r, ...naming(kind, r.key) })) };
  }
  const c = data.totals;
  const humans = c.humans ?? Math.max(0, c.requests - c.bots - c.blocked);
  const who = (
    [
      { key: "humans", value: humans, cls: "bg-primary" },
      { key: "bots", value: Math.max(0, c.requests - humans - c.blocked), cls: "bg-primary/40" },
      { key: "blocked", value: c.blocked, cls: REST_TONE },
    ] as const
  ).map((w) => ({
    ...w,
    label: t(`sites.analytics.${w.key}`),
    text: sharePct(c.requests ? w.value / c.requests : 0),
  }));
  const columns: { kind: Kind; icon: LucideIcon; tone: string; empty: string }[] = [
    { kind: "countries", icon: Globe, tone: "bg-primary", empty: t("sites.analytics.noData") },
    {
      kind: "browsers",
      icon: AppWindow,
      tone: "bg-primary",
      empty: t("sites.analytics.noBrowsers"),
    },
    { kind: "bots", icon: Bot, tone: "bg-primary/40", empty: t("sites.analytics.noBots") },
  ];
  const paths = top("paths", 6);
  const referrers = top("referrers", 5);
  const tls = top("tls", 4);
  const ja4 = top("ja4", 4, false);
  return (
    <>
      <FormSection title={t("sites.analytics.audience")} bodyClass="gap-0 p-0">
        <div className="grid grid-cols-3 gap-4 p-4">
          {who.map((w) => (
            <div key={w.key} data-who={w.key} className="flex min-w-0 flex-col gap-1">
              <span className="text-muted-foreground flex min-w-0 items-center gap-1.5 text-xs">
                <span className={cn("size-2 shrink-0 rounded-full", w.cls)} />
                <span className="truncate">{w.label}</span>
              </span>
              <span className="flex flex-wrap items-baseline gap-x-2">
                <span className="text-xl font-semibold tabular-nums">{compact(w.value)}</span>
                <span className="text-muted-foreground text-sm tabular-nums">{w.text}</span>
              </span>
            </div>
          ))}
          <SegmentBar parts={who} total={c.requests} className="col-span-3" />
        </div>
        <div className="grid divide-y border-t md:grid-cols-3 md:divide-x md:divide-y-0">
          {columns.map((col) => {
            const b = top(col.kind, 4);
            const Icon = col.icon;
            return (
              <div key={col.kind} className="flex min-w-0 flex-col gap-3 p-4">
                <h4 className="text-muted-foreground flex items-center gap-2 text-xs font-medium">
                  <Icon className="size-4" />
                  {t(`sites.analytics.tops.${col.kind}`)}
                </h4>
                {!b.rows.length ? (
                  <p className="text-muted-foreground text-sm">{col.empty}</p>
                ) : (
                  b.rows.map((r) => (
                    <div key={r.key} className="flex flex-col gap-1.5">
                      <div className="flex items-center gap-2 text-sm">
                        <span
                          title={r.key}
                          className={cn(
                            "min-w-0 flex-1 truncate",
                            r.other && "text-muted-foreground",
                          )}
                        >
                          {r.label}
                        </span>
                        {r.tag && (
                          <span className="text-muted-foreground font-mono text-xs">{r.tag}</span>
                        )}
                        <span className="text-muted-foreground text-xs tabular-nums">
                          {compact(r.count)}
                        </span>
                      </div>
                      <div className="bg-muted h-0.5 overflow-hidden rounded-full">
                        <div
                          className={cn("h-full rounded-full", r.other ? REST_TONE : col.tone)}
                          style={{ width: `${r.share * 100}%` }}
                        />
                      </div>
                    </div>
                  ))
                )}
              </div>
            );
          })}
        </div>
      </FormSection>
      <div className="grid gap-6 xl:grid-cols-2 xl:gap-y-2">
        <FormSection subgrid title={t("sites.analytics.requested")}>
          {!paths.rows.length ? (
            <p className="text-muted-foreground text-sm">{t("sites.analytics.noData")}</p>
          ) : (
            <div className="flex flex-col">
              {paths.rows.map((r) => (
                <div
                  key={r.key}
                  className="border-accent relative grid h-9 grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-3 border-b px-2 last:border-0"
                >
                  <span
                    className="bg-muted absolute inset-y-1 left-0 rounded-md"
                    style={{ width: `${r.bar * 100}%` }}
                  />
                  <span
                    title={r.key}
                    className={cn(
                      "relative min-w-0 truncate text-xs",
                      r.other ? "text-muted-foreground" : "font-mono",
                    )}
                  >
                    {r.label}
                  </span>
                  <span className="relative w-12 text-right text-xs font-medium tabular-nums">
                    {sharePct(r.share)}
                  </span>
                  <span className="text-muted-foreground relative w-14 text-right text-xs tabular-nums">
                    {compact(r.count)}
                  </span>
                </div>
              ))}
            </div>
          )}
          <div className="flex flex-col gap-2 border-t pt-4">
            <h4 className="text-muted-foreground text-xs font-medium">
              {t("sites.analytics.sources")}
            </h4>
            {!referrers.rows.length ? (
              <p className="text-muted-foreground text-sm">{t("sites.analytics.noReferrers")}</p>
            ) : (
              <div className="flex flex-wrap gap-1.5">
                {referrers.rows.map((r) => (
                  <Badge key={r.key} variant="outline" title={r.key}>
                    <span className={cn("truncate", r.other && "text-muted-foreground")}>
                      {r.label}
                    </span>
                    <span className="text-muted-foreground tabular-nums">{sharePct(r.share)}</span>
                  </Badge>
                ))}
              </div>
            )}
          </div>
        </FormSection>
        <FormSection subgrid title={t("sites.analytics.connect")}>
          {!tls.rows.length ? (
            <p className="text-muted-foreground text-sm">{t("sites.analytics.noTls")}</p>
          ) : (
            <>
              <div className="flex flex-col gap-3">
                <h4 className="text-muted-foreground text-xs font-medium">
                  {t("sites.analytics.tops.tls")}
                </h4>
                <SegmentBar
                  parts={tls.rows.map((r) => ({
                    key: r.key,
                    value: r.count,
                    cls: r.tone,
                    label: r.label,
                    text: sharePct(r.share),
                  }))}
                  legend={tls.rows.map((r) => ({
                    key: r.key,
                    value: r.count,
                    cls: r.tone,
                    label: r.label,
                    text: sharePct(r.share),
                  }))}
                  total={tls.total}
                />
              </div>
              {!!ja4.rows.length && (
                <div className="flex flex-col gap-1 border-t pt-4">
                  <h4 className="text-muted-foreground text-xs font-medium">
                    {t("sites.analytics.tops.ja4")}
                  </h4>
                  <div className="flex flex-col">
                    {ja4.rows.map((r) => (
                      <div
                        key={r.key}
                        className="border-accent flex h-9 items-center gap-3 border-b last:border-0"
                      >
                        <TextButton
                          title={t("common.copy")}
                          onClick={() => {
                            void copyText(r.key);
                          }}
                          className="group text-foreground min-w-0 flex-1 gap-1.5"
                        >
                          <span className="truncate font-mono text-xs">{r.key}</span>
                          <Copy className="text-muted-foreground size-3 opacity-0 transition-opacity group-hover:opacity-100 group-focus-visible:opacity-100" />
                        </TextButton>
                        <span className="text-muted-foreground shrink-0 text-xs tabular-nums">
                          {compact(r.count)}
                        </span>
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </>
          )}
        </FormSection>
      </div>
    </>
  );
}
