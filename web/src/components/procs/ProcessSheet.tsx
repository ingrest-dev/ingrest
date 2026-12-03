import EmptyRow from "@/components/EmptyRow";
import { Toggle } from "@/components/kit/toggle";
import FormActions from "@/components/FormActions";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { Lock, LockOpen, Plus, Trash2 } from "lucide-react";
import {
  createProcess,
  updateProcess,
  type Process,
  type EnvVarInput,
  type ProcSpec,
} from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import SettingRow from "@/components/SettingRow";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Switch } from "@/components/ui/switch";
import { storedEnvInput } from "@/components/storedEnv";
import { Textarea } from "@/components/ui/textarea";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type Restart = NonNullable<ProcSpec["restart"]>;
interface EnvRow {
  key: string;
  value: string;
  secret: boolean;
  stored: boolean;
}
type Props = {
  proc?: Process | null;
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onSaved?: (proc: Process) => void };
export default function ProcessSheet({ proc = null, open = false, onOpenChange, onSaved }: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    name: "",
    description: "",
    command: "",
    user: "",
    dir: "",
    restart: "always" as Restart,
    restartSec: 5 as number | "",
    memoryMax: "",
    cpuQuota: "",
    autostart: true,
    start: true,
  });
  const [env, setEnv] = useImmer<EnvRow[]>([]);
  const { busy, errors, message, run, clear } = useSubmit({
    known: [
      "name",
      "spec.command",
      "spec.user",
      "spec.dir",
      "spec.memory_max",
      "spec.cpu_quota",
      "spec.restart_sec",
      "spec.description",
      "env",
    ],
  });
  const editing = !!proc;
  const restarts = (["always", "on-failure", "no"] as Restart[]).map((v) => ({
    value: v,
    label: t(`procs.restarts.${v}`),
  }));
  const ready = !!form.name.trim() && !!form.command.trim();
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) reset();
  }
  function reset() {
    const p = proc;
    const s = p?.spec;
    updateForm((d) => {
      Object.assign(d, {
        name: p?.name ?? "",
        description: s?.description ?? "",
        command: s?.command ?? "",
        user: s?.user ?? "",
        dir: s?.dir ?? "",
        restart: s?.restart ?? "always",
        restartSec: s?.restart_sec || 5,
        memoryMax: s?.memory_max ?? "",
        cpuQuota: s?.cpu_quota ? String(s.cpu_quota) : "",
        autostart: s ? s.autostart : true,
        start: true,
      });
    });
    setEnv(
      (p?.env ?? []).map((e) => ({
        key: e.key,
        value: e.value ?? "",
        secret: e.secret,
        stored: e.secret,
      })),
    );
    clear();
  }
  const envInput = (): EnvVarInput[] => storedEnvInput(env);
  const specErr = (k: string) => errors[`spec.${k}`];
  const envErr = errors.env;
  async function save() {
    if (!ready) return;
    const spec: ProcSpec = {
      description: form.description.trim() || undefined,
      command: form.command,
      user: form.user.trim() || undefined,
      dir: form.dir.trim() || undefined,
      restart: form.restart,
      restart_sec: Number(form.restartSec) || 5,
      memory_max: form.memoryMax.trim() || undefined,
      cpu_quota: form.cpuQuota ? Number(form.cpuQuota) : undefined,
      autostart: form.autostart,
    };
    const body = {
      name: form.name.trim(),
      spec,
      env: envInput(),
      start: form.start,
    };
    await run(async () => {
      const { data } = await withSudo(() =>
        proc
          ? updateProcess({
              path: {
                id: proc.id,
              },
              body,
            })
          : createProcess({
              body,
            }),
      );
      notifySuccess(
        editing
          ? t("procs.updated", {
              name: data.name,
            })
          : t("procs.created", {
              name: data.name,
            }),
      );
      onOpenChange?.(false);
      onSaved?.(data);
    });
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{editing ? t("procs.editTitle") : t("procs.newTitle")}</SheetTitle>
          <SheetDescription>{t("procs.formHint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="proc-form"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
            className="contents"
          >
            <SheetSection title={t("procs.sections.command")}>
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <Field data-invalid={!!errors.name || undefined}>
                  <FieldLabel htmlFor="proc-name">{t("common.name")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="proc-name"
                    value={form.name}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.name = e.target.value;
                      })
                    }
                    maxLength={48}
                    placeholder="queue-worker"
                    disabled={editing}
                    spellCheck="false"
                  />
                  <FieldDescription>
                    ingrest-proc-
                    {form.name || "…"}
                    .service
                  </FieldDescription>
                  {errors.name ? <FieldError>{errors.name}</FieldError> : null}
                </Field>
                <Field data-invalid={!!specErr("description") || undefined}>
                  <FieldLabel htmlFor="proc-desc">{t("procs.description")}</FieldLabel>
                  <Input
                    id="proc-desc"
                    value={form.description}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.description = e.target.value;
                      })
                    }
                    maxLength={200}
                    placeholder={t("procs.descriptionPlaceholder")}
                  />
                  {specErr("description") ? (
                    <FieldError>{specErr("description")}</FieldError>
                  ) : null}
                </Field>
              </div>
              <Field data-invalid={!!specErr("command") || undefined}>
                <FieldLabel htmlFor="proc-cmd">{t("procs.command")}</FieldLabel>
                <Textarea
                  className="font-mono"
                  id="proc-cmd"
                  value={form.command}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.command = e.target.value;
                    })
                  }
                  rows={3}
                  placeholder="/srv/app/bin/worker"
                  spellCheck="false"
                />
                <FieldDescription>{t("procs.commandHint")}</FieldDescription>
                {specErr("command") ? <FieldError>{specErr("command")}</FieldError> : null}
              </Field>
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <Field data-invalid={!!specErr("user") || undefined}>
                  <FieldLabel htmlFor="proc-user">{t("procs.user")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="proc-user"
                    value={form.user}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.user = e.target.value;
                      })
                    }
                    placeholder="root"
                    spellCheck="false"
                  />
                  <FieldDescription>{t("procs.userHint")}</FieldDescription>
                  {specErr("user") ? <FieldError>{specErr("user")}</FieldError> : null}
                </Field>
                <Field data-invalid={!!specErr("dir") || undefined}>
                  <FieldLabel htmlFor="proc-dir">{t("procs.dir")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="proc-dir"
                    value={form.dir}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.dir = e.target.value;
                      })
                    }
                    placeholder="/srv/app"
                    spellCheck="false"
                  />
                  <FieldDescription>{t("procs.dirHint")}</FieldDescription>
                  {specErr("dir") ? <FieldError>{specErr("dir")}</FieldError> : null}
                </Field>
              </div>
            </SheetSection>
            <SheetSection title={t("procs.sections.limits")}>
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-[1fr_140px]">
                <Field>
                  <FieldLabel>{t("procs.restart")}</FieldLabel>
                  <SegmentedControl
                    value={form.restart}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.restart = v;
                      })
                    }
                    options={restarts}
                  />
                </Field>
                <Field data-invalid={!!specErr("restart_sec") || undefined}>
                  <FieldLabel htmlFor="proc-rsec">{t("procs.restartSec")}</FieldLabel>
                  <Input
                    id="proc-rsec"
                    value={form.restartSec}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.restartSec = e.target.value === "" ? "" : Number(e.target.value);
                      })
                    }
                    type="number"
                    min={1}
                    max={3600}
                    disabled={form.restart === "no"}
                  />
                  {specErr("restart_sec") ? (
                    <FieldError>{specErr("restart_sec")}</FieldError>
                  ) : null}
                </Field>
              </div>
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <Field data-invalid={!!specErr("memory_max") || undefined}>
                  <FieldLabel htmlFor="proc-mem">{t("procs.memoryMax")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="proc-mem"
                    value={form.memoryMax}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.memoryMax = e.target.value;
                      })
                    }
                    placeholder="512M"
                    spellCheck="false"
                  />
                  <FieldDescription>{t("procs.memoryHint")}</FieldDescription>
                  {specErr("memory_max") ? <FieldError>{specErr("memory_max")}</FieldError> : null}
                </Field>
                <Field data-invalid={!!specErr("cpu_quota") || undefined}>
                  <FieldLabel htmlFor="proc-cpu">{t("procs.cpuQuota")}</FieldLabel>
                  <Input
                    id="proc-cpu"
                    value={form.cpuQuota}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.cpuQuota = e.target.value;
                      })
                    }
                    type="number"
                    min={0}
                    max={25600}
                    placeholder="100"
                  />
                  <FieldDescription>{t("procs.cpuHint")}</FieldDescription>
                  {specErr("cpu_quota") ? <FieldError>{specErr("cpu_quota")}</FieldError> : null}
                </Field>
              </div>
            </SheetSection>
            <SheetSection title={t("procs.sections.start")} className="gap-1 pb-2">
              <div className="divide-y">
                <SettingRow
                  label={t("procs.autostart")}
                  hint={t("procs.autostartHint")}
                  htmlFor="proc-autostart"
                  className="px-0"
                >
                  <Switch
                    id="proc-autostart"
                    checked={form.autostart}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.autostart = v;
                      })
                    }
                  />
                </SettingRow>
                <SettingRow
                  label={editing ? t("procs.restartAfterSave") : t("procs.startNow")}
                  hint={editing ? t("procs.restartAfterSaveHint") : t("procs.startNowHint")}
                  htmlFor="proc-start"
                  className="px-0"
                >
                  <Switch
                    id="proc-start"
                    checked={form.start}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.start = v;
                      })
                    }
                  />
                </SettingRow>
              </div>
            </SheetSection>
            <SheetSection
              title={t("procs.env")}
              description={t("procs.envHint")}
              action={
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => {
                    setEnv((d) => {
                      d.push({
                        key: "",
                        value: "",
                        secret: false,
                        stored: false,
                      });
                    });
                  }}
                >
                  <Plus />
                  {t("procs.addVar")}
                </Button>
              }
            >
              <Field data-invalid={!!envErr || undefined}>
                {env.length ? (
                  <div className="flex flex-col gap-1.5">
                    {env.map((e, i) => (
                      <div key={i} className="flex items-center gap-1.5">
                        <Input
                          value={e.key}
                          onChange={(ev) =>
                            setEnv((d) => {
                              d[i]!.key = ev.target.value;
                            })
                          }
                          placeholder="NAME"
                          spellCheck="false"
                          className="w-[40%] font-mono"
                        />
                        {!e.secret && e.value.includes("\n") ? (
                          <Textarea
                            value={e.value}
                            onChange={(ev) =>
                              setEnv((d) => {
                                d[i]!.value = ev.target.value;
                              })
                            }
                            rows={3}
                            spellCheck="false"
                            className="min-w-0 flex-1 font-mono"
                          />
                        ) : (
                          <Input
                            value={e.value}
                            onChange={(ev) =>
                              setEnv((d) => {
                                d[i]!.value = ev.target.value;
                              })
                            }
                            type={e.secret ? "password" : "text"}
                            placeholder={e.stored && e.secret ? t("procs.secretKeep") : "value"}
                            autoComplete="off"
                            spellCheck="false"
                            className="min-w-0 flex-1 font-mono"
                          />
                        )}
                        <Toggle
                          size="icon-sm"
                          title={e.secret ? t("procs.secret") : t("procs.plain")}
                          aria-label={t("procs.secret")}
                          pressed={e.secret}
                          onPressedChange={(v) =>
                            setEnv((d) => {
                              d[i]!.secret = v;
                            })
                          }
                        >
                          {e.secret ? <Lock /> : <LockOpen />}
                        </Toggle>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          aria-label={t("common.delete")}
                          onClick={() => {
                            setEnv((d) => {
                              d.splice(i, 1);
                            });
                          }}
                        >
                          <Trash2 />
                        </Button>
                      </div>
                    ))}
                  </div>
                ) : (
                  <EmptyRow className="py-4">{t("procs.noEnv")}</EmptyRow>
                )}
                {envErr ? <FieldError>{envErr}</FieldError> : null}
              </Field>
            </SheetSection>
            {message ? (
              <SheetSection>
                <ErrorAlert>{message}</ErrorAlert>
              </SheetSection>
            ) : null}
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="proc-form"
            busy={busy}
            disabled={!ready}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
