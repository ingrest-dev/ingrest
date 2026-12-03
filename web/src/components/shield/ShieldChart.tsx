import { useTranslation } from "react-i18next";
import { useNow } from "@/lib/hooks";
import ChartLegend from "@/components/ChartLegend";
import type { ShieldBucket } from "@/api/gen";
import FormSection from "@/components/FormSection";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { formatTime } from "@/composables/datetime";
import { currentLocale } from "@/i18n";

type Props = {
  buckets: ShieldBucket[];
  hours: number;
};
export default function ShieldChart({ buckets, hours }: Props) {
  const { t } = useTranslation();
  const locale = currentLocale();
  const now = useNow(30_000);
  const STEP = 30 * 60 * 1000;
  const bars = (() => {
    const end = Math.floor(now / STEP) * STEP;
    const count = hours * 2;
    const byTime = new Map(buckets.map((b) => [Date.parse(b.at), b]));
    const list = Array.from(
      {
        length: count,
      },
      (_, i) => {
        const at = end - (count - 1 - i) * STEP;
        const b = byTime.get(at);
        return {
          at,
          requests: b?.requests ?? 0,
          blocked: b?.blocked ?? 0,
          limited: b?.limited ?? 0,
          logged: b?.logged ?? 0,
          challenged: b?.challenged ?? 0,
        };
      },
    );
    const max = Math.max(1, ...list.map((b) => b.requests));
    return list.map((b) => {
      const passed = Math.max(0, b.requests - b.blocked - b.limited - b.challenged);
      const pct = (n: number) => (n > 0 ? `max(2px, ${(n / max) * 100}%)` : "0");
      return {
        ...b,
        passed,
        time: formatTime(b.at),
        h: {
          passed: pct(passed),
          limited: pct(b.limited),
          challenged: pct(b.challenged),
          blocked: pct(b.blocked),
        },
      };
    });
  })();
  const hasChallenges = buckets.some((b) => b.challenged > 0);
  const legend = [
    {
      label: t("shield.chart.passed"),
      cls: "bg-input",
    },
    {
      label: t("shield.chart.limited"),
      cls: "bg-warning",
    },
    ...(hasChallenges
      ? [
          {
            label: t("shield.chart.challenged"),
            cls: "bg-warning/45",
          },
        ]
      : []),
    {
      label: t("shield.chart.blocked"),
      cls: "bg-destructive",
    },
  ];
  return (
    <FormSection
      title={t("shield.chart.title", { n: hours })}
      action={<ChartLegend items={legend} />}
    >
      <div className="flex h-[88px] items-end gap-0.75">
        {bars.map((b) => (
          <Tooltip key={b.at}>
            <TooltipTrigger
              render={
                <div className="hover:bg-muted/60 flex h-full min-w-0 flex-1 flex-col-reverse gap-px rounded-xs" />
              }
            >
              <span className="bg-input shrink-0 rounded-xs" style={{ height: b.h.passed }} />
              <span className="bg-warning shrink-0 rounded-xs" style={{ height: b.h.limited }} />
              <span
                className="bg-warning/45 shrink-0 rounded-xs"
                style={{ height: b.h.challenged }}
              />
              <span
                className="bg-destructive shrink-0 rounded-xs"
                style={{ height: b.h.blocked }}
              />
            </TooltipTrigger>
            <TooltipContent className="flex flex-col gap-0.5 text-xs">
              <span className="font-medium">{b.time}</span>
              <span>
                {t("shield.chart.requests")}
                {": "}
                {b.requests.toLocaleString(locale)}
              </span>
              <span>
                {t("shield.chart.blocked")}
                {": "}
                {b.blocked.toLocaleString(locale)}
              </span>
              <span>
                {t("shield.chart.limited")}
                {": "}
                {b.limited.toLocaleString(locale)}
              </span>
              {b.challenged > 0 && (
                <span>
                  {t("shield.chart.challenged")}
                  {": "}
                  {b.challenged.toLocaleString(locale)}
                </span>
              )}
              {b.logged > 0 && (
                <span>
                  {t("shield.chart.logged")}
                  {": "}
                  {b.logged.toLocaleString(locale)}
                </span>
              )}
            </TooltipContent>
          </Tooltip>
        ))}
      </div>
    </FormSection>
  );
}
