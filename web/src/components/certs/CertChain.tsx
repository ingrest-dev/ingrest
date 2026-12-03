import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { ChevronRight, Copy, ShieldCheck } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { getCertificateChain, type CertChainItem } from "@/api/gen";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDate } from "@/composables/datetime";
import { copyText, describeError } from "@/composables/feedback";

type Props = {
  id: string;
  version: string;
  enabled?: boolean;
};
export default function CertChain({ id, version, enabled = true }: Props) {
  const { t } = useTranslation();
  const [opened, setOpened] = useState<number>();
  const chain = useQuery({
    queryKey: ["certificate-chain", id, version],
    queryFn: async () =>
      (
        await getCertificateChain({
          path: {
            id: id,
          },
        })
      ).data,
    enabled,
  });
  function commonName(dn: string) {
    return /CN=([^,]+)/.exec(dn)?.[1] ?? dn;
  }
  function role(c: CertChainItem, i: number) {
    if (i === 0) return t("certs.chain.leaf");
    return c.self_signed ? t("certs.chain.root") : t("certs.chain.intermediate");
  }
  function copy(text: string) {
    return copyText(text);
  }
  function rows(c: CertChainItem) {
    const out: {
      k: string;
      v: string;
      mono?: boolean;
    }[] = [
      {
        k: t("certs.chain.subject"),
        v: c.subject,
        mono: true,
      },
      {
        k: t("certs.issuer"),
        v: c.issuer,
        mono: true,
      },
      {
        k: t("certs.validity"),
        v: `${formatDate(c.not_before)} → ${formatDate(c.not_after)}`,
      },
      {
        k: t("certs.keyType"),
        v: `${c.key} · ${c.signature}`,
      },
      {
        k: t("certs.serial"),
        v: c.serial,
        mono: true,
      },
      {
        k: "SHA-256",
        v: c.sha256.match(/.{2}/g)?.join(":") ?? c.sha256,
        mono: true,
      },
    ];
    if (c.names.length)
      out.splice(1, 0, {
        k: t("certs.domainsLabel"),
        v: c.names.join(", "),
        mono: true,
      });
    if (c.ocsp?.length)
      out.push({
        k: "OCSP",
        v: c.ocsp.join(", "),
        mono: true,
      });
    if (c.crl?.length)
      out.push({
        k: "CRL",
        v: c.crl.join(", "),
        mono: true,
      });
    return out;
  }
  return (
    <section className="flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-sm font-semibold">{t("certs.chain.title")}</h3>
        {chain.data?.trusted && (
          <span className="text-success flex items-center gap-1 text-xs">
            <ShieldCheck className="size-3.5" />
            {t("certs.chain.trusted")}
          </span>
        )}
      </div>
      {chain.isPending ? (
        <Skeleton className="h-24" />
      ) : chain.isError ? (
        <ErrorAlert>{describeError(chain.error)}</ErrorAlert>
      ) : (
        chain.data && (
          <>
            {chain.data.error && (
              <p className="text-muted-foreground text-sm break-words">
                {chain.data.items.length
                  ? t("certs.chain.untrusted", {
                      error: chain.data.error,
                    })
                  : chain.data.error}
              </p>
            )}
            {chain.data.items.length > 0 && (
              <div className="divide-y rounded-lg border">
                {chain.data.items.map((c, i) => (
                  <Collapsible
                    key={c.sha256}
                    open={opened === i}
                    onOpenChange={(v) => {
                      setOpened(v ? i : undefined);
                    }}
                  >
                    <CollapsibleTrigger className="hover:bg-muted/50 flex w-full items-center gap-2.5 px-3 py-2 text-left text-xs">
                      <ChevronRight
                        className={cn(
                          "text-muted-foreground size-3.5 shrink-0 transition-transform",
                          opened === i && "rotate-90",
                        )}
                      />
                      <span
                        className="min-w-0 flex-1 truncate font-medium"
                        style={{ paddingLeft: `${i * 10}px` }}
                      >
                        {commonName(c.subject) || c.names[0]}
                      </span>
                      {!c.in_file && <Badge variant="outline">{t("certs.chain.store")}</Badge>}
                      <span className="text-muted-foreground shrink-0 text-xs">{role(c, i)}</span>
                    </CollapsibleTrigger>
                    <CollapsibleContent>
                      <dl className="bg-muted/30 border-t text-xs">
                        {rows(c).map((r) => (
                          <div
                            key={r.k}
                            className="grid grid-cols-[7rem_minmax(0,1fr)] gap-3 px-3 py-1.5"
                          >
                            <dt className="text-muted-foreground">{r.k}</dt>
                            <dd
                              className={cn("break-all", r.mono && "font-mono text-xs leading-5")}
                            >
                              {r.v}
                            </dd>
                          </div>
                        ))}
                        <div className="flex justify-end px-3 pt-1 pb-2">
                          <Button
                            variant="outline"
                            size="sm"
                            onClick={() => {
                              void copy(c.pem);
                            }}
                          >
                            <Copy />
                            {t("certs.chain.copyPem")}
                          </Button>
                        </div>
                      </dl>
                    </CollapsibleContent>
                  </Collapsible>
                ))}
              </div>
            )}
          </>
        )
      )}
    </section>
  );
}
