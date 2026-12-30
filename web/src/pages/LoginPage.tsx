import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { CircleAlert, Fingerprint, History } from "lucide-react";
import {
  beginPasskeyLogin,
  finishPasskeyLogin,
  login,
  loginTotp,
  type StepOutBody,
} from "@/api/gen";
import { ApiError } from "@/api/http";
import AuthShell from "@/components/AuthShell";
import CodeView from "@/components/CodeView";
import PasswordInput from "@/components/PasswordInput";
import SecondFactor from "@/components/SecondFactor";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldGroup, FieldLabel, FieldSeparator } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { describeError } from "@/composables/feedback";
import { loginTarget } from "@/composables/navigation";
import { clearPanelRestore, panelRestoreMark } from "@/composables/panelRestore";
import { passkeyAssertion } from "@/composables/passkey";
import { signedIn, useSession } from "@/session";

export default function LoginPage() {
  const { t } = useTranslation();
  const session = useSession();
  const route = useRoute();
  const router = useRouter();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [step, setStep] = useState<StepOutBody | null>(null);
  const [forgot, setForgot] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState<"" | "password" | "passkey">("");
  const [restored] = useState(() => panelRestoreMark());
  const title = (() => {
    if (forgot) return t("auth.forgotTitle");
    if (!step) return t("auth.signInTitle");
    if (step.next === "passkey") return t("auth.passkeyStepTitle");
    return t("auth.totpTitle");
  })();
  const description = (() => {
    if (forgot) return t("auth.forgotHint");
    if (!step) return session.passkeysEnabled ? t("auth.signInHintPasskey") : t("auth.signInHint");
    if (step.next === "passkey") return t("auth.passkeyStepHint");
    return t("auth.totpHint");
  })();
  function done() {
    clearPanelRestore();
    const target = loginTarget(route.query.next);
    void router.replace(restored && target === "/" ? "/backups" : target);
  }
  async function submit() {
    setBusy("password");
    setError("");
    try {
      const { data } = await login({
        body: {
          username,
          password,
        },
      });
      setPassword("");
      if (data.next === "none") {
        const { data: sess } = await loginTotp({
          body: {
            challenge: data.challenge,
            code: "-",
          },
        });
        await signedIn(sess.csrf_token);
        done();
        return;
      }
      setStep(data);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  async function withPasskey() {
    setBusy("passkey");
    setError("");
    try {
      const { data: begin } = await beginPasskeyLogin();
      const credential = await passkeyAssertion(begin.options);
      const { data } = await finishPasskeyLogin({
        body: {
          challenge: begin.challenge,
          credential,
        },
      });
      await signedIn(data.csrf_token);
      done();
    } catch (err) {
      setError(
        err instanceof ApiError && err.code === "invalid_credentials"
          ? t("auth.passkeyRejected")
          : describeError(err),
      );
    } finally {
      setBusy("");
    }
  }
  function restart() {
    setStep(null);
    setError("");
  }
  return (
    <AuthShell title={title} description={description}>
      {forgot ? (
        <div className="flex flex-col gap-4">
          <CodeView
            text={"sudo ingrest reset-password\nsudo ingrest reset-2fa"}
            language="bash"
            lineNumbers={false}
            maxHeight="none"
          />
          <p className="text-muted-foreground text-sm">{t("auth.forgotNote")}</p>
          <Button
            variant="outline"
            onClick={() => {
              setForgot(false);
            }}
          >
            {t("auth.backToSignIn")}
          </Button>
        </div>
      ) : step?.next === "passkey" ? (
        <div className="flex flex-col gap-4">
          {session.passkeysEnabled ? (
            <Button type="button" size="lg" disabled={!!busy} onClick={() => void withPasskey()}>
              {busy === "passkey" ? <Spinner swap /> : <Fingerprint />}
              {t("auth.passkey")}
            </Button>
          ) : (
            <Alert variant="warning">
              <CircleAlert />
              <AlertDescription>
                {t("auth.passkeyElsewhere", { domain: session.passkeyDomain })}
              </AlertDescription>
            </Alert>
          )}
          {error && <ErrorAlert>{error}</ErrorAlert>}
          <p className="text-muted-foreground text-sm">{t("auth.passkeyLost")}</p>
          <TextButton muted onClick={restart} className="self-start text-xs">
            {"← "}
            {t("auth.otherAccount")}
          </TextButton>
        </div>
      ) : step ? (
        <SecondFactor step={step} onDone={done} onRestart={restart} />
      ) : (
        <>
          {restored && (
            <Alert>
              <History />
              <AlertDescription>
                {restored.account
                  ? t("backups.panelRestore.login", { account: restored.account })
                  : t("backups.panelRestore.loginNoAccount")}
              </AlertDescription>
            </Alert>
          )}
          {session.passkeysEnabled && (
            <>
              <Button
                type="button"
                variant="outline"
                size="lg"
                disabled={!!busy}
                onClick={() => void withPasskey()}
              >
                {busy === "passkey" ? <Spinner swap /> : <Fingerprint />}
                {t("auth.passkey")}
              </Button>
              <FieldSeparator>{t("auth.or")}</FieldSeparator>
            </>
          )}
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <FieldGroup className="gap-3.5">
              <Field>
                <FieldLabel htmlFor="username">{t("auth.username")}</FieldLabel>
                <Input
                  id="username"
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                  autoComplete="username"
                  autoFocus
                  required
                  aria-invalid={!!error || undefined}
                />
              </Field>
              <Field>
                <div className="flex items-baseline justify-between text-sm">
                  <FieldLabel htmlFor="password">{t("auth.password")}</FieldLabel>
                  <TextButton
                    muted
                    type="button"
                    onClick={() => {
                      setForgot(true);
                    }}
                  >
                    {t("auth.forgot")}
                  </TextButton>
                </div>
                <PasswordInput
                  id="password"
                  value={password}
                  onValueChange={setPassword}
                  autoComplete="current-password"
                  required
                  invalid={!!error}
                />
              </Field>
              {error && <ErrorAlert>{error}</ErrorAlert>}
              <Button type="submit" size="lg" disabled={!!busy}>
                {busy === "password" && <Spinner />}
                {t("auth.signIn")}
              </Button>
            </FieldGroup>
          </form>
        </>
      )}
    </AuthShell>
  );
}
