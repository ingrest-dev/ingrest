import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Check,
  Copy,
  Download,
  Eye,
  KeyRound,
  LockKeyhole,
  Plus,
  SquareTerminal,
  TriangleAlert,
  Unlink,
  UserRoundPlus,
} from "lucide-react";
import {
  connectTerminalUser,
  createTerminalUser,
  disconnectTerminalUser,
  type TermUser,
  updateTerminalSettings,
} from "@/api/gen";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import PasswordInput from "@/components/PasswordInput";
import SearchSelect from "@/components/SearchSelect";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { writeText } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

type Mode = "password" | "key" | "existing";

const FIELDS = ["name", "login", "password", "key", "shell", "home", "sudo"];

type Props = {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  shells: string[];
  defaultShell: string;
  panelUser: string;
  rootShell?: boolean;
  onOpenShell?: (user: TermUser) => void;
};

function initialForm(shell: string) {
  return {
    mode: "password" as Mode,
    name: "",
    shell,
    home: "",
    password: "",
    keySource: "generate" as "generate" | "paste",
    key: "",
    sudo: true,
    existing: "",
  };
}

export function createBody(form: ReturnType<typeof initialForm>) {
  const key = form.mode === "key" && form.keySource === "paste" ? form.key.trim() : "";
  return {
    name: form.name.trim(),
    login: form.mode === "key" ? ("key" as const) : ("password" as const),
    password: form.password || undefined,
    key: key || undefined,
    shell: form.shell || undefined,
    home: form.home.trim() || undefined,
    sudo: form.sudo,
  };
}

export function formReady(form: ReturnType<typeof initialForm>) {
  if (form.mode === "existing") return !!form.existing;
  if (!form.name.trim()) return false;
  if ((form.mode === "password" || form.sudo) && form.password.length < 12) return false;
  if (form.mode === "key" && form.keySource === "paste" && !form.key.trim()) return false;
  return true;
}

export default function TerminalUsersSheet({
  open = false,
  onOpenChange,
  shells,
  defaultShell,
  panelUser,
  rootShell = false,
  onOpenShell,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const users = useQuery({ ...queries.terminalUsers(), enabled: open });
  const [view, setView] = useState<"list" | "add" | "created">("list");
  const candidates = useQuery({ ...queries.terminalCandidates(), enabled: open && view === "add" });
  const [form, updateForm] = useImmer(initialForm(defaultShell));
  const { busy, errors, message, run, clear } = useSubmit({ known: FIELDS });
  const [secret, setSecret] = useState({ name: "", key: "" });
  const [copied, setCopied] = useState(false);
  const [leaving, setLeaving] = useState<TermUser>();
  const {
    busy: leaveBusy,
    message: leaveError,
    run: runLeave,
    clear: clearLeave,
  } = useSubmit({ known: [] });

  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) {
      setView("list");
      setSecret({ name: "", key: "" });
    }
  }

  function startAdd() {
    updateForm(() => initialForm(defaultShell));
    clear();
    setCopied(false);
    setView("add");
  }

  function refresh() {
    void qc.invalidateQueries({ queryKey: queries.terminalUsers().queryKey });
    void qc.invalidateQueries({ queryKey: queries.terminalCandidates().queryKey });
  }

  async function submit() {
    await run(async () => {
      if (form.mode === "existing") {
        const existing = form.existing;
        const sudo = form.sudo;
        await withSudo(() => connectTerminalUser({ body: { name: existing, sudo } }));
        setView("list");
      } else {
        const body = createBody(form);
        const res = (await withSudo(() => createTerminalUser({ body }))).data;
        if (res.private_key) {
          setSecret({ name: res.user.name, key: res.private_key });
          setView("created");
        } else setView("list");
      }
      refresh();
    });
  }

  async function disconnect() {
    if (!leaving) return;
    const id = leaving.id;
    await runLeave(async () => {
      await withSudo(() => disconnectTerminalUser({ path: { id } }));
      setLeaving(undefined);
      refresh();
    });
  }

  const { busy: rootBusy, message: rootError, run: runRoot } = useSubmit({ known: [] });
  async function setRoot(on: boolean) {
    await runRoot(async () => {
      await withSudo(() => updateTerminalSettings({ body: { root_shell: on } }));
      await qc.invalidateQueries({ queryKey: queries.terminalSettings().queryKey });
    });
  }

  async function copy() {
    if (await writeText(secret.key)) setCopied(true);
  }

  function download() {
    const url = URL.createObjectURL(new Blob([secret.key], { type: "application/x-pem-file" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = `id_ed25519_${secret.name}`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 0);
  }

  const set = <K extends keyof ReturnType<typeof initialForm>>(
    k: K,
    v: ReturnType<typeof initialForm>[K],
  ) =>
    updateForm((d) => {
      d[k] = v;
    });

  const modes = [
    { value: "password" as const, icon: LockKeyhole },
    { value: "key" as const, icon: KeyRound },
    { value: "existing" as const, icon: UserRoundPlus },
  ];
  const candidateOptions = (candidates.data ?? []).map((c) => ({
    value: c.name,
    label: c.name,
    hint: [c.sudo ? t("terminal.users.sudo") : "", t("terminal.users.keys", { count: c.keys })]
      .filter(Boolean)
      .join(" · "),
  }));
  const pickedCandidate = candidates.data?.find((c) => c.name === form.existing);
  const needPassword = form.mode === "password" || form.sudo;

  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="md">
          <SheetHeader>
            <SheetTitle>
              {view === "created"
                ? t("terminal.users.createdTitle")
                : view === "add"
                  ? t("terminal.users.addTitle")
                  : t("terminal.users.title")}
            </SheetTitle>
            <SheetDescription>
              {view === "created"
                ? t("terminal.users.createdHint", { name: secret.name })
                : view === "add"
                  ? t("terminal.users.addHint")
                  : t("terminal.users.hint")}
            </SheetDescription>
          </SheetHeader>
          {view === "list" ? (
            <SheetBody>
              <SheetSection
                className="gap-2"
                action={
                  <Button variant="outline" onClick={startAdd}>
                    <Plus />
                    {t("terminal.users.add")}
                  </Button>
                }
                title={t("terminal.users.open")}
              >
                {users.isPending ? (
                  <div className="flex flex-col gap-2">
                    <Skeleton className="h-12" />
                    <Skeleton className="h-12" />
                  </div>
                ) : !users.data?.length ? (
                  <EmptyRow className="py-4">
                    {t("terminal.users.none", { user: panelUser })}
                  </EmptyRow>
                ) : (
                  <div className="divide-y rounded-lg border" data-slot="terminal-users">
                    {users.data.map((u) => (
                      <div key={u.id} className="flex items-center gap-3 px-3 py-2.5">
                        <div className="flex min-w-0 flex-1 flex-col gap-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-mono text-sm">{u.name}</span>
                            {u.sudo ? (
                              <Badge variant="muted">{t("terminal.users.sudo")}</Badge>
                            ) : null}
                            {u.state !== "ok" ? (
                              <Badge variant="warning">
                                <TriangleAlert />
                                {t(`terminal.users.state.${u.state}`)}
                              </Badge>
                            ) : null}
                          </div>
                          <span className="text-muted-foreground text-xs [overflow-wrap:anywhere]">
                            {(u.state === "ok" || u.state === "no_login"
                              ? [
                                  u.home ? `${u.home} · ${u.shell}` : u.shell,
                                  u.password
                                    ? t("terminal.users.password")
                                    : t("terminal.users.noPassword"),
                                  t("terminal.users.keys", { count: u.keys }),
                                  u.created ? t("terminal.users.created") : "",
                                ]
                              : [`uid ${u.uid}`, u.created ? t("terminal.users.created") : ""]
                            )
                              .filter(Boolean)
                              .join(" · ")}
                          </span>
                        </div>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          disabled={u.state !== "ok"}
                          aria-label={t("terminal.users.openShell", { name: u.name })}
                          onClick={() => {
                            onOpenShell?.(u);
                            onOpenChange?.(false);
                          }}
                        >
                          <SquareTerminal />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={`${t("terminal.users.disconnect")} ${u.name}`}
                          onClick={() => {
                            clearLeave();
                            setLeaving(u);
                          }}
                        >
                          <Unlink />
                        </Button>
                      </div>
                    ))}
                  </div>
                )}
              </SheetSection>
              <SheetSection>
                <label htmlFor="tu-root" className="flex cursor-pointer items-start gap-3">
                  <span className="flex flex-1 flex-col gap-0.5">
                    <span className="text-sm font-medium">
                      {t("terminal.users.rootShell", { user: panelUser })}
                    </span>
                    <span className="text-muted-foreground text-sm">
                      {t("terminal.users.rootShellHint")}
                    </span>
                    {rootError ? <FieldError>{rootError}</FieldError> : null}
                  </span>
                  <Switch
                    id="tu-root"
                    checked={rootShell}
                    disabled={rootBusy}
                    onCheckedChange={(v) => void setRoot(v)}
                    className="mt-px"
                  />
                </label>
              </SheetSection>
            </SheetBody>
          ) : view === "created" ? (
            <SheetBody className="gap-3 p-5">
              <div className="flex gap-1.5">
                <code className="bg-muted/50 max-h-64 min-w-0 flex-1 overflow-auto rounded-lg border px-3 py-2.5 font-mono text-xs whitespace-pre">
                  {secret.key}
                </code>
                <div className="flex shrink-0 flex-col gap-1.5">
                  <Button
                    variant="outline"
                    size="icon-lg"
                    aria-label={t("common.copy")}
                    onClick={copy}
                  >
                    {copied ? <Check /> : <Copy />}
                  </Button>
                  <Button
                    variant="outline"
                    size="icon-lg"
                    aria-label={t("terminal.users.download")}
                    onClick={download}
                  >
                    <Download />
                  </Button>
                </div>
              </div>
              <Alert variant="warning">
                <Eye />
                <AlertDescription>{t("terminal.users.onceWarning")}</AlertDescription>
              </Alert>
            </SheetBody>
          ) : (
            <SheetBody className="gap-4 p-5">
              <form
                id="terminal-user-form"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submit();
                }}
                className="flex flex-col gap-4"
              >
                <ChoiceGroup
                  value={form.mode}
                  onValueChange={(v) => {
                    set("mode", v);
                    clear();
                  }}
                  className="grid-cols-1 sm:grid-cols-3"
                >
                  {modes.map((m) => (
                    <ChoiceTile
                      key={m.value}
                      value={m.value}
                      icon={m.icon}
                      label={t(`terminal.users.mode.${m.value}`)}
                      sub={t(`terminal.users.mode.${m.value}Hint`)}
                    />
                  ))}
                </ChoiceGroup>
                {form.mode === "existing" ? (
                  <Field data-invalid={!!errors.name || undefined} className="gap-1.5">
                    <FieldLabel className="text-sm">{t("terminal.users.user")}</FieldLabel>
                    {candidates.isPending ? (
                      <Skeleton className="h-8" />
                    ) : candidateOptions.length ? (
                      <SearchSelect
                        value={form.existing}
                        onValueChange={(v) => set("existing", v)}
                        options={candidateOptions}
                        mono
                        aria-label={t("terminal.users.user")}
                      />
                    ) : (
                      <FieldDescription>{t("terminal.users.noCandidates")}</FieldDescription>
                    )}
                    {pickedCandidate ? (
                      <FieldDescription className="font-mono">
                        {pickedCandidate.home}
                        {" · "}
                        {pickedCandidate.shell}
                      </FieldDescription>
                    ) : null}
                    {errors.name ? <FieldError>{errors.name}</FieldError> : null}
                  </Field>
                ) : (
                  <>
                    <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                      <Field data-invalid={!!errors.name || undefined} className="gap-1.5">
                        <FieldLabel htmlFor="tu-name" className="text-sm">
                          {t("terminal.users.name")}
                        </FieldLabel>
                        <Input
                          id="tu-name"
                          className="font-mono"
                          value={form.name}
                          onChange={(e) => set("name", e.target.value.toLowerCase())}
                          required
                          maxLength={32}
                          pattern="[a-z_][a-z0-9_\-]*"
                          autoComplete="off"
                          spellCheck={false}
                        />
                        {errors.name ? (
                          <FieldError>{errors.name}</FieldError>
                        ) : (
                          <FieldDescription>{t("terminal.users.nameHint")}</FieldDescription>
                        )}
                      </Field>
                      <Field data-invalid={!!errors.shell || undefined} className="gap-1.5">
                        <FieldLabel className="text-sm">
                          {t("terminal.users.loginShell")}
                        </FieldLabel>
                        {shells.length ? (
                          <Select value={form.shell} onValueChange={(v) => set("shell", v ?? "")}>
                            <SelectTrigger
                              className="w-full font-mono"
                              aria-label={t("terminal.users.loginShell")}
                            >
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              {shells.map((sh) => (
                                <SelectItem key={sh} value={sh} className="font-mono">
                                  {sh}
                                </SelectItem>
                              ))}
                            </SelectContent>
                          </Select>
                        ) : (
                          <FieldDescription>{t("terminal.users.noShells")}</FieldDescription>
                        )}
                        {errors.shell ? <FieldError>{errors.shell}</FieldError> : null}
                      </Field>
                    </div>
                    <Field data-invalid={!!errors.home || undefined} className="gap-1.5">
                      <FieldLabel htmlFor="tu-home" className="text-sm">
                        {t("terminal.users.home")}
                      </FieldLabel>
                      <Input
                        id="tu-home"
                        className="font-mono"
                        value={form.home}
                        onChange={(e) => set("home", e.target.value)}
                        placeholder={`/home/${form.name.trim() || "…"}`}
                        spellCheck={false}
                      />
                      {errors.home ? <FieldError>{errors.home}</FieldError> : null}
                    </Field>
                    {form.mode === "key" ? (
                      <Field data-invalid={!!errors.key || undefined} className="gap-1.5">
                        <div className="flex items-center justify-between gap-2">
                          <FieldLabel className="text-sm">{t("terminal.users.key")}</FieldLabel>
                          <SegmentedControl
                            value={form.keySource}
                            onValueChange={(v) => set("keySource", v)}
                            options={[
                              { value: "generate" as const, label: t("terminal.users.generate") },
                              { value: "paste" as const, label: t("terminal.users.paste") },
                            ]}
                          />
                        </div>
                        {form.keySource === "paste" ? (
                          <Textarea
                            className="min-h-20 font-mono"
                            aria-label={t("terminal.users.publicKey")}
                            value={form.key}
                            onChange={(e) => set("key", e.target.value)}
                            placeholder="ssh-ed25519 AAAA… user@laptop"
                            spellCheck={false}
                          />
                        ) : (
                          <FieldDescription>{t("terminal.users.generateHint")}</FieldDescription>
                        )}
                        {errors.key ? <FieldError>{errors.key}</FieldError> : null}
                      </Field>
                    ) : null}
                    <Field data-invalid={!!errors.password || undefined} className="gap-1.5">
                      <FieldLabel htmlFor="tu-password" className="text-sm">
                        {needPassword
                          ? t("terminal.users.passwordLabel")
                          : t("terminal.users.passwordOptional")}
                      </FieldLabel>
                      <PasswordInput
                        id="tu-password"
                        value={form.password}
                        onValueChange={(v) => set("password", v)}
                        invalid={!!errors.password}
                        autoComplete="new-password"
                        minLength={needPassword ? 12 : undefined}
                        required={needPassword}
                      />
                      {errors.password ? (
                        <FieldError>{errors.password}</FieldError>
                      ) : (
                        <FieldDescription>
                          {form.sudo
                            ? t("terminal.users.passwordSudoHint")
                            : t("terminal.users.passwordHint")}
                        </FieldDescription>
                      )}
                    </Field>
                  </>
                )}
                <label
                  htmlFor="tu-sudo"
                  className="flex cursor-pointer items-start gap-3 rounded-lg border px-3 py-2.5"
                >
                  <span className="flex flex-1 flex-col gap-0.5">
                    <span className="text-xs">{t("terminal.users.sudoLabel")}</span>
                    <span className="text-muted-foreground text-sm">
                      {form.mode === "existing" && pickedCandidate?.sudo
                        ? t("terminal.users.sudoMember")
                        : t("terminal.users.sudoHint")}
                    </span>
                  </span>
                  <Switch
                    id="tu-sudo"
                    checked={form.sudo || (form.mode === "existing" && !!pickedCandidate?.sudo)}
                    disabled={form.mode === "existing" && !!pickedCandidate?.sudo}
                    onCheckedChange={(v) => set("sudo", v)}
                    className="mt-px"
                  />
                </label>
                {message || errors.login || errors.sudo ? (
                  <FieldError>{message || errors.login || errors.sudo}</FieldError>
                ) : null}
              </form>
            </SheetBody>
          )}
          <SheetFooter>
            {view === "add" ? (
              <>
                <Button variant="outline" onClick={() => setView("list")}>
                  {t("common.cancel")}
                </Button>
                <Button type="submit" form="terminal-user-form" disabled={busy || !formReady(form)}>
                  {busy ? <Spinner /> : null}
                  {form.mode === "existing"
                    ? t("terminal.users.connect")
                    : t("terminal.users.create")}
                </Button>
              </>
            ) : view === "created" ? (
              <Button onClick={() => setView("list")}>{t("terminal.users.done")}</Button>
            ) : (
              <Button variant="outline" onClick={() => onOpenChange?.(false)}>
                {t("common.close")}
              </Button>
            )}
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={!!leaving}
        onOpenChange={(v) => {
          if (!v) setLeaving(undefined);
        }}
        title={t("terminal.users.disconnectTitle", { name: leaving?.name ?? "" })}
        message={t("terminal.users.disconnectMessage")}
        action={t("terminal.users.disconnect")}
        icon={Unlink}
        busy={leaveBusy}
        error={leaveError}
        onConfirm={() => void disconnect()}
      />
    </>
  );
}
