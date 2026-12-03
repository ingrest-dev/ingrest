import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { ArrowLeft, CircleAlert, ExternalLink, FlaskConical, Trash2 } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import {
  createDnsCredential,
  deleteDnsCredential,
  getJob,
  listDnsProviders,
  testDnsCredential,
  updateDnsCredential,
  type Credential,
  type DnsField,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import { initials } from "@/components/certs/cert";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { Item, ItemContent, ItemDescription, ItemMedia, ItemTitle } from "@/components/ui/item";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { describeError, fieldErrors, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { Chip } from "@/components/kit/chip";
import SearchInput from "@/components/SearchInput";

const acronyms = new Set(["API", "DNS", "URL", "ID", "TSIG", "IP", "TTL", "PAT"]);
type Props = {
  credential?: Credential | null;
  usedBy?: string[];
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSaved?: (cred: Credential) => void;
};
export default function CredentialSheet(props: Props) {
  return (
    <Sheet open={props.open} onOpenChange={props.onOpenChange}>
      <SheetContent>
        <CredentialView {...props} />
      </SheetContent>
    </Sheet>
  );
}
export function CredentialView({
  credential = null,
  usedBy = [],
  open = false,
  onOpenChange,
  onSaved,
  onBack,
}: Props & { onBack?: () => void }) {
  const { t } = useTranslation();
  const providers = useQuery({
    queryKey: ["dns-providers"],
    queryFn: async () => (await listDnsProviders()).data.items,
    enabled: open,
    staleTime: Infinity,
  });
  const [query, setQuery] = useState("");
  const [form, updateForm] = useImmer({
    provider: "",
    name: "",
    values: {} as Record<string, string>,
    zones: [] as string[],
  });
  const [foundZone, setFoundZone] = useState("");
  const { busy, errors, message, run, clear, setErrors, setMessage } = useSubmit();
  const [confirmDelete, setConfirmDelete] = useState(false);
  const removal = useSubmit();
  const editing = !!credential;
  const zoneError = Object.entries(errors).find(([k]) => k.startsWith("zones"))?.[1] ?? "";
  const provider = providers.data?.find((p) => p.code === form.provider);
  const keep = credential?.provider === form.provider ? credential.secrets_set : [];
  const filtered = (() => {
    const q = query.trim().toLowerCase();
    return (providers.data ?? []).filter(
      (p) => !q || p.name.toLowerCase().includes(q) || p.code.includes(q),
    );
  })();
  const ready =
    !!provider &&
    !!form.name.trim() &&
    provider.fields.every(
      (f) => f.optional || keep.includes(f.key) || (form.values[f.key] ?? "").trim(),
    );
  const [testDomain, setTestDomain] = useState("");
  const [testJob, setTestJob] = useState<string>();
  const [testing, setTesting] = useState(false);
  const [testError, setTestError] = useState("");
  async function runTest() {
    if (!credential || !testDomain.trim()) return;
    setTesting(true);
    setTestError("");
    setTestJob(undefined);
    setFoundZone("");
    try {
      const { data } = await testDnsCredential({
        path: {
          id: credential.id,
        },
        body: {
          domain: testDomain.trim(),
        },
      });
      setTestJob(data.job_id);
    } catch (e) {
      setTestError(describeError(e));
    } finally {
      setTesting(false);
    }
  }
  const [wasOpen, setWasOpen] = useState(false);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) reset();
  }
  function reset() {
    setTestJob(undefined);
    setTestError("");
    const c = credential;
    setQuery("");
    updateForm((d) => {
      Object.assign(d, {
        provider: c?.provider ?? "",
        name: c?.name ?? "",
        values: {
          ...c?.values,
        },
        zones: [...(c?.zones ?? [])],
      });
    });
    setFoundZone("");
    clear();
  }
  function pick(code: string, name: string) {
    updateForm((d) => {
      d.provider = code;
      d.values = {};
      if (!d.name.trim()) d.name = name;
    });
  }
  function label(f: DnsField, fields: DnsField[]) {
    const prefix =
      fields.every((x) => x.key.split("_")[0] === f.key.split("_")[0]) && fields.length > 0
        ? f.key.split("_")[0] + "_"
        : "";
    const words = f.key.slice(prefix.length).split("_").filter(Boolean);
    return (
      words
        .map((w, i) =>
          acronyms.has(w) ? w : i === 0 ? w[0] + w.slice(1).toLowerCase() : w.toLowerCase(),
        )
        .join(" ") || f.key
    );
  }
  async function save() {
    if (!ready) return;
    const values = Object.fromEntries(
      (provider?.fields ?? [])
        .map((f) => [f.key, (form.values[f.key] ?? "").trim()])
        .filter(([, v]) => v),
    );
    const body = {
      name: form.name.trim(),
      provider: form.provider,
      values,
      zones: form.zones,
    };
    await run(
      async () => {
        const { data } = await withSudo(() =>
          credential
            ? updateDnsCredential({
                path: {
                  id: credential.id,
                },
                body,
              })
            : createDnsCredential({
                body,
              }),
        );
        notifySuccess(editing ? t("certs.dns.updated") : t("certs.dns.connected"));
        onOpenChange?.(false);
        onSaved?.(data);
      },
      (e) => {
        const fe = fieldErrors(e);
        setErrors(fe.fields);
        setMessage(
          fe.message ||
            (Object.keys(fe.fields).some((k) => k !== "name")
              ? Object.values(fe.fields).join("\n")
              : ""),
        );
        return true;
      },
    );
  }
  async function remove() {
    if (!credential) return;
    await removal.run(
      async () => {
        await withSudo(() =>
          deleteDnsCredential({
            path: {
              id: credential!.id,
            },
          }),
        );
        notifySuccess(
          t("certs.dns.deleted", {
            name: credential.name,
          }),
        );
        setConfirmDelete(false);
        onOpenChange?.(false);
      },
      (e) => {
        removal.setMessage(describeError(e));
        return true;
      },
    );
  }
  return (
    <>
      <SheetHeader className="flex-row items-start gap-3">
        {((provider && !editing) || onBack) && (
          <Button
            variant="outline"
            size="icon"
            title={t("common.back")}
            onClick={() => {
              if (provider && !editing)
                updateForm((d) => {
                  d.provider = "";
                });
              else onBack?.();
            }}
            className="shrink-0"
          >
            <ArrowLeft />
          </Button>
        )}
        <div className="flex min-w-0 flex-col gap-1">
          <SheetTitle>{provider ? provider.name : t("certs.dns.connectTitle")}</SheetTitle>
          <SheetDescription>
            {editing
              ? t("certs.dns.editHint")
              : provider
                ? t("certs.dns.fieldsHint")
                : t("certs.dns.pickHint")}
          </SheetDescription>
        </div>
      </SheetHeader>
      <SheetBody className="gap-4 p-5">
        {!provider ? (
          <>
            <SearchInput
              value={query}
              onValueChange={setQuery}
              placeholder={t("certs.dns.search")}
              autoFocus
            />
            {providers.isPending ? (
              <div className="grid grid-cols-2 gap-2">
                {Array.from({ length: 8 }, (_, i) => i + 1).map((i) => (
                  <Skeleton key={i} className="h-14" />
                ))}
              </div>
            ) : providers.isError ? (
              <p className="text-destructive text-sm">{describeError(providers.error)}</p>
            ) : !filtered.length ? (
              <EmptyRow>{t("common.empty")}</EmptyRow>
            ) : (
              <div className="grid grid-cols-[repeat(auto-fill,minmax(160px,1fr))] gap-2">
                {filtered.map((p) => (
                  <Item
                    key={p.code}
                    variant="outline"
                    size="sm"
                    className="hover:bg-muted/50 hover:border-input flex-nowrap p-2.5 text-left"
                    render={
                      <button
                        type="button"
                        onClick={() => {
                          pick(p.code, p.name);
                        }}
                      />
                    }
                  >
                    <ItemMedia variant="icon" className="text-xs font-semibold">
                      {initials(p.name)}
                    </ItemMedia>
                    <ItemContent className="min-w-0 gap-0">
                      <ItemTitle className="block w-full truncate text-xs">{p.name}</ItemTitle>
                      <ItemDescription className="truncate font-mono text-xs">
                        {p.code}
                      </ItemDescription>
                    </ItemContent>
                  </Item>
                ))}
              </div>
            )}
          </>
        ) : (
          <form
            id="dns-form"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <FieldGroup className="gap-5">
              {provider.docs && (
                <a
                  href={provider.docs}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-muted-foreground hover:text-foreground inline-flex items-center gap-1.5 self-start text-xs underline-offset-4 hover:underline"
                >
                  {t("certs.dns.docs")}
                  <ExternalLink className="size-3" />
                </a>
              )}
              {provider.fields.map((f) => (
                <Field key={f.key} data-invalid={!!errors[`values.${f.key}`] || undefined}>
                  <FieldLabel htmlFor={`dns-${f.key}`}>
                    {label(f, provider.fields)}
                    {f.optional && (
                      <span className="text-muted-foreground font-normal">
                        {"· "}
                        {t("certs.dns.optional")}
                      </span>
                    )}
                  </FieldLabel>
                  <Input
                    className="font-mono"
                    id={`dns-${f.key}`}
                    value={form.values[f.key]}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.values[f.key] = e.target.value;
                      })
                    }
                    type={f.secret ? "password" : "text"}
                    autoComplete="off"
                    spellCheck="false"
                    placeholder={keep.includes(f.key) ? t("certs.dns.secretKeep") : ""}
                  />
                  <FieldDescription className="font-mono text-xs">{f.key}</FieldDescription>
                  {errors[`values.${f.key}`] && (
                    <FieldError>{errors[`values.${f.key}`]}</FieldError>
                  )}
                </Field>
              ))}
              <Field data-invalid={!!errors.name || undefined}>
                <FieldLabel htmlFor="dns-name">{t("common.name")}</FieldLabel>
                <Input
                  id="dns-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  maxLength={64}
                />
                {errors.name && <FieldError>{errors.name}</FieldError>}
              </Field>
              <Field data-invalid={!!zoneError || undefined}>
                <FieldLabel>{t("certs.dns.zones")}</FieldLabel>
                <TagsInput
                  value={form.zones}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.zones = [
                        ...new Set(
                          v.map((z) => z.trim().toLowerCase().replace(/\.$/, "")).filter(Boolean),
                        ),
                      ];
                    })
                  }
                  addOnBlur
                  addOnPaste
                >
                  {form.zones.map((z) => (
                    <TagsInputItem key={z} value={z}>
                      <TagsInputItemText className="font-mono" />
                      <TagsInputItemDelete />
                    </TagsInputItem>
                  ))}
                  <TagsInputInput
                    placeholder="example.com"
                    spellCheck="false"
                    aria-label={t("certs.dns.zones")}
                  />
                </TagsInput>
                <FieldDescription>{t("certs.dns.zonesHint")}</FieldDescription>
                {zoneError && <FieldError>{zoneError}</FieldError>}
              </Field>
              <p className="text-muted-foreground text-sm">{t("certs.dns.encrypted")}</p>
              {editing && (
                <div className="flex min-w-0 flex-col gap-3 rounded-lg border p-4">
                  <div className="flex flex-col gap-1">
                    <span className="flex items-center gap-2 text-sm font-medium">
                      <FlaskConical className="size-4" />
                      {t("certs.dns.test.title")}
                    </span>
                    <span className="text-muted-foreground text-sm text-pretty">
                      {t("certs.dns.test.hint")}
                    </span>
                  </div>
                  <div className="flex gap-2">
                    <Input
                      value={testDomain}
                      onChange={(e) => setTestDomain(e.target.value)}
                      placeholder="example.com"
                      spellCheck="false"
                      onKeyDown={(e) => {
                        if (e.key !== "Enter") return;
                        e.preventDefault();
                        void runTest();
                      }}
                      className="min-w-0 flex-1 font-mono"
                    />
                    <Button
                      type="button"
                      variant="outline"
                      disabled={testing || !testDomain.trim()}
                      onClick={runTest}
                    >
                      {testing && <Spinner />}
                      {t("certs.dns.test.run")}
                    </Button>
                  </div>
                  {testError && <p className="text-destructive-fg text-sm">{testError}</p>}
                  {testJob && (
                    <JobLog
                      jobId={testJob}
                      maxHeight="220px"
                      className="min-w-0"
                      onFinished={(status) => {
                        if (status !== "succeeded") return;
                        const id = testJob;
                        void getJob({ path: { id } })
                          .then(({ data }) => {
                            const zone = (data.result as { zone?: string } | undefined)?.zone ?? "";
                            setFoundZone(zone);
                          })
                          .catch(() => setFoundZone(""));
                      }}
                    />
                  )}
                  {foundZone && !form.zones.includes(foundZone) && (
                    <div className="flex flex-wrap items-center gap-2 text-xs">
                      <span className="text-muted-foreground">
                        {t("certs.dns.test.zoneFound", { zone: foundZone })}
                      </span>
                      <Chip
                        onClick={() =>
                          updateForm((d) => {
                            d.zones = [...d.zones, foundZone];
                          })
                        }
                      >
                        {t("certs.dns.test.addZone")}
                      </Chip>
                    </div>
                  )}
                </div>
              )}
              {message && <ErrorAlert>{message}</ErrorAlert>}
            </FieldGroup>
          </form>
        )}
      </SheetBody>
      {provider && (
        <SheetFooter>
          {editing && (
            <Button
              variant="destructive"
              onClick={() => {
                setConfirmDelete(true);
              }}
              className="mr-auto"
            >
              <Trash2 />
              {t("common.delete")}
            </Button>
          )}
          <Button
            variant="outline"
            onClick={() => {
              onOpenChange?.(false);
            }}
            className={cn(!editing && "ml-auto")}
          >
            {t("common.cancel")}
          </Button>
          <Button type="submit" form="dns-form" disabled={busy || !ready}>
            {busy && <Spinner />}
            {t("common.save")}
          </Button>
        </SheetFooter>
      )}
      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={t("certs.dns.deleteTitle")}
        message={t("certs.dns.deleteConfirm", {
          name: credential?.name ?? "",
        })}
        items={
          usedBy.length
            ? [
                {
                  icon: CircleAlert,
                  text: t("certs.dns.usedBy", {
                    list: usedBy.join(", "),
                  }),
                },
              ]
            : undefined
        }
        busy={removal.busy}
        error={removal.message}
        onConfirm={remove}
      />
    </>
  );
}
