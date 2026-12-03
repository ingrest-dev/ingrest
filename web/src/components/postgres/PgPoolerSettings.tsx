import { useTranslation } from "react-i18next";
import { produce } from "immer";
import { useState, type ReactNode } from "react";
import { Plus, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { updatePgPooler, type PgInstance } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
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
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { poolerBody, poolerForm, type PoolerForm, type PoolMode } from "./pg";
import PgSettingsForm, { useSettingsDraft } from "./PgSettingsForm";

type Props = {
  instance: PgInstance;
  children?: ReactNode;
  onDirtyChange?: (value: boolean) => void;
};
export default function PgPoolerSettings({ instance, children, onDirtyChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const query = useQuery(queries.pgPooler(instance.id));
  const pooler = query.data;
  const dbs = useQuery(queries.pgDatabases(instance.id));
  const base = poolerForm(pooler?.settings);
  const { form, dirty, setDraft } = useSettingsDraft(
    base,
    (a, b) => JSON.stringify(a) === JSON.stringify(b),
    onDirtyChange,
  );
  const updateForm = (fn: (d: PoolerForm) => void) => setDraft(produce(form, fn));
  const { busy, errors, message, run, clear } = useSubmit();
  const [jobId, setJobId] = useState<string>();
  const modes = (["transaction", "session"] as const).map((v) => ({
    value: v,
    label: t(`postgres.pooler.modes.${v}`),
  }));
  const choices = (current: string) =>
    (dbs.data ?? [])
      .filter((d) => !d.system)
      .map((d) => d.name)
      .filter((n) => n === current || !form.databases.some((x) => x.name === n));
  function refresh() {
    void qc.invalidateQueries({
      queryKey: ["pg-pooler", instance.id],
    });
    void qc.invalidateQueries({
      queryKey: ["pg-pools", instance.id],
    });
  }
  function reset() {
    setDraft(null);
    clear();
  }
  function addDatabase() {
    const name = choices("")[0] ?? "";
    updateForm((d) => {
      d.databases.push({
        name,
        mode: d.mode === "session" ? "transaction" : "session",
      });
    });
  }
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() =>
        updatePgPooler({
          path: {
            id: instance.id,
          },
          body: poolerBody(form),
        }),
      );
      setDraft(null);
      refresh();
      setJobId(data.job_id);
    });
  }
  return (
    <PgSettingsForm
      top={children}
      hint={jobId ? t("postgres.pooler.applyHint") : t("postgres.pooler.settingsHint")}
      jobId={jobId}
      onJobFinished={refresh}
      onBack={() => setJobId(undefined)}
      form="pg-pooler"
      busy={busy}
      dirty={dirty}
      onCancel={reset}
      submit={pooler?.enabled ? t("common.save") : t("postgres.pooler.enable")}
    >
      {query.isPending ? (
        <Skeleton className="h-48" />
      ) : (
        <form
          id="pg-pooler"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <FieldGroup>
            <Field data-invalid={!!errors.pool_mode}>
              <FieldLabel>{t("postgres.pooler.mode")}</FieldLabel>
              <SegmentedControl
                value={form.mode}
                onValueChange={(v) =>
                  updateForm((d) => {
                    d.mode = v;
                  })
                }
                options={modes}
              />
              <FieldDescription>{t(`postgres.pooler.modeHints.${form.mode}`)}</FieldDescription>
              {errors.pool_mode ? <FieldError>{errors.pool_mode}</FieldError> : null}
            </Field>
            <div className="flex flex-col gap-2">
              <div className="grid gap-4 sm:grid-cols-3">
                <Field data-invalid={!!errors.max_db_connections || undefined}>
                  <FieldLabel htmlFor="pgb-maxdb">{t("postgres.pooler.maxDb")}</FieldLabel>
                  <Input
                    id="pgb-maxdb"
                    value={form.maxDb}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.maxDb = e.target.value;
                      })
                    }
                    inputMode="numeric"
                    className="tabular-nums"
                  />
                </Field>
                <Field data-invalid={!!errors.default_pool_size || undefined}>
                  <FieldLabel htmlFor="pgb-size">{t("postgres.pooler.poolSize")}</FieldLabel>
                  <Input
                    id="pgb-size"
                    value={form.poolSize}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.poolSize = e.target.value;
                      })
                    }
                    inputMode="numeric"
                    className="tabular-nums"
                  />
                </Field>
                <Field data-invalid={!!errors.max_client_conn || undefined}>
                  <FieldLabel htmlFor="pgb-clients">{t("postgres.pooler.maxClient")}</FieldLabel>
                  <Input
                    id="pgb-clients"
                    value={form.maxClient}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.maxClient = e.target.value;
                      })
                    }
                    inputMode="numeric"
                    className="tabular-nums"
                  />
                </Field>
              </div>
              {errors.max_db_connections || errors.default_pool_size || errors.max_client_conn ? (
                <FieldError>
                  {errors.max_db_connections || errors.default_pool_size || errors.max_client_conn}
                </FieldError>
              ) : (
                <FieldDescription>
                  {pooler?.budget === undefined
                    ? t("postgres.pooler.limitsNoServer")
                    : t("postgres.pooler.limitsHint", {
                        budget: pooler.budget,
                      })}
                </FieldDescription>
              )}
            </div>
            <Field>
              <FieldLabel>{t("postgres.pooler.databases")}</FieldLabel>
              {form.databases.map((d, i) => (
                <div key={i} className="grid grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] gap-2">
                  <Select
                    value={d.name}
                    onValueChange={(v) =>
                      updateForm((f) => {
                        f.databases[i]!.name = v;
                      })
                    }
                  >
                    <SelectTrigger className="w-full font-mono">
                      <SelectValue placeholder={t("postgres.pooler.pickDatabase")} />
                    </SelectTrigger>
                    <SelectContent>
                      {choices(d.name).map((n) => (
                        <SelectItem key={n} value={n} className="font-mono">
                          {n}
                        </SelectItem>
                      ))}
                      {d.name && !choices(d.name).includes(d.name) ? (
                        <SelectItem value={d.name} className="font-mono">
                          {d.name}
                        </SelectItem>
                      ) : null}
                    </SelectContent>
                  </Select>
                  <Select
                    value={d.mode}
                    onValueChange={(v) =>
                      updateForm((f) => {
                        f.databases[i]!.mode = v as PoolMode;
                      })
                    }
                  >
                    <SelectTrigger className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {modes.map((m) => (
                        <SelectItem key={m.value} value={m.value}>
                          {m.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={t("common.delete")}
                    onClick={() => {
                      updateForm((f) => {
                        f.databases.splice(i, 1);
                      });
                    }}
                  >
                    <Trash2 />
                  </Button>
                </div>
              ))}
              <div>
                <Button
                  type="button"
                  variant="outline"
                  disabled={!choices("").length}
                  onClick={addDatabase}
                >
                  <Plus />
                  {t("postgres.pooler.addDatabase")}
                </Button>
              </div>
              {Object.keys(errors).some((k) => k.startsWith("databases")) ? (
                <FieldError>
                  {Object.entries(errors).find(([k]) => k.startsWith("databases"))?.[1]}
                </FieldError>
              ) : (
                <FieldDescription>{t("postgres.pooler.databasesHint")}</FieldDescription>
              )}
            </Field>
          </FieldGroup>
          {message ? <ErrorAlert className="mt-4">{message}</ErrorAlert> : null}
        </form>
      )}
    </PgSettingsForm>
  );
}
