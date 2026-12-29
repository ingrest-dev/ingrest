import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import WorkloadLabel from "@/components/outbound/WorkloadLabel";
import FindingSheet from "@/components/runtime/FindingSheet";
import {
  baseName,
  customIcon,
  ruleIcons,
  ruleTitle,
  targetText,
  runtimeRanges,
  type RuntimeRange,
} from "@/components/runtime/runtime";
import { severityVariant } from "@/components/alerts/alerts";
import { Badge } from "@/components/kit/badge";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDateTime, formatRelative } from "@/composables/datetime";
import { Dynamic } from "@/lib/dynamic";
import { useDebounced } from "@/lib/hooks";
import { useRoute, useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { tx } from "@/i18n";
import { queries } from "@/queries";
import SearchInput from "@/components/SearchInput";

export default function FindingsTab() {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const [range, setRange] = useState<RuntimeRange>("7d");
  const [search, setSearch] = useState("");
  const q = useDebounced(search, 250);
  const list = useQuery(queries.runtimeFindings(range, q));
  const items = list.data ?? [];
  const selectedId = typeof route.query.f === "string" ? route.query.f : "";
  const selected = items.find((f) => f.id === selectedId) ?? null;
  function open(id: string | undefined) {
    void router.patch({ f: id });
  }
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput
          className="w-full sm:w-[280px]"
          value={search}
          onValueChange={setSearch}
          placeholder={t("runtime.search")}
        />
        <Select value={range} onValueChange={(v) => setRange(v as RuntimeRange)}>
          <SelectTrigger aria-label={t("runtime.rangeLabel")} className="w-[170px]">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {runtimeRanges.map((r) => (
              <SelectItem key={r} value={r}>
                {tx(`runtime.range.${r}`)}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>
      <ListCard>
        <Table className="min-w-[860px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-4">{t("runtime.col.finding")}</TableHead>
              <TableHead>{t("runtime.col.workload")}</TableHead>
              <TableHead>{t("runtime.col.process")}</TableHead>
              <TableHead className="text-right">{t("runtime.col.count")}</TableHead>
              <TableHead className="pr-4">{t("runtime.col.lastSeen")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              [1, 2, 3].map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={5}>
                    <Skeleton className="h-9" />
                  </TableCell>
                </TableRow>
              ))
            ) : !items.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={5} className="p-0">
                  <EmptyRow>{q ? t("runtime.emptyFilter") : t("runtime.empty")}</EmptyRow>
                </TableCell>
              </TableRow>
            ) : (
              items.map((f) => (
                <TableRow
                  key={f.id}
                  onActivate={() => open(f.id)}
                  className={cn("cursor-pointer", f.id === selectedId && "bg-muted/50")}
                >
                  <TableCell className="max-w-[360px] pl-4">
                    <div className="flex min-w-0 items-start gap-3">
                      <Dynamic
                        is={ruleIcons[f.rule] ?? customIcon}
                        className="text-muted-foreground mt-0.5 size-4 shrink-0"
                      />
                      <div className="flex min-w-0 flex-col gap-0.5">
                        <span className="flex flex-wrap items-center gap-2">
                          <span className="text-sm font-medium">
                            {ruleTitle(f.rule, f.rule_name || t("runtime.custom.deleted"))}
                          </span>
                          <Badge variant={severityVariant[f.severity]}>
                            {tx(`alerts.severity.${f.severity}`)}
                          </Badge>
                        </span>
                        <span
                          className="text-muted-foreground truncate font-mono text-xs"
                          title={targetText(f.target)}
                        >
                          {targetText(f.target)}
                        </span>
                      </div>
                    </div>
                  </TableCell>
                  <TableCell className="max-w-[220px]">
                    <WorkloadLabel workload={f.workload} />
                  </TableCell>
                  <TableCell className="max-w-[200px] truncate font-mono text-xs" title={f.binary}>
                    {baseName(f.binary)}
                  </TableCell>
                  <TableCell className="text-right tabular-nums">{f.count}</TableCell>
                  <TableCell
                    className="pr-4"
                    title={formatDateTime(f.last_seen, { seconds: true })}
                  >
                    {formatRelative(f.last_seen)}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </ListCard>
      <FindingSheet
        finding={selected}
        open={!!selected}
        onOpenChange={(v) => {
          if (!v) open(undefined);
        }}
      />
    </div>
  );
}
