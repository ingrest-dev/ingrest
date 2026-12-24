import { useState } from "react";
import { useTranslation } from "react-i18next";
import type { Updater } from "use-immer";
import { ArrowRight, Hammer, Info, Package, Plus, Trash2 } from "lucide-react";
import type { AppDetectOutBody } from "@/api/gen";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Button } from "@/components/ui/button";
import { Chip } from "@/components/kit/chip";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { composeServices, routeRow, type AppForm } from "@/components/deploy/appForm";

type Props = {
  f: AppForm;
  updateF: Updater<AppForm>;
  detection?: AppDetectOutBody;
  err: (key: string) => string | undefined;
};

function detectedFile(detection: AppDetectOutBody | undefined, file: string) {
  return detection?.compose_files?.find((x) => x.file === file);
}

export function ComposeBuildFields({ f, updateF, detection, err }: Props) {
  const { t } = useTranslation();
  const files = detection?.compose ?? [];
  const file = detectedFile(detection, f.compose);
  const detected = (file?.profiles ?? []).filter((p) => p !== "*");
  const profiles = [...new Set([...detected, ...f.profiles])].filter((p) => p !== "*");
  const [text, setText] = useState(() => f.profiles.join(", "));
  const onlyPlain = composeServices(file, [])
    .map((s) => s.name)
    .join(", ");
  const active = new Set(composeServices(file, f.profiles).map((s) => s.name));
  function toggle(p: string) {
    updateF((d) => {
      d.profiles = d.profiles.includes(p) ? d.profiles.filter((x) => x !== p) : [...d.profiles, p];
    });
  }
  return (
    <>
      <Field data-invalid={!!err("spec.build.compose") || undefined}>
        <FieldLabel htmlFor="app-compose">{t("deploy.compose.file")}</FieldLabel>
        {files.length > 1 ? (
          <Select
            value={f.compose}
            onValueChange={(v) =>
              updateF((d) => {
                d.compose = String(v);
              })
            }
          >
            <SelectTrigger id="app-compose" className="w-full font-mono">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {files.map((x) => (
                <SelectItem key={x} value={x} className="font-mono">
                  {x}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        ) : (
          <Input
            id="app-compose"
            className="font-mono"
            value={f.compose}
            onChange={(e) =>
              updateF((d) => {
                d.compose = e.target.value;
              })
            }
            placeholder="compose.yaml"
            spellCheck="false"
          />
        )}
        {err("spec.build.compose") ? (
          <FieldError>{err("spec.build.compose")}</FieldError>
        ) : (
          <FieldDescription>{t("deploy.compose.fileHint")}</FieldDescription>
        )}
        {file?.error && <FieldError>{file.error}</FieldError>}
      </Field>
      <Field data-invalid={!!err("spec.build.profiles") || undefined}>
        <FieldLabel>{t("deploy.compose.profiles")}</FieldLabel>
        {detected.length ? (
          <div className="flex flex-wrap gap-1.5">
            {profiles.map((p) => (
              <Chip
                key={p}
                selected={f.profiles.includes(p)}
                className="font-mono"
                onClick={() => toggle(p)}
              >
                {p}
              </Chip>
            ))}
          </div>
        ) : (
          <Input
            className="font-mono"
            value={text}
            onChange={(e) => {
              setText(e.target.value);
              const list = [
                ...new Set(
                  e.target.value
                    .split(/[,\s]+/)
                    .map((x) => x.trim())
                    .filter(Boolean),
                ),
              ];
              updateF((d) => {
                d.profiles = list;
              });
            }}
            aria-label={t("deploy.compose.profiles")}
            placeholder={t("deploy.compose.noProfiles")}
            spellCheck="false"
          />
        )}
        {err("spec.build.profiles") ? (
          <FieldError>{err("spec.build.profiles")}</FieldError>
        ) : (
          <FieldDescription>{t("deploy.compose.profilesHint")}</FieldDescription>
        )}
        {detected.length > 0 && !f.profiles.length && (
          <Alert variant="warning">
            <Info />
            <AlertDescription>
              {t("deploy.compose.noProfileChosen", { services: onlyPlain || "—" })}
            </AlertDescription>
          </Alert>
        )}
      </Field>
      {file && !file.error && (
        <Field>
          <FieldLabel>{t("deploy.compose.services")}</FieldLabel>
          <div className="overflow-hidden rounded-lg border">
            {file.services.map((s) => (
              <div
                key={s.name}
                data-active={active.has(s.name) || undefined}
                className="border-accent grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-2.5 border-b px-3 py-2 last:border-b-0 not-data-active:opacity-50"
              >
                {s.build ? (
                  <Hammer className="text-muted-foreground size-3.5" />
                ) : (
                  <Package className="text-muted-foreground size-3.5" />
                )}
                <div className="flex min-w-0 flex-col">
                  <code className="truncate font-mono text-xs">{s.name}</code>
                  <span className="text-muted-foreground truncate font-mono text-xs">
                    {s.build ? t("deploy.compose.built") : s.image}
                    {s.ports.length ? ` · ${s.ports.join(", ")}` : ""}
                  </span>
                </div>
                <div className="flex flex-wrap justify-end gap-1">
                  {s.profiles.map((p) => (
                    <Badge key={p} variant="outline" className="font-mono">
                      {p}
                    </Badge>
                  ))}
                </div>
              </div>
            ))}
          </div>
          <FieldDescription>{t("deploy.compose.servicesHint")}</FieldDescription>
        </Field>
      )}
      <label className="flex items-start gap-2.5 text-xs">
        <Checkbox
          checked={f.hostAccess}
          onCheckedChange={(v) =>
            updateF((d) => {
              d.hostAccess = v === true;
            })
          }
          className="mt-0.5"
        />
        <span className="flex flex-col gap-0.5">
          <span className="font-medium">{t("deploy.compose.hostAccess")}</span>
          <span className="text-muted-foreground text-sm">
            {t("deploy.compose.hostAccessHint")}
          </span>
        </span>
      </label>
      {!f.hostAccess && (
        <>
          <NamesField
            id="app-ext-volumes"
            label={t("deploy.compose.extVolumes")}
            hint={t("deploy.compose.extVolumesHint")}
            error={err("spec.run.external_volumes")}
            placeholder="shared-data"
            delimiter={/[\s,]+/}
            value={f.extVolumes ?? []}
            onChange={(v) =>
              updateF((d) => {
                d.extVolumes = v;
              })
            }
          />
          <NamesField
            id="app-ext-networks"
            label={t("deploy.compose.extNetworks")}
            hint={t("deploy.compose.extNetworksHint")}
            error={err("spec.run.external_networks")}
            placeholder="shared-network"
            delimiter={/[,\n\r]+/}
            value={f.extNetworks ?? []}
            onChange={(v) =>
              updateF((d) => {
                d.extNetworks = v;
              })
            }
          />
        </>
      )}
    </>
  );
}

function NamesField({
  id,
  label,
  hint,
  error,
  placeholder,
  delimiter,
  value,
  onChange,
}: {
  id: string;
  label: string;
  hint: string;
  error?: string;
  placeholder: string;
  delimiter: RegExp;
  value: string[];
  onChange: (v: string[]) => void;
}) {
  return (
    <Field data-invalid={!!error || undefined}>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <TagsInput
        value={value}
        onValueChange={onChange}
        addOnBlur
        addOnPaste
        delimiter={delimiter}
        convertValue={(v) => v.trim()}
        className="font-mono"
      >
        {value.map((v) => (
          <TagsInputItem key={v} value={v}>
            <TagsInputItemText />
            <TagsInputItemDelete />
          </TagsInputItem>
        ))}
        <TagsInputInput id={id} placeholder={value.length ? "" : placeholder} spellCheck="false" />
      </TagsInput>
      {error ? <FieldError>{error}</FieldError> : <FieldDescription>{hint}</FieldDescription>}
    </Field>
  );
}

function ServiceInput({
  id,
  value,
  names,
  onChange,
  label,
}: {
  id?: string;
  value: string;
  names: string[];
  onChange: (v: string) => void;
  label?: string;
}) {
  if (!names.length || (value && !names.includes(value)))
    return (
      <Input
        id={id}
        className="font-mono"
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder="web"
        aria-label={label}
        spellCheck="false"
        autoComplete="off"
      />
    );
  return (
    <Select value={value} onValueChange={(v) => onChange(String(v))}>
      <SelectTrigger id={id} className="w-full font-mono" aria-label={label}>
        <SelectValue placeholder="web" />
      </SelectTrigger>
      <SelectContent>
        {names.map((n) => (
          <SelectItem key={n} value={n} className="font-mono">
            {n}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

export function ComposeRunFields({ f, updateF, detection, err }: Props) {
  const { t } = useTranslation();
  const services = composeServices(detectedFile(detection, f.compose), f.profiles);
  const names = services.map((s) => s.name);
  const portOf = (name: string) => services.find((s) => s.name === name)?.ports[0];
  function routeError(i: number) {
    return (
      err(`spec.run.routes[${i}].path`) ??
      err(`spec.run.routes[${i}].service`) ??
      err(`spec.run.routes[${i}].port`)
    );
  }
  return (
    <>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field data-invalid={!!err("spec.run.service") || undefined}>
          <FieldLabel htmlFor="app-service">{t("deploy.compose.service")}</FieldLabel>
          <ServiceInput
            id="app-service"
            value={f.service}
            names={names}
            onChange={(v) =>
              updateF((d) => {
                d.service = v;
                const p = portOf(v);
                if (p) d.port = String(p);
              })
            }
          />
          {err("spec.run.service") ? (
            <FieldError>{err("spec.run.service")}</FieldError>
          ) : (
            <FieldDescription>{t("deploy.compose.serviceHint")}</FieldDescription>
          )}
        </Field>
        <Field data-invalid={!!err("spec.run.port") || undefined}>
          <FieldLabel htmlFor="app-port">{t("deploy.form.port")}</FieldLabel>
          <Input
            className="font-mono"
            id="app-port"
            value={f.port}
            onChange={(e) =>
              updateF((d) => {
                d.port = e.target.value;
              })
            }
            inputMode="numeric"
            placeholder="8080"
          />
          {err("spec.run.port") ? (
            <FieldError>{err("spec.run.port")}</FieldError>
          ) : (
            <FieldDescription>{t("deploy.compose.portHint")}</FieldDescription>
          )}
        </Field>
      </div>
      <Field>
        <div className="flex items-center justify-between gap-2">
          <FieldLabel>{t("deploy.compose.routes")}</FieldLabel>
          <Button
            type="button"
            variant="outline"
            onClick={() =>
              updateF((d) => {
                d.routes.push(routeRow());
              })
            }
          >
            <Plus />
            {t("deploy.compose.addRoute")}
          </Button>
        </div>
        {f.routes.map((r, i) => (
          <div key={r.id} className="flex flex-col gap-1">
            <div className="grid grid-cols-[minmax(0,1fr)_5rem_auto] items-center gap-2 sm:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)_5rem_auto]">
              <Input
                value={r.path}
                onChange={(e) => {
                  const path = e.target.value;
                  updateF((d) => {
                    d.routes[i].path = path;
                  });
                }}
                placeholder="/api/"
                aria-label={t("deploy.compose.routePath")}
                autoComplete="off"
                className="col-span-3 font-mono sm:col-span-1"
              />
              <ArrowRight className="text-muted-foreground hidden size-3.5 shrink-0 sm:block" />
              <ServiceInput
                value={r.service}
                names={names}
                label={t("deploy.compose.routeService")}
                onChange={(v) =>
                  updateF((d) => {
                    d.routes[i].service = v;
                    const p = portOf(v);
                    if (p && !d.routes[i].port) d.routes[i].port = String(p);
                  })
                }
              />
              <Input
                value={r.port}
                onChange={(e) => {
                  const port = e.target.value;
                  updateF((d) => {
                    d.routes[i].port = port;
                  });
                }}
                inputMode="numeric"
                placeholder="8090"
                aria-label={t("deploy.form.port")}
                className="font-mono"
              />
              <Button
                type="button"
                variant="ghost"
                size="icon"
                aria-label={t("common.delete")}
                onClick={() =>
                  updateF((d) => {
                    d.routes.splice(i, 1);
                  })
                }
              >
                <Trash2 />
              </Button>
            </div>
            {routeError(i) && <span className="text-destructive text-xs">{routeError(i)}</span>}
          </div>
        ))}
        <FieldDescription>{t("deploy.compose.routesHint")}</FieldDescription>
      </Field>
    </>
  );
}
