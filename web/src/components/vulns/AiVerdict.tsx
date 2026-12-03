import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { cn } from "@/lib/utils";
import { CircleAlert, Sparkles } from "lucide-react";
import type { VulnAiSignal, VulnAiVerdict } from "@/api/gen";
import { Item, ItemContent, ItemDescription, ItemMedia, ItemTitle } from "@/components/ui/item";

type Props = {
  verdict: VulnAiVerdict;
  className?: string;
};
export default function AiVerdict({ verdict, className }: Props) {
  const { t } = useTranslation();
  const pct = (n: number) => Math.round(n * 100);
  function needs(s: VulnAiSignal) {
    const i = s.attack.indexOf(Math.max(...s.attack));
    return `${tx(`vulns.ai.needs.l${i}`)} ${pct(s.attack[i]!)}%`;
  }
  return (
    <Item variant="outline" size="sm" className={cn("items-start", className)}>
      <ItemMedia variant="icon" className={cn(verdict.error ? "text-destructive-fg" : "")}>
        {verdict.error ? <CircleAlert /> : <Sparkles />}
      </ItemMedia>
      <ItemContent className="gap-1">
        <ItemTitle className="flex flex-wrap items-baseline gap-x-2">
          {verdict.error ? (
            t("vulns.ai.failed")
          ) : (
            <>
              {t(`vulns.action.${verdict.action}`)}{" "}
              <span className="text-muted-foreground text-xs font-normal tabular-nums">
                {t("vulns.ai.confidence", { n: pct(verdict.confidence) })}
              </span>
              {verdict.applied ? (
                <span className="text-warning-fg text-xs font-normal">{t("vulns.ai.applied")}</span>
              ) : null}
            </>
          )}
        </ItemTitle>
        {verdict.error || verdict.reasoning ? (
          <ItemDescription className="line-clamp-none text-pretty">
            {verdict.error ? (
              verdict.error
            ) : (
              <>
                {verdict.reasoning}{" "}
                {verdict.conditions ? (
                  <span className="mt-1 block">
                    {t("vulns.ai.conditions")}
                    {": "}
                    {verdict.conditions}
                  </span>
                ) : null}
              </>
            )}
          </ItemDescription>
        ) : null}
        {!verdict.error && verdict.signals?.length ? (
          <ul className="mt-0.5 flex flex-col gap-1">
            {verdict.signals.map((s) => (
              <li key={s.vuln} className="flex flex-wrap items-baseline gap-x-2 text-xs">
                <span className="font-mono font-medium">{s.vuln}</span>
                <span
                  className={cn([
                    "tabular-nums",
                    s.risk >= 0.5 ? "text-foreground font-medium" : "text-muted-foreground",
                  ])}
                >
                  {t("vulns.ai.risk", { n: pct(s.risk) })}
                </span>
                <span className="text-muted-foreground">
                  {t("vulns.ai.runs", { n: pct(s.runs) })}
                  {" · "}
                  {needs(s)}
                </span>
              </li>
            ))}
          </ul>
        ) : null}
        <span className="text-muted-foreground font-mono text-xs">{verdict.model}</span>
      </ItemContent>
    </Item>
  );
}
