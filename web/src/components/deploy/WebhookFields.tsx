import { useTranslation } from "react-i18next";
import { useImperativeHandle, useState, type ReactNode, type Ref } from "react";
import { Copy, Eye, EyeOff, RefreshCw } from "lucide-react";
import ConfirmDialog from "@/components/ConfirmDialog";
import { CodeBlock, CodeBlockActions, CodeBlockContent } from "@/components/kit/code-block";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { Spinner } from "@/components/kit/spinner";
import { copyText, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { shellQuote } from "@/lib/shell";

type Props = {
  url: string;
  setup: string;
  ciHint: string;
  load: () => Promise<string>;
  rotate: () => Promise<string>;
  note?: ReactNode;
  ref?: Ref<WebhookFieldsHandle | null>;
};
type WebhookFieldsHandle = { reveal: (s: string) => void };
export default function WebhookFields({ url, setup, ciHint, load, rotate, note, ref }: Props) {
  const { t } = useTranslation();
  const [secret, setSecret] = useState("");
  const [shown, setShown] = useState(false);
  const [loading, setLoading] = useState(false);
  async function loadSecret(): Promise<string | null> {
    setLoading(true);
    try {
      const s = await withSudo(load);
      setSecret(s);
      return s;
    } catch (err) {
      notifyError(err);
      return null;
    } finally {
      setLoading(false);
    }
  }
  async function toggle() {
    if (shown) {
      setShown(false);
      return;
    }
    if (secret || (await loadSecret()) !== null) setShown(true);
  }
  async function copySecret() {
    const s = secret || (await loadSecret());
    if (s) await copyText(s);
  }
  const curlFor = (s: string) =>
    `curl -fsS -X POST -H ${shellQuote(`X-Ingrest-Token: ${s}`)} ${shellQuote(url)}`;
  const curl = curlFor(shown ? secret : "whsec_…");
  async function copyCurl() {
    const s = secret || (await loadSecret());
    if (s) await copyText(curlFor(s));
  }
  const [rotateOpen, setRotateOpen] = useState(false);
  const [rotating, setRotating] = useState(false);
  async function doRotate() {
    setRotating(true);
    try {
      setSecret(await withSudo(rotate));
      setShown(true);
      setRotateOpen(false);
      notifySuccess(t("deploy.hook.rotated"));
    } catch (err) {
      notifyError(err);
    } finally {
      setRotating(false);
    }
  }
  useImperativeHandle(ref, () => ({
    reveal(s: string) {
      setSecret(s);
      setShown(true);
    },
  }));
  return (
    <>
      <Field>
        <FieldLabel>Payload URL</FieldLabel>
        <InputGroup>
          <InputGroupInput value={url} readOnly className="font-mono text-xs" />
          <InputGroupAddon align="inline-end">
            <InputGroupButton
              size="icon-xs"
              aria-label={t("common.copy")}
              onClick={() => {
                copyText(url);
              }}
            >
              <Copy />
            </InputGroupButton>
          </InputGroupAddon>
        </InputGroup>
        <FieldDescription>{setup}</FieldDescription>
        {note}
      </Field>
      <Field>
        <FieldLabel>{t("deploy.hook.secret")}</FieldLabel>
        <div className="flex gap-2">
          <InputGroup className="flex-1">
            <InputGroupInput
              value={shown ? secret : "whsec_••••••••••••••••••••••••"}
              readOnly
              className="font-mono text-xs"
            />
            <InputGroupAddon align="inline-end">
              <InputGroupButton
                size="icon-xs"
                aria-label={shown ? t("deploy.hook.hide") : t("deploy.hook.show")}
                disabled={loading}
                onClick={toggle}
              >
                {loading ? <Spinner swap /> : shown ? <EyeOff /> : <Eye />}
              </InputGroupButton>
              <InputGroupButton
                size="icon-xs"
                aria-label={t("common.copy")}
                disabled={loading}
                onClick={copySecret}
              >
                <Copy />
              </InputGroupButton>
            </InputGroupAddon>
          </InputGroup>
          <Button
            variant="outline"
            onClick={() => {
              setRotateOpen(true);
            }}
          >
            <RefreshCw />
            {t("deploy.hook.rotate")}
          </Button>
        </div>
        <FieldDescription>{t("deploy.hook.secretHint")}</FieldDescription>
      </Field>
      <Field>
        <FieldLabel>{t("deploy.hook.ci")}</FieldLabel>
        <CodeBlock size="sm">
          <CodeBlockActions>
            <Button
              variant="ghost"
              size="icon-xs"
              aria-label={t("common.copy")}
              disabled={loading}
              onClick={copyCurl}
            >
              <Copy />
            </Button>
          </CodeBlockActions>
          <CodeBlockContent wrap className="pr-10 break-all">
            {curl}
          </CodeBlockContent>
        </CodeBlock>
        <FieldDescription>{ciHint}</FieldDescription>
      </Field>
      <ConfirmDialog
        open={rotateOpen}
        onOpenChange={setRotateOpen}
        title={t("deploy.hook.rotateTitle")}
        message={t("deploy.hook.rotateHint")}
        action={t("deploy.hook.rotate")}
        busy={rotating}
        onConfirm={doRotate}
      />
    </>
  );
}
