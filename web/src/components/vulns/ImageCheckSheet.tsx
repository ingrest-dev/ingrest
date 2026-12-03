import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";
import type { VulnImageCheck } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate } from "@/composables/datetime";
import { checkResultTone, checkSummary, severityDot } from "./vulns";
import StatusBadge from "@/components/StatusBadge";

type Props = {
  check?: VulnImageCheck;
} & { open: boolean; onOpenChange?: (value: boolean) => void };
export default function ImageCheckSheet({ check, open, onOpenChange }: Props) {
  const { t } = useTranslation();
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        {check ? (
          <>
            <SheetHeader>
              <SheetTitle className="font-mono text-sm break-all">{check.image}</SheetTitle>
              <SheetDescription>
                {[t(`vulns.images.checks.kind.${check.kind}`), check.subject, formatDate(check.at)]
                  .filter(Boolean)
                  .join(" · ")}
              </SheetDescription>
            </SheetHeader>
            <SheetBody>
              <SheetSection title={t("vulns.images.checks.result")}>
                <div className="flex flex-wrap items-center gap-2 text-xs">
                  <StatusBadge tone={checkResultTone[check.result]}>
                    {t(`vulns.images.result.${check.result}`)}
                  </StatusBadge>
                  <span className="text-muted-foreground min-w-0 break-words">
                    {checkSummary(tx, check)}
                  </span>
                </div>
              </SheetSection>
              {check.kind === "gate" ? (
                <SheetSection title={t("vulns.images.checks.findings")} className="px-0 pb-0">
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>{t("vulns.images.checks.advisory")}</TableHead>
                        <TableHead>{t("vulns.images.checks.package")}</TableHead>
                        <TableHead>{t("vulns.images.checks.fix")}</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {check.findings.map((f) => (
                        <TableRow key={f.vuln_id + f.pkg}>
                          <TableCell className="text-xs whitespace-nowrap">
                            <span
                              className={cn([
                                "mr-1.5 inline-block size-1.5 rounded-full",
                                severityDot[f.severity],
                              ])}
                            />
                            {f.vuln_id}
                            {f.kev ? (
                              <span className="text-destructive-fg ml-1.5 font-medium">KEV</span>
                            ) : null}
                          </TableCell>
                          <TableCell className="font-mono text-xs">
                            {f.pkg} {f.version}
                          </TableCell>
                          <TableCell className="text-muted-foreground font-mono text-xs">
                            {f.fixed_version
                              ? `→ ${f.fixed_version}`
                              : t("vulns.images.checks.noFix")}
                          </TableCell>
                        </TableRow>
                      ))}
                      {!check.findings.length ? (
                        <TableRow>
                          <TableCell colSpan={3}>
                            <EmptyRow>{t("vulns.images.checks.clean")}</EmptyRow>
                          </TableCell>
                        </TableRow>
                      ) : null}
                    </TableBody>
                  </Table>
                </SheetSection>
              ) : null}
            </SheetBody>
          </>
        ) : null}
      </SheetContent>
    </Sheet>
  );
}
