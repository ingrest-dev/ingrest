import { useTranslation } from "react-i18next";
import { TrendingUp, TriangleAlert } from "lucide-react";
import { cn } from "@/lib/utils";
import { formatBytes } from "@/components/containers/ctr";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import { Progress } from "@/components/ui/progress";
import SkeletonRows from "@/components/SkeletonRows";
import { RowButton } from "@/components/kit/row-button";

type Filesystem = {
  mount: string;
  device: string;
  fstype: string;
  also?: string[];
  also_more?: number;
  stale?: boolean;
  used: number;
  free: number;
  days?: number;
  parts?: string[];
};

type Props = {
  items: Filesystem[];
  limit?: number;
  loading?: boolean;
  onOpen?: (mount: string) => void;
};
export default function FilesystemList({ items, limit, loading, onOpen }: Props) {
  const { t } = useTranslation();
  const rows = items.map((f) => {
    const pct = f.used + f.free > 0 ? (f.used / (f.used + f.free)) * 100 : 0;
    const meta = [
      f.fstype,
      f.device,
      f.also?.length
        ? t("disk.alsoAt", {
            paths: [
              ...f.also,
              ...(f.also_more ? [t("disk.alsoMore", { count: f.also_more })] : []),
            ].join(", "),
          })
        : "",
      f.parts?.join(", "),
    ]
      .filter(Boolean)
      .join(" · ");
    return { ...f, pct, meta, hot: limit !== undefined && pct > limit };
  });
  return (
    <ListCard
      title={
        <>
          {t("disk.filesystems")}
          {rows.length ? (
            <span className="text-muted-foreground font-normal">{rows.length}</span>
          ) : null}
        </>
      }
    >
      {loading ? (
        <SkeletonRows count={2} className="gap-3 p-4" />
      ) : !rows.length ? (
        <EmptyRow>{t("disk.noFilesystems")}</EmptyRow>
      ) : null}
      {loading
        ? null
        : rows.map((f) => (
            <RowButton
              key={f.device + f.mount}
              data-slot="filesystem-row"
              nativeButton={false}
              render={<div />}
              disabled={!onOpen || f.stale}
              title={onOpen && !f.stale ? t("disk.openDir") : undefined}
              onClick={() => {
                onOpen?.(f.mount);
              }}
              className={cn([
                "grid grid-cols-[repeat(auto-fit,minmax(min(100%,200px),1fr))] items-center gap-x-6 gap-y-2 px-4 py-3.5 not-first:border-t",
                onOpen && !f.stale && "hover:bg-muted/50",
              ])}
            >
              <div className="flex min-w-0 flex-col gap-0.5">
                <span className="truncate font-mono text-sm font-medium">{f.mount}</span>
                <span title={f.meta} className="text-muted-foreground truncate text-xs">
                  {f.meta}
                </span>
              </div>
              {f.stale ? (
                <span data-slot="filesystem-stale" className="text-warning-fg col-span-2 text-sm">
                  {t("disk.stale")}
                </span>
              ) : (
                <>
                  <div className="flex items-center gap-3">
                    <Progress
                      aria-label={`${Math.round(f.pct)}%`}
                      value={f.pct}
                      className={cn([
                        "flex-1 *:data-[slot=progress-track]:h-1.5",
                        f.hot && "**:data-[slot=progress-indicator]:bg-warning",
                      ])}
                    />
                    <span
                      className={cn([
                        "w-10 text-right text-sm font-medium tabular-nums",
                        f.hot && "text-warning-fg",
                      ])}
                    >
                      {Math.round(f.pct)}%
                    </span>
                  </div>
                  <span className="text-sm whitespace-nowrap tabular-nums">
                    {formatBytes(f.used)}{" "}
                    <span className="text-muted-foreground">
                      {t("disk.of", { total: formatBytes(f.used + f.free) })}
                    </span>
                  </span>
                </>
              )}
              {f.days === undefined && !f.hot ? (
                <span />
              ) : (
                <span
                  data-slot="filesystem-fill"
                  className={cn([
                    "flex min-w-0 items-center gap-1.5 text-xs text-pretty",
                    f.hot ? "text-warning-fg" : "text-muted-foreground",
                  ])}
                >
                  {f.hot ? (
                    <TriangleAlert className="size-3.5 shrink-0" />
                  ) : (
                    <TrendingUp className="size-3.5 shrink-0" />
                  )}
                  {f.days
                    ? t("disk.fillIn", { count: Math.max(1, Math.round(f.days)) })
                    : f.hot
                      ? t("disk.aboveAlert", { v: `${limit}%` })
                      : t("disk.noGrowth")}
                </span>
              )}
            </RowButton>
          ))}
    </ListCard>
  );
}
