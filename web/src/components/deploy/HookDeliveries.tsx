import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { CircleAlert, Send, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { HookDelivery, HookTest } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import type { StatusTone } from "@/components/status";
import StatusDot from "@/components/StatusDot";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifySuccess } from "@/composables/feedback";

type Props = {
  queryKey: unknown[];
  load: () => Promise<HookDelivery[]>;
  test?: () => Promise<HookTest>;
  listClass?: string;
};
export default function HookDeliveries({ queryKey, load, test, listClass }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const list = useQuery({
    queryKey,
    queryFn: load,
    refetchInterval: 15_000,
  });
  const items = list.data ?? [];
  const tones: Record<HookDelivery["status"], StatusTone> = {
    queued: "ok",
    ok: "ok",
    ignored: "off",
    refused: "err",
    failed: "err",
  };
  function reason(d: HookDelivery) {
    if (d.reason) return d.reason;
    return d.status === "queued" ? t("deploy.deliveries.started") : "";
  }
  const [testing, setTesting] = useState(false);
  const [result, setResult] = useState<HookTest>();
  const [testError, setTestError] = useState("");
  async function runTest() {
    if (!test) return;
    setTesting(true);
    setResult(undefined);
    setTestError("");
    try {
      const r = await test();
      setResult(r);
      if (r.outcome === "delivered" && !r.tls_error)
        notifySuccess(t("deploy.deliveries.delivered"));
    } catch (err) {
      setTestError(describeError(err));
    } finally {
      setTesting(false);
      qc.invalidateQueries({
        queryKey: queryKey,
      });
    }
  }
  const problem = (() => {
    const r = result;
    if (!r || r.outcome === "delivered") return "";
    if (r.outcome === "refused") {
      const why = r.result?.reason || r.error || "";
      return t("deploy.deliveries.outcome.refused", {
        code: r.code ?? 0,
        why,
      });
    }
    return t(`deploy.deliveries.outcome.${r.outcome}`, {
      error: r.error ?? "",
    });
  })();
  return (
    <section className="flex min-w-0 flex-col gap-2">
      <header className="flex min-h-6 items-end justify-between gap-4 px-1">
        <div className="flex min-w-0 flex-col gap-0.5">
          <h3 className="text-sm leading-5 font-semibold">{t("deploy.deliveries.title")}</h3>
          <p className="text-muted-foreground text-sm">{t("deploy.deliveries.hint")}</p>
        </div>
        {test && (
          <Button variant="outline" disabled={testing} onClick={runTest}>
            {testing ? <Spinner swap /> : <Send />}
            {t("deploy.deliveries.test")}
          </Button>
        )}
      </header>
      {(problem || testError) && (
        <Alert variant="destructive">
          <CircleAlert />
          <AlertTitle>{t("deploy.deliveries.failedTitle")}</AlertTitle>
          <AlertDescription className="break-words">{testError || problem}</AlertDescription>
        </Alert>
      )}
      {result?.tls_error && (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertTitle>{t("deploy.deliveries.tlsTitle")}</AlertTitle>
          <AlertDescription className="break-words">
            {t("deploy.deliveries.tlsHint", {
              error: result.tls_error,
            })}
          </AlertDescription>
        </Alert>
      )}
      <ListCard className={cn(listClass)}>
        {list.isPending ? (
          <div className="p-4">
            <Skeleton className="h-16" />
          </div>
        ) : list.isError ? (
          <ErrorAlert className="m-4 w-auto">{describeError(list.error)}</ErrorAlert>
        ) : !items.length ? (
          <EmptyRow>{t("deploy.deliveries.empty")}</EmptyRow>
        ) : (
          <ul className="divide-y">
            {items.map((d) => (
              <li key={d.id} className="flex items-start gap-3 px-4 py-2.5">
                <StatusDot tone={tones[d.status]} className="mt-1.5" />
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <div className="flex flex-wrap items-baseline gap-x-2 text-xs">
                    <span className="font-medium">{t(`deploy.deliveries.status.${d.status}`)}</span>
                    <span className="text-muted-foreground">
                      {d.event}
                      {" · "}
                      {t(`deploy.deliveries.source.${d.source}`)}
                    </span>
                  </div>
                  {reason(d) && (
                    <span className="text-muted-foreground text-xs break-words">{reason(d)}</span>
                  )}
                  {(d.ip || d.delivery) && (
                    <span className="text-muted-foreground font-mono text-xs break-all">
                      {d.ip}
                      {d.ip && d.delivery && " · "}
                      {d.delivery}
                    </span>
                  )}
                </div>
                <div className="flex shrink-0 flex-col items-end gap-0.5">
                  <span title={formatDate(d.at)} className="text-xs">
                    {formatRelative(d.at)}
                  </span>
                  <span className="text-muted-foreground font-mono text-xs">{d.code}</span>
                </div>
              </li>
            ))}
          </ul>
        )}
      </ListCard>
    </section>
  );
}
