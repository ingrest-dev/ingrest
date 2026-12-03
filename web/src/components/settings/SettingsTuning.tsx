import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getHostTuning, setHostTuning, type TuningItem } from "@/api/gen";
import ListCard from "@/components/ListCard";
import SettingRow from "@/components/SettingRow";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { notifyError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

type Props = Record<string, never>;
export default function SettingsTuning(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const tuning = useQuery({
    queryKey: ["system", "tuning"],
    queryFn: async () => (await getHostTuning()).data,
  });
  const items = tuning.data?.items ?? [];
  const [busy, setBusy] = useState("");
  async function toggle(it: TuningItem, on: boolean) {
    setBusy(it.key);
    try {
      const { data } = await withSudo(() =>
        setHostTuning({
          path: {
            key: it.key,
          },
          body: {
            on,
          },
        }),
      );
      qc.setQueryData(["system", "tuning"], data);
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <ListCard title={t("settings.tuning.title")} description={t("settings.tuning.description")}>
      {tuning.isPending ? (
        <Skeleton className="m-4 h-40" />
      ) : (
        <div className="divide-y">
          {items.map((it) => (
            <SettingRow
              key={it.key}
              label={t(`settings.tuning.items.${it.key}.title`)}
              hint={t(`settings.tuning.items.${it.key}.hint`)}
              note={it.mismatch ? t("settings.tuning.mismatch") : undefined}
              below={
                <p className="text-muted-foreground text-sm">
                  {it.reason ? (
                    <>
                      {t(`settings.tuning.reasons.${it.reason}`)}
                      {" · "}
                    </>
                  ) : null}
                  <span className="font-mono">{it.current || "—"}</span>
                  {it.current !== it.recommended ? (
                    <>
                      {" → "}
                      <span className="font-mono">{it.recommended}</span>
                    </>
                  ) : null}
                </p>
              }
            >
              <Switch
                checked={it.on}
                disabled={!it.available || busy === it.key}
                aria-label={t(`settings.tuning.items.${it.key}.title`)}
                onCheckedChange={(v) => {
                  void toggle(it, v);
                }}
              />
            </SettingRow>
          ))}
        </div>
      )}
    </ListCard>
  );
}
