import { useTranslation } from "react-i18next";
import { useState, type ComponentProps, type ReactNode } from "react";
import { cn } from "@/lib/utils";
import { useQueryClient } from "@tanstack/react-query";
import { setShieldRuleEnabled, type ShieldRuleItem } from "@/api/gen";
import { actionLabel, actionTones, exprOf } from "@/components/shield/shield";
import { Badge } from "@/components/kit/badge";
import { Switch } from "@/components/ui/switch";
import { TableCell, TableRow } from "@/components/kit/table";
import { notifyError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

type Props = {
  rule: ShieldRuleItem;
  hits?: string;
  scope?: string;
  onOpen?: () => void;
  lead?: ReactNode;
} & Omit<ComponentProps<typeof TableRow>, "onClick">;
export default function ShieldRuleRow({
  rule,
  hits,
  scope,
  onOpen,
  lead,
  className,
  ...rest
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [busy, setBusy] = useState(false);
  const key = queries.shield().queryKey;
  function patch(disabled: boolean | undefined) {
    qc.setQueryData(
      key,
      (old) =>
        old && {
          ...old,
          rules: old.rules.map((x) =>
            x.id === rule.id
              ? {
                  ...x,
                  disabled,
                }
              : x,
          ),
        },
    );
  }
  async function toggle(enabled: boolean) {
    const prev = rule.disabled;
    setBusy(true);
    patch(!enabled);
    try {
      await withSudo(() =>
        setShieldRuleEnabled({
          path: {
            id: rule.id,
          },
          body: {
            enabled,
          },
        }),
      );
    } catch (err) {
      patch(prev);
      notifyError(err);
    } finally {
      setBusy(false);
    }
    await qc.invalidateQueries({
      queryKey: key,
    });
  }
  return (
    <TableRow
      {...rest}
      onActivate={onOpen}
      className={cn(["cursor-pointer", rule.disabled && "opacity-50", className])}
    >
      {lead}
      <TableCell className="max-w-0 w-full text-sm">
        <div className="flex min-w-0 flex-col gap-0.5">
          <span className="flex min-w-0 items-center gap-1.5 font-medium">
            <span className="truncate">{rule.name}</span>
            {scope && (
              <Badge variant={rule.sites?.length ? "muted" : "outline"} className="shrink-0">
                {scope}
              </Badge>
            )}
            {rule.managed && (
              <Badge variant="outline" className="shrink-0">
                {t("shield.managed")}
              </Badge>
            )}
            {rule.log_only && (
              <Badge variant="secondary" className="shrink-0">
                {t("shield.logOnly")}
              </Badge>
            )}
            {rule.inactive && (
              <Badge variant="warning" className="shrink-0">
                {rule.inactive === "orphaned"
                  ? t("shield.noSites")
                  : rule.inactive === "fingerprints"
                    ? t("shield.noFingerprints")
                    : t("shield.noGeoip")}
              </Badge>
            )}
          </span>
          <code className="text-muted-foreground truncate font-mono text-xs">{exprOf(rule)}</code>
        </div>
      </TableCell>
      {hits !== undefined && (
        <TableCell className="text-muted-foreground hidden text-right text-xs tabular-nums sm:table-cell">
          {hits}
        </TableCell>
      )}
      <TableCell className="w-0">
        <span
          className={cn([
            "inline-flex h-5.5 items-center rounded-md px-2 text-xs font-medium whitespace-nowrap",
            actionTones[rule.action],
          ])}
        >
          {actionLabel(rule)}
        </span>
      </TableCell>
      <TableCell className="w-14">
        <Switch
          checked={!rule.disabled}
          aria-label={t("shield.ruleEnabled")}
          disabled={busy}
          onClick={(e) => {
            e.stopPropagation();
          }}
          onCheckedChange={(v) => void toggle(v)}
        />
      </TableCell>
    </TableRow>
  );
}
