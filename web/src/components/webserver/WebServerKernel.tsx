import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ShieldCheck, ShieldOff, TriangleAlert } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { type EdgeKernel, updateWebServerKernel } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import ListCard from "@/components/ListCard";
import SettingRow from "@/components/SettingRow";
import StatusBadge from "@/components/StatusBadge";
import type { StatusTone } from "@/components/status";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { DisabledHint } from "@/components/kit/disabled-hint";
import { TextLink } from "@/components/kit/text-button";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import KernelDenials from "@/components/webserver/KernelDenials";
import { describeError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

const tones: Record<EdgeKernel["state"], StatusTone> = {
  active: "ok",
  pending: "warn",
  error: "err",
  off: "off",
  unavailable: "off",
};

export default function WebServerKernel() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const kernel = useQuery(queries.webServerKernel());
  const sites = useQuery(queries.sites());
  const [ask, setAsk] = useState({ open: false, on: false });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const k = kernel.data;
  async function apply(on: boolean) {
    setBusy(true);
    setError("");
    try {
      const { data } = await withSudo(() => updateWebServerKernel({ body: { off: !on } }));
      qc.setQueryData(queries.webServerKernel().queryKey, data);
      setAsk((a) => ({ ...a, open: false }));
    } catch (err) {
      if (isSudoCanceled(err)) setAsk((a) => ({ ...a, open: false }));
      else setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  const siteLink = (name: string) => {
    const id = sites.data?.find((s) => s.name === name)?.id;
    return id ? (
      <TextLink key={name} to={`/sites/${id}#files`}>
        {name}
      </TextLink>
    ) : (
      <span key={name}>{name}</span>
    );
  };
  return (
    <>
      <ListCard
        title={
          <>
            {t("webserver.kernel.title")}
            {k && (
              <StatusBadge tone={tones[k.state]}>
                {t(`webserver.kernel.states.${k.state}`)}
              </StatusBadge>
            )}
          </>
        }
        description={t("webserver.kernel.hint")}
      >
        {kernel.isPending ? (
          <Skeleton className="m-4 h-16" />
        ) : kernel.isError ? (
          <ErrorAlert className="m-4">{describeError(kernel.error)}</ErrorAlert>
        ) : (
          <div className="divide-y">
            <SettingRow
              label={t("webserver.kernel.rules")}
              hint={t("webserver.kernel.rulesHint")}
              below={
                <>
                  {kernel.data.state === "unavailable" && (
                    <Alert variant="warning">
                      <TriangleAlert />
                      <AlertTitle>{t("webserver.kernel.unavailable")}</AlertTitle>
                      <AlertDescription>{kernel.data.reason}</AlertDescription>
                    </Alert>
                  )}
                  {kernel.data.state === "error" && (
                    <ErrorAlert>
                      {kernel.data.reason}. {t("webserver.kernel.errorHint")}
                    </ErrorAlert>
                  )}
                  {kernel.data.state === "pending" && (
                    <p className="text-muted-foreground text-sm">{t("webserver.kernel.pending")}</p>
                  )}
                </>
              }
            >
              <DisabledHint
                reason={
                  kernel.data.state === "unavailable" ? t("webserver.kernel.unavailable") : null
                }
              >
                <Switch
                  checked={kernel.data.state !== "off" && kernel.data.state !== "unavailable"}
                  disabled={kernel.data.state === "unavailable" || busy}
                  aria-label={t("webserver.kernel.rules")}
                  onCheckedChange={(v) => {
                    setError("");
                    setAsk({ open: true, on: v });
                  }}
                />
              </DisabledHint>
            </SettingRow>
            {!!kernel.data.whole?.length && (
              <SettingRow
                label={t("webserver.kernel.whole")}
                hint={t("webserver.kernel.wholeHint")}
                below={
                  <p className="flex flex-wrap gap-x-3 gap-y-1 text-sm">
                    {kernel.data.whole.map(siteLink)}
                  </p>
                }
              />
            )}
          </div>
        )}
      </ListCard>
      {k && <KernelDenials reading={k.denials} />}
      <ConfirmDialog
        open={ask.open}
        onOpenChange={(open) => {
          if (!open && !busy) setAsk((a) => ({ ...a, open: false }));
        }}
        title={t(ask.on ? "webserver.kernel.confirmOnTitle" : "webserver.kernel.confirmOffTitle")}
        message={t(ask.on ? "webserver.kernel.confirmOn" : "webserver.kernel.confirmOff")}
        action={t(ask.on ? "webserver.kernel.turnOn" : "webserver.kernel.turnOff")}
        destructive={!ask.on}
        icon={ask.on ? ShieldCheck : ShieldOff}
        busy={busy}
        error={error}
        onConfirm={() => {
          void apply(ask.on);
        }}
      />
    </>
  );
}
