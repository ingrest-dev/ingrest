import { useTranslation } from "react-i18next";
import { RouterLink } from "@/lib/nav";
import FormActions from "@/components/FormActions";
import { useImmer } from "use-immer";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { CircleCheck, CircleX, ExternalLink } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { setLogStorage, type LogStorageInput } from "@/api/gen";
import PasswordInput from "@/components/PasswordInput";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Spinner } from "@/components/kit/spinner";
import { formatDateTime } from "@/composables/datetime";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { currentLocale } from "@/i18n";

type Mode = LogStorageInput["mode"];
type Auth = "none" | "basic" | "bearer";
type Source = NonNullable<LogStorageInput["sources"]>[number];
type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function LogStorageSheet({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const allSources: Source[] = ["web", "web_err", "container", "system", "panel", "security"];
  const storage = useQuery({
    ...queries.logStorage(),
    enabled: open,
    refetchInterval: () => (open ? 5000 : false),
  });
  const installs = useQuery({
    ...queries.libraryInstalls(),
    enabled: open,
  });
  const victoria = (installs.data ?? []).filter((i) => i.slug === "victorialogs");
  const [form, updateForm] = useImmer({
    mode: "off" as Mode,
    installId: "",
    url: "",
    auth: "none" as Auth,
    username: "",
    secret: "",
    sources: [...allSources] as Source[],
    skipUnits: [] as string[],
  });
  const { busy, errors, message, run, clear } = useSubmit({
    known: ["install_id", "url", "username", "secret", "sources", "skip_units"],
  });
  const [loaded, setLoaded] = useState(false);
  const [prevOpen, setPrevOpen] = useState(open);
  let isLoaded = loaded;
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) {
      isLoaded = false;
      setLoaded(false);
    }
  }
  const stored = storage.data;
  if (open && stored && !isLoaded) {
    setLoaded(true);
    updateForm((d) => {
      Object.assign(d, {
        mode: stored.mode,
        installId: stored.install_id ?? "",
        url: stored.url ?? "",
        auth: (stored.auth || "none") as Auth,
        username: stored.username ?? "",
        secret: "",
        sources: allSources.filter((x) => stored.sources.includes(x)),
        skipUnits: [...(stored.skip_units ?? [])],
      });
    });
    clear();
  }
  if (form.mode === "library" && !form.installId && victoria.length === 1) {
    const only = victoria[0]!.id;
    updateForm((d) => {
      d.installId = only;
    });
  }
  const modeOptions = (["off", "library", "external"] as const).map((m) => ({
    value: m,
    label: t(`logs.storage.modes.${m}`),
  }));
  const authOptions = (["none", "basic", "bearer"] as const).map((a) => ({
    value: a,
    label: t(`logs.storage.auths.${a}`),
  }));
  const keepSecret =
    storage.data?.mode === "external" &&
    storage.data.has_secret &&
    storage.data.auth === form.auth &&
    (storage.data.url ?? "") === form.url.trim().replace(/\/+$/, "") &&
    (form.auth !== "basic" || (storage.data.username ?? "") === form.username);
  const status = storage.data?.mode !== "off" ? storage.data : undefined;
  const shippers = Object.fromEntries((status?.shippers ?? []).map((s) => [s.source, s]));
  function toggleSource(s: Source, on: boolean | "indeterminate") {
    updateForm((d) => {
      d.sources =
        on === true
          ? allSources.filter((x) => x === s || d.sources.includes(x))
          : d.sources.filter((x) => x !== s);
    });
  }
  function body(): LogStorageInput {
    const b: LogStorageInput = {
      mode: form.mode,
      sources: form.sources.length === allSources.length ? undefined : form.sources,
      skip_units: form.skipUnits,
    };
    if (form.mode === "library") b.install_id = form.installId;
    if (form.mode === "external") {
      Object.assign(b, {
        url: form.url.trim(),
        auth: form.auth,
      });
      if (form.auth === "basic") b.username = form.username.trim();
      if (form.auth !== "none" && form.secret) b.secret = form.secret;
    }
    return b;
  }
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() =>
        setLogStorage({
          body: body(),
        }),
      );
      qc.setQueryData(queries.logStorage().queryKey, data);
      void qc.invalidateQueries({
        queryKey: ["logs"],
      });
      notifySuccess(data.mode === "off" ? t("logs.storage.disabled") : t("logs.storage.saved"));
      onOpenChange?.(false);
    });
  }
  const when = (iso?: string) =>
    iso
      ? formatDateTime(iso, {
          year: false,
        })
      : "—";
  const num = (n: number) => n.toLocaleString(currentLocale());
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>{t("logs.storage.title")}</SheetTitle>
          <SheetDescription>{t("logs.storage.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          {storage.isPending ? (
            <div className="text-muted-foreground flex items-center justify-center gap-2 py-10">
              <Spinner />
              {t("common.loading")}
            </div>
          ) : (
            <form
              id="log-storage"
              onSubmit={(e) => {
                e.preventDefault();
                void submit();
              }}
            >
              <SheetSection>
                <SegmentedControl
                  value={form.mode}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.mode = v;
                    })
                  }
                  options={modeOptions}
                />
                {form.mode !== "off" ? (
                  <FieldGroup>
                    {form.mode === "library" ? (
                      <Field data-invalid={!!errors.install_id}>
                        <FieldLabel>{t("logs.storage.install")}</FieldLabel>
                        {victoria.length ? (
                          <Select
                            value={form.installId}
                            onValueChange={(v) =>
                              updateForm((d) => {
                                d.installId = v;
                              })
                            }
                          >
                            <SelectTrigger className="w-full">
                              <SelectValue placeholder={t("logs.storage.pickInstall")} />
                            </SelectTrigger>
                            <SelectContent>
                              {victoria.map((i) => (
                                <SelectItem
                                  key={i.id}
                                  value={i.id}
                                  hint={`${i.version} · 127.0.0.1:${i.port}`}
                                >
                                  {i.name}
                                </SelectItem>
                              ))}
                            </SelectContent>
                          </Select>
                        ) : null}
                        <FieldDescription>
                          {!victoria.length ? t("logs.storage.noInstall") : null}
                          <RouterLink
                            to={{
                              path: "/library",
                              query: {
                                app: "builtin/victorialogs",
                              },
                            }}
                            className="inline-flex items-center gap-1 underline underline-offset-2"
                          >
                            {t("logs.storage.installApp")}
                            <ExternalLink className="size-3" />
                          </RouterLink>
                        </FieldDescription>
                        {errors.install_id ? <FieldError>{errors.install_id}</FieldError> : null}
                      </Field>
                    ) : (
                      <>
                        <Field data-invalid={!!errors.url}>
                          <FieldLabel htmlFor="ls-url">URL</FieldLabel>
                          <Input
                            className="font-mono"
                            id="ls-url"
                            value={form.url}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.url = e.target.value;
                              })
                            }
                            placeholder="https://logs.example.com"
                            autoComplete="off"
                          />
                          <FieldDescription>{t("logs.storage.urlHint")}</FieldDescription>
                          {errors.url ? <FieldError>{errors.url}</FieldError> : null}
                        </Field>
                        <Field>
                          <FieldLabel>{t("logs.storage.auth")}</FieldLabel>
                          <SegmentedControl
                            value={form.auth}
                            onValueChange={(v) =>
                              updateForm((d) => {
                                d.auth = v;
                              })
                            }
                            options={authOptions}
                          />
                        </Field>
                        {form.auth !== "none" ? (
                          <div
                            className={cn([
                              "grid gap-4",
                              form.auth === "basic" && "sm:grid-cols-2",
                            ])}
                          >
                            {form.auth === "basic" ? (
                              <Field data-invalid={!!errors.username}>
                                <FieldLabel htmlFor="ls-user">
                                  {t("logs.storage.username")}
                                </FieldLabel>
                                <Input
                                  className="font-mono"
                                  id="ls-user"
                                  value={form.username}
                                  onChange={(e) =>
                                    updateForm((d) => {
                                      d.username = e.target.value;
                                    })
                                  }
                                  autoComplete="off"
                                />
                                {errors.username ? (
                                  <FieldError>{errors.username}</FieldError>
                                ) : null}
                              </Field>
                            ) : null}
                            <Field data-invalid={!!errors.secret}>
                              <FieldLabel htmlFor="ls-secret">
                                {form.auth === "basic"
                                  ? t("logs.storage.password")
                                  : t("logs.storage.token")}
                              </FieldLabel>
                              <PasswordInput
                                id="ls-secret"
                                value={form.secret}
                                onValueChange={(v) =>
                                  updateForm((d) => {
                                    d.secret = v;
                                  })
                                }
                                autoComplete="new-password"
                                placeholder={keepSecret ? t("logs.storage.keep") : ""}
                              />
                              {errors.secret ? <FieldError>{errors.secret}</FieldError> : null}
                            </Field>
                          </div>
                        ) : null}
                      </>
                    )}
                    <Field>
                      <FieldLabel>{t("logs.storage.sources")}</FieldLabel>
                      <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
                        {allSources.map((s) => (
                          <label key={s} className="flex items-center gap-2 text-sm">
                            <Checkbox
                              checked={form.sources.includes(s)}
                              onCheckedChange={(v) => toggleSource(s, v)}
                            />
                            {t(`logs.sources.${s}`)}
                          </label>
                        ))}
                      </div>
                      {errors.sources ? <FieldError>{errors.sources}</FieldError> : null}
                    </Field>
                    {form.sources.includes("system") ? (
                      <Field data-invalid={!!errors.skip_units || undefined}>
                        <FieldLabel htmlFor="ls-skip">{t("logs.storage.skipUnits")}</FieldLabel>
                        <TagsInput
                          value={form.skipUnits}
                          onValueChange={(v) =>
                            updateForm((d) => {
                              d.skipUnits = v;
                            })
                          }
                          addOnBlur={true}
                          addOnPaste={true}
                          delimiter={/[\s,]+/}
                          aria-invalid={!!errors.skip_units || undefined}
                          className="font-mono text-xs"
                        >
                          {form.skipUnits.map((u) => (
                            <TagsInputItem key={u} value={u}>
                              <TagsInputItemText />
                              <TagsInputItemDelete />
                            </TagsInputItem>
                          ))}
                          <TagsInputInput
                            id="ls-skip"
                            placeholder={
                              form.skipUnits.length ? "" : t("logs.storage.skipUnitsPlaceholder")
                            }
                            className="min-w-12 flex-1"
                          />
                        </TagsInput>
                        <FieldDescription>{t("logs.storage.skipUnitsHint")}</FieldDescription>
                        {errors.skip_units ? <FieldError>{errors.skip_units}</FieldError> : null}
                      </Field>
                    ) : null}
                  </FieldGroup>
                ) : (
                  <p className="text-muted-foreground text-sm">{t("logs.storage.offHint")}</p>
                )}
                {message ? <ErrorAlert>{message}</ErrorAlert> : null}
              </SheetSection>
              {status ? (
                <SheetSection>
                  <div className="flex flex-col gap-3 rounded-lg border p-4">
                    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                      <span
                        className={cn([
                          "flex items-center gap-1.5 font-medium",
                          status.healthy ? "text-success" : "text-destructive-fg",
                        ])}
                      >
                        <Dynamic is={status.healthy ? CircleCheck : CircleX} className="size-3.5" />
                        {status.healthy ? t("logs.storage.healthy") : t("logs.storage.unhealthy")}
                      </span>
                      {status.endpoint ? (
                        <span className="text-muted-foreground font-mono text-xs">
                          {status.endpoint}
                        </span>
                      ) : null}
                      {status.since ? (
                        <span className="text-muted-foreground ml-auto text-xs">
                          {t("logs.storage.since", {
                            at: when(status.since),
                          })}
                        </span>
                      ) : null}
                    </div>
                    {status.error ? (
                      <p className="text-destructive-fg font-mono text-xs break-words">
                        {status.error}
                      </p>
                    ) : null}
                    {status.shippers.length ? (
                      <div className="overflow-x-auto">
                        <table className="w-full text-xs">
                          <thead className="text-muted-foreground text-left text-xs">
                            <tr>
                              <th className="py-1 pr-3 font-normal">
                                {t("logs.storage.col.source")}
                              </th>
                              <th className="py-1 pr-3 text-right font-normal">
                                {t("logs.storage.col.shipped")}
                              </th>
                              <th className="py-1 font-normal">{t("logs.storage.col.last")}</th>
                            </tr>
                          </thead>
                          <tbody>
                            {allSources
                              .filter((x) => shippers[x])
                              .map((s) => (
                                <tr key={s} className="border-t">
                                  <td className="py-1.5 pr-3">{t(`logs.sources.${s}`)}</td>
                                  <td className="py-1.5 pr-3 text-right tabular-nums">
                                    {num(shippers[s]!.shipped)}
                                  </td>
                                  <td className="py-1.5">
                                    {shippers[s]!.error ? (
                                      <span className="text-destructive-fg font-mono text-xs break-words">
                                        {shippers[s]!.error}
                                      </span>
                                    ) : (
                                      <span className="text-muted-foreground tabular-nums">
                                        {when(shippers[s]!.last)}
                                      </span>
                                    )}
                                    {shippers[s]!.gaps ? (
                                      <span className="text-warning-fg ml-2 text-xs">
                                        {t("logs.storage.gaps", { n: num(shippers[s]!.gaps) })}
                                      </span>
                                    ) : null}
                                  </td>
                                </tr>
                              ))}
                          </tbody>
                        </table>
                      </div>
                    ) : null}
                  </div>
                </SheetSection>
              ) : null}
            </form>
          )}
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="log-storage"
            busy={busy}
            disabled={storage.isPending}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
