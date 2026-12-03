import { useTranslation } from "react-i18next";
import { useState } from "react";
import { TriangleAlert } from "lucide-react";
import {
  createNodeJoinCode,
  updateNodeEndpoint,
  type NodeEndpointStatus,
  type NodeJoinCode,
  type NodeItem,
} from "@/api/gen";
import JoinCodeView from "@/components/nodes/JoinCodeView";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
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
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { TextButton } from "@/components/kit/text-button";
import { describeError, notifyError } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

type Props = {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  node?: NodeItem;
  endpoint?: NodeEndpointStatus;
  endpointError?: unknown;
  onEndpoint?: (status: NodeEndpointStatus) => void;
  onSettings?: () => void;
};

export default function AddNodeSheet({
  open = false,
  onOpenChange,
  node,
  endpoint,
  endpointError,
  onEndpoint,
  onSettings,
}: Props) {
  const { t } = useTranslation();
  const [name, setName] = useState("");
  const [code, setCode] = useState<NodeJoinCode>();
  const { busy, errors, message, run, clear } = useSubmit({ known: ["name"] });
  const [starting, setStarting] = useState(false);
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setName("");
      setCode(undefined);
      clear();
    }
  }
  const ready = !!endpoint?.enabled && endpoint.listening && !!endpoint.address;
  async function turnOn() {
    if (!endpoint) return;
    setStarting(true);
    try {
      const { data } = await withSudo(() =>
        updateNodeEndpoint({
          body: { enabled: true, port: endpoint.port, host: endpoint.host },
        }),
      );
      onEndpoint?.(data);
    } catch (err) {
      if (isSudoCanceled(err)) return;
      notifyError(err);
    } finally {
      setStarting(false);
    }
  }
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() =>
        createNodeJoinCode({
          body: node ? { node_id: node.id } : { name: name.trim() },
        }),
      );
      setCode(data);
    });
  }
  function close() {
    onOpenChange?.(false);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        {code ? (
          <JoinCodeView code={code} nodeId={node?.id} onDone={close} />
        ) : (
          <>
            <SheetHeader>
              <SheetTitle>
                {node ? t("nodes.reconnect.title", { name: node.name }) : t("nodes.add.title")}
              </SheetTitle>
              <SheetDescription>
                {node ? t("nodes.reconnect.hint") : t("nodes.add.hint")}
              </SheetDescription>
            </SheetHeader>
            <SheetBody className="gap-4 p-5">
              {endpointError ? (
                <ErrorAlert>{describeError(endpointError)}</ErrorAlert>
              ) : endpoint && !endpoint.enabled ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("nodes.add.endpointOff")}</AlertDescription>
                  <AlertAction>
                    <Button type="button" variant="outline" disabled={starting} onClick={turnOn}>
                      {starting ? <Spinner /> : null}
                      {t("nodes.add.turnOn")}
                    </Button>
                  </AlertAction>
                </Alert>
              ) : endpoint && !ready ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription className="break-words">
                    {endpoint.error || !endpoint.address
                      ? t("nodes.add.endpointBroken", {
                          error: endpoint.error || t("nodes.add.noHost"),
                        })
                      : t("nodes.endpoint.notListening")}
                  </AlertDescription>
                  {onSettings ? (
                    <AlertAction>
                      <Button type="button" variant="outline" onClick={onSettings}>
                        {t("nodes.endpoint.open")}
                      </Button>
                    </AlertAction>
                  ) : null}
                </Alert>
              ) : null}
              <form
                id="add-node"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submit();
                }}
                className="flex flex-col gap-4"
              >
                {node ? null : (
                  <Field data-invalid={!!errors.name || undefined}>
                    <FieldLabel htmlFor="node-name">{t("nodes.add.name")}</FieldLabel>
                    <Input
                      id="node-name"
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                      maxLength={64}
                      placeholder="edge-01"
                      autoComplete="off"
                    />
                    <FieldDescription>{t("nodes.add.nameHint")}</FieldDescription>
                    {errors.name ? <FieldError>{errors.name}</FieldError> : null}
                  </Field>
                )}
                {ready ? (
                  <p className="text-muted-foreground text-sm text-pretty">
                    {t("nodes.add.dials")}{" "}
                    <span className="text-foreground font-mono break-all">{endpoint.address}</span>
                    {onSettings ? (
                      <>
                        {" · "}
                        <TextButton muted onClick={onSettings}>
                          {t("nodes.add.change")}
                        </TextButton>
                      </>
                    ) : null}
                  </p>
                ) : null}
                {message ? <ErrorAlert>{message}</ErrorAlert> : null}
              </form>
            </SheetBody>
            <SheetFooter>
              <Button type="button" variant="outline" disabled={busy} onClick={close}>
                {t("common.cancel")}
              </Button>
              <Button
                type="submit"
                form="add-node"
                disabled={busy || !ready || (!node && !name.trim())}
              >
                {busy ? <Spinner /> : null}
                {t("nodes.add.submit")}
              </Button>
            </SheetFooter>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}
