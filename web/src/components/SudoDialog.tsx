import { useTranslation } from "react-i18next";
import { useState } from "react";
import { CircleAlert, Fingerprint } from "lucide-react";
import { beginPasskeySudo, finishPasskeySudo, sudoPassword, sudoTotp } from "@/api/gen";
import { ApiError } from "@/api/http";
import OtpInput from "@/components/OtpInput";
import PasswordInput from "@/components/PasswordInput";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { describeError } from "@/composables/feedback";
import { passkeyAssertion } from "@/composables/passkey";
import { duration } from "@/components/settings/ua";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { useStore } from "@/lib/store";
import { refreshSession, updateSession, useSession } from "@/session";

export default function SudoDialog() {
  const { t } = useTranslation();
  const session = useSession();
  const open = useStore(sudoOpen);
  const [code, setCode] = useState("");
  const [password, setPassword] = useState("");
  const mode = session.passkeyRequired
    ? session.passkeysEnabled
      ? "passkey"
      : session.totpEnabled
        ? "totp"
        : "elsewhere"
    : session.totpEnabled
      ? "totp"
      : "password";
  const byPassword = mode === "password";
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [seenOpen, setSeenOpen] = useState(open);
  if (seenOpen !== open) {
    setSeenOpen(open);
    if (open) {
      setCode("");
      setPassword("");
      setError("");
    }
  }
  async function submitPassword() {
    if (!password || busy || !sudoOpen.get()) return;
    setBusy(true);
    setError("");
    try {
      const { data } = await sudoPassword({ body: { password } });
      updateSession({ sudoUntil: Date.parse(data.sudo_until) });
      sudoDone(true);
    } catch (err) {
      setError(describeError(err));
      setPassword("");
      if (
        err instanceof ApiError &&
        (err.code === "passkey_required" || err.code === "totp_enabled")
      )
        await refreshSession().catch(() => undefined);
    } finally {
      setBusy(false);
    }
  }
  async function submit(value = code) {
    if (value.length !== 6 || busy || !sudoOpen.get()) return;
    setBusy(true);
    setError("");
    try {
      const { data } = await sudoTotp({
        body: {
          code: value,
        },
      });
      updateSession({ sudoUntil: Date.parse(data.sudo_until) });
      sudoDone(true);
    } catch (err) {
      setError(describeError(err));
      setCode("");
    } finally {
      setBusy(false);
    }
  }
  async function withPasskey() {
    if (busy || !sudoOpen.get()) return;
    setBusy(true);
    setError("");
    try {
      const { data: begin } = await beginPasskeySudo();
      const credential = await passkeyAssertion(begin.options);
      const { data } = await finishPasskeySudo({
        body: {
          challenge: begin.challenge,
          credential,
        },
      });
      updateSession({ sudoUntil: Date.parse(data.sudo_until) });
      sudoDone(true);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  function onOpenChange(open: boolean) {
    if (!open) sudoDone(false);
  }
  const lasts = { d: duration(session.sudoTimeout) };
  const hint = {
    password: t("sudo.passwordHint", lasts),
    totp: t("sudo.hint", lasts),
    passkey: session.totpEnabled
      ? t("sudo.passkeyOrCodeHint", lasts)
      : t("sudo.passkeyHint", lasts),
    elsewhere: t("sudo.hint", lasts),
  }[mode];
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent data-confirm="" top className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>{t("sudo.title")}</DialogTitle>
          <DialogDescription>{hint}</DialogDescription>
        </DialogHeader>
        <form
          id="sudo-form"
          onSubmit={(e) => {
            e.preventDefault();
            if (mode === "password") void submitPassword();
            else if (mode === "totp" || code.length === 6) void submit();
            else if (mode === "passkey") void withPasskey();
          }}
          className="flex flex-col items-center gap-4"
        >
          {mode === "password" && (
            <div className="w-full">
              <PasswordInput
                aria-label={t("auth.password")}
                value={password}
                onValueChange={setPassword}
                autoComplete="current-password"
              />
            </div>
          )}
          {(mode === "totp" || (mode === "passkey" && session.totpEnabled)) && (
            <OtpInput value={code} onValueChange={setCode} onComplete={(v) => void submit(v)} />
          )}
          {mode === "elsewhere" && (
            <Alert variant="warning">
              <CircleAlert />
              <AlertDescription>
                {t("sudo.passkeyElsewhere", { domain: session.passkeyDomain })}
              </AlertDescription>
            </Alert>
          )}
          {error && <ErrorAlert>{error}</ErrorAlert>}
        </form>
        <DialogFooter>
          <Button
            type="button"
            variant="outline"
            onClick={() => {
              onOpenChange(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          {mode === "passkey" ? (
            <Button type="submit" form="sudo-form" disabled={busy}>
              {code.length === 6 ? (
                t("common.confirm")
              ) : (
                <>
                  <Fingerprint />
                  {t("sudo.passkey")}
                </>
              )}
            </Button>
          ) : (
            mode !== "elsewhere" && (
              <Button
                type="submit"
                form="sudo-form"
                disabled={busy || (byPassword ? !password : code.length !== 6)}
              >
                {t("common.confirm")}
              </Button>
            )
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
