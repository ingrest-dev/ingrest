import { useTranslation } from "react-i18next";
import { ArrowRight, Plus, Trash2 } from "lucide-react";
import { cn } from "@/lib/utils";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import SegmentedControl from "@/components/SegmentedControl";
import RuntimePicker from "@/components/containers/RuntimePicker";
import VolumeModeToggle from "@/components/containers/VolumeModeToggle";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Switch } from "@/components/ui/switch";
import { ComposeRunFields } from "@/components/deploy/ComposeFields";
import { useAppFormState } from "@/components/deploy/editor";

export default function RunFields() {
  const { t } = useTranslation();
  const {
    app,
    runtimes,
    f,
    updateF,
    detection,
    isStatic,
    isCompose,
    cpuOptions,
    memOptions,
    strategies,
    networkOptions,
    addVolume,
    volumeError,
    err,
  } = useAppFormState();
  return (
    <>
      {!isStatic && runtimes.length > 1 && (
        <Field>
          <FieldLabel>{t("deploy.form.runtime")}</FieldLabel>
          <RuntimePicker
            value={f.runtime}
            onValueChange={(v) =>
              updateF((d) => {
                d.runtime = v;
              })
            }
            runtimes={runtimes}
            disabled={!!app?.current}
          />
          <FieldDescription>
            {app?.current ? t("deploy.form.runtimeLocked") : t("deploy.form.runtimeHint")}
          </FieldDescription>
        </Field>
      )}
      {!isStatic && (
        <>
          {isCompose && (
            <ComposeRunFields f={f} updateF={updateF} detection={detection} err={err} />
          )}
          <div className={cn(["grid gap-3", isCompose ? "sm:grid-cols-2" : "sm:grid-cols-3"])}>
            {!isCompose && (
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
                  placeholder="3000"
                />
                {err("spec.run.port") ? (
                  <FieldError>{err("spec.run.port")}</FieldError>
                ) : (
                  <FieldDescription>{t("deploy.form.portHint")}</FieldDescription>
                )}
              </Field>
            )}
            <Field data-invalid={!!err("spec.run.health") || undefined}>
              <FieldLabel htmlFor="app-health">Health-check</FieldLabel>
              <Input
                className="font-mono"
                id="app-health"
                value={f.health}
                onChange={(e) =>
                  updateF((d) => {
                    d.health = e.target.value;
                  })
                }
                placeholder="/health"
                spellCheck="false"
              />
              {err("spec.run.health") ? (
                <FieldError>{err("spec.run.health")}</FieldError>
              ) : (
                <FieldDescription>{t("deploy.form.healthHint")}</FieldDescription>
              )}
            </Field>
            <Field data-invalid={!!err("spec.run.health_timeout") || undefined}>
              <FieldLabel htmlFor="app-health-timeout">{t("deploy.form.healthTimeout")}</FieldLabel>
              <Input
                className="font-mono"
                id="app-health-timeout"
                value={f.healthTimeout}
                onChange={(e) =>
                  updateF((d) => {
                    d.healthTimeout = e.target.value;
                  })
                }
                inputMode="numeric"
                placeholder="60"
              />
              {err("spec.run.health_timeout") ? (
                <FieldError>{err("spec.run.health_timeout")}</FieldError>
              ) : (
                <FieldDescription>{t("deploy.form.healthTimeoutHint")}</FieldDescription>
              )}
            </Field>
          </div>
          {!isCompose && (
            <>
              <Field data-invalid={!!err("spec.run.release") || undefined}>
                <FieldLabel htmlFor="app-release">{t("deploy.form.release")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="app-release"
                  value={f.release}
                  onChange={(e) =>
                    updateF((d) => {
                      d.release = e.target.value;
                    })
                  }
                  placeholder="./bin/migrate"
                  spellCheck="false"
                />
                {err("spec.run.release") ? (
                  <FieldError>{err("spec.run.release")}</FieldError>
                ) : (
                  <FieldDescription>{t("deploy.form.releaseHint")}</FieldDescription>
                )}
              </Field>
              <Field>
                <FieldLabel>{t("deploy.form.strategy")}</FieldLabel>
                <ChoiceGroup
                  value={f.strategy}
                  onValueChange={(v) =>
                    updateF((d) => {
                      d.strategy = v;
                    })
                  }
                  aria-label={t("deploy.form.strategy")}
                  className="sm:grid-cols-2"
                >
                  {strategies.map((s) => (
                    <ChoiceTile key={s.value} value={s.value} label={s.label} sub={s.sub} />
                  ))}
                </ChoiceGroup>
              </Field>
              <Field>
                <div className="flex items-center justify-between gap-2">
                  <FieldLabel>{t("deploy.form.volumes")}</FieldLabel>
                  <Button type="button" variant="outline" onClick={addVolume}>
                    <Plus />
                    {t("containers.form.addVolume")}
                  </Button>
                </div>
                {f.volumes.map((v, i) => (
                  <div key={v.id} className="flex flex-col gap-1">
                    <div className="flex items-center gap-2">
                      <Input
                        value={v.name}
                        onChange={(e) => {
                          const name = e.target.value;
                          updateF((d) => {
                            d.volumes[i].name = name;
                          });
                        }}
                        placeholder="data"
                        aria-label={t("deploy.form.volumeName")}
                        autoComplete="off"
                        className="flex-1 font-mono"
                      />
                      <ArrowRight className="text-muted-foreground size-3.5 shrink-0" />
                      <Input
                        value={v.path}
                        onChange={(e) => {
                          const path = e.target.value;
                          updateF((d) => {
                            d.volumes[i].path = path;
                          });
                        }}
                        placeholder="/data"
                        aria-label={t("containers.form.volumeTarget")}
                        autoComplete="off"
                        className="flex-1 font-mono"
                      />
                      <VolumeModeToggle
                        ro={v.ro}
                        onChange={(ro) => {
                          updateF((d) => {
                            d.volumes[i].ro = ro;
                          });
                        }}
                      />
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        aria-label={t("common.delete")}
                        onClick={() => {
                          updateF((d) => {
                            d.volumes.splice(i, 1);
                          });
                        }}
                        className="shrink-0"
                      >
                        <Trash2 />
                      </Button>
                    </div>
                    {volumeError(i) && (
                      <span className="text-destructive text-xs">{volumeError(i)}</span>
                    )}
                  </div>
                ))}
                <FieldDescription>
                  {f.volumes.length && f.strategy === "zero"
                    ? t("deploy.form.volumesZero")
                    : t("deploy.form.volumesHint", {
                        app: f.name || "app",
                      })}
                </FieldDescription>
              </Field>
              <div className="grid gap-3">
                <Field>
                  <FieldLabel>CPU</FieldLabel>
                  <SegmentedControl
                    value={f.cpu}
                    onValueChange={(v) =>
                      updateF((d) => {
                        d.cpu = v;
                      })
                    }
                    options={cpuOptions}
                  />
                </Field>
                <Field data-invalid={!!err("spec.run.memory") || undefined}>
                  <FieldLabel>{t("deploy.form.memory")}</FieldLabel>
                  <SegmentedControl
                    value={f.mem}
                    onValueChange={(v) =>
                      updateF((d) => {
                        d.mem = v;
                      })
                    }
                    options={memOptions}
                  />
                  {err("spec.run.memory") && <FieldError>{err("spec.run.memory")}</FieldError>}
                </Field>
              </div>
            </>
          )}
          <Field data-invalid={!!err("spec.run.network") || undefined}>
            <FieldLabel>{t("containers.form.network")}</FieldLabel>
            <Select
              value={f.network || "_"}
              onValueChange={(v) => {
                updateF((d) => {
                  d.network = v === "_" ? "" : String(v);
                });
              }}
            >
              <SelectTrigger className="w-full font-mono">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="_">{t("containers.form.networkDefault")}</SelectItem>
                {networkOptions.map((n) => (
                  <SelectItem
                    key={n}
                    value={n}
                    hint={n.startsWith("ingrest-pg-") ? "PostgreSQL" : undefined}
                    className="font-mono"
                  >
                    {n}
                  </SelectItem>
                ))}
                {f.network && !networkOptions.includes(f.network) && (
                  <SelectItem value={f.network} className="font-mono">
                    {f.network}
                  </SelectItem>
                )}
              </SelectContent>
            </Select>
            {err("spec.run.network") ? (
              <FieldError>{err("spec.run.network")}</FieldError>
            ) : (
              <FieldDescription>{t("deploy.form.networkHint")}</FieldDescription>
            )}
          </Field>
        </>
      )}
      <Field data-invalid={!!err("spec.run.keep") || undefined}>
        <div className="flex items-end justify-between gap-3">
          <div className="flex flex-col gap-0.5">
            <FieldLabel htmlFor="app-keep">{t("deploy.form.keep")}</FieldLabel>
            <span className="text-muted-foreground text-sm">{t("deploy.form.keepHint")}</span>
          </div>
          <span className="text-xs font-semibold tabular-nums">{f.keep}</span>
        </div>
        <input
          id="app-keep"
          value={f.keep}
          onChange={(e) =>
            updateF((d) => {
              d.keep = Number(e.target.value);
            })
          }
          type="range"
          min={2}
          max={20}
          className="accent-primary w-full"
        />
      </Field>
      {!isStatic && (f.strategy === "recreate" || isCompose) && (
        <div className="flex items-start justify-between gap-3">
          <div className="flex flex-col gap-0.5">
            <span className="text-sm font-medium">{t("deploy.form.autoRollback")}</span>
            <span className="text-muted-foreground text-sm">
              {isCompose ? t("deploy.compose.autoRollbackHint") : t("deploy.form.autoRollbackHint")}
            </span>
          </div>
          <Switch
            checked={f.autoRollback}
            onCheckedChange={(v) =>
              updateF((d) => {
                d.autoRollback = v;
              })
            }
            className="mt-px"
          />
        </div>
      )}
    </>
  );
}
