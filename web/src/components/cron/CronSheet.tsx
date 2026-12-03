import { useTranslation } from "react-i18next";
import { Toggle } from "@/components/kit/toggle";
import { RouterLink } from "@/lib/nav";
import { useImmer } from "use-immer";
import { useState, useRef, useEffect } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { nextTick } from "@/lib/hooks";
import { CircleCheck, CircleX, FlaskConical, Lock, LockOpen, Plus, Trash2 } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import {
  createCronJob,
  previewCronSchedule,
  testCronJob,
  updateCronJob,
  type CronTrial,
  type EnvVarInput,
  type CronJob,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import SegmentedControl from "@/components/SegmentedControl";
import { alertsQuery } from "@/components/alerts/alerts";
import {
  aiSources,
  cleanupTasks,
  cronSpec,
  defaultAISources,
  describeSchedule,
  expand,
  formatRun,
  formatSeconds,
  kindIcons,
  presets,
  useBackupSets,
  type CronForm,
  type CronKind,
  type CronMethod,
} from "@/components/cron/cron";
import { Checkbox } from "@/components/ui/checkbox";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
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
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { storedEnvInput } from "@/components/storedEnv";
import { Textarea } from "@/components/ui/textarea";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import { fieldErrors, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { tx } from "@/i18n";
import { Chip } from "@/components/kit/chip";
import SearchSelect from "@/components/SearchSelect";
import { TextButton } from "@/components/kit/text-button";

interface EnvRow {
  key: string;
  value: string;
  secret: boolean;
  stored: boolean;
}
type ContainerChoice = {
  name: string;
  runtime: string;
};
type Props = {
  job?: CronJob | null;
  timezone?: string;
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onSaved?: (job: CronJob) => void };
export default function CronSheet({
  job = null,
  timezone = "",
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const backupSets = useBackupSets();
  const containers = useQuery({
    ...queries.containers(),
    enabled: open,
  });
  const alertData = useQuery({
    ...alertsQuery(),
    enabled: open,
  });
  const alertChannels = alertData.data?.channels ?? [];
  const periods = (["24h", "7d"] as const).map((p) => ({
    value: p,
    label: t(`cron.ai.periods.${p}`),
  }));
  function toggleIn(list: "sources" | "channels", v: string) {
    updateForm((d) => {
      const i = d[list].indexOf(v);
      if (i >= 0) d[list].splice(i, 1);
      else d[list].push(v);
    });
  }
  const [form, updateForm] = useImmer<CronForm>({
    name: "",
    kind: "shell",
    command: "",
    user: "",
    dir: "",
    container: "",
    runtime: "",
    method: "GET",
    url: "",
    headers: "",
    body: "",
    expect: "",
    expr: "0 3 * * *",
    timeout: 600,
    overlap: "skip",
    notify: true,
    backupSet: "",
    tasks: [],
    required: true,
    lead: 15,
    prompt: "",
    period: "7d",
    sources: [],
    channels: [],
  });
  const defaultTasks: CronForm["tasks"] = ["web_logs", "journal", "dangling", "build_cache"];
  const [env, updateEnv] = useImmer<EnvRow[]>([]);
  const { busy, errors, message, run, clear, setErrors, setMessage } = useSubmit();
  const [trial, setTrial] = useState<CronTrial | null>(null);
  const [trying, setTrying] = useState(false);
  const trialBox = useRef<HTMLDivElement | null>(null);
  const canTry = form.kind === "shell" || form.kind === "container" || form.kind === "http";
  const editing = !!job;
  const parts = (() => {
    const p = expand(form.expr).split(" ");
    while (p.length < 5) p.push("*");
    return p.slice(0, 5);
  })();
  const partLabels = [
    t("cron.fields.minute"),
    t("cron.fields.hour"),
    t("cron.fields.day"),
    t("cron.fields.month"),
    t("cron.fields.weekday"),
  ];
  function setPart(i: number, v: string | number) {
    const p = [...parts];
    p[i] = String(v).replace(/\s/g, "") || "*";
    updateForm((d) => {
      d.expr = p.join(" ");
    });
  }
  const [preview, setPreview] = useState<{
    valid: boolean;
    error?: string;
    next: string[];
  }>({
    valid: true,
    next: [],
  });
  const expr = form.expr;
  useEffect(() => {
    if (!open) return;
    let live = true;
    const timer = setTimeout(async () => {
      try {
        const { data } = await previewCronSchedule({
          query: {
            expr,
            count: 5,
          },
        });
        if (live) setPreview(data);
      } catch {
        setPreview({
          valid: true,
          next: [],
        });
      }
    }, 200);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [expr, open]);
  const choiceKey = (c: ContainerChoice) => `${c.runtime}/${c.name}`;
  const running: ContainerChoice[] = (containers.data ?? [])
    .filter((c) => c.state === "running")
    .map((c) => ({
      name: c.name,
      runtime: c.runtime,
    }));
  const runningKeys = new Set(running.map(choiceKey));
  const picked = {
    name: form.container,
    runtime: form.runtime,
  };
  const containerChoices =
    form.container && !runningKeys.has(choiceKey(picked)) ? [picked, ...running] : running;
  const manyRuntimes = new Set(containerChoices.map((c) => c.runtime)).size > 1;
  const kinds = (
    ["shell", "container", "http", "backup", "cleanup", "reboot", "ai"] as CronKind[]
  ).map((k) => ({
    value: k,
    icon: kindIcons[k],
    label: t(`cron.kinds.${k}`),
    hint: t(`cron.kinds.${k}Hint`),
  }));
  const leads = (() => {
    const opts = [5, 15, 30, 60].map((n) => ({
      value: n,
      label: t("cron.leadMinutes", { n: n }),
    }));
    if (!opts.some((o) => o.value === form.lead))
      opts.push({
        value: form.lead,
        label: t("cron.leadMinutes", { n: form.lead }),
      });
    return opts;
  })();
  const methods: CronMethod[] = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"];
  const timeouts = (() => {
    const opts: { value: number; label: string }[] = [
      {
        value: 60,
        label: t("cron.timeouts.1m"),
      },
      {
        value: 600,
        label: t("cron.timeouts.10m"),
      },
      {
        value: 3600,
        label: t("cron.timeouts.1h"),
      },
      {
        value: 86400,
        label: t("cron.timeouts.24h"),
      },
    ];
    if (!opts.some((o) => o.value === form.timeout))
      opts.push({
        value: form.timeout,
        label: `${form.timeout} s`,
      });
    return opts;
  })();
  const overlaps = [
    {
      value: "skip" as const,
      label: t("cron.overlap.skip"),
    },
    {
      value: "parallel" as const,
      label: t("cron.overlap.parallel"),
    },
  ];
  const ready = (() => {
    if (!form.name.trim() || !preview.valid) return false;
    if (form.kind === "http") return !!form.url.trim();
    if (form.kind === "backup") return !!form.backupSet;
    if (form.kind === "cleanup") return form.tasks.length > 0;
    if (form.kind === "reboot") return true;
    if (form.kind === "ai")
      return !!form.prompt.trim() && form.sources.length > 0 && form.channels.length > 0;
    if (form.kind === "container" && !form.container) return false;
    return !!form.command.trim();
  })();
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) reset();
  }
  function reset() {
    setTrial(null);
    const j = job;
    const s = j?.spec;
    updateForm((d) => {
      Object.assign(d, {
        name: j?.name ?? "",
        kind: s?.kind ?? "shell",
        command: s?.command ?? "",
        user: s?.user ?? "",
        dir: s?.dir ?? "",
        container: s?.container ?? "",
        runtime: s?.runtime ?? "",
        method: s?.method ?? "GET",
        url: s?.url ?? "",
        headers: (s?.headers ?? []).map((h) => `${h.name}: ${h.value}`).join("\n"),
        body: s?.body ?? "",
        expect: s?.expect ? String(s.expect) : "",
        expr: s?.schedule ?? "0 3 * * *",
        timeout: s?.timeout || 600,
        overlap: s?.overlap ?? "skip",
        notify: s ? !!s.notify : true,
        backupSet: s?.backup_set ?? "",
        tasks: s?.tasks?.length ? [...s.tasks] : [...defaultTasks],
        required: s ? !!s.only_required : true,
        lead: s?.lead || 15,
        prompt: s?.prompt ?? "",
        period: s?.period ?? "7d",
        sources: s?.sources?.length ? [...s.sources] : [...defaultAISources],
        channels: s?.channels?.length ? [...s.channels] : [],
      });
    });
    updateEnv(
      (j?.env ?? []).map((e) => ({
        key: e.key,
        value: e.value ?? "",
        secret: e.secret,
        stored: e.secret,
      })),
    );
    clear();
  }
  function addEnv() {
    updateEnv((d) => {
      d.push({
        key: "",
        value: "",
        secret: false,
        stored: false,
      });
    });
  }
  const envInput = (): EnvVarInput[] => storedEnvInput(env);
  const specErr = (k: string) => errors[`spec.${k}`];
  const envErr = Object.entries(errors).find(([k]) => k.startsWith("env"))?.[1];
  function applyErrors(e: unknown) {
    const fe = fieldErrors(e);
    setErrors(fe.fields);
    const known = [
      "name",
      "spec.backup_set",
      "spec.tasks",
      "spec.command",
      "spec.user",
      "spec.dir",
      "spec.container",
      "spec.url",
      "spec.schedule",
      "spec.lead",
      "spec.prompt",
      "spec.period",
      "spec.sources",
      "spec.channels",
    ];
    setMessage(
      fe.message ||
        Object.entries(fe.fields)
          .filter(([k]) => !known.includes(k) && !k.startsWith("env"))
          .map(([, v]) => v)
          .join("\n"),
    );
  }
  async function tryRun() {
    setTrying(true);
    clear();
    setTrial(null);
    try {
      const body = {
        id: job?.id,
        name: form.name.trim() || "test",
        spec: cronSpec(form),
        env: envInput(),
      };
      setTrial(
        (
          await withSudo(() =>
            testCronJob({
              body,
            }),
          )
        ).data,
      );
    } catch (e) {
      applyErrors(e);
    } finally {
      setTrying(false);
    }
    await nextTick();
    trialBox.current?.scrollIntoView({
      block: "nearest",
      behavior: "smooth",
    });
  }
  const trialOk = !!trial && !trial.error && (trial.exit_code ?? 0) === 0;
  async function save() {
    if (!ready) return;
    const execKind = form.kind === "shell" || form.kind === "container" || form.kind === "http";
    const body = {
      name: form.name.trim(),
      spec: cronSpec(form),
      env: execKind ? envInput() : [],
    };
    await run(
      async () => {
        const { data } = await withSudo(() =>
          job
            ? updateCronJob({
                path: {
                  id: job.id,
                },
                body,
              })
            : createCronJob({
                body,
              }),
        );
        notifySuccess(
          editing
            ? t("cron.updated", {
                name: data.name,
              })
            : t("cron.created", {
                name: data.name,
              }),
        );
        onOpenChange?.(false);
        onSaved?.(data);
      },
      (e) => {
        applyErrors(e);
        return true;
      },
    );
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{editing ? t("cron.editTitle") : t("cron.newTitle")}</SheetTitle>
          <SheetDescription>{t("cron.formHint")}</SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          <form
            id="cron-form"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <FieldGroup className="gap-5">
              <Field data-invalid={!!errors.name || undefined}>
                <FieldLabel htmlFor="cron-name">{t("common.name")}</FieldLabel>
                <Input
                  id="cron-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  maxLength={64}
                  placeholder={t("cron.namePlaceholder")}
                />
                {errors.name ? <FieldError>{errors.name}</FieldError> : null}
              </Field>
              <Field>
                <FieldLabel>{t("cron.where")}</FieldLabel>
                <ChoiceGroup
                  value={form.kind}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.kind = v;
                    })
                  }
                  aria-label={t("cron.where")}
                  className="grid-cols-1 sm:grid-cols-3"
                >
                  {kinds.map((k) => (
                    <ChoiceTile
                      key={k.value}
                      value={k.value}
                      label={k.label}
                      sub={k.hint}
                      icon={k.icon}
                    />
                  ))}
                </ChoiceGroup>
              </Field>
              {form.kind === "container" ? (
                <Field data-invalid={!!specErr("container") || undefined}>
                  <FieldLabel htmlFor="cron-container">{t("cron.container")}</FieldLabel>
                  {containerChoices.length ? (
                    <SearchSelect
                      id="cron-container"
                      mono
                      options={containerChoices.map((c) => ({
                        value: choiceKey(c),
                        label: c.name,
                        hint: [
                          manyRuntimes || c.runtime.includes("@") ? c.runtime || "—" : "",
                          runningKeys.has(choiceKey(c)) ? "" : t("cron.notRunning"),
                        ]
                          .filter(Boolean)
                          .join(" · "),
                      }))}
                      value={form.container ? choiceKey(picked) : undefined}
                      placeholder={t("cron.pickContainer")}
                      onValueChange={(key) => {
                        const c = containerChoices.find((x) => choiceKey(x) === key);
                        if (!c) return;
                        updateForm((d) => {
                          Object.assign(d, { container: c.name, runtime: c.runtime });
                        });
                      }}
                    />
                  ) : (
                    <FieldDescription>
                      {containers.isPending ? t("common.loading") : t("cron.noContainers")}
                    </FieldDescription>
                  )}
                  {specErr("container") ? <FieldError>{specErr("container")}</FieldError> : null}
                </Field>
              ) : null}
              {form.kind === "backup" ? (
                <Field data-invalid={!!specErr("backup_set") || undefined}>
                  <FieldLabel htmlFor="cron-backup-set">{t("cron.backupSet")}</FieldLabel>
                  {backupSets.sets.length ? (
                    <SearchSelect
                      id="cron-backup-set"
                      options={backupSets.sets.map((s) => ({ value: s.id, label: s.name }))}
                      value={form.backupSet || undefined}
                      placeholder={t("cron.pickBackupSet")}
                      onValueChange={(id) => {
                        updateForm((d) => {
                          d.backupSet = id;
                        });
                      }}
                    />
                  ) : (
                    <FieldDescription>
                      {backupSets.query.isPending ? t("common.loading") : t("cron.noBackupSets")}{" "}
                      {!backupSets.query.isPending ? (
                        <RouterLink to="/backups" className="underline underline-offset-2">
                          {t("nav.backups")}
                        </RouterLink>
                      ) : null}
                    </FieldDescription>
                  )}
                  <FieldDescription>{t("cron.backupHint")}</FieldDescription>
                  {specErr("backup_set") ? <FieldError>{specErr("backup_set")}</FieldError> : null}
                </Field>
              ) : form.kind === "cleanup" ? (
                <Field data-invalid={!!specErr("tasks") || undefined}>
                  <FieldLabel>{t("cron.cleanupTasks")}</FieldLabel>
                  <div className="flex flex-col gap-2.5 rounded-lg border p-3">
                    {cleanupTasks.map((k) => (
                      <label key={k} className="flex cursor-pointer items-start gap-2.5">
                        <Checkbox
                          checked={form.tasks.includes(k)}
                          onCheckedChange={(v) =>
                            updateForm((d) => {
                              if (v) d.tasks.push(k);
                              else d.tasks.splice(d.tasks.indexOf(k), 1);
                            })
                          }
                          className="mt-0.5"
                        />
                        <span className="flex flex-col">
                          <span className="text-sm font-medium">{t(`disk.tasks.${k}.title`)}</span>
                          <span className="text-muted-foreground text-sm">
                            {t(`disk.tasks.${k}.hint`)}
                          </span>
                        </span>
                      </label>
                    ))}
                  </div>
                  <FieldDescription>
                    {t("cron.cleanupHint")}{" "}
                    <RouterLink to="/disk" className="underline underline-offset-2">
                      {t("nav.disk")}
                    </RouterLink>
                  </FieldDescription>
                  {specErr("tasks") ? <FieldError>{specErr("tasks")}</FieldError> : null}
                </Field>
              ) : form.kind === "reboot" ? (
                <>
                  <label className="flex cursor-pointer items-start justify-between gap-4">
                    <span className="flex flex-col">
                      <span className="text-sm font-medium">{t("cron.reboot.required")}</span>
                      <span className="text-muted-foreground text-sm">
                        {t("cron.reboot.requiredHint")}
                      </span>
                    </span>
                    <Switch
                      checked={form.required}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.required = v;
                        })
                      }
                      className="mt-px"
                    />
                  </label>
                  <Field data-invalid={!!specErr("lead") || undefined}>
                    <FieldLabel>{t("cron.reboot.lead")}</FieldLabel>
                    <SegmentedControl
                      value={form.lead}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.lead = v;
                        })
                      }
                      options={leads}
                    />
                    <FieldDescription>{t("cron.reboot.leadHint")}</FieldDescription>
                    {specErr("lead") ? <FieldError>{specErr("lead")}</FieldError> : null}
                  </Field>
                  <div className="bg-muted/50 flex flex-col gap-2 rounded-lg border px-3 py-2.5 text-xs">
                    <span className="text-sm font-medium">{t("cron.reboot.howTitle")}</span>
                    <ul className="text-muted-foreground flex list-disc flex-col gap-1 pl-4">
                      {Array.from({ length: 5 }, (_, i) => i + 1).map((i) => (
                        <li key={i}>{tx(`cron.reboot.how.${i - 1}`)}</li>
                      ))}
                    </ul>
                  </div>
                </>
              ) : form.kind === "ai" ? (
                <>
                  <Field data-invalid={!!specErr("prompt") || undefined}>
                    <FieldLabel htmlFor="cron-prompt">{t("cron.ai.prompt")}</FieldLabel>
                    <Textarea
                      id="cron-prompt"
                      value={form.prompt}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.prompt = e.target.value;
                        })
                      }
                      rows={4}
                      maxLength={4000}
                      placeholder={t("cron.ai.promptPlaceholder")}
                    />
                    {specErr("prompt") ? <FieldError>{specErr("prompt")}</FieldError> : null}
                  </Field>
                  <Field>
                    <FieldLabel>{t("cron.ai.period")}</FieldLabel>
                    <SegmentedControl
                      value={form.period}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.period = v;
                        })
                      }
                      options={periods}
                    />
                  </Field>
                  <Field data-invalid={!!specErr("sources") || undefined}>
                    <FieldLabel>{t("cron.ai.sources")}</FieldLabel>
                    <div className="grid grid-cols-1 gap-2.5 rounded-lg border p-3 sm:grid-cols-2">
                      {aiSources.map((k) => (
                        <label key={k} className="flex cursor-pointer items-center gap-2.5 text-xs">
                          <Checkbox
                            checked={form.sources.includes(k)}
                            onCheckedChange={() => {
                              toggleIn("sources", k);
                            }}
                          />
                          {t(`cron.ai.source.${k}`)}
                        </label>
                      ))}
                    </div>
                    <FieldDescription>
                      {t("cron.ai.sourcesHint")}{" "}
                      <RouterLink to="/settings#ai" className="underline underline-offset-2">
                        {t("cron.ai.configure")}
                      </RouterLink>
                    </FieldDescription>
                    {specErr("sources") ? <FieldError>{specErr("sources")}</FieldError> : null}
                  </Field>
                  <Field data-invalid={!!specErr("channels") || undefined}>
                    <FieldLabel>{t("cron.ai.channels")}</FieldLabel>
                    {alertChannels.length ? (
                      <div className="flex flex-wrap gap-1.5">
                        {alertChannels.map((c) => (
                          <Chip
                            selected={form.channels.includes(c.id)}
                            key={c.id}
                            onClick={() => {
                              toggleIn("channels", c.id);
                            }}
                          >
                            {c.name}
                          </Chip>
                        ))}
                      </div>
                    ) : (
                      <FieldDescription>
                        {t("cron.ai.noChannels")}{" "}
                        <RouterLink to="/alerts#channels" className="underline underline-offset-2">
                          {t("cron.ai.addChannel")}
                        </RouterLink>
                      </FieldDescription>
                    )}
                    {specErr("channels") ? <FieldError>{specErr("channels")}</FieldError> : null}
                  </Field>
                </>
              ) : form.kind === "http" ? (
                <>
                  <Field data-invalid={!!specErr("url") || undefined}>
                    <FieldLabel htmlFor="cron-url">URL</FieldLabel>
                    <div className="flex gap-2">
                      <Select
                        value={form.method}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            d.method = v as CronMethod;
                          })
                        }
                      >
                        <SelectTrigger className="w-[110px] shrink-0 font-mono">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {methods.map((m) => (
                            <SelectItem key={m} value={m} className="font-mono text-xs">
                              {m}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <Input
                        className="font-mono"
                        id="cron-url"
                        value={form.url}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.url = e.target.value;
                          })
                        }
                        placeholder="https://example.com/cron?token=${TOKEN}"
                        spellCheck="false"
                      />
                    </div>
                    <FieldDescription>{t("cron.urlHint", { token: "${NAME}" })}</FieldDescription>
                    {specErr("url") ? <FieldError>{specErr("url")}</FieldError> : null}
                  </Field>
                  <div className="grid grid-cols-1 gap-4 sm:grid-cols-[minmax(0,1fr)_140px]">
                    <Field>
                      <FieldLabel htmlFor="cron-headers">{t("cron.headers")}</FieldLabel>
                      <Textarea
                        className="font-mono"
                        id="cron-headers"
                        value={form.headers}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.headers = e.target.value;
                          })
                        }
                        rows={2}
                        placeholder="Authorization: Bearer ${TOKEN}"
                        spellCheck="false"
                      />
                    </Field>
                    <Field>
                      <FieldLabel htmlFor="cron-expect">{t("cron.expect")}</FieldLabel>
                      <Input
                        id="cron-expect"
                        value={form.expect}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.expect = e.target.value;
                          })
                        }
                        type="number"
                        min={100}
                        max={599}
                        placeholder="2xx"
                      />
                    </Field>
                  </div>
                  {form.method !== "GET" && form.method !== "HEAD" ? (
                    <Field>
                      <FieldLabel htmlFor="cron-body">{t("cron.body")}</FieldLabel>
                      <Textarea
                        className="font-mono"
                        id="cron-body"
                        value={form.body}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.body = e.target.value;
                          })
                        }
                        rows={3}
                        spellCheck="false"
                      />
                    </Field>
                  ) : null}
                </>
              ) : form.kind === "shell" || form.kind === "container" ? (
                <>
                  <Field data-invalid={!!specErr("command") || undefined}>
                    <FieldLabel htmlFor="cron-cmd">{t("cron.command")}</FieldLabel>
                    <Textarea
                      className="font-mono"
                      id="cron-cmd"
                      value={form.command}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.command = e.target.value;
                        })
                      }
                      rows={3}
                      spellCheck="false"
                      placeholder={
                        form.kind === "shell" ? "/srv/scripts/report.sh" : "/app/bin/cleanup"
                      }
                    />
                    {specErr("command") ? <FieldError>{specErr("command")}</FieldError> : null}
                  </Field>
                  <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                    <Field data-invalid={!!specErr("user") || undefined}>
                      <FieldLabel htmlFor="cron-user">{t("cron.user")}</FieldLabel>
                      <Input
                        className="font-mono"
                        id="cron-user"
                        value={form.user}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.user = e.target.value;
                          })
                        }
                        placeholder={form.kind === "shell" ? "root" : t("cron.userDefault")}
                        spellCheck="false"
                      />
                      {specErr("user") ? <FieldError>{specErr("user")}</FieldError> : null}
                    </Field>
                    {form.kind === "shell" ? (
                      <Field data-invalid={!!specErr("dir") || undefined}>
                        <FieldLabel htmlFor="cron-dir">{t("cron.dir")}</FieldLabel>
                        <Input
                          className="font-mono"
                          id="cron-dir"
                          value={form.dir}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.dir = e.target.value;
                            })
                          }
                          placeholder={t("cron.dirDefault")}
                          spellCheck="false"
                        />
                        {specErr("dir") ? <FieldError>{specErr("dir")}</FieldError> : null}
                      </Field>
                    ) : null}
                  </div>
                </>
              ) : null}
              <Field data-invalid={!preview.valid || !!specErr("schedule") || undefined}>
                <FieldLabel>{t("cron.schedule")}</FieldLabel>
                <div className="flex flex-wrap gap-1.5">
                  {presets.map((p) => (
                    <Chip
                      key={p}
                      selected={expand(form.expr) === p}
                      onClick={() => {
                        updateForm((d) => {
                          d.expr = p;
                        });
                      }}
                    >
                      {tx(`cron.presets.${presets.indexOf(p)}`)}
                    </Chip>
                  ))}
                </div>
                <div className="grid grid-cols-5 gap-1.5">
                  {partLabels.map((label, i) => (
                    <div key={i} className="flex min-w-0 flex-col gap-1">
                      <Input
                        value={parts[i]}
                        aria-label={label}
                        aria-invalid={!preview.valid || undefined}
                        spellCheck="false"
                        onChange={(e) => setPart(i, e.target.value)}
                        className="min-w-0 text-center font-mono"
                      />
                      <span className="text-muted-foreground text-center text-xs">{label}</span>
                    </div>
                  ))}
                </div>
                <div className="bg-muted/50 flex flex-col gap-1.5 rounded-lg border px-3 py-2.5">
                  <span
                    className={cn([
                      "text-xs font-medium",
                      preview.valid ? "" : "text-destructive-fg",
                    ])}
                  >
                    {preview.valid
                      ? `${describeSchedule(form.expr)}${timezone ? " · " + timezone : ""}`
                      : preview.error || t("cron.badExpr")}
                  </span>
                  {preview.valid && preview.next.length ? (
                    <div className="flex flex-wrap gap-1.5">
                      {preview.next.map((n) => (
                        <Badge key={n} variant="outline" className="tabular-nums">
                          {formatRun(n)}
                        </Badge>
                      ))}
                    </div>
                  ) : null}
                </div>
                {specErr("schedule") ? <FieldError>{specErr("schedule")}</FieldError> : null}
              </Field>
              {form.kind !== "reboot" && form.kind !== "ai" ? (
                <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                  <Field>
                    <FieldLabel>{t("cron.timeout")}</FieldLabel>
                    <SegmentedControl
                      value={form.timeout}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.timeout = v;
                        })
                      }
                      options={timeouts}
                    />
                  </Field>
                  <Field>
                    <FieldLabel>{t("cron.ifRunning")}</FieldLabel>
                    <SegmentedControl
                      value={form.overlap}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.overlap = v;
                        })
                      }
                      options={overlaps}
                    />
                  </Field>
                </div>
              ) : null}
              <label className="flex cursor-pointer items-start justify-between gap-4">
                <span className="flex flex-col">
                  <span className="text-sm font-medium">{t("cron.notify")}</span>
                  <span className="text-muted-foreground text-sm">
                    {form.kind === "reboot" ? t("cron.reboot.notifyHint") : t("cron.notifyHint")}
                  </span>
                </span>
                <Switch
                  checked={form.notify}
                  onCheckedChange={(v) =>
                    updateForm((d) => {
                      d.notify = v;
                    })
                  }
                  className="mt-px"
                />
              </label>
              {form.kind === "shell" || form.kind === "container" || form.kind === "http" ? (
                <Field data-invalid={!!envErr || undefined}>
                  <div className="flex items-center justify-between gap-2">
                    <FieldLabel>{t("cron.env")}</FieldLabel>
                    <TextButton type="button" onClick={addEnv}>
                      <Plus />
                      {t("cron.addVar")}
                    </TextButton>
                  </div>
                  {env.length ? (
                    <div className="flex flex-col gap-1.5">
                      {env.map((row, i) => (
                        <div key={i} className="flex items-center gap-1.5">
                          <Input
                            value={row.key}
                            onChange={(e) =>
                              updateEnv((d) => {
                                d[i].key = e.target.value;
                              })
                            }
                            placeholder="NAME"
                            spellCheck="false"
                            className="w-[40%] font-mono"
                          />
                          {!row.secret && row.value.includes("\n") ? (
                            <Textarea
                              value={row.value}
                              onChange={(e) =>
                                updateEnv((d) => {
                                  d[i].value = e.target.value;
                                })
                              }
                              rows={3}
                              spellCheck="false"
                              className="min-w-0 flex-1 font-mono"
                            />
                          ) : (
                            <Input
                              value={row.value}
                              onChange={(e) =>
                                updateEnv((d) => {
                                  d[i].value = e.target.value;
                                })
                              }
                              type={row.secret ? "password" : "text"}
                              placeholder={
                                row.stored && row.secret ? t("cron.secretKeep") : "value"
                              }
                              autoComplete="off"
                              spellCheck="false"
                              className="min-w-0 flex-1 font-mono"
                            />
                          )}
                          <Toggle
                            size="icon"
                            title={row.secret ? t("cron.secret") : t("cron.plain")}
                            aria-label={t("cron.secret")}
                            pressed={row.secret}
                            onPressedChange={(v) =>
                              updateEnv((d) => {
                                d[i].secret = v;
                              })
                            }
                          >
                            {row.secret ? <Lock /> : <LockOpen />}
                          </Toggle>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon"
                            aria-label={t("common.delete")}
                            onClick={() => {
                              updateEnv((d) => {
                                d.splice(i, 1);
                              });
                            }}
                          >
                            <Trash2 />
                          </Button>
                        </div>
                      ))}
                    </div>
                  ) : null}
                  <FieldDescription>{t("cron.envHint")}</FieldDescription>
                  {envErr ? <FieldError>{envErr}</FieldError> : null}
                </Field>
              ) : null}
              {message ? <ErrorAlert>{message}</ErrorAlert> : null}
              {trial ? (
                <div ref={trialBox} className="flex flex-col gap-2">
                  <div
                    className={cn([
                      "flex items-start gap-1.5 text-xs font-medium",
                      trialOk ? "text-success" : "text-destructive-fg",
                    ])}
                  >
                    <Dynamic
                      is={trialOk ? CircleCheck : CircleX}
                      className="mt-0.5 size-3.5 shrink-0"
                    />{" "}
                    {t("cron.trial.title")}{" "}
                    <span className="text-muted-foreground font-normal">
                      {" · "}
                      {trial.exit_code !== undefined ? `exit ${trial.exit_code}` : ""}
                      {trial.exit_code !== undefined ? " · " : ""}
                      {formatSeconds(trial.duration_ms / 1000)}
                    </span>
                  </div>
                  {trial.error ? (
                    <p className="text-destructive-fg text-sm">{trial.error}</p>
                  ) : null}
                  {trial.output ? (
                    <CodeView
                      text={trial.output}
                      language="ansi"
                      lineNumbers={false}
                      wrap
                      maxHeight="260px"
                    />
                  ) : (
                    <p className="text-muted-foreground text-sm">{t("cron.noOutput")}</p>
                  )}
                </div>
              ) : null}
            </FieldGroup>
          </form>
        </SheetBody>
        <SheetFooter>
          {canTry ? (
            <Button
              variant="outline"
              disabled={trying || !ready}
              title={t("cron.trial.hint")}
              onClick={tryRun}
              className="mr-auto"
            >
              {trying ? <Spinner swap /> : <FlaskConical />}
              {t("cron.trial.run")}
            </Button>
          ) : null}
          <Button
            variant="outline"
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          <Button type="submit" form="cron-form" disabled={busy || !ready}>
            {busy ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
