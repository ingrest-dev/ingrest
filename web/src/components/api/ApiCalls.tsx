import { useTranslation } from "react-i18next";
import { useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { useQuery } from "@tanstack/react-query";
import { listAudit, type AuditItem } from "@/api/gen";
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

type Props = Record<string, never>;
export default function ApiCalls(_props: Props) {
  const { t } = useTranslation();
  const router = useRouter();
  const calls = useQuery({
    queryKey: ["audit", "api-calls"],
    queryFn: async () => {
      const [api, mcp] = await Promise.all(
        ["token", "mcp"].map(
          async (source) =>
            (
              await listAudit({
                query: {
                  source,
                  limit: 20,
                },
              })
            ).data.items,
        ),
      );
      return [...api!, ...mcp!].sort((a, b) => b.id.localeCompare(a.id)).slice(0, 20);
    },
  });
  function statusTone(c: AuditItem) {
    return c.status >= 500
      ? "text-destructive-fg"
      : c.status >= 400
        ? "text-warning-fg"
        : "text-success";
  }
  return calls.isPending ? (
    <SkeletonRows count={4} className="p-4" row="h-7" />
  ) : calls.isError ? (
    <ErrorAlert className="m-4 w-auto">{describeError(calls.error)}</ErrorAlert>
  ) : (
    <Table className="min-w-[640px]">
      <TableHeader>
        <TableRow>
          <TableHead className="w-24 pl-4">{t("apiPage.calls.time")}</TableHead>
          <TableHead className="w-16">{t("apiPage.calls.source")}</TableHead>
          <TableHead>{t("apiPage.calls.operation")}</TableHead>
          <TableHead>{t("apiPage.calls.actor")}</TableHead>
          <TableHead className="w-16 pr-4 text-right">{t("apiPage.calls.status")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {calls.data.map((c) => (
          <TableRow
            key={c.id}
            onActivate={() => {
              void router.push("/audit");
            }}
            className="cursor-pointer"
          >
            <TableCell
              title={formatDate(c.created_at)}
              className="text-muted-foreground pl-4 text-xs tabular-nums"
            >
              {shortTime(c.created_at)}
            </TableCell>
            <TableCell className="text-foreground/80 font-mono text-xs font-semibold uppercase">
              {c.source === "mcp" ? "MCP" : "API"}
            </TableCell>
            <TableCell className="w-full max-w-0 truncate font-mono text-xs">
              {c.operation}
              {c.target ? <span className="text-muted-foreground ml-1.5">{c.target}</span> : null}
            </TableCell>
            <TableCell className="text-muted-foreground max-w-[200px] truncate text-xs">
              {c.actor}
            </TableCell>
            <TableCell className={cn(["pr-4 text-right font-mono text-xs", statusTone(c)])}>
              {c.status}
            </TableCell>
          </TableRow>
        ))}
        {!calls.data?.length ? (
          <TableRow className="hover:bg-transparent">
            <TableCell colSpan={5} className="p-0">
              <EmptyRow>{t("apiPage.calls.empty")}</EmptyRow>
            </TableCell>
          </TableRow>
        ) : null}
      </TableBody>
    </Table>
  );
}
