import { TextLink } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  updateAlertAi,
  updateAlertSettings,
  type AlertAiSettings,
  type AlertSettings,
} from "@/api/gen";
import { alertAIQuery, kindName } from "@/components/alerts/alerts";
import LanguageSelect from "@/components/LanguageSelect";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { Chip } from "@/components/kit/chip";

type Props = {
  settings?: AlertSettings;
  timezone?: string;
} & { open: boolean; onOpenChange?: (value: boolean) => void; onSaved?: () => void };
export default function AlertSettingsSheet({
  settings,
  timezone,
  open,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer<AlertSettings>({
    repeat: 60,
    resolved: true,
    language: "en",
    panel_url: "",
    quiet: {
      enabled: false,
      from: "23:00",
      to: "08:00",
    },
  });
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [saving, setSaving] = useState(false);
  const aiData = useQuery(alertAIQuery());
  const [ai, updateAi] = useImmer<AlertAiSettings>({
    explain: false,
    explain_kinds: [],
  });
  const aiReady = !!aiData.data?.explain_task.ready;
  function via(e?: { ready: boolean; connection_name?: string; model?: string }) {
    return e?.ready ? [e.connection_name, e.model].filter(Boolean).join(" · ") : "";
  }
  const aiVia = via(aiData.data?.explain_task);
  const sameKinds = (a: string[], b: string[]) => [...a].sort().join() === [...b].sort().join();
  const aiDirty = (() => {
    const cur = aiData.data?.settings;
    return !!cur && (cur.explain !== ai.explain || !sameKinds(cur.explain_kinds, ai.explain_kinds));
  })();
  function toggle(list: string[], k: string) {
    const i = list.indexOf(k);
    if (i >= 0) list.splice(i, 1);
    else list.push(k);
  }
  function load() {
    setErrors({});
    if (settings)
      updateForm((d) => {
        Object.assign(d, JSON.parse(JSON.stringify(settings)), {
          panel_url: settings.panel_url ?? "",
        });
      });
    const cur = aiData.data?.settings;
    if (cur)
      updateAi((d) => {
        Object.assign(d, {
          ...cur,
          explain_kinds: [...cur.explain_kinds],
        });
      });
  }
  const [prevOpen, setPrevOpen] = useState<boolean>();
  const [prevAi, setPrevAi] = useState(aiData.data);
  if (open !== prevOpen) {
    setPrevOpen(open);
    setPrevAi(aiData.data);
    if (open) load();
  } else if (aiData.data !== prevAi) {
    setPrevAi(aiData.data);
    if (open && !aiDirty) load();
  }
  async function save() {
    setSaving(true);
    setErrors({});
    try {
      await updateAlertSettings({
        body: {
          ...form,
          repeat: Number(form.repeat) || 0,
        },
      });
      if (aiDirty) {
        await withSudo(() =>
          updateAlertAi({
            body: {
              ...ai,
            },
          }),
        );
        await aiData.refetch();
      }
      notifySuccess(t("alerts.settings.saved"));
      onSaved?.();
      onOpenChange?.(false);
    } catch (err) {
      const fe = fieldErrors(err);
      setErrors(fe.fields);
      if (fe.message) notifyError(err);
    } finally {
      setSaving(false);
    }
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("alerts.settings.title")}</SheetTitle>
          <SheetDescription>{t("alerts.settings.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <SheetSection>
            <label className="flex cursor-pointer items-start justify-between gap-4">
              <span className="flex flex-col">
                <span className="text-sm font-semibold">{t("alerts.settings.quiet")}</span>
                <span className="text-muted-foreground text-sm">
                  {t("alerts.settings.quietHint")}
                </span>
              </span>
              <Switch
                checked={form.quiet.enabled}
                onCheckedChange={(v) =>
                  updateForm((d) => {
                    d.quiet.enabled = v;
                  })
                }
                className="mt-0.5"
              />
            </label>
            <div className="flex flex-wrap items-center gap-2">
              <Input
                value={form.quiet.from}
                onChange={(e) =>
                  updateForm((d) => {
                    d.quiet.from = e.target.value;
                  })
                }
                type="time"
                disabled={!form.quiet.enabled}
                className="w-32 font-mono"
              />
              <span className="text-muted-foreground">—</span>
              <Input
                value={form.quiet.to}
                onChange={(e) =>
                  updateForm((d) => {
                    d.quiet.to = e.target.value;
                  })
                }
                type="time"
                disabled={!form.quiet.enabled}
                className="w-32 font-mono"
              />
              <span className="text-muted-foreground text-xs">{timezone}</span>
            </div>
          </SheetSection>
          <SheetSection title={t("alerts.settings.delivery")} className="gap-5">
            <label className="flex flex-col gap-1.5 text-xs">
              <span className="font-medium">{t("alerts.settings.repeat")}</span>
              <span className="flex items-center gap-2">
                <Input
                  value={form.repeat}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.repeat = Number(e.target.value);
                    })
                  }
                  type="number"
                  min={0}
                  max={1440}
                  className="w-24 font-mono"
                />
                {t("alerts.settings.minutes")}
              </span>
              <span className="text-muted-foreground text-sm">
                {t("alerts.settings.repeatHint")}
              </span>
            </label>
            <label className="flex cursor-pointer items-start justify-between gap-4">
              <span className="flex flex-col text-xs">
                <span className="font-medium">{t("alerts.settings.resolved")}</span>
                <span className="text-muted-foreground text-sm">
                  {t("alerts.settings.resolvedHint")}
                </span>
              </span>
              <Switch
                checked={form.resolved}
                onCheckedChange={(v) =>
                  updateForm((d) => {
                    d.resolved = v;
                  })
                }
                className="mt-0.5"
              />
            </label>
            <div className="flex flex-col gap-1.5 text-xs">
              <label htmlFor="alert-language" className="font-medium">
                {t("alerts.settings.language")}
              </label>
              <LanguageSelect
                id="alert-language"
                className="w-full sm:w-60"
                value={form.language}
                onValueChange={(v) =>
                  updateForm((d) => {
                    d.language = v;
                  })
                }
              />
            </div>
            <label className="flex flex-col gap-1.5 text-xs">
              <span className="font-medium">{t("alerts.settings.panelUrl")}</span>
              <Input
                className="font-mono"
                value={form.panel_url}
                onChange={(e) =>
                  updateForm((d) => {
                    d.panel_url = e.target.value;
                  })
                }
                type="url"
                placeholder="https://panel.example.com:24817"
                aria-invalid={!!errors.panel_url}
              />
              {errors.panel_url ? (
                <span className="text-destructive-fg text-xs">{errors.panel_url}</span>
              ) : (
                <span className="text-muted-foreground text-sm">
                  {t("alerts.settings.panelUrlHint")}
                </span>
              )}
            </label>
          </SheetSection>
          <SheetSection title={t("alerts.ai.title")} className="gap-4">
            {!aiReady ? (
              <p className="text-muted-foreground text-sm">
                {t("alerts.ai.notReady")}{" "}
                <TextLink to="/settings#ai">{t("alerts.ai.configure")}</TextLink>
              </p>
            ) : null}
            <label className="flex cursor-pointer items-start justify-between gap-4">
              <span className="flex flex-col text-xs">
                <span className="font-medium">{t("alerts.ai.explain")}</span>
                <span className="text-muted-foreground text-sm">
                  {t("alerts.ai.explainHint")}{" "}
                  {aiVia ? (
                    <>
                      {"· "}
                      {aiVia}
                    </>
                  ) : null}
                </span>
                {errors.explain ? (
                  <span className="text-destructive-fg text-xs">{errors.explain}</span>
                ) : null}
              </span>
              <Switch
                checked={ai.explain}
                onCheckedChange={(v) =>
                  updateAi((d) => {
                    d.explain = v;
                  })
                }
                disabled={!aiReady && !ai.explain}
                aria-label={t("alerts.ai.explain")}
                className="mt-0.5"
              />
            </label>
            {ai.explain ? (
              <div className="flex flex-col gap-1.5 text-xs">
                <span className="font-medium">{t("alerts.ai.kinds")}</span>
                <div className="flex flex-wrap gap-1.5">
                  {(aiData.data?.explain_allowed ?? []).map((k) => (
                    <Chip
                      selected={ai.explain_kinds.includes(k)}
                      key={k}
                      onClick={() => {
                        updateAi((d) => {
                          toggle(d.explain_kinds, k);
                        });
                      }}
                    >
                      {kindName(t, k)}
                    </Chip>
                  ))}
                </div>
                <span className="text-muted-foreground text-xs">{t("alerts.ai.sent")}</span>
              </div>
            ) : null}
          </SheetSection>
        </SheetBody>
        <SheetFooter>
          <Button
            variant="outline"
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {t("common.cancel")}
          </Button>
          <Button disabled={saving} onClick={() => void save()}>
            {saving ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
