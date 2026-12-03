import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import EmptyRow from "@/components/EmptyRow";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { signalPgBackend, type PgActivity, type PgInstance } from "@/api/gen";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { formatAge } from "./pg";
import { queries } from "@/queries";
import SkeletonRows from "@/components/SkeletonRows";

type Props = {
  instance: PgInstance;
  active: boolean;
};
export default function PgActivity({ instance, active }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const online = instance.state === "running";
  const query = useQuery({
    ...queries.pgActivity(id),
    enabled: online,
    refetchInterval: active ? 3000 : (false as const),
  });
  const items = query.data ?? [];
  const stateTones: Record<string, string> = {
    active: "text-success",
    "idle in transaction": "text-warning-fg",
    "idle in transaction (aborted)": "text-destructive-fg",
  };
  const [busy, setBusy] = useState("");
  async function signal(a: PgActivity, kind: "cancel" | "terminate") {
    setBusy(`${kind}:${a.pid}`);
    try {
      const { data } = await signalPgBackend({
        path: {
          id: id,
          pid: a.pid,
          signal: kind,
        },
      });
      notifySuccess(
        data.ok
          ? t(kind === "cancel" ? "postgres.activity.canceled" : "postgres.activity.terminated", {
              pid: a.pid,
            })
          : t("postgres.activity.gone", {
              pid: a.pid,
            }),
      );
      void qc.invalidateQueries({
        queryKey: ["pg-activity", id],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      {query.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(query.error)}</ErrorAlert>
      ) : null}
      {query.isPending && online ? (
        <SkeletonRows className="p-4" />
      ) : !items.length ? (
        <EmptyRow>
          {online
            ? `${t("postgres.activity.empty")}. ${t("postgres.activity.emptyHint")}`
            : `${t("postgres.offline")}. ${t("postgres.offlineHint")}`}
        </EmptyRow>
      ) : (
        <div className="divide-accent divide-y">
          {items.map((a) => (
            <div
              key={a.pid}
              className="flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3 sm:flex-nowrap"
            >
              <span className="text-muted-foreground w-12 shrink-0 font-mono text-xs tabular-nums">
                {a.pid}
              </span>
              <div className="flex min-w-0 flex-1 basis-60 flex-col gap-1">
                <span className="flex min-w-0 items-center gap-1.5 text-sm font-medium">
                  <span className="truncate">
                    {a.database}
                    {" · "}
                    {a.user}
                  </span>
                  {a.pooled ? (
                    <Badge
                      variant="secondary"
                      title={t("postgres.activity.pooledHint")}
                      className="shrink-0"
                    >
                      {t("postgres.activity.pooled")}
                    </Badge>
                  ) : null}
                </span>
                <span className="text-muted-foreground truncate text-xs">
                  {a.client ? (
                    <>
                      {a.client}
                      {" · "}
                    </>
                  ) : null}
                  {a.application ? (
                    <>
                      {a.application}
                      {" · "}
                    </>
                  ) : null}
                  <span className={cn(stateTones[a.state] ?? "")}>{a.state}</span>
                  {a.wait ? (
                    <>
                      {" · "}
                      {t("postgres.activity.waits", {
                        what: a.wait,
                      })}
                    </>
                  ) : null}
                </span>
              </div>
              <span
                className={cn([
                  "w-20 shrink-0 text-right font-mono text-xs tabular-nums",
                  a.duration > 60 ? "text-warning-fg" : "text-foreground/80",
                ])}
              >
                {formatAge(a.duration)}
              </span>
              <div className="flex shrink-0 gap-1.5">
                <Button
                  variant="outline"
                  size="sm"
                  title={a.pooled ? t("postgres.activity.pooledHint") : "pg_cancel_backend"}
                  disabled={!!busy}
                  onClick={() => {
                    void signal(a, "cancel");
                  }}
                >
                  {t("postgres.activity.cancel")}
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  title={a.pooled ? t("postgres.activity.pooledHint") : "pg_terminate_backend"}
                  disabled={!!busy}
                  onClick={() => {
                    void signal(a, "terminate");
                  }}
                >
                  {t("postgres.activity.terminate")}
                </Button>
              </div>
            </div>
          ))}
        </div>
      )}
    </>
  );
}
