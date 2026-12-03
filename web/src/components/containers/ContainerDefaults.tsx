import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { cn } from "@/lib/utils";
import SearchSelect from "@/components/SearchSelect";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import CronTaskLink from "@/components/cron/CronTaskLink";
import { updateContainerSettings, type ContainerSettings } from "@/api/gen";
import { withSudo } from "@/composables/sudo";
import FormFooter from "@/components/FormFooter";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import { Checkbox } from "@/components/ui/checkbox";
import { FieldError } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { describeError, fieldErrors, notifySuccess } from "@/composables/feedback";
import { queries } from "@/queries";

type Category = ContainerSettings["prune"]["categories"][number];
type Props = Record<string, never>;
export default function ContainerDefaults(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const settings = useQuery(queries.containerSettings());
  const networks = useQuery(queries.networks());
  const [draft, updateDraft] = useImmer<ContainerSettings | null>(null);
  const [draftFor, setDraftFor] = useState<ContainerSettings>();
  if (draftFor !== settings.data) {
    const s = settings.data;
    setDraftFor(s);
    if (s) updateDraft(JSON.parse(JSON.stringify(s)) as ContainerSettings);
  }
  const dirty = !!draft && JSON.stringify(draft) !== JSON.stringify(settings.data);
  const DEFAULT_NET = "__runtime__";
  const networkNames = [...new Set((networks.data ?? []).map((n) => n.name))].sort();
  const network = draft?.defaults.network || DEFAULT_NET;
  const setNetwork = (v: string) => {
    if (draft)
      updateDraft((d) => {
        if (d) d.defaults.network = v === DEFAULT_NET ? undefined : v;
      });
  };
  const restart = draft?.defaults.restart || "unless-stopped";
  const setRestart = (v: string) => {
    if (draft)
      updateDraft((d) => {
        if (d) d.defaults.restart = v as ContainerSettings["defaults"]["restart"];
      });
  };
  const restartOptions = ["unless-stopped", "always", "on-failure", "no"].map((v) => ({
    value: v,
    label: v,
  }));
  const ageOptions = [0, 6, 24, 72, 168].map((v) => ({
    value: String(v),
    label: v ? t("engine.prune.hours", { n: v }) : t("engine.prune.noGuard"),
  }));
  const CATEGORIES: Category[] = ["containers", "dangling", "images", "networks", "build_cache"];
  function toggleCategory(k: Category, on: boolean | "indeterminate") {
    if (!draft) return;
    const cur = draft.prune.categories.filter((c) => c !== k);
    updateDraft((d) => {
      if (d)
        d.prune.categories =
          on === true ? CATEGORIES.filter((c) => c === k || cur.includes(c)) : cur;
    });
  }
  function discard() {
    if (settings.data) updateDraft(JSON.parse(JSON.stringify(settings.data)) as ContainerSettings);
  }
  const [saving, setSaving] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");
  async function save() {
    if (!draft) return;
    setSaving(true);
    setErrors({});
    setMessage("");
    const d = draft.defaults;
    const body: ContainerSettings = {
      ...draft,
      defaults: {
        ...d,
        memory: d.memory?.trim() || undefined,
        cpus: Number(d.cpus) || undefined,
        pids: Number(d.pids) || undefined,
      },
    };
    try {
      const { data } = await withSudo(() =>
        updateContainerSettings({
          body,
        }),
      );
      qc.setQueryData(["container-settings"], data);
      notifySuccess(t("engine.saved"));
    } catch (e) {
      const fe = fieldErrors(e);
      setErrors(fe.fields);
      setMessage(fe.message || Object.values(fe.fields).join("\n"));
    } finally {
      setSaving(false);
    }
  }
  return (
    <>
      {settings.isError && <ErrorAlert>{describeError(settings.error)}</ErrorAlert>}
      {settings.isPending ? (
        <Skeleton className="h-80 rounded-lg" />
      ) : (
        draft && (
          <ListCard title={t("engine.ctrTitle")} description={t("engine.ctrHint")}>
            <div className="flex flex-col gap-4 border-b p-4">
              <span className="text-sm font-semibold">{t("engine.defaults")}</span>
              <div className="grid gap-4 md:grid-cols-2">
                <div className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("engine.restart")}</span>
                  <SegmentedControl
                    value={restart}
                    onValueChange={setRestart}
                    options={restartOptions}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("engine.network")}</span>
                  <SearchSelect
                    value={network}
                    onValueChange={setNetwork}
                    options={[
                      {
                        value: DEFAULT_NET,
                        label: t("engine.networkDefault"),
                      },
                      ...networkNames.map((n) => ({
                        value: n,
                        label: n,
                      })),
                    ]}
                  />
                </div>
              </div>
              <div className="grid gap-4 sm:grid-cols-3">
                <label className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("engine.cpus")}</span>
                  <Input
                    value={draft.defaults.cpus ?? ""}
                    onChange={(e) => {
                      const v = e.target.value;
                      updateDraft((d) => {
                        if (d) d.defaults.cpus = v === "" ? undefined : Number(v);
                      });
                    }}
                    type="number"
                    min={0}
                    max={1024}
                    step="0.25"
                    placeholder={t("engine.unlimited")}
                  />
                </label>
                <label className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("engine.memory")}</span>
                  <Input
                    className="font-mono"
                    value={draft.defaults.memory ?? ""}
                    onChange={(e) => {
                      const v = e.target.value;
                      updateDraft((d) => {
                        if (d) d.defaults.memory = v;
                      });
                    }}
                    placeholder="512m"
                    aria-invalid={!!errors["defaults.memory"]}
                  />
                  {errors["defaults.memory"] && (
                    <FieldError className="text-sm">{errors["defaults.memory"]}</FieldError>
                  )}
                </label>
                <label className="flex flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("engine.pids")}</span>
                  <Input
                    value={draft.defaults.pids ?? ""}
                    onChange={(e) => {
                      const v = e.target.value;
                      updateDraft((d) => {
                        if (d) d.defaults.pids = v === "" ? undefined : Number(v);
                      });
                    }}
                    type="number"
                    min={0}
                    max={1000000}
                    placeholder={t("engine.unlimited")}
                  />
                </label>
              </div>
              <span className="text-muted-foreground text-sm">{t("engine.defaultsHint")}</span>
            </div>
            <div className="flex flex-col gap-4 p-4">
              <span className="text-sm font-semibold">{t("engine.prune.title")}</span>
              <div className="flex flex-col gap-1.5">
                <span className="text-sm font-medium">{t("engine.prune.minAge")}</span>
                <SegmentedControl
                  value={String(draft.prune.min_age_hours)}
                  onValueChange={(v) => {
                    updateDraft((d) => {
                      if (d) d.prune.min_age_hours = Number(v);
                    });
                  }}
                  options={ageOptions}
                />
                <span className="text-muted-foreground text-sm">
                  {t("engine.prune.minAgeHint")}
                </span>
              </div>
              <label className="flex cursor-pointer items-start justify-between gap-4">
                <span className="flex flex-col">
                  <span className="text-sm font-medium">{t("engine.prune.auto")}</span>
                  <span className="text-muted-foreground text-sm">
                    {t("engine.prune.autoHint")}
                  </span>
                  <CronTaskLink task="containers.prune" className="mt-1 self-start text-xs" />
                </span>
                <Switch
                  checked={draft.prune.auto}
                  onCheckedChange={(v) => {
                    updateDraft((d) => {
                      if (d) d.prune.auto = v;
                    });
                  }}
                  className="mt-0.5"
                />
              </label>
              <div
                className={cn("flex flex-wrap gap-x-5 gap-y-2", !draft.prune.auto && "opacity-60")}
              >
                {CATEGORIES.map((k) => (
                  <label key={k} className="flex cursor-pointer items-center gap-2 text-xs">
                    <Checkbox
                      checked={draft.prune.categories.includes(k)}
                      onCheckedChange={(v) => {
                        toggleCategory(k, v);
                      }}
                    />
                    {t(`prune.categories.${k}`)}
                  </label>
                ))}
              </div>
              <span className="text-muted-foreground text-sm">{t("engine.prune.volumesHint")}</span>
            </div>
            <FormFooter dirty={dirty} busy={saving} onSave={save} onCancel={discard}>
              {message && <FieldError className="whitespace-pre-wrap">{message}</FieldError>}
            </FormFooter>
          </ListCard>
        )
      )}
    </>
  );
}
