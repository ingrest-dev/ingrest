import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { Ban, Box, Cpu, Globe, Lock, ShieldCheck } from "lucide-react";
import type { Exposure } from "@/api/gen";
import { familyGroups, listenParts } from "./fw";
import ListCard from "@/components/ListCard";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import type { Rule } from "@/api/gen";
import { tx } from "@/i18n";

type Props = {
  items?: Exposure[];
  loading: boolean;
  error?: string;
  rules: Rule[];
};
export default function FwExposure({ items, loading, error, rules }: Props) {
  const { t } = useTranslation();
  const statusIcon = {
    public: Globe,
    restricted: ShieldCheck,
    blocked: Ban,
    local: Lock,
  };
  function statusClass(e: Exposure, status: Exposure["status"]) {
    if (status === "public")
      return e.container ? "text-warning-fg font-medium" : "text-foreground font-medium";
    return "text-muted-foreground";
  }
  function via(id: string) {
    const i = rules.findIndex((r) => r.id === id);
    if (i >= 0) return t("firewall.ruleN", { n: i + 1 });
    return tx(`firewall.via.${id}`);
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-muted-foreground px-1 text-sm text-pretty">{t("firewall.exposureHint")}</p>
      {loading ? (
        <Skeleton className="h-40 rounded-lg" />
      ) : error ? (
        <p className="text-destructive-fg text-sm">{error}</p>
      ) : (
        <ListCard>
          <Table className="min-w-[680px]">
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">{t("firewall.owner")}</TableHead>
                <TableHead>{t("firewall.publication")}</TableHead>
                <TableHead>{t("firewall.reach")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {(items ?? []).map((e) => (
                <TableRow key={`${e.protocol}${e.port}`}>
                  <TableCell className="pl-4">
                    <span className="flex items-center gap-2 text-xs font-medium">
                      <Dynamic
                        is={e.container ? Box : Cpu}
                        className="text-foreground/80 size-3.5 shrink-0"
                      />{" "}
                      {e.container ?? e.process ?? "—"}
                    </span>
                  </TableCell>
                  <TableCell className="font-mono">
                    {e.port}/{e.protocol}
                    {e.target ? (
                      <span className="text-muted-foreground">
                        {" → "}
                        {e.target}
                      </span>
                    ) : null}
                    <span className="text-muted-foreground flex flex-col text-xs">
                      {e.listeners.map((l) => (
                        <span key={l.address} data-slot="listen" className="truncate">
                          {listenParts(l, t("firewall.allInterfaces")).join(" · ")}
                        </span>
                      ))}
                    </span>
                  </TableCell>
                  <TableCell>
                    <span className="flex flex-col gap-1">
                      {familyGroups(e).map((g) => (
                        <span
                          key={g.families.join()}
                          className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs"
                        >
                          <span
                            className={cn(["flex items-center gap-1.5", statusClass(e, g.status)])}
                          >
                            <Dynamic is={statusIcon[g.status]} className="size-3.5 shrink-0" />
                            {t(`firewall.statuses.${g.status}`)}
                          </span>
                          {g.status !== "local" ? (
                            <span className="text-muted-foreground">{via(g.via)}</span>
                          ) : null}
                          <span className="text-muted-foreground">{g.families.join(" · ")}</span>
                        </span>
                      ))}
                    </span>
                  </TableCell>
                </TableRow>
              ))}
              {!items?.length ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={3} className="p-0">
                    <EmptyRow>{t("firewall.noPorts")}</EmptyRow>
                  </TableCell>
                </TableRow>
              ) : null}
            </TableBody>
          </Table>
        </ListCard>
      )}
    </div>
  );
}
