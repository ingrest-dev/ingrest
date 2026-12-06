import { useTranslation } from "react-i18next";
import { familyLabel } from "@/lib/family";
import { RowActionsCell, RowErrorRow, RowNoteCell } from "./FwRowParts";
import { cn } from "@/lib/utils";
import { Fragment, type ReactNode } from "react";
import { ArrowDown, ArrowUp, Lock } from "lucide-react";
import type { FirewallSystemRule, Port } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import { Badge, type BadgeVariant } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { compact } from "@/components/shield/shield";
import {
  accessSources,
  effectiveFamily,
  sourceLabel,
  type FwSettings,
  type RuleAction,
  type RuleFamily,
  type RuleDraft,
  type RuleState,
} from "./fw";

type Props = {
  rules: RuleDraft[];
  settings: FwSettings;
  essentials: Port[];
  system?: FirewallSystemRule[];
  rulesetCommand?: string;
  states: Record<string, RuleState>;
  errors: Record<string, string>;
  counters?: Record<string, number>;
  accessStates?: Record<string, RuleState>;
  accessErrors?: Record<string, string>;
} & {
  onAccess?: (service: string) => void;
  onEdit?: (rule: RuleDraft) => void;
  onRemove?: (key: string) => void;
  onRestore?: (key: string) => void;
  onMove?: (index: number, delta: number) => void;
};
export default function FwRules({
  rules,
  settings,
  essentials,
  system = [],
  rulesetCommand,
  states,
  errors,
  counters,
  accessStates = {},
  accessErrors = {},
  onAccess,
  onEdit,
  onRestore,
  onMove,
  onRemove,
}: Props) {
  const { t } = useTranslation();
  const shown = settings.enabled ? system.filter((r) => !r.plumbing) : [];
  const actionVariant: Record<RuleAction, BadgeVariant> = {
    accept: "success",
    drop: "danger",
    reject: "warning",
    only: "success",
  };
  function packets(key: string) {
    if (!counters) return "…";
    return compact(counters[key] ?? 0);
  }
  const policyHits =
    settings.policy === "drop" && counters?.policy
      ? ` · ${t("firewall.packets", { n: packets("policy") })}`
      : "";
  function portLabel(r: Pick<RuleDraft, "ports" | "protocol">) {
    const proto = r.protocol === "any" ? "" : `/${r.protocol}`;
    return r.ports
      ? `${r.ports.split(",").join(", ")}${proto}`
      : r.protocol === "any"
        ? t("firewall.allPorts")
        : `${t("firewall.allPorts")}${proto}`;
  }
  return (
    <div className="flex flex-col gap-3">
      <div className="text-muted-foreground flex flex-wrap items-center gap-x-4 gap-y-1 px-1 text-xs">
        <span>
          {t("firewall.line.inbound")}{" "}
          <span className="text-foreground font-mono font-medium">{settings.policy}</span>
          {policyHits}
        </span>
        <span>
          {t("firewall.line.ping")}{" "}
          <span className="text-foreground font-mono font-medium">
            {settings.allow_ping ? "accept" : "drop"}
          </span>
        </span>
        {settings.ssh_rate ? (
          <span>
            {t("firewall.line.sshRate")}{" "}
            <span className="text-foreground font-mono font-medium">
              {settings.ssh_rate}
              /min
            </span>
          </span>
        ) : null}
        <span>{t("firewall.line.always")}</span>
        {settings.policy === "drop" ? <span>{t("firewall.line.invalid")}</span> : null}
      </div>
      <ListCard>
        <Table className="min-w-[720px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="w-9 pl-3.5" />
              <TableHead>{t("firewall.action")}</TableHead>
              <TableHead>{t("firewall.port")}</TableHead>
              <TableHead>{t("firewall.source")}</TableHead>
              <TableHead>{t("firewall.comment")}</TableHead>
              <TableHead className="text-right whitespace-nowrap">
                {t("firewall.packets24")}
              </TableHead>
              <TableHead className="w-28" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {shown.map((r) => (
              <LockedRow
                key={`${r.action}${r.match}${r.reason}`}
                action={r.action}
                match={r.match}
                family={effectiveFamily(r.family, r.sources)}
                interfaces={r.interfaces}
                sources={r.sources}
                hint={t("firewall.systemHint")}
                reason={
                  <span className="flex items-center gap-1.5">
                    <span className="truncate">{r.reason}</span>
                    {r.containers ? (
                      <Badge variant="secondary">{t("firewall.containersOnly")}</Badge>
                    ) : null}
                  </span>
                }
              />
            ))}
            {rules.map((r, i) => (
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
                    !r.removed && "cursor-pointer",
                    r.removed && "opacity-50",
                    errors[r.key] && "bg-destructive-bg/60 hover:bg-destructive-bg/60",
                    r.disabled && !r.removed && "text-muted-foreground",
                  ])}
                >
                  <TableCell className="text-muted-foreground/70 w-9 pl-3.5 text-xs tabular-nums">
                    {i + 1}
                  </TableCell>
                  <TableCell>
                    <Badge
                      variant={r.disabled ? "muted" : actionVariant[r.action]}
                      className="font-mono"
                    >
                      {r.action}
                    </Badge>
                  </TableCell>
                  <TableCell className={cn(["font-mono ", r.removed && "line-through"])}>
                    <span className="flex items-center gap-1.5">
                      {portLabel(r)}
                      <FamilyMark family={effectiveFamily(r.family, r.sources)} />
                    </span>
                  </TableCell>
                  <TableCell
                    className={cn([
                      "font-mono text-xs",
                      !r.sources.length && !r.iface && "text-muted-foreground",
                    ])}
                  >
                    <span className="flex max-w-56 min-w-0 items-center gap-1.5">
                      {r.iface ? (
                        <Badge variant="secondary" className="font-mono">
                          {r.iface}
                        </Badge>
                      ) : null}
                      {r.sources.length || !r.iface ? (
                        <span className="truncate">
                          {r.sources.length
                            ? r.sources.map((s) => sourceLabel(s, settings.lists)).join(", ")
                            : t("firewall.anySource")}
                        </span>
                      ) : null}
                    </span>
                  </TableCell>
                  <RowNoteCell comment={r.comment} disabled={r.disabled} state={states[r.key]} />
                  <TableCell className="text-muted-foreground text-right tabular-nums">
                    {r.id ? packets(`rule:${r.id}`) : "—"}
                  </TableCell>
                  <RowActionsCell
                    removed={r.removed}
                    onRestore={() => onRestore?.(r.key)}
                    onRemove={() => onRemove?.(r.key)}
                  >
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      disabled={i === 0}
                      aria-label={t("firewall.moveUp")}
                      onClick={() => {
                        onMove?.(i, -1);
                      }}
                    >
                      <ArrowUp />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      disabled={i === rules.length - 1}
                      aria-label={t("firewall.moveDown")}
                      onClick={() => {
                        onMove?.(i, 1);
                      }}
                    >
                      <ArrowDown />
                    </Button>
                  </RowActionsCell>
                </TableRow>
                <RowErrorRow error={errors[r.key]} colSpan={6} indent />
              </Fragment>
            ))}
            {!rules.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={7} className="p-0">
                  <EmptyRow>
                    {t("firewall.noRules")}
                    {". "}
                    {t("firewall.noRulesHint")}
                  </EmptyRow>
                </TableCell>
              </TableRow>
            ) : null}
            {(settings.enabled ? essentials : []).map((p, i) => {
              const sources = p.service ? accessSources(settings, p.service) : [];
              const first = essentials.findIndex((e) => e.service === p.service) === i;
              const state = p.service ? accessStates[p.service] : undefined;
              return (
                <Fragment key={`${p.protocol}${p.port}`}>
                  <LockedRow
                    action="accept"
                    match={`${p.port}/${p.protocol}`}
                    family={effectiveFamily("any", sources)}
                    interfaces={p.interfaces}
                    sources={sources.map((s) => sourceLabel(s, settings.lists))}
                    hint={
                      sources.length
                        ? t("firewall.essentialLimitedHint")
                        : p.interfaces?.length
                          ? t(
                              p.service === "public"
                                ? "firewall.essentialPublicIfaceHint"
                                : "firewall.essentialIfaceHint",
                            )
                          : t("firewall.essentialHint")
                    }
                    packets={
                      sources.length || p.interfaces?.length ? packets(`access:${p.service}`) : "—"
                    }
                    error={!!(p.service && accessErrors[p.service])}
                    onClick={p.service && onAccess ? () => onAccess(p.service) : undefined}
                    reason={
                      <span className="flex items-center gap-1.5">
                        <span className="truncate">{p.reason}</span>
                        {state ? (
                          <Badge variant="warning">{t(`firewall.states.${state}`)}</Badge>
                        ) : null}
                      </span>
                    }
                  />
                  <RowErrorRow
                    error={p.service && first ? accessErrors[p.service] : ""}
                    colSpan={6}
                    indent
                  />
                </Fragment>
              );
            })}
          </TableBody>
        </Table>
      </ListCard>
      <span className="text-muted-foreground flex items-start gap-1.5 text-sm">
        <Lock className="mt-0.5 size-3 shrink-0" />
        <span>
          {shown.length ? `${t("firewall.systemNote")} ` : ""}
          {t("firewall.essentialsNote")}
          {settings.enabled && rulesetCommand ? (
            <>
              {` ${t("firewall.fullRuleset")} `}
              <code className="font-mono text-xs">{rulesetCommand}</code>.
            </>
          ) : null}
        </span>
      </span>
    </div>
  );
}

function LockedRow({
  action,
  match,
  family,
  interfaces,
  sources,
  hint,
  reason,
  packets = "—",
  error,
  onClick,
}: {
  action: "accept" | "drop";
  match: string;
  family: RuleFamily;
  interfaces?: string[] | null;
  sources?: string[] | null;
  hint: string;
  reason: ReactNode;
  packets?: string;
  error?: boolean;
  onClick?: () => void;
}) {
  const { t } = useTranslation();
  return (
    <TableRow
      onActivate={onClick}
      className={cn([
        "text-muted-foreground h-12",
        onClick ? "cursor-pointer" : "hover:bg-transparent",
        error && "bg-destructive-bg/60 hover:bg-destructive-bg/60",
      ])}
    >
      <TableCell className="text-muted-foreground/70 w-9 pl-3.5">
        <Tooltip>
          <TooltipTrigger render={<Lock className="size-3.5" />} />
          <TooltipContent>{hint}</TooltipContent>
        </Tooltip>
      </TableCell>
      <TableCell>
        <Badge variant={action === "accept" ? "success" : "danger"} className="font-mono">
          {action}
        </Badge>
      </TableCell>
      <TableCell className="text-foreground font-mono">
        <span className="flex items-center gap-1.5">
          {match}
          <FamilyMark family={family} />
        </span>
      </TableCell>
      <TableCell className="font-mono break-all">
        {[
          interfaces?.length ? t("firewall.viaInterface", { name: interfaces.join(", ") }) : "",
          sources?.length ? sources.join(", ") : "",
        ]
          .filter(Boolean)
          .join(" · ") || t("firewall.anySource")}
      </TableCell>
      <TableCell>{reason}</TableCell>
      <TableCell className="text-right tabular-nums">{packets}</TableCell>
      <TableCell />
    </TableRow>
  );
}

function FamilyMark({ family }: { family: RuleFamily }) {
  const { t } = useTranslation();
  if (family === "any")
    return (
      <span data-slot="family" className="text-muted-foreground font-sans text-xs">
        {familyLabel(t, family)}
      </span>
    );
  return (
    <Badge data-slot="family" variant="secondary">
      {familyLabel(t, family)}
    </Badge>
  );
}
