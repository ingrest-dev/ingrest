import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { Badge } from "@/components/kit/badge";
import { ShieldAlert } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import type { McpToolItem } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { describeError } from "@/composables/feedback";
import { queries } from "@/queries";
import SkeletonRows from "@/components/SkeletonRows";

type Props = Record<string, never>;
const kinds: McpToolItem["kind"][] = ["read", "write", "destroy"];
export default function McpTools(_props: Props) {
  const { t } = useTranslation();
  const tools = useQuery(queries.mcpTools());
  const settings = useQuery(queries.mcpSettings());
  const sorted = [...(tools.data?.items ?? [])].sort(
    (a, b) =>
      a.domain.localeCompare(b.domain) ||
      kinds.indexOf(a.kind) - kinds.indexOf(b.kind) ||
      a.name.localeCompare(b.name),
  );
  function off(x: McpToolItem) {
    const s = settings.data;
    return !!s && (!s.enabled || (s.read_only && !x.read_only));
  }
  function kind(x: McpToolItem) {
    if (x.kind === "destroy")
      return {
        text: t("apiPage.tools.destructive"),
        tone: "bg-warning-bg text-warning-fg",
      };
    if (x.kind === "write")
      return {
        text: t("apiPage.tools.write"),
        tone: "bg-muted text-foreground",
      };
    return {
      text: t("apiPage.tools.read"),
      tone: "bg-muted text-foreground/80",
    };
  }
  return tools.isPending ? (
    <SkeletonRows count={5} className="p-4" row="h-7" />
  ) : tools.isError ? (
    <ErrorAlert className="m-4 w-auto">{describeError(tools.error)}</ErrorAlert>
  ) : (
    <Table className="min-w-[640px]">
      <TableHeader>
        <TableRow>
          <TableHead className="w-64 pl-4">{t("apiPage.tools.name")}</TableHead>
          <TableHead>{t("apiPage.tools.title")}</TableHead>
          <TableHead>{t("apiPage.tools.scope")}</TableHead>
          <TableHead className="pr-4">{t("apiPage.tools.kind")}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {sorted.map((x) => (
          <TableRow key={x.name} className={cn(["", off(x) && "text-muted-foreground/70"])}>
            <TableCell className="pl-4 font-mono text-xs">{x.name}</TableCell>
            <TableCell title={x.title} className="w-full max-w-0 truncate">
              {x.title}
            </TableCell>
            <TableCell className={cn(["font-mono text-xs", !off(x) && "text-muted-foreground"])}>
              {x.scope}
            </TableCell>
            <TableCell className="pr-4">
              <div className="flex items-center gap-1.5">
                {off(x) ? (
                  <Badge variant="outline">{t("apiPage.tools.off")}</Badge>
                ) : (
                  <span
                    className={cn([
                      "inline-flex items-center gap-1 rounded-sm px-1.5 py-0.5 text-xs",
                      kind(x).tone,
                    ])}
                  >
                    {x.destructive ? <ShieldAlert className="size-3" /> : null}
                    {kind(x).text}
                  </span>
                )}
                {x.resource ? (
                  <Badge variant="secondary">{t("apiPage.tools.resource")}</Badge>
                ) : null}
              </div>
            </TableCell>
          </TableRow>
        ))}
        {!sorted.length ? (
          <TableRow className="hover:bg-transparent">
            <TableCell colSpan={4} className="p-0">
              <EmptyRow>{t("apiPage.tools.empty")}</EmptyRow>
            </TableCell>
          </TableRow>
        ) : null}
      </TableBody>
    </Table>
  );
}
