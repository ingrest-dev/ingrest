import { useTranslation } from "react-i18next";
import { useState } from "react";
import { CircleAlert, RotateCw } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { pgInstanceAction, type PgInstance } from "@/api/gen";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { describeError, notifySuccess } from "@/composables/feedback";

type Props = {
  instance: PgInstance;
};
export default function PgPendingAlert({ instance }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function restart() {
    setBusy(true);
    setError("");
    try {
      await pgInstanceAction({
        path: {
          id: instance.id,
        },
        body: {
          action: "restart",
        },
      });
      notifySuccess(
        t("postgres.instance.restarted", {
          name: instance.name,
        }),
      );
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
      await Promise.all(
        ["postgres", "pg-settings", "pg-config"].map((key) =>
          qc.invalidateQueries({
            queryKey: [key],
          }),
        ),
      );
    }
  }
  return (
    <>
      {error ? (
        <Alert variant="destructive">
          <CircleAlert />
          <AlertTitle>{t("postgres.settings.restartFailed")}</AlertTitle>
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      ) : null}
      {instance.state === "running" && instance.pending_restart?.length ? (
        <Alert variant="warning">
          <RotateCw />
          <AlertTitle>{t("postgres.settings.pending")}</AlertTitle>
          <AlertDescription>
            {instance.pending_restart.join(", ")}
            {" · "}
            {instance.kind === "managed"
              ? t("postgres.settings.pendingManaged")
              : t("postgres.settings.pendingExternal")}
          </AlertDescription>
          {instance.kind === "managed" ? (
            <AlertAction>
              <Button variant="outline" disabled={busy} onClick={restart}>
                {busy ? <Spinner swap /> : <RotateCw />}
                {t("postgres.instance.restart")}
              </Button>
            </AlertAction>
          ) : null}
        </Alert>
      ) : null}
    </>
  );
}
