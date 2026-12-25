import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import FormActions from "@/components/FormActions";
import { TriangleAlert } from "lucide-react";
import { updateNodeEndpoint, type NodeEndpointStatus } from "@/api/gen";
import StatusDot from "@/components/StatusDot";
import SuggestInput from "@/components/SuggestInput";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { TextButton } from "@/components/kit/text-button";
import { copyText, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

const DEFAULT_ENDPOINT_PORT = 42010;

type Props = {
  status?: NodeEndpointStatus;
  nodes?: number;
  open: boolean;
  onOpenChange?: (value: boolean) => void;
  onSaved?: (status: NodeEndpointStatus) => void;
};

export function endpointTone(s?: NodeEndpointStatus) {
  if (!s?.enabled) return "off" as const;
  if (s.listening) return "ok" as const;
  return s.error ? ("err" as const) : ("busy" as const);
}

export default function EndpointSheet({ status, nodes = 0, open, onOpenChange, onSaved }: Props) {
  const { t } = useTranslation();
  const [enabled, setEnabled] = useState(false);
  const [port, setPort] = useState("");
  const [host, setHost] = useState("");
  const ifaces = useQuery({ ...queries.controllerInterfaces(), retry: false, enabled: open });
  const external = useQuery({ ...queries.controllerExternalAddress(), enabled: open }).data
    ?.address;
  const hostOptions = [
    ...(external ? [{ value: external, hint: t("settings.external.label") }] : []),
    ...(ifaces.data ?? [])
      .filter((i) => i.up && i.kind !== "loopback")
      .flatMap((i) => i.addresses.map((a) => ({ value: a.address, hint: i.name }))),
  ];
  const { busy, errors, message, run, clear, setErrors } = useSubmit({ known: ["host", "port"] });
  const [synced, setSynced] = useState<string>("");
  const key = open && status ? "open" : "";
  if (key !== synced) {
    setSynced(key);
    if (key) {
      setEnabled(status?.enabled ?? false);
      setPort(String(status?.port || DEFAULT_ENDPOINT_PORT));
      setHost(status?.host ?? "");
      clear();
    }
  }
  const moved =
    nodes > 0 &&
    !!status?.enabled &&
    (Number(port) !== (status.port || DEFAULT_ENDPOINT_PORT) ||
      host.trim() !== (status.host ?? ""));
  function submit() {
    if (!/^\d+$/.test(port.trim())) {
      clear();
      setErrors({ port: t("nodes.endpoint.portInvalid") });
      return;
    }
    return run(async () => {
      const { data } = await withSudo(() =>
        updateNodeEndpoint({
          body: { enabled, port: Number(port.trim()), host: host.trim() },
        }),
      );
      notifySuccess(enabled ? t("nodes.endpoint.saved") : t("nodes.endpoint.turnedOff"));
      onSaved?.(data);
      onOpenChange?.(false);
    });
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("nodes.endpoint.title")}</SheetTitle>
          <SheetDescription>{t("nodes.endpoint.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          {status ? (
            <SheetSection title={t("nodes.endpoint.status")}>
              <dl className="grid grid-cols-[minmax(0,10rem)_1fr] gap-x-4 gap-y-2.5 text-sm">
                <dt className="text-muted-foreground">{t("nodes.endpoint.state")}</dt>
                <dd className="flex min-w-0 flex-col gap-0.5">
                  <span className="flex items-center gap-1.5">
                    <StatusDot tone={endpointTone(status)} />
                    {!status.enabled
                      ? t("nodes.endpoint.off")
                      : status.listening
                        ? t("nodes.endpoint.listening")
                        : t("nodes.endpoint.notListening")}
                  </span>
                  {status.enabled && status.error ? (
                    <span className="text-destructive-fg break-words">{status.error}</span>
                  ) : null}
                </dd>
                <dt className="text-muted-foreground">{t("nodes.endpoint.address")}</dt>
                <dd className="font-mono break-all">{status.address || "—"}</dd>
                <dt className="text-muted-foreground">{t("nodes.endpoint.fingerprint")}</dt>
                <dd className="min-w-0">
                  <TextButton
                    title={`${status.fingerprint} · ${t("common.copy")}`}
                    onClick={() => {
                      void copyText(status.fingerprint);
                    }}
                    className="text-foreground block max-w-full truncate font-mono"
                  >
                    {status.fingerprint}
                  </TextButton>
                </dd>
              </dl>
            </SheetSection>
          ) : null}
          <SheetSection title={t("nodes.endpoint.settings")}>
            <form
              id="node-endpoint"
              onSubmit={(e) => {
                e.preventDefault();
                void submit();
              }}
              className="flex flex-col gap-4"
            >
              <Field orientation="horizontal" className="items-start">
                <Switch id="ep-enabled" checked={enabled} onCheckedChange={setEnabled} />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="ep-enabled">{t("nodes.endpoint.enabled")}</FieldLabel>
                  <FieldDescription>{t("nodes.endpoint.enabledHint")}</FieldDescription>
                </div>
              </Field>
              <Field data-invalid={!!errors.host || undefined}>
                <FieldLabel htmlFor="ep-host">{t("nodes.endpoint.host")}</FieldLabel>
                <SuggestInput
                  id="ep-host"
                  value={host}
                  onValueChange={setHost}
                  options={hostOptions}
                  maxLength={253}
                  placeholder={status?.address?.replace(/:\d+$/, "").replace(/^\[|\]$/g, "")}
                  spellCheck="false"
                  mono
                />
                <FieldDescription>{t("nodes.endpoint.hostHint")}</FieldDescription>
                {errors.host ? <FieldError>{errors.host}</FieldError> : null}
              </Field>
              <Field data-invalid={!!errors.port || undefined}>
                <FieldLabel htmlFor="ep-port">{t("nodes.endpoint.port")}</FieldLabel>
                <Input
                  id="ep-port"
                  value={port}
                  onChange={(e) => setPort(e.target.value)}
                  inputMode="numeric"
                  className="w-32 font-mono tabular-nums"
                />
                <FieldDescription>{t("nodes.endpoint.portHint")}</FieldDescription>
                {errors.port ? <FieldError>{errors.port}</FieldError> : null}
              </Field>
              {moved ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription className="break-words">
                    {t("nodes.endpoint.moved", { count: nodes, address: status?.address ?? "" })}
                  </AlertDescription>
                </Alert>
              ) : null}
              {message ? <ErrorAlert>{message}</ErrorAlert> : null}
            </form>
          </SheetSection>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="node-endpoint"
            busy={busy}
            disabled={!status}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
