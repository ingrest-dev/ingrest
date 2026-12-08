import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useEffect, useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import {
  createAlertRule,
  previewAlertRule,
  updateAlertRule,
  type AlertChannel,
  type AlertRule,
  type AlertRuleInput,
} from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import { Chip } from "@/components/kit/chip";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { channelIcon } from "./channels";
import KindPicker from "./KindPicker";
import {
  kindDefaults,
  metricKinds,
  metricUnits,
  ruleLabel,
  ruleTargets,
  type Choice,
} from "./rules";
import { tx } from "@/i18n";

type Severity = "info" | "warning" | "critical";
type Props = {
  rule?: AlertRule | null;
  channels: AlertChannel[];
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onSaved?: (rule: AlertRule) => void;
};
export default function RuleSheet({
  rule = null,
  channels,
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    choice: "cpu" as Choice,
    name: "",
    op: ">" as ">" | "<",
    threshold: "90",
    window: 300,
    target: "",
    severity: "warning" as Severity,
    channels: [] as string[],
    channelsOnly: false,
    mode: "new_ip" as "new_ip" | "every" | "new_asn",
    except: [] as string[],
  });
  const { busy, errors, message, run, clear } = useSubmit({
    prefix: /^body\.(params\.)?/,
  });
  const [preview, setPreview] = useState<{
    expression: string;
    fired?: number;
    hours?: number;
  } | null>(null);
  const editing = !!rule;
  const kind = (
    metricKinds.includes(form.choice) ? "metric" : form.choice
  ) as AlertRuleInput["kind"];
  function choiceOf(r: AlertRule): Choice {
    return (r.kind === "metric" ? r.params.metric : r.kind) as Choice;
  }
  function applyDefaults(c: Choice) {
    const def = kindDefaults[c];
    updateForm((d) => {
      d.op = def.op ?? ">";
      d.threshold = def.threshold !== undefined ? String(def.threshold) : "";
      d.window = def.window ?? 300;
      d.severity = def.severity;
    });
  }
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) reset();
  }
  function reset() {
    const r = rule;
    clear();
    setPreview(null);
    if (r) {
      updateForm((d) => {
        Object.assign(d, {
          choice: choiceOf(r),
          name: r.name ?? "",
          op: (r.params.op as ">" | "<") || ">",
          threshold: r.params.threshold !== undefined ? String(r.params.threshold) : "",
          window: r.params.window || 300,
          target: r.params.target ?? "",
          severity: r.severity,
          channels: [...r.channels],
          channelsOnly: r.channels_only,
          mode: r.params.mode ?? (r.kind === "token_new_ip" ? "new_asn" : "new_ip"),
          except: [...(r.params.except ?? [])],
        });
      });
    } else {
      updateForm((d) => {
        Object.assign(d, {
          choice: "cpu",
          name: "",
          target: "",
          channels: channels.filter((c) => c.enabled && c.min_severity === "none").map((c) => c.id),
          channelsOnly: false,
          mode: "new_ip",
          except: [],
        });
      });
      applyDefaults("cpu");
    }
  }
  function pickChoice(c: Choice) {
    if (editing || form.choice === c) return;
    updateForm((d) => {
      d.choice = c;
      d.target = "";
      d.mode = c === "token_new_ip" ? "new_asn" : "new_ip";
      d.except = [];
    });
    applyDefaults(c);
  }
  const fields = (() => {
    const k = form.choice;
    return {
      op: kind === "metric",
      threshold:
        kind === "metric" ||
        [
          "disk",
          "cert",
          "site_5xx",
          "site_p95",
          "new_country",
          "container_restarts",
          "backup",
          "autoban",
          "os_updates",
          "pg_pool_wait",
          "pg_repl_lag",
        ].includes(k),
      window:
        kind === "metric" ||
        [
          "site_down",
          "site_5xx",
          "site_p95",
          "container_unhealthy",
          "process",
          "mesh_peer",
          "node_offline",
          "upstream_health",
          "pg_pool_wait",
          "pg_repl_lag",
          "time_sync",
          "host_units",
        ].includes(k),
      target: [
        "disk",
        "cert",
        "site_down",
        "site_5xx",
        "site_p95",
        "new_country",
        "container_restarts",
        "container_unhealthy",
        "container_oom",
        "container_updates",
        "backup",
        "cron",
        "deploy",
        "process",
        "host_units",
        "mesh_peer",
        "node_offline",
        "upstream_health",
        "pg_pool_wait",
        "pg_repl_lag",
        "vuln",
        "vuln_action",
        "drift",
        "egress_new",
        "egress_no_dns",
        "egress_block",
        "runtime",
        "edge_denied",
        "dns_nxdomain",
        "dns_entropy",
      ].includes(k),
    };
  })();
  const windows = (() => {
    const list = [
      "site_down",
      "container_unhealthy",
      "process",
      "host_units",
      "mesh_peer",
      "node_offline",
      "upstream_health",
      "pg_pool_wait",
      "pg_repl_lag",
    ].includes(form.choice)
      ? [60, 120, 300, 900]
      : [60, 300, 900, 3600];
    return list.map((v) => ({
      value: v,
      label:
        v >= 3600
          ? t("alerts.rule.hours", { n: v / 3600 })
          : t("alerts.rule.minutes", { n: v / 60 }),
    }));
  })();
  const sshModes = (["new_ip", "every"] as const).map((v) => ({
    value: v as typeof form.mode,
    label: t(`alerts.rule.sshModes.${v}`),
  }));
  const tokenModes = (["new_asn", "new_ip"] as const).map((v) => ({
    value: v as typeof form.mode,
    label: t(`alerts.rule.tokenModes.${v}`),
  }));
  const addressRule = form.choice === "ssh_login" || form.choice === "token_new_ip";
  const severities = (["info", "warning", "critical"] as const).map((v) => ({
    value: v,
    label: t(`alerts.severity.${v}`),
  }));
  const unit =
    kind === "metric" ? metricUnits[form.choice] : tx(`alerts.rule.units.${form.choice}`);
  function body(): AlertRuleInput {
    const p: AlertRuleInput["params"] = {};
    if (fields.op) p.op = form.op;
    if (kind === "metric") p.metric = form.choice as AlertRuleInput["params"]["metric"];
    if (fields.threshold) p.threshold = Number(String(form.threshold).replace(",", ".")) || 0;
    if (fields.window) p.window = form.window;
    if (fields.target) p.target = form.target.trim();
    if (addressRule) {
      p.mode = form.mode;
      p.except = form.except;
    }
    return {
      name: form.name.trim(),
      kind: kind,
      params: p,
      severity: form.severity,
      channels: form.channels,
      channels_only: form.channelsOnly,
    };
  }
  const previewKey = JSON.stringify(body());
  const bySeverity = ruleTargets(
    { channels: form.channels, channels_only: form.channelsOnly },
    form.severity,
    channels,
  ).filter((x) => !x.direct);
  useEffect(() => {
    if (!open) return;
    const ctrl = new AbortController();
    const id = setTimeout(() => {
      previewAlertRule({
        body: JSON.parse(previewKey) as AlertRuleInput,
        signal: ctrl.signal,
      }).then(
        ({ data }) => {
          if (!ctrl.signal.aborted) setPreview(data);
        },
        () => {
          if (!ctrl.signal.aborted) setPreview(null);
        },
      );
    }, 300);
    return () => {
      ctrl.abort();
      clearTimeout(id);
    };
  }, [open, previewKey]);
  function toggleChannel(id: string) {
    updateForm((d) => {
      d.channels = d.channels.includes(id)
        ? d.channels.filter((c) => c !== id)
        : [...d.channels, id];
    });
  }
  async function submit() {
    await run(async () => {
      const { data } = rule
        ? await updateAlertRule({
            path: {
              id: rule.id,
            },
            body: body(),
          })
        : await createAlertRule({
            body: body(),
          });
      onSaved?.(data);
      notifySuccess(
        t(editing ? "alerts.rule.saved" : "alerts.rule.created", {
          name: ruleLabel(tx, data),
        }),
      );
      onOpenChange?.(false);
    });
  }
  const backtest = (() => {
    const p = preview;
    if (!p || p.fired === undefined || !p.hours) return "";
    return t("alerts.rule.backtest", {
      n: p.fired,
      period:
        p.hours >= 36
          ? t("alerts.rule.days", { n: Math.round(p.hours / 24) })
          : t("alerts.rule.hours", { n: p.hours }),
    });
  })();
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="sm" initialFocus>
        <SheetHeader>
          <SheetTitle>
            {editing ? t("alerts.rule.editTitle") : t("alerts.rule.createTitle")}
          </SheetTitle>
          <SheetDescription>{t("alerts.rule.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="alert-rule"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
            className="contents"
          >
            <SheetSection>
              <Field>
                <FieldLabel htmlFor="ar-kind">{t("alerts.rule.kind")}</FieldLabel>
                <KindPicker
                  id="ar-kind"
                  value={form.choice}
                  disabled={editing}
                  onValueChange={pickChoice}
                />
              </Field>
            </SheetSection>
            {addressRule ? (
              <SheetSection>
                <Field data-invalid={!!errors.mode}>
                  <FieldLabel>{t("alerts.rule.sshMode")}</FieldLabel>
                  <SegmentedControl
                    value={form.mode}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.mode = v;
                      })
                    }
                    options={form.choice === "token_new_ip" ? tokenModes : sshModes}
                  />
                  {errors.mode ? <FieldError>{errors.mode}</FieldError> : null}
                </Field>
                <Field data-invalid={!!errors.except}>
                  <FieldLabel htmlFor="ar-except">{t("alerts.rule.sshExcept")}</FieldLabel>
                  <TagsInput
                    value={form.except}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.except = v;
                      })
                    }
                    addOnBlur
                    addOnPaste
                    delimiter={/[\s,]+/}
                    className="font-mono"
                  >
                    {form.except.map((e) => (
                      <TagsInputItem key={e} value={e}>
                        <TagsInputItemText />
                        <TagsInputItemDelete />
                      </TagsInputItem>
                    ))}
                    <TagsInputInput
                      id="ar-except"
                      placeholder={
                        form.except.length
                          ? ""
                          : form.choice === "token_new_ip"
                            ? "oauth-codex, 10.0.0.0/8, ci@192.0.2.0/24"
                            : "deploy, 10.0.0.0/8, ci@192.0.2.0/24"
                      }
                    />
                  </TagsInput>
                  <FieldDescription>
                    {t(
                      form.choice === "token_new_ip"
                        ? "alerts.rule.tokenExceptHint"
                        : "alerts.rule.sshExceptHint",
                    )}
                  </FieldDescription>
                  {errors.except ? <FieldError>{errors.except}</FieldError> : null}
                </Field>
              </SheetSection>
            ) : null}
            {fields.threshold || fields.window || fields.target ? (
              <SheetSection>
                {fields.threshold || fields.window ? (
                  <div className="grid gap-4 sm:grid-cols-2">
                    {fields.threshold ? (
                      <Field data-invalid={!!errors.threshold}>
                        <FieldLabel htmlFor="ar-threshold">
                          {tx(
                            `alerts.rule.thresholds.${kind === "metric" ? "metric" : form.choice}`,
                          )}
                        </FieldLabel>
                        <InputGroup>
                          {fields.op ? (
                            <InputGroupAddon>
                              <InputGroupButton
                                type="button"
                                onClick={() => {
                                  updateForm((d) => {
                                    d.op = d.op === ">" ? "<" : ">";
                                  });
                                }}
                                className="font-mono"
                              >
                                {form.op}
                              </InputGroupButton>
                            </InputGroupAddon>
                          ) : null}
                          <InputGroupInput
                            id="ar-threshold"
                            value={form.threshold}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.threshold = e.target.value;
                              })
                            }
                            inputMode="decimal"
                            className="font-mono"
                          />
                          {unit ? (
                            <InputGroupAddon align="inline-end">{unit.trim()}</InputGroupAddon>
                          ) : null}
                        </InputGroup>
                        {form.choice === "backup" ? (
                          <FieldDescription>{t("alerts.rule.backupHint")}</FieldDescription>
                        ) : form.choice === "os_updates" ? (
                          <FieldDescription>{t("alerts.rule.osUpdatesHint")}</FieldDescription>
                        ) : form.choice === "new_country" ? (
                          <FieldDescription>{t("alerts.rule.newCountryHint")}</FieldDescription>
                        ) : null}
                        {errors.threshold ? <FieldError>{errors.threshold}</FieldError> : null}
                      </Field>
                    ) : null}
                    {fields.window ? (
                      <Field data-invalid={!!errors.window}>
                        <FieldLabel>{t("alerts.rule.window")}</FieldLabel>
                        <SegmentedControl
                          value={form.window}
                          onValueChange={(v) =>
                            updateForm((d) => {
                              d.window = v;
                            })
                          }
                          options={windows}
                        />
                        {errors.window ? <FieldError>{errors.window}</FieldError> : null}
                      </Field>
                    ) : null}
                  </div>
                ) : null}
                {fields.target ? (
                  <Field data-invalid={!!errors.target}>
                    <FieldLabel htmlFor="ar-target">
                      {tx(`alerts.rule.targets.${form.choice}`)}
                    </FieldLabel>
                    <Input
                      id="ar-target"
                      value={form.target}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.target = e.target.value;
                        })
                      }
                      placeholder={
                        form.choice === "mesh_peer"
                          ? t("alerts.rule.targetUpstreams")
                          : t("alerts.rule.targetAll")
                      }
                      autoComplete="off"
                    />
                    {errors.target ? <FieldError>{errors.target}</FieldError> : null}
                  </Field>
                ) : null}
              </SheetSection>
            ) : null}
            <SheetSection>
              <Field>
                <FieldLabel>{t("alerts.rule.severity")}</FieldLabel>
                <SegmentedControl
                  value={form.severity}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.severity = v;
                    })
                  }
                  options={severities}
                />
                {kind === "runtime" ? (
                  <FieldDescription>{t("alerts.rule.severityRuntime")}</FieldDescription>
                ) : null}
              </Field>
              <Field>
                <FieldLabel>{t("alerts.rule.channels")}</FieldLabel>
                {channels.length ? (
                  <div className="flex flex-wrap gap-1.5">
                    {channels.map((c) => (
                      <Chip
                        key={c.id}
                        selected={form.channels.includes(c.id)}
                        onClick={() => {
                          toggleChannel(c.id);
                        }}
                        className={cn(["max-w-full", !c.enabled && "opacity-60"])}
                      >
                        <Dynamic is={channelIcon(c.service)} />
                        <span className="truncate">{c.name}</span>
                      </Chip>
                    ))}
                  </div>
                ) : null}
                {bySeverity.length ? (
                  <FieldDescription>
                    {t("alerts.rule.bySeverity", {
                      names: bySeverity.map((x) => x.channel.name).join(", "),
                    })}
                  </FieldDescription>
                ) : !form.channels.length ? (
                  <FieldDescription>
                    {channels.length ? t("alerts.rule.channelsHint") : t("alerts.rule.noChannels")}
                  </FieldDescription>
                ) : null}
                {errors.channels ? <FieldError>{errors.channels}</FieldError> : null}
              </Field>
              {channels.length ? (
                <Field orientation="horizontal">
                  <Switch
                    id="ar-channels-only"
                    checked={form.channelsOnly}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.channelsOnly = v;
                      })
                    }
                  />
                  <FieldContent>
                    <FieldLabel htmlFor="ar-channels-only">
                      {t("alerts.rule.channelsOnly")}
                    </FieldLabel>
                    <FieldDescription>{t("alerts.rule.channelsOnlyHint")}</FieldDescription>
                  </FieldContent>
                </Field>
              ) : null}
              <Field data-invalid={!!errors.name}>
                <FieldLabel htmlFor="ar-name">{t("alerts.rule.name")}</FieldLabel>
                <Input
                  id="ar-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  placeholder={t(`alerts.choices.${form.choice}`)}
                  autoComplete="off"
                />
                {errors.name ? <FieldError>{errors.name}</FieldError> : null}
              </Field>
            </SheetSection>
            <SheetSection>
              <div className="bg-muted/50 flex flex-col gap-1 rounded-lg border px-3.5 py-3">
                <span className="text-muted-foreground text-sm">{t("alerts.rule.expression")}</span>
                <code className="font-mono text-xs">{preview?.expression ?? "…"}</code>
                {backtest ? (
                  <span className="text-muted-foreground text-sm">{backtest}</span>
                ) : null}
              </div>
              {message ? <ErrorAlert>{message}</ErrorAlert> : null}
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions form="alert-rule" busy={busy} onCancel={() => onOpenChange?.(false)}>
            {editing ? t("common.save") : t("alerts.rule.create")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
