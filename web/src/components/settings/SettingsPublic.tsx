import { useTranslation } from "react-i18next";
import { useState } from "react";
import { ExternalLink, Power, PowerOff, RefreshCw, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { updatePanelAccess, type PanelAccessView, type PanelPublic } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import FormSection from "@/components/FormSection";
import FamilyControl from "@/components/FamilyControl";
import ListenPicker, { sameListen } from "@/components/ListenPicker";
import { useNodeCompat } from "@/composables/nodeSwitch";
import { toFamily, type IpFamily } from "@/lib/family";
import { publicOrigin } from "@/composables/publicOrigin";
import PanelCertField from "@/components/settings/PanelCertField";
import PublicUnreachable from "@/components/settings/PublicUnreachable";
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
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { Spinner } from "@/components/kit/spinner";
import { describeError, formErrors, notifySuccess } from "@/composables/feedback";
import { useServerForm } from "@/composables/serverForm";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

type Form = {
  port: string;
  domain: string;
  certificate: string;
  webServer: boolean;
  edgeOnly: boolean;
  family: IpFamily;
  ifaces: string[];
  path: string;
};
type Props = Record<string, never>;
export default function SettingsPublic(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const access = useQuery(queries.panelAccess());
  const on = !!access.data?.public?.enabled;
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState("");
  const [enableOpen, setEnableOpen] = useState(false);
  const [disableOpen, setDisableOpen] = useState(false);
  const [dialogError, setDialogError] = useState("");
  const norm = (d: string) => d.trim().toLowerCase();
  function movedFrom(f: Form, a?: PanelAccessView) {
    const p = a?.public;
    if (!p?.enabled) return false;
    return (
      f.port.trim() !== String(p.port ?? "") ||
      norm(f.domain) !== (p.domain ?? "") ||
      (!!norm(f.domain) && f.webServer !== !!p.web_server)
    );
  }
  function changedFrom(f: Form, a?: PanelAccessView) {
    const p = a?.public;
    if (!p?.enabled) return false;
    return (
      movedFrom(f, a) ||
      (norm(f.domain) ? f.certificate : "") !== (p.certificate ?? "") ||
      f.family !== (p.family ?? "any") ||
      !sameListen(f.ifaces, p.interfaces ?? []) ||
      f.path.trim() !== (p.path ?? "") ||
      (!!norm(f.domain) && f.webServer && f.edgeOnly) !== !!p.edge_only
    );
  }
  const {
    form,
    setForm,
    reset: resetForm,
    dirty,
  } = useServerForm(
    access.data,
    (a): Form => ({
      port: a?.public?.port ? String(a.public.port) : "",
      domain: a?.public?.domain ?? "",
      certificate: a?.public?.certificate ?? "",
      webServer: !!a?.public?.web_server,
      edgeOnly: !!a?.public?.edge_only,
      family: toFamily(a?.public?.family),
      ifaces: [...(a?.public?.interfaces ?? [])],
      path: a?.public?.path ?? "",
    }),
    (f, a) => !changedFrom(f, a),
  );
  const domain = norm(form.domain);
  const moved = movedFrom(form, access.data);
  const edgeOnly = !!domain && form.webServer && form.edgeOnly;
  const closing = edgeOnly && !access.data?.public?.edge_only;
  const { compat } = useNodeCompat();
  const ifacesWithWeb = !!domain && form.webServer && form.ifaces.length > 0;
  const pathChanged = !!access.data?.public && form.path.trim() !== (access.data.public.path ?? "");
  function reset() {
    resetForm();
    setErrors({});
    setMessage("");
  }
  function portValue(): number | undefined {
    const v = form.port.trim();
    const n = Number(v);
    return /^\d+$/.test(v) && n >= 1 && n <= 65535 ? n : undefined;
  }
  async function send(pub: PanelPublic) {
    const a = await qc.fetchQuery({
      ...queries.panelAccess(),
      staleTime: 0,
    });
    const body = {
      domain: a.domain,
      certificate: a.certificate,
      port: a.port,
      public: pub,
    };
    const { data } = await withSudo(() =>
      updatePanelAccess({
        body,
      }),
    );
    qc.setQueryData(queries.panelAccess().queryKey, data);
    void qc.invalidateQueries({
      queryKey: queries.controllerAccess().queryKey,
    });
    void qc.invalidateQueries({
      queryKey: ["firewall"],
    });
    reset();
    return data;
  }
  async function save() {
    setErrors({});
    setMessage("");
    const port = portValue();
    if (port === undefined) {
      setErrors({
        "public.port": t("settings.public.portInvalid"),
      });
      return;
    }
    const path = form.path.trim();
    if (pathChanged && !SECRET_PATH_RE.test(path)) {
      setErrors({ "public.path": t("settings.panel.entryInvalid") });
      return;
    }
    setBusy("save");
    try {
      const data = await send({
        enabled: true,
        port,
        domain: domain,
        certificate: domain ? form.certificate : "",
        web_server: domain ? form.webServer : undefined,
        edge_only: edgeOnly,
        family: form.family,
        interfaces: form.ifaces,
        path: pathChanged ? path : undefined,
      });
      if (data.restart) {
        notifySuccess(t("settings.public.restarting"));
      } else {
        notifySuccess(t("settings.public.saved"));
      }
    } catch (err) {
      const fe = formErrors(err, [
        "public.port",
        "public.domain",
        "public.certificate",
        "public.web_server",
        "public.edge_only",
        "public.family",
        "public.interfaces",
        "public.path",
      ]);
      setErrors(fe.fields);
      setMessage(fe.message);
    } finally {
      setBusy("");
    }
  }
  async function toggle(enabled: boolean) {
    setBusy(enabled ? "enable" : "disable");
    setDialogError("");
    try {
      await send({
        enabled,
        port: 0,
      });
      setEnableOpen(false);
      setDisableOpen(false);
      notifySuccess(t(enabled ? "settings.public.enabled" : "settings.public.disabled"));
    } catch (err) {
      setDialogError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  function openDialog(enable: boolean) {
    setDialogError("");
    if (enable) setEnableOpen(true);
    else setDisableOpen(true);
  }
  const changes = [
    {
      text: t("settings.public.changeHooks"),
    },
    {
      text: t("settings.public.changeMcp"),
    },
    {
      text: t("settings.public.changeMain"),
    },
  ];
  return (
    <>
      <FormSection
        title={t("settings.public.title")}
        description={t("settings.public.hint")}
        footer={
          on && !access.isError ? (
            <div className="flex flex-wrap items-center gap-2 border-t px-4 py-3">
              <Button
                type="button"
                variant="ghost"
                disabled={!!busy}
                onClick={() => {
                  openDialog(false);
                }}
              >
                <PowerOff />
                {t("settings.public.disable")}
              </Button>
              <div className="ml-auto flex gap-2">
                {dirty ? (
                  <Button type="button" variant="ghost" disabled={!!busy} onClick={reset}>
                    {t("common.cancel")}
                  </Button>
                ) : null}
                <Button
                  type="submit"
                  form="settings-public"
                  disabled={!dirty || ifacesWithWeb || !!busy}
                >
                  {busy === "save" ? <Spinner /> : null}
                  {t("common.save")}
                </Button>
              </div>
            </div>
          ) : undefined
        }
      >
        {access.isPending ? (
          <Skeleton className="h-24" />
        ) : access.isError ? (
          <ErrorAlert>{describeError(access.error)}</ErrorAlert>
        ) : !on ? (
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span className="text-muted-foreground text-xs">{t("settings.public.off")}</span>
            <Button
              variant="outline"
              disabled={!!busy}
              onClick={() => {
                openDialog(true);
              }}
            >
              <Power />
              {t("settings.public.enable")}
            </Button>
          </div>
        ) : (
          <form
            id="settings-public"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <FieldGroup className="gap-5">
              <div className="grid gap-4 sm:grid-cols-[1fr_160px]">
                <Field data-invalid={!!errors["public.domain"] || undefined}>
                  <FieldLabel htmlFor="pub-domain">{t("settings.panel.domain")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="pub-domain"
                    value={form.domain}
                    onChange={(e) => setForm((f) => ({ ...f, domain: e.target.value }))}
                    placeholder="hooks.example.com"
                    autoComplete="off"
                  />
                  <FieldDescription>{t("settings.public.domainHint")}</FieldDescription>
                  {errors["public.domain"] ? (
                    <FieldError>{errors["public.domain"]}</FieldError>
                  ) : null}
                </Field>
                <Field data-invalid={!!errors["public.port"] || undefined}>
                  <FieldLabel htmlFor="pub-port">{t("settings.panel.port")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="pub-port"
                    value={form.port}
                    onChange={(e) => setForm((f) => ({ ...f, port: e.target.value }))}
                    inputMode="numeric"
                    autoComplete="off"
                  />
                  {errors["public.port"] ? <FieldError>{errors["public.port"]}</FieldError> : null}
                </Field>
              </div>
              {domain ? (
                <PanelCertField
                  id="pub-cert"
                  value={form.certificate}
                  onValueChange={(v) => setForm((f) => ({ ...f, certificate: v }))}
                  domain={domain}
                  noneLabel={t("settings.public.ownCertificate")}
                  hint={t("settings.public.certificateHint")}
                  error={errors["public.certificate"]}
                />
              ) : null}
              {domain ? (
                <Field
                  orientation="horizontal"
                  data-invalid={!!errors["public.web_server"] || undefined}
                >
                  <FieldContent>
                    <FieldLabel htmlFor="pub-web">{t("settings.panel.webServer")}</FieldLabel>
                    <FieldDescription>
                      {t("settings.public.webServerHint", { domain })}
                    </FieldDescription>
                    {errors["public.web_server"] ? (
                      <FieldError>{errors["public.web_server"]}</FieldError>
                    ) : null}
                  </FieldContent>
                  <Switch
                    id="pub-web"
                    checked={form.webServer}
                    onCheckedChange={(v) =>
                      setForm((f) => ({
                        ...f,
                        webServer: v,
                        edgeOnly: v && f.edgeOnly,
                      }))
                    }
                  />
                </Field>
              ) : null}
              {domain && form.webServer ? (
                <Field
                  orientation="horizontal"
                  data-invalid={!!errors["public.edge_only"] || undefined}
                >
                  <FieldContent>
                    <FieldLabel htmlFor="pub-edge-only">{t("settings.panel.edgeOnly")}</FieldLabel>
                    <FieldDescription>
                      {t("settings.public.edgeOnlyHint", {
                        domain,
                        port: form.port.trim(),
                      })}
                    </FieldDescription>
                    {errors["public.edge_only"] ? (
                      <FieldError>{errors["public.edge_only"]}</FieldError>
                    ) : null}
                  </FieldContent>
                  <Switch
                    id="pub-edge-only"
                    checked={form.edgeOnly}
                    onCheckedChange={(v) => setForm((f) => ({ ...f, edgeOnly: v }))}
                  />
                </Field>
              ) : null}
              {closing ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("settings.public.edgeOnlyWarning")}</AlertDescription>
                </Alert>
              ) : null}
              <Field
                data-invalid={
                  !!(ifacesWithWeb || errors["public.family"] || errors["public.interfaces"]) ||
                  undefined
                }
              >
                <FieldLabel>
                  {t(edgeOnly ? "settings.public.ifaces" : "settings.public.family")}
                </FieldLabel>
                {compat === "behind" ? (
                  edgeOnly ? null : (
                    <FamilyControl
                      value={form.family}
                      onValueChange={(family) => setForm((f) => ({ ...f, family }))}
                    />
                  )
                ) : (
                  <ListenPicker
                    mode="interface"
                    interfaces={access.data?.host_interfaces ?? []}
                    value={form.ifaces}
                    onValueChange={(ifaces) => setForm((f) => ({ ...f, ifaces }))}
                    family={form.family}
                    onFamilyChange={
                      edgeOnly ? undefined : (family) => setForm((f) => ({ ...f, family }))
                    }
                  />
                )}
                {compat === "behind" ? (
                  <FieldDescription>{t("settings.public.ifacesNeedUpdate")}</FieldDescription>
                ) : ifacesWithWeb ? (
                  <FieldError>{t("settings.public.ifacesWithWeb")}</FieldError>
                ) : errors["public.family"] || errors["public.interfaces"] ? (
                  <FieldError>{errors["public.family"] || errors["public.interfaces"]}</FieldError>
                ) : (
                  <FieldDescription>{t("settings.public.familyHint")}</FieldDescription>
                )}
              </Field>
              {form.ifaces.length && !ifacesWithWeb ? (
                <Alert variant="warning" data-slot="public-ifaces-warning">
                  <TriangleAlert />
                  <AlertDescription className="text-pretty">
                    {t("settings.public.ifacesWarning")}
                  </AlertDescription>
                </Alert>
              ) : null}
              <Field data-invalid={!!errors["public.path"] || undefined}>
                <FieldLabel htmlFor="pub-path">{t("settings.public.path")}</FieldLabel>
                <div className="flex gap-2">
                  <Input
                    className="font-mono"
                    id="pub-path"
                    value={form.path}
                    onChange={(e) => setForm((f) => ({ ...f, path: e.target.value }))}
                    autoComplete="off"
                    spellCheck="false"
                  />
                  <Button
                    type="button"
                    variant="outline"
                    onClick={() => setForm((f) => ({ ...f, path: randomSecretPath() }))}
                  >
                    <RefreshCw />
                    {t("settings.panel.entryGenerate")}
                  </Button>
                </div>
                {errors["public.path"] ? (
                  <FieldError>{errors["public.path"]}</FieldError>
                ) : (
                  <FieldDescription>{t("settings.public.pathHint")}</FieldDescription>
                )}
              </Field>
              {pathChanged ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("settings.public.pathWarning")}</AlertDescription>
                </Alert>
              ) : null}
              {moved ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("settings.public.moveWarning")}</AlertDescription>
                </Alert>
              ) : null}
              {message ? <ErrorAlert>{message}</ErrorAlert> : null}
              {access.data?.public_url ? (
                <div className="flex flex-col gap-1">
                  <span className="text-sm font-medium">{t("settings.public.url")}</span>
                  <a
                    href={access.data.public_url}
                    target="_blank"
                    rel="noopener"
                    className="text-muted-foreground hover:text-foreground flex items-center gap-1.5 font-mono text-xs break-all"
                  >
                    {access.data.public_url}
                    <ExternalLink className="size-3 shrink-0" />
                  </a>
                  <span className="text-muted-foreground text-sm">
                    {t("settings.public.urlHint")}
                  </span>
                </div>
              ) : publicOrigin(access.data) === null ? (
                <PublicUnreachable link={false} />
              ) : null}
            </FieldGroup>
          </form>
        )}
      </FormSection>
      <ConfirmDialog
        open={enableOpen}
        onOpenChange={setEnableOpen}
        title={t("settings.public.enableTitle")}
        icon={Power}
        message={t("settings.public.enableText")}
        items={changes}
        action={t("settings.public.enable")}
        destructive={false}
        busy={busy === "enable"}
        error={dialogError}
        onConfirm={() => {
          void toggle(true);
        }}
      />
      <ConfirmDialog
        open={disableOpen}
        onOpenChange={setDisableOpen}
        title={t("settings.public.disableTitle")}
        icon={PowerOff}
        message={t("settings.public.disableText")}
        action={t("settings.public.disable")}
        busy={busy === "disable"}
        error={dialogError}
        onConfirm={() => {
          void toggle(false);
        }}
      />
    </>
  );
}
