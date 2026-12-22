import { useTranslation } from "react-i18next";
import { useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { useQuery } from "@tanstack/react-query";
import { listAudit, listMcpCalls, type AuditItem, type McpCall } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import { shortTime } from "@/components/settings/audit";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import SkeletonRows from "@/components/SkeletonRows";

const SHOWN = 20;

type CallRow = {
  id: string;
  createdAt: string;
  mcp: boolean;
  operation: string;
  target?: string;
  actor: string;
  status?: number;
  failed: boolean;
  requestBytes?: number;
  responseBytes?: number;
};

function apiRow(c: AuditItem): CallRow {
  return {
    id: c.id,
    createdAt: c.created_at,
    mcp: false,
    operation: c.operation,
    target: c.target || undefined,
    actor: c.actor,
    status: c.status,
    failed: c.status >= 400,
  };
}

function mcpRow(c: McpCall): CallRow {
  return {
    id: c.id,
    createdAt: c.created_at,
    mcp: true,
    operation: c.tool,
    target: c.node_name || c.node || undefined,
    actor: c.actor,
    status: c.status,
    failed: c.failed,
    requestBytes: c.request_bytes,
    responseBytes: c.response_bytes,
  };
}

function kb(bytes?: number) {
  if (bytes === undefined) return "";
  if (bytes === 0) return "0";
  const v = bytes / 1024;
  return v >= 100 ? String(Math.round(v)) : Math.max(0.1, v).toFixed(1);
}

type Props = Record<string, never>;
export default function ApiCalls(_props: Props) {
  const { t } = useTranslation();
  const router = useRouter();
  const calls = useQuery({
    queryKey: ["audit", "api-calls"],
    queryFn: async () => {
      const [api, mcp] = await Promise.all([
        listAudit({ query: { source: "token", limit: SHOWN } }),
        listMcpCalls({ query: { limit: SHOWN } }),
      ]);
      return [...api.data.items.map(apiRow), ...mcp.data.items.map(mcpRow)]
        .sort((a, b) => b.id.localeCompare(a.id))
        .slice(0, SHOWN);
    },
  });
  function statusTone(c: CallRow) {
    return (c.status ?? 0) >= 500
      ? "text-destructive-fg"
      : c.failed
        ? "text-warning-fg"
        : "text-success";
  }
  return calls.isPending ? (
    <SkeletonRows count={4} className="p-4" row="h-7" />
  ) : calls.isError ? (
    <ErrorAlert className="m-4 w-auto">{describeError(calls.error)}</ErrorAlert>
  ) : (
    <Table className="min-w-[760px]">
      <TableHeader>
        <TableRow>
          <TableHead className="w-24 pl-4">{t("apiPage.calls.time")}</TableHead>
          <TableHead className="w-16">{t("apiPage.calls.source")}</TableHead>
          <TableHead>{t("apiPage.calls.operation")}</TableHead>
          <TableHead>{t("apiPage.calls.actor")}</TableHead>
          <TableHead className="w-24 text-right">{t("apiPage.calls.request")}</TableHead>
          <TableHead className="w-24 text-right">{t("apiPage.calls.response")}</TableHead>
          <TableHead className="w-16 pr-4 text-right">{t("apiPage.calls.status")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {calls.data.map((c) => (
          <TableRow
            key={c.id}
            onActivate={
              c.mcp
                ? undefined
                : () => {
                    void router.push("/audit");
                  }
            }
            className={c.mcp ? undefined : "cursor-pointer"}
          >
            <TableCell
              title={formatDate(c.createdAt)}
              className="text-muted-foreground pl-4 text-xs tabular-nums"
            >
              {shortTime(c.createdAt)}
            </TableCell>
            <TableCell className="text-foreground/80 font-mono text-xs font-semibold uppercase">
              {c.mcp ? "MCP" : "API"}
            </TableCell>
            <TableCell className="w-full max-w-0 truncate font-mono text-xs">
              {c.operation}
              {c.target ? <span className="text-muted-foreground ml-1.5">{c.target}</span> : null}
            </TableCell>
            <TableCell className="text-muted-foreground max-w-[200px] truncate text-xs">
              {c.actor}
            </TableCell>
            <TableCell className="text-muted-foreground text-right font-mono text-xs tabular-nums">
              {kb(c.requestBytes)}
            </TableCell>
            <TableCell className="text-muted-foreground text-right font-mono text-xs tabular-nums">
              {kb(c.responseBytes)}
            </TableCell>
            <TableCell className={cn(["pr-4 text-right font-mono text-xs", statusTone(c)])}>
              {c.status || (c.failed ? t("apiPage.calls.failed") : t("apiPage.calls.ok"))}
            </TableCell>
          </TableRow>
        ))}
        {!calls.data?.length ? (
          <TableRow className="hover:bg-transparent">
            <TableCell colSpan={7} className="p-0">
              <EmptyRow>{t("apiPage.calls.empty")}</EmptyRow>
            </TableCell>
          </TableRow>
        ) : null}
      </TableBody>
    </Table>
  );
}
