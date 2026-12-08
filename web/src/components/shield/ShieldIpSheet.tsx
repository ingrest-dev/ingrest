import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { useState, Fragment } from "react";
import { cn } from "@/lib/utils";
import { Ban, Network } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  addFirewallEntry,
  createShieldRule,
  deleteFirewallEntry,
  deleteShieldEdgeBan,
  getShieldIp,
  type ListEntry,
  type ShieldEvent,
  type ShieldRuleItem,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { CodeBlock, CodeBlockContent, CodeBlockLine } from "@/components/kit/code-block";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatDateTime } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { countryName, eventRequest } from "./shield";

type Props = {
  ip: string | null;
  rules: ShieldRuleItem[];
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onExclude?: (value: { rule: number; site?: string; path?: string }) => void;
};
export default function ShieldIpSheet({ ip, rules, open = false, onOpenChange, onExclude }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const info = useQuery({
    queryKey: ["shield-ip", ip],
    queryFn: async () =>
      (
        await getShieldIp({
          query: {
            ip: ip!,
          },
        })
      ).data,
    enabled: open && !!ip,
  });
  const [busy, setBusy] = useState("");
  const [confirm, setConfirm] = useState<"" | "ban" | "asn">("");
  const confirmOpen = !!confirm;
  const setConfirmOpen = (v: boolean) => {
    if (!v) setConfirm("");
  };
  const ruleNames = new Map(rules.map((r) => [r.id, r.name]));
  const asnBlocked = (() => {
    const asn = String(info.data?.asn ?? "");
    return (
      !!asn &&
      rules.some(
        (r) =>
          r.action === "block" &&
          r.conditions.some((c) => c.field === "asn" && c.op === "in" && c.values.includes(asn)),
      )
    );
  })();
  const subtitle = (() => {
    const d = info.data;
    if (!d) return "";
    return (
      [d.asn ? `AS${d.asn}${d.org ? ` ${d.org}` : ""}` : "", countryName(d.country)]
        .filter(Boolean)
        .join(" · ") || t("shield.ip.noGeo")
    );
  })();
  function entryText(e?: ListEntry) {
    if (!e) return t("shield.ip.notListed");
    const parts = [
      e.cidr,
      e.comment,
      e.expires_at
        ? t("shield.ip.until", {
            at: formatDate(e.expires_at),
          })
        : t("shield.ip.permanent"),
    ];
    return parts.filter(Boolean).join(" · ");
  }
  const rows = (() => {
    const d = info.data;
    if (!d) return [];
    const last = d.events.find((e) => e.source === "web" && e.uri);
    return [
      {
        k: t("shield.ip.country"),
        v: d.country ? `${countryName(d.country)} (${d.country})` : "—",
      },
      {
        k: "ASN",
        v: d.asn ? `AS${d.asn}${d.org ? ` · ${d.org}` : ""}` : "—",
      },
      {
        k: "Allowlist",
        v: entryText(d.allowlisted),
      },
      {
        k: "Blocklist",
        v: entryText(d.banned),
      },
      ...(d.edge_bans ?? []).map((b) => ({
        k: t("shield.ip.edge"),
        v: [
          b.cidr,
          b.reason,
          b.sites.length ? t("shield.ip.edgeSites", { sites: b.sites.join(", ") }) : "",
          t("shield.ip.until", { at: formatDateTime(b.expires_at) }),
        ]
          .filter(Boolean)
          .join(" · "),
      })),
      ...(last?.user_agent
        ? [
            {
              k: "User-Agent",
              v: last.user_agent,
            },
          ]
        : []),
      ...(last?.ja4
        ? [
            {
              k: "JA4",
              v: last.tls ? `${last.ja4} · ${tx(`shield.tlsFamilies.${last.tls}`)}` : last.ja4,
            },
          ]
        : []),
    ];
  })();
  function codeTone(e: ShieldEvent) {
    if (e.log_only) return "text-muted-foreground";
    if (e.action === "limit") return "text-warning-fg";
    if (e.action === "allow") return "text-success";
    return "text-destructive";
  }
  function wafRules(e: ShieldEvent) {
    if (e.action !== "waf" || !e.detail) return [];
    return e.detail.split("\n").map((line) => {
      const [id = "", ...rest] = line.split(" ");
      return {
        id: Number(id),
        text: rest.join(" "),
      };
    });
  }
  function exclude(e: ShieldEvent, rule: number) {
    onExclude?.({
      rule,
      site: e.site,
      path: (e.uri ?? "").split("?")[0] || undefined,
    });
  }
  async function run(key: string, fn: () => Promise<unknown>, message: string) {
    setBusy(key);
    try {
      await fn();
      setConfirm("");
      notifySuccess(message);
      await qc.invalidateQueries({
        queryKey: ["shield-ip"],
      });
      await qc.invalidateQueries({
        queryKey: ["shield-overview"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  function toggleAllow() {
    const d = info.data!;
    if (d.allowlisted) {
      const id = d.allowlisted.id;
      return run(
        "allow",
        () =>
          withSudo(() =>
            deleteFirewallEntry({
              path: {
                set: "allowlist",
                id,
              },
            }),
          ),
        t("shield.ip.unallowed", {
          ip: d.ip,
        }),
      );
    }
    return run(
      "allow",
      () =>
        withSudo(() =>
          addFirewallEntry({
            path: {
              set: "allowlist",
            },
            body: {
              cidr: d.ip,
              comment: t("shield.ip.comment"),
            },
          }),
        ),
      t("shield.ip.allowed", {
        ip: d.ip,
      }),
    );
  }
  function toggleBan() {
    const d = info.data!;
    if (d.banned) {
      const id = d.banned.id;
      return run(
        "ban",
        () =>
          withSudo(() =>
            deleteFirewallEntry({
              path: {
                set: "blocklist",
                id,
              },
            }),
          ),
        t("shield.ip.unbanned", {
          ip: d.ip,
        }),
      );
    }
    return run(
      "ban",
      () =>
        withSudo(() =>
          addFirewallEntry({
            path: {
              set: "blocklist",
            },
            body: {
              cidr: d.ip,
              comment: t("shield.ip.comment"),
              ttl: 86400,
            },
          }),
        ),
      t("shield.ip.banned", {
        ip: d.ip,
      }),
    );
  }
  function unbanEdge() {
    const d = info.data!;
    return run(
      "edge",
      () =>
        withSudo(() =>
          Promise.all((d.edge_bans ?? []).map((b) => deleteShieldEdgeBan({ path: { id: b.id } }))),
        ),
      t("shield.ip.edgeUnbanned", {
        ip: d.ip,
      }),
    );
  }
  function blockAsn() {
    const d = info.data!;
    const asn = String(d.asn);
    return run(
      "asn",
      () =>
        createShieldRule({
          body: {
            name: t("shield.ip.asnRule", {
              asn: `AS${asn}`,
              org: d.org ?? "",
            })
              .trim()
              .slice(0, 80),
            action: "block",
            conditions: [
              {
                field: "asn",
                op: "in",
                values: [asn],
              },
            ],
          },
        }),
      t("shield.ip.asnBlocked", {
        asn: `AS${asn}`,
      }),
    );
  }
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle className="font-mono">{ip}</SheetTitle>
            <SheetDescription>{subtitle || "…"}</SheetDescription>
          </SheetHeader>
          <SheetBody>
            {info.isError ? (
              <SheetSection>
                <ErrorAlert>{describeError(info.error)}</ErrorAlert>
              </SheetSection>
            ) : info.isPending ? (
              <SheetSection>
                <Skeleton className="h-44 rounded-lg" />
                <Skeleton className="h-32 rounded-lg" />
              </SheetSection>
            ) : (
              info.data && (
                <>
                  <SheetSection>
                    <dl className="divide-y rounded-lg border text-xs">
                      {rows.map((r) => (
                        <div
                          key={r.k}
                          className="grid grid-cols-[7rem_minmax(0,1fr)] gap-3 px-3 py-2"
                        >
                          <dt className="text-muted-foreground">{r.k}</dt>
                          <dd className="font-mono text-xs leading-5 break-all">{r.v}</dd>
                        </div>
                      ))}
                    </dl>
                  </SheetSection>
                  <SheetSection
                    title={t("shield.ip.events", { n: info.data.events.length })}
                    className="gap-3"
                  >
                    {!info.data.events.length ? (
                      <p className="text-muted-foreground text-sm">{t("shield.ip.noEvents")}</p>
                    ) : (
                      <CodeBlock>
                        <CodeBlockContent className="text-xs">
                          {info.data.events.map((e) => (
                            <Fragment key={e.id}>
                              <CodeBlockLine
                                title={e.rule_id ? ruleNames.get(e.rule_id) : e.detail}
                              >
                                <span className="text-muted-foreground mr-[1ch]">
                                  {formatDateTime(e.at, {
                                    year: false,
                                  })}
                                </span>
                                <span className={cn([codeTone(e), "mr-[1ch]"])}>
                                  {e.status || e.action}
                                </span>{" "}
                                {e.host ? `${e.host}` : ""}
                                {eventRequest(e, ruleNames)}
                              </CodeBlockLine>
                              {wafRules(e).map((r) => (
                                <CodeBlockLine key={`${e.id}-${r.id}`} className="pl-7">
                                  <span className="text-muted-foreground mr-[1ch]">{r.id}</span>
                                  <span title={r.text}>{r.text}</span>
                                  {r.id > 0 && (
                                    <TextButton
                                      muted
                                      onClick={() => {
                                        exclude(e, r.id);
                                      }}
                                      className="ml-2"
                                    >
                                      {t("shield.waf.excludeRule")}
                                    </TextButton>
                                  )}
                                </CodeBlockLine>
                              ))}
                            </Fragment>
                          ))}
                        </CodeBlockContent>
                      </CodeBlock>
                    )}
                  </SheetSection>
                </>
              )
            )}
          </SheetBody>
          {info.data && (
            <SheetFooter>
              <Button
                variant="outline"
                disabled={!!busy}
                onClick={() => void toggleAllow()}
                className="mr-auto"
              >
                {busy === "allow" && <Spinner />}
                {info.data.allowlisted ? t("shield.ip.unallow") : t("shield.ip.allow")}
              </Button>
              {!!info.data.asn && !asnBlocked && (
                <Button
                  variant="outline"
                  disabled={!!busy}
                  onClick={() => {
                    setConfirm("asn");
                  }}
                >
                  <Network />
                  {t("shield.ip.blockAsn")}
                </Button>
              )}
              {!!info.data.edge_bans?.length && (
                <Button variant="outline" disabled={!!busy} onClick={() => void unbanEdge()}>
                  {busy === "edge" && <Spinner />}
                  {t("shield.ip.unbanEdge")}
                </Button>
              )}
              {info.data.banned ? (
                <Button variant="outline" disabled={!!busy} onClick={() => void toggleBan()}>
                  {busy === "ban" && <Spinner />}
                  {t("shield.ip.unban")}
                </Button>
              ) : (
                !info.data.allowlisted && (
                  <Button
                    variant="outline"
                    disabled={!!busy}
                    onClick={() => {
                      setConfirm("ban");
                    }}
                  >
                    <Ban />
                    {t("shield.ip.ban")}
                  </Button>
                )
              )}
            </SheetFooter>
          )}
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={setConfirmOpen}
        icon={confirm === "asn" ? Network : Ban}
        title={
          confirm === "asn"
            ? t("shield.ip.asnConfirm", {
                asn: `AS${info.data?.asn}`,
              })
            : t("shield.ip.banConfirm", {
                ip: ip ?? "",
              })
        }
        message={
          confirm === "asn"
            ? t("shield.ip.asnConfirmHint", {
                org: info.data?.org || "—",
              })
            : t("shield.ip.banConfirmHint")
        }
        action={confirm === "asn" ? t("shield.ip.blockAsn") : t("shield.ip.ban")}
        busy={!!busy}
        onConfirm={() => {
          void (confirm === "asn" ? blockAsn() : toggleBan());
        }}
      />
    </>
  );
}
