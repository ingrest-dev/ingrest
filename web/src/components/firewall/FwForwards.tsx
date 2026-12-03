import { useTranslation } from "react-i18next";
import { RowActionsCell, RowErrorRow, RowNoteCell } from "./FwRowParts";
import { cn } from "@/lib/utils";
import { Fragment } from "react";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import { Badge } from "@/components/kit/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { forwardTarget, type ForwardDraft, type RuleState } from "./fw";

type Props = {
  forwards: ForwardDraft[];
  states: Record<string, RuleState>;
  errors: Record<string, string>;
} & {
  onEdit?: (forward: ForwardDraft) => void;
  onRemove?: (key: string) => void;
  onRestore?: (key: string) => void;
};
export default function FwForwards({
  forwards,
  states,
  errors,
  onEdit,
  onRestore,
  onRemove,
}: Props) {
  const { t } = useTranslation();
  return (
    <div className="flex flex-col gap-3">
      <p className="text-muted-foreground px-1 text-sm">{t("firewall.forward.note")}</p>
      <ListCard>
        <Table className="min-w-[640px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>{t("firewall.port")}</TableHead>
              <TableHead>{t("firewall.forward.target")}</TableHead>
              <TableHead>{t("firewall.comment")}</TableHead>
              <TableHead className="w-20" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {forwards.map((f) => (
              <Fragment key={f.key}>
                <TableRow
                  onActivate={
                    f.removed || !onEdit
                      ? undefined
                      : () => {
                          onEdit(f);
                        }
                  }
                  className={cn([
                    "",
                    !f.removed && "cursor-pointer",
                    f.removed && "opacity-50",
                    errors[f.key] && "bg-destructive-bg/60 hover:bg-destructive-bg/60",
                    f.disabled && !f.removed && "text-muted-foreground",
                  ])}
                >
                  <TableCell className={cn(["font-mono", f.removed && "line-through"])}>
                    <span className="flex items-center gap-1.5">
                      {f.port}/{f.protocol}{" "}
                      {f.iface ? <Badge variant="secondary">{f.iface}</Badge> : null}
                    </span>
                  </TableCell>
                  <TableCell className="font-mono">{forwardTarget(f)}</TableCell>
                  <RowNoteCell comment={f.comment} disabled={f.disabled} state={states[f.key]} />
                  <RowActionsCell
                    removed={f.removed}
                    onRestore={() => onRestore?.(f.key)}
                    onRemove={() => onRemove?.(f.key)}
                  />
                </TableRow>
                <RowErrorRow error={errors[f.key]} colSpan={4} />
              </Fragment>
            ))}
            {!forwards.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={4} className="p-0">
                  <EmptyRow>{t("firewall.forward.empty")}</EmptyRow>
                </TableCell>
              </TableRow>
            ) : null}
          </TableBody>
        </Table>
      </ListCard>
    </div>
  );
}
