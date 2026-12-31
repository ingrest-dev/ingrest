import { TextLink } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Check, Info, KeyRound, X } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { approveMcpApproval, openMcpWindow, rejectMcpApproval, type McpApproval } from "@/api/gen";
import McpArguments from "@/components/api/McpArguments";
import McpWindows from "@/components/api/McpWindows";
import WindowLength from "@/components/api/WindowLength";
import EmptyRow from "@/components/EmptyRow";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative, formatSeconds } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import SkeletonRows from "@/components/SkeletonRows";
import VisibleText from "@/components/VisibleText";

type Props = Record<string, never>;
export default function McpApprovals(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const settings = useQuery(queries.mcpSettings());
  const list = useQuery(queries.mcpApprovals());
  const items = list.data ?? [];
  const [busy, setBusy] = useState("");
  const [lengths, setLengths] = useState<Record<string, number>>({});
  const windows = !!settings.data?.confirm && !!settings.data.window;
  const lengthOf = (x: McpApproval) => lengths[x.id] ?? x.minutes ?? 60;
  const tones: Record<string, string> = {
    pending: "bg-warning-bg text-warning-fg",
    approved: "bg-info/10 text-info",
    executed: "bg-success/10 text-success",
    rejected: "bg-destructive-bg text-destructive-fg",
    expired: "bg-muted text-muted-foreground",
  };
  async function openWindow(x: McpApproval) {
    setBusy(x.id + "window");
    try {
      await withSudo(() => openMcpWindow({ path: { id: x.id }, body: { minutes: lengthOf(x) } }));
      notifySuccess(t("apiPage.mcp.windows.opened"));
    } catch (err) {
      notifyError(err);
    } finally {
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["mcp-approvals"] }),
        qc.invalidateQueries({ queryKey: ["mcp-windows"] }),
      ]);
      setBusy("");
    }
  }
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
      <McpWindows />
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
                {x.kind === "access" ? (
                  <>
                    <span className="text-sm font-medium">
                      {t("apiPage.mcp.windows.request", {
                        length: formatSeconds((x.minutes ?? 60) * 60),
                      })}
                    </span>
                    <span className="text-muted-foreground text-sm break-words">
                      <VisibleText text={x.reason ?? ""} />
                    </span>
                  </>
                ) : (
                  <>
                    <div className="flex flex-wrap items-baseline gap-2">
                      {x.node ? <Badge variant="outline">{x.node}</Badge> : null}
                      <span className="font-mono text-xs font-medium">{x.tool}</span>
                      {x.target ? (
                        <span className="text-xs font-medium">
                          <VisibleText text={x.target} />
                        </span>
                      ) : null}
                      <span className="text-muted-foreground text-xs">{x.summary}</span>
                    </div>
                    <span className="text-muted-foreground font-mono text-xs break-all">
                      {x.method} <VisibleText text={x.path} />
                    </span>
                  </>
                )}
                {x.status === "pending" ? (
                  <McpArguments args={x.arguments} />
                ) : args(x) ? (
                  <code
                    title={args(x)}
                    className="bg-muted/50 line-clamp-3 rounded-md border px-2 py-1 font-mono text-xs break-all"
                  >
                    <VisibleText text={args(x)} />
                  </code>
                ) : null}
                {x.preview ? (
                  <details open={x.status === "pending"} className="text-xs">
                    <summary className="text-muted-foreground cursor-pointer">
                      {t("apiPage.mcp.approvals.preview")}
                    </summary>
                    <pre className="bg-muted/50 mt-1 max-h-64 overflow-auto rounded-md border px-2 py-1 font-mono text-xs whitespace-pre-wrap">
                      <VisibleText text={x.preview} />
                    </pre>
                  </details>
                ) : null}
                {!x.readable ? (
                  <span className="text-destructive-fg text-xs">
                    {t("apiPage.mcp.approvals.unreadable")}
                  </span>
                ) : null}
              </div>
              <div className="flex max-w-full min-w-0 flex-col items-start gap-1.5 sm:items-end">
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
                  <div className="flex flex-wrap items-center gap-2 sm:justify-end">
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
                    {x.kind === "call" ? (
                      <Button
                        size="sm"
                        variant={windows ? "outline" : "default"}
                        disabled={!!busy || !x.readable}
                        onClick={() => {
                          void decide(x, true);
                        }}
                      >
                        {busy === x.id + true ? <Spinner swap /> : <Check />}
                        {t(
                          windows
                            ? "apiPage.mcp.approvals.approveOnce"
                            : "apiPage.mcp.approvals.approve",
                        )}
                      </Button>
                    ) : null}
                    {windows ? (
                      <>
                        <WindowLength
                          size="sm"
                          value={lengthOf(x)}
                          disabled={!!busy}
                          onChange={(v) => setLengths((prev) => ({ ...prev, [x.id]: v }))}
                        />
                        <Button size="sm" disabled={!!busy} onClick={() => void openWindow(x)}>
                          {busy === x.id + "window" ? <Spinner swap /> : <KeyRound />}
                          {t("apiPage.mcp.windows.open")}
                        </Button>
                      </>
                    ) : null}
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
          {t(windows ? "apiPage.mcp.windows.hint" : "apiPage.mcp.approvals.hint")}{" "}
          {t("apiPage.mcp.approvals.notify")} <TextLink to="/alerts">{t("nav.alerts")}</TextLink>
        </span>
      </div>
    </>
  );
}
