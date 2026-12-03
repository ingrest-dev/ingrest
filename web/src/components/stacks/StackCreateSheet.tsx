import { useTranslation } from "react-i18next";
import { useState } from "react";
import RuntimePicker from "@/components/containers/RuntimePicker";
import { GitBranch, SquareTerminal } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { createStack } from "@/api/gen";
import CodeEditor from "@/components/CodeEditor";
import JobLog from "@/components/JobLog";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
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
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type Runtime = string;
type Props = {
  runtimes: Runtime[];
  root: string;
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onCreated?: (id: string) => void };
export default function StackCreateSheet({
  runtimes,
  root,
  open = false,
  onOpenChange,
  onCreated,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const template = `services:
  app:
    image: nginx:1.29-alpine
    restart: unless-stopped
    ports:
      - "127.0.0.1:8080:80"
`;
  const [name, setName] = useState("");
  const [runtime, setRuntime] = useState<Runtime>("docker");
  const [compose, setCompose] = useState(template);
  const [env, setEnv] = useState("");
  const [deploy, setDeploy] = useState(true);
  const { busy, errors, message, run, clear } = useSubmit();
  const [jobId, setJobId] = useState<string>();
  const [createdId, setCreatedId] = useState("");
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) {
      setName("");
      setRuntime(runtimes[0] ?? "docker");
      setCompose(template);
      setEnv("");
      setDeploy(true);
      clear();
      setJobId(undefined);
      setCreatedId("");
    }
  }
  async function submit() {
    await run(async () => {
      const res = await withSudo(() =>
        createStack({
          body: {
            name: name.trim(),
            runtime: runtime || undefined,
            compose: compose,
            env: env,
            deploy: deploy,
          },
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["stacks"],
      });
      const id = res.data.stack.id ?? "";
      setCreatedId(id);
      if (res.data.job_id) setJobId(res.data.job_id);
      else finish(id);
    });
  }
  function finish(id = createdId) {
    onOpenChange?.(false);
    if (id) onCreated?.(id);
  }
  function finished() {
    void qc.invalidateQueries({
      queryKey: ["stacks"],
    });
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="lg">
        <SheetHeader>
          <SheetTitle>{t("stacks.createTitle")}</SheetTitle>
          <SheetDescription>
            {t("stacks.createHint", {
              root,
            })}
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          {jobId ? (
            <div className="p-5">
              <JobLog jobId={jobId} maxHeight="60vh" onFinished={finished} />
            </div>
          ) : (
            <form
              id="stack-create"
              onSubmit={(e) => {
                e.preventDefault();
                void submit();
              }}
              className="p-5"
            >
              <FieldGroup className="gap-5">
                <div className="flex flex-wrap items-start gap-4">
                  <Field data-invalid={!!errors.name || undefined} className="min-w-[220px] flex-1">
                    <FieldLabel htmlFor="stack-name">{t("stacks.name")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="stack-name"
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                      autoComplete="off"
                      spellCheck="false"
                      required
                      maxLength={63}
                      placeholder="my-app"
                    />
                    {errors.name ? (
                      <FieldError>{errors.name}</FieldError>
                    ) : (
                      <FieldDescription className="font-mono text-xs">
                        {root}/{name.trim() || "…"}
                      </FieldDescription>
                    )}
                  </Field>
                  {runtimes.length > 1 && (
                    <Field data-invalid={!!errors.runtime || undefined} className="w-auto">
                      <FieldLabel>{t("containers.col.runtime")}</FieldLabel>
                      <RuntimePicker
                        value={runtime}
                        onValueChange={setRuntime}
                        runtimes={runtimes}
                      />
                      {errors.runtime && <FieldError>{errors.runtime}</FieldError>}
                    </Field>
                  )}
                </div>
                <Alert>
                  <GitBranch />
                  <AlertDescription>{t("stacks.gitInDeploy")}</AlertDescription>
                  <AlertAction>
                    <LinkButton to="/deploy" variant="outline">
                      {t("stacks.openDeploy")}
                    </LinkButton>
                  </AlertAction>
                </Alert>
                <Field data-invalid={!!errors.compose || undefined}>
                  <FieldLabel>compose.yml</FieldLabel>
                  <div className="bg-card h-[340px] overflow-hidden rounded-md border">
                    <CodeEditor
                      value={compose}
                      onValueChange={setCompose}
                      language="yaml"
                      label="compose.yml"
                    />
                  </div>
                  {errors.compose && <FieldError>{errors.compose}</FieldError>}
                </Field>
                <Field data-invalid={!!errors.env || undefined}>
                  <FieldLabel>.env</FieldLabel>
                  <div className="bg-card h-[120px] overflow-hidden rounded-md border">
                    <CodeEditor
                      value={env}
                      onValueChange={setEnv}
                      language="env"
                      placeholder="KEY=value"
                      label=".env"
                    />
                  </div>
                  {errors.env ? (
                    <FieldError>{errors.env}</FieldError>
                  ) : (
                    <FieldDescription>
                      {t("stacks.envHint", {
                        ph: "${VAR}",
                      })}
                    </FieldDescription>
                  )}
                </Field>
                <Label className="flex items-center gap-2 text-sm font-normal">
                  <Switch checked={deploy} onCheckedChange={setDeploy} />
                  {t("stacks.deployNow")}
                </Label>
              </FieldGroup>
              {message && <ErrorAlert className="mt-4">{message}</ErrorAlert>}
            </form>
          )}
        </SheetBody>
        <SheetFooter>
          <span className="text-muted-foreground mr-auto flex items-center gap-1.5 font-mono text-xs">
            <SquareTerminal className="size-3.5" />
            POST /api/v1/stacks
          </span>
          {jobId ? (
            <Button variant="outline" onClick={() => finish()}>
              {t("common.close")}
            </Button>
          ) : (
            <>
              <Button
                variant="outline"
                onClick={() => {
                  onOpenChange?.(false);
                }}
              >
                {t("common.cancel")}
              </Button>
              <Button type="submit" form="stack-create" disabled={busy || !name.trim()}>
                {busy && <Spinner />}
                {deploy ? t("stacks.createDeploy") : t("stacks.create")}
              </Button>
            </>
          )}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
