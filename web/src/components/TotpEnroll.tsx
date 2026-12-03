import { useTranslation } from "react-i18next";
import { useState, useEffect } from "react";
import { Copy } from "lucide-react";
import QRCode from "qrcode";
import OtpInput from "@/components/OtpInput";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { copyText } from "@/composables/feedback";
import { TextButton } from "@/components/kit/text-button";

type Props = {
  secret: string;
  uri: string;
  busy?: boolean;
  error?: string;
  hint?: boolean;
  onSubmit?: (code: string) => void;
};
export default function TotpEnroll({ secret, uri, busy, error, hint = true, onSubmit }: Props) {
  const { t } = useTranslation();
  const [code, setCode] = useState("");
  const [qr, setQr] = useState("");
  useEffect(() => {
    let live = true;
    void QRCode.toDataURL(uri, { margin: 2, width: 336 }).then((url) => {
      if (live) setQr(url);
    });
    return () => {
      live = false;
    };
  }, [uri]);
  function submit(value = code) {
    if (value.length === 6) onSubmit?.(value);
  }
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        submit();
      }}
      className="flex flex-col gap-4"
    >
      {hint && <p className="text-muted-foreground">{t("auth.enrollHint")}</p>}
      <div className="flex flex-col items-center gap-3 rounded-lg border p-4">
        {qr && <img src={qr} alt="QR" width="168" height="168" className="rounded-md" />}
        <TextButton
          muted
          title={t("common.copy")}
          onClick={() => {
            void copyText(secret);
          }}
          className="max-w-full gap-1.5 font-mono text-xs break-all"
        >
          <Copy />
          {secret}
        </TextButton>
      </div>
      <OtpInput
        value={code}
        onValueChange={setCode}
        onComplete={(v) => submit(v)}
        className="self-center"
      />
      {error && <ErrorAlert>{error}</ErrorAlert>}
      <Button type="submit" size="lg" disabled={busy || code.length !== 6}>
        {busy && <Spinner />}
        {t("auth.verify")}
      </Button>
    </form>
  );
}
