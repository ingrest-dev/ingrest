import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { TriangleAlert } from "lucide-react";
import { restorePgPitr, type PgInstance, type PgPitr } from "@/api/gen";
import JobLog from "@/components/JobLog";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { TextButton } from "@/components/kit/text-button";
import { formatDate, toLocalInput, validLocalInput } from "@/composables/datetime";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type Mode = "new" | "inplace";
type Target = "latest" | "time";
type Props = {
  instance: PgInstance;
  pitr: PgPitr;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onFinished?: () => void;
  onRestored?: (id: string) => void;
};
export default function PgPitrRestoreSheet({
  instance,
  pitr,
  open = false,
  onOpenChange,
  onFinished,
  onRestored,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    mode: "new" as Mode,
    target: "time" as Target,
    time: "",
    asOf: "",
    name: "",
    port: "",
    confirm: "",
  });
  const { busy, errors, message, run, clear } = useSubmit({
    known: ["time", "at", "name", "port"],
  });
  const [job, setJob] = useState<{
    id: string;
    instance: string;
  }>();
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      updateForm({
        mode: "new",
        target: "time",
        time: pitr.window ? toLocalInput(pitr.window.to) : "",
        asOf: "",
        name: `${instance.name}-restored`.slice(0, 31),
        port: "",
        confirm: "",
      });
      clear();
      setJob(undefined);
    }
  }
  const modeOptions = [
    {
      value: "new" as const,
      label: t("postgres.pitr.restore.modeNew"),
    },
    {
      value: "inplace" as const,
      label: t("postgres.pitr.restore.modeInplace"),
    },
  ];
  const targetOptions = [
    {
      value: "time" as const,
      label: t("postgres.pitr.restore.toTime"),
    },
    {
      value: "latest" as const,
      label: t("postgres.pitr.restore.toLatest"),
    },
  ];
  const canSubmit = (() => {
    if (form.target === "time" && !validLocalInput(form.time)) return false;
    if (form.asOf && !validLocalInput(form.asOf)) return false;
    if (form.asOf && form.target === "time" && new Date(form.time) > new Date(form.asOf))
      return false;
    if (form.mode === "new") return !!form.name.trim();
    return form.confirm === instance.name;
  })();
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() =>
        restorePgPitr({
          path: {
            id: instance.id,
          },
          body: {
            mode: form.mode,
            time: form.target === "time" ? new Date(form.time).toISOString() : undefined,
            at: form.asOf ? new Date(form.asOf).toISOString() : undefined,
            name: form.mode === "new" ? form.name.trim() : undefined,
            port: form.mode === "new" ? Number(form.port) || 0 : undefined,
          },
        }),
      );
      setJob({
        id: data.job_id,
        instance: data.instance,
      });
    });
  }
  function finished() {
    onFinished?.();
    if (job && form.mode === "new") onRestored?.(job.instance);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>
            {t("postgres.pitr.restore.title", {
              name: instance.name,
            })}
          </SheetTitle>
          <SheetDescription>{t("postgres.pitr.restore.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          {job ? (
            <JobLog jobId={job.id} maxHeight="340px" onFinished={finished} />
          ) : (
            <form
              id="pg-pitr-restore"
              onSubmit={(e) => {
                e.preventDefault();
                void submit();
              }}
            >
              <FieldGroup>
                {pitr.storage_history ? (
                  <Field data-invalid={!!errors.at || (!!form.asOf && !validLocalInput(form.asOf))}>
                    <div className="flex items-center justify-between gap-2">
                      <FieldLabel htmlFor="pitr-as-of">
                        {t("postgres.pitr.restore.asOf")}
                      </FieldLabel>
                      {form.asOf ? (
                        <TextButton
                          type="button"
                          onClick={() =>
                            updateForm((d) => {
                              d.asOf = "";
                            })
                          }
                        >
                          {t("postgres.pitr.restore.asOfNow")}
                        </TextButton>
                      ) : null}
                    </div>
                    <Input
                      id="pitr-as-of"
                      value={form.asOf}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.asOf = e.target.value;
                          if (
                            validLocalInput(d.asOf) &&
                            (!d.time || new Date(d.time) > new Date(d.asOf))
                          )
                            d.time = d.asOf;
                        })
                      }
                      type="datetime-local"
                      step={1}
                      className="tabular-nums"
                    />
                    <FieldDescription>
                      {form.asOf
                        ? t("postgres.pitr.restore.asOfSet")
                        : t("postgres.pitr.restore.asOfHint", { storage: pitr.storage_name ?? "" })}
                    </FieldDescription>
                    {errors.at ? (
                      <FieldError>{errors.at}</FieldError>
                    ) : form.asOf && !validLocalInput(form.asOf) ? (
                      <FieldError>{t("postgres.pitr.restore.asOfIncomplete")}</FieldError>
                    ) : null}
                  </Field>
                ) : null}
                <Field data-invalid={!!errors.time}>
                  <FieldLabel>{t("postgres.pitr.restore.target")}</FieldLabel>
                  <SegmentedControl
                    value={form.target}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.target = v;
                      })
                    }
                    options={targetOptions}
                  />
                  {form.target === "time" ? (
                    <Input
                      value={form.time}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.time = e.target.value;
                        })
                      }
                      type="datetime-local"
                      step={1}
                      className="tabular-nums"
                      aria-label={t("postgres.pitr.restore.toTime")}
                    />
                  ) : null}
                  {pitr.window && !form.asOf ? (
                    <FieldDescription>
                      {t("postgres.pitr.restore.windowHint", {
                        from: formatDate(pitr.window.from),
                        to: formatDate(pitr.window.to),
                      })}
                    </FieldDescription>
                  ) : null}
                  {errors.time ? <FieldError>{errors.time}</FieldError> : null}
                </Field>
                <Field>
                  <FieldLabel>{t("postgres.pitr.restore.mode")}</FieldLabel>
                  <SegmentedControl
                    value={form.mode}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.mode = v;
                      })
                    }
                    options={modeOptions}
                  />
                  <FieldDescription>
                    {form.mode === "new"
                      ? t("postgres.pitr.restore.modeNewHint")
                      : t("postgres.pitr.restore.modeInplaceHint")}
                  </FieldDescription>
                </Field>
                {form.mode === "new" ? (
                  <div className="grid gap-4 sm:grid-cols-[1fr_120px]">
                    <Field data-invalid={!!errors.name}>
                      <FieldLabel htmlFor="pitr-name">{t("postgres.pitr.restore.name")}</FieldLabel>
                      <Input
                        className="font-mono"
                        id="pitr-name"
                        value={form.name}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.name = e.target.value;
                          })
                        }
                        autoComplete="off"
                      />
                      {errors.name ? <FieldError>{errors.name}</FieldError> : null}
                    </Field>
                    <Field data-invalid={!!errors.port}>
                      <FieldLabel htmlFor="pitr-port">{t("postgres.pitr.restore.port")}</FieldLabel>
                      <Input
                        className="font-mono"
                        id="pitr-port"
                        value={form.port}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.port = e.target.value;
                          })
                        }
                        inputMode="numeric"
                        placeholder={t("postgres.pitr.restore.portAuto")}
                      />
                      {errors.port ? <FieldError>{errors.port}</FieldError> : null}
                    </Field>
                  </div>
                ) : (
                  <>
                    <Alert variant="warning">
                      <TriangleAlert />
                      <AlertDescription>
                        {t("postgres.pitr.restore.inplaceWarn", {
                          volume: `ingrest-pg-${instance.name}-prev`,
                        })}
                      </AlertDescription>
                    </Alert>
                    <Field>
                      <FieldLabel htmlFor="pitr-confirm">
                        {t("postgres.pitr.restore.confirm", {
                          name: instance.name,
                        })}
                      </FieldLabel>
                      <Input
                        className="font-mono"
                        id="pitr-confirm"
                        value={form.confirm}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.confirm = e.target.value;
                          })
                        }
                        autoComplete="off"
                      />
                    </Field>
                  </>
                )}
              </FieldGroup>
              {message ? <ErrorAlert className="mt-4">{message}</ErrorAlert> : null}
            </form>
          )}
        </SheetBody>
        <SheetFooter>
          <Button
            type="button"
            variant="outline"
            disabled={busy}
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {job ? t("common.close") : t("common.cancel")}
          </Button>
          {!job ? (
            <Button
              type="submit"
              form="pg-pitr-restore"
              variant={form.mode === "inplace" ? "destructive" : "default"}
              disabled={busy || !canSubmit}
            >
              {busy ? <Spinner /> : null}
              {t("postgres.pitr.restore.run")}
            </Button>
          ) : null}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
