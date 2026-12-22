import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRound, X } from "lucide-react";
import { closeMcpWindow, updateMcpWindow, type McpWindow } from "@/api/gen";
import WindowLength from "@/components/api/WindowLength";
import { ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

export default function McpWindows() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const list = useQuery(queries.mcpWindows());
  const [busy, setBusy] = useState("");
  const [lengths, setLengths] = useState<Record<string, number>>({});
  const lengthOf = (w: McpWindow) => lengths[w.id] ?? 60;

  async function run(key: string, call: () => Promise<unknown>, done: string) {
    setBusy(key);
    try {
      await withSudo(call);
      notifySuccess(done);
    } catch (err) {
      notifyError(err);
    } finally {
      await qc.invalidateQueries({ queryKey: ["mcp-windows"] });
      setBusy("");
    }
  }

  if (list.isError)
    return <ErrorAlert className="m-4 w-auto">{describeError(list.error)}</ErrorAlert>;
  if (!list.data?.length) return null;
  return (
    <ul aria-label={t("apiPage.mcp.windows.title")} className="bg-muted/50 divide-y border-b">
      {list.data.map((w) => (
        <li key={w.id} className="flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3">
          <div className="flex min-w-0 flex-[1_1_280px] items-start gap-2.5">
            <KeyRound className="text-warning-fg mt-0.5 size-4 shrink-0" />
            <div className="flex min-w-0 flex-col gap-0.5">
              <span className="text-sm font-medium break-words">
                {t("apiPage.mcp.windows.openFor", { name: w.actor })}
              </span>
              <span className="text-muted-foreground text-sm" title={formatDate(w.expires_at)}>
                {t("apiPage.mcp.windows.ends", { when: formatRelative(w.expires_at) })}
                {" · "}
                {t("apiPage.mcp.windows.openedBy", { name: w.opened_by })}
              </span>
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <WindowLength
              size="sm"
              value={lengthOf(w)}
              disabled={!!busy}
              onChange={(v) => setLengths((prev) => ({ ...prev, [w.id]: v }))}
            />
            <Button
              variant="outline"
              size="sm"
              disabled={!!busy}
              onClick={() =>
                void run(
                  `set${w.id}`,
                  () => updateMcpWindow({ path: { id: w.id }, body: { minutes: lengthOf(w) } }),
                  t("apiPage.mcp.windows.changed"),
                )
              }
            >
              {busy === `set${w.id}` ? <Spinner /> : null}
              {t("apiPage.mcp.windows.set")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={!!busy}
              onClick={() =>
                void run(
                  `close${w.id}`,
                  () => closeMcpWindow({ path: { id: w.id } }),
                  t("apiPage.mcp.windows.closed"),
                )
              }
            >
              {busy === `close${w.id}` ? <Spinner swap /> : <X />}
              {t("apiPage.mcp.windows.close")}
            </Button>
          </div>
        </li>
      ))}
    </ul>
  );
}
