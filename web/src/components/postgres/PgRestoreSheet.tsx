import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import SearchSelect from "@/components/SearchSelect";
import { TriangleAlert } from "lucide-react";
import { restorePgDatabase, type PgDatabase, type PgDump, type PgRole } from "@/api/gen";
import JobLog from "@/components/JobLog";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { formatDate } from "@/composables/datetime";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { formatBytes } from "./pg";

type Props = {
  instanceId: string;
  dumps: PgDump[];
  databases: PgDatabase[];
  roles: PgRole[];
  database?: string;
  dump?: string;
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function PgRestoreSheet({
  instanceId,
  dumps,
  databases,
  roles,
  database = "",
  dump = "",
  open = false,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const ready = dumps.filter((d) => d.status === "succeeded");
  const targets = databases.filter((d) => !d.system);
  const owners = roles.filter((r) => r.login);
  const dumpOptions = ready.map((d) => ({
    value: d.id,
    label: d.file,
    hint: `${formatBytes(d.size)} · ${formatDate(d.created_at)}`,
  }));
  const named = (
    list: {
      name: string;
    }[],
  ) =>
    list.map((x) => ({
      value: x.name,
      label: x.name,
    }));
  const [form, updateForm] = useImmer({
    source: "dump" as "dump" | "path",
    dump: "",
    path: "",
    mode: "clean" as "clean" | "new",
    database: "",
    name: "",
    owner: "",
  });
  const { busy, errors, message, run, clear } = useSubmit();
  const [jobId, setJobId] = useState<string>();
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      const first = dump || ready.find((d) => d.database === database)?.id || ready[0]?.id || "";
      const db = database || ready.find((d) => d.id === first)?.database || targets[0]?.name || "";
      updateForm({
        source: ready.length ? "dump" : "path",
        dump: first,
        path: "",
        mode: targets.some((d) => d.name === db) ? "clean" : "new",
        database: db,
        name: "",
        owner: "",
      });
      clear();
      setJobId(undefined);
    }
  }
  function pickDump(id: string) {
    const picked = database ? undefined : ready.find((x) => x.id === id);
    updateForm((d) => {
      d.dump = id;
      if (picked && targets.some((x) => x.name === picked.database)) d.database = picked.database;
    });
  }
  const sourceOptions = [
    {
      value: "dump" as const,
      label: t("postgres.restore.fromDump"),
    },
    {
      value: "path" as const,
      label: t("postgres.restore.fromPath"),
    },
  ];
  const modeOptions = [
    {
      value: "clean" as const,
      label: t("postgres.restore.modeClean"),
    },
    {
      value: "new" as const,
      label: t("postgres.restore.modeNew"),
    },
  ];
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() =>
        restorePgDatabase({
          path: {
            id: instanceId,
          },
          body: {
            dump: form.source === "dump" ? form.dump : "",
            path: form.source === "path" ? form.path.trim() : "",
            mode: form.mode,
            database: form.mode === "clean" ? form.database : form.name.trim(),
            owner: form.mode === "new" ? form.owner : "",
          },
        }),
      );
      setJobId(data.job_id);
    });
  }
  const canSubmit = (() => {
    const src = form.source === "dump" ? !!form.dump : !!form.path.trim();
    const dst = form.mode === "clean" ? !!form.database : !!form.name.trim();
    return src && dst;
  })();
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("postgres.restore.title")}</SheetTitle>
          <SheetDescription>{t("postgres.restore.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          {jobId ? (
            <JobLog jobId={jobId} maxHeight="320px" />
          ) : (
            <form
              id="pg-restore"
              className="flex flex-col gap-4"
              onSubmit={(e) => {
                e.preventDefault();
                void submit();
              }}
            >
              <FieldGroup>
                <Field data-invalid={!!errors.dump || !!errors.path}>
                  <FieldLabel>{t("postgres.restore.source")}</FieldLabel>
                  <SegmentedControl
                    value={form.source}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.source = v;
                      })
                    }
                    options={sourceOptions}
                  />
                  {form.source === "dump" && ready.length ? (
                    <SearchSelect
                      value={form.dump}
                      onValueChange={pickDump}
                      mono
                      options={dumpOptions}
                      placeholder={t("postgres.restore.pickDump")}
                    />
                  ) : form.source === "dump" ? (
                    <FieldDescription>{t("postgres.restore.noDumps")}</FieldDescription>
                  ) : (
                    <>
                      <Input
                        className="font-mono"
                        value={form.path}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.path = e.target.value;
                          })
                        }
                        placeholder="/root/backup.dump"
                        autoComplete="off"
                      />
                      <FieldDescription>{t("postgres.restore.pathHint")}</FieldDescription>
                    </>
                  )}
                  {errors.dump || errors.path ? (
                    <FieldError>{errors.dump || errors.path}</FieldError>
                  ) : null}
                </Field>
                <Field data-invalid={!!errors.mode}>
                  <FieldLabel>{t("postgres.restore.mode")}</FieldLabel>
                  <SegmentedControl
                    value={form.mode}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.mode = v;
                      })
                    }
                    options={modeOptions}
                  />
                  <FieldDescription>
                    {form.mode === "clean"
                      ? t("postgres.restore.modeCleanHint")
                      : t("postgres.restore.modeNewHint")}
                  </FieldDescription>
                </Field>
                {form.mode === "clean" ? (
                  <Field data-invalid={!!errors.database}>
                    <FieldLabel>{t("postgres.restore.target")}</FieldLabel>
                    {targets.length ? (
                      <SearchSelect
                        value={form.database}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            d.database = v;
                          })
                        }
                        mono
                        options={named(targets)}
                        placeholder={t("postgres.restore.pickDatabase")}
                      />
                    ) : (
                      <FieldDescription>{t("postgres.restore.noDatabases")}</FieldDescription>
                    )}
                    {errors.database ? <FieldError>{errors.database}</FieldError> : null}
                  </Field>
                ) : (
                  <div className="grid gap-4 sm:grid-cols-2">
                    <Field data-invalid={!!errors.database}>
                      <FieldLabel htmlFor="pg-restore-name">
                        {t("postgres.restore.newName")}
                      </FieldLabel>
                      <Input
                        className="font-mono"
                        id="pg-restore-name"
                        value={form.name}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.name = e.target.value;
                          })
                        }
                        placeholder="shop_restored"
                        autoComplete="off"
                      />
                      {errors.database ? <FieldError>{errors.database}</FieldError> : null}
                    </Field>
                    <Field data-invalid={!!errors.owner}>
                      <FieldLabel>{t("postgres.db.owner")}</FieldLabel>
                      {owners.length ? (
                        <SearchSelect
                          value={form.owner}
                          onValueChange={(v) =>
                            updateForm((d) => {
                              d.owner = v;
                            })
                          }
                          mono
                          options={named(owners)}
                          placeholder={t("postgres.restore.defaultOwner")}
                        />
                      ) : (
                        <FieldDescription>{t("postgres.restore.defaultOwner")}</FieldDescription>
                      )}
                      {errors.owner ? <FieldError>{errors.owner}</FieldError> : null}
                    </Field>
                  </div>
                )}
              </FieldGroup>
              {form.mode === "clean" && form.database ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>
                    {t("postgres.restore.cleanWarn", {
                      name: form.database,
                    })}
                  </AlertDescription>
                </Alert>
              ) : null}
              {message ? <ErrorAlert>{message}</ErrorAlert> : null}
            </form>
          )}
        </SheetBody>
        <SheetFooter>
          <Button
            variant="outline"
            disabled={busy}
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {jobId ? t("common.close") : t("common.cancel")}
          </Button>
          {!jobId ? (
            <Button
              type="submit"
              form="pg-restore"
              variant={form.mode === "clean" ? "destructive" : "default"}
              disabled={busy || !canSubmit}
            >
              {busy ? <Spinner /> : null}
              {t("postgres.restore.run")}
            </Button>
          ) : null}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
