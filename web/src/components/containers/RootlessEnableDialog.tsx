import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import SearchSelect from "@/components/SearchSelect";
import { Info, TriangleAlert } from "lucide-react";
import { enableRootless, type RootlessStatus } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import JobLog from "@/components/JobLog";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { withSudo } from "@/composables/sudo";
import { useSubmit } from "@/composables/submit";

type Mode = "existing" | "new";
type Props = {
  status: RootlessStatus;
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onEnabled?: () => void };
export default function RootlessEnableDialog({
  status,
  open = false,
  onOpenChange,
  onEnabled,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    mode: "existing" as Mode,
    existing: "",
    name: "",
  });
  const { busy, errors, message, run, clear } = useSubmit();
  const [jobId, setJobId] = useState<string>();
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      const first = status.candidates[0]?.name ?? "";
      updateForm({
        mode: first ? "existing" : "new",
        existing: first,
        name: "",
      });
      clear();
      setJobId(undefined);
    }
  }
  const modeOptions = [
    {
      value: "existing" as const,
      label: t("rootless.existing"),
      disabled: !status.candidates.length,
    },
    {
      value: "new" as const,
      label: t("rootless.newUser"),
    },
  ];
  const name = form.mode === "existing" ? form.existing : form.name.trim();
  const ready = status.available;
  async function submit() {
    await run(async () => {
      const { data } = await withSudo(() =>
        enableRootless({
          body: {
            name: name,
            create: form.mode === "new",
          },
        }),
      );
      setJobId(data.job_id);
    });
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[520px]">
        <DialogHeader>
          <DialogTitle>{t("rootless.enableTitle")}</DialogTitle>
          <DialogDescription>{t("rootless.enableHint")}</DialogDescription>
        </DialogHeader>
        {jobId ? (
          <JobLog
            jobId={jobId}
            maxHeight="45vh"
            onFinished={() => {
              onEnabled?.();
            }}
          />
        ) : (
          <form
            id="rootless-enable"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <FieldGroup>
              <Field>
                <FieldLabel>{t("rootless.account")}</FieldLabel>
                <SegmentedControl
                  value={form.mode}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.mode = v;
                    })
                  }
                  options={modeOptions}
                />
              </Field>
              {form.mode === "existing" ? (
                <Field data-invalid={!!errors.name}>
                  <FieldLabel>{t("rootless.user")}</FieldLabel>
                  {status.candidates.length ? (
                    <SearchSelect
                      value={form.existing}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.existing = v;
                        })
                      }
                      options={status.candidates.map((c) => ({
                        value: c.name,
                        label: c.name,
                        hint: `uid ${c.uid} · ${c.home}`,
                      }))}
                    />
                  ) : (
                    <FieldDescription>{t("rootless.noCandidates")}</FieldDescription>
                  )}
                  {errors.name && <FieldError>{errors.name}</FieldError>}
                </Field>
              ) : (
                <Field data-invalid={!!errors.name}>
                  <FieldLabel htmlFor="rootless-name">{t("rootless.name")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="rootless-name"
                    value={form.name}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.name = e.target.value;
                      })
                    }
                    autoComplete="off"
                    placeholder="apps"
                  />
                  <FieldDescription>{t("rootless.nameHint")}</FieldDescription>
                  {errors.name && <FieldError>{errors.name}</FieldError>}
                </Field>
              )}
            </FieldGroup>
            {ready && status.missing.length > 0 && (
              <Alert className="mt-4">
                <Info />
                <AlertDescription>
                  {t("rootless.missing", {
                    packages: status.missing.join(", "),
                  })}
                </AlertDescription>
              </Alert>
            )}
            {!ready && (
              <Alert variant="warning" className="mt-4">
                <TriangleAlert />
                <AlertDescription>{t("rootless.notReady")}</AlertDescription>
              </Alert>
            )}
            {message && <ErrorAlert className="mt-4">{message}</ErrorAlert>}
          </form>
        )}
        {!jobId && (
          <DialogFooter>
            <FormActions
              form="rootless-enable"
              busy={busy}
              disabled={!name || !ready}
              onCancel={() => onOpenChange?.(false)}
            >
              {t("rootless.enable")}
            </FormActions>
          </DialogFooter>
        )}
      </DialogContent>
    </Dialog>
  );
}
