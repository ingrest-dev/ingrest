import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { loginRecovery, loginTotp, type StepOutBody } from "@/api/gen";
import OtpInput from "@/components/OtpInput";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Field, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { describeError } from "@/composables/feedback";
import { signedIn } from "@/session";

type Props = {
  step: StepOutBody;
  onDone?: () => void;
  onRestart?: () => void;
};
export default function SecondFactor({ step, onDone, onRestart }: Props) {
  const { t } = useTranslation();
  const [code, setCode] = useState("");
  const [recovery, setRecovery] = useState("");
  const [useRecovery, setUseRecovery] = useState(false);
  const [remember, setRemember] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [finished, setFinished] = useState(false);
  async function run(
    fn: () => Promise<{
      csrf_token: string;
    }>,
  ) {
    setBusy(true);
    setError("");
    try {
      const res = await fn();
      setFinished(true);
      await signedIn(res.csrf_token);
      onDone?.();
    } catch (err) {
      setError(describeError(err));
      setCode("");
      if (err instanceof Error && "code" in err && err.code === "invalid_challenge") onRestart?.();
    } finally {
      setBusy(false);
    }
  }
  function submitTotp(value = code) {
    if (value.length !== 6 || busy || finished) return;
    void run(
      async () =>
        (
          await loginTotp({
            body: {
              challenge: step.challenge,
              code: value,
              remember: remember,
            },
          })
        ).data,
    );
  }
  function submitRecovery() {
    if (!recovery || busy || finished) return;
    void run(
      async () =>
        (
          await loginRecovery({
            body: {
              challenge: step.challenge,
              code: recovery,
            },
          })
        ).data,
    );
  }
  function toggleRecovery() {
    setUseRecovery(!useRecovery);
    setError("");
  }
  return (
    <div className="flex flex-col gap-4">
      {useRecovery ? (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            submitRecovery();
          }}
          className="flex flex-col gap-4"
        >
          <Field>
            <FieldLabel htmlFor="recovery">{t("auth.recoveryCode")}</FieldLabel>
            <Input
              id="recovery"
              value={recovery}
              onChange={(e) => setRecovery(e.target.value)}
              autoComplete="off"
              autoFocus
              className="text-center font-mono"
            />
          </Field>
          {error && <ErrorAlert>{error}</ErrorAlert>}
          <Button type="submit" size="lg" disabled={busy || !recovery}>
            {busy && <Spinner />}
            {t("auth.verify")}
          </Button>
        </form>
      ) : (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            submitTotp();
          }}
          className="flex flex-col gap-4"
        >
          <OtpInput
            value={code}
            onValueChange={setCode}
            onComplete={(v) => submitTotp(v)}
            className="self-center"
          />
          <label className="flex cursor-pointer items-center gap-2 self-center text-xs">
            <Checkbox checked={remember} onCheckedChange={(v) => setRemember(v === true)} />
            {t("auth.rememberDevice")}
          </label>
          {error && <ErrorAlert>{error}</ErrorAlert>}
          <Button type="submit" size="lg" disabled={busy || code.length !== 6}>
            {busy && <Spinner />}
            {t("auth.verify")}
          </Button>
        </form>
      )}
      <div className="flex flex-wrap justify-between gap-2 text-xs">
        <TextButton
          muted
          onClick={() => {
            onRestart?.();
          }}
        >
          {"← "}
          {t("auth.otherAccount")}
        </TextButton>
        <TextButton muted onClick={toggleRecovery} className="underline">
          {useRecovery ? t("auth.useTotp") : t("auth.useRecovery")}
        </TextButton>
      </div>
    </div>
  );
}
