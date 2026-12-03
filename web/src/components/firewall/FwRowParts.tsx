import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { RotateCcw, Trash2 } from "lucide-react";
import { Badge } from "@/components/kit/badge";
import { TableCell, TableRow } from "@/components/kit/table";
import { Button } from "@/components/ui/button";
import type { RuleState } from "./fw";

export function RowNoteCell({
  comment,
  disabled,
  state,
}: {
  comment: string;
  disabled?: boolean;
  state: RuleState;
}) {
  const { t } = useTranslation();
  return (
    <TableCell className="text-foreground/90">
      <span className="flex items-center gap-1.5">
        <span className="truncate">{comment}</span>
        {disabled ? <Badge variant="secondary">{t("firewall.ruleOff")}</Badge> : null}
        {state ? (
          <Badge variant={state === "removed" ? "danger" : "warning"}>
            {t(`firewall.states.${state}`)}
          </Badge>
        ) : null}
      </span>
    </TableCell>
  );
}

export function RowActionsCell({
  removed,
  onRestore,
  onRemove,
  children,
}: {
  removed?: boolean;
  onRestore: () => void;
  onRemove: () => void;
  children?: ReactNode;
}) {
  const { t } = useTranslation();
  return (
    <TableCell
      onClick={(e) => {
        e.stopPropagation();
      }}
      className="pr-3 text-right whitespace-nowrap"
    >
      {removed ? (
        <Button variant="ghost" size="sm" onClick={onRestore}>
          <RotateCcw />
          {t("firewall.undo")}
        </Button>
      ) : (
        <>
          {children}
          <Button variant="ghost" size="icon-sm" aria-label={t("common.delete")} onClick={onRemove}>
            <Trash2 />
          </Button>
        </>
      )}
    </TableCell>
  );
}

export function RowErrorRow({
  error,
  colSpan,
  indent,
}: {
  error?: string;
  colSpan: number;
  indent?: boolean;
}) {
  if (!error) return null;
  return (
    <TableRow className="bg-destructive-bg/60 hover:bg-destructive-bg/60">
      {indent ? <TableCell /> : null}
      <TableCell
        colSpan={colSpan}
        className="text-destructive-fg pt-0 font-mono text-xs whitespace-pre-wrap"
      >
        {error}
      </TableCell>
    </TableRow>
  );
}
