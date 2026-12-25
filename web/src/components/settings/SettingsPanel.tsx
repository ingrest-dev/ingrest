import { useTranslation } from "react-i18next";
import { ExternalLink, RefreshCw, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { updatePanelAccess, type PanelAccess, type PanelAccessView } from "@/api/gen";
import FormSection from "@/components/FormSection";
import PanelCertField from "@/components/settings/PanelCertField";
import {
  PanelListenFields,
  PanelPending,
  accessForm,
  listenChanged,
  sameAccess,
  storeAccess,
  type AccessForm,
} from "@/components/settings/PanelAccessFields";
import SettingsPanelName from "@/components/settings/SettingsPanelName";
import SettingsPublic from "@/components/settings/SettingsPublic";
import { SECRET_PATH_RE, randomSecretPath } from "@/components/settings/secretPath";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldSeparator,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { Spinner } from "@/components/kit/spinner";
import { notifySuccess } from "@/composables/feedback";
import { useServerForm } from "@/composables/serverForm";
import { urlOnPort } from "./externalAddress";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

type Form = AccessForm & {
  domain: string;
  certificate: string;
  webServer: boolean;
  edgeOnly: boolean;
  port: string;
  entry: string;
};

type Props = Record<string, never>;
export default function SettingsPanel(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const access = useQuery(queries.panelAccess());
  const { busy, errors, message, run, clear, setErrors } = useSubmit({
    known: ["domain", "port", "certificate", "entry_path", "edge_only", "listen"],
  });
  const norm = (d: string) => d.trim().toLowerCase();
  const same = (f: Form, a: PanelAccessView) =>
    norm(f.domain) === (a.domain ?? "") &&
    (norm(f.domain) ? f.certificate : "") === (a.certificate ?? "") &&
    (!norm(f.domain) || f.webServer === !!a.web_server) &&
    (!norm(f.domain) || !f.webServer || f.edgeOnly === !!a.edge_only) &&
    f.port.trim() === String(a.port) &&
    f.entry.trim() === (a.entry_path ?? "") &&
    sameAccess(f, a);
  const {
    form,
    setForm,
    reset: resetForm,
    dirty,
  } = useServerForm(
    access.data,
    (a): Form => ({
      domain: a?.domain ?? "",
      certificate: a?.certificate ?? "",
      webServer: !!a?.web_server,
      edgeOnly: !!a?.edge_only,
      port: a ? String(a.port) : "",
      entry: a?.entry_path ?? "",
      ...accessForm(a),
    }),
    same,
  );
  const domain = norm(form.domain);
  const portChanged = !!access.data && form.port.trim() !== String(access.data.port);
  const entryChanged = !!access.data && form.entry.trim() !== (access.data.entry_path ?? "");
  const splitSave =
    (portChanged || entryChanged) && !!access.data && listenChanged(form, access.data);
  const closed = !!access.data?.edge_only;
  const closing = !!domain && form.webServer && form.edgeOnly && !closed;
  function reset() {
    resetForm();
    clear();
  }
  async function save() {
    if (splitSave) return;
    clear();
    const port = Number(form.port.trim());
    if (!/^\d+$/.test(form.port.trim()) || port < 1 || port > 65535) {
      setErrors({
        port: t("settings.public.portInvalid"),
      });
      return;
    }
    const entry = form.entry.trim();
    if (entryChanged && !SECRET_PATH_RE.test(entry)) {
      setErrors({ entry_path: t("settings.panel.entryInvalid") });
      return;
    }
    await run(async () => {
      const a = await qc.fetchQuery({
        ...queries.panelAccess(),
        staleTime: 0,
      });
      const body: PanelAccess = {
        domain: domain,
        certificate: domain ? form.certificate : "",
        web_server: domain ? form.webServer : undefined,
        edge_only:
          domain && form.webServer && form.edgeOnly !== !!a.edge_only ? form.edgeOnly : undefined,
        entry_path: entryChanged ? entry : undefined,
        port,
        listen:
          access.data && listenChanged(form, access.data)
            ? { family: form.family, interfaces: form.ifaces }
            : undefined,
      };
      const { data } = await withSudo(() =>
        updatePanelAccess({
          body,
        }),
      );
      storeAccess(qc, data);
      reset();
      if (data.restart) {
        notifySuccess(t("settings.panel.restarting"));
        const url = portChanged
          ? urlOnPort(data.urls, data.port, window.location.hostname)
          : window.location.origin + (data.entry_path ?? "");
        if (url) setTimeout(() => window.location.assign(url), 4000);
      } else {
        notifySuccess(
          t(
            data.pending?.edge_only
              ? "settings.panel.closePending"
              : data.pending
                ? "settings.access.pendingSaved"
                : "settings.panel.saved",
          ),
        );
      }
    });
  }
  return (
    <>
      <SettingsPanelName />
      <FormSection
        title={t("settings.panel.title")}
        description={t("settings.panel.hint")}
        footer={
          <div className="flex justify-end gap-2 border-t px-4 py-3">
            {dirty ? (
              <Button type="button" variant="ghost" onClick={reset}>
                {t("common.cancel")}
              </Button>
            ) : null}
            <Button type="submit" form="settings-panel" disabled={!dirty || busy || splitSave}>
              {busy ? <Spinner /> : null}
              {t("common.save")}
            </Button>
          </div>
        }
      >
        {access.isPending ? (
          <Skeleton className="h-64" />
        ) : (
          <form
            id="settings-panel"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <FieldGroup className="gap-5">
              {access.data ? <PanelPending access={access.data} /> : null}
              <div className="grid gap-4 sm:grid-cols-[1fr_160px]">
                <Field data-invalid={!!errors.domain || undefined}>
                  <FieldLabel htmlFor="p-domain">{t("settings.panel.domain")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="p-domain"
                    disabled={closed}
                    value={form.domain}
                    onChange={(e) => setForm((f) => ({ ...f, domain: e.target.value }))}
                    placeholder="panel.example.com"
                    autoComplete="off"
                  />
                  <FieldDescription>
                    {t(closed ? "settings.panel.edgeOnlyLocked" : "settings.panel.domainHint")}
                  </FieldDescription>
                  {errors.domain ? <FieldError>{errors.domain}</FieldError> : null}
                </Field>
                <Field data-invalid={!!errors.port || undefined}>
                  <FieldLabel htmlFor="p-port">{t("settings.panel.port")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="p-port"
                    value={form.port}
                    onChange={(e) => setForm((f) => ({ ...f, port: e.target.value }))}
                    inputMode="numeric"
                    autoComplete="off"
                  />
                  {errors.port ? <FieldError>{errors.port}</FieldError> : null}
                </Field>
              </div>
              {domain ? (
                <PanelCertField
                  id="p-cert"
                  value={form.certificate}
                  onValueChange={(v) => setForm((f) => ({ ...f, certificate: v }))}
                  domain={domain}
                  noneLabel={t("settings.panel.noCertificate")}
                  hint={t("settings.panel.certificateHint")}
                  error={errors.certificate}
                />
              ) : null}
              {domain ? (
                <Field orientation="horizontal">
                  <FieldContent>
                    <FieldLabel htmlFor="p-web">{t("settings.panel.webServer")}</FieldLabel>
                    <FieldDescription>
                      {t("settings.panel.webServerHint", { domain })}
                    </FieldDescription>
                  </FieldContent>
                  <Switch
                    id="p-web"
                    disabled={closed}
                    checked={form.webServer}
                    onCheckedChange={(v) => setForm((f) => ({ ...f, webServer: v }))}
                  />
                </Field>
              ) : null}
              {domain && form.webServer ? (
                <Field orientation="horizontal" data-invalid={!!errors.edge_only || undefined}>
                  <FieldContent>
                    <FieldLabel htmlFor="p-edge-only">{t("settings.panel.edgeOnly")}</FieldLabel>
                    <FieldDescription>
                      {t("settings.panel.edgeOnlyHint", { domain, port: form.port.trim() })}
                    </FieldDescription>
                    {errors.edge_only ? <FieldError>{errors.edge_only}</FieldError> : null}
                  </FieldContent>
                  <Switch
                    id="p-edge-only"
                    checked={form.edgeOnly}
                    onCheckedChange={(v) => setForm((f) => ({ ...f, edgeOnly: v }))}
                  />
                </Field>
              ) : null}
              {closing ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("settings.panel.edgeOnlyWarning")}</AlertDescription>
                </Alert>
              ) : null}
              <Field data-invalid={!!errors.entry_path || undefined}>
                <FieldLabel htmlFor="p-entry">{t("settings.panel.entry")}</FieldLabel>
                <div className="flex gap-2">
                  <Input
                    className="font-mono"
                    id="p-entry"
                    value={form.entry}
                    onChange={(e) => setForm((f) => ({ ...f, entry: e.target.value }))}
                    autoComplete="off"
                    spellCheck="false"
                  />
                  <Button
                    type="button"
                    variant="outline"
                    onClick={() => setForm((f) => ({ ...f, entry: randomSecretPath() }))}
                  >
                    <RefreshCw />
                    {t("settings.panel.entryGenerate")}
                  </Button>
                </div>
                {errors.entry_path ? (
                  <FieldError>{errors.entry_path}</FieldError>
                ) : (
                  <FieldDescription>{t("settings.panel.entryHint")}</FieldDescription>
                )}
              </Field>
              {entryChanged ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("settings.panel.entryWarning")}</AlertDescription>
                </Alert>
              ) : null}
              {portChanged ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("settings.panel.portWarning")}</AlertDescription>
                </Alert>
              ) : null}
              {access.data ? (
                <>
                  <FieldSeparator />
                  <PanelListenFields
                    access={access.data}
                    form={form}
                    onChange={(patch) => setForm((f) => ({ ...f, ...patch }))}
                    errors={errors}
                    edgeDomain={domain && form.webServer ? domain : ""}
                  />
                </>
              ) : null}
              {splitSave ? <ErrorAlert>{t("settings.panel.splitSave")}</ErrorAlert> : null}
              {message ? <ErrorAlert>{message}</ErrorAlert> : null}
              {access.data?.urls.length ? (
                <div className="flex flex-col gap-1">
                  <span className="text-sm font-medium">{t("settings.panel.urls")}</span>
                  {access.data.urls.map((u) => (
                    <a
                      key={u}
                      href={u}
                      target="_blank"
                      rel="noopener"
                      className="text-muted-foreground hover:text-foreground flex items-center gap-1.5 font-mono text-xs"
                    >
                      {u}
                      <ExternalLink className="size-3" />
                    </a>
                  ))}
                </div>
              ) : null}
            </FieldGroup>
          </form>
        )}
      </FormSection>
      <SettingsPublic />
    </>
  );
}
