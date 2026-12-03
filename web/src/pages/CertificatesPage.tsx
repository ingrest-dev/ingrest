import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  BadgeCheck,
  CalendarClock,
  CircleX,
  Hand,
  Lock,
  LockOpen,
  Plus,
  RefreshCw,
  Settings,
  TriangleAlert,
  Upload,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import {
  getCertificateSettings,
  listDnsProviders,
  renewCertificate,
  type Certificate,
  type Credential,
} from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import CertDetailSheet from "@/components/certs/CertDetailSheet";
import CertIssueSheet from "@/components/certs/CertIssueSheet";
import CertUploadSheet from "@/components/certs/CertUploadSheet";
import CredentialSheet from "@/components/certs/CredentialSheet";
import CertSettingsSheet from "@/components/certs/CertSettingsSheet";
import {
  caName,
  certDays,
  certDomains,
  certTitle,
  certTone,
  challengeLabel,
  initials,
  keyLabels,
  lifetimeDays,
} from "@/components/certs/cert";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { queries } from "@/queries";
import StatusBadge from "@/components/StatusBadge";
import SearchInput from "@/components/SearchInput";

type Filter = "all" | "issues" | "acme" | "manual";
type Tab = "certs" | "dns" | "cas";
type Props = Record<string, never>;
export default function CertificatesPage(_props: Props) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const certs = useQuery(queries.certificates());
  const credentials = useQuery(queries.dnsCredentials());
  const providers = useQuery({
    queryKey: ["dns-providers"],
    queryFn: async () => (await listDnsProviders()).data.items,
    staleTime: Infinity,
  });
  const settings = useQuery({
    queryKey: ["certificate-settings"],
    queryFn: async () => (await getCertificateSettings()).data,
  });
  const sites = useQuery(queries.sites());
  const tab = (() => {
    const key = route.hash.slice(1) as Tab;
    return ["certs", "dns", "cas"].includes(key) ? key : "certs";
  })();
  const setTab = (v: string) => router.patch({}, `#${v}`);
  const [q, setQ] = useState("");
  const [filter, setFilter] = useState<Filter>("all");
  const [issueOpen, setIssueOpen] = useState(false);
  const [uploadOpen, setUploadOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [credOpen, setCredOpen] = useState(false);
  const [editing, setEditing] = useState<Certificate | null>(null);
  const [editingCred, setEditingCred] = useState<Credential | null>(null);
  const [detailId, setDetailId] = useState<string | null>(null);
  const [detailJob, setDetailJob] = useState<string>();
  const [renewing, setRenewing] = useState("");
  const list = certs.data ?? [];
  const cas = settings.data?.cas ?? [];
  const detail = list.find((c) => c.id === detailId) ?? null;
  const attention = list.filter((c) => ["warn", "err"].includes(certTone(c)));
  const [queryId, setQueryId] = useState<string | undefined>();
  if (queryId !== route.query.id) {
    setQueryId(route.query.id);
    if (typeof route.query.id === "string") setDetailId(route.query.id);
  }
  function openDetail(id: string | null, job?: string) {
    setDetailId(id);
    setDetailJob(job);
    if (!id && route.query.id)
      void router.replace({
        query: {},
        hash: route.hash,
      });
  }
  const filters = [
    {
      value: "all" as Filter,
      label: t("certs.filters.all"),
      count: list.length,
    },
    {
      value: "issues" as Filter,
      label: t("certs.filters.issues"),
      count: attention.length,
    },
    {
      value: "acme" as Filter,
      label: "ACME",
      count: list.filter((c) => c.source === "acme").length,
    },
    {
      value: "manual" as Filter,
      label: t("certs.filters.manual"),
      count: list.filter((c) => c.source !== "acme").length,
    },
  ];
  const rows = (() => {
    const needle = q.trim().toLowerCase();
    return [...list]
      .filter((c) => {
        if (filter === "issues" && !attention.includes(c)) return false;
        if (filter === "acme" && c.source !== "acme") return false;
        if (filter === "manual" && c.source === "acme") return false;
        return !needle || c.name.includes(needle) || certDomains(c).some((d) => d.includes(needle));
      })
      .sort((a, b) => (certDays(a) ?? -1e9) - (certDays(b) ?? -1e9));
  })();
  const scale = Math.max(
    90,
    ...list.filter((c) => c.source === "acme").map((c) => lifetimeDays(c) ?? 0),
  );
  function barTone(c: Certificate) {
    const tone = certTone(c);
    if (tone === "err") return "bg-destructive";
    if (tone === "warn") return "bg-warning";
    if (c.source !== "acme") return "bg-muted-foreground/40";
    return "bg-primary";
  }
  function width(c: Certificate) {
    const d = certDays(c);
    const life = lifetimeDays(c) ?? scale;
    return d === undefined ? 0 : Math.min(100, Math.max(0, (d / life) * 100));
  }
  function daysText(c: Certificate) {
    const d = certDays(c);
    if (d === undefined) return "—";
    return d < 0 ? t("certs.statuses.expired") : t("sites.days", { count: d });
  }
  function renewal(c: Certificate) {
    if (renewing === c.id || c.status === "pending")
      return {
        icon: Spinner,
        text: t("certs.issuingShort"),
        tone: "text-muted-foreground",
      };
    if (c.status === "failed")
      return {
        icon: CircleX,
        text: t("certs.renewFailed"),
        tone: "text-muted-foreground",
        iconTone: "text-destructive",
      };
    if (c.source !== "acme" || c.spec.manual_renew)
      return {
        icon: Hand,
        text: t("certs.manualRenew"),
        tone: "text-muted-foreground",
      };
    if (!c.renew_at)
      return {
        icon: CalendarClock,
        text: "—",
        tone: "text-muted-foreground",
      };
    const due = Date.parse(c.renew_at) <= Date.now();
    return {
      icon: CalendarClock,
      text: due ? t("certs.renewDue") : formatRelative(c.renew_at),
      tone: due ? "text-warning-fg" : "text-muted-foreground",
    };
  }
  function attentionTitle(c: Certificate) {
    const d = certDays(c);
    if (c.status === "failed" && d === undefined)
      return t("certs.attention.failed", {
        name: certTitle(c),
      });
    if (d !== undefined && d < 0)
      return t("certs.attention.expired", {
        name: certTitle(c),
      });
    return t("certs.attention.expiring", { count: d ?? 0, name: certTitle(c) });
  }
  function credentialOf(c: Certificate) {
    return c.spec.challenge === "dns"
      ? credentials.data?.find((x) => x.id === c.spec.dns_credential)
      : undefined;
  }
  async function renew(c: Certificate) {
    setRenewing(c.id);
    try {
      const { data } = await renewCertificate({
        path: {
          id: c.id,
        },
      });
      notifySuccess(t("certs.issuing"));
      openDetail(c.id, data.job_id);
    } catch (e) {
      notifyError(e);
    } finally {
      setRenewing("");
    }
  }
  function edit(c: Certificate) {
    setEditing(c);
    if (c.source === "upload") setUploadOpen(true);
    else setIssueOpen(true);
  }
  function issueNew() {
    setEditing(null);
    setIssueOpen(true);
  }
  function uploadNew() {
    setEditing(null);
    setUploadOpen(true);
  }
  function openCred(c: Credential | null) {
    setEditingCred(c);
    setCredOpen(true);
  }
  function onSaved(c: Certificate, job?: string) {
    void certs.refetch();
    openDetail(c.id, job);
  }
  const providerName = (code: string) => providers.data?.find((p) => p.code === code)?.name ?? code;
  const credUsers = (id: string) =>
    list.filter((c) => c.spec.challenge === "dns" && c.spec.dns_credential === id);
  const credFailing = (id: string) => credUsers(id).some((c) => c.status === "failed");
  function customHost(acme: Certificate[]) {
    const url = acme.find((c) => c.spec.ca === "custom")?.spec.directory_url;
    try {
      return url ? new URL(url).host : t("certs.customCA");
    } catch {
      return t("certs.customCA");
    }
  }
  const accounts = (() => {
    const s = settings.data;
    if (!s) return [];
    const acme = list.filter((c) => c.source === "acme");
    const codes = new Set([
      ...acme.map((c) => c.spec.ca || "letsencrypt"),
      ...s.eab.map((e) => e.ca),
    ]);
    if (!codes.size) codes.add("letsencrypt");
    return [...codes].map((code) => {
      const ca = s.cas?.find((c) => c.code === code);
      const n = acme.filter((c) => (c.spec.ca || "letsencrypt") === code).length;
      const eab = s.eab.some((e) => e.ca === code);
      const missing = !!ca?.needs_eab && !eab;
      return {
        code,
        name: ca?.name ?? (code === "custom" ? customHost(acme) : code),
        sub: [
          eab ? "EAB" : "ACME",
          s.email || t("certs.noEmail"),
          t("certs.certCount", { count: n }),
        ].join(" · "),
        badge: missing ? t("certs.eabMissing") : t("certs.active"),
        warn: missing,
        staging: !!ca?.staging,
      };
    });
  })();
  return (
    <>
      <PageHeader title={t("certs.title")} subtitle={t("certs.subtitle")}>
        <Button
          variant="outline"
          onClick={() => {
            setSettingsOpen(true);
          }}
        >
          <Settings />
          {t("certs.settings.short")}
        </Button>
        {tab === "dns" ? (
          <Button
            onClick={() => {
              openCred(null);
            }}
          >
            <Plus />
            {t("certs.dns.connect")}
          </Button>
        ) : (
          tab === "certs" && (
            <>
              <Button variant="outline" onClick={uploadNew}>
                <Upload />
                {t("certs.upload")}
              </Button>
              <Button onClick={issueNew}>
                <Plus />
                {t("certs.issue")}
              </Button>
            </>
          )
        )}
      </PageHeader>
      {attention.slice(0, 3).map((c) => (
        <Alert key={c.id} variant={certTone(c) === "err" ? "destructive" : "warning"}>
          <TriangleAlert />
          <AlertTitle>{attentionTitle(c)}</AlertTitle>
          <AlertDescription>
            <span className="line-clamp-3 break-words">
              {c.last_error ||
                (c.source === "acme"
                  ? t("certs.attention.acmeHint")
                  : t("certs.attention.manualHint"))}
            </span>
          </AlertDescription>
          <AlertAction>
            {credentialOf(c) && (
              <Button
                variant="outline"
                onClick={() => {
                  openCred(credentialOf(c)!);
                }}
              >
                {t("certs.attention.fixCredential")}
              </Button>
            )}
            {c.source === "upload" && (
              <Button
                variant="outline"
                onClick={() => {
                  edit(c);
                }}
              >
                {t("certs.replace")}
              </Button>
            )}
            {c.source === "acme" && (
              <Button
                disabled={renewing === c.id}
                onClick={() => {
                  void renew(c);
                }}
              >
                {renewing === c.id && <Spinner />}
                {t("certs.attention.retry")}
              </Button>
            )}
            <Button
              variant="ghost"
              onClick={() => {
                openDetail(c.id);
              }}
            >
              {t("certs.details")}
            </Button>
          </AlertAction>
        </Alert>
      ))}
      <Tabs value={tab} onValueChange={setTab} className="gap-5">
        <TabsList variant="line">
          <TabsTrigger value="certs">
            {t("certs.tabs.certs")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {certs.data ? list.length : ""}
            </span>
          </TabsTrigger>
          <TabsTrigger value="dns">
            {t("certs.dns.title")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {credentials.data?.length ?? ""}
            </span>
          </TabsTrigger>
          <TabsTrigger value="cas">
            {t("certs.tabs.cas")}
            <span className="text-muted-foreground text-xs tabular-nums">
              {settings.data ? accounts.length : ""}
            </span>
          </TabsTrigger>
        </TabsList>
        <TabsContent value="certs" className="flex flex-col gap-3">
          {list.length > 0 && (
            <div className="flex flex-wrap items-center gap-3">
              <SearchInput
                className="w-full sm:w-72"
                value={q}
                onValueChange={setQ}
                placeholder={t("certs.search")}
              />
              <SegmentedControl value={filter} onValueChange={setFilter} options={filters} />
            </div>
          )}
          {certs.isError ? (
            <ErrorAlert>{describeError(certs.error)}</ErrorAlert>
          ) : (
            <ListCard>
              {certs.isSuccess && !list.length ? (
                <EmptyRow>{t("certs.emptyHint")}</EmptyRow>
              ) : (
                <div className="overflow-x-auto">
                  <Table className="min-w-[820px]">
                    <TableHeader>
                      <TableRow className="hover:bg-transparent">
                        <TableHead className="pl-4">{t("certs.domainsLabel")}</TableHead>
                        <TableHead>{t("certs.issuer")}</TableHead>
                        <TableHead>{t("certs.challenge")}</TableHead>
                        <TableHead className="w-[200px]">{t("certs.remaining")}</TableHead>
                        <TableHead>{t("certs.renewAt")}</TableHead>
                        <TableHead className="w-12 pr-4" />
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {certs.isPending &&
                        Array.from({ length: 4 }, (_, i) => i + 1).map((i) => (
                          <TableRow key={i}>
                            <TableCell colSpan={6} className="px-4">
                              <Skeleton className="h-8 w-full" />
                            </TableCell>
                          </TableRow>
                        ))}
                      {rows.map((c) => (
                        <TableRow
                          key={c.id}
                          onActivate={() => {
                            openDetail(c.id);
                          }}
                          className={cn(["cursor-pointer", detailId === c.id && "bg-muted"])}
                        >
                          <TableCell className="pl-4">
                            <div className="flex min-w-0 flex-col gap-0.5">
                              <span className="flex items-center gap-1.5 text-sm font-medium">
                                {certTone(c) === "err" ? (
                                  <LockOpen className="text-destructive size-3.5 shrink-0" />
                                ) : (
                                  <Lock className="text-muted-foreground size-3.5 shrink-0" />
                                )}
                                <span className="truncate">{certTitle(c)}</span>
                              </span>
                              <span className="text-muted-foreground truncate text-xs">
                                {certDomains(c).slice(1).join(", ") || c.name}
                              </span>
                            </div>
                          </TableCell>
                          <TableCell className="whitespace-nowrap">
                            {c.issuer || caName(c, cas)}
                            {c.spec.key_type && (
                              <span className="text-muted-foreground/70">
                                {" · "}
                                {keyLabels[c.spec.key_type]}
                              </span>
                            )}
                          </TableCell>
                          <TableCell>
                            <Badge variant="outline" className="font-mono">
                              {challengeLabel(c)}
                            </Badge>
                          </TableCell>
                          <TableCell>
                            <div className="flex items-center gap-2">
                              <div className="bg-accent h-1.5 flex-1 overflow-hidden rounded-full">
                                <div
                                  className={cn(["h-full rounded-full", barTone(c)])}
                                  style={{ width: `${width(c)}%` }}
                                />
                              </div>
                              <span
                                title={formatDate(c.not_after)}
                                className={cn([
                                  "w-16 text-right text-xs tabular-nums",
                                  certTone(c) === "err" && "text-muted-foreground",
                                ])}
                              >
                                {daysText(c)}
                              </span>
                            </div>
                          </TableCell>
                          <TableCell className={cn([" whitespace-nowrap", renewal(c).tone])}>
                            <span className="inline-flex items-center gap-1.5">
                              <Dynamic
                                is={renewal(c).icon}
                                className={cn(["size-3.5", renewal(c).iconTone])}
                              />
                              {renewal(c).text}
                            </span>
                          </TableCell>
                          <TableCell
                            onClick={(e) => {
                              e.stopPropagation();
                            }}
                            className="pr-4"
                          >
                            {c.source === "acme" && (
                              <Button
                                variant="ghost"
                                size="icon-sm"
                                aria-label={t("certs.renew")}
                                title={t("certs.renew")}
                                disabled={renewing === c.id || c.status === "pending"}
                                onClick={() => {
                                  void renew(c);
                                }}
                              >
                                <RefreshCw />
                              </Button>
                            )}
                          </TableCell>
                        </TableRow>
                      ))}
                      {certs.isSuccess && !rows.length && (
                        <TableRow className="hover:bg-transparent">
                          <TableCell colSpan={6} className="p-0">
                            <EmptyRow>{t("shell.nothingFound")}</EmptyRow>
                          </TableCell>
                        </TableRow>
                      )}
                    </TableBody>
                  </Table>
                </div>
              )}
            </ListCard>
          )}
        </TabsContent>
        <TabsContent value="dns" className="flex flex-col gap-3">
          <p className="text-muted-foreground px-1 text-sm">
            {t("certs.dns.subtitle", { n: providers.data?.length ?? 0 })}
          </p>
          <ListCard>
            {credentials.isPending ? (
              <div className="p-4">
                <Skeleton className="h-10" />
              </div>
            ) : credentials.isError ? (
              <ErrorAlert className="m-4 w-auto">{describeError(credentials.error)}</ErrorAlert>
            ) : !credentials.data?.length ? (
              <EmptyRow>{t("certs.dns.empty")}</EmptyRow>
            ) : (
              <div className="overflow-x-auto">
                <Table className="min-w-[640px]">
                  <TableHeader>
                    <TableRow className="hover:bg-transparent">
                      <TableHead className="pl-4">{t("certs.dns.provider")}</TableHead>
                      <TableHead>{t("certs.dns.usedCol")}</TableHead>
                      <TableHead>{t("certs.dns.status")}</TableHead>
                      <TableHead>{t("common.updated")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {credentials.data.map((c) => (
                      <TableRow
                        key={c.id}
                        onActivate={() => {
                          openCred(c);
                        }}
                        className="cursor-pointer"
                      >
                        <TableCell className="pl-4">
                          <div className="flex min-w-0 items-center gap-3">
                            <span className="bg-muted flex size-8 shrink-0 items-center justify-center rounded-lg text-xs font-semibold">
                              {initials(providerName(c.provider))}
                            </span>
                            <span className="flex min-w-0 flex-col">
                              <span className="truncate text-xs font-medium">{c.name}</span>
                              {providerName(c.provider) !== c.name && (
                                <span className="text-muted-foreground truncate text-xs">
                                  {providerName(c.provider)}
                                </span>
                              )}
                            </span>
                          </div>
                        </TableCell>
                        <TableCell className="text-muted-foreground text-xs">
                          {credUsers(c.id).length
                            ? t("certs.certCount", { count: credUsers(c.id).length })
                            : "—"}
                        </TableCell>
                        <TableCell>
                          <StatusBadge tone={credFailing(c.id) ? "err" : "ok"}>
                            {credFailing(c.id) ? t("certs.dns.failing") : t("certs.dns.ready")}
                          </StatusBadge>
                        </TableCell>
                        <TableCell className="text-muted-foreground pr-4 text-xs">
                          {formatRelative(c.updated_at)}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            )}
          </ListCard>
        </TabsContent>
        <TabsContent value="cas" className="flex flex-col gap-3">
          <p className="text-muted-foreground px-1 text-sm">{t("certs.tabs.casHint")}</p>
          <ListCard>
            {settings.isPending ? (
              <div className="p-4">
                <Skeleton className="h-10" />
              </div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow className="hover:bg-transparent">
                    <TableHead className="pl-4">{t("certs.tabs.ca")}</TableHead>
                    <TableHead>{t("certs.tabs.account")}</TableHead>
                    <TableHead className="pr-4">{t("certs.dns.status")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {accounts.map((a) => (
                    <TableRow
                      key={a.code}
                      onActivate={() => {
                        setSettingsOpen(true);
                      }}
                      className="cursor-pointer"
                    >
                      <TableCell className="pl-4">
                        <span className="flex items-center gap-3 text-xs font-medium">
                          <span className="bg-muted flex size-8 shrink-0 items-center justify-center rounded-lg">
                            <BadgeCheck className="size-4" />
                          </span>
                          {a.name}
                        </span>
                      </TableCell>
                      <TableCell className="text-muted-foreground text-xs">{a.sub}</TableCell>
                      <TableCell className="pr-4">
                        <span className="flex items-center gap-1.5">
                          <StatusBadge tone={a.warn ? "warn" : "ok"}>{a.badge}</StatusBadge>
                          {a.staging ? <Badge variant="outline">{t("certs.staging")}</Badge> : null}
                        </span>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </ListCard>
        </TabsContent>
      </Tabs>
      <CertIssueSheet
        open={issueOpen}
        onOpenChange={setIssueOpen}
        certificate={editing}
        onSaved={onSaved}
      />
      <CertUploadSheet
        open={uploadOpen}
        onOpenChange={setUploadOpen}
        certificate={editing}
        onSaved={(c) => onSaved(c)}
      />
      <CertSettingsSheet open={settingsOpen} onOpenChange={setSettingsOpen} />
      <CredentialSheet
        open={credOpen}
        onOpenChange={setCredOpen}
        credential={editingCred}
        usedBy={editingCred ? credUsers(editingCred.id).map(certTitle) : []}
      />
      <CertDetailSheet
        certificate={detail}
        sites={sites.data ?? []}
        cas={cas}
        credentials={credentials.data ?? []}
        jobId={detailJob}
        onClose={() => {
          openDetail(null);
        }}
        onEdit={edit}
      />
    </>
  );
}
