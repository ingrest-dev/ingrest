import { useTranslation } from "react-i18next";
import { RowActionsCell, RowErrorRow, RowNoteCell } from "./FwRowParts";
import { cn } from "@/lib/utils";
import { Fragment } from "react";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import { compact } from "@/components/shield/shield";
import { Badge } from "@/components/kit/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import type { DenyDraft, RuleState } from "./fw";

type Props = {
  rules: DenyDraft[];
  states: Record<string, RuleState>;
  errors: Record<string, string>;
  counters?: Record<string, number>;
  firewallOn: boolean;
} & {
  onEdit?: (rule: DenyDraft) => void;
  onRemove?: (key: string) => void;
  onRestore?: (key: string) => void;
};
export default function FwOutbound({
  rules,
  states,
  errors,
  counters,
  firewallOn,
  onEdit,
  onRestore,
  onRemove,
}: Props) {
  const { t } = useTranslation();
  function target(r: DenyDraft) {
    return r.name
      ? `${t(`firewall.deny.kinds.${r.kind}`)} · ${r.name}`
      : t(`firewall.deny.kinds.${r.kind}`);
  }
  function match(r: DenyDraft) {
    const dest = r.destinations.length ? r.destinations.join(", ") : t("firewall.deny.anywhere");
    if (!r.ports) return dest;
    return `${dest} · ${r.ports}${r.protocol === "any" ? "" : `/${r.protocol}`}`;
  }
  function packets(r: DenyDraft) {
    if (!r.id) return "—";
    if (!counters) return "…";
    return compact(counters[`rule:${r.id}`] ?? 0);
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-muted-foreground px-1 text-sm">
        {firewallOn ? t("firewall.deny.note") : t("firewall.deny.noteOff")}
      </p>
      <ListCard>
        <Table className="min-w-[720px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>{t("firewall.action")}</TableHead>
              <TableHead>{t("firewall.deny.target")}</TableHead>
              <TableHead>{t("firewall.deny.destination")}</TableHead>
              <TableHead>{t("firewall.comment")}</TableHead>
              <TableHead className="text-right whitespace-nowrap">
                {t("firewall.packets24")}
              </TableHead>
              <TableHead className="w-20" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {rules.map((r) => (
              <Fragment key={r.key}>
                <TableRow
                  onActivate={
                    r.removed || !onEdit
                      ? undefined
                      : () => {
                          onEdit(r);
                        }
                  }
                  className={cn([
                    "",
                    !r.removed && "cursor-pointer",
                    r.removed && "opacity-50",
                    errors[r.key] && "bg-destructive-bg/60 hover:bg-destructive-bg/60",
                    r.disabled && !r.removed && "text-muted-foreground",
                  ])}
                >
                  <TableCell>
                    <Badge
                      variant={r.disabled ? "muted" : r.action === "only" ? "success" : "danger"}
                    >
                      {r.action}
                    </Badge>
                  </TableCell>
                  <TableCell className={cn(r.removed && "line-through")}>{target(r)}</TableCell>
                  <TableCell className="font-mono">
                    <span className="block max-w-64 truncate">{match(r)}</span>
                  </TableCell>
                  <RowNoteCell comment={r.comment} disabled={r.disabled} state={states[r.key]} />
                  <TableCell className="text-muted-foreground text-right tabular-nums">
                    {packets(r)}
                  </TableCell>
                  <RowActionsCell
                    removed={r.removed}
                    onRestore={() => onRestore?.(r.key)}
                    onRemove={() => onRemove?.(r.key)}
                  />
                </TableRow>
                <RowErrorRow error={errors[r.key]} colSpan={6} />
              </Fragment>
            ))}
            {!rules.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={6} className="p-0">
                  <EmptyRow>{t("firewall.deny.empty")}</EmptyRow>
                </TableCell>
              </TableRow>
            ) : null}
          </TableBody>
        </Table>
      </ListCard>
      <p className="text-muted-foreground px-1 text-sm">{t("firewall.deny.limits")}</p>
    </div>
  );
}
