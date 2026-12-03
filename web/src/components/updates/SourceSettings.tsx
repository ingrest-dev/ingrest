import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlert, Pin, Play } from "lucide-react";
import {
  getPanelUpdate,
  getWebServerImage,
  pinWebServerImage,
  runOsAutoUpdates,
  updatePanelUpdateSettings,
  type UpdateSettings,
} from "@/api/gen";
import CronTaskLink from "@/components/cron/CronTaskLink";
import JobLog from "@/components/JobLog";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { SheetSection } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDateTime, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { cn } from "@/lib/utils";
import { queries } from "@/queries";
import { tx } from "@/i18n";

function Loading() {
  return (
    <div className="p-5">
      <Skeleton className="h-40 rounded-lg" />
    </div>
  );
}

function Failed({ error }: { error: unknown }) {
  return (
    <div className="p-5">
      <ErrorAlert>{describeError(error)}</ErrorAlert>
    </div>
  );
}

const noteTones: Record<string, string> = {
  sec: "bg-destructive-bg text-destructive-fg",
  new: "bg-muted text-foreground/80",
  fix: "bg-muted text-foreground/80",
};

export function PanelSettings() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery({
    queryKey: ["panel", "update"],
    queryFn: async () => (await getPanelUpdate()).data,
  });
  const st = status.data;
  if (status.isPending) return <Loading />;
  if (!st) return <Failed error={status.error} />;
  async function save(channel: UpdateSettings["channel"]) {
    if (!st) return;
    try {
      const { data } = await withSudo(() =>
        updatePanelUpdateSettings({ body: { channel, auto: st.auto } }),
      );
      qc.setQueryData(["panel", "update"], data);
    } catch (err) {
      notifyError(err);
    }
  }
  return (
    <>
      <SheetSection
        title={t("settings.panelUpdate.channel")}
        description={t("settings.panelUpdate.hint")}
      >
        {!st.configured ? (
          <Alert>
            <CircleAlert />
            <AlertDescription>{t("settings.panelUpdate.unsigned")}</AlertDescription>
          </Alert>
        ) : null}
        {st.error ? <ErrorAlert>{st.error}</ErrorAlert> : null}
        <SegmentedControl
          value={st.channel}
          options={["stable", "beta"].map((v) => ({
            value: v,
            label: tx(`settings.panelUpdate.channels.${v}`),
          }))}
          onValueChange={(v) => void save(v as UpdateSettings["channel"])}
        />
        <span className="text-muted-foreground text-sm">
          {[
            t("settings.panelUpdate.installed", { version: st.current }),
            st.checked_at
              ? t("settings.updates.checked", { when: formatRelative(st.checked_at) })
              : "",
          ]
            .filter(Boolean)
            .join(" · ")}{" "}
          <CronTaskLink task="panel.updates" />
        </span>
      </SheetSection>
      {st.latest?.notes?.length ? (
        <SheetSection
          title={t("settings.panelUpdate.notes", { version: st.latest.version })}
          description={
            st.latest.published_at
              ? t("settings.panelUpdate.published", {
                  when: formatDateTime(st.latest.published_at),
                })
              : undefined
          }
        >
          <div className="flex flex-col gap-2">
            {st.latest.notes.map((n, i) => (
              <div key={i} className="flex items-start gap-2 text-xs">
                <span
                  className={cn(
                    "flex h-4.5 shrink-0 items-center rounded px-1.5 font-mono text-xs font-semibold uppercase",
                    noteTones[n.kind],
                  )}
                >
                  {n.kind}
                </span>
                <span>{n.text}</span>
              </div>
            ))}
          </div>
        </SheetSection>
      ) : null}
    </>
  );
}

export function WebServerSettings() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery({
    queryKey: ["webserver", "image"],
    queryFn: async () => (await getWebServerImage()).data,
  });
  const st = status.data;
  const [pin, setPin] = useState("");
  const [pinning, setPinning] = useState(false);
  if (status.isPending) return <Loading />;
  if (!st) return <Failed error={status.error} />;
  async function savePin(image: string) {
    setPinning(true);
    try {
      const { data } = await withSudo(() => pinWebServerImage({ body: { image } }));
      qc.setQueryData(["webserver", "image"], data);
      await qc.invalidateQueries({ queryKey: ["updates"] });
      setPin("");
      notifySuccess(image ? t("settings.edgeUpdate.pinned") : t("settings.edgeUpdate.unpinned"));
    } catch (err) {
      notifyError(err);
    } finally {
      setPinning(false);
    }
  }
  return (
    <SheetSection
      title={t("settings.edgeUpdate.pinLabel")}
      description={t("settings.edgeUpdate.hint")}
    >
      {!st.configured ? (
        <Alert>
          <CircleAlert />
          <AlertDescription>{t("settings.edgeUpdate.unsigned")}</AlertDescription>
        </Alert>
      ) : null}
      {st.error ? <ErrorAlert>{st.error}</ErrorAlert> : null}
      {st.pin ? (
        <Alert>
          <Pin />
          <AlertDescription className="break-all">
            {t("settings.edgeUpdate.pinnedTo", { image: st.pin })}
          </AlertDescription>
          <AlertAction>
            <Button variant="outline" disabled={pinning} onClick={() => void savePin("")}>
              {pinning ? <Spinner swap /> : null}
              {t("settings.edgeUpdate.unpin")}
            </Button>
          </AlertAction>
        </Alert>
      ) : (
        <form
          className="flex flex-col gap-2 sm:flex-row"
          onSubmit={(e) => {
            e.preventDefault();
            if (pin.trim()) void savePin(pin.trim());
          }}
        >
          <Input
            className="font-mono"
            value={pin}
            placeholder="ghcr.io/ingrest-dev/edge:test-…"
            aria-label={t("settings.edgeUpdate.pinLabel")}
            onChange={(e) => setPin(e.target.value)}
          />
          <Button type="submit" variant="outline" disabled={pinning || !pin.trim()}>
            {pinning ? <Spinner swap /> : <Pin />}
            {t("settings.edgeUpdate.pin")}
          </Button>
        </form>
      )}
      {st.bad.length ? (
        <div className="flex flex-col gap-1">
          <span className="text-sm font-medium">{t("settings.edgeUpdate.bad")}</span>
          {st.bad.map((b) => (
            <span key={b} className="text-muted-foreground font-mono text-xs break-all">
              {b}
            </span>
          ))}
        </div>
      ) : null}
      <span className="text-muted-foreground text-sm">
        {st.checked_at
          ? t("settings.updates.checked", { when: formatRelative(st.checked_at) })
          : null}{" "}
        <CronTaskLink task="edge.image" />
      </span>
    </SheetSection>
  );
}

export function OsSettings() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery(queries.osAutoUpdates());
  const policy = useQuery(queries.updatePolicy());
  const st = status.data;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [jobId, setJobId] = useState("");
  if (status.isPending) return <Loading />;
  if (!st) return <Failed error={status.error} />;
  const state = st.active ? (st.managed ? "on" : "system") : "off";
  async function runNow() {
    setBusy(true);
    setError("");
    try {
      setJobId((await withSudo(() => runOsAutoUpdates())).data.job_id);
    } catch (err) {
      if (!isSudoCanceled(err)) setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <SheetSection
      title={t("settings.updates.auto.title")}
      description={tx(
        `settings.updates.auto.hints.${policy.data?.policy.os.what ?? st.settings.scope ?? "security"}`,
      )}
      action={
        st.supported && st.active ? (
          <Button variant="outline" disabled={busy || !!jobId} onClick={() => void runNow()}>
            {busy ? <Spinner swap /> : <Play />}
            {t("settings.updates.auto.runNow")}
          </Button>
        ) : undefined
      }
    >
      {!st.supported ? (
        <p className="text-muted-foreground text-sm">
          {t("settings.updates.auto.unsupported", { os: st.os || "—" })}
        </p>
      ) : (
        <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-6 gap-y-2 text-sm">
          <dt className="text-muted-foreground">{t("settings.updates.auto.status")}</dt>
          <dd className="flex flex-col items-start gap-1">
            <Badge variant={st.active ? "secondary" : "outline"}>
              {t(`settings.updates.auto.state.${state}`)}
            </Badge>
            <span className="text-muted-foreground">
              {st.reboot_held ? t("settings.updates.auto.rebootHeld") : st.os}
            </span>
          </dd>
          {st.next_run ? (
            <>
              <dt className="text-muted-foreground">{t("settings.updates.auto.nextRun")}</dt>
              <dd title={t("settings.updates.auto.nextRunHint")}>
                {formatDateTime(st.next_run, { seconds: false })}
              </dd>
            </>
          ) : null}
          {st.last_run ? (
            <>
              <dt className="text-muted-foreground">{t("settings.updates.auto.lastRun")}</dt>
              <dd className="flex flex-col gap-0.5">
                <span title={formatDateTime(st.last_run)}>{formatRelative(st.last_run)}</span>
                <span className="text-muted-foreground break-words">
                  {st.last_error
                    ? st.last_error
                    : st.last_installed.length
                      ? st.last_installed.join(" ")
                      : t("settings.updates.auto.nothing")}
                </span>
              </dd>
            </>
          ) : null}
        </dl>
      )}
      {st.changed ? (
        <Alert>
          <CircleAlert />
          <AlertDescription>{t("settings.updates.auto.changed")}</AlertDescription>
        </Alert>
      ) : null}
      {error ? <ErrorAlert>{error}</ErrorAlert> : null}
      {jobId ? (
        <JobLog
          jobId={jobId}
          maxHeight="45vh"
          onFinished={() => {
            setJobId("");
            void qc.invalidateQueries({ queryKey: ["os-updates"] });
          }}
        />
      ) : null}
    </SheetSection>
  );
}
