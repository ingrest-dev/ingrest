import { ownStorages } from "@/components/backups/backups";
import { type ElementType, useEffect, useEffectEvent, useRef, useState } from "react";
import type { Draft } from "immer";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { Dynamic } from "@/lib/dynamic";
import { tx } from "@/i18n";
import { runtimeLabel, systemRuntimes } from "@/components/containers/ctr";
import {
  Archive,
  Boxes,
  Database,
  Download,
  ExternalLink,
  FilePen,
  FileText,
  Globe,
  Info,
  Lock,
  MemoryStick,
  Network,
  ShieldHalf,
  SquareTerminal,
  Trash2,
  TriangleAlert,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import ChallengeNote from "@/components/certs/ChallengeNote";
import {
  deleteLibraryLocalApp,
  installLibraryApp,
  planLibraryInstall,
  type LibraryApp,
  type LibraryPlan,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import SegmentedControl from "@/components/SegmentedControl";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import ParamFields from "@/components/library/ParamFields";
import { appIcon, formatMemory, paramDefault, paramValues } from "@/components/library/library";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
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
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { useCurrentNode } from "@/composables/node";

type Props = {
  app: LibraryApp | null;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onInstalled?: () => void;
  onEdit?: (slug: string) => void;
};
export default function InstallSheet({
  app,
  open = false,
  onOpenChange,
  onInstalled,
  onEdit,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const m = app?.manifest;
  const needsPg = !!m?.needs?.includes("postgres");
  const node = useCurrentNode(open);
  const runtimes = systemRuntimes(node.data?.runtimes);
  const runtimeOptions = runtimes.map((k) => ({
    value: k,
    label: runtimeLabel(k),
    icon: () => <RuntimeIcon kind={k} />,
  }));
  const pg = useQuery({
    ...queries.postgres(),
    enabled: open && needsPg,
  });
  const pgManaged = (pg.data?.items ?? []).filter((i) => i.kind === "managed");
  const backups = useQuery({
    ...queries.backups(),
    enabled: open,
  });
  const storages = ownStorages(backups.data?.storages ?? []);
  const [form, updateForm] = useImmer({
    name: "",
    domain: "",
    tls: true,
    shield: true,
    runtime: "" as "docker" | "",
    postgres: "",
    pooled: false,
    storage: "none",
  });
  const pooler = useQuery({
    ...queries.pgPooler(form.postgres),
    enabled: open && needsPg && !!form.postgres,
  });
  const poolerOn = !!pooler.data?.enabled;
  const [values, setValues] = useState<Record<string, string | boolean>>({});
  const { busy, errors, message, run, fail, clear } = useSubmit();
  const [plan, setPlan] = useState<LibraryPlan | null>(null);
  const [planning, setPlanning] = useState(false);
  const [showCompose, setShowCompose] = useState(false);
  const [jobId, setJobId] = useState<string>();
  const [finished, setFinished] = useState("");
  type Form = typeof form;
  function pickDefaults(d: Draft<Form>) {
    if (!d.runtime && runtimes.length) d.runtime = runtimes[0]!;
    if (!d.postgres && pgManaged.length) {
      d.postgres = (pgManaged.find((i) => i.state === "running") ?? pgManaged[0]!).id;
      d.pooled = false;
    }
    if (d.storage === "none" && storages.length && m?.backup.volumes?.length)
      d.storage = storages[0]!.id;
  }
  const appKey = app && `${app.catalog}/${app.manifest.slug}`;
  const [seen, setSeen] = useState<{ open: boolean; app: string | null } | null>(null);
  if (!seen || seen.open !== open || seen.app !== appKey) {
    setSeen({ open, app: appKey });
    if (open && app) {
      const a = app;
      updateForm((d) => {
        Object.assign(d, {
          name: a.manifest.slug,
          domain: "",
          tls: true,
          shield: true,
          runtime: "",
          postgres: "",
          pooled: false,
          storage: "none",
        });
        pickDefaults(d);
      });
      setValues(Object.fromEntries(a.params.map((p) => [p.name, paramDefault(p)])));
      clear();
      setPlan(null);
      setShowCompose(false);
      setJobId(undefined);
      setFinished("");
    }
  }
  const [seenData, setSeenData] = useState({
    node: node.data,
    pg: pg.data,
    backups: backups.data,
  });
  if (seenData.node !== node.data || seenData.pg !== pg.data || seenData.backups !== backups.data) {
    setSeenData({ node: node.data, pg: pg.data, backups: backups.data });
    if (open && !jobId) updateForm(pickDefaults);
  }
  const body = (() => {
    const a = app;
    if (!a) return null;
    return {
      catalog: a.catalog,
      slug: a.manifest.slug,
      name: form.name.trim(),
      domain: form.domain.trim() || undefined,
      tls: !!form.domain.trim() && form.tls,
      shield: !!form.domain.trim() && form.shield,
      runtime: needsPg ? undefined : form.runtime || undefined,
      postgres: needsPg ? form.postgres || undefined : undefined,
      pooled: needsPg && form.pooled ? true : undefined,
      backup_storage: form.storage === "none" ? undefined : form.storage,
      params: paramValues(a.params, values),
    };
  })();
  const seq = useRef(0);
  const runPlan = useEffectEvent(async () => {
    const b = body;
    if (!b) return;
    const my = ++seq.current;
    setPlanning(true);
    try {
      const { data } = await planLibraryInstall({
        body: b,
      });
      if (my !== seq.current) return;
      setPlan(data);
      clear();
    } catch (e) {
      if (my !== seq.current) return;
      setPlan(null);
      fail(e);
    } finally {
      if (my === seq.current) setPlanning(false);
    }
  });
  const bodyKey = JSON.stringify(body);
  useEffect(() => {
    if (!open || bodyKey === "null" || jobId) return;
    const timer = setTimeout(() => void runPlan(), 350);
    return () => clearTimeout(timer);
  }, [open, bodyKey, jobId]);
  const stepIcons: Record<string, ElementType> = {
    pull: Download,
    postgres: Database,
    pooler: Network,
    stack: Boxes,
    hook: SquareTerminal,
    site: Globe,
    tls: Lock,
    shield: ShieldHalf,
    backup: Archive,
  };
  function stepText(kind: string, vars: Record<string, string>) {
    if (kind === "site")
      return tx(vars.websocket === "true" ? "library.steps.siteWs" : "library.steps.site", vars);
    if (kind === "pull") return t("library.steps.pull", { count: Number(vars.count) });
    if (kind === "backup")
      return tx("library.steps.backup", { ...vars, count: Number(vars.sources) });
    return tx(`library.steps.${kind}`, vars);
  }
  function install() {
    if (!body) return;
    return run(async () => {
      const { data } = await withSudo(() =>
        installLibraryApp({
          body: body!,
        }),
      );
      setJobId(data.job_id);
      void qc.invalidateQueries({
        queryKey: ["library-installs"],
      });
      void qc.invalidateQueries({
        queryKey: ["library-apps"],
      });
    });
  }
  function onFinished(status: string) {
    setFinished(status);
    void qc.invalidateQueries({
      queryKey: ["library-installs"],
    });
    void qc.invalidateQueries({
      queryKey: ["library-apps"],
    });
    if (status === "succeeded")
      notifySuccess(
        t("library.install.done", {
          name: form.name,
        }),
      );
  }
  function done() {
    onOpenChange?.(false);
    onInstalled?.();
  }
  const [removing, updateRemoving] = useImmer({
    open: false,
    busy: false,
    error: "",
  });
  async function removeLocal() {
    if (!app) return;
    updateRemoving((d) => {
      d.busy = true;
    });
    updateRemoving((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        deleteLibraryLocalApp({
          path: {
            slug: app!.manifest.slug,
          },
        }),
      );
      notifySuccess(
        t("library.local.deleted", {
          name: app!.manifest.name,
        }),
      );
      updateRemoving((d) => {
        d.open = false;
      });
      onOpenChange?.(false);
      void qc.invalidateQueries({
        queryKey: ["library-apps"],
      });
    } catch (e) {
      updateRemoving((d) => {
        d.error = fieldErrors(e).message || String(e);
      });
      notifyError(e);
    } finally {
      updateRemoving((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent>
          {m && (
            <SheetHeader className="flex-row items-start gap-3">
              <div className="bg-muted/50 flex size-11 shrink-0 items-center justify-center rounded-lg border">
                <Dynamic is={appIcon(m.icon)} className="size-5.5" />
              </div>
              <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                <SheetTitle className="truncate">
                  {t("library.install.title", {
                    name: m.name,
                  })}
                </SheetTitle>
                <SheetDescription className="text-sm">
                  {m.version}
                  {" · "}
                  {app?.catalog_name}
                  {!!m.requirements.memory && (
                    <>
                      {" · "}
                      {formatMemory(m.requirements.memory)}
                    </>
                  )}
                </SheetDescription>
              </div>
            </SheetHeader>
          )}
          {m && (
            <SheetBody>
              {jobId ? (
                <SheetSection>
                  <JobLog jobId={jobId} maxHeight="60vh" onFinished={onFinished} />
                  {finished === "succeeded" && m.notes && (
                    <Alert>
                      <Info />
                      <AlertDescription>{m.notes}</AlertDescription>
                    </Alert>
                  )}
                </SheetSection>
              ) : (
                <>
                  <SheetSection className="gap-3">
                    <p className="text-muted-foreground text-sm leading-relaxed">{m.description}</p>
                    <div className="flex flex-wrap gap-1.5">
                      {!!m.requirements.memory && (
                        <Badge variant="secondary">
                          <MemoryStick />
                          {formatMemory(m.requirements.memory)}
                        </Badge>
                      )}
                      {needsPg && (
                        <Badge variant="secondary">
                          <Database />
                          postgres
                        </Badge>
                      )}
                      {m.web_logs && (
                        <Badge variant="secondary" title={t("library.webLogsHint")}>
                          <FileText />
                          {t("library.webLogs")}
                        </Badge>
                      )}
                      {m.web?.websocket && <Badge variant="secondary">WebSocket</Badge>}
                      {m.license && <Badge variant="outline">{m.license}</Badge>}
                      {m.website && (
                        <a
                          href={m.website}
                          target="_blank"
                          rel="noopener"
                          className="text-muted-foreground hover:text-foreground inline-flex items-center gap-1 text-xs"
                        >
                          <ExternalLink className="size-3" />
                          {m.website.replace(/^https?:\/\//, "")}
                        </a>
                      )}
                    </div>
                  </SheetSection>
                  <SheetSection>
                    <FieldGroup className="gap-5">
                      <Field data-invalid={!!errors.name || undefined}>
                        <FieldLabel htmlFor="li-name">{t("library.install.name")}</FieldLabel>
                        <Input
                          className="font-mono"
                          id="li-name"
                          value={form.name}
                          onChange={(e) =>
                            updateForm((d) => {
                              d.name = e.target.value;
                            })
                          }
                          maxLength={40}
                        />
                        <FieldDescription>
                          /srv/stacks/
                          {form.name || m.slug}
                        </FieldDescription>
                        {errors.name && <FieldError>{errors.name}</FieldError>}
                      </Field>
                      {m.web && (
                        <>
                          <Field data-invalid={!!errors.domain || undefined}>
                            <FieldLabel htmlFor="li-domain">
                              {t("library.install.domain")}
                            </FieldLabel>
                            <Input
                              className="font-mono"
                              id="li-domain"
                              value={form.domain}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.domain = e.target.value;
                                })
                              }
                              placeholder={`${m.slug}.example.com`}
                            />
                            <FieldDescription>{t("library.install.domainHint")}</FieldDescription>
                            {errors.domain && <FieldError>{errors.domain}</FieldError>}
                          </Field>
                          {form.domain.trim() && (
                            <>
                              <Field orientation="horizontal">
                                <FieldContent>
                                  <FieldLabel htmlFor="li-tls">
                                    {t("library.install.tls")}
                                  </FieldLabel>
                                  <FieldDescription>
                                    {t("library.install.tlsHint")}
                                  </FieldDescription>
                                  {form.tls && <ChallengeNote domain={form.domain.trim()} />}
                                </FieldContent>
                                <Switch
                                  id="li-tls"
                                  checked={form.tls}
                                  onCheckedChange={(v) =>
                                    updateForm((d) => {
                                      d.tls = v;
                                    })
                                  }
                                />
                              </Field>
                              <Field orientation="horizontal">
                                <FieldContent>
                                  <FieldLabel htmlFor="li-shield">
                                    {t("library.install.shield")}
                                  </FieldLabel>
                                  <FieldDescription>
                                    {t("library.install.shieldHint")}
                                  </FieldDescription>
                                </FieldContent>
                                <Switch
                                  id="li-shield"
                                  checked={form.shield}
                                  onCheckedChange={(v) =>
                                    updateForm((d) => {
                                      d.shield = v;
                                    })
                                  }
                                />
                              </Field>
                            </>
                          )}
                        </>
                      )}
                      {needsPg && (
                        <Field data-invalid={!!errors.postgres || undefined}>
                          <FieldLabel>{t("library.install.postgres")}</FieldLabel>
                          {pg.isPending ? (
                            <Skeleton className="h-9" />
                          ) : pgManaged.length ? (
                            <Select
                              value={form.postgres}
                              onValueChange={(v) =>
                                updateForm((d) => {
                                  if (d.postgres !== v) d.pooled = false;
                                  d.postgres = v;
                                })
                              }
                            >
                              <SelectTrigger className="w-full">
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                {pgManaged.map((i) => (
                                  <SelectItem key={i.id} value={i.id}>
                                    {i.name}
                                    {" · PostgreSQL "}
                                    {i.major}
                                    {" · "}
                                    {i.runtime}
                                  </SelectItem>
                                ))}
                              </SelectContent>
                            </Select>
                          ) : (
                            <FieldDescription>{t("library.install.noPostgres")}</FieldDescription>
                          )}
                          {pgManaged.length > 0 && (
                            <FieldDescription>
                              {t("library.install.postgresHint", {
                                name: form.name || m.slug,
                              })}
                            </FieldDescription>
                          )}
                          {errors.postgres && <FieldError>{errors.postgres}</FieldError>}
                        </Field>
                      )}
                      {needsPg && (poolerOn || form.pooled) ? (
                        <Field orientation="horizontal" data-invalid={!!errors.pooled || undefined}>
                          <FieldContent>
                            <FieldLabel htmlFor="li-pooled">
                              {t("library.install.pooled")}
                            </FieldLabel>
                            <FieldDescription>{t("library.install.pooledHint")}</FieldDescription>
                            {m.pooler && (
                              <FieldDescription>
                                {t(`library.install.pooler.${m.pooler}`)}
                              </FieldDescription>
                            )}
                            {errors.pooled && <FieldError>{errors.pooled}</FieldError>}
                          </FieldContent>
                          <Switch
                            id="li-pooled"
                            checked={form.pooled}
                            onCheckedChange={(v) =>
                              updateForm((d) => {
                                d.pooled = v;
                              })
                            }
                          />
                        </Field>
                      ) : (
                        runtimes.length > 1 && (
                          <Field data-invalid={!!errors.runtime || undefined}>
                            <FieldLabel>{t("library.install.runtime")}</FieldLabel>
                            <SegmentedControl
                              value={form.runtime}
                              onValueChange={(v) =>
                                updateForm((d) => {
                                  d.runtime = v;
                                })
                              }
                              options={runtimeOptions}
                            />
                            {errors.runtime && <FieldError>{errors.runtime}</FieldError>}
                          </Field>
                        )
                      )}
                      <Field data-invalid={!!errors.backup_storage || undefined}>
                        <FieldLabel>{t("library.install.backup")}</FieldLabel>
                        <Select
                          value={form.storage}
                          onValueChange={(v) =>
                            updateForm((d) => {
                              d.storage = v;
                            })
                          }
                        >
                          <SelectTrigger className="w-full">
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectItem value="none">{t("library.install.noBackup")}</SelectItem>
                            {storages.map((s) => (
                              <SelectItem key={s.id} value={s.id}>
                                {s.name}
                                {" · "}
                                {s.kind}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                        <FieldDescription>{t("library.install.backupHint")}</FieldDescription>
                        {errors.backup_storage && <FieldError>{errors.backup_storage}</FieldError>}
                      </Field>
                      {app && app.params.length > 0 && (
                        <ParamFields
                          value={values}
                          onValueChange={setValues}
                          params={app.params}
                          errors={errors}
                        />
                      )}
                    </FieldGroup>
                  </SheetSection>
                  <SheetSection
                    className="gap-2.5"
                    title={
                      <>
                        {t("library.install.steps")}
                        {planning && <Spinner className="size-3.5" />}
                      </>
                    }
                    action={
                      <Button
                        variant="outline"
                        disabled={!plan}
                        onClick={() => {
                          setShowCompose(!showCompose);
                        }}
                      >
                        {showCompose
                          ? t("library.install.hideCompose")
                          : t("library.install.showCompose")}
                      </Button>
                    }
                  >
                    {plan ? (
                      <>
                        {plan.steps.map((s, i) => (
                          <div key={i} className="flex items-start gap-2.5 text-xs">
                            <Dynamic
                              is={stepIcons[s.kind] ?? Boxes}
                              className="text-muted-foreground mt-0.75 size-3.5 shrink-0"
                            />
                            <span className="text-foreground/90 min-w-0 break-words">
                              {stepText(s.kind, s.vars)}
                            </span>
                          </div>
                        ))}
                        {plan.warnings.map((w) => (
                          <div key={w} className="text-warning-fg flex items-start gap-2.5 text-xs">
                            <TriangleAlert className="mt-0.75 size-3.5 shrink-0" />
                            {t(`library.warnings.${w}`, {
                              port: plan.port,
                            })}
                          </div>
                        ))}
                      </>
                    ) : planning ? (
                      <Skeleton className="h-24" />
                    ) : (
                      <span className="text-muted-foreground text-xs">
                        {t("library.install.fixErrors")}
                      </span>
                    )}
                    {showCompose && plan && (
                      <>
                        <CodeView
                          text={plan.compose}
                          title="compose.yml"
                          maxHeight="420px"
                          className="mt-1.5"
                        />
                        <CodeView text={plan.env} title=".env" maxHeight="260px" />
                      </>
                    )}
                    {message && <ErrorAlert>{message}</ErrorAlert>}
                  </SheetSection>
                </>
              )}
            </SheetBody>
          )}
          <SheetFooter>
            {jobId ? (
              <Button disabled={!finished} onClick={done}>
                {t("library.install.toInstalled")}
              </Button>
            ) : (
              <>
                {app?.catalog === "local" && (
                  <>
                    <Button
                      variant="destructive"
                      onClick={() => {
                        updateRemoving((d) => {
                          Object.assign(d, {
                            open: true,
                            error: "",
                          });
                        });
                      }}
                    >
                      <Trash2 />
                      {t("common.delete")}
                    </Button>
                    <Button
                      variant="outline"
                      onClick={() => {
                        if (m) onEdit?.(m.slug);
                      }}
                      className="mr-auto"
                    >
                      <FilePen />
                      {t("library.local.edit")}
                    </Button>
                  </>
                )}
                <Button
                  variant="outline"
                  onClick={() => {
                    onOpenChange?.(false);
                  }}
                >
                  {t("common.cancel")}
                </Button>
                <Button disabled={busy || !plan || planning} onClick={install}>
                  {busy && <Spinner />}
                  {t("library.install.submit")}
                </Button>
              </>
            )}
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={removing.open}
        onOpenChange={(v) =>
          updateRemoving((d) => {
            d.open = v;
          })
        }
        title={t("library.local.deleteTitle", {
          name: m?.name ?? "",
        })}
        message={t("library.local.deleteText")}
        action={t("common.delete")}
        busy={removing.busy}
        error={removing.error}
        onConfirm={removeLocal}
      />
    </>
  );
}
