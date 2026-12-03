import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { useQuery } from "@tanstack/react-query";
import { getWebServerUsage } from "@/api/gen";
import { formatBytes } from "@/components/containers/ctr";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import { Skeleton } from "@/components/ui/skeleton";

type Props = Record<string, never>;
export default function WebServerZones(_props: Props) {
  const { t } = useTranslation();
  const usage = useQuery({
    queryKey: ["webserver", "usage"],
    queryFn: async () => (await getWebServerUsage()).data,
    refetchInterval: 15_000,
  });
  const zones = (usage.data?.zones ?? []).map((z) => ({
    ...z,
    pct: z.size ? Math.min(100, Math.round((z.used / z.size) * 100)) : 0,
  }));
  return (
    <ListCard title={t("webserver.zones.title")} description={t("webserver.zones.hint")}>
      {usage.isPending ? (
        <div className="p-4">
          <Skeleton className="h-32" />
        </div>
      ) : usage.data?.error ? (
        <EmptyRow>{t("webserver.zones.unavailable")}</EmptyRow>
      ) : !zones.length ? (
        <EmptyRow>{t("webserver.zones.empty")}</EmptyRow>
      ) : (
        <div className="scrollbar-thin max-h-80 divide-y overflow-y-auto">
          {zones.map((z) => (
            <div key={z.name} className="flex flex-col gap-1.5 px-4 py-2.5">
              <div className="flex items-baseline justify-between gap-3">
                <span className="truncate font-mono text-xs">{z.name}</span>
                <span className="text-muted-foreground shrink-0 text-xs tabular-nums">
                  {z.pct}%
                </span>
              </div>
              <div className="bg-muted h-1 overflow-hidden rounded-full">
                <div
                  className={cn([
                    "h-full rounded-full",
                    z.pct >= 90 ? "bg-warning" : "bg-foreground/60",
                  ])}
                  style={{ width: `${Math.max(z.pct, 1)}%` }}
                />
              </div>
              <span className="text-muted-foreground text-xs">
                {t(`webserver.zones.kind.${z.kind}`)}
                {" · "}
                {formatBytes(z.used)}
                {" / "}
                {formatBytes(z.size)}
              </span>
            </div>
          ))}
        </div>
      )}
    </ListCard>
  );
}
