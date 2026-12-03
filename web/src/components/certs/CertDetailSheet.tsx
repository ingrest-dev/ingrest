import EmptyRow from "@/components/EmptyRow";
import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Ban, CircleAlert, Globe, Pencil, RefreshCw, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deleteCertificate,
  listJobs,
  renewCertificate,
  revokeCertificate,
  type Ca,
  type Certificate,
  type Credential,
  type Site,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import type { StatusTone } from "@/components/status";
import StatusDot from "@/components/StatusDot";
import CertChain from "@/components/certs/CertChain";
import {
  caName,
  certDays,
  certDomains,
  certTitle,
  certTone,
  challengeLabel,
  keyLabels,
} from "@/components/certs/cert";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { RowButton } from "@/components/kit/row-button";

type RevokeReason = "unspecified" | "affiliation_changed" | "superseded" | "cessation_of_operation";
type Props = {
  certificate: Certificate | null;
  sites: Site[];
  cas: Ca[];
  credentials: Credential[];
  jobId?: string;
} & { onClose?: () => void; onEdit?: (cert: Certificate) => void };
export default function CertDetailSheet({
  certificate,
  sites,
  cas,
  credentials,
  jobId,
  onClose,
  onEdit,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const cert = certificate;
  const id = cert?.id ?? "";
  const [selected, setSelected] = useState<string | undefined>(jobId);
  const [renewing, setRenewing] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  const jobs = useQuery({
    queryKey: ["jobs", "target", id],
    queryFn: async () =>
      (
        await listJobs({
          query: {
            target: id,
            limit: 6,
          },
        })
      ).data.items,
    enabled: !!id,
  });
  const [selectedFor, setSelectedFor] = useState<[string, string | undefined]>([id, jobId]);
  let current = selected;
  if (selectedFor[0] !== id || selectedFor[1] !== jobId) {
    setSelectedFor([id, jobId]);
    current = jobId;
    setSelected(current);
  }
  const [pickedFrom, setPickedFrom] = useState(jobs.data);
  if (pickedFrom !== jobs.data) {
    setPickedFrom(jobs.data);
    if (!current && jobs.data?.length) setSelected(jobs.data[0]!.id);
  }
  const usedBy = sites.filter((s) => s.spec.tls?.certificate === id);
  const days = cert ? certDays(cert) : undefined;
  const tones: Record<string, StatusTone> = {
    queued: "off",
    running: "busy",
    succeeded: "ok",
    failed: "err",
    canceled: "off",
  };
  const rows = (() => {
    const c = cert;
    if (!c) return [];
    const credential = credentials.find((x) => x.id === c.spec.dns_credential);
    const deploy = c.spec.deploy;
    const out: {
      k: string;
      v: string;
      mono?: boolean;
    }[] = [
      {
        k: t("certs.domainsLabel"),
        v: certDomains(c).join(", "),
        mono: true,
      },
      {
        k: t("certs.validity"),
        v: c.not_after ? `${formatDate(c.not_before)} → ${formatDate(c.not_after)}` : "—",
      },
      {
        k: t("certs.source"),
        v: caName(c, cas),
      },
    ];
    if (c.source === "acme") {
      out.push({
        k: t("certs.challenge"),
        v: challengeLabel(c) + (credential ? ` · ${credential.name}` : ""),
      });
      out.push({
        k: t("certs.renewAt"),
        v: c.spec.manual_renew
          ? t("certs.renewManual")
          : c.renew_at
            ? `${formatRelative(c.renew_at)} · ${formatDate(c.renew_at)}`
            : "—",
      });
    }
    if (c.spec.key_type)
      out.push({
        k: t("certs.keyType"),
        v: keyLabels[c.spec.key_type],
      });
    if (c.issuer)
      out.push({
        k: t("certs.issuer"),
        v: c.issuer,
      });
    if (c.serial)
      out.push({
        k: t("certs.serial"),
        v: c.serial,
        mono: true,
      });
    if (deploy?.export || deploy?.containers?.length) {
      const parts = [
        deploy.export ? t("certs.exportShort") : "",
        deploy.containers?.length ? deploy.containers.join(", ") : "",
      ].filter(Boolean);
      out.push({
        k: t("certs.deploy"),
        v: parts.join(" · "),
      });
    }
    out.push({
      k: t("common.name"),
      v: c.name,
      mono: true,
    });
    return out;
  })();
  const subtitle = (() => {
    const c = cert;
    if (!c) return "";
    const left =
      days === undefined
        ? t(`certs.statuses.${c.status}`)
        : days < 0
          ? t("certs.statuses.expired")
          : t("certs.daysLeft", { count: days });
    return `${caName(c, cas)} · ${left}`;
  })();
  async function renew() {
    if (!cert) return;
    setRenewing(true);
    try {
      const { data } = await renewCertificate({
        path: {
          id: cert.id,
        },
      });
      setSelected(data.job_id);
      notifySuccess(t("certs.issuing"));
      await qc.invalidateQueries({
        queryKey: ["jobs", "target", id],
      });
    } catch (e) {
      notifyError(e);
    } finally {
      setRenewing(false);
    }
  }
  async function remove() {
    if (!cert) return;
    setDeleting(true);
    setDeleteError("");
    try {
      await deleteCertificate({
        path: {
          id: cert.id,
        },
      });
      notifySuccess(
        t("certs.deleted", {
          name: cert.name,
        }),
      );
      setConfirmDelete(false);
      onClose?.();
      await qc.invalidateQueries({
        queryKey: ["certificates"],
      });
    } catch (e) {
      setDeleteError(describeError(e));
    } finally {
      setDeleting(false);
    }
  }
  const revokable =
    cert?.source === "acme" &&
    !!cert.serial &&
    cert.status !== "revoked" &&
    cert.status !== "pending";
  const [revokeOpen, setRevokeOpen] = useState(false);
  const [reason, setReason] = useState<RevokeReason>("unspecified");
  const [reissue, setReissue] = useState(true);
  const [revoking, setRevoking] = useState(false);
  const [revokeError, setRevokeError] = useState("");
  const reasons: RevokeReason[] = [
    "unspecified",
    "superseded",
    "cessation_of_operation",
    "affiliation_changed",
  ];
  function openRevoke() {
    setReason("unspecified");
    setReissue(true);
    setRevokeError("");
    setRevokeOpen(true);
  }
  async function revoke() {
    if (!cert) return;
    setRevoking(true);
    setRevokeError("");
    try {
      const { data } = await withSudo(() =>
        revokeCertificate({
          path: {
            id: cert!.id,
          },
          body: {
            reason: reason,
            reissue: reissue,
          },
        }),
      );
      notifySuccess(
        t("certs.revoke.done", {
          name: cert.name,
        }),
      );
      setRevokeOpen(false);
      if (data.job_id) setSelected(data.job_id);
      await qc.invalidateQueries({
        queryKey: ["certificates"],
      });
      await qc.invalidateQueries({
        queryKey: ["jobs", "target", id],
      });
    } catch (e) {
      setRevokeError(describeError(e));
    } finally {
      setRevoking(false);
    }
  }
  function onFinished() {
    void qc.invalidateQueries({
      queryKey: ["certificates"],
    });
    void qc.invalidateQueries({
      queryKey: ["jobs", "target", id],
    });
  }
  return (
    <>
      <Sheet open={!!certificate} onOpenChange={(v) => !v && onClose?.()}>
        <SheetContent>
          {cert && (
            <>
              <SheetHeader>
                <SheetTitle className="flex items-center gap-2">
                  <StatusDot tone={certTone(cert)} />
                  <span className="truncate">{certTitle(cert)}</span>
                </SheetTitle>
                <SheetDescription>{subtitle}</SheetDescription>
              </SheetHeader>
              <SheetBody>
                <SheetSection>
                  {cert.last_error && (
                    <Alert variant="destructive">
                      <CircleAlert />
                      <AlertTitle>{t("certs.lastError")}</AlertTitle>
                      <AlertDescription className="break-words whitespace-pre-wrap">
                        {cert.last_error}
                      </AlertDescription>
                    </Alert>
                  )}
                  <dl className="divide-y rounded-lg border text-xs">
                    {rows.map((r) => (
                      <div
                        key={r.k}
                        className="grid grid-cols-[9rem_minmax(0,1fr)] gap-3 px-3 py-2"
                      >
                        <dt className="text-muted-foreground">{r.k}</dt>
                        <dd className={cn("break-all", r.mono && "font-mono text-xs leading-5")}>
                          {r.v}
                        </dd>
                      </div>
                    ))}
                  </dl>
                  {cert.serial && (
                    <CertChain
                      id={cert.id}
                      version={`${cert.serial}-${cert.updated_at}`}
                      enabled={!deleting}
                    />
                  )}
                </SheetSection>
                <SheetSection title={t("certs.usedBy")} className="gap-3">
                  {!usedBy.length ? (
                    <p className="text-muted-foreground text-sm">{t("certs.unused")}</p>
                  ) : (
                    <div className="flex flex-wrap gap-1.5">
                      {usedBy.map((s) => (
                        <LinkButton key={s.id} variant="outline" to={`/sites/${s.id}#tls`}>
                          <Globe />
                          {s.spec.domains?.[0] ?? s.name}
                        </LinkButton>
                      ))}
                    </div>
                  )}
                </SheetSection>
                {cert.source === "acme" && (
                  <SheetSection title={t("certs.history")} className="gap-3">
                    {jobs.isSuccess && !jobs.data?.length ? (
                      <EmptyRow className="py-4">{t("certs.noJobs")}</EmptyRow>
                    ) : (
                      <div className="flex flex-col">
                        {(jobs.data ?? []).map((j) => (
                          <RowButton
                            key={j.id}
                            onClick={() => {
                              setSelected(j.id);
                            }}
                            className={cn(
                              "hover:bg-muted/60 flex items-center gap-2.5 rounded-md px-2 py-1.5 text-left text-xs",
                              selected === j.id && "bg-muted",
                            )}
                          >
                            <StatusDot tone={tones[j.status] ?? "off"} />
                            <span className="min-w-0 flex-1 truncate">
                              {t(`jobs.statuses.${j.status}`)}
                              {j.error && (
                                <span className="text-muted-foreground">
                                  {" · "}
                                  {j.error}
                                </span>
                              )}
                            </span>
                            <span
                              title={formatDate(j.created_at)}
                              className="text-muted-foreground shrink-0 text-xs"
                            >
                              {j.actor}
                              {" · "}
                              {formatRelative(j.created_at)}
                            </span>
                          </RowButton>
                        ))}
                      </div>
                    )}
                    <JobLog jobId={selected} maxHeight="320px" onFinished={onFinished} />
                  </SheetSection>
                )}
              </SheetBody>
              <SheetFooter>
                <Button
                  variant="destructive"
                  onClick={() => {
                    setConfirmDelete(true);
                  }}
                  className="mr-auto"
                >
                  <Trash2 />
                  {t("common.delete")}
                </Button>
                {revokable && (
                  <Button variant="outline" onClick={openRevoke}>
                    <Ban />
                    {t("certs.revoke.action")}
                  </Button>
                )}
                <Button
                  variant="outline"
                  onClick={() => {
                    onEdit?.(cert);
                  }}
                >
                  <Pencil />
                  {cert.source === "upload" ? t("certs.replace") : t("common.edit")}
                </Button>
                {cert.source === "acme" && (
                  <Button disabled={renewing} onClick={renew}>
                    {renewing ? <Spinner swap /> : <RefreshCw />}
                    {t("certs.renew")}
                  </Button>
                )}
              </SheetFooter>
            </>
          )}
        </SheetContent>
      </Sheet>
      <Dialog open={revokeOpen} onOpenChange={setRevokeOpen}>
        <DialogContent className="sm:max-w-[460px]">
          <DialogHeader>
            <DialogTitle>
              {t("certs.revoke.title", {
                name: cert ? certTitle(cert) : "",
              })}
            </DialogTitle>
            <DialogDescription className="text-pretty">{t("certs.revoke.hint")}</DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-4 text-xs">
            <div className="flex flex-col gap-1.5">
              <span className="font-medium">{t("certs.revoke.reason")}</span>
              <Select value={reason} onValueChange={(v) => setReason(v as RevokeReason)}>
                <SelectTrigger className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {reasons.map((r) => (
                    <SelectItem key={r} value={r}>
                      {t(`certs.revoke.reasons.${r}`)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <label className="flex cursor-pointer items-start gap-2.5">
              <Checkbox
                checked={reissue}
                onCheckedChange={(v) => setReissue(v === true)}
                className="mt-0.5"
              />
              <span className="flex flex-col gap-0.5">
                <span className="font-medium">{t("certs.revoke.reissue")}</span>
                <span className="text-muted-foreground text-sm">
                  {reissue ? t("certs.revoke.reissueHint") : t("certs.revoke.noReissueHint")}
                </span>
              </span>
            </label>
            {revokeError && <ErrorAlert>{revokeError}</ErrorAlert>}
          </div>
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setRevokeOpen(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button variant="destructive" disabled={revoking} onClick={revoke}>
              {revoking && <Spinner />}
              {t("certs.revoke.action")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={t("certs.deleteTitle")}
        message={t("certs.deleteConfirm", {
          name: cert?.name ?? "",
        })}
        items={
          usedBy.length
            ? [
                {
                  icon: CircleAlert,
                  text: t("certs.deleteInUse", {
                    list: usedBy.map((s) => s.spec.domains?.[0] ?? s.name).join(", "),
                  }),
                },
              ]
            : undefined
        }
        confirmText={cert?.name}
        busy={deleting}
        error={deleteError}
        onConfirm={remove}
      />
    </>
  );
}
