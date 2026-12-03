import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { ArrowUpCircle, Rocket, TriangleAlert } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  getWebServer,
  updateWebServerSettings,
  type SettingsBody,
  type StatusBody,
} from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import FormSection from "@/components/FormSection";
import JobLog from "@/components/JobLog";
import SettingRow from "@/components/SettingRow";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { LinkButton } from "@/components/kit/link-button";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { i18n, tx } from "@/i18n";

type Props = {
  status: StatusBody;
  jobId?: string;
  deploying?: boolean;
} & { onDeploy?: () => void; onFinished?: () => void };
export default function WebServerBuild({
  status,
  jobId,
  deploying = false,
  onDeploy,
  onFinished,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [form, updateForm] = useImmer({
    modules: [] as string[],
  });
  const { busy, message: error, run, clear } = useSubmit({ known: [] });
  function reset() {
    const s = status.settings;
    updateForm((d) => {
      d.modules = [...s.modules];
    });
    clear();
  }
  const settingsKey = JSON.stringify(status.settings);
  const [seen, setSeen] = useState<string>();
  if (settingsKey !== seen) {
    setSeen(settingsKey);
    reset();
  }
  const body: SettingsBody = {
    runtime: status.settings.runtime,
    modules: [...form.modules].sort(),
  };
  const dirty = (() => {
    const s = status.settings;
    return (
      JSON.stringify(body) !==
      JSON.stringify({
        runtime: s.runtime,
        modules: [...s.modules].sort(),
      })
    );
  })();
  function hint(m: string) {
    const key = `webserver.moduleHints.${m}`;
    return i18n.exists(key) ? tx(key) : "";
  }
  function toggle(m: string, on: boolean) {
    updateForm((d) => {
      d.modules = on ? [...d.modules, m] : d.modules.filter((x) => x !== m);
    });
  }
  async function save() {
    await run(async () => {
      await updateWebServerSettings({
        body: body,
      });
      await qc.invalidateQueries({
        queryKey: ["config-versions"],
      });
      const next = await qc.fetchQuery({
        queryKey: ["webserver"],
        queryFn: async () => (await getWebServer()).data,
        staleTime: 0,
      });
      notifySuccess(
        next.deployed && next.update_available ? t("webserver.savedDeploy") : t("common.saved"),
      );
    });
  }
  return (
    <>
      {status.deployed && status.update_available && (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertTitle>{t("webserver.updateAvailable")}</AlertTitle>
          <AlertDescription>{t("webserver.updateHint")}</AlertDescription>
          <AlertAction>
            <Button
              disabled={deploying}
              onClick={() => {
                onDeploy?.();
              }}
            >
              {deploying ? <Spinner swap /> : <Rocket />}
              {t("webserver.redeploy")}
            </Button>
          </AlertAction>
        </Alert>
      )}
      {status.deployed && status.image_update && !status.update_available && (
        <Alert>
          <ArrowUpCircle />
          <AlertTitle>{t("webserver.imageAvailable")}</AlertTitle>
          <AlertDescription>{t("webserver.imageHint")}</AlertDescription>
          <AlertAction>
            <LinkButton variant="outline" to="/updates">
              {t("webserver.openUpdates")}
            </LinkButton>
          </AlertAction>
        </Alert>
      )}
      <FormSection
        title={t("webserver.build")}
        bodyClass="gap-0 p-0 divide-y"
        description={t("webserver.modulesHint")}
        footer={<FormFooter dirty={dirty} busy={busy} onSave={save} onCancel={reset} />}
      >
        {status.available_modules.map((m) => (
          <SettingRow
            key={m}
            hint={hint(m)}
            htmlFor={`module-${m}`}
            mono
            label={
              <span className="inline-flex items-center gap-2">
                {m}
                {form.modules.includes(m) !== status.settings.modules.includes(m) && (
                  <span className="bg-warning size-1.5 rounded-full" />
                )}
              </span>
            }
          >
            <Switch
              id={`module-${m}`}
              checked={form.modules.includes(m)}
              onCheckedChange={(v) => toggle(m, v)}
            />
          </SettingRow>
        ))}
        {error && (
          <div className="px-4 py-3">
            <ErrorAlert>{error}</ErrorAlert>
          </div>
        )}
      </FormSection>
      {jobId && (
        <FormSection title={t("webserver.lastDeploy")}>
          <JobLog
            jobId={jobId}
            maxHeight="320px"
            onFinished={() => {
              onFinished?.();
            }}
          />
        </FormSection>
      )}
    </>
  );
}
