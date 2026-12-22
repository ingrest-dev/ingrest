import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { CircleCheck, CircleSlash, CircleX, ScrollText } from "lucide-react";
import type { App, AppRelease } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import { activeRelease, composeDir, releaseDuration } from "@/components/deploy/app";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatRelative } from "@/composables/datetime";

const releaseIcon: Record<AppRelease["status"], { icon: typeof CircleCheck; cls: string }> = {
  queued: { icon: CircleCheck, cls: "" },
  building: { icon: CircleCheck, cls: "" },
  deploying: { icon: CircleCheck, cls: "" },
  succeeded: { icon: CircleCheck, cls: "text-success" },
  failed: { icon: CircleX, cls: "text-destructive-fg" },
  canceled: { icon: CircleSlash, cls: "text-muted-foreground" },
  skipped: { icon: CircleSlash, cls: "text-muted-foreground" },
};

type Props = {
  app: App;
  parent?: App;
  items: AppRelease[];
  pending: boolean;
  running: boolean;
  limit?: number;
  title?: ReactNode;
  action?: ReactNode;
  onShowLog: (r: AppRelease) => void;
  onRollback?: (r: AppRelease) => void;
};
export default function AppReleases({
  app,
  parent,
  items,
  pending,
  running,
  limit,
  title,
  action,
  onShowLog,
  onRollback,
}: Props) {
  const { t } = useTranslation();
  const shown = limit ? items.slice(0, limit) : items;
  function seqOf(releaseId?: string) {
    return items.find((x) => x.id === releaseId)?.seq ?? "";
  }
  const keepPath =
    app.kind === "static"
      ? `/srv/sites/${app.name}/releases`
      : app.kind === "compose"
        ? `${composeDir(app)}/releases`
        : `ingrest-app/${app.name}`;
  return (
    <div className="flex flex-col gap-2">
      <ListCard title={title} action={action}>
        {pending ? (
          <div className="flex flex-col gap-2 p-4">
            {[1, 2, 3].map((i) => (
              <Skeleton key={i} className="h-10" />
            ))}
          </div>
        ) : !shown.length ? (
          <EmptyRow>{t("deploy.noReleasesHint")}</EmptyRow>
        ) : (
          <div className="divide-y">
            {shown.map((r) => (
              <div key={r.id} className="flex items-center gap-3 px-4 py-2.5">
                {activeRelease.has(r.status) ? (
                  <Spinner swap className="text-muted-foreground size-4 shrink-0" />
                ) : (
                  <Dynamic
                    is={releaseIcon[r.status].icon}
                    className={cn(["size-4 shrink-0", releaseIcon[r.status].cls])}
                  />
                )}
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <div className="flex min-w-0 items-center gap-2">
                    <span title={r.message} className="truncate text-xs font-medium">
                      {r.message ||
                        (r.trigger === "rollback"
                          ? t("deploy.rollbackOf", { n: seqOf(r.rollback_of) })
                          : r.ref)}
                    </span>
                    {r.current && <Badge className="shrink-0">{t("deploy.releaseCurrent")}</Badge>}
                  </div>
                  <div className="text-muted-foreground flex min-w-0 flex-wrap items-center gap-x-2.5 text-xs">
                    <span className="text-foreground font-mono">#{r.seq}</span>
                    {r.commit && <span className="font-mono">{r.commit.slice(0, 7)}</span>}
                    {r.author && <span className="truncate">{r.author}</span>}
                    <span>{tx(`deploy.trigger.${r.trigger}`)}</span>
                    <span className="sm:hidden">{formatRelative(r.created_at)}</span>
                    {r.status === "failed" ? (
                      <span title={r.error} className="text-destructive-fg truncate">
                        {r.error}
                      </span>
                    ) : r.status === "skipped" ? (
                      <span title={r.error} className="truncate">
                        {t("deploy.releaseStatus.skipped")}: {r.error}
                      </span>
                    ) : (
                      activeRelease.has(r.status) && (
                        <span>{t(`deploy.releaseStatus.${r.status}`)}</span>
                      )
                    )}
                  </div>
                </div>
                <div className="text-muted-foreground hidden shrink-0 flex-col items-end text-xs tabular-nums sm:flex">
                  <span>{releaseDuration(r)}</span>
                  <span>{formatRelative(r.created_at)}</span>
                </div>
                <div className="flex shrink-0 items-center justify-end gap-1 sm:w-[124px]">
                  {onRollback && r.available && !r.current && !running && (
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        onRollback(r);
                      }}
                    >
                      {t("deploy.rollback")}
                    </Button>
                  )}
                  <Tooltip>
                    <TooltipTrigger
                      render={
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={t("deploy.openLog")}
                          onClick={() => {
                            onShowLog(r);
                          }}
                        />
                      }
                    >
                      <ScrollText />
                    </TooltipTrigger>
                    <TooltipContent>{t("deploy.openLog")}</TooltipContent>
                  </Tooltip>
                </div>
              </div>
            ))}
          </div>
        )}
      </ListCard>
      {!limit && (
        <p className="text-muted-foreground px-1 text-sm wrap-anywhere">
          {app.preview
            ? t("deploy.preview.envHint", { name: parent?.name ?? "" })
            : t("deploy.keepHint", { n: app.spec.run.keep ?? 5, path: keepPath })}
        </p>
      )}
    </div>
  );
}
