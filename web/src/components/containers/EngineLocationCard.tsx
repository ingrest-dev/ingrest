import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Info } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { setDockerSocket, type EngineConfig } from "@/api/gen";
import ListCard from "@/components/ListCard";
import SettingRow from "@/components/SettingRow";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { useSubmit } from "@/composables/submit";
import { queries } from "@/queries";

type Props = {
  config: EngineConfig;
};
export default function EngineLocationCard({ config }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const layout = config.layout;
  const [editing, setEditing] = useState(false);
  const [value, setValue] = useState("");
  const { busy, errors, message, run, clear } = useSubmit({ known: ["socket"] });
  function edit() {
    setValue(layout.manual ?? layout.socket);
    clear();
    setEditing(true);
  }
  async function save(socket: string) {
    await run(async () => {
      await withSudo(() =>
        setDockerSocket({
          body: {
            socket,
          },
        }),
      );
      notifySuccess(t("engine.location.saved"));
      setEditing(false);
      await qc.invalidateQueries({
        queryKey: queries.engineConfigs().queryKey,
      });
      void qc.invalidateQueries({
        queryKey: ["nodes"],
      });
      void qc.invalidateQueries({
        queryKey: ["containers"],
      });
    });
  }
  return (
    <>
      <ListCard title={t("engine.location.title")} description={t("engine.location.description")}>
        <div className="divide-y">
          <SettingRow
            label={t("engine.location.socket")}
            hint={
              editing
                ? t("engine.location.hint")
                : layout.source === "config"
                  ? t("engine.location.fromConfig")
                  : undefined
            }
            error={errors.socket || message}
            below={
              editing ? (
                <form
                  onSubmit={(e) => {
                    e.preventDefault();
                    void save(value.trim());
                  }}
                  className="flex flex-wrap items-center gap-2"
                >
                  <Input
                    value={value}
                    onChange={(e) => setValue(e.target.value)}
                    placeholder={t("engine.location.placeholder")}
                    autoComplete="off"
                    spellCheck="false"
                    className="min-w-0 flex-1 font-mono"
                  />
                  <Button type="submit" disabled={busy || !value.trim()}>
                    {busy && <Spinner />}
                    {t("common.save")}
                  </Button>
                  {layout.manual && (
                    <Button
                      type="button"
                      variant="outline"
                      disabled={busy}
                      onClick={() => {
                        void save("");
                      }}
                    >
                      {t("engine.location.auto")}
                    </Button>
                  )}
                  <Button
                    type="button"
                    variant="outline"
                    disabled={busy}
                    onClick={() => {
                      setEditing(false);
                    }}
                  >
                    {t("common.cancel")}
                  </Button>
                </form>
              ) : undefined
            }
          >
            {!editing && (
              <div className="flex min-w-0 items-center gap-2">
                <span className="truncate font-mono text-xs">{layout.socket}</span>
                <Badge variant="secondary">{t(`engine.location.sources.${layout.source}`)}</Badge>
                {layout.source !== "config" && (
                  <Button variant="outline" onClick={edit}>
                    {t("engine.location.change")}
                  </Button>
                )}
              </div>
            )}
          </SettingRow>
          <SettingRow label={t("engine.location.config")}>
            <span className="truncate font-mono text-xs">{layout.config_file}</span>
          </SettingRow>
          <SettingRow label={t("engine.location.data")}>
            <span
              className={cn([
                "truncate text-xs",
                layout.data_root ? "font-mono" : "text-muted-foreground",
              ])}
            >
              {layout.data_root || t("engine.location.unknown")}
            </span>
          </SettingRow>
        </div>
      </ListCard>
      {layout.containerd_images && (
        <Alert>
          <Info />
          <AlertDescription>{t("engine.location.containerd")}</AlertDescription>
        </Alert>
      )}
    </>
  );
}
