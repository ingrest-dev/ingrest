import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import { produce } from "immer";
import { useState, type ReactNode } from "react";
import { Dynamic } from "@/lib/dynamic";
import { TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getPgPitr, setPgPitr, type PgInstance, type PgPitr } from "@/api/gen";
import { kindIcons, ownStorages } from "@/components/backups/backups";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { Chip } from "@/components/kit/chip";
import { formatBytes } from "./pg";
import PgSettingsForm, { useSettingsDraft } from "./PgSettingsForm";

type Compression = "zstd" | "lz4";
type Form = {
  enabled: boolean;
  storage: string;
  schedule: string;
  keep: string;
  compression: Compression;
  interval: number;
};

const intervals = [30, 60, 300, 900, 3600];
const quietFile: Record<Compression, number> = { zstd: 1024, lz4: 64 * 1024 };

export function walOverhead(compression: Compression, interval: number) {
  return {
    each: quietFile[compression],
    day: Math.round(86400 / interval) * quietFile[compression],
  };
}

function fromPitr(p?: PgPitr): Form {
  return {
    enabled: p?.configured ? p.enabled : true,
    storage: p?.storage ?? "",
    schedule: p?.schedule ?? "@daily",
    keep: String(p?.keep_full ?? 7),
    compression: p?.compression === "lz4" ? "lz4" : "zstd",
    interval: p?.archive_timeout || 60,
  };
}

function same(a: Form, b: Form) {
  return (
    a.enabled === b.enabled &&
    a.storage === b.storage &&
    a.schedule === b.schedule &&
    a.keep === b.keep &&
    a.compression === b.compression &&
    a.interval === b.interval
  );
}

type Props = {
  instance: PgInstance;
  children?: ReactNode;
  onDirtyChange?: (value: boolean) => void;
};
export default function PgPitrSettings({ instance, children, onDirtyChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const query = useQuery({
    queryKey: ["pg-pitr", instance.id],
    queryFn: async () =>
      (
        await getPgPitr({
          path: {
            id: instance.id,
          },
        })
      ).data,
  });
  const pitr = query.data;
  const backups = useQuery(queries.backups());
  const storages = ownStorages(backups.data?.storages ?? []);
  const presets = ["@daily", "@weekly", "0 */6 * * *"];
  const base = fromPitr(pitr);
  const { form, dirty, setDraft } = useSettingsDraft(base, same, onDirtyChange);
  const updateForm = (fn: (d: Form) => void) => setDraft(produce(form, fn));
  const { busy, errors, message, run, clear } = useSubmit();
  const [jobId, setJobId] = useState<string>();
  const storage = form.storage || (storages.find((s) => s.features.pitr)?.id ?? "");
  const intervalOptions = intervals.includes(base.interval)
    ? intervals
    : [...intervals, base.interval].sort((a, b) => a - b);
  const span = (sec: number) =>
    sec % 3600 === 0
      ? t("postgres.pitr.hours", { count: sec / 3600 })
      : sec % 60 === 0
        ? t("postgres.pitr.minutes", { count: sec / 60 })
        : t("postgres.pitr.seconds", { count: sec });
  const overhead = walOverhead(form.compression, form.interval);
  const staged = storages.find((s) => s.id === storage)?.kind === "rclone";
  const loss = staged ? form.interval + 300 : form.interval;
  const changesArchive =
    form.enabled !== !!pitr?.enabled || (form.enabled && pitr?.storage !== storage);
  function refresh() {
    void qc.invalidateQueries({
      queryKey: ["pg-pitr", instance.id],
    });
    void qc.invalidateQueries({
      queryKey: ["postgres"],
    });
  }
  function reset() {
    setDraft(null);
    clear();
  }
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() =>
        setPgPitr({
          path: {
            id: instance.id,
          },
          body: {
            enabled: form.enabled,
            storage,
            schedule: form.schedule.trim(),
            keep_full: Number(form.keep) || 0,
            compression: form.compression,
            archive_timeout: form.interval,
          },
        }),
      );
      qc.setQueryData(["pg-pitr", instance.id], data.pitr);
      setDraft(null);
      refresh();
      if (data.job_id) setJobId(data.job_id);
      else notifySuccess(t("postgres.pitr.saved"));
    });
  }
  return (
    <PgSettingsForm
      top={children}
      hint={t("postgres.pitr.settingsHint")}
      jobId={jobId}
      onJobFinished={refresh}
      onBack={() => setJobId(undefined)}
      form="pg-pitr"
      busy={busy}
      dirty={dirty}
      onCancel={reset}
      disabled={!storage}
      submit={t("common.save")}
    >
      {query.isPending ? (
        <Skeleton className="h-48" />
      ) : (
        <form
          id="pg-pitr"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <FieldGroup>
            <Field orientation="horizontal">
              <Switch
                id="pitr-on"
                checked={form.enabled}
                onCheckedChange={(v) =>
                  updateForm((d) => {
                    d.enabled = v;
                  })
                }
              />
              <FieldLabel htmlFor="pitr-on">{t("postgres.pitr.enable")}</FieldLabel>
            </Field>
            <Field data-invalid={!!errors.storage}>
              <FieldLabel htmlFor="pitr-storage">{t("postgres.pitr.storage")}</FieldLabel>
              {storages.length ? (
                <Select
                  value={storage}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.storage = v;
                    })
                  }
                >
                  <SelectTrigger id="pitr-storage" className="w-full">
                    <SelectValue placeholder={t("postgres.pitr.pickStorage")} />
                  </SelectTrigger>
                  <SelectContent>
                    {storages.map((s) => (
                      <SelectItem
                        key={s.id}
                        value={s.id}
                        disabled={!s.features.pitr}
                        hint={s.features.pitr ? s.url : t("postgres.pitr.restUnsupported")}
                      >
                        <Dynamic is={kindIcons[s.kind]} className="text-muted-foreground" />
                        {s.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              ) : null}
              <FieldDescription>
                {!storages.length
                  ? t("postgres.pitr.noStorage")
                  : storages.find((s) => s.id === storage)?.kind === "rclone"
                    ? t("postgres.pitr.stagedHint")
                    : t("postgres.pitr.storageHint")}{" "}
                <RouterLink to="/backups" className="underline underline-offset-2">
                  {t("postgres.pitr.storages")}
                </RouterLink>
              </FieldDescription>
              {errors.storage ? <FieldError>{errors.storage}</FieldError> : null}
            </Field>
            <div className="grid gap-4 sm:grid-cols-[1fr_120px]">
              <Field data-invalid={!!errors.schedule}>
                <FieldLabel htmlFor="pitr-schedule">{t("postgres.pitr.schedule")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="pitr-schedule"
                  value={form.schedule}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.schedule = e.target.value;
                    })
                  }
                  autoComplete="off"
                />
                <div className="flex flex-wrap gap-1.5">
                  {presets.map((p) => (
                    <Chip
                      selected={form.schedule === p}
                      key={p}
                      onClick={() => {
                        updateForm((d) => {
                          d.schedule = p;
                        });
                      }}
                      className="font-mono"
                    >
                      {p}
                    </Chip>
                  ))}
                </div>
                {errors.schedule ? <FieldError>{errors.schedule}</FieldError> : null}
              </Field>
              <Field data-invalid={!!errors.keep_full}>
                <FieldLabel htmlFor="pitr-keep">{t("postgres.pitr.keepLabel")}</FieldLabel>
                <Input
                  id="pitr-keep"
                  value={form.keep}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.keep = e.target.value;
                    })
                  }
                  inputMode="numeric"
                  className="tabular-nums"
                />
                {errors.keep_full ? <FieldError>{errors.keep_full}</FieldError> : null}
              </Field>
            </div>
            <div className="flex flex-col gap-2">
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={!!errors.archive_timeout}>
                  <FieldLabel htmlFor="pitr-interval">{t("postgres.pitr.interval")}</FieldLabel>
                  <Select
                    value={String(form.interval)}
                    onValueChange={(v) => {
                      if (v == null) return;
                      updateForm((d) => {
                        d.interval = Number(v);
                      });
                    }}
                  >
                    <SelectTrigger id="pitr-interval" className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {intervalOptions.map((sec) => (
                        <SelectItem
                          key={sec}
                          value={String(sec)}
                          hint={sec === 60 ? t("postgres.pitr.defaultMark") : undefined}
                        >
                          {span(sec)}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  {errors.archive_timeout ? (
                    <FieldError>{errors.archive_timeout}</FieldError>
                  ) : null}
                </Field>
                <Field data-invalid={!!errors.compression}>
                  <FieldLabel htmlFor="pitr-compression">
                    {t("postgres.pitr.compression")}
                  </FieldLabel>
                  <Select
                    value={form.compression}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.compression = v === "lz4" ? "lz4" : "zstd";
                      })
                    }
                  >
                    <SelectTrigger id="pitr-compression" className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="zstd" hint={t("postgres.pitr.zstdHint")}>
                        zstd
                      </SelectItem>
                      <SelectItem value="lz4" hint={t("postgres.pitr.lz4Hint")}>
                        lz4
                      </SelectItem>
                    </SelectContent>
                  </Select>
                  {errors.compression ? <FieldError>{errors.compression}</FieldError> : null}
                </Field>
              </div>
              <FieldDescription data-testid="pitr-wal-cost">
                {t("postgres.pitr.walCost", {
                  loss: span(loss),
                  method: form.compression,
                  each: formatBytes(overhead.each).replace(" ", "\u00a0"),
                  day: formatBytes(overhead.day).replace(" ", "\u00a0"),
                })}
              </FieldDescription>
            </div>
          </FieldGroup>
          {changesArchive ? (
            <Alert variant="warning" className="mt-4">
              <TriangleAlert />
              <AlertDescription>
                {form.enabled
                  ? pitr?.needs_recreate
                    ? t("postgres.pitr.enableRecreate")
                    : t("postgres.pitr.enableRestart")
                  : t("postgres.pitr.disableWarn")}
              </AlertDescription>
            </Alert>
          ) : null}
          {message ? <ErrorAlert className="mt-4">{message}</ErrorAlert> : null}
        </form>
      )}
    </PgSettingsForm>
  );
}
