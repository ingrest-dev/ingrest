import { useTranslation } from "react-i18next";
import { useState } from "react";
import FormActions from "@/components/FormActions";
import { useImmer } from "use-immer";
import { ListChecks, MessagesSquare, Pencil, Plus, Sparkles, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createAiConnection,
  deleteAiConnection,
  getAi,
  testAiConnection,
  testAiTask,
  updateAiConnection,
  updateAiTask,
  type AiConnection,
  type AiTask,
  type AiTest,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import { Chip } from "@/components/kit/chip";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import {
  describeError,
  fieldErrors,
  notifyCheck,
  notifyError,
  notifySuccess,
} from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

import { tx } from "@/i18n";
type Protocol = AiConnection["protocol"];
type Preset = { label: string; url: string; model?: string; hint?: string };
const protocols: Protocol[] = ["openai", "anthropic", "decisions"];
const protocolIcons = { openai: MessagesSquare, anthropic: Sparkles, decisions: ListChecks };
const defaultModels: Record<Protocol, string> = {
  openai: "",
  anthropic: "claude-opus-5-5",
  decisions: "typesafe/jev-1.14",
};
const trimUrl = (u: string) => u.trim().replace(/\/+$/, "");
type Props = Record<string, never>;
export default function SettingsAi(_props: Props) {
  const { t, i18n } = useTranslation();
  const qc = useQueryClient();
  const ai = useQuery({
    queryKey: ["ai"],
    queryFn: async () => (await getAi()).data,
  });
  const connections = ai.data?.connections ?? [];
  const tasks = ai.data?.tasks ?? [];
  const presets: Record<Protocol, Preset[]> = {
    openai: [
      {
        label: "OpenRouter",
        url: "https://openrouter.ai/api/v1",
        hint: "anthropic/claude-opus-5.5",
      },
      { label: "OpenAI", url: "https://api.openai.com/v1", hint: "gpt-5.2" },
      { label: t("settings.ai.ollama"), url: "http://localhost:11434/v1", hint: "llama3.3" },
    ],
    anthropic: [{ label: "Anthropic", url: "https://api.anthropic.com" }],
    decisions: [
      { label: "OpenRouter", url: "https://openrouter.ai/api/alpha/decisions" },
      { label: "TypeSafe", url: "https://api.typesafe.ai/v1/systemone", model: "jev-latest" },
    ],
  };
  const protocolLabel = (p?: string) =>
    protocols.includes(p as Protocol)
      ? t(`settings.ai.protocols.${p as Protocol}.label`)
      : (p ?? "");
  const normUrl = (p: Protocol, url?: string) => {
    const u = trimUrl(url ?? "");
    return u === presets[p][0].url ? "" : u;
  };
  const presetOf = (p: Protocol, url?: string) => {
    const u = normUrl(p, url);
    return presets[p].find((x, i) => (i === 0 ? u === "" : x.url === u));
  };
  const serviceLabel = (c: AiConnection) => {
    const preset = presetOf(c.protocol, c.base_url);
    if (preset) return preset.label;
    try {
      return new URL(c.base_url ?? "").host;
    } catch {
      return c.base_url ?? "";
    }
  };
  const modelHint = (p: Protocol, url?: string) => {
    const preset = presetOf(p, url);
    return preset?.hint || defaultModels[p] || presets[p][0].hint || "";
  };
  const kindOf = (p: Protocol) => (p === "decisions" ? "decision" : "chat");
  function taskName(key: string) {
    const k = `settings.ai.task.${key.replace(/\./g, "_")}`;
    return i18n.exists(k) ? tx(k) : key;
  }
  function taskHint(key: string) {
    const k = `settings.ai.taskHint.${key.replace(/\./g, "_")}`;
    return i18n.exists(k) ? tx(k) : "";
  }
  const [busy, setBusy] = useState("");
  async function refresh() {
    await Promise.all([
      qc.invalidateQueries({
        queryKey: ["ai"],
      }),
      qc.invalidateQueries({
        queryKey: ["vuln-advisor"],
      }),
    ]);
  }
  async function runTest(id: string, name: string, call: () => Promise<AiTest>) {
    setBusy(`test:${id}`);
    try {
      await notifyCheck(call(), t("settings.ai.testing", { name }), (r) =>
        r.ok
          ? {
              ok: true,
              title: name,
              description: [t("settings.ai.ok", { ms: Math.round(r.duration_ms) }), r.model]
                .filter(Boolean)
                .join(" · "),
            }
          : { ok: false, title: `${name}: ${t("settings.ai.failed")}`, description: r.error },
      );
    } finally {
      setBusy("");
    }
  }
  const [editing, setEditing] = useState<AiConnection | null>(null);
  const [dialogOpen, setDialogOpen] = useState(false);
  const [form, updateForm] = useImmer({
    name: "",
    protocol: "openai" as Protocol,
    base_url: "",
    model: "",
    api_key: "",
    clear: false,
  });
  const [formErrors, setFormErrors] = useState<Record<string, string>>({});
  const keyKept =
    !!editing?.key_set &&
    editing.protocol === form.protocol &&
    normUrl(editing.protocol, editing.base_url) === normUrl(form.protocol, form.base_url) &&
    !form.clear;
  const protocolLocked = (() => {
    const c = editing;
    if (!c) return false;
    return tasks.some((x) => x.connection === c.id && !x.kinds.includes(kindOf(form.protocol)));
  })();
  const formPreset = presetOf(form.protocol, form.base_url);
  const presetModels = (p: Protocol) => presets[p].flatMap((x) => (x.model ? [x.model] : []));
  function pickPreset(preset: Preset, index: number) {
    updateForm((d) => {
      if (!d.model.trim() || presetModels(d.protocol).includes(d.model.trim())) {
        d.model = preset.model ?? "";
      }
      d.base_url = index === 0 ? "" : preset.url;
    });
  }
  function pickProtocol(p: Protocol) {
    updateForm((d) => {
      if (presetOf(d.protocol, d.base_url)) d.base_url = "";
      if (presetModels(d.protocol).includes(d.model.trim())) d.model = "";
      d.protocol = p;
    });
  }
  function openCreate() {
    setEditing(null);
    updateForm((d) => {
      Object.assign(d, {
        name: "",
        protocol: "openai",
        base_url: "",
        model: "",
        api_key: "",
        clear: false,
      });
    });
    setFormErrors({});
    setDialogOpen(true);
  }
  function openEdit(c: AiConnection) {
    setEditing(c);
    updateForm((d) => {
      Object.assign(d, {
        name: c.name,
        protocol: c.protocol,
        base_url: c.base_url ?? "",
        model: c.model ?? "",
        api_key: "",
        clear: false,
      });
    });
    setFormErrors({});
    setDialogOpen(true);
  }
  async function saveConnection() {
    setBusy("conn");
    setFormErrors({});
    const body = {
      name: form.name.trim() || formPreset?.label || protocolLabel(form.protocol),
      protocol: form.protocol,
      base_url: form.base_url.trim(),
      model: form.model.trim(),
      api_key: form.api_key.trim() || undefined,
      clear_key: form.clear || undefined,
    };
    try {
      const c = editing;
      await withSudo(() =>
        c
          ? updateAiConnection({
              path: {
                id: c.id,
              },
              body,
            })
          : createAiConnection({
              body,
            }),
      );
      notifySuccess(t("common.saved"));
      setDialogOpen(false);
      await refresh();
    } catch (err) {
      if (isSudoCanceled(err)) return;
      const fe = fieldErrors(err);
      setFormErrors(
        Object.keys(fe.fields).length
          ? fe.fields
          : {
              form: fe.message,
            },
      );
    } finally {
      setBusy("");
    }
  }
  const [toDelete, setToDelete] = useState<AiConnection | null>(null);
  const deleteUsers = tasks
    .filter((x) => toDelete && x.connection === toDelete.id)
    .map((x) => taskName(x.key));
  async function removeConnection() {
    const c = toDelete;
    if (!c) return;
    setBusy("delete");
    try {
      await withSudo(() =>
        deleteAiConnection({
          path: {
            id: c.id,
          },
        }),
      );
      notifySuccess(t("common.deleted"));
      setToDelete(null);
      await refresh();
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setBusy("");
    }
  }
  const follow = "-";
  const [taskEditing, setTaskEditing] = useState<AiTask | null>(null);
  const [taskForm, updateTaskForm] = useImmer({
    connection: follow,
    model: "",
  });
  const [taskErrors, setTaskErrors] = useState<Record<string, string>>({});
  const taskConnections = connections.filter((c) =>
    taskEditing?.kinds.includes(kindOf(c.protocol)),
  );
  const taskConn = connections.find((c) => c.id === taskForm.connection);
  const taskModelHint = (() => {
    const c = taskConn;
    if (!c) return "";
    return c.model || modelHint(c.protocol, c.base_url);
  })();
  function openTask(x: AiTask) {
    setTaskEditing(x);
    const own = x.connection || (x.key === "default" ? x.effective.connection : "") || "";
    updateTaskForm((d) => {
      Object.assign(d, {
        connection: own || follow,
        model: x.model ?? "",
      });
    });
    setTaskErrors({});
  }
  async function saveTask() {
    const x = taskEditing;
    if (!x) return;
    setBusy("task");
    setTaskErrors({});
    const conn = taskForm.connection === follow ? "" : taskForm.connection;
    try {
      await withSudo(() =>
        updateAiTask({
          path: {
            key: x.key,
          },
          body: {
            connection: conn || undefined,
            model: conn ? taskForm.model.trim() || undefined : undefined,
          },
        }),
      );
      notifySuccess(t("common.saved"));
      setTaskEditing(null);
      await refresh();
    } catch (err) {
      if (isSudoCanceled(err)) return;
      const fe = fieldErrors(err);
      setTaskErrors(
        Object.keys(fe.fields).length
          ? fe.fields
          : {
              form: fe.message,
            },
      );
    } finally {
      setBusy("");
    }
  }
  function taskSource(x: AiTask) {
    if (x.key !== "default" && !x.connection) return t("settings.ai.followsDefault");
    return "";
  }
  return (
    <>
      <div className="flex flex-col gap-6">
        <ListCard
          title={t("settings.ai.connections")}
          description={t("settings.ai.connectionsHint")}
          action={
            <Button variant="outline" onClick={openCreate}>
              <Plus />
              {t("settings.ai.addConnection")}
            </Button>
          }
        >
          {ai.isPending ? (
            <div className="p-4">
              <Skeleton className="h-9.25 rounded-lg" />
            </div>
          ) : ai.isError ? (
            <ErrorAlert className="m-4 w-auto">{describeError(ai.error)}</ErrorAlert>
          ) : (
            <div className="divide-y">
              {connections.map((c) => (
                <div key={c.id} className="flex items-center gap-2.5 px-4 py-2.5">
                  <Sparkles className="size-4 shrink-0" />
                  <div className="flex min-w-0 flex-1 flex-col gap-px">
                    <span className="truncate text-sm font-medium">{c.name}</span>
                    <span className="text-muted-foreground truncate text-xs">
                      {[protocolLabel(c.protocol), serviceLabel(c)].filter(Boolean).join(" · ")}
                      {" · "}
                      <span className="font-mono">
                        {c.model || modelHint(c.protocol, c.base_url)}
                      </span>
                    </span>
                  </div>
                  <Badge variant="secondary" className="hidden shrink-0 sm:inline-flex">
                    {c.key_set ? t("settings.ai.keySaved") : t("settings.ai.noKey")}
                  </Badge>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={!c.key_set || !!busy}
                    onClick={() => {
                      void runTest(
                        c.id,
                        c.name,
                        async () =>
                          (
                            await testAiConnection({
                              path: {
                                id: c.id,
                              },
                            })
                          ).data,
                      );
                    }}
                  >
                    {busy === `test:${c.id}` ? <Spinner /> : null}
                    {t("settings.ai.test")}
                  </Button>
                  <DropdownMenu>
                    <ActionsTrigger />
                    <DropdownMenuContent align="end">
                      <DropdownMenuItem
                        onClick={() => {
                          openEdit(c);
                        }}
                      >
                        <Pencil />
                        {t("common.edit")}
                      </DropdownMenuItem>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem
                        variant="destructive"
                        onClick={() => {
                          setToDelete(c);
                        }}
                      >
                        <Trash2 />
                        {t("common.delete")}
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                </div>
              ))}
              {!connections.length ? <EmptyRow>{t("settings.ai.noConnections")}</EmptyRow> : null}
            </div>
          )}
        </ListCard>
        <ListCard title={t("settings.ai.tasks")} description={t("settings.ai.tasksHint")}>
          {ai.isPending ? (
            <div className="p-4">
              <Skeleton className="h-9.25 rounded-lg" />
            </div>
          ) : !ai.isError ? (
            <div className="divide-y">
              {tasks.map((x) => (
                <div key={x.key} className="flex items-center gap-2.5 px-4 py-2.5">
                  <div className="flex min-w-0 flex-1 flex-col gap-px">
                    <span className="truncate text-sm font-medium">{taskName(x.key)}</span>
                    <span className="text-muted-foreground truncate text-xs">
                      {x.effective.connection_name ? (
                        <>
                          {taskSource(x) ? (
                            <>
                              {taskSource(x)}
                              {": "}
                            </>
                          ) : null}
                          {x.effective.connection_name}
                          {" · "}
                          <span className="font-mono">
                            {x.effective.model ||
                              (x.effective.protocol
                                ? defaultModels[x.effective.protocol as Protocol]
                                : "")}
                          </span>
                        </>
                      ) : (
                        t("settings.ai.noConnection")
                      )}
                    </span>
                    {x.effective.connection && !x.effective.ready && x.effective.error ? (
                      <span className="text-destructive-fg text-xs">{x.effective.error}</span>
                    ) : null}
                  </div>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={!x.effective.ready || !!busy}
                    onClick={() => {
                      void runTest(
                        `task:${x.key}`,
                        taskName(x.key),
                        async () =>
                          (
                            await testAiTask({
                              path: {
                                key: x.key,
                              },
                            })
                          ).data,
                      );
                    }}
                  >
                    {busy === `test:task:${x.key}` ? <Spinner /> : null}
                    {t("settings.ai.test")}
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    disabled={!connections.length}
                    aria-label={t("common.edit")}
                    onClick={() => {
                      openTask(x);
                    }}
                  >
                    <Pencil />
                  </Button>
                </div>
              ))}
            </div>
          ) : null}
        </ListCard>
      </div>
      <Sheet open={dialogOpen} onOpenChange={setDialogOpen}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>
              {editing ? t("settings.ai.editConnection") : t("settings.ai.addConnection")}
            </SheetTitle>
            <SheetDescription>{t("settings.ai.connectionHint")}</SheetDescription>
          </SheetHeader>
          <SheetBody className="p-5">
            <form
              id="settings-ai-conn"
              onSubmit={(e) => {
                e.preventDefault();
                void saveConnection();
              }}
            >
              <FieldGroup className="gap-4">
                <Field data-invalid={!!formErrors.protocol || undefined}>
                  <FieldLabel>{t("settings.ai.protocol")}</FieldLabel>
                  <ChoiceGroup
                    value={form.protocol}
                    onValueChange={pickProtocol}
                    aria-label={t("settings.ai.protocol")}
                    className="grid-cols-1 sm:grid-cols-3"
                  >
                    {protocols.map((p) => (
                      <ChoiceTile
                        key={p}
                        value={p}
                        label={t(`settings.ai.protocols.${p}.label`)}
                        sub={t(`settings.ai.protocols.${p}.sub`)}
                        icon={protocolIcons[p]}
                      />
                    ))}
                  </ChoiceGroup>
                  <FieldDescription>
                    {t(`settings.ai.protocolHint.${form.protocol}`)}
                  </FieldDescription>
                  {protocolLocked ? (
                    <FieldError>{t("settings.ai.protocolLocked")}</FieldError>
                  ) : null}
                  {formErrors.protocol ? <FieldError>{formErrors.protocol}</FieldError> : null}
                </Field>
                <Field>
                  <FieldLabel>{t("settings.ai.service")}</FieldLabel>
                  <div className="flex flex-wrap gap-1.5">
                    {presets[form.protocol].map((x, i) => (
                      <Chip
                        key={x.url}
                        selected={formPreset === x}
                        onClick={() => {
                          pickPreset(x, i);
                        }}
                      >
                        {x.label}
                      </Chip>
                    ))}
                  </div>
                  <FieldDescription>{t("settings.ai.serviceHint")}</FieldDescription>
                </Field>
                <Field data-invalid={!!formErrors.base_url || undefined}>
                  <FieldLabel htmlFor="ai-base">
                    {form.protocol === "decisions"
                      ? t("settings.ai.endpointUrl")
                      : t("settings.ai.baseUrl")}
                  </FieldLabel>
                  <Input
                    className="font-mono"
                    id="ai-base"
                    value={form.base_url}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.base_url = e.target.value;
                      })
                    }
                    placeholder={presets[form.protocol][0].url}
                  />
                  {form.protocol === "decisions" ? (
                    <FieldDescription>{t("settings.ai.endpointHint")}</FieldDescription>
                  ) : null}
                  {formErrors.base_url ? <FieldError>{formErrors.base_url}</FieldError> : null}
                </Field>
                <div className="grid gap-3 sm:grid-cols-2">
                  <Field data-invalid={!!formErrors.model || undefined}>
                    <FieldLabel htmlFor="ai-model">{t("settings.ai.model")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="ai-model"
                      value={form.model}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.model = e.target.value;
                        })
                      }
                      placeholder={modelHint(form.protocol, form.base_url)}
                    />
                    {formErrors.model ? <FieldError>{formErrors.model}</FieldError> : null}
                  </Field>
                  <Field data-invalid={!!formErrors.name || undefined}>
                    <FieldLabel htmlFor="ai-name">{t("common.name")}</FieldLabel>
                    <Input
                      id="ai-name"
                      value={form.name}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.name = e.target.value;
                        })
                      }
                      maxLength={60}
                      placeholder={formPreset?.label || protocolLabel(form.protocol)}
                    />
                    {formErrors.name ? <FieldError>{formErrors.name}</FieldError> : null}
                  </Field>
                </div>
                <Field data-invalid={!!formErrors.api_key || undefined}>
                  <FieldLabel htmlFor="ai-key">{t("settings.ai.key")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="ai-key"
                    value={form.api_key}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.api_key = e.target.value;
                      })
                    }
                    type="password"
                    autoComplete="new-password"
                    disabled={form.clear}
                    placeholder={keyKept ? t("settings.ai.keyStored") : ""}
                  />
                  <FieldDescription>
                    {keyKept ? t("settings.ai.keyKeep") : t("settings.ai.keyHint")}
                  </FieldDescription>
                  {formErrors.api_key ? <FieldError>{formErrors.api_key}</FieldError> : null}
                </Field>
                {editing?.key_set ? (
                  <Field orientation="horizontal">
                    <Checkbox
                      id="ai-clear"
                      checked={form.clear}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.clear = v === true;
                        })
                      }
                    />
                    <FieldLabel htmlFor="ai-clear" className="font-normal">
                      {t("settings.ai.clearKey")}
                    </FieldLabel>
                  </Field>
                ) : null}
                {formErrors.form ? <FieldError>{formErrors.form}</FieldError> : null}
              </FieldGroup>
            </form>
          </SheetBody>
          <SheetFooter>
            <FormActions
              form="settings-ai-conn"
              busy={busy === "conn"}
              disabled={protocolLocked}
              onCancel={() => setDialogOpen(false)}
            >
              {t("common.save")}
            </FormActions>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <Dialog
        open={!!taskEditing}
        onOpenChange={(v) => {
          if (!v) setTaskEditing(null);
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{taskEditing ? taskName(taskEditing.key) : ""}</DialogTitle>
            <DialogDescription>{taskEditing ? taskHint(taskEditing.key) : ""}</DialogDescription>
          </DialogHeader>
          <form
            id="settings-ai-task"
            onSubmit={(e) => {
              e.preventDefault();
              void saveTask();
            }}
          >
            <FieldGroup className="gap-4">
              <Field data-invalid={!!taskErrors.connection || undefined}>
                <FieldLabel>{t("settings.ai.connection")}</FieldLabel>
                <Select
                  value={taskForm.connection}
                  onValueChange={(v) =>
                    updateTaskForm((d) => {
                      d.connection = v;
                    })
                  }
                >
                  <SelectTrigger className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value={follow}>
                      {taskEditing?.key === "default"
                        ? t("settings.ai.noConnection")
                        : t("settings.ai.followsDefault")}
                    </SelectItem>
                    {taskConnections.map((c) => (
                      <SelectItem key={c.id} value={c.id}>
                        {c.name === protocolLabel(c.protocol)
                          ? c.name
                          : `${c.name} · ${protocolLabel(c.protocol)}`}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                {taskEditing && taskConnections.length < connections.length ? (
                  <FieldDescription>{t("settings.ai.kindHint")}</FieldDescription>
                ) : null}
                {taskErrors.connection ? <FieldError>{taskErrors.connection}</FieldError> : null}
              </Field>
              {taskForm.connection !== follow ? (
                <Field data-invalid={!!taskErrors.model || undefined}>
                  <FieldLabel htmlFor="ai-task-model">{t("settings.ai.model")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="ai-task-model"
                    value={taskForm.model}
                    onChange={(e) =>
                      updateTaskForm((d) => {
                        d.model = e.target.value;
                      })
                    }
                    placeholder={taskModelHint}
                  />
                  <FieldDescription>{t("settings.ai.taskModelHint")}</FieldDescription>
                  {taskErrors.model ? <FieldError>{taskErrors.model}</FieldError> : null}
                </Field>
              ) : null}
              {taskErrors.form ? <FieldError>{taskErrors.form}</FieldError> : null}
            </FieldGroup>
          </form>
          <DialogFooter>
            <FormActions
              form="settings-ai-task"
              busy={busy === "task"}
              onCancel={() => setTaskEditing(null)}
            >
              {t("common.save")}
            </FormActions>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={!!toDelete}
        busy={busy === "delete"}
        title={t("settings.ai.deleteTitle")}
        message={
          deleteUsers.length
            ? t("settings.ai.deleteUsed", {
                name: toDelete?.name ?? "",
                tasks: deleteUsers.join(", "),
              })
            : t("settings.ai.deleteConfirm", {
                name: toDelete?.name ?? "",
              })
        }
        action={t("common.delete")}
        onOpenChange={(v) => {
          if (!v) setToDelete(null);
        }}
        onConfirm={removeConnection}
      />
    </>
  );
}
