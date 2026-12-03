import { useTranslation } from "react-i18next";
import { useEffect, useRef, useState } from "react";
import { ArrowUpRight, CircleAlert, CircleCheck, Copy, ExternalLink, Info } from "lucide-react";
import {
  answerBackupStorageConnect,
  cancelBackupStorageConnect,
  startBackupStorageConnect,
  type BackupStorage,
  type BackupStorageConnectStep,
  type BackupStorageInput,
  type BackupStorageProvider,
} from "@/api/gen";
import PasswordInput from "@/components/PasswordInput";
import { Alert, AlertDescription } from "@/components/kit/alert";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { copyText, describeError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { tx } from "@/i18n";

export type Connection = { session: string; key: string };

type Props = {
  provider: BackupStorageProvider;
  storage: BackupStorage | null;
  body: () => BackupStorageInput;
  accountKey: string;
  connection: Connection | null;
  needed: boolean;
  error?: string;
  onConnected: (c: Connection | null) => void;
};

function CopyBox({ value }: { value: string }) {
  const { t } = useTranslation();
  return (
    <div className="bg-muted relative rounded-md border p-2.5 pr-10 font-mono text-xs break-all">
      {value}
      <Button
        variant="ghost"
        size="icon"
        type="button"
        aria-label={t("common.copy")}
        onClick={() => {
          void copyText(value);
        }}
        className="absolute top-1 right-1"
      >
        <Copy />
      </Button>
    </div>
  );
}

function drop(session: string) {
  void cancelBackupStorageConnect({ path: { session } }).catch(() => {});
}

function providerHowto(p: BackupStorageProvider) {
  return tx(`backups.providers.howto.${p.id}`, { defaultValue: "" });
}

export default function ConnectStep({
  provider,
  storage,
  body,
  accountKey,
  connection,
  needed,
  error,
  onConnected,
}: Props) {
  const { t } = useTranslation();
  const [step, setStep] = useState<BackupStorageConnectStep | null>(null);
  const [answer, setAnswer] = useState("");
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState("");
  const [startedFor, setStartedFor] = useState("");
  const open = useRef("");
  function release() {
    if (open.current) drop(open.current);
    open.current = "";
  }
  useEffect(
    () => () => {
      if (open.current) drop(open.current);
    },
    [],
  );
  const current = connection && connection.key === accountKey ? connection : null;
  const q = step?.question;
  const id = "bs-connect-answer";

  async function run(key: string, call: () => Promise<{ data: BackupStorageConnectStep }>) {
    setBusy(true);
    setFailure("");
    try {
      const { data } = await withSudo(call);
      if (data.done) {
        open.current = "";
        setStep(null);
        setAnswer("");
        onConnected({ session: data.session, key });
      } else {
        open.current = data.session;
        setStep(data);
        setAnswer(data.question?.default ?? "");
      }
    } catch (err) {
      release();
      setStep(null);
      setFailure(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  function start() {
    onConnected(null);
    setStartedFor(accountKey);
    void run(accountKey, () =>
      startBackupStorageConnect({
        body: { ...body(), storage: storage?.id },
      }),
    );
  }
  function next() {
    if (!step) return;
    void run(startedFor, () =>
      answerBackupStorageConnect({
        path: { session: step.session },
        body: { answer },
      }),
    );
  }
  function cancel() {
    release();
    setStep(null);
    setAnswer("");
    setFailure("");
  }

  const auth = storage?.auth;
  let status: string = t("backups.storage.connect.none");
  if (current) status = t("backups.storage.connect.done");
  else if (storage && needed) status = t("backups.storage.connect.changed");
  else if (storage && !auth?.reconnect) status = t("backups.storage.connect.stored");

  let control = null;
  if (q) {
    if (q.choices?.length && (q.exclusive || q.type === "bool"))
      control = (
        <Select value={answer} onValueChange={(v) => setAnswer(String(v ?? ""))}>
          <SelectTrigger id={id} className="w-full">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {q.choices.map((c) => (
              <SelectItem
                key={c.value}
                value={c.value}
                hint={c.help !== c.value ? c.help : undefined}
              >
                {c.value}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      );
    else if (q.password)
      control = (
        <PasswordInput id={id} value={answer} onValueChange={setAnswer} autoComplete="off" />
      );
    else if (q.callback)
      control = (
        <Input
          id={id}
          className="font-mono"
          value={answer}
          onChange={(e) => setAnswer(e.target.value)}
          autoComplete="off"
          spellCheck={false}
          placeholder="http://127.0.0.1:53682/?code=…"
        />
      );
    else if (q.command)
      control = (
        <Textarea
          id={id}
          className="font-mono"
          rows={3}
          value={answer}
          onChange={(e) => setAnswer(e.target.value)}
          placeholder='{"access_token": …}'
        />
      );
    else
      control = (
        <Input
          id={id}
          className="font-mono"
          value={answer}
          onChange={(e) => setAnswer(e.target.value)}
          autoComplete="off"
        />
      );
  }

  return (
    <div className="flex flex-col gap-4 border-t pt-4" data-slot="storage-connect">
      <div className="flex flex-col gap-1">
        <span className="text-sm font-semibold">{t("backups.storage.connect.title")}</span>
        <span className="text-muted-foreground flex items-center gap-1.5 text-sm">
          {current ? <CircleCheck className="text-success size-4" /> : null}
          {status}
        </span>
      </div>
      {auth && !current ? (
        <Alert variant="warning">
          <CircleAlert />
          <AlertDescription className="break-words">
            {t(
              auth.reconnect ? "backups.storage.connect.reconnect" : "backups.storage.connect.auth",
              {
                error: auth.error,
              },
            )}
          </AlertDescription>
        </Alert>
      ) : null}
      {!step && providerHowto(provider) ? (
        <p className="text-muted-foreground text-sm">{providerHowto(provider)}</p>
      ) : null}
      {!step && provider.redirect_uri && provider.redirect_uri !== "rclone" ? (
        <div className="flex flex-col gap-1.5">
          <span className="text-sm font-medium">{t("backups.storage.connect.redirect")}</span>
          <CopyBox value={provider.redirect_uri} />
        </div>
      ) : null}
      {q ? (
        <>
          {step?.notice ? (
            <Alert>
              <Info />
              <AlertDescription className="break-words">{step.notice}</AlertDescription>
            </Alert>
          ) : null}
          {q.callback && q.link ? (
            <div className="flex flex-col gap-2">
              <p className="text-muted-foreground text-sm">
                {t("backups.storage.connect.callback")}
              </p>
              <div>
                <Button
                  variant="outline"
                  render={<a href={q.link} target="_blank" rel="noopener noreferrer" />}
                  nativeButton={false}
                >
                  <ArrowUpRight />
                  {t("backups.storage.connect.link")}
                </Button>
              </div>
              <CopyBox value={q.link} />
              <p className="text-muted-foreground text-sm">
                {t("backups.storage.connect.callbackPaste")}
              </p>
            </div>
          ) : q.command ? (
            <div className="flex flex-col gap-1.5">
              <p className="text-muted-foreground text-sm">
                {t("backups.storage.connect.command")}
              </p>
              <CopyBox value={q.command} />
              <p className="text-muted-foreground text-sm">
                {t("backups.storage.connect.commandSecret")}
              </p>
            </div>
          ) : (
            <p className="text-muted-foreground text-sm break-words whitespace-pre-wrap">
              {q.help}
            </p>
          )}
          {q.link && !q.callback ? (
            <a
              href={q.link}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1 text-sm"
            >
              {t("backups.storage.connect.link")}
              <ExternalLink className="size-3" />
            </a>
          ) : null}
          <Field data-invalid={!!step?.error || undefined}>
            <FieldLabel htmlFor={id}>
              {q.callback
                ? t("backups.storage.connect.callbackField")
                : q.command
                  ? t("backups.storage.connect.result")
                  : t("backups.storage.connect.answer")}
            </FieldLabel>
            {control}
            {step?.error ? <FieldError>{step.error}</FieldError> : null}
          </Field>
          <div className="flex gap-2">
            <Button type="button" disabled={busy || (q.required && !answer)} onClick={next}>
              {busy ? <Spinner /> : null}
              {t("backups.storage.connect.next")}
            </Button>
            <Button type="button" variant="ghost" disabled={busy} onClick={cancel}>
              {t("common.cancel")}
            </Button>
          </div>
        </>
      ) : (
        <div>
          <Button type="button" variant="outline" disabled={busy} onClick={start}>
            {busy ? <Spinner /> : null}
            {storage || current
              ? t("backups.storage.connect.again")
              : t("backups.storage.connect.start")}
          </Button>
        </div>
      )}
      {failure || error ? (
        <FieldError className="break-words">{failure || error}</FieldError>
      ) : null}
    </div>
  );
}
