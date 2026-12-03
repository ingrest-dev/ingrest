import { useTranslation } from "react-i18next";
import { ScanSearch } from "lucide-react";
import { Badge } from "@/components/kit/badge";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import { ComposeBuildFields } from "@/components/deploy/ComposeFields";
import { useAppFormState } from "@/components/deploy/editor";

export default function BuildFields() {
  const { t } = useTranslation();
  const {
    isNew,
    f,
    updateF,
    detection,
    detecting,
    builders,
    isStatic,
    isCompose,
    builderLocked,
    bresOptions,
    err,
  } = useAppFormState();
  return (
    <>
      <ChoiceGroup
        value={f.builder}
        onValueChange={(v) =>
          updateF((d) => {
            d.builder = v;
          })
        }
        className="grid-cols-1 sm:grid-cols-2"
      >
        {builders.map((b) => (
          <ChoiceTile
            key={b.value}
            value={b.value}
            label={b.label}
            sub={b.sub}
            icon={b.icon}
            disabled={builderLocked(b.value)}
          />
        ))}
      </ChoiceGroup>
      {!isNew && (
        <p className="text-muted-foreground -mt-2 text-sm">{t("deploy.form.kindLocked")}</p>
      )}
      {isNew && (detecting || detection) && (
        <Alert>
          <ScanSearch />
          <AlertDescription className="flex flex-wrap items-center gap-2">
            {detecting ? (
              <>
                <Spinner className="size-3.5" />
                {t("deploy.detect.running")}
              </>
            ) : detection?.ok && detection.items.length ? (
              <>
                <span>{t("deploy.detect.found")}</span>
                {detection.items.map((d) => (
                  <Badge key={d.name} variant="outline">
                    {d.version ? `${d.name} ${d.version}` : d.name}
                  </Badge>
                ))}
                {detection.lfs && <Badge variant="outline">Git LFS</Badge>}
              </>
            ) : detection?.ok ? (
              <span className="text-muted-foreground">{t("deploy.detect.nothing")}</span>
            ) : (
              <span className="text-muted-foreground">
                {t("deploy.detect.failed", {
                  error: detection?.error ?? "",
                })}
              </span>
            )}
          </AlertDescription>
        </Alert>
      )}
      {isCompose ? (
        <ComposeBuildFields f={f} updateF={updateF} detection={detection} err={err} />
      ) : f.builder === "dockerfile" ? (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field data-invalid={!!err("spec.build.dockerfile") || undefined}>
            <FieldLabel htmlFor="app-dockerfile">Dockerfile</FieldLabel>
            <Input
              className="font-mono"
              id="app-dockerfile"
              value={f.dockerfile}
              onChange={(e) =>
                updateF((d) => {
                  d.dockerfile = e.target.value;
                })
              }
              placeholder="Dockerfile"
              spellCheck="false"
            />
            {err("spec.build.dockerfile") && (
              <FieldError>{err("spec.build.dockerfile")}</FieldError>
            )}
          </Field>
          <Field data-invalid={!!err("spec.build.target") || undefined}>
            <FieldLabel htmlFor="app-target">{t("deploy.form.target")}</FieldLabel>
            <Input
              className="font-mono"
              id="app-target"
              value={f.target}
              onChange={(e) =>
                updateF((d) => {
                  d.target = e.target.value;
                })
              }
              placeholder="production"
              spellCheck="false"
            />
            {err("spec.build.target") && <FieldError>{err("spec.build.target")}</FieldError>}
          </Field>
        </div>
      ) : (
        <>
          {isStatic && (
            <Field data-invalid={!!err("spec.build.image") || undefined}>
              <FieldLabel htmlFor="app-image">{t("deploy.form.buildImage")}</FieldLabel>
              <Input
                className="font-mono"
                id="app-image"
                value={f.image}
                onChange={(e) =>
                  updateF((d) => {
                    d.image = e.target.value;
                  })
                }
                placeholder="node:26.14.0-alpine"
                spellCheck="false"
              />
              {err("spec.build.image") ? (
                <FieldError>{err("spec.build.image")}</FieldError>
              ) : (
                <FieldDescription>{t("deploy.form.buildImageHint")}</FieldDescription>
              )}
            </Field>
          )}
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor="app-install">{t("deploy.form.install")}</FieldLabel>
              <Input
                className="font-mono"
                id="app-install"
                value={f.install}
                onChange={(e) =>
                  updateF((d) => {
                    d.install = e.target.value;
                  })
                }
                placeholder={isStatic ? "npm ci" : t("deploy.form.auto")}
                spellCheck="false"
              />
            </Field>
            <Field data-invalid={!!err("spec.build.command") || undefined}>
              <FieldLabel htmlFor="app-command">{t("deploy.form.command")}</FieldLabel>
              <Input
                className="font-mono"
                id="app-command"
                value={f.command}
                onChange={(e) =>
                  updateF((d) => {
                    d.command = e.target.value;
                  })
                }
                placeholder={isStatic ? "npm run build" : t("deploy.form.auto")}
                spellCheck="false"
              />
              {err("spec.build.command") && <FieldError>{err("spec.build.command")}</FieldError>}
            </Field>
            {isStatic ? (
              <Field data-invalid={!!err("spec.build.output") || undefined}>
                <FieldLabel htmlFor="app-output">{t("deploy.form.output")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="app-output"
                  value={f.output}
                  onChange={(e) =>
                    updateF((d) => {
                      d.output = e.target.value;
                    })
                  }
                  placeholder="dist"
                  spellCheck="false"
                />
                {err("spec.build.output") ? (
                  <FieldError>{err("spec.build.output")}</FieldError>
                ) : (
                  <FieldDescription>{t("deploy.form.outputHint")}</FieldDescription>
                )}
              </Field>
            ) : (
              <Field data-invalid={!!err("spec.run.start") || undefined}>
                <FieldLabel htmlFor="app-start">{t("deploy.form.start")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="app-start"
                  value={f.start}
                  onChange={(e) =>
                    updateF((d) => {
                      d.start = e.target.value;
                    })
                  }
                  placeholder={t("deploy.form.auto")}
                  spellCheck="false"
                />
                {err("spec.run.start") && <FieldError>{err("spec.run.start")}</FieldError>}
              </Field>
            )}
          </div>
        </>
      )}
      <Field>
        <FieldLabel>{t("deploy.form.buildRes")}</FieldLabel>
        <FieldDescription className="-mt-1 text-sm">
          {t("deploy.form.buildResHint")}
        </FieldDescription>
        <SegmentedControl
          value={f.bres}
          onValueChange={(v) =>
            updateF((d) => {
              d.bres = v;
            })
          }
          options={bresOptions}
        />
      </Field>
      <Field data-invalid={!!err("spec.build.timeout") || undefined}>
        <FieldLabel htmlFor="app-build-timeout">{t("deploy.form.buildTimeout")}</FieldLabel>
        <Input
          id="app-build-timeout"
          value={f.buildTimeout}
          onChange={(e) =>
            updateF((d) => {
              d.buildTimeout = e.target.value;
            })
          }
          inputMode="numeric"
          placeholder="30"
          className="w-24 font-mono"
        />
        {err("spec.build.timeout") ? (
          <FieldError>{err("spec.build.timeout")}</FieldError>
        ) : (
          <FieldDescription>{t("deploy.form.buildTimeoutHint")}</FieldDescription>
        )}
      </Field>
      <div className="flex items-start justify-between gap-3">
        <div className="flex flex-col gap-0.5">
          <span className="text-sm font-medium">{t("deploy.form.cache")}</span>
          <span className="text-muted-foreground text-sm">{t("deploy.form.cacheHint")}</span>
        </div>
        <Switch
          checked={!f.noCache}
          onCheckedChange={(v) => {
            updateF((d) => {
              d.noCache = !v;
            });
          }}
          className="mt-px"
        />
      </div>
    </>
  );
}
