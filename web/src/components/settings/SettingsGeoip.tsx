import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { type ChangeEvent, useRef, useState } from "react";
import I18nT from "@/components/I18nT";
import { cn } from "@/lib/utils";
import { CircleAlert, Database, RefreshCw, Upload } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getGeoIp,
  installGeoIpDatabase,
  updateGeoIpDatabases,
  updateGeoIpSettings,
  type GeoIpDatabase,
} from "@/api/gen";
import CronTaskLink from "@/components/cron/CronTaskLink";
import FormSection from "@/components/FormSection";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { formatRelative } from "@/composables/datetime";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { atNode } from "@/composables/node";
import { withSudo } from "@/composables/sudo";
import { uploadOne } from "@/composables/uploads";
import { formatSize, geoBody, geoChanged, geoForm } from "./geoip";

type Props = Record<string, never>;
export default function SettingsGeoip(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery({
    queryKey: ["geoip"],
    queryFn: async () => (await getGeoIp()).data,
  });
  const st = status.data;
  const [form, updateForm] = useImmer(geoForm());
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState("");
  function reset() {
    updateForm(geoForm(st));
    setErrors({});
    setMessage("");
  }
  const formKey = JSON.stringify([st?.provider, st?.account_id, st?.auto_update]);
  const [prevFormKey, setPrevFormKey] = useState<string>();
  if (formKey !== prevFormKey) {
    setPrevFormKey(formKey);
    reset();
  }
  const dirty = geoChanged(form, st);
  const providers = [
    {
      value: "iplocation" as const,
      label: "IP Location DB",
    },
    {
      value: "maxmind" as const,
      label: "MaxMind",
    },
    {
      value: "custom" as const,
      label: t("settings.geoip.custom"),
    },
    {
      value: "off" as const,
      label: t("settings.geoip.off"),
    },
  ];
  const own = st?.provider === "custom";
  const picker = useRef<HTMLInputElement>(null);
  const [target, setTarget] = useState<GeoIpDatabase["name"]>("country");
  const [uploading, setUploading] = useState("");
  const [sent, setSent] = useState(0);
  const [total, setTotal] = useState(0);
  const [jobId, setJobId] = useState<string>();
  const [uploadError, setUploadError] = useState("");
  const percent = total ? Math.round((sent * 100) / total) : 0;
  function choose(name: GeoIpDatabase["name"]) {
    setTarget(name);
    picker.current?.click();
  }
  async function upload(e: ChangeEvent<HTMLInputElement>) {
    const input = e.target;
    const file = input.files?.[0];
    input.value = "";
    const dir = st?.upload_dir;
    if (!file || !dir) return;
    const name = target;
    setUploading(name);
    setSent(0);
    setTotal(file.size);
    setJobId(undefined);
    setUploadError("");
    const at = atNode();
    try {
      await uploadOne(file, dir, `${name}.mmdb`, (n) => {
        setSent(n);
      });
      const { data } = await withSudo(() =>
        installGeoIpDatabase({
          ...at,
          path: {
            name,
          },
          body: {
            path: `${dir}/${name}.mmdb`,
          },
        }),
      );
      setJobId(data.job_id);
    } catch (err) {
      setUploadError(describeError(err));
    } finally {
      setUploading("");
    }
  }
  function installed() {
    void qc.invalidateQueries({
      queryKey: ["geoip"],
    });
    void qc.invalidateQueries({
      queryKey: ["shield"],
    });
  }
  async function save() {
    setBusy("save");
    setErrors({});
    setMessage("");
    try {
      const { data } = await updateGeoIpSettings({
        body: geoBody(form),
      });
      qc.setQueryData(["geoip"], data);
      updateForm(geoForm(data));
      await qc.invalidateQueries({
        queryKey: ["shield"],
      });
      notifySuccess(t("settings.geoip.saved"));
    } catch (err) {
      const fe = fieldErrors(err);
      setErrors(fe.fields);
      setMessage(fe.message);
    } finally {
      setBusy("");
    }
  }
  async function update() {
    setBusy("update");
    try {
      await updateGeoIpDatabases();
      notifySuccess(t("settings.geoip.updateStarted"));
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return status.isError ? (
    <ErrorAlert>{describeError(status.error)}</ErrorAlert>
  ) : (
    <>
      <FormSection
        title={t("settings.geoip.title")}
        description={t("settings.geoip.hint")}
        footer={
          <div className="flex justify-end gap-2 border-t px-4 py-3">
            {dirty ? (
              <Button type="button" variant="ghost" onClick={reset}>
                {t("common.cancel")}
              </Button>
            ) : null}
            <Button type="submit" form="settings-geoip" disabled={!dirty || !!busy}>
              {busy === "save" ? <Spinner /> : null}
              {t("common.save")}
            </Button>
          </div>
        }
      >
        {status.isPending ? (
          <Skeleton className="h-24" />
        ) : (
          <form
            id="settings-geoip"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
            className="flex flex-col gap-4"
          >
            <Field>
              <div>
                <SegmentedControl
                  value={form.provider}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.provider = v;
                    })
                  }
                  options={providers}
                />
              </div>
              <FieldDescription>
                <I18nT
                  keypath={`settings.geoip.provider.${form.provider}`}
                  values={{
                    link: (
                      <a
                        href="https://github.com/sapics/ip-location-db"
                        target="_blank"
                        rel="noopener noreferrer"
                        className="hover:text-foreground underline underline-offset-4"
                      >
                        ip-location-db
                      </a>
                    ),
                  }}
                />
              </FieldDescription>
            </Field>
            {form.provider === "maxmind" ? (
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={!!errors.account_id || undefined}>
                  <FieldLabel htmlFor="geo-account">{t("settings.geoip.accountId")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="geo-account"
                    value={form.account_id}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.account_id = e.target.value;
                      })
                    }
                    autoComplete="off"
                  />
                  {errors.account_id ? <FieldError>{errors.account_id}</FieldError> : null}
                </Field>
                <Field data-invalid={!!errors.license_key || undefined}>
                  <FieldLabel htmlFor="geo-key">{t("settings.geoip.licenseKey")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="geo-key"
                    value={form.license_key}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.license_key = e.target.value;
                      })
                    }
                    type="password"
                    autoComplete="off"
                    placeholder={st?.has_license_key ? t("certs.dns.secretKeep") : ""}
                  />
                  {errors.license_key ? <FieldError>{errors.license_key}</FieldError> : null}
                </Field>
              </div>
            ) : null}
            {form.provider === "iplocation" || form.provider === "maxmind" ? (
              <Field orientation="horizontal">
                <Switch
                  id="geo-auto"
                  checked={form.auto_update}
                  onCheckedChange={(v) =>
                    updateForm((d) => {
                      d.auto_update = v;
                    })
                  }
                />
                <FieldLabel htmlFor="geo-auto" className="font-normal">
                  {t("settings.geoip.autoUpdate")}
                </FieldLabel>
              </Field>
            ) : null}
            {message ? <ErrorAlert>{message}</ErrorAlert> : null}
          </form>
        )}
      </FormSection>
      <ListCard
        title={t("settings.geoip.databases")}
        description={
          <>
            {!own ? (
              <>
                <CronTaskLink task="geoip.update" />
                {st?.last_attempt ? (
                  <>
                    {" · "}
                    {t("settings.geoip.lastAttempt", {
                      at: formatRelative(st.last_attempt),
                    })}
                  </>
                ) : null}
              </>
            ) : null}
          </>
        }
        action={
          <>
            {!own ? (
              <Button
                type="button"
                variant="outline"
                disabled={!st || st.provider === "off" || !!busy}
                onClick={update}
              >
                {busy === "update" ? <Spinner swap /> : <RefreshCw />}
                {t("settings.geoip.updateNow")}
              </Button>
            ) : null}
          </>
        }
      >
        {status.isPending ? (
          <Skeleton className="m-4 h-24" />
        ) : (
          <>
            {st?.last_error ? (
              <div className="border-b p-4">
                <Alert variant="destructive">
                  <CircleAlert />
                  <AlertDescription className="break-all">{st.last_error}</AlertDescription>
                </Alert>
              </div>
            ) : null}
            <div className="divide-y">
              {(st?.databases ?? []).map((d) => (
                <div key={d.name} className="flex items-start gap-3 px-4 py-3">
                  <Database
                    className={cn([
                      "mt-0.5 size-4 shrink-0",
                      d.present ? "text-success" : "text-muted-foreground/70",
                    ])}
                  />
                  <div className="flex min-w-0 flex-col">
                    <span className="font-medium">{t(`settings.geoip.db.${d.name}`)}</span>
                    <span className="text-muted-foreground text-xs break-words">
                      {d.present
                        ? [
                            d.type,
                            formatSize(d.size),
                            own
                              ? t("settings.geoip.built", {
                                  at: formatRelative(d.built_at),
                                })
                              : t("settings.geoip.updated", {
                                  at: formatRelative(d.updated_at),
                                }),
                          ]
                            .filter(Boolean)
                            .join(" · ")
                        : t("settings.geoip.missing")}
                    </span>
                  </div>
                  {own ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={!!uploading}
                      onClick={() => {
                        choose(d.name);
                      }}
                      className="ml-auto"
                    >
                      {uploading === d.name ? <Spinner swap /> : <Upload />}
                      {uploading === d.name ? `${percent}%` : t("settings.geoip.upload")}
                    </Button>
                  ) : null}
                </div>
              ))}
            </div>
            {own ? (
              <>
                <input
                  ref={picker}
                  type="file"
                  accept=".mmdb"
                  onChange={(e) => void upload(e)}
                  className="hidden"
                />
                <p className="text-muted-foreground border-t px-4 py-3 text-sm">
                  {t("settings.geoip.format")}
                </p>
                {uploadError ? (
                  <div className="border-t p-4">
                    <ErrorAlert>{uploadError}</ErrorAlert>
                  </div>
                ) : null}
                {jobId ? (
                  <div className="border-t p-4">
                    <JobLog jobId={jobId} onFinished={installed} />
                  </div>
                ) : null}
              </>
            ) : null}
          </>
        )}
      </ListCard>
    </>
  );
}
