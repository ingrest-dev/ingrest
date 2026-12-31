import EmptyRow from "@/components/EmptyRow";
import { useDebounced } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useEffect, useEffectEvent, useRef, useState } from "react";
import { Ban, Check, Gauge, Lock, Plus, Puzzle, Trash2, TriangleAlert } from "lucide-react";
import CronTaskLink from "@/components/cron/CronTaskLink";
import {
  createShieldRule,
  deleteShieldRule,
  previewShieldRule,
  updateShieldRule,
  type RulePreview,
  type ShieldRuleItem,
  type ShieldRuleSpec,
  type ShieldSiteItem,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import { describeError, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { currentLocale, tx } from "@/i18n";
import {
  chipValues,
  usesFingerprints,
  compact,
  countryName,
  exprOf,
  fieldOps,
  fields,
  geoFields,
  listFields,
  opLabel,
  ruleSpec,
  type CondDraft,
  type ShieldAction,
  type ShieldField,
  type ShieldRuleForm,
} from "./shield";
import { Chip } from "@/components/kit/chip";

type Props = {
  rule?: ShieldRuleItem | null;
  preset?: Partial<ShieldRuleSpec> | null;
  sites: ShieldSiteItem[];
  hits?: number;
  geoip: {
    country: boolean;
    asn: boolean;
  };
  fingerprints: boolean;
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function ShieldRuleSheet({
  rule = null,
  preset = null,
  sites,
  hits,
  geoip,
  fingerprints,
  open = false,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const locale = currentLocale();
  const [seq, setSeq] = useState(0);
  const [form, updateForm] = useImmer<ShieldRuleForm>({
    name: "",
    conditions: [],
    action: "block",
    ban: false,
    requests: 60,
    per: "minute",
    limitKey: "ip",
    limitHeader: "",
    logOnly: false,
    scope: "all",
    sites: [],
  });
  const { busy: saving, errors, message, run, clear } = useSubmit();
  const { busy: deleting, message: deleteError, run: runDelete } = useSubmit({ known: [] });
  const busy = saving || deleting;
  const [confirmDelete, setConfirmDelete] = useState(false);
  const managed = !!rule?.managed;
  const [trafficRun, setTrafficRun] = useState(0);
  const [traffic, setTraffic] = useState<RulePreview | null>(null);
  const [trafficError, setTrafficError] = useState("");
  const [trafficBusy, setTrafficBusy] = useState(false);
  const [seenOpen, setSeenOpen] = useState(open);
  if (seenOpen !== open) {
    setSeenOpen(open);
    setTraffic(null);
    setTrafficError("");
    if (open) {
      setTrafficRun((n) => n + 1);
      const r = rule ?? preset;
      const conds = r?.conditions ?? [
        {
          field: "path" as const,
          op: "starts" as const,
          values: [],
        },
      ];
      setSeq(seq + conds.length);
      updateForm((d) => {
        Object.assign(d, {
          name: r?.name ?? "",
          conditions: conds.map((c, i): CondDraft => ({
            key: seq + i + 1,
            field: c.field,
            op: c.op,
            header: ("header" in c ? c.header : undefined) ?? "",
            values: [...c.values],
          })),
          action: r?.action ?? "block",
          ban: !!r?.ban,
          requests: r?.limit?.requests ?? 60,
          per: r?.limit?.per ?? "minute",
          limitKey: r?.limit?.key ?? "ip",
          limitHeader: r?.limit?.header ?? "",
          logOnly: !!r?.log_only,
          scope: r?.sites?.length ? "some" : "all",
          sites: [...(r?.sites ?? [])],
        });
      });
      clear();
    }
  }
  function setField(i: number, f: ShieldField) {
    updateForm((d) => {
      const c = d.conditions[i]!;
      if (f !== c.field) c.values = [];
      c.field = f;
      if (!fieldOps[f].includes(c.op)) c.op = fieldOps[f][0]!;
    });
  }
  function addCondition() {
    const key = seq + 1;
    setSeq(key);
    updateForm((d) => {
      d.conditions.push({
        key,
        field: "path",
        op: "starts",
        header: "",
        values: [],
      });
    });
  }
  function convert(c: CondDraft, v: string) {
    const s = v.trim();
    if (c.field === "country" || c.field === "method") return s.toUpperCase();
    if (c.field === "asn") return s.replace(/^as/i, "");
    if (c.field === "ja4" && c.op !== "matches" && c.op !== "not_matches") return s.toLowerCase();
    return s;
  }
  const actions = [
    {
      value: "block" as ShieldAction,
      label: t("shield.actions.block"),
      hint: t("shield.rule.blockHint"),
      icon: Ban,
      tone: "text-destructive",
    },
    {
      value: "challenge" as ShieldAction,
      label: t("shield.actions.challenge"),
      hint: t("shield.rule.challengeHint"),
      icon: Puzzle,
      tone: "text-warning-fg",
    },
    {
      value: "limit" as ShieldAction,
      label: t("shield.actions.limit"),
      hint: t("shield.rule.limitHint"),
      icon: Gauge,
      tone: "text-warning-fg",
    },
    {
      value: "allow" as ShieldAction,
      label: t("shield.actions.allow"),
      hint: t("shield.rule.allowHint"),
      icon: Check,
      tone: "text-success",
    },
  ];
  const pers = [
    {
      value: "second" as const,
      label: t("shield.per.second"),
    },
    {
      value: "minute" as const,
      label: t("shield.per.minute"),
    },
  ];
  const scopes = [
    {
      value: "all" as const,
      label: t("shield.rule.allSites"),
    },
    {
      value: "some" as const,
      label: t("shield.rule.someSites"),
    },
  ];
  const spec = () => ruleSpec(form, rule?.disabled);
  const preview = exprOf(spec());
  const geoMissing = form.conditions.some(
    (c) => geoFields.has(c.field) && !geoip[c.field as "country" | "asn"],
  );
  const ready =
    !!form.name.trim() &&
    form.conditions.every((c) => c.values.length && (c.field !== "header" || c.header.trim())) &&
    (form.scope === "all" || form.sites.length > 0);
  const fingerprintsOff = !fingerprints && usesFingerprints(form.conditions);
  function toggleChip(i: number, v: string) {
    updateForm((d) => {
      const c = d.conditions[i]!;
      c.values = c.values.includes(v) ? c.values.filter((x) => x !== v) : [...c.values, v];
    });
  }
  const trafficKey = (() => {
    const body = spec();
    return JSON.stringify({
      c: body.conditions,
      s: body.sites,
    });
  })();
  const trafficReady =
    form.conditions.every((c) => c.values.length && (c.field !== "header" || c.header.trim())) &&
    (form.scope === "all" || form.sites.length > 0);
  const trafficSeq = useRef(0);
  async function runTraffic() {
    if (!open || !trafficReady) {
      setTraffic(null);
      return;
    }
    const id = ++trafficSeq.current;
    setTrafficBusy(true);
    setTrafficError("");
    try {
      const body = spec();
      const { data } = await previewShieldRule({
        query: {
          hours: 24,
        },
        body: {
          conditions: body.conditions,
          sites: body.sites,
        },
      });
      if (id === trafficSeq.current) setTraffic(data);
    } catch (err) {
      if (id === trafficSeq.current) {
        setTraffic(null);
        setTrafficError(describeError(err));
      }
    } finally {
      if (id === trafficSeq.current) setTrafficBusy(false);
    }
  }
  const debouncedKey = useDebounced(trafficKey, 700);
  const [seenKey, setSeenKey] = useState(debouncedKey);
  if (seenKey !== debouncedKey) {
    setSeenKey(debouncedKey);
    setTrafficRun((n) => n + 1);
  }
  const fireTraffic = useEffectEvent(() => void runTraffic());
  useEffect(() => {
    if (!trafficRun) return;
    const id = setTimeout(fireTraffic, 0);
    return () => clearTimeout(id);
  }, [trafficRun]);
  function condError(i: number) {
    return Object.entries(errors)
      .filter(([k]) => k.startsWith(`conditions[${i}]`))
      .map(([, v]) => v)
      .join("; ");
  }
  const formError =
    message || Object.entries(errors).find(([k]) => !k.startsWith("conditions["))?.[1] || "";
  async function save() {
    if (!ready || busy) return;
    await run(async () => {
      if (rule)
        await withSudo(() =>
          updateShieldRule({
            path: {
              id: rule.id,
            },
            body: spec(),
          }),
        );
      else
        await withSudo(() =>
          createShieldRule({
            body: spec(),
          }),
        );
      notifySuccess(t("shield.rule.saved"));
      onOpenChange?.(false);
    });
  }
  async function remove() {
    if (!rule) return;
    await runDelete(async () => {
      await withSudo(() =>
        deleteShieldRule({
          path: {
            id: rule.id,
          },
        }),
      );
      notifySuccess(t("shield.rule.deleted"));
      setConfirmDelete(false);
      onOpenChange?.(false);
    });
  }
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>{rule ? t("shield.rule.editTitle") : t("shield.rule.newTitle")}</SheetTitle>
            <SheetDescription>{t("shield.rule.hint")}</SheetDescription>
          </SheetHeader>
          <SheetBody>
            <form
              id="shield-rule"
              onSubmit={(e) => {
                e.preventDefault();
                void save();
              }}
              className="contents"
            >
              <SheetSection>
                {managed && (
                  <Alert>
                    <Lock />
                    <AlertDescription>{t("shield.rule.managedHint")}</AlertDescription>
                  </Alert>
                )}
                <Field data-invalid={!!errors.name || undefined}>
                  <FieldLabel htmlFor="sh-name">{t("shield.rule.name")}</FieldLabel>
                  <Input
                    id="sh-name"
                    value={form.name}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.name = e.target.value;
                      })
                    }
                    maxLength={80}
                    disabled={managed}
                    placeholder={t("shield.rule.namePlaceholder")}
                  />
                  {errors.name && <FieldError>{errors.name}</FieldError>}
                </Field>
              </SheetSection>
              <SheetSection
                title={t("shield.rule.conditions")}
                description={t("shield.rule.conditionsHint")}
                action={
                  !managed && form.conditions.length < 8 ? (
                    <Button type="button" variant="outline" onClick={addCondition}>
                      <Plus />
                      {t("shield.rule.addCondition")}
                    </Button>
                  ) : undefined
                }
              >
                <div className="flex flex-col gap-2">
                  {form.conditions.map((c, i) => (
                    <div key={c.key} className="flex flex-col gap-1">
                      <div className="grid grid-cols-[minmax(0,1fr)_120px_32px] gap-1.5 sm:grid-cols-[130px_120px_minmax(0,1fr)_32px]">
                        <Select
                          value={c.field}
                          disabled={managed}
                          onValueChange={(v) => setField(i, v as ShieldField)}
                        >
                          <SelectTrigger className="w-full">
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            {fields.map((f) => (
                              <SelectItem key={f} value={f}>
                                {t(`shield.fields.${f}`)}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                        <Select
                          value={c.op}
                          onValueChange={(v) =>
                            updateForm((d) => {
                              d.conditions[i]!.op = v as CondDraft["op"];
                            })
                          }
                          disabled={managed}
                        >
                          <SelectTrigger className="w-full font-mono">
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            {fieldOps[c.field].map((o) => (
                              <SelectItem key={o} value={o} className="font-mono text-xs">
                                {opLabel(o)}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                        {chipValues[c.field] ? (
                          <div className="col-span-3 row-start-2 flex flex-wrap gap-1 sm:col-span-1 sm:row-start-auto">
                            {(chipValues[c.field] ?? []).map((b) => (
                              <Chip
                                selected={c.values.includes(b)}
                                key={b}
                                disabled={managed}
                                onClick={() => {
                                  toggleChip(i, b);
                                }}
                              >
                                {c.field === "tls"
                                  ? tx(`shield.tlsFamilies.${b}`)
                                  : c.field === "file"
                                    ? t("shield.hiddenFile")
                                    : tx(`shield.bots.${b}`)}
                              </Chip>
                            ))}
                          </div>
                        ) : (
                          <TagsInput
                            value={c.values}
                            onValueChange={(v) =>
                              updateForm((d) => {
                                d.conditions[i]!.values = v;
                              })
                            }
                            disabled={managed}
                            addOnBlur={true}
                            addOnPaste={true}
                            delimiter={
                              listFields.has(c.field) ||
                              (c.field === "ja4" && c.op !== "matches" && c.op !== "not_matches")
                                ? /[\s,]+/
                                : "\n"
                            }
                            convertValue={(v: string) => convert(c, v)}
                            aria-invalid={!!condError(i) || undefined}
                            className="col-span-3 row-start-2 font-mono text-xs sm:col-span-1 sm:row-start-auto"
                          >
                            {c.values.map((v) => (
                              <TagsInputItem key={v} value={v}>
                                <TagsInputItemText />
                                <TagsInputItemDelete />
                              </TagsInputItem>
                            ))}
                            <TagsInputInput
                              placeholder={
                                c.values.length ? "" : t(`shield.placeholders.${c.field}`)
                              }
                              className="min-w-12 flex-1"
                            />
                          </TagsInput>
                        )}
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon"
                          disabled={managed || form.conditions.length === 1}
                          aria-label={t("common.delete")}
                          onClick={() => {
                            updateForm((d) => {
                              d.conditions.splice(i, 1);
                            });
                          }}
                          className="col-start-3 row-start-1 sm:col-start-auto sm:row-start-auto"
                        >
                          <Trash2 />
                        </Button>
                      </div>
                      {c.field === "header" && (
                        <Input
                          className="font-mono"
                          value={c.header}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.conditions[i]!.header = e.target.value;
                            })
                          }
                          disabled={managed}
                          placeholder={t("shield.rule.headerName")}
                        />
                      )}
                      {condError(i) && <FieldError>{condError(i)}</FieldError>}
                    </div>
                  ))}
                </div>
                {form.conditions.some((c) => c.field === "bot") && (
                  <p className="text-muted-foreground flex flex-wrap items-center gap-x-2 text-sm">
                    {t("shield.rule.botRanges")}
                    <CronTaskLink task="shield.bots" />
                  </p>
                )}
                {form.conditions.some(
                  (c) => c.field === "tls" || (c.field === "bot" && c.values.includes("spoofed")),
                ) && (
                  <p className="text-muted-foreground text-sm">
                    {t("shield.rule.fingerprintsHint")}
                  </p>
                )}
                {form.conditions.some((c) => geoFields.has(c.field)) && (
                  <p className="text-muted-foreground text-sm text-pretty">
                    {t("shield.rule.trustedBots")}
                  </p>
                )}
                {geoMissing && (
                  <Alert variant="warning">
                    <TriangleAlert />
                    <AlertDescription>{t("shield.rule.geoMissing")}</AlertDescription>
                  </Alert>
                )}
                {fingerprintsOff && (
                  <Alert variant="warning">
                    <TriangleAlert />
                    <AlertDescription>{t("shield.rule.fingerprintsOff")}</AlertDescription>
                  </Alert>
                )}
              </SheetSection>
              <SheetSection title={t("shield.rule.action")}>
                <ChoiceGroup
                  value={form.action}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.action = v;
                    })
                  }
                  aria-label={t("shield.rule.action")}
                  className="grid-cols-2"
                >
                  {actions.map((a) => (
                    <ChoiceTile
                      key={a.value}
                      value={a.value}
                      label={a.label}
                      sub={a.hint}
                      icon={a.icon}
                      iconClass={a.tone}
                      disabled={managed}
                    />
                  ))}
                </ChoiceGroup>
                {form.action === "block" && (
                  <Field orientation="horizontal" className="items-start">
                    <Switch
                      id="sh-ban"
                      checked={form.ban}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.ban = v;
                        })
                      }
                      disabled={managed}
                    />
                    <div className="flex flex-col gap-0.5">
                      <FieldLabel htmlFor="sh-ban">{t("shield.rule.ban")}</FieldLabel>
                      <FieldDescription>{t("shield.rule.banHint")}</FieldDescription>
                    </div>
                  </Field>
                )}
                {form.action === "limit" && (
                  <div className="grid grid-cols-2 gap-3">
                    <Field data-invalid={!!errors["limit.requests"] || undefined}>
                      <FieldLabel htmlFor="sh-req">{t("shield.rule.requests")}</FieldLabel>
                      <Input
                        id="sh-req"
                        value={form.requests}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.requests = Number(e.target.value);
                          })
                        }
                        type="number"
                        min={1}
                        max={100000}
                        disabled={managed}
                      />
                      {errors["limit.requests"] && (
                        <FieldError>{errors["limit.requests"]}</FieldError>
                      )}
                    </Field>
                    <Field>
                      <FieldLabel>{t("shield.rule.window")}</FieldLabel>
                      <SegmentedControl
                        value={form.per}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            d.per = v;
                          })
                        }
                        options={pers}
                        disabled={managed}
                      />
                    </Field>
                    <Field className="col-span-2">
                      <FieldLabel>{t("shield.rule.limitKey")}</FieldLabel>
                      <Select
                        value={form.limitKey}
                        onValueChange={(v) =>
                          updateForm((d) => {
                            d.limitKey = v as ShieldRuleForm["limitKey"];
                          })
                        }
                        disabled={managed}
                      >
                        <SelectTrigger className="w-full">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {["ip", "ip_path", "header", "ja4"].map((k) => (
                            <SelectItem key={k} value={k}>
                              {tx(`shield.rule.limitKeys.${k}`)}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <FieldDescription>
                        {t(`shield.rule.limitKeyHints.${form.limitKey}`)}
                      </FieldDescription>
                    </Field>
                    {form.limitKey === "header" && (
                      <Field
                        data-invalid={!!errors["limit.header"] || undefined}
                        className="col-span-2"
                      >
                        <FieldLabel htmlFor="sh-limit-header">
                          {t("shield.rule.limitHeader")}
                        </FieldLabel>
                        <Input
                          className="font-mono"
                          id="sh-limit-header"
                          value={form.limitHeader}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.limitHeader = e.target.value;
                            })
                          }
                          placeholder="X-Api-Key"
                          spellCheck="false"
                          disabled={managed}
                        />
                        {errors["limit.header"] && (
                          <FieldError>{errors["limit.header"]}</FieldError>
                        )}
                      </Field>
                    )}
                    <FieldDescription className="col-span-2">
                      {t("shield.rule.limitNote")}
                    </FieldDescription>
                  </div>
                )}
                <Field orientation="horizontal" className="items-start">
                  <Switch
                    id="sh-log"
                    checked={form.logOnly}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.logOnly = v;
                      })
                    }
                  />
                  <div className="flex flex-col gap-0.5">
                    <FieldLabel htmlFor="sh-log">{t("shield.rule.logOnly")}</FieldLabel>
                    <FieldDescription>{t("shield.rule.logOnlyHint")}</FieldDescription>
                  </div>
                </Field>
              </SheetSection>
              <SheetSection title={t("shield.rule.sites")}>
                <div>
                  <SegmentedControl
                    value={form.scope}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.scope = v;
                      })
                    }
                    options={scopes}
                  />
                </div>
                {form.scope === "some" && (
                  <div className="flex max-h-48 scroll-py-1 flex-col divide-y overflow-y-auto rounded-lg border">
                    {sites.map((s) => (
                      <label
                        key={s.id}
                        className="hover:bg-muted/50 flex cursor-pointer items-center gap-2.5 px-3 py-2 text-xs"
                      >
                        <Checkbox
                          checked={form.sites.includes(s.id)}
                          onCheckedChange={(v) => {
                            updateForm((d) => {
                              d.sites = v ? [...d.sites, s.id] : d.sites.filter((x) => x !== s.id);
                            });
                          }}
                        />
                        <span className="truncate">{s.domain || s.name}</span>
                        {s.mode === "off" && (
                          <span className="text-muted-foreground ml-auto text-xs">
                            {t("shield.modes.off")}
                          </span>
                        )}
                      </label>
                    ))}
                    {!sites.length && (
                      <EmptyRow className="py-4">{t("shield.sites.empty")}</EmptyRow>
                    )}
                  </div>
                )}
              </SheetSection>
              <SheetSection
                className="gap-3"
                title={
                  <>
                    {t("shield.traffic.title")}
                    {trafficBusy && <Spinner className="size-3.5" />}
                  </>
                }
              >
                <code className="bg-muted/50 rounded-md border px-3 py-2 font-mono text-xs [overflow-wrap:anywhere]">
                  {preview}
                </code>
                {hits !== undefined && (
                  <span className="text-muted-foreground text-xs">
                    {t("shield.rule.hits", { n: hits.toLocaleString(locale) })}
                  </span>
                )}
                {trafficError ? (
                  <span className="text-destructive-fg text-xs">{trafficError}</span>
                ) : !trafficReady ? (
                  <span className="text-muted-foreground text-xs">
                    {t("shield.traffic.incomplete")}
                  </span>
                ) : (
                  traffic && (
                    <>
                      <span className="text-xs font-medium">
                        {traffic.matched
                          ? t("shield.traffic.matched", {
                              n: traffic.matched.toLocaleString(locale),
                              ips: traffic.ips.toLocaleString(locale),
                              total: compact(traffic.scanned),
                            })
                          : t("shield.traffic.none", {
                              total: compact(traffic.scanned),
                            })}
                      </span>
                      {traffic.success > 0 && form.action !== "allow" && (
                        <span className="text-warning-fg text-xs">
                          {t("shield.traffic.success", {
                            n: traffic.success.toLocaleString(locale),
                          })}
                        </span>
                      )}
                      {!!traffic.approximate?.length && (
                        <span className="text-muted-foreground text-xs">
                          {t("shield.traffic.approximate", {
                            list: traffic.approximate.join(", "),
                          })}
                        </span>
                      )}
                      {traffic.matched > 0 && (
                        <div className="grid gap-3 sm:grid-cols-2">
                          <div className="flex min-w-0 flex-col gap-1">
                            <span className="text-muted-foreground text-xs uppercase">
                              {t("shield.traffic.topPaths")}
                            </span>
                            {traffic.top_paths.map((p) => (
                              <span
                                key={p.key}
                                className="flex justify-between gap-2 font-mono text-xs"
                              >
                                <span className="truncate">{p.key}</span>
                                <span className="text-muted-foreground tabular-nums">
                                  {compact(p.count)}
                                </span>
                              </span>
                            ))}
                          </div>
                          <div className="flex min-w-0 flex-col gap-1">
                            <span className="text-muted-foreground text-xs uppercase">
                              {t("shield.traffic.topIps")}
                            </span>
                            {traffic.top_ips.map((p) => (
                              <span
                                key={p.key}
                                className="flex justify-between gap-2 font-mono text-xs"
                              >
                                <span title={countryName(p.country)} className="truncate">
                                  {p.key}
                                  {p.country && (
                                    <span className="text-muted-foreground">{p.country}</span>
                                  )}
                                </span>
                                <span className="text-muted-foreground tabular-nums">
                                  {compact(p.count)}
                                </span>
                              </span>
                            ))}
                          </div>
                        </div>
                      )}
                      {traffic.truncated && (
                        <span className="text-muted-foreground text-xs">
                          {t("shield.traffic.truncated")}
                        </span>
                      )}
                    </>
                  )
                )}
                {formError && <ErrorAlert>{formError}</ErrorAlert>}
              </SheetSection>
            </form>
          </SheetBody>
          <SheetFooter>
            {rule && !managed && (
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
            >
              {t("common.cancel")}
            </Button>
            <Button type="submit" form="shield-rule" disabled={!ready || busy}>
              {busy && <Spinner />}
              {t("common.save")}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={t("shield.rule.deleteTitle")}
        message={t("shield.rule.deleteHint", {
          name: rule?.name ?? "",
        })}
        action={t("common.delete")}
        busy={busy}
        error={deleteError}
        onConfirm={() => void remove()}
      />
    </>
  );
}
