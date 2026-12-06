import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useImmer } from "use-immer";
import { Link2, Unplug } from "lucide-react";
import {
  joinController,
  revokeAgentController,
  type AgentStatus,
  type ControllerItem,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import StatusDot from "@/components/StatusDot";
import { ErrorAlert } from "@/components/kit/alert";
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
import { Spinner } from "@/components/kit/spinner";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { TextButton } from "@/components/kit/text-button";
import { formatRelative } from "@/composables/datetime";
import { copyText, describeError, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { useViewFocus } from "@/composables/viewFocus";
import SkeletonRows from "@/components/SkeletonRows";

type Props = {
  status?: AgentStatus;
  error?: unknown;
} & { open: boolean; onOpenChange?: (value: boolean) => void; onChanged?: () => void };

function JoinView({ onBack, onJoined }: { onBack: () => void; onJoined: () => void }) {
  const { t } = useTranslation();
  const viewFocus = useViewFocus<HTMLFormElement>();
  const [code, setCode] = useState("");
  const { busy, errors, message, run } = useSubmit({ known: ["code"] });
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() => joinController({ body: { code: code.trim() } }));
      notifySuccess(t("nodes.agent.joined", { name: data.name, address: data.address }));
      onJoined();
    });
  }
  return (
    <>
      <SheetHeader>
        <SheetTitle>{t("nodes.agent.joinTitle")}</SheetTitle>
        <SheetDescription>{t("nodes.agent.joinHint")}</SheetDescription>
      </SheetHeader>
      <SheetBody className="gap-4 p-5">
        <form
          ref={viewFocus}
          id="agent-join"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
          className="flex flex-col gap-4"
        >
          <Field data-invalid={!!errors.code || undefined}>
            <FieldLabel htmlFor="agent-code">{t("nodes.agent.code")}</FieldLabel>
            <Textarea
              id="agent-code"
              value={code}
              onChange={(e) => setCode(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !e.shiftKey) {
                  e.preventDefault();
                  e.currentTarget.form?.requestSubmit();
                }
              }}
              rows={4}
              placeholder="igj_…"
              spellCheck="false"
              className="font-mono break-all"
            />
            <FieldDescription>{t("nodes.agent.codeHint")}</FieldDescription>
            {errors.code ? <FieldError>{errors.code}</FieldError> : null}
          </Field>
          {message ? <ErrorAlert>{message}</ErrorAlert> : null}
        </form>
      </SheetBody>
      <SheetFooter>
        <Button type="button" variant="outline" disabled={busy} onClick={onBack}>
          {t("common.back")}
        </Button>
        <Button type="submit" form="agent-join" disabled={busy || !code.trim()}>
          {busy ? <Spinner /> : null}
          {t("nodes.agent.join")}
        </Button>
      </SheetFooter>
    </>
  );
}

export default function AgentSheet({ status, error, open, onOpenChange, onChanged }: Props) {
  const { t } = useTranslation();
  const [view, setView] = useState<"main" | "join">("main");
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) setView("main");
  }
  const [revoking, updateRevoking] = useImmer({
    open: false,
    busy: false,
    error: "",
    ctl: undefined as ControllerItem | undefined,
  });
  function connection(c: ControllerItem) {
    const at = c.since ? formatRelative(c.since) : "";
    if (c.connected)
      return at ? t("nodes.agent.connectedSince", { at }) : t("nodes.agent.connected");
    if (c.error) return c.error;
    return at ? t("nodes.agent.disconnectedSince", { at }) : t("nodes.agent.connecting");
  }
  function askRevoke(c: ControllerItem) {
    updateRevoking((d) => {
      Object.assign(d, { open: true, busy: false, error: "", ctl: c });
    });
  }
  async function revoke() {
    const c = revoking.ctl;
    if (!c) return;
    updateRevoking((d) => {
      d.busy = true;
      d.error = "";
    });
    try {
      await withSudo(() => revokeAgentController({ path: { id: c.id } }));
      updateRevoking((d) => {
        d.open = false;
      });
      notifySuccess(t("nodes.agent.revoked", { name: c.name }));
      onChanged?.();
    } catch (err) {
      if (isSudoCanceled(err)) return;
      updateRevoking((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateRevoking((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent>
          {view === "join" ? (
            <JoinView
              onBack={() => setView("main")}
              onJoined={() => {
                setView("main");
                onChanged?.();
              }}
            />
          ) : (
            <>
              <SheetHeader>
                <SheetTitle>{t("nodes.agent.title")}</SheetTitle>
                <SheetDescription>{t("nodes.agent.hint")}</SheetDescription>
              </SheetHeader>
              <SheetBody>
                {error ? (
                  <ErrorAlert className="m-5 w-auto">{describeError(error)}</ErrorAlert>
                ) : !status ? (
                  <SkeletonRows className="gap-3 p-5" row="h-9" />
                ) : (
                  <>
                    <SheetSection
                      title={t("nodes.agent.controllers")}
                      className="gap-3"
                      action={
                        <Button variant="outline" onClick={() => setView("join")}>
                          <Link2 />
                          {t("nodes.agent.join")}
                        </Button>
                      }
                    >
                      <div className="rounded-lg border">
                        {!status.controllers.length ? (
                          <EmptyRow>{t("nodes.agent.noControllersHint")}</EmptyRow>
                        ) : null}
                        {status.controllers.map((c) => (
                          <div
                            key={c.id}
                            className="flex items-center gap-3 border-b py-2.5 pr-2.5 pl-4 last:border-b-0"
                          >
                            <StatusDot tone={c.connected ? "ok" : c.error ? "err" : "busy"} />
                            <div className="flex min-w-0 flex-1 flex-col">
                              <span className="truncate text-sm font-medium">{c.name}</span>
                              {c.outdated ? (
                                <span
                                  data-slot="controller-outdated"
                                  className="text-warning-fg text-xs text-pretty"
                                >
                                  {t("nodes.agent.outdated", {
                                    version: c.version || t("nodes.agent.olderRelease"),
                                  })}
                                </span>
                              ) : null}
                              <span
                                title={c.fingerprint}
                                className="text-muted-foreground truncate font-mono text-xs"
                              >
                                {c.address}
                              </span>
                              <span
                                title={c.error}
                                className={
                                  c.connected || !c.error
                                    ? "text-muted-foreground truncate text-xs"
                                    : "text-destructive-fg truncate text-xs"
                                }
                              >
                                {connection(c)}
                              </span>
                            </div>
                            <Tooltip>
                              <TooltipTrigger
                                render={
                                  <Button
                                    variant="ghost"
                                    size="icon-sm"
                                    aria-label={t("nodes.agent.revoke")}
                                    onClick={() => {
                                      askRevoke(c);
                                    }}
                                  />
                                }
                              >
                                <Unplug />
                              </TooltipTrigger>
                              <TooltipContent>{t("nodes.agent.revoke")}</TooltipContent>
                            </Tooltip>
                          </div>
                        ))}
                      </div>
                    </SheetSection>
                    <SheetSection title={t("nodes.agent.identity")}>
                      <dl className="grid grid-cols-[minmax(0,10rem)_1fr] gap-x-4 gap-y-2.5 text-sm">
                        <dt className="text-muted-foreground">{t("nodes.agent.fingerprint")}</dt>
                        <dd className="min-w-0">
                          <TextButton
                            title={`${status.fingerprint} · ${t("common.copy")}`}
                            onClick={() => {
                              void copyText(status.fingerprint);
                            }}
                            className="text-foreground block max-w-full truncate font-mono"
                          >
                            {status.fingerprint}
                          </TextButton>
                        </dd>
                      </dl>
                    </SheetSection>
                  </>
                )}
              </SheetBody>
            </>
          )}
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={revoking.open}
        onOpenChange={(v) =>
          updateRevoking((d) => {
            d.open = v;
          })
        }
        title={t("nodes.agent.revokeTitle", { name: revoking.ctl?.name ?? "" })}
        message={t("nodes.agent.revokeText")}
        action={t("nodes.agent.revoke")}
        busy={revoking.busy}
        error={revoking.error}
        onConfirm={revoke}
      />
    </>
  );
}
