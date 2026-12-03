import { type ElementType, useState } from "react";
import { useTranslation } from "react-i18next";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import {
  CircleAlert,
  CircleCheck,
  CircleDashed,
  CircleX,
  RefreshCw,
  TriangleAlert,
} from "lucide-react";
import { checkSiteDns, type DnsCheck, type DnsCheckResult } from "@/api/gen";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { describeError } from "@/composables/feedback";

type Props = {
  domains: string[];
} & {
  result?: DnsCheckResult & {
    key: string;
  };
  onResultChange?: (
    value: DnsCheckResult & {
      key: string;
    },
  ) => void;
};
export default function DnsCheck({ domains, result, onResultChange }: Props) {
  const { t } = useTranslation();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const key = domains.join(",");
  const current = result?.key === key ? result : undefined;
  const icons: Record<DnsCheck["status"], ElementType> = {
    ok: CircleCheck,
    local: TriangleAlert,
    other: CircleX,
    missing: CircleX,
    wildcard: CircleDashed,
  };
  const tones: Record<DnsCheck["status"], string> = {
    ok: "text-success",
    local: "text-warning-fg",
    other: "text-destructive-fg",
    missing: "text-destructive-fg",
    wildcard: "text-muted-foreground",
  };
  async function run() {
    if (!domains.length) return;
    setBusy(true);
    setError("");
    const k = key;
    try {
      const { data } = await checkSiteDns({
        body: {
          domains: domains,
        },
      });
      onResultChange?.({
        ...data,
        key: k,
      });
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="flex flex-col gap-2 rounded-lg border p-3">
      <div className="flex items-start gap-2">
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="text-sm font-medium">{t("sites.dns.title")}</span>
          <span className="text-muted-foreground text-sm">{t("sites.dns.hint")}</span>
        </span>
        <Button type="button" variant="outline" disabled={busy || !domains.length} onClick={run}>
          {busy ? <Spinner swap /> : <RefreshCw />}
          {current ? t("sites.dns.again") : t("sites.dns.check")}
        </Button>
      </div>
      {error && (
        <p className="text-destructive-fg flex items-start gap-1.5 text-sm">
          <CircleAlert className="mt-px size-3.5 shrink-0" />
          {error}
        </p>
      )}
      {current && (
        <ul className="flex flex-col gap-1.5 border-t pt-2">
          {current.items.map((d) => (
            <li key={d.domain} className="flex items-start gap-2 text-xs">
              <Dynamic
                is={icons[d.status]}
                className={cn(["mt-0.5 size-4 shrink-0", tones[d.status]])}
              />
              <span className="flex min-w-0 flex-col">
                <span className="font-mono text-xs">
                  {d.domain}
                  {d.addresses.length > 0 && (
                    <>
                      {" → "}
                      {d.addresses.join(", ")}
                    </>
                  )}
                </span>
                <span className="text-muted-foreground text-xs break-words">
                  {t(`sites.dns.status.${d.status}`)}
                  {d.cname && (
                    <>
                      {" · CNAME "}
                      {d.cname}
                    </>
                  )}
                </span>
              </span>
            </li>
          ))}
          {current.local.length > 0 &&
            current.items.some((d) => d.status !== "ok" && d.status !== "wildcard") && (
              <li className="text-muted-foreground pl-6 text-xs">
                {t("sites.dns.local", {
                  list: current.local.join(", "),
                })}
              </li>
            )}
        </ul>
      )}
    </div>
  );
}
