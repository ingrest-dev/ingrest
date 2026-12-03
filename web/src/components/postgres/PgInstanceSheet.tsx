import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import {
  connectPgServer,
  createPgInstance,
  updatePgServer,
  type PgConnectInput,
  type PgInstance,
} from "@/api/gen";
import PasswordInput from "@/components/PasswordInput";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type SSLMode = NonNullable<PgConnectInput["sslmode"]>;
type Props = {
  mode: "create" | "connect";
  instance?: PgInstance | null;
  majors: number[];
  versions: string[];
  defaultMajor: number;
  runtimes: string[];
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSaved?: (instance: PgInstance, jobId?: string) => void;
};
export default function PgInstanceSheet({
  mode,
  instance = null,
  majors,
  versions,
  defaultMajor,
  runtimes,
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const sslModes: SSLMode[] = ["disable", "prefer", "require", "verify-ca", "verify-full"];
  const [form, updateForm] = useImmer({
    name: "",
    major: 0,
    port: "",
    runtime: "",
    host: "",
    user: "postgres",
    password: "",
    sslmode: "prefer" as SSLMode,
    dbname: "",
  });
  const { busy, errors, message, run, clear } = useSubmit();
  const editing = !!instance;
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      clear();
      const i = instance;
      updateForm({
        name: i?.name ?? "",
        major: defaultMajor,
        port: i ? String(i.port) : "",
        runtime: runtimes[0] ?? "",
        host: i?.host ?? "",
        user: i?.user ?? "postgres",
        password: "",
        sslmode: (i?.sslmode as SSLMode) ?? "prefer",
        dbname: i?.dbname ?? "",
      });
    }
  }
  const majorOptions = majors.map((m, i) => ({
    value: m,
    label: versions[i] ?? String(m),
  }));
  const runtimeOptions = runtimes.map((r) => ({
    value: r,
    label: "Docker",
  }));
  function submit() {
    return run(async () => {
      if (mode === "create") {
        const { data } = await withSudo(() =>
          createPgInstance({
            body: {
              name: form.name.trim(),
              major: form.major,
              port: Number(form.port) || 0,
              runtime: "docker",
            },
          }),
        );
        onSaved?.(data.instance, data.job_id);
      } else {
        const body: PgConnectInput = {
          name: form.name.trim(),
          host: form.host.trim(),
          port: Number(form.port) || 0,
          user: form.user.trim(),
          sslmode: form.sslmode,
          dbname: form.dbname.trim(),
        };
        if (!editing || form.password) body.password = form.password;
        const { data } = editing
          ? await withSudo(() =>
              updatePgServer({
                path: {
                  id: instance!.id,
                },
                body,
              }),
            )
          : await withSudo(() =>
              connectPgServer({
                body,
              }),
            );
        notifySuccess(
          editing
            ? t("postgres.instance.updated")
            : t("postgres.instance.connected", {
                name: data.name,
              }),
        );
        onSaved?.(data);
      }
      onOpenChange?.(false);
    });
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>
            {mode === "create"
              ? t("postgres.instance.createTitle")
              : editing
                ? t("postgres.instance.editTitle")
                : t("postgres.instance.connectTitle")}
          </SheetTitle>
          <SheetDescription>
            {mode === "create"
              ? t("postgres.instance.createHint")
              : t("postgres.instance.connectHint")}
          </SheetDescription>
        </SheetHeader>
        <SheetBody className="p-5">
          <form
            id="pg-instance"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <FieldGroup>
              <Field data-invalid={!!errors.name}>
                <FieldLabel htmlFor="pg-name">{t("postgres.instance.name")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="pg-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  placeholder="main"
                  autoComplete="off"
                />
                {mode === "create" ? (
                  <FieldDescription>
                    {t("postgres.instance.nameHint", {
                      name: `ingrest-pg-${form.name || "main"}`,
                    })}
                  </FieldDescription>
                ) : null}
                {errors.name ? <FieldError>{errors.name}</FieldError> : null}
              </Field>
              {mode === "create" ? (
                <>
                  {majorOptions.length > 1 || errors.major ? (
                    <Field data-invalid={!!errors.major}>
                      <FieldLabel>{t("postgres.instance.version")}</FieldLabel>
                      <SegmentedControl
                        value={form.major}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            d.major = v;
                          })
                        }
                        options={majorOptions}
                      />
                      <FieldDescription>
                        {t("postgres.instance.versionHint", {
                          v: defaultMajor,
                        })}
                      </FieldDescription>
                      {errors.major ? <FieldError>{errors.major}</FieldError> : null}
                    </Field>
                  ) : null}
                  {runtimeOptions.length > 1 ? (
                    <Field data-invalid={!!errors.runtime}>
                      <FieldLabel>{t("postgres.instance.runtime")}</FieldLabel>
                      <SegmentedControl
                        value={form.runtime}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            d.runtime = v;
                          })
                        }
                        options={runtimeOptions}
                      />
                      {errors.runtime ? <FieldError>{errors.runtime}</FieldError> : null}
                    </Field>
                  ) : null}
                  <Field data-invalid={!!errors.port}>
                    <FieldLabel htmlFor="pg-port">{t("postgres.instance.port")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="pg-port"
                      value={form.port}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.port = e.target.value;
                        })
                      }
                      inputMode="numeric"
                      placeholder={t("postgres.instance.portAuto")}
                    />
                    <FieldDescription>{t("postgres.instance.portHint")}</FieldDescription>
                    {errors.port ? <FieldError>{errors.port}</FieldError> : null}
                  </Field>
                </>
              ) : (
                <>
                  <div className="grid grid-cols-[minmax(0,1fr)_7rem] gap-3">
                    <Field data-invalid={!!errors.host}>
                      <FieldLabel htmlFor="pg-host">{t("postgres.instance.host")}</FieldLabel>
                      <Input
                        className="font-mono"
                        id="pg-host"
                        value={form.host}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.host = e.target.value;
                          })
                        }
                        placeholder="10.0.0.12"
                        autoComplete="off"
                      />
                      {errors.host ? <FieldError>{errors.host}</FieldError> : null}
                    </Field>
                    <Field data-invalid={!!errors.port}>
                      <FieldLabel htmlFor="pg-port">{t("postgres.instance.port")}</FieldLabel>
                      <Input
                        className="font-mono"
                        id="pg-port"
                        value={form.port}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.port = e.target.value;
                          })
                        }
                        inputMode="numeric"
                        placeholder="5432"
                      />
                      {errors.port ? <FieldError>{errors.port}</FieldError> : null}
                    </Field>
                  </div>
                  <Field data-invalid={!!errors.user}>
                    <FieldLabel htmlFor="pg-user">{t("postgres.instance.user")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="pg-user"
                      value={form.user}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.user = e.target.value;
                        })
                      }
                      autoComplete="off"
                    />
                    {errors.user ? <FieldError>{errors.user}</FieldError> : null}
                  </Field>
                  <Field data-invalid={!!errors.password}>
                    <FieldLabel htmlFor="pg-password">{t("postgres.instance.password")}</FieldLabel>
                    <PasswordInput
                      id="pg-password"
                      value={form.password}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.password = v;
                        })
                      }
                      autoComplete="new-password"
                      placeholder={editing ? t("postgres.instance.passwordKeep") : ""}
                    />
                    {errors.password ? <FieldError>{errors.password}</FieldError> : null}
                  </Field>
                  <div className="grid grid-cols-2 gap-3">
                    <Field data-invalid={!!errors.sslmode}>
                      <FieldLabel>{t("postgres.instance.sslmode")}</FieldLabel>
                      <Select
                        value={form.sslmode}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            d.sslmode = v as SSLMode;
                          })
                        }
                      >
                        <SelectTrigger className="w-full">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {sslModes.map((m) => (
                            <SelectItem key={m} value={m}>
                              {m}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      {errors.sslmode ? <FieldError>{errors.sslmode}</FieldError> : null}
                    </Field>
                    <Field data-invalid={!!errors.dbname}>
                      <FieldLabel htmlFor="pg-dbname">{t("postgres.instance.dbname")}</FieldLabel>
                      <Input
                        className="font-mono"
                        id="pg-dbname"
                        value={form.dbname}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.dbname = e.target.value;
                          })
                        }
                        placeholder="postgres"
                        autoComplete="off"
                      />
                      {errors.dbname ? <FieldError>{errors.dbname}</FieldError> : null}
                    </Field>
                  </div>
                  <FieldDescription>{t("postgres.instance.externalNote")}</FieldDescription>
                </>
              )}
            </FieldGroup>
            {message ? <ErrorAlert className="mt-4">{message}</ErrorAlert> : null}
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions form="pg-instance" busy={busy} onCancel={() => onOpenChange?.(false)}>
            {mode === "create"
              ? t("postgres.instance.create")
              : editing
                ? t("common.save")
                : t("postgres.instance.connect")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
