import { useTranslation } from "react-i18next";
import { Pause, Play, TriangleAlert } from "lucide-react";
import {
  getAppWebhook,
  listAppWebhookDeliveries,
  rotateAppWebhook,
  testAppWebhook,
  type App,
} from "@/api/gen";
import CronTaskLink from "@/components/cron/CronTaskLink";
import FormSection from "@/components/FormSection";
import { useAppFormState } from "@/components/deploy/editor";
import TriggerFields from "@/components/deploy/fields/TriggerFields";
import HookDeliveries from "@/components/deploy/HookDeliveries";
import WebhookFields from "@/components/deploy/WebhookFields";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import PublicUnreachable from "@/components/settings/PublicUnreachable";
import { useHookBase } from "@/composables/publicOrigin";

type Props = {
  app: App;
  pausing?: boolean;
  onResume?: () => void;
};
export default function AppTriggers({ app, pausing, onResume }: Props) {
  const { t } = useTranslation();
  const { f, prebuilt } = useAppFormState();
  const viaApp = f.auth === "github_app";
  const hooks = useHookBase();
  const url = hooks === null ? "" : `${hooks}${app.webhook_url}`;
  const trigger = prebuilt ? (f.imageTrigger === "manual" ? "manual" : "webhook") : f.trigger;
  const hint =
    trigger === "tag"
      ? t("deploy.hook.onTag", { p: f.branch })
      : trigger === "branch"
        ? t("deploy.hook.onBranch", { b: f.branch })
        : t("deploy.hook.onManual");
  const setup = (() => {
    if (prebuilt) return t("deploy.hook.setup.image");
    switch (f.provider) {
      case "github":
        return t("deploy.hook.setup.github");
      case "gitlab":
        return t("deploy.hook.setup.gitlab");
      case "gitea":
        return t("deploy.hook.setup.gitea");
      case "bitbucket":
        return t("deploy.hook.setup.bitbucket");
      default:
        return t("deploy.hook.setup.git");
    }
  })();
  const ciHint = prebuilt
    ? t("deploy.hook.ciImageHint")
    : trigger === "tag"
      ? t("deploy.hook.ciTag")
      : t("deploy.hook.ciHint", { b: f.branch });
  return (
    <>
      {app.paused && (
        <Alert variant="warning">
          <Pause />
          <AlertTitle>{t("deploy.overview.pausedSub")}</AlertTitle>
          <AlertDescription>{t("deploy.hook.pausedHint")}</AlertDescription>
          {onResume && (
            <AlertAction>
              <Button variant="outline" disabled={pausing} onClick={onResume}>
                {pausing ? <Spinner swap /> : <Play />}
                {t("deploy.danger.resumeBtn")}
              </Button>
            </AlertAction>
          )}
        </Alert>
      )}
      <FormSection title={t("deploy.hook.when")}>
        <TriggerFields />
        {!prebuilt && <p className="text-muted-foreground text-sm">{hint}</p>}
        {viaApp ? (
          <div className="text-muted-foreground flex flex-col items-start gap-1 text-xs">
            <span>{t("deploy.hook.viaApp")}</span>
            <CronTaskLink task="apps.github_poll" />
          </div>
        ) : (
          !prebuilt &&
          trigger !== "manual" && (
            <div className="text-muted-foreground flex flex-col items-start gap-1 text-sm">
              <span>{t("deploy.hook.polled")}</span>
              <CronTaskLink task="apps.github_poll" />
            </div>
          )
        )}
      </FormSection>
      {!viaApp && (
        <FormSection
          title={t("deploy.hook.connection")}
          description={t("deploy.hook.connectionHint")}
        >
          {hooks === null ? (
            <PublicUnreachable />
          ) : (
            <WebhookFields
              url={url}
              setup={setup}
              ciHint={ciHint}
              load={async () => (await getAppWebhook({ path: { id: app.id } })).data.secret}
              rotate={async () => (await rotateAppWebhook({ path: { id: app.id } })).data.secret}
              note={
                app.self_signed && (
                  <Alert variant="warning">
                    <TriangleAlert />
                    <AlertTitle>{t("deploy.hook.selfSigned")}</AlertTitle>
                    <AlertDescription>{t("deploy.hook.selfSignedHint")}</AlertDescription>
                  </Alert>
                )
              }
            />
          )}
        </FormSection>
      )}
      <HookDeliveries
        queryKey={["apps", app.id, "deliveries"]}
        load={async () => (await listAppWebhookDeliveries({ path: { id: app.id } })).data.items}
        test={
          viaApp || app.parent_id || hooks === null
            ? undefined
            : async () => (await testAppWebhook({ path: { id: app.id }, body: { url } })).data
        }
      />
    </>
  );
}
