import { useEffect, useEffectEvent, useState } from "react";
import { Toggle } from "@/components/kit/toggle";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { ArrowLeft, ArrowRight, Check, Lock, LockOpen, Rocket } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { createApp } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import SegmentedControl from "@/components/SegmentedControl";
import { envInput, envRowsOut, guessEnv, type EnvScope } from "@/components/deploy/app";
import { previewPasswordInput, buildSpec, type Runtime } from "@/components/deploy/appForm";
import { AppFormProvider, useAppForm } from "@/components/deploy/editor";
import BuildFields from "@/components/deploy/fields/BuildFields";
import DomainFields from "@/components/deploy/fields/DomainFields";
import PreviewFields from "@/components/deploy/fields/PreviewFields";
import RunFields from "@/components/deploy/fields/RunFields";
import SourceFields from "@/components/deploy/fields/SourceFields";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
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
import { Textarea } from "@/components/ui/textarea";
import { fieldErrors } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { notifySuccess } from "@/composables/feedback";
import { useDirtyClose } from "@/composables/dirtyClose";
import { withSudo } from "@/composables/sudo";
import { RowButton } from "@/components/kit/row-button";

type Step = "source" | "build" | "run" | "env";
type Props = {
  runtimes: Runtime[];
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onCreated?: (id: string) => void;
};

export default function AppSheet({ runtimes, open = false, onOpenChange, onCreated }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [step, setStep] = useState(0);
  const [envText, setEnvText] = useState("");
  const [envMeta, updateEnvMeta] = useImmer<Record<string, { scope: EnvScope; secret: boolean }>>(
    {},
  );
  const envParsed = envRowsOut(envText, envMeta);
  const form = useAppForm({
    runtimes,
    enabled: open,
  });
  const {
    f,
    prebuilt,
    isStatic,
    isCompose,
    check,
    checkSkip,
    checking,
    sourceReady,
    statusToken,
    setChecked,
    setErrors,
    runCheck,
    runDetect,
    err,
  } = form;
  const steps: Step[] = prebuilt ? ["source", "run", "env"] : ["source", "build", "run", "env"];
  const current = steps[step];
  const { asking, setAsking, mark, request, discard } = useDirtyClose((v) => onOpenChange?.(v), {
    ...f,
    publicKey: "",
    env: envText,
  });
  const markInitial = useEffectEvent(mark);
  useEffect(() => {
    markInitial();
  }, []);
  const { busy, message, run, setMessage } = useSubmit();
  const envScopeOptions = [
    { value: "runtime" as EnvScope, label: t("deploy.env.runtime") },
    { value: "build" as EnvScope, label: t("deploy.env.build") },
    { value: "both" as EnvScope, label: t("deploy.env.both") },
  ];
  function setScope(key: string, scope: EnvScope) {
    updateEnvMeta((d) => {
      d[key] = { ...(d[key] ?? guessEnv(key)), scope };
    });
  }
  function toggleSecret(key: string) {
    const m = envMeta[key] ?? guessEnv(key);
    updateEnvMeta((d) => {
      d[key] = { ...m, secret: !m.secret };
    });
  }
  const stepReady = (() => {
    switch (current) {
      case "source":
        return sourceReady;
      case "build":
        return !isStatic || !!f.command.trim();
      case "run":
        return isStatic || (Number(f.port) > 0 && (!isCompose || !!f.service.trim()));
      default:
        return true;
    }
  })();
  const fieldStep: [RegExp, Step][] = [
    [/^(name|token|key_id|host_key|spec\.source)/, "source"],
    [/^spec\.build/, "build"],
    [/^(spec\.(run|preview)|preview_password)/, "run"],
    [/^env/, "env"],
  ];
  async function next() {
    if (!stepReady) return;
    let ok = !!check?.ok;
    let branch = f.branch;
    if (current === "source" && !prebuilt && !ok && !checkSkip) {
      const res = await runCheck();
      if (!res.ok) {
        setChecked((c) => ({ ...c, skip: true }));
        return;
      }
      ok = true;
      branch = res.branch;
    }
    if (step < steps.length - 1) {
      if (current === "source" && !prebuilt && ok) void runDetect(branch);
      setStep(step + 1);
      return;
    }
    await submit();
  }
  async function submit() {
    setErrors({});
    await run(
      async () => {
        const res = await withSudo(() =>
          createApp({
            body: {
              name: f.name,
              spec: buildSpec(f),
              env: envInput(envParsed),
              token: f.auth === "token" || statusToken ? f.token || undefined : undefined,
              key_id: f.auth === "key" ? f.keyId : undefined,
              host_key: f.hostKey || undefined,
              preview_password: previewPasswordInput(f),
              deploy: true,
            },
          }),
        );
        void qc.invalidateQueries({ queryKey: ["apps"] });
        notifySuccess(t("deploy.created", { name: res.data.app.name }));
        onOpenChange?.(false);
        onCreated?.(res.data.app.id);
      },
      (e) => {
        const fe = fieldErrors(e);
        setErrors(fe.fields);
        setMessage(fe.message || Object.entries(fe.fields).map(([k, v]) => `${k}: ${v}`)[0] || "");
        const first = Object.keys(fe.fields)[0];
        const target = first && fieldStep.find(([re]) => re.test(first))?.[1];
        if (target) setStep(Math.max(0, steps.indexOf(target)));
        return true;
      },
    );
  }
  const primaryLabel = (() => {
    if (current === "source" && !prebuilt && !check?.ok && checkSkip)
      return t("deploy.form.nextAnyway");
    return step === steps.length - 1 ? t("deploy.form.createDeploy") : t("deploy.form.next");
  })();
  return (
    <AppFormProvider value={form}>
      <Sheet open={open} onOpenChange={request}>
        <SheetContent size="lg">
          <SheetHeader className="border-b-0 pb-0">
            <SheetTitle>{t("deploy.form.newTitle")}</SheetTitle>
            <SheetDescription>{t("deploy.form.newHint")}</SheetDescription>
          </SheetHeader>
          <div className="flex gap-5 overflow-x-auto border-b px-5 pt-4">
            {steps.map((s, i) => (
              <RowButton
                key={s}
                onClick={() => {
                  if (i < step) setStep(i);
                }}
                className={cn([
                  "-mb-px flex shrink-0 items-center gap-2 border-b-2 pb-2.5 text-xs font-medium whitespace-nowrap transition-colors",
                  i === step ? "border-foreground" : "text-muted-foreground border-transparent",
                  i > step ? "cursor-default" : "hover:text-foreground",
                ])}
              >
                <span
                  className={cn([
                    "flex size-4.5 items-center justify-center rounded-full text-xs tabular-nums",
                    i < step
                      ? "bg-primary text-primary-foreground"
                      : i === step
                        ? "bg-foreground text-background"
                        : "bg-muted text-muted-foreground",
                  ])}
                >
                  {i < step ? <Check className="size-3" /> : i + 1}
                </span>
                {t(`deploy.form.steps.${s}`)}
              </RowButton>
            ))}
          </div>
          <SheetBody className="p-5">
            <form
              id="app-form"
              onSubmit={(e) => {
                e.preventDefault();
                void next();
              }}
              className="flex flex-1 flex-col gap-5"
            >
              {current === "source" ? (
                <SourceFields wizard />
              ) : current === "build" ? (
                <BuildFields />
              ) : current === "run" ? (
                <>
                  <RunFields />
                  <DomainFields />
                  {!prebuilt && !isCompose && (
                    <div className="flex flex-col gap-3 rounded-lg border p-3.5">
                      <PreviewFields />
                    </div>
                  )}
                </>
              ) : (
                <>
                  <Field>
                    <FieldLabel htmlFor="app-env">{t("deploy.form.envTitle")}</FieldLabel>
                    <FieldDescription className="-mt-1 text-sm">
                      {isCompose ? t("deploy.compose.envHint") : t("deploy.form.envHint")}
                    </FieldDescription>
                    <Textarea
                      id="app-env"
                      value={envText}
                      onChange={(e) => setEnvText(e.target.value)}
                      rows={7}
                      spellCheck="false"
                      placeholder={"NODE_ENV=production\nDATABASE_URL=postgres://…"}
                      className="min-h-[164px] font-mono"
                    />
                  </Field>
                  {envParsed.length > 0 && (
                    <div className="overflow-hidden rounded-lg border">
                      {envParsed.map((e) => (
                        <div
                          key={e.key}
                          className="border-accent grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-2.5 border-b px-3 py-2 last:border-b-0"
                        >
                          <div className="flex min-w-0 flex-col">
                            <code className="truncate font-mono text-xs">{e.key}</code>
                            <span className="text-muted-foreground truncate font-mono text-xs">
                              {e.secret ? "••••••" : e.value || '""'}
                            </span>
                          </div>
                          <SegmentedControl
                            value={e.scope}
                            options={envScopeOptions}
                            onValueChange={(v: EnvScope) => setScope(e.key, v)}
                          />
                          <Toggle
                            size="icon"
                            aria-label={t("deploy.env.secretToggle")}
                            title={e.secret ? t("deploy.env.secret") : t("deploy.env.plain")}
                            pressed={e.secret}
                            onPressedChange={() => toggleSecret(e.key)}
                          >
                            {e.secret ? <Lock /> : <LockOpen />}
                          </Toggle>
                        </div>
                      ))}
                    </div>
                  )}
                  <span className="text-muted-foreground text-sm">{t("deploy.form.envNote")}</span>
                  {err("env") && <FieldError>{err("env")}</FieldError>}
                </>
              )}
              {message && <ErrorAlert>{message}</ErrorAlert>}
            </form>
          </SheetBody>
          <SheetFooter>
            <span className="text-muted-foreground mr-auto text-xs">
              {t("deploy.form.stepOf", { n: step + 1, total: steps.length })}
            </span>
            {step > 0 && (
              <Button
                type="button"
                variant="outline"
                onClick={() => {
                  setStep(step - 1);
                }}
              >
                <ArrowLeft />
                {t("deploy.form.back")}
              </Button>
            )}
            <Button type="submit" form="app-form" disabled={busy || checking || !stepReady}>
              {primaryLabel}
              {busy || checking ? (
                <Spinner swap />
              ) : step === steps.length - 1 ? (
                <Rocket />
              ) : (
                <ArrowRight />
              )}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={asking}
        onOpenChange={setAsking}
        title={t("common.unsavedTitle")}
        message={t("common.unsavedText")}
        action={t("common.dontSave")}
        onConfirm={discard}
      />
    </AppFormProvider>
  );
}
