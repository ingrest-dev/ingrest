import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Dynamic } from "@/lib/dynamic";
import { CircleCheck, CircleX } from "lucide-react";
import {
  createAlertChannel,
  testAlertChannel,
  updateAlertChannel,
  type AlertChannel,
  type AlertChannelInput,
} from "@/api/gen";
import PasswordInput from "@/components/PasswordInput";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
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
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { describeError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { useSubmit } from "@/composables/submit";
import ServiceFields from "./ServiceFields";
import ServicePicker from "./ServicePicker";
import { channelServicesQuery, newFields, serviceLabel } from "./channels";

function randomTopic() {
  return `ingrest-${Math.random().toString(36).slice(2, 8)}`;
}

type MinSeverity = AlertChannel["min_severity"];

function startFields(service: string): Record<string, string> {
  return service === "ntfy" ? { topic: randomTopic() } : { ...newFields[service] };
}

type Props = {
  channel?: AlertChannel | null;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSaved?: (channel: AlertChannel) => void;
};
export default function ChannelSheet({
  channel = null,
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const services = useQuery({ ...channelServicesQuery(), enabled: open });
  const [form, updateForm] = useImmer({
    service: "",
    name: "",
    enabled: true,
    minSeverity: "warning" as MinSeverity,
    fields: {} as Record<string, Record<string, string>>,
    paste: false,
    pasted: "",
    cleared: [] as string[],
  });
  const { busy, errors, message, run, fail, clear } = useSubmit();
  const [testing, setTesting] = useState(false);
  const [test, setTest] = useState<{
    ok: boolean;
    error?: string;
  } | null>(null);
  const editing = !!channel;
  const [prevOpen, setPrevOpen] = useState(false);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) reset();
  }
  function reset() {
    const c = channel;
    const service = c?.service ?? "";
    updateForm((d) => {
      Object.assign(d, {
        service,
        name: c?.name ?? "",
        enabled: c?.enabled ?? true,
        minSeverity: c?.min_severity ?? "warning",
        fields: c ? { [service]: { ...c.fields } } : {},
        paste: false,
        pasted: "",
        cleared: [],
      });
    });
    clear();
    setTest(null);
  }
  const [prevForm, setPrevForm] = useState(form);
  if (form !== prevForm) {
    setPrevForm(form);
    setTest(null);
  }
  const all = services.data ?? [];
  const spec = all.find((s) => s.scheme === form.service);
  const schemes = [...new Set([...all.map((s) => s.scheme), form.service])].filter(Boolean).sort();
  const pasting = form.paste;
  const minSeverities = (["none", "info", "warning", "critical"] as const).map((v) => ({
    value: v,
    label: t(`alerts.channel.minSeverities.${v}`),
  }));
  const values = form.fields[form.service] ?? {};
  function pick(service: string) {
    updateForm((d) => {
      d.service = service;
      d.fields[service] ??= startFields(service);
      d.cleared = [];
    });
  }
  function body(): AlertChannelInput {
    const b: AlertChannelInput = {
      name: form.name.trim() || serviceLabel(form.service),
      enabled: form.enabled,
      min_severity: form.minSeverity,
    };
    if (pasting) {
      b.url = form.pasted.trim();
      return b;
    }
    const fields: Record<string, string> = {};
    for (const f of spec?.fields ?? []) {
      const v = values[f.key];
      if (f.secret && !v && editing && form.cleared.includes(f.key)) fields[f.key] = "";
      if (v === undefined || (f.secret && !v)) continue;
      fields[f.key] = v;
    }
    b.service = form.service;
    b.fields = fields;
    return b;
  }
  async function runTest() {
    setTesting(true);
    clear();
    try {
      const { data } = await withSudo(() =>
        testAlertChannel({
          body: {
            id: channel?.id,
            channel: body(),
          },
        }),
      );
      setTest(data);
    } catch (err) {
      fail(err);
    } finally {
      setTesting(false);
    }
  }
  async function submit() {
    await run(async () => {
      const current = channel;
      const { data } = current
        ? await withSudo(() =>
            updateAlertChannel({
              path: {
                id: current.id,
              },
              body: body(),
            }),
          )
        : await withSudo(() =>
            createAlertChannel({
              body: body(),
            }),
          );
      onSaved?.(data);
      notifySuccess(
        t(editing ? "alerts.channel.saved" : "alerts.channel.created", {
          name: data.name,
        }),
      );
      onOpenChange?.(false);
    });
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="sm" initialFocus>
        <SheetHeader>
          <SheetTitle>
            {editing
              ? t("alerts.channel.editTitle", {
                  name: channel?.name,
                })
              : t("alerts.channel.createTitle")}
          </SheetTitle>
          <SheetDescription>{t("alerts.channel.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="alert-channel"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
            className="contents"
          >
            <SheetSection>
              <Field data-invalid={!!errors.service || undefined}>
                <FieldLabel htmlFor="ac-service">{t("alerts.channel.service")}</FieldLabel>
                <ServicePicker
                  id="ac-service"
                  services={schemes}
                  value={form.service}
                  disabled={editing || services.isPending}
                  invalid={!!errors.service || services.isError}
                  onValueChange={pick}
                />
                {errors.service ? <FieldError>{errors.service}</FieldError> : null}
                {services.isError ? <FieldError>{describeError(services.error)}</FieldError> : null}
              </Field>
            </SheetSection>
            <SheetSection>
              <Field data-invalid={!!errors.name}>
                <FieldLabel htmlFor="ac-name">{t("alerts.channel.name")}</FieldLabel>
                <Input
                  id="ac-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  placeholder={serviceLabel(form.service)}
                  autoComplete="off"
                />
                {errors.name ? <FieldError>{errors.name}</FieldError> : null}
              </Field>
              {!spec ? null : (
                <Field orientation="horizontal">
                  <Switch
                    id="ac-paste"
                    checked={form.paste}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.paste = v;
                      })
                    }
                  />
                  <FieldLabel htmlFor="ac-paste">{t("alerts.channel.paste")}</FieldLabel>
                </Field>
              )}
              {pasting ? (
                <Field data-invalid={!!errors.url}>
                  <FieldLabel htmlFor="ac-pasted">{t("alerts.channel.serviceUrl")}</FieldLabel>
                  <PasswordInput
                    id="ac-pasted"
                    value={form.pasted}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.pasted = v;
                      })
                    }
                    autoComplete="off"
                    placeholder={`${form.service}://…`}
                  />
                  <FieldDescription>{t("alerts.channel.pasteHint")}</FieldDescription>
                  {errors.url ? <FieldError>{errors.url}</FieldError> : null}
                </Field>
              ) : spec ? (
                <ServiceFields
                  service={spec}
                  values={values}
                  stored={editing ? (channel?.secret_fields ?? []) : []}
                  cleared={form.cleared}
                  errors={errors}
                  onChange={(key, value) =>
                    updateForm((d) => {
                      (d.fields[d.service] ??= {})[key] = value;
                    })
                  }
                  onClear={(key, on) =>
                    updateForm((d) => {
                      d.cleared = d.cleared.filter((k) => k !== key);
                      if (on) {
                        d.cleared.push(key);
                        (d.fields[d.service] ??= {})[key] = "";
                      }
                    })
                  }
                />
              ) : services.isPending ? (
                <Spinner />
              ) : null}
              {errors.fields ? <FieldError>{errors.fields}</FieldError> : null}
              <Field orientation="horizontal">
                <Switch
                  id="ac-enabled"
                  checked={form.enabled}
                  onCheckedChange={(v) =>
                    updateForm((d) => {
                      d.enabled = v;
                    })
                  }
                />
                <FieldLabel htmlFor="ac-enabled">{t("alerts.channel.enabled")}</FieldLabel>
              </Field>
            </SheetSection>
            <SheetSection>
              <Field data-invalid={!!errors.min_severity || undefined}>
                <FieldLabel>{t("alerts.channel.minSeverity")}</FieldLabel>
                <SegmentedControl
                  value={form.minSeverity}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.minSeverity = v;
                    })
                  }
                  options={minSeverities}
                />
                <FieldDescription>
                  {t(
                    form.minSeverity === "none"
                      ? "alerts.channel.minSeverityNone"
                      : "alerts.channel.minSeverityHint",
                  )}
                </FieldDescription>
                {errors.min_severity ? <FieldError>{errors.min_severity}</FieldError> : null}
              </Field>
            </SheetSection>
            {test || message ? (
              <SheetSection>
                {test ? (
                  <Alert variant={test.ok ? "default" : "destructive"}>
                    <Dynamic is={test.ok ? CircleCheck : CircleX} />
                    <AlertTitle>
                      {test.ok ? t("alerts.channel.testOk") : t("alerts.channel.testFailed")}
                    </AlertTitle>
                    {test.error ? (
                      <AlertDescription className="font-mono text-xs break-words">
                        {test.error}
                      </AlertDescription>
                    ) : null}
                  </Alert>
                ) : null}
                {message ? <ErrorAlert>{message}</ErrorAlert> : null}
              </SheetSection>
            ) : null}
          </form>
        </SheetBody>
        <SheetFooter>
          <Button
            type="button"
            variant="outline"
            disabled={testing || busy}
            onClick={runTest}
            className="mr-auto"
          >
            {testing ? <Spinner /> : null}
            {t("alerts.channel.test")}
          </Button>
          <Button
            type="button"
            variant="outline"
            disabled={busy}
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          <Button type="submit" form="alert-channel" disabled={busy}>
            {busy ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
