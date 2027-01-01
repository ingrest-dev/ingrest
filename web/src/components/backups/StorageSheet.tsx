import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Dynamic } from "@/lib/dynamic";
import { CircleAlert, CircleCheck, CircleX, Copy, ExternalLink } from "lucide-react";
import {
  createBackupStorage,
  testBackupStorage,
  testStoredBackupStorage,
  updateBackupStorage,
  type BackupStorage,
  type BackupStorageInput,
  type BackupStorageProtection,
  type BackupStorageProvider,
} from "@/api/gen";
import PasswordInput from "@/components/PasswordInput";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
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
import { Spinner } from "@/components/kit/spinner";
import { Textarea } from "@/components/ui/textarea";
import { Switch } from "@/components/ui/switch";
import { copyText, describeError, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import type { StorageKind } from "./backups";
import ProviderPicker, { providerHint, providerLimits } from "./ProviderPicker";
import RcloneFields from "./RcloneFields";
import SettingRow from "@/components/SettingRow";
import ConnectStep, { type Connection } from "./ConnectStep";
import { ProtectionResult, ProtectionSetup } from "./StorageProtection";

function sentence(s: string) {
  return s && !/[.!?]$/.test(s) ? `${s}.` : s;
}

const presetFields = {
  endpoint: "endpoint",
  region: "region",
  port: "port",
  host: "host",
  user: "user",
} as const;

type Props = {
  storage?: BackupStorage | null;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSaved?: (storage: BackupStorage) => void;
};
export default function StorageSheet({
  storage = null,
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const providers = useQuery(queries.backupProviders());
  const [form, updateForm] = useImmer({
    kind: "s3" as Exclude<StorageKind, "device">,
    provider: "s3",
    options: {} as Record<string, string>,
    secrets: {} as Record<string, string>,
    encrypt: false,
    vhost: false,
    protected: false,
    name: "",
    path: "",
    endpoint: "",
    bucket: "",
    region: "",
    host: "",
    port: "",
    user: "",
    accessKey: "",
    secretKey: "",
    password: "",
    privateKey: "",
  });
  const { busy, errors, message, run, fail, clear, setErrors } = useSubmit();
  const [testing, setTesting] = useState(false);
  const [test, setTest] = useState<{
    ok: boolean;
    error?: string;
    protection?: BackupStorageProtection;
  } | null>(null);
  const [created, setCreated] = useState<BackupStorage | null>(null);
  const [connection, setConnection] = useState<Connection | null>(null);
  const editing = !!storage;
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      const s = storage;
      updateForm((d) => {
        Object.assign(d, {
          kind: s?.kind ?? "s3",
          provider: s?.provider ?? "s3",
          options: { ...s?.options },
          secrets: {},
          encrypt: s?.encrypt ?? false,
          vhost: s?.virtual_host ?? false,
          protected: s?.protected ?? false,
          name: s?.name ?? "",
          path: s?.path ?? "",
          endpoint: s?.endpoint ?? "",
          bucket: s?.bucket ?? "",
          region: s?.region ?? "",
          host: s?.host ?? "",
          port: s?.port ? String(s.port) : "",
          user: s?.user ?? "",
          accessKey: "",
          secretKey: "",
          password: "",
          privateKey: "",
        });
      });
      clear();
      setTest(null);
      setCreated(null);
      setConnection(null);
    }
  }
  const [testedForm, setTestedForm] = useState(form);
  if (testedForm !== form) {
    setTestedForm(form);
    setTest(null);
  }
  const provider = providers.data?.find((p) => p.id === form.provider);
  const moved = !!provider?.fields?.some(
    (f) => f.location && (form.options[f.name] ?? "").trim() !== (storage?.options?.[f.name] ?? ""),
  );
  const stored = editing && !moved ? (storage?.secret_options ?? []) : [];
  const accountKey = JSON.stringify([
    form.provider,
    provider?.fields?.filter((f) => f.location).map((f) => (form.options[f.name] ?? "").trim()),
    Object.entries(form.secrets)
      .filter(([, v]) => v)
      .sort(([a], [b]) => a.localeCompare(b)),
  ]);
  const accountChanged = moved || Object.values(form.secrets).some(Boolean);
  const session = connection?.key === accountKey ? connection.session : undefined;
  function pick(p: BackupStorageProvider) {
    updateForm((d) => {
      const prev = providers.data?.find((x) => x.id === d.provider);
      for (const [k, field] of Object.entries(presetFields)) {
        const old = prev?.preset?.[k] ?? "";
        if (d[field] === old || p.kind !== d.kind) d[field] = p.preset?.[k] ?? "";
      }
      const same = p.kind === d.kind && p.backend === prev?.backend;
      const names = new Set(same ? p.fields?.map((f) => f.name) : []);
      const keep = (m: Record<string, string>) =>
        Object.fromEntries(Object.entries(m).filter(([k]) => names.has(k)));
      d.options = keep(d.options);
      d.secrets = keep(d.secrets);
      d.kind = p.kind;
      d.provider = p.id;
      d.encrypt = p.encrypt;
      d.vhost = false;
      d.protected = d.protected && p.features.protection;
    });
  }
  function body(): BackupStorageInput {
    const b: BackupStorageInput = {
      name: form.name.trim() || defaultName(),
      kind: form.kind,
      provider: form.provider,
    };
    switch (form.kind) {
      case "rclone": {
        b.path = form.path.trim();
        b.options = Object.fromEntries(
          Object.entries(form.options)
            .map(([k, v]) => [k, v.trim()])
            .filter(([, v]) => v),
        );
        const secrets = Object.fromEntries(Object.entries(form.secrets).filter(([, v]) => v));
        if (Object.keys(secrets).length) b.secret_options = secrets;
        if (!editing) b.encrypt = form.encrypt;
        if (session) b.connect = session;
        break;
      }
      case "local":
        b.path = form.path.trim();
        break;
      case "s3":
        Object.assign(b, {
          endpoint: form.endpoint.trim(),
          bucket: form.bucket.trim(),
          region: form.region.trim(),
          virtual_host: form.vhost,
          protected: form.protected,
        });
        if (!editing || form.accessKey) b.access_key = form.accessKey.trim();
        if (!editing || form.secretKey) b.secret_key = form.secretKey;
        break;
      case "sftp":
        Object.assign(b, {
          host: form.host.trim(),
          port: Number(form.port) || 0,
          user: form.user.trim(),
          path: form.path.trim(),
        });
        if (form.privateKey.trim()) b.private_key = form.privateKey;
        break;
      case "rest":
        Object.assign(b, {
          endpoint: form.endpoint.trim(),
          path: form.path.trim(),
          user: form.user.trim(),
        });
        if (!editing || form.password) b.password = form.password;
        break;
    }
    return b;
  }
  function defaultName() {
    switch (form.kind) {
      case "rclone":
        return provider?.name ?? "rclone";
      case "local":
        return t("backups.storage.kinds.local");
      case "sftp":
        return form.host.trim() ? `SFTP · ${form.host.trim()}` : "SFTP";
      case "s3":
        return form.bucket.trim().split("/")[0] || "S3";
      default:
        return "REST";
    }
  }
  async function runTest() {
    setTesting(true);
    clear();
    try {
      const { data } = editing
        ? await testStoredBackupStorage({
            path: {
              id: storage!.id,
            },
            body: body(),
          })
        : await testBackupStorage({
            body: body(),
          });
      setTest(data);
    } catch (err) {
      fail(err);
    } finally {
      setTesting(false);
    }
  }
  async function submit() {
    if (testing) return;
    await run(async () => {
      const { data } = editing
        ? await withSudo(() =>
            updateBackupStorage({
              path: {
                id: storage!.id,
              },
              body: body(),
            }),
          )
        : await withSudo(() =>
            createBackupStorage({
              body: body(),
            }),
          );
      setConnection(null);
      onSaved?.(data);
      notifySuccess(
        editing
          ? t("backups.storage.saved", {
              name: data.name,
            })
          : t("backups.storage.created", {
              name: data.name,
            }),
      );
      if (!editing && data.kind === "sftp" && !form.privateKey.trim()) setCreated(data);
      else onOpenChange?.(false);
    });
  }
  const showTarget = created ?? (editing && storage?.kind === "sftp" ? storage : null);
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>
            {created
              ? t("backups.storage.keyTitle")
              : editing
                ? t("backups.storage.editTitle", {
                    name: storage?.name ?? "",
                  })
                : t("backups.storage.createTitle")}
          </SheetTitle>
          <SheetDescription>
            {created
              ? t("backups.storage.keyHint", {
                  user: created.user ?? "",
                  host: created.host ?? "",
                })
              : t("backups.storage.hint")}
          </SheetDescription>
        </SheetHeader>
        {created ? (
          <>
            <SheetBody className="gap-4 p-5">
              <div className="bg-muted relative rounded-md border p-3 pr-10 font-mono text-xs break-all">
                {created.public_key}{" "}
                <Button
                  variant="ghost"
                  size="icon"
                  aria-label={t("common.copy")}
                  onClick={() => {
                    void copyText(created.public_key ?? "");
                  }}
                  className="absolute top-1.5 right-1.5"
                >
                  <Copy />
                </Button>
              </div>
            </SheetBody>
            <SheetFooter>
              <Button
                onClick={() => {
                  onOpenChange?.(false);
                }}
              >
                {t("common.close")}
              </Button>
            </SheetFooter>
          </>
        ) : (
          <>
            <SheetBody>
              <form
                id="backup-storage"
                onSubmit={(e) => {
                  e.preventDefault();
                  void submit();
                }}
              >
                <SheetSection>
                  <Field data-invalid={!!errors.provider || undefined}>
                    <FieldLabel htmlFor="bs-provider">{t("backups.providers.label")}</FieldLabel>
                    <ProviderPicker
                      id="bs-provider"
                      providers={providers.data ?? []}
                      value={form.provider}
                      disabled={editing || !providers.data}
                      onValueChange={(id) => {
                        const p = providers.data?.find((x) => x.id === id);
                        if (p) pick(p);
                      }}
                    />
                    {providers.isError ? (
                      <ErrorAlert>{describeError(providers.error)}</ErrorAlert>
                    ) : null}
                    {provider ? (
                      <FieldDescription>
                        {[
                          sentence(providerHint(provider)),
                          providerLimits(provider),
                          provider.serial ? t("backups.providers.serial") : "",
                          editing ? t("backups.providers.fixed") : "",
                        ]
                          .filter(Boolean)
                          .join(" ")}
                        {provider.docs ? (
                          <>
                            {" "}
                            <a
                              href={provider.docs}
                              target="_blank"
                              rel="noopener noreferrer"
                              className="inline-flex items-center gap-1"
                            >
                              {t("backups.providers.docs")}
                              <ExternalLink className="size-3" />
                            </a>
                          </>
                        ) : null}
                      </FieldDescription>
                    ) : null}
                    {errors.provider ? <FieldError>{errors.provider}</FieldError> : null}
                  </Field>
                </SheetSection>
                <SheetSection>
                  <FieldGroup>
                    <Field data-invalid={!!errors.name}>
                      <FieldLabel htmlFor="bs-name">{t("backups.storage.name")}</FieldLabel>
                      <Input
                        id="bs-name"
                        value={form.name}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.name = e.target.value;
                          })
                        }
                        placeholder={defaultName()}
                        autoComplete="off"
                      />
                      {errors.name ? <FieldError>{errors.name}</FieldError> : null}
                    </Field>
                    {form.kind === "rclone" && provider ? (
                      <>
                        <RcloneFields
                          provider={provider}
                          options={form.options}
                          secrets={form.secrets}
                          stored={stored}
                          errors={errors}
                          onOption={(name, v) =>
                            updateForm((d) => {
                              d.options[name] = v;
                            })
                          }
                          onSecret={(name, v) =>
                            updateForm((d) => {
                              d.secrets[name] = v;
                            })
                          }
                        />
                        {moved && storage?.secret_options?.length ? (
                          <Alert variant="warning">
                            <CircleAlert />
                            <AlertDescription>{t("backups.providers.moved")}</AlertDescription>
                          </Alert>
                        ) : null}
                        <Field data-invalid={!!errors.path || undefined}>
                          <FieldLabel htmlFor="bs-rcpath">
                            {t("backups.storage.remotePath")}
                          </FieldLabel>
                          <Input
                            className="font-mono"
                            id="bs-rcpath"
                            value={form.path}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.path = e.target.value;
                              })
                            }
                            placeholder={provider.path_hint ?? ""}
                            autoComplete="off"
                          />
                          {errors.path ? <FieldError>{errors.path}</FieldError> : null}
                        </Field>
                        <label
                          htmlFor="bs-encrypt"
                          className="flex cursor-pointer items-start justify-between gap-4"
                        >
                          <span className="flex flex-col">
                            <span className="text-sm">{t("backups.providers.encrypt")}</span>
                            <span className="text-muted-foreground text-sm">
                              {editing
                                ? t("backups.providers.encryptFixed")
                                : t("backups.providers.encryptHint")}
                            </span>
                          </span>
                          <Switch
                            id="bs-encrypt"
                            checked={form.encrypt}
                            disabled={editing}
                            onCheckedChange={(v) =>
                              updateForm((d) => {
                                d.encrypt = v;
                              })
                            }
                            className="mt-px"
                          />
                        </label>
                        {provider.connect ? (
                          <ConnectStep
                            key={provider.id}
                            provider={provider}
                            storage={storage}
                            body={body}
                            accountKey={accountKey}
                            connection={connection}
                            needed={accountChanged}
                            error={errors.connect}
                            onConnected={(c) => {
                              setConnection(c);
                              setErrors((e) => {
                                const next = { ...e };
                                delete next.connect;
                                return next;
                              });
                            }}
                          />
                        ) : null}
                      </>
                    ) : form.kind === "s3" ? (
                      <>
                        <Field data-invalid={!!errors.endpoint}>
                          <FieldLabel htmlFor="bs-endpoint">Endpoint</FieldLabel>
                          <Input
                            className="font-mono"
                            id="bs-endpoint"
                            value={form.endpoint}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.endpoint = e.target.value;
                              })
                            }
                            placeholder={
                              provider?.placeholder?.endpoint ??
                              "https://<account>.r2.cloudflarestorage.com"
                            }
                            autoComplete="off"
                          />
                          {errors.endpoint ? <FieldError>{errors.endpoint}</FieldError> : null}
                        </Field>
                        <div className="grid gap-4 sm:grid-cols-[1fr_140px]">
                          <Field data-invalid={!!errors.bucket}>
                            <FieldLabel htmlFor="bs-bucket">
                              {t("backups.storage.bucket")}
                            </FieldLabel>
                            <Input
                              className="font-mono"
                              id="bs-bucket"
                              value={form.bucket}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.bucket = e.target.value;
                                })
                              }
                              placeholder="ingrest-prod/backups"
                              autoComplete="off"
                            />
                            {errors.bucket ? <FieldError>{errors.bucket}</FieldError> : null}
                          </Field>
                          <Field data-invalid={!!errors.region}>
                            <FieldLabel htmlFor="bs-region">
                              {t("backups.storage.region")}
                            </FieldLabel>
                            <Input
                              className="font-mono"
                              id="bs-region"
                              value={form.region}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.region = e.target.value;
                                })
                              }
                              placeholder={provider?.placeholder?.region ?? "auto"}
                              autoComplete="off"
                            />
                          </Field>
                        </div>
                        <Field data-invalid={!!errors.access_key}>
                          <FieldLabel htmlFor="bs-ak">Access key</FieldLabel>
                          <Input
                            className="font-mono"
                            id="bs-ak"
                            value={form.accessKey}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.accessKey = e.target.value;
                              })
                            }
                            placeholder={editing ? storage?.access_key : "AKIA…"}
                            autoComplete="off"
                          />
                          {errors.access_key ? <FieldError>{errors.access_key}</FieldError> : null}
                        </Field>
                        <Field data-invalid={!!errors.secret_key}>
                          <FieldLabel htmlFor="bs-sk">Secret key</FieldLabel>
                          <PasswordInput
                            id="bs-sk"
                            value={form.secretKey}
                            onValueChange={(v) =>
                              updateForm((d) => {
                                d.secretKey = v;
                              })
                            }
                            autoComplete="new-password"
                            placeholder={editing ? t("backups.storage.keep") : ""}
                          />
                          {errors.secret_key ? <FieldError>{errors.secret_key}</FieldError> : null}
                        </Field>
                        {form.provider === "s3" || form.vhost ? (
                          <label
                            htmlFor="bs-vhost"
                            className="flex cursor-pointer items-start justify-between gap-4"
                          >
                            <span className="flex flex-col">
                              <span className="text-sm">{t("backups.storage.vhost")}</span>
                              <span className="text-muted-foreground text-sm">
                                {t("backups.storage.vhostHint")}
                              </span>
                            </span>
                            <Switch
                              id="bs-vhost"
                              checked={form.vhost}
                              onCheckedChange={(v) =>
                                updateForm((d) => {
                                  d.vhost = v;
                                })
                              }
                              className="mt-px"
                            />
                          </label>
                        ) : null}
                      </>
                    ) : form.kind === "sftp" ? (
                      <>
                        <div className="grid gap-4 sm:grid-cols-[1fr_100px]">
                          <Field data-invalid={!!errors.host}>
                            <FieldLabel htmlFor="bs-host">{t("backups.storage.host")}</FieldLabel>
                            <Input
                              className="font-mono"
                              id="bs-host"
                              value={form.host}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.host = e.target.value;
                                })
                              }
                              placeholder={provider?.placeholder?.host ?? "backup.example.com"}
                              autoComplete="off"
                            />
                            {errors.host ? <FieldError>{errors.host}</FieldError> : null}
                          </Field>
                          <Field data-invalid={!!errors.port}>
                            <FieldLabel htmlFor="bs-port">{t("backups.storage.port")}</FieldLabel>
                            <Input
                              className="font-mono"
                              id="bs-port"
                              value={form.port}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.port = e.target.value;
                                })
                              }
                              inputMode="numeric"
                              placeholder="22"
                            />
                          </Field>
                        </div>
                        <div className="grid gap-4 sm:grid-cols-2">
                          <Field data-invalid={!!errors.user}>
                            <FieldLabel htmlFor="bs-user">{t("backups.storage.user")}</FieldLabel>
                            <Input
                              className="font-mono"
                              id="bs-user"
                              value={form.user}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.user = e.target.value;
                                })
                              }
                              placeholder={provider?.placeholder?.user ?? "backup"}
                              autoComplete="off"
                            />
                            {errors.user ? <FieldError>{errors.user}</FieldError> : null}
                          </Field>
                          <Field data-invalid={!!errors.path}>
                            <FieldLabel htmlFor="bs-path">
                              {t("backups.storage.remotePath")}
                            </FieldLabel>
                            <Input
                              className="font-mono"
                              id="bs-path"
                              value={form.path}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.path = e.target.value;
                                })
                              }
                              placeholder="ingrest"
                              autoComplete="off"
                            />
                            {errors.path ? <FieldError>{errors.path}</FieldError> : null}
                          </Field>
                        </div>
                        <Field data-invalid={!!errors.private_key}>
                          <FieldLabel htmlFor="bs-key">
                            {t("backups.storage.privateKey")}
                          </FieldLabel>
                          <Textarea
                            className="font-mono"
                            id="bs-key"
                            value={form.privateKey}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.privateKey = e.target.value;
                              })
                            }
                            rows={3}
                            placeholder={t("backups.storage.privateKeyPlaceholder")}
                          />
                          <FieldDescription>
                            {editing
                              ? t("backups.storage.privateKeyKeep")
                              : t("backups.storage.privateKeyHint")}
                          </FieldDescription>
                          {errors.private_key ? (
                            <FieldError>{errors.private_key}</FieldError>
                          ) : null}
                        </Field>
                        {showTarget?.public_key ? (
                          <div className="flex flex-col gap-1.5">
                            <span className="text-sm font-medium">
                              {t("backups.storage.publicKey")}
                            </span>
                            <div className="bg-muted relative rounded-md border p-2.5 pr-10 font-mono text-xs break-all">
                              {showTarget.public_key}{" "}
                              <Button
                                variant="ghost"
                                size="icon"
                                type="button"
                                aria-label={t("common.copy")}
                                onClick={() => {
                                  void copyText(showTarget.public_key ?? "");
                                }}
                                className="absolute top-1 right-1"
                              >
                                <Copy />
                              </Button>
                            </div>
                          </div>
                        ) : null}
                      </>
                    ) : form.kind === "local" ? (
                      <Field data-invalid={!!errors.path}>
                        <FieldLabel htmlFor="bs-lpath">{t("backups.storage.localPath")}</FieldLabel>
                        <Input
                          className="font-mono"
                          id="bs-lpath"
                          value={form.path}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.path = e.target.value;
                            })
                          }
                          placeholder="/var/backups/ingrest"
                          autoComplete="off"
                        />
                        <FieldDescription>{t("backups.storage.localHint")}</FieldDescription>
                        {errors.path ? <FieldError>{errors.path}</FieldError> : null}
                      </Field>
                    ) : (
                      <>
                        <Field data-invalid={!!errors.endpoint}>
                          <FieldLabel htmlFor="bs-rest">{t("backups.storage.restUrl")}</FieldLabel>
                          <Input
                            className="font-mono"
                            id="bs-rest"
                            value={form.endpoint}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.endpoint = e.target.value;
                              })
                            }
                            placeholder="https://backup.example.com:8000"
                            autoComplete="off"
                          />
                          {errors.endpoint ? <FieldError>{errors.endpoint}</FieldError> : null}
                        </Field>
                        <Field data-invalid={!!errors.path}>
                          <FieldLabel htmlFor="bs-rpath">
                            {t("backups.storage.restPath")}
                          </FieldLabel>
                          <Input
                            className="font-mono"
                            id="bs-rpath"
                            value={form.path}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.path = e.target.value;
                              })
                            }
                            placeholder="ingrest"
                            autoComplete="off"
                          />
                        </Field>
                        <div className="grid gap-4 sm:grid-cols-2">
                          <Field data-invalid={!!errors.user}>
                            <FieldLabel htmlFor="bs-ruser">{t("backups.storage.user")}</FieldLabel>
                            <Input
                              className="font-mono"
                              id="bs-ruser"
                              value={form.user}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.user = e.target.value;
                                })
                              }
                              autoComplete="off"
                            />
                          </Field>
                          <Field data-invalid={!!errors.password}>
                            <FieldLabel htmlFor="bs-rpw">
                              {t("backups.storage.password")}
                            </FieldLabel>
                            <PasswordInput
                              id="bs-rpw"
                              value={form.password}
                              onValueChange={(v) =>
                                updateForm((d) => {
                                  d.password = v;
                                })
                              }
                              autoComplete="new-password"
                              placeholder={editing ? t("backups.storage.keep") : ""}
                            />
                            {errors.password ? <FieldError>{errors.password}</FieldError> : null}
                          </Field>
                        </div>
                      </>
                    )}
                  </FieldGroup>
                </SheetSection>
                {form.kind === "s3" && provider ? (
                  <SheetSection title={t("backups.protection.title")}>
                    {provider.features.protection ? (
                      <>
                        <SettingRow
                          label={t("backups.protection.toggle")}
                          hint={t("backups.protection.toggleHint")}
                          htmlFor="bs-protected"
                          error={errors.protected}
                          className="px-0"
                        >
                          <Switch
                            id="bs-protected"
                            checked={form.protected}
                            onCheckedChange={(v) =>
                              updateForm((d) => {
                                d.protected = v;
                              })
                            }
                          />
                        </SettingRow>
                        {form.protected ? <ProtectionSetup bucket={form.bucket.trim()} /> : null}
                      </>
                    ) : (
                      <p className="text-muted-foreground text-sm">
                        {t("backups.protection.unavailable")}
                      </p>
                    )}
                  </SheetSection>
                ) : null}
                {test || message ? (
                  <SheetSection>
                    {test ? (
                      <Alert variant={test.ok ? "default" : "destructive"}>
                        <Dynamic is={test.ok ? CircleCheck : CircleX} />
                        <AlertTitle>
                          {test.ok ? t("backups.storage.testOk") : t("backups.storage.testFailed")}
                        </AlertTitle>
                        {test.error ? (
                          <AlertDescription className="font-mono text-xs break-words">
                            {test.error}
                          </AlertDescription>
                        ) : form.kind === "sftp" && !editing && !form.privateKey.trim() ? (
                          <AlertDescription className="text-sm">
                            {t("backups.storage.sftpTestHint")}
                          </AlertDescription>
                        ) : null}
                      </Alert>
                    ) : null}
                    {test?.protection ? <ProtectionResult protection={test.protection} /> : null}
                    {message ? <ErrorAlert>{message}</ErrorAlert> : null}
                  </SheetSection>
                ) : null}
              </form>
            </SheetBody>
            <SheetFooter className="justify-between">
              <Button type="button" variant="outline" disabled={testing || busy} onClick={runTest}>
                {testing ? <Spinner /> : null}
                {t("backups.storage.test")}
              </Button>
              <div className="flex gap-2">
                <Button
                  type="button"
                  variant="outline"
                  disabled={busy}
                  onClick={() => {
                    onOpenChange?.(false);
                  }}
                >
                  {t("common.cancel")}
                </Button>
                <Button type="submit" form="backup-storage" disabled={busy || testing}>
                  {busy ? <Spinner /> : null}
                  {t("common.save")}
                </Button>
              </div>
            </SheetFooter>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}
