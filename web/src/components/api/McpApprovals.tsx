import { TextLink } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Check, Info, X } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { approveMcpApproval, rejectMcpApproval, type McpApproval } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import SkeletonRows from "@/components/SkeletonRows";

type Props = Record<string, never>;
export default function McpApprovals(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const settings = useQuery(queries.mcpSettings());
  const list = useQuery(queries.mcpApprovals());
  const items = list.data ?? [];
  const [busy, setBusy] = useState("");
  const tones: Record<string, string> = {
    pending: "bg-warning-bg text-warning-fg",
    approved: "bg-info/10 text-info",
    executed: "bg-success/10 text-success",
    rejected: "bg-destructive-bg text-destructive-fg",
    expired: "bg-muted text-muted-foreground",
  };
  function args(x: McpApproval) {
    const text = JSON.stringify(x.arguments);
    return text === "{}" ? "" : text;
  }
  async function decide(x: McpApproval, approve: boolean) {
    setBusy(x.id + approve);
    try {
      const path = {
        id: x.id,
      };
      await withSudo(() =>
        approve
          ? approveMcpApproval({
              path,
            })
          : rejectMcpApproval({
              path,
            }),
      );
      notifySuccess(
        t(approve ? "apiPage.mcp.approvals.approved" : "apiPage.mcp.approvals.rejected"),
      );
      await qc.invalidateQueries({
        queryKey: ["mcp-approvals"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      {list.isPending ? (
        <SkeletonRows count={2} className="p-4" row="h-12" />
      ) : list.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(list.error)}</ErrorAlert>
      ) : !items.length ? (
        <EmptyRow>
          {t(settings.data?.confirm ? "apiPage.mcp.approvals.empty" : "apiPage.mcp.approvals.off")}
        </EmptyRow>
      ) : (
        <ul className="divide-accent divide-y">
          {items.map((x) => (
            <li key={x.id} className="flex flex-wrap items-start gap-x-4 gap-y-2 px-4 py-3">
              <div className="flex min-w-0 flex-[1_1_320px] flex-col gap-1">
                <div className="flex flex-wrap items-baseline gap-2">
                  <span className="font-mono text-xs font-medium">{x.tool}</span>
                  {x.target ? <span className="text-xs font-medium">{x.target}</span> : null}
                  <span className="text-muted-foreground text-xs">{x.summary}</span>
                </div>
                <span className="text-muted-foreground font-mono text-xs break-all">
                  {x.method} {x.path}
                </span>
                {args(x) ? (
                  <code
                    title={args(x)}
                    className="bg-muted/50 line-clamp-3 rounded-md border px-2 py-1 font-mono text-xs break-all"
                  >
                    {args(x)}
                  </code>
                ) : null}
                {x.preview ? (
                  <details className="text-xs">
                    <summary className="text-muted-foreground cursor-pointer">
                      {t("apiPage.mcp.approvals.preview")}
                    </summary>
                    <pre className="bg-muted/50 mt-1 max-h-64 overflow-auto rounded-md border px-2 py-1 font-mono text-xs whitespace-pre-wrap">
                      {x.preview}
                    </pre>
                  </details>
                ) : null}
                {!x.readable ? (
                  <span className="text-destructive-fg text-xs">
                    {t("apiPage.mcp.approvals.unreadable")}
                  </span>
                ) : null}
              </div>
              <div className="flex shrink-0 flex-col items-end gap-1.5">
                <div className="flex items-center gap-2">
                  <span title={formatDate(x.created_at)} className="text-muted-foreground text-xs">
                    {x.actor}
                    {" · "}
                    {formatRelative(x.created_at)}
                  </span>
                  <span
                    className={cn([
                      "rounded-sm px-1.5 py-0.5 text-xs font-medium",
                      tones[x.status],
                    ])}
                  >
                    {t(`apiPage.mcp.approvals.status.${x.status}`)}
                    {x.result ? (
                      <>
                        {" · "}
                        {x.result}
                      </>
                    ) : null}
                  </span>
                </div>
                {x.status === "pending" ? (
                  <div className="flex items-center gap-2">
                    <span
                      title={formatDate(x.expires_at)}
                      className="text-muted-foreground text-xs"
                    >
                      {t("apiPage.mcp.approvals.expires", {
                        when: formatRelative(x.expires_at),
                      })}
                    </span>
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={!!busy}
                      onClick={() => {
                        void decide(x, false);
                      }}
                    >
                      {busy === x.id + false ? <Spinner swap /> : <X />}
                      {t("apiPage.mcp.approvals.reject")}
                    </Button>
                    <Button
                      size="sm"
                      disabled={!!busy || !x.readable}
                      onClick={() => {
                        void decide(x, true);
                      }}
                    >
                      {busy === x.id + true ? <Spinner swap /> : <Check />}
                      {t("apiPage.mcp.approvals.approve")}
                    </Button>
                  </div>
                ) : x.decided_by ? (
                  <span className="text-muted-foreground text-xs">
                    {x.decided_by}
                    {x.decided_at ? (
                      <>
                        {" · "}
                        {formatRelative(x.decided_at)}
                      </>
                    ) : null}
                  </span>
                ) : null}
              </div>
            </li>
          ))}
        </ul>
      )}
      <div className="text-muted-foreground flex items-start gap-1.5 border-t px-4 py-3 text-sm">
        <Info className="mt-0.5 size-3 shrink-0" />
        <span>
          {t("apiPage.mcp.approvals.hint")} {t("apiPage.mcp.approvals.notify")}{" "}
          <TextLink to="/alerts">{t("nav.alerts")}</TextLink>
        </span>
      </div>
    </>
  );
}
