import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { History, KeyRound, ShieldAlert, TriangleAlert } from "lucide-react";
import {
  applyPanelRestore,
  getAuthStatus,
  getBackups,
  type PanelRestoreCounts,
  type PanelRestoreReport,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import FormSection from "@/components/FormSection";
import SettingRow from "@/components/SettingRow";
import { Alert, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { ApiError } from "@/api/http";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Switch } from "@/components/ui/switch";
import { formatRelative, formatServerTime } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { backupPanelUrl, markPanelRestore } from "@/composables/panelRestore";
import { isSudoCanceled } from "@/composables/sudo";

export interface PanelRestoreApplied {
  job: string;
  at: number;
  keepAddress: boolean;
  report: PanelRestoreReport;
  before: { instance?: string; failed?: string; hold?: string };
}

type Props = {
  report: PanelRestoreReport;
  discarding: boolean;
  onDiscard: () => void;
  onApplied: (a: PanelRestoreApplied) => void;
  onStageChanged: () => void;
};

const countKeys: (keyof PanelRestoreCounts)[] = ["sites", "apps", "sets", "nodes"];

export default function PanelRestoreReportView({
  report,
  discarding,
  onDiscard,
  onApplied,
  onStageChanged,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [keepAddress, setKeepAddress] = useState(true);
  const [ack, setAck] = useState(false);
  const [confirm, setConfirm] = useState({ open: false, busy: false, error: "" });
  const locks = keepAddress ? report.lockouts : report.lockouts_backup_address;
  const url = backupPanelUrl(report.listen, report.entry_path);
  const short = report.snapshot.slice(0, 8);
  const account = report.account;
  const access = [
    { key: "tokens" as const, names: report.access?.tokens ?? [] },
    { key: "grants" as const, names: report.access?.grants ?? [] },
  ].filter((a) => a.names.length > 0);
  async function apply() {
    setConfirm((c) => ({ ...c, busy: true, error: "" }));
    try {
      const at = Date.now();
      const [{ data: status }, { data: now }] = await Promise.all([getAuthStatus(), getBackups()]);
      const before = {
        instance: status.instance,
        failed: now.restore_failed?.at,
        hold: now.restore_hold?.at,
      };
      const { data } = await applyPanelRestore({
        body: {
          stage: report.stage,
          keep_address: keepAddress,
          confirm_lockouts: locks.length > 0 && ack,
        },
      });
      markPanelRestore({
        at,
        account: account.username,
        set: report.set,
        setId: report.set_id,
        snapshot: short,
      });
      setConfirm({ open: false, busy: false, error: "" });
      onApplied({ job: data.job_id, at, keepAddress, report, before });
    } catch (err) {
      if (err instanceof ApiError && err.code === "stage_changed") {
        setConfirm({ open: false, busy: false, error: "" });
        onStageChanged();
        void qc.invalidateQueries({ queryKey: ["panel-restore"] });
        return;
      }
      setConfirm((c) => ({
        ...c,
        busy: false,
        error: isSudoCanceled(err) ? "" : describeError(err),
      }));
    }
  }
  return (
    <div className="flex flex-col gap-6">
      <FormSection
        title={t("backups.panelRestore.report.title")}
        description={t("backups.panelRestore.report.hint", {
          set: report.set,
          snapshot: short,
          taken: formatServerTime(report.taken),
          prepared: formatRelative(report.prepared_at),
        })}
        bodyClass="gap-5"
      >
        <dl className="grid grid-cols-1 gap-x-6 gap-y-3 sm:grid-cols-2">
          <div className="flex min-w-0 flex-col gap-0.5">
            <dt className="text-muted-foreground text-xs">
              {t("backups.panelRestore.report.account")}
            </dt>
            <dd className="text-sm wrap-anywhere">
              {account.username || t("backups.panelRestore.report.noAccount")}
              {account.username && (
                <span className="text-muted-foreground">
                  {" · "}
                  {[
                    account.two_factor
                      ? t("backups.panelRestore.report.twoFactor")
                      : t("backups.panelRestore.report.password"),
                    account.passkeys
                      ? t("backups.panelRestore.report.passkeys", { count: account.passkeys })
                      : "",
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                </span>
              )}
            </dd>
          </div>
          <div className="flex min-w-0 flex-col gap-0.5">
            <dt className="text-muted-foreground text-xs">
              {t("backups.panelRestore.report.taken")}
            </dt>
            <dd className="text-sm tabular-nums">{formatServerTime(report.taken)}</dd>
          </div>
        </dl>
        <div className="overflow-x-auto">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead />
                <TableHead className="text-right">
                  {t("backups.panelRestore.report.backup")}
                </TableHead>
                <TableHead className="text-right">
                  {t("backups.panelRestore.report.current")}
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {countKeys.map((k) => (
                <TableRow key={k}>
                  <TableCell>{t(`backups.panelRestore.report.counts.${k}`)}</TableCell>
                  <TableCell className="text-right tabular-nums">{report.backup[k]}</TableCell>
                  <TableCell className="text-right tabular-nums">{report.current[k]}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
        <p className="text-muted-foreground text-sm">
          {[
            t("backups.panelRestore.report.replaces"),
            report.items.length
              ? t("backups.panelRestore.report.items", {
                  items: report.items.map((i) => i.label).join(", "),
                })
              : "",
            t("backups.panelRestore.report.hold"),
          ]
            .filter(Boolean)
            .join(" ")}
        </p>
      </FormSection>
      <FormSection title={t("backups.panelRestore.report.address")} bodyClass="gap-0 p-0">
        <SettingRow
          label={t("backups.panelRestore.report.keepAddress")}
          hint={
            keepAddress
              ? t("backups.panelRestore.report.keepAddressHint")
              : url
                ? t("backups.panelRestore.report.backupAddress", { url })
                : t("backups.panelRestore.report.backupListen", { listen: report.listen })
          }
          htmlFor="pr-keep-address"
        >
          <Switch
            id="pr-keep-address"
            checked={keepAddress}
            onCheckedChange={(v) => {
              setKeepAddress(v);
              setAck(false);
            }}
          />
        </SettingRow>
      </FormSection>
      {locks.length > 0 && (
        <Alert variant="destructive">
          <ShieldAlert />
          <AlertTitle className="line-clamp-none">
            {t("backups.panelRestore.report.lockouts")}
          </AlertTitle>
          <AlertDescription className="flex flex-col gap-3">
            <ul className="flex list-disc flex-col gap-1 pl-4">
              {locks.map((l) => (
                <li key={`${l.field}:${l.port ?? ""}`} className="wrap-anywhere">
                  {l.message}
                </li>
              ))}
            </ul>
            <label className="text-foreground flex cursor-pointer items-start gap-2">
              <Checkbox checked={ack} onCheckedChange={(v) => setAck(v)} className="mt-0.5" />
              <span>{t("backups.panelRestore.report.lockoutsAck")}</span>
            </label>
          </AlertDescription>
        </Alert>
      )}
      {access.length > 0 && (
        <Alert>
          <KeyRound />
          <AlertTitle className="line-clamp-none">
            {t("backups.panelRestore.report.access.title")}
          </AlertTitle>
          <AlertDescription className="flex flex-col gap-1">
            {access.map((a) => (
              <span key={a.key} className="wrap-anywhere">
                {t(`backups.panelRestore.report.access.${a.key}`, { names: a.names.join(", ") })}
              </span>
            ))}
            <span>
              {report.access?.same_panel
                ? t("backups.panelRestore.report.access.samePanel")
                : t("backups.panelRestore.report.access.otherPanel")}
            </span>
          </AlertDescription>
        </Alert>
      )}
      {report.reconnect.length > 0 && (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription>
            {t("backups.panelRestore.report.reconnect", { names: report.reconnect.join(", ") })}
          </AlertDescription>
        </Alert>
      )}
      {report.old_copies.length > 0 && (
        <Alert variant="warning">
          <History />
          <AlertDescription className="flex flex-col gap-1">
            <span>{t("backups.panelRestore.report.oldCopies")}</span>
            <span className="font-mono text-xs break-all whitespace-pre-line">
              {report.old_copies.join("\n")}
            </span>
          </AlertDescription>
        </Alert>
      )}
      <div className="flex flex-wrap justify-end gap-2">
        <Button variant="outline" disabled={discarding} onClick={onDiscard}>
          {discarding && <Spinner />}
          {t("backups.panelRestore.report.discard")}
        </Button>
        <Button
          disabled={(locks.length > 0 && !ack) || discarding}
          onClick={() => setConfirm({ open: true, busy: false, error: "" })}
        >
          {t("backups.panelRestore.report.restore")}
        </Button>
      </div>
      <ConfirmDialog
        open={confirm.open}
        onOpenChange={(v) => {
          if (!confirm.busy) setConfirm((c) => ({ ...c, open: v }));
        }}
        title={t("backups.panelRestore.report.confirmTitle")}
        message={
          keepAddress || !url
            ? t("backups.panelRestore.report.confirmText")
            : `${t("backups.panelRestore.report.confirmText")} ${t("backups.panelRestore.report.confirmMoved", { url })}`
        }
        action={t("backups.panelRestore.report.restore")}
        icon={History}
        busy={confirm.busy}
        error={confirm.error}
        onConfirm={() => void apply()}
      />
    </div>
  );
}
