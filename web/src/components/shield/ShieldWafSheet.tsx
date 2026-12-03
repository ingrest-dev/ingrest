import EmptyRow from "@/components/EmptyRow";
import { LinkButton } from "@/components/kit/link-button";
import FormActions from "@/components/FormActions";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { Plus, RefreshCw, ShieldCheck, Trash2, TriangleAlert } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  setShieldSiteWaf,
  setShieldWaf,
  updateShieldCrs,
  type ShieldSiteItem,
  type ShieldWaf,
  type WafExclusion,
  type WafSite,
} from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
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
import { formatRelative } from "@/composables/datetime";
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";

type Mode = "off" | WafSite["mode"];
type Row = {
  id: string;
  name: string;
  mode: Mode;
  paranoia: number;
  inbound: number | "";
  outbound: number | "";
};
type Exclusion = Omit<WafExclusion, "rule"> & {
  rule: number | "";
  key: number;
  site: string;
};
const ALL = "*";
const num = (v: string): number | "" => (v === "" ? "" : Number(v));
type Props = {
  waf: ShieldWaf | undefined;
  sites: ShieldSiteItem[];
  site?: string;
  prefill?: {
    rule: number;
    site?: string;
    path?: string;
  } | null;
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
const onlyFor = (e: WafExclusion, site: string) => e.sites?.length === 1 && e.sites[0] === site;
const appliesTo = (e: WafExclusion, site: string) => !e.sites?.length || e.sites.includes(site);

export default function ShieldWafSheet({
  waf,
  sites,
  site,
  prefill,
  open = false,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [rows, updateRows] = useImmer<Row[]>([]);
  const [exclusions, updateExclusions] = useImmer<Exclusion[]>([]);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState("");
  const [seq, setSeq] = useState(0);
  const [seenOpen, setSeenOpen] = useState(open);
  if (seenOpen !== open) {
    setSeenOpen(open);
    if (open && waf) {
      const w = waf;
      setErrors({});
      setMessage("");
      updateRows(
        sites
          .filter((s) => !site || s.id === site)
          .map((s) => {
            const p = w.sites[s.id];
            return {
              id: s.id,
              name: s.domain || s.name,
              mode: p?.mode ?? "off",
              paranoia: p?.paranoia ?? 1,
              inbound: p?.inbound ?? 5,
              outbound: p?.outbound ?? 4,
            };
          }),
      );
      const list: Exclusion[] = w.exclusions
        .filter((e) => !site || onlyFor(e, site))
        .map((e, i) => ({
          ...e,
          key: seq + i,
          site: e.sites?.length === 1 ? e.sites[0]! : ALL,
        }));
      if (prefill)
        list.push({
          key: seq + list.length,
          rule: prefill.rule,
          path: prefill.path ?? "",
          target: "",
          note: "",
          site: site ?? prefill.site ?? ALL,
        });
      setSeq(seq + list.length);
      updateExclusions(list);
    }
  }
  const modes = [
    {
      value: "off" as const,
      label: t("shield.waf.modes.off"),
    },
    {
      value: "detect" as const,
      label: t("shield.waf.modes.detect"),
    },
    {
      value: "block" as const,
      label: t("shield.waf.modes.block"),
    },
  ];
  const paranoia = [1, 2, 3, 4];
  const siteName =
    site && (sites.find((s) => s.id === site)?.domain || sites.find((s) => s.id === site)?.name);
  const shared = site
    ? (waf?.exclusions ?? []).filter((e) => appliesTo(e, site) && !onlyFor(e, site))
    : [];
  const crs = waf?.crs;
  function addExclusion() {
    const key = seq;
    setSeq(seq + 1);
    updateExclusions((d) => {
      d.push({
        key,
        rule: 0,
        target: "",
        path: "",
        note: "",
        site: site ?? ALL,
      });
    });
  }
  function err(path: string) {
    return errors[path];
  }
  async function save() {
    setBusy("save");
    setErrors({});
    setMessage("");
    const sites: Record<string, WafSite> = {};
    for (const r of rows) {
      if (r.mode !== "off")
        sites[r.id] = {
          mode: r.mode,
          paranoia: r.paranoia,
          inbound: Number(r.inbound),
          outbound: Number(r.outbound),
        };
    }
    const list = exclusions.map((e) => ({
      id: e.id,
      rule: Number(e.rule),
      target: e.target?.trim() || undefined,
      path: e.path?.trim() || undefined,
      note: e.note?.trim() || undefined,
      sites: e.site === ALL ? undefined : [e.site],
    }));
    try {
      if (site)
        await setShieldSiteWaf({
          path: { id: site },
          body: { profile: sites[site], exclusions: list },
        });
      else
        await setShieldWaf({
          body: {
            sites,
            exclusions: list,
          },
        });
      await qc.invalidateQueries({
        queryKey: ["shield"],
      });
      notifySuccess(t("shield.waf.saved"));
      onOpenChange?.(false);
    } catch (e) {
      const fe = fieldErrors(e);
      const next = Object.fromEntries(
        Object.entries(fe.fields).map(([k, v]) => [
          site ? k.replace(/^profile\./, `sites.${site}.`) : k,
          v,
        ]),
      );
      setErrors(next);
      const hidden = Object.entries(next).filter(([k]) => !/\.(target|path|rule|note)$/.test(k));
      setMessage(fe.message || hidden.map(([k, v]) => `${k}: ${v}`).join("\n"));
    } finally {
      setBusy("");
    }
  }
  async function updateCrs() {
    setBusy("crs");
    try {
      const { data } = await updateShieldCrs({
        body: {},
      });
      await qc.invalidateQueries({
        queryKey: ["shield"],
      });
      notifySuccess(
        t("shield.waf.crsUpdated", {
          v: data.version,
        }),
      );
    } catch (e) {
      notifyError(e);
    } finally {
      setBusy("");
    }
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>{siteName ? `WAF · ${siteName}` : "OWASP CRS"}</SheetTitle>
          <SheetDescription>{t("shield.waf.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="shield-waf"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
            className="contents"
          >
            <SheetSection
              title={
                <>
                  <ShieldCheck
                    className={cn([
                      "size-4",
                      crs?.installed ? "text-success" : "text-muted-foreground/70",
                    ])}
                  />
                  {"Core Rule Set "}
                  {crs?.version}
                </>
              }
              description={
                <>
                  {crs?.installed
                    ? [
                        t("shield.waf.ruleFiles", { n: crs.rules }),
                        crs.updated_at
                          ? t("shield.settings.updated", {
                              at: formatRelative(crs.updated_at),
                            })
                          : "",
                      ]
                        .filter(Boolean)
                        .join(" · ")
                    : t("shield.waf.crsMissing")}
                  {crs?.previous && (
                    <>
                      {" · "}
                      {t("shield.waf.previous", {
                        v: crs.previous,
                      })}
                    </>
                  )}
                </>
              }
              action={
                <Button
                  type="button"
                  variant="outline"
                  disabled={!!busy}
                  onClick={() => void updateCrs()}
                >
                  {busy === "crs" ? <Spinner swap /> : <RefreshCw />}
                  {crs?.installed ? t("shield.waf.updateCrs") : t("shield.waf.installCrs")}
                </Button>
              }
            >
              {waf && !waf.module && (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("shield.waf.noModule")}</AlertDescription>
                  <AlertAction>
                    <LinkButton variant="outline" to="/webserver#modules">
                      {t("shield.waf.openModules")}
                    </LinkButton>
                  </AlertAction>
                </Alert>
              )}
            </SheetSection>
            <SheetSection
              title={site ? t("shield.waf.profile") : t("shield.waf.sites")}
              description={site ? undefined : t("shield.waf.sitesHint")}
            >
              {!rows.length ? (
                <EmptyRow className="py-4">{t("shield.sites.empty")}</EmptyRow>
              ) : (
                <div className="divide-y rounded-lg border">
                  {rows.map((r) => (
                    <div key={r.id} className="flex flex-col gap-2.5 px-3 py-2.5">
                      <div className="flex flex-wrap items-center gap-3">
                        <span className="min-w-36 flex-1 truncate text-sm font-medium">
                          {site ? t("shield.waf.mode") : r.name}
                        </span>
                        <SegmentedControl
                          value={r.mode}
                          onValueChange={(v) =>
                            updateRows((d) => {
                              d.find((x) => x.id === r.id)!.mode = v;
                            })
                          }
                          options={modes}
                          size="sm"
                        />
                      </div>
                      {r.mode !== "off" && (
                        <div className="grid grid-cols-3 gap-2">
                          <Field>
                            <FieldLabel className="text-sm font-normal">
                              {t("shield.waf.paranoia")}
                            </FieldLabel>
                            <Select
                              value={String(r.paranoia)}
                              onValueChange={(v) =>
                                updateRows((d) => {
                                  d.find((x) => x.id === r.id)!.paranoia = Number(v);
                                })
                              }
                            >
                              <SelectTrigger size="sm" className="w-full">
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                {paranoia.map((p) => (
                                  <SelectItem key={p} value={String(p)}>
                                    {"PL"}
                                    {p}
                                  </SelectItem>
                                ))}
                              </SelectContent>
                            </Select>
                          </Field>
                          <Field data-invalid={!!err(`sites.${r.id}.inbound`) || undefined}>
                            <FieldLabel htmlFor={`waf-in-${r.id}`} className="text-sm font-normal">
                              {t("shield.waf.inbound")}
                            </FieldLabel>
                            <Input
                              id={`waf-in-${r.id}`}
                              value={r.inbound}
                              onChange={(ev) =>
                                updateRows((d) => {
                                  d.find((x) => x.id === r.id)!.inbound = num(ev.target.value);
                                })
                              }
                              type="number"
                              min={1}
                              max={10000}
                            />
                          </Field>
                          <Field data-invalid={!!err(`sites.${r.id}.outbound`) || undefined}>
                            <FieldLabel htmlFor={`waf-out-${r.id}`} className="text-sm font-normal">
                              {t("shield.waf.outbound")}
                            </FieldLabel>
                            <Input
                              id={`waf-out-${r.id}`}
                              value={r.outbound}
                              onChange={(ev) =>
                                updateRows((d) => {
                                  d.find((x) => x.id === r.id)!.outbound = num(ev.target.value);
                                })
                              }
                              type="number"
                              min={1}
                              max={10000}
                            />
                          </Field>
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              )}
              <p className="text-muted-foreground text-sm">{t("shield.waf.paranoiaHint")}</p>
            </SheetSection>
            <SheetSection
              title={t("shield.waf.exclusions")}
              description={
                site ? t("shield.waf.siteExclusionsHint") : t("shield.waf.exclusionsHint")
              }
              action={
                <Button type="button" variant="outline" onClick={addExclusion}>
                  <Plus />
                  {t("shield.waf.addExclusion")}
                </Button>
              }
            >
              {!exclusions.length ? (
                <EmptyRow className="py-4">{t("shield.waf.noExclusions")}</EmptyRow>
              ) : (
                <div className="divide-y rounded-lg border">
                  {exclusions.map((e, i) => (
                    <div key={e.key} className="flex flex-col gap-2 p-3">
                      <div
                        className={cn([
                          "grid gap-2",
                          site
                            ? "grid-cols-[minmax(0,1fr)_32px]"
                            : "grid-cols-[110px_minmax(0,1fr)_32px]",
                        ])}
                      >
                        <Field data-invalid={!!err(`exclusions[${i}].rule`) || undefined}>
                          <FieldLabel htmlFor={`waf-rule-${e.key}`} className="text-sm font-normal">
                            {t("shield.waf.rule")}
                          </FieldLabel>
                          <Input
                            className="font-mono"
                            id={`waf-rule-${e.key}`}
                            value={e.rule}
                            onChange={(ev) =>
                              updateExclusions((d) => {
                                d[i]!.rule = num(ev.target.value);
                              })
                            }
                            type="number"
                            min={1}
                            max={999999}
                            placeholder="942100"
                          />
                        </Field>
                        {site ? null : (
                          <Field>
                            <FieldLabel className="text-sm font-normal">
                              {t("shield.waf.site")}
                            </FieldLabel>
                            <Select
                              value={e.site}
                              onValueChange={(v) =>
                                updateExclusions((d) => {
                                  d[i]!.site = v;
                                })
                              }
                            >
                              <SelectTrigger size="sm" className="w-full">
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                <SelectItem value={ALL}>{t("shield.waf.allSites")}</SelectItem>
                                {sites.map((s) => (
                                  <SelectItem key={s.id} value={s.id}>
                                    {s.domain || s.name}
                                  </SelectItem>
                                ))}
                              </SelectContent>
                            </Select>
                          </Field>
                        )}
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          aria-label={t("common.delete")}
                          onClick={() => {
                            updateExclusions((d) => {
                              d.splice(i, 1);
                            });
                          }}
                          className="mt-auto"
                        >
                          <Trash2 />
                        </Button>
                      </div>
                      <div className="grid grid-cols-2 gap-2">
                        <Field data-invalid={!!err(`exclusions[${i}].target`) || undefined}>
                          <FieldLabel
                            htmlFor={`waf-target-${e.key}`}
                            className="text-sm font-normal"
                          >
                            {t("shield.waf.target")}
                          </FieldLabel>
                          <Input
                            className="font-mono"
                            id={`waf-target-${e.key}`}
                            value={e.target}
                            onChange={(ev) =>
                              updateExclusions((d) => {
                                d[i]!.target = ev.target.value;
                              })
                            }
                            placeholder="ARGS:comment"
                          />
                          {err(`exclusions[${i}].target`) && (
                            <FieldError>{err(`exclusions[${i}].target`)}</FieldError>
                          )}
                        </Field>
                        <Field data-invalid={!!err(`exclusions[${i}].path`) || undefined}>
                          <FieldLabel htmlFor={`waf-path-${e.key}`} className="text-sm font-normal">
                            {t("shield.waf.path")}
                          </FieldLabel>
                          <Input
                            className="font-mono"
                            id={`waf-path-${e.key}`}
                            value={e.path}
                            onChange={(ev) =>
                              updateExclusions((d) => {
                                d[i]!.path = ev.target.value;
                              })
                            }
                            placeholder="/admin"
                          />
                          {err(`exclusions[${i}].path`) && (
                            <FieldError>{err(`exclusions[${i}].path`)}</FieldError>
                          )}
                        </Field>
                      </div>
                      <Input
                        value={e.note}
                        onChange={(ev) =>
                          updateExclusions((d) => {
                            d[i]!.note = ev.target.value;
                          })
                        }
                        placeholder={t("shield.waf.note")}
                        maxLength={200}
                      />
                      {(err(`exclusions[${i}].rule`) || err(`exclusions[${i}].note`)) && (
                        <FieldError>
                          {err(`exclusions[${i}].rule`) || err(`exclusions[${i}].note`)}
                        </FieldError>
                      )}
                    </div>
                  ))}
                </div>
              )}
              {shared.length > 0 && (
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-dashed px-3 py-2.5">
                  <div className="flex min-w-0 flex-col gap-1">
                    <span className="text-sm font-medium">
                      {t("shield.waf.shared", { count: shared.length })}
                    </span>
                    <span className="text-muted-foreground font-mono text-xs break-words">
                      {shared
                        .map((e) => [e.rule, e.target, e.path].filter(Boolean).join(" "))
                        .join(" · ")}
                    </span>
                  </div>
                  <LinkButton variant="outline" to="/shield#rules">
                    {t("shield.waf.editShared")}
                  </LinkButton>
                </div>
              )}
              {message && <ErrorAlert>{message}</ErrorAlert>}
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="shield-waf"
            busy={busy === "save"}
            disabled={!!busy || !waf || (!!site && !rows.length)}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("common.save")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
