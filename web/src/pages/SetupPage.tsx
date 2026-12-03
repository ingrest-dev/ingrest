import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useEffect, useState } from "react";
import { TriangleAlert } from "lucide-react";
import { loginTotp, setup } from "@/api/gen";
import AuthShell from "@/components/AuthShell";
import PasswordInput from "@/components/PasswordInput";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { describeError } from "@/composables/feedback";
import { signedIn, updateSession } from "@/session";

export default function SetupPage() {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const [token, setToken] = useState(
    () => new URLSearchParams(route.hash.slice(1)).get("setup") ?? "",
  );
  const hash = route.hash;
  const path = route.path;
  useEffect(() => {
    if (hash) history.replaceState(null, "", path);
  }, [hash, path]);
  const [username, setUsername] = useState("admin");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const mismatch = confirm !== "" && confirm !== password;
  async function submit() {
    if (mismatch) return;
    setBusy(true);
    setError("");
    let challenge: string;
    try {
      const { data } = await setup({
        body: {
          token,
          username,
          password,
        },
      });
      challenge = data.challenge;
    } catch (err) {
      setError(describeError(err));
      setBusy(false);
      return;
    }
    setPassword("");
    setConfirm("");
    try {
      const { data: sess } = await loginTotp({ body: { challenge, code: "-" } });
      await signedIn(sess.csrf_token);
      void router.replace("/");
    } catch {
      updateSession({ setupRequired: false });
      void router.replace("/login");
    } finally {
      setBusy(false);
    }
  }
  return (
    <AuthShell title={t("auth.setupTitle")} description={t("auth.setupHint")}>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        <FieldGroup className="gap-3.5">
          {!token && (
            <>
              <Alert variant="warning">
                <TriangleAlert />
                <AlertDescription>{t("auth.setupMissing")}</AlertDescription>
              </Alert>
              <Field>
                <FieldLabel htmlFor="token">{t("auth.setupToken")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="token"
                  value={token}
                  onChange={(e) => setToken(e.target.value)}
                  autoComplete="off"
                  required
                />
              </Field>
            </>
          )}
          <Field>
            <FieldLabel htmlFor="username">{t("auth.username")}</FieldLabel>
            <Input
              id="username"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              autoComplete="username"
              required
              minLength={3}
              maxLength={64}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="password">{t("auth.password")}</FieldLabel>
            <PasswordInput
              id="password"
              value={password}
              onValueChange={setPassword}
              autoComplete="new-password"
              required
              minLength={12}
              maxLength={256}
            />
            <FieldDescription>{t("auth.passwordHint")}</FieldDescription>
          </Field>
          <Field data-invalid={mismatch || undefined}>
            <FieldLabel htmlFor="confirm">{t("auth.passwordConfirm")}</FieldLabel>
            <PasswordInput
              id="confirm"
              value={confirm}
              onValueChange={setConfirm}
              autoComplete="new-password"
              required
              invalid={mismatch}
            />
            {mismatch && <FieldError>{t("auth.passwordMismatch")}</FieldError>}
          </Field>
          {error && <ErrorAlert>{error}</ErrorAlert>}
          <Button type="submit" size="lg" disabled={busy || mismatch}>
            {busy && <Spinner />}
            {t("common.continue")}
          </Button>
        </FieldGroup>
      </form>
    </AuthShell>
  );
}
