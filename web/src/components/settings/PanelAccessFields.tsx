import { useDeadline } from "@/composables/deadline";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { ExternalLink, Lock, Timer, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { cancelPanelAccess, confirmPanelAccess, type PanelAccessView } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { TextLink } from "@/components/kit/text-button";
import { accessSources, sourceLabel } from "@/components/firewall/fw";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { Chip } from "@/components/kit/chip";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

type Family = "any" | "ipv4" | "ipv6";

export type AccessForm = {
  family: Family;
  ifaces: string[];
};

export function accessForm(a?: PanelAccessView): AccessForm {
  return {
    family: a?.listen?.family ?? "any",
    ifaces: [...(a?.listen?.interfaces ?? [])].sort(),
  };
}

export function listenChanged(f: AccessForm, a: PanelAccessView) {
  return (
    f.family !== (a.listen?.family ?? "any") || !sameList(f.ifaces, a.listen?.interfaces ?? [])
  );
}

export function sameAccess(f: AccessForm, a: PanelAccessView) {
  return !listenChanged(f, a);
}

function sameList(a: string[], b: string[]) {
  const x = [...a].sort();
  const y = [...b].sort();
  return x.length === y.length && x.every((v, i) => v === y[i]);
}

function countdown(s: number) {
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

function hostOf(u: string) {
  try {
    return new URL(u).host;
  } catch {
    return "";
  }
}

export function storeAccess(qc: QueryClient, data: PanelAccessView) {
  qc.setQueryData(queries.panelAccess().queryKey, data);
  void qc.invalidateQueries({ queryKey: queries.controllerAccess().queryKey });
  void qc.invalidateQueries({ queryKey: ["firewall"] });
}

export function PanelPending({ access }: { access: PanelAccessView }) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [busy, setBusy] = useState("");
  const pending = access.pending;
  const secondsLeft = useDeadline(pending?.expires, () => {
    void qc.invalidateQueries({ queryKey: ["panel"] });
  });
  if (!pending) return null;
  const here = pending.urls.some((u) => hostOf(u) === location.host);
  const pendingList = pending.listen.interfaces.length
    ? pending.listen.interfaces.join(", ")
    : t("settings.access.everyInterface");
  async function confirm() {
    setBusy("confirm");
    try {
      const { data } = await withSudo(() => confirmPanelAccess());
      storeAccess(qc, data);
      notifySuccess(t("settings.access.confirmed"));
    } catch (err) {
      notifyError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  async function cancel() {
    setBusy("cancel");
    try {
      const { data } = await withSudo(() => cancelPanelAccess());
      storeAccess(qc, data);
    } catch (err) {
      notifyError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  return (
    <Alert variant="warning">
      <Timer />
      <AlertTitle>
        {pending.edge_only
          ? t("settings.access.pendingClose", { port: access.port, left: countdown(secondsLeft) })
          : t("settings.access.pendingTitle", { list: pendingList, left: countdown(secondsLeft) })}
      </AlertTitle>
      <AlertDescription className="flex flex-col gap-2">
        <span>
          {pending.edge_only
            ? t(here ? "settings.access.confirmClose" : "settings.access.openDomain")
            : t(here ? "settings.access.confirmHere" : "settings.access.openNew")}
        </span>
        {!here ? (
          <span className="flex flex-col font-mono text-xs">
            {pending.urls.map((u) => (
              <a
                key={u}
                href={u}
                target="_blank"
                rel="noopener"
                className="flex items-center gap-1 break-all hover:underline"
              >
                {u}
                <ExternalLink className="size-3 shrink-0" />
              </a>
            ))}
          </span>
        ) : null}
      </AlertDescription>
      <AlertAction>
        {here ? (
          <Button type="button" disabled={!!busy} onClick={() => void confirm()}>
            {busy === "confirm" ? <Spinner swap /> : <Lock />}
            {t("settings.access.confirm")}
          </Button>
        ) : null}
        <Button type="button" variant="outline" disabled={!!busy} onClick={() => void cancel()}>
          {busy === "cancel" ? <Spinner /> : null}
          {t("common.cancel")}
        </Button>
      </AlertAction>
    </Alert>
  );
}

type FieldsProps = {
  access: PanelAccessView;
  form: AccessForm;
  onChange: (patch: Partial<AccessForm>) => void;
  errors: Record<string, string>;
  edgeDomain: string;
};

export function PanelListenFields({ access, form, onChange, errors, edgeDomain }: FieldsProps) {
  const { t } = useTranslation();
  const fw = useQuery(queries.firewall());
  const fwConfig = fw.data?.pending?.config ?? fw.data?.config;
  const sources = fwConfig ? accessSources(fwConfig, "panel") : [];
  const publicOff = !access.public?.enabled && (access.restricted || form.ifaces.length > 0);
  const edgeBlocks = form.ifaces.length > 0 && !!edgeDomain;
  const familyOptions = (["any", "ipv4", "ipv6"] as const).map((v) => ({
    value: v,
    label: t(`settings.panel.family.${v}`),
  }));
  function toggleIface(name: string) {
    onChange({
      ifaces: form.ifaces.includes(name)
        ? form.ifaces.filter((x) => x !== name)
        : [...form.ifaces, name].sort(),
    });
  }
  return (
    <>
      {access.edge_only ? (
        <Field data-invalid={!!errors.listen || undefined}>
          <FieldLabel>{t("settings.panel.listen")}</FieldLabel>
          <FieldDescription>
            {t("settings.access.closed", { domain: access.domain ?? "" })}
          </FieldDescription>
          {errors.listen ? <FieldError>{errors.listen}</FieldError> : null}
        </Field>
      ) : (
        <Field data-invalid={!!errors.listen || undefined}>
          <FieldLabel>{t("settings.panel.listen")}</FieldLabel>
          <SegmentedControl
            value={form.family}
            options={familyOptions}
            onValueChange={(v) => onChange({ family: v })}
          />
          <div className="flex flex-wrap gap-1.5">
            {[
              ...access.host_interfaces,
              ...form.ifaces
                .filter((n) => !access.host_interfaces.some((i) => i.name === n))
                .map((name) => ({ name, addresses: [] })),
            ].map((i) => {
              const on = form.ifaces.includes(i.name);
              return (
                <Chip
                  key={i.name}
                  selected={on}
                  title={i.addresses.map((a) => a.address).join(", ")}
                  className="font-mono"
                  onClick={() => toggleIface(i.name)}
                >
                  {i.name}
                </Chip>
              );
            })}
          </div>
          {errors.listen ? (
            <FieldError>{errors.listen}</FieldError>
          ) : (
            <FieldDescription>
              {form.ifaces.length
                ? t("settings.panel.listenSome", { list: form.ifaces.join(", ") })
                : t("settings.panel.listenAll")}
            </FieldDescription>
          )}
        </Field>
      )}
      <Field>
        <FieldLabel>{t("settings.panel.allow")}</FieldLabel>
        <span className={cn(["font-mono text-sm", !sources.length && "text-muted-foreground"])}>
          {sources.length
            ? sources.map((x) => sourceLabel(x, fwConfig?.lists ?? [])).join(", ")
            : t("settings.panel.allowAll")}
        </span>
        <FieldDescription>
          {t("settings.panel.allowHint")}{" "}
          <TextLink to="/firewall?access=panel#inbound">{t("settings.panel.allowEdit")}</TextLink>
        </FieldDescription>
      </Field>
      {edgeBlocks ? (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription>
            {t("settings.access.edgeBlocks", { domain: edgeDomain })}
          </AlertDescription>
        </Alert>
      ) : null}
      {listenChanged(form, access) && !edgeBlocks ? (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription>{t("settings.panel.listenWarning")}</AlertDescription>
        </Alert>
      ) : null}
      {publicOff ? (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription>{t("settings.access.publicOff")}</AlertDescription>
        </Alert>
      ) : null}
    </>
  );
}
