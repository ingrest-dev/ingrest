import { useTranslation } from "react-i18next";
import { Copy } from "lucide-react";
import { Button } from "@/components/ui/button";
import { copyText } from "@/composables/feedback";

type Props = {
  codes: string[];
  hint?: boolean;
  onDone?: () => void;
};
export default function RecoveryCodes({ codes, hint = true, onDone }: Props) {
  const { t } = useTranslation();
  return (
    <div className="flex flex-col gap-4">
      {hint && <p className="text-muted-foreground">{t("auth.recoveryHint")}</p>}
      <ul className="bg-muted grid grid-cols-2 gap-x-4 gap-y-1.5 rounded-lg border p-4 font-mono text-xs">
        {codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ul>
      <div className="flex gap-2">
        <Button
          variant="outline"
          size="lg"
          onClick={() => {
            void copyText(codes.join("\n"));
          }}
          className="flex-1"
        >
          <Copy />
          {t("common.copy")}
        </Button>
        <Button
          size="lg"
          onClick={() => {
            onDone?.();
          }}
          className="flex-1"
        >
          {t("auth.recoverySaved")}
        </Button>
      </div>
    </div>
  );
}
