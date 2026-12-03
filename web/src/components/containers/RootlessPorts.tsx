import { useTranslation } from "react-i18next";
import { useState } from "react";
import { TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { setRootlessPorts } from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Input } from "@/components/ui/input";
import { notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { useSubmit } from "@/composables/submit";
import { queries } from "@/queries";

export default function RootlessPorts() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const rootless = useQuery(queries.rootless());
  const presets = ["80", "443", "1024"].map((value) => ({
    value,
    label: value,
  }));
  const portStart = rootless.data?.port_start;
  const [port, setPort] = useState(String(portStart ?? 1024));
  const [seenStart, setSeenStart] = useState(portStart);
  const { busy, errors, message, run, clear, setErrors, setMessage } = useSubmit({
    known: ["start"],
  });
  const error = errors.start || message;
  function reset() {
    setPort(String(rootless.data?.port_start ?? 1024));
    clear();
  }
  if (seenStart !== portStart) {
    setSeenStart(portStart);
    reset();
  }
  const dirty = !!rootless.data && port !== String(rootless.data.port_start);
  async function save() {
    if (!/^\d+$/.test(port.trim()) || Number(port) > 1024) {
      setErrors({ start: t("rootless.portInvalid") });
      setMessage("");
      return;
    }
    await run(async () => {
      await withSudo(() =>
        setRootlessPorts({
          body: {
            start: Number(port),
          },
        }),
      );
      notifySuccess(t("rootless.portsSaved"));
      await qc.invalidateQueries({
        queryKey: ["rootless"],
      });
    });
  }
  return (
    rootless.data && (
      <ListCard title={t("rootless.portsTitle")} description={t("rootless.portsHint")}>
        <div className="flex flex-col gap-3 px-4 py-4">
          <div className="flex flex-wrap items-center gap-2">
            <Input
              value={port}
              onChange={(e) => setPort(e.target.value)}
              inputMode="numeric"
              aria-label={t("rootless.portStart")}
              aria-invalid={!!error}
              className="w-28 tabular-nums font-mono"
            />
            <SegmentedControl value={port} onValueChange={setPort} options={presets} />
          </div>
          {error ? (
            <p className="text-destructive-fg text-sm">{error}</p>
          ) : (
            <p className="text-muted-foreground text-sm">{t("rootless.portStartHint")}</p>
          )}
          {port !== "" && Number(port) < 1024 && (
            <Alert variant="warning">
              <TriangleAlert />
              <AlertDescription>{t("rootless.portsWarn")}</AlertDescription>
            </Alert>
          )}
          <FormFooter bare dirty={dirty} busy={busy} onSave={save} onCancel={reset} />
        </div>
      </ListCard>
    )
  );
}
