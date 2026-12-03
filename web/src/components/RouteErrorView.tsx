import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { reportLines } from "@/composables/crash";
import { writeText } from "@/composables/feedback";

declare const __BUILD_ID__: string;

export function errorReport(err: unknown) {
  return reportLines(err, [`Path: ${location.pathname}`, `Time: ${new Date().toISOString()}`]).join(
    "\n",
  );
}

export default function RouteErrorView({ error, reset }: { error: unknown; reset: () => void }) {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);
  const message = error instanceof Error ? error.message : String(error);
  return (
    <div role="alert" className="mx-auto flex max-w-lg flex-col items-start gap-3 py-16">
      <h1 className="text-lg font-medium">{t("app.crashed")}</h1>
      <p className="text-muted-foreground text-sm">{t("app.crashedHint")}</p>
      <pre className="bg-muted/50 text-muted-foreground w-full overflow-x-auto rounded-md p-3 font-mono text-xs whitespace-pre-wrap">
        {message}
      </pre>
      <div className="flex flex-wrap gap-2">
        <Button onClick={reset}>{t("app.retry")}</Button>
        <Button variant="outline" onClick={() => location.reload()}>
          {t("app.reload")}
        </Button>
        <Button
          variant="ghost"
          onClick={() => {
            void writeText(errorReport(error)).then((ok) => ok && setCopied(true));
          }}
        >
          {copied ? t("common.copied") : t("app.copyError")}
        </Button>
      </div>
    </div>
  );
}
