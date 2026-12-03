import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { type ElementType, useState } from "react";
import { useImmer } from "use-immer";
import { Dynamic } from "@/lib/dynamic";
import {
  Archive,
  ArrowUpCircle,
  Boxes,
  CircleAlert,
  Database,
  ExternalLink,
  FolderX,
  Globe,
  HardDrive,
  History,
  Info,
  Network,
  Trash2,
  TriangleAlert,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { queries } from "@/queries";
import {
  changeLibraryInstall,
  configureLibraryInstall,
  getLibraryInstall,
  planLibraryChange,
  planLibraryConfigure,
  uninstallLibraryApp,
  type LibraryChange,
  type LibraryConfigure,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import StatusDot from "@/components/StatusDot";
import ParamFields from "@/components/library/ParamFields";
import {
  appIcon,
  busyStatuses,
  configureBody as buildConfigure,
  installTone,
  paramDefault,
} from "@/components/library/library";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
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
import { formatRelative } from "@/composables/datetime";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

type Props = {
  id: string | null;
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function InstalledSheet({ id, open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const detail = useQuery({
    queryKey: ["library-installs", id],
    queryFn: async () =>
      (
        await getLibraryInstall({
          path: {
            id: id!,
          },
        })
      ).data,
    enabled: open && !!id,
    refetchInterval: (q) => (q.state.data && busyStatuses.has(q.state.data.status) ? 3000 : false),
  });
  const app = detail.data;
  const busy = !!app && busyStatuses.has(app.status);
  const [jobId, setJobId] = useState<string>();
  const [values, setValues] = useState<Record<string, string | boolean>>({});
  const [domain, setDomain] = useState("");
  const [pooled, setPooled] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const pooler = useQuery({
    ...queries.pgPooler(app?.pg_instance ?? ""),
    enabled: open && !!app?.pg_database,
  });
  const poolerOn = !!pooler.data?.enabled;
  const [baseline, setBaseline] = useState("");
  function reset() {
    const a = app;
    if (!a) return;
    const v = Object.fromEntries(
      a.schema.map((p) => {
        if (p.secret) return [p.name, ""];
        if (p.type === "boolean") return [p.name, a.params[p.name] === "true"];
        return [p.name, a.params[p.name] ?? paramDefault(p)];
      }),
    ) as Record<string, string | boolean>;
    const d = a.domain ?? "";
    const pl = !!a.pg_pooled;
    setValues(v);
    setDomain(d);
    setPooled(pl);
    setErrors({});
    setBaseline(JSON.stringify([v, d, pl]));
  }
  const updatedAt = app?.updated_at;
  const [seenUpdated, setSeenUpdated] = useState<{ v: string | undefined } | null>(null);
  if (!seenUpdated || seenUpdated.v !== updatedAt) {
    setSeenUpdated({ v: updatedAt });
    reset();
  }
  const [prevOpen, setPrevOpen] = useState(open);
  if (prevOpen !== open) {
    setPrevOpen(open);
    if (open) setJobId(undefined);
  }
  const dirty = JSON.stringify([values, domain, pooled]) !== baseline;
  function configureBody(): LibraryConfigure {
    return buildConfigure(app!, values, domain, pooled);
  }
  const [change, updateChange] = useImmer({
    open: false,
    mode: "" as "upgrade" | "rollback" | "configure",
    loading: false,
    busy: false,
    backup: true,
    data: null as LibraryChange | null,
    pooled: undefined as boolean | undefined,
    error: "",
  });
  async function preview(mode: "upgrade" | "rollback" | "configure") {
    if (!app) return;
    updateChange((d) => {
      Object.assign(d, {
        open: true,
        mode,
        loading: true,
        data: null,
        pooled: mode === "configure" ? configureBody().pooled : undefined,
        error: "",
        backup: mode === "upgrade",
      });
    });
    try {
      {
        const next = (
          await withSudo(() =>
            mode === "configure"
              ? planLibraryConfigure({
                  path: {
                    id: app.id,
                  },
                  body: configureBody(),
                })
              : planLibraryChange({
                  path: {
                    id: app.id,
                  },
                  query: {
                    mode,
                  },
                }),
          )
        ).data;
        updateChange((d) => {
          d.data = next;
        });
      }
    } catch (e) {
      const fe = fieldErrors(e);
      if (isSudoCanceled(e)) {
        updateChange((d) => {
          d.open = false;
        });
      } else if (mode === "configure" && Object.keys(fe.fields).length) {
        setErrors(fe.fields);
        updateChange((d) => {
          d.open = false;
        });
      } else
        updateChange((d) => {
          d.error = fe.message || describeError(e);
        });
    } finally {
      updateChange((d) => {
        d.loading = false;
      });
    }
  }
  async function apply() {
    if (!app) return;
    updateChange((d) => {
      d.busy = true;
    });
    try {
      const id = app.id;
      const { data } = await withSudo(() =>
        change.mode === "configure"
          ? configureLibraryInstall({
              path: {
                id,
              },
              body: configureBody(),
            })
          : changeLibraryInstall({
              path: {
                id,
              },
              body: {
                mode: change.mode as "upgrade" | "rollback",
                backup: change.backup && !!change.data?.backup,
              },
            }),
      );
      setJobId(data.job_id);
      updateChange((d) => {
        d.open = false;
      });
      void qc.invalidateQueries({
        queryKey: ["library-installs"],
      });
    } catch (e) {
      updateChange((d) => {
        d.error = fieldErrors(e).message || describeError(e);
      });
    } finally {
      updateChange((d) => {
        d.busy = false;
      });
    }
  }
  function onFinished(status: string) {
    void qc.invalidateQueries({
      queryKey: ["library-installs"],
    });
    void qc.invalidateQueries({
      queryKey: ["library-apps"],
    });
    if (status === "succeeded")
      notifySuccess(
        t("library.installed.jobDone", {
          name: app?.name ?? "",
        }),
      );
  }
  const [removing, updateRemoving] = useImmer({
    open: false,
    busy: false,
    error: "",
    volumes: false,
    database: false,
    backups: false,
  });
  async function uninstall() {
    if (!app) return;
    updateRemoving((d) => {
      d.busy = true;
    });
    updateRemoving((d) => {
      d.error = "";
    });
    try {
      const { data } = await withSudo(() =>
        uninstallLibraryApp({
          path: {
            id: app!.id,
          },
          query: {
            volumes: removing.volumes,
            database: removing.database,
            backups: removing.backups,
          },
        }),
      );
      setJobId(data.job_id);
      updateRemoving((d) => {
        d.open = false;
      });
      void qc.invalidateQueries({
        queryKey: ["library-installs"],
      });
    } catch (e) {
      updateRemoving((d) => {
        d.error = describeError(e);
      });
      notifyError(e);
    } finally {
      updateRemoving((d) => {
        d.busy = false;
      });
    }
  }
  const removeItems = (() => {
    const a = app;
    if (!a) return [];
    const out: { icon: ElementType; text: string }[] = [
      {
        icon: Boxes,
        text: t("library.uninstall.stack", {
          name: a.name,
        }),
      },
    ];
    if (a.site_id)
      out.push({
        icon: Globe,
        text: t("library.uninstall.site", {
          domain: a.domain ?? "",
        }),
      });
    return out;
  })();
  const links = (() => {
    const a = app;
    if (!a) return [];
    const out: {
      icon: typeof Boxes;
      label: string;
      to: string;
    }[] = [];
    if (a.stack_id)
      out.push({
        icon: Boxes,
        label: t("library.installed.stack"),
        to: `/stacks?s=${a.stack_id}`,
      });
    if (a.site_id)
      out.push({
        icon: Globe,
        label: t("library.installed.site"),
        to: `/sites/${a.site_id}`,
      });
    if (a.pg_instance && a.pg_database)
      out.push({
        icon: Database,
        label: a.pg_database,
        to: `/database/${a.pg_instance}`,
      });
    if (a.backup_set)
      out.push({
        icon: Archive,
        label: t("library.installed.backup"),
        to: `/backups?set=${a.backup_set}`,
      });
    return out;
  })();
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="md">
          <SheetHeader className="flex-row items-start gap-3">
            {app ? (
              <>
                <div className="bg-muted/50 flex size-11 shrink-0 items-center justify-center rounded-lg border">
                  <Dynamic is={appIcon(app.icon)} className="size-5.5" />
                </div>
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <SheetTitle className="flex items-center gap-2 truncate">
                    <StatusDot tone={installTone(app)} />
                    {app.name}
                  </SheetTitle>
                  <SheetDescription className="text-sm">
                    {app.app_name}
                    {app.version}
                    {" · "}
                    {t(`library.status.${app.status}`)}
                    {" · "}
                    {app.catalog_name}
                  </SheetDescription>
                </div>
              </>
            ) : (
              <SheetTitle className="sr-only">{t("library.installed.title")}</SheetTitle>
            )}
          </SheetHeader>
          <SheetBody>
            {detail.isPending ? (
              <div className="p-5">
                <Skeleton className="h-[320px]" />
              </div>
            ) : detail.isError ? (
              <ErrorAlert className="m-5 w-auto">{describeError(detail.error)}</ErrorAlert>
            ) : (
              app && (
                <>
                  {(jobId || (busy && app.job_id) || (app.error && !busy)) && (
                    <SheetSection>
                      {(jobId || (busy && app.job_id)) && (
                        <JobLog
                          jobId={jobId || app.job_id}
                          maxHeight="40vh"
                          onFinished={onFinished}
                        />
                      )}
                      {app.error && !busy && (
                        <Alert variant={app.status === "failed" ? "destructive" : "default"}>
                          <CircleAlert />
                          <AlertTitle>
                            {app.status === "failed"
                              ? t("library.installed.failed")
                              : t("library.installed.lastError")}
                          </AlertTitle>
                          <AlertDescription className="font-mono text-xs break-words whitespace-pre-wrap">
                            {app.error}
                          </AlertDescription>
                        </Alert>
                      )}
                    </SheetSection>
                  )}
                  <SheetSection>
                    <dl className="divide-y rounded-lg border text-xs">
                      <div className="grid grid-cols-[8rem_minmax(0,1fr)] gap-3 px-3 py-2">
                        <dt className="text-muted-foreground">URL</dt>
                        <dd className="truncate font-mono text-xs leading-5">
                          {app.url}
                          {app.path}
                        </dd>
                      </div>
                      <div className="grid grid-cols-[8rem_minmax(0,1fr)] gap-3 px-3 py-2">
                        <dt className="text-muted-foreground">{t("library.installed.port")}</dt>
                        <dd className="font-mono text-xs leading-5">
                          {" 127.0.0.1:"}
                          {app.port}
                          {" · "}
                          {app.runtime}
                        </dd>
                      </div>
                      <div className="grid grid-cols-[8rem_minmax(0,1fr)] gap-3 px-3 py-2">
                        <dt className="text-muted-foreground">{t("library.installed.since")}</dt>
                        <dd>{formatRelative(app.created_at)}</dd>
                      </div>
                    </dl>
                    {(links.length || app.status === "installed") && (
                      <div className="flex flex-wrap gap-2">
                        {app.status === "installed" && (
                          <Button
                            variant="outline"
                            render={
                              <a href={app.url + (app.path ?? "")} target="_blank" rel="noopener" />
                            }
                            nativeButton={false}
                          >
                            <ExternalLink />
                            {t("library.installed.open")}
                          </Button>
                        )}
                        {links.map((l) => (
                          <LinkButton key={l.to} variant="outline" to={l.to}>
                            <Dynamic is={l.icon} />
                            {l.label}
                          </LinkButton>
                        ))}
                      </div>
                    )}
                    {app.notes && (
                      <Alert>
                        <Info />
                        <AlertDescription>{app.notes}</AlertDescription>
                      </Alert>
                    )}
                  </SheetSection>
                  {app.status === "installed" && (app.latest || app.previous) && (
                    <SheetSection title={t("library.installed.version")} className="gap-3">
                      {app.latest && (
                        <div className="flex flex-wrap items-center gap-3">
                          <ArrowUpCircle className="text-info size-4" />
                          <span className="flex-1 text-xs">
                            {t("library.installed.update", {
                              from: app.version,
                              to: app.latest,
                            })}
                          </span>
                          <Button
                            variant="outline"
                            disabled={busy}
                            onClick={() => {
                              void preview("upgrade");
                            }}
                          >
                            {t("library.installed.upgrade")}
                          </Button>
                        </div>
                      )}
                      {app.previous && (
                        <div className="flex flex-wrap items-center gap-3">
                          <History className="text-muted-foreground size-4" />
                          <span className="text-muted-foreground flex-1 text-xs">
                            {t("library.installed.previous", {
                              version: app.previous,
                            })}
                          </span>
                          <Button
                            variant="outline"
                            disabled={busy}
                            onClick={() => {
                              void preview("rollback");
                            }}
                          >
                            {t("library.installed.rollback")}
                          </Button>
                        </div>
                      )}
                    </SheetSection>
                  )}
                  {app.status === "installed" && (
                    <SheetSection title={t("library.installed.settings")}>
                      <FieldGroup className="gap-5">
                        <Field data-invalid={!!errors.domain || undefined}>
                          <FieldLabel htmlFor="lc-domain">{t("library.install.domain")}</FieldLabel>
                          <Input
                            className="font-mono"
                            id="lc-domain"
                            value={domain}
                            onChange={(e) => setDomain(e.target.value)}
                            placeholder={t("library.installed.noDomain")}
                          />
                          <FieldDescription>{t("library.installed.domainHint")}</FieldDescription>
                          {errors.domain && <FieldError>{errors.domain}</FieldError>}
                        </Field>
                        {app.pg_database && (poolerOn || app.pg_pooled) && (
                          <Field
                            orientation="horizontal"
                            data-invalid={!!errors.pooled || undefined}
                          >
                            <FieldContent>
                              <FieldLabel htmlFor="lc-pooled">
                                {t("library.install.pooled")}
                              </FieldLabel>
                              <FieldDescription>{t("library.install.pooledHint")}</FieldDescription>
                              {app.pooler && (
                                <FieldDescription>
                                  {t(`library.install.pooler.${app.pooler}`)}
                                </FieldDescription>
                              )}
                              {errors.pooled ? (
                                <FieldError>{errors.pooled}</FieldError>
                              ) : (
                                pooled &&
                                !poolerOn &&
                                pooler.data && (
                                  <Alert variant="warning">
                                    <TriangleAlert />
                                    <AlertDescription>
                                      {t("library.install.poolerOff")}
                                    </AlertDescription>
                                  </Alert>
                                )
                              )}
                            </FieldContent>
                            <Switch id="lc-pooled" checked={pooled} onCheckedChange={setPooled} />
                          </Field>
                        )}
                        <ParamFields
                          value={values}
                          onValueChange={setValues}
                          params={app.schema}
                          errors={errors}
                          stored={app.secrets}
                        />
                      </FieldGroup>
                    </SheetSection>
                  )}
                </>
              )
            )}
          </SheetBody>
          {app && (
            <SheetFooter>
              <Button
                variant="destructive"
                disabled={busy}
                onClick={() => {
                  updateRemoving((d) => {
                    Object.assign(d, {
                      open: true,
                      error: "",
                      volumes: false,
                      database: false,
                      backups: false,
                    });
                  });
                }}
                className="mr-auto"
              >
                <Trash2 />
                {t("library.uninstall.action")}
              </Button>
              {app.status === "installed" && (
                <>
                  <Button variant="outline" disabled={!dirty} onClick={reset}>
                    {t("common.cancel")}
                  </Button>
                  <Button
                    disabled={!dirty || busy}
                    onClick={() => {
                      void preview("configure");
                    }}
                  >
                    {t("library.installed.review")}
                  </Button>
                </>
              )}
            </SheetFooter>
          )}
        </SheetContent>
      </Sheet>
      <Dialog
        open={change.open}
        onOpenChange={(v) =>
          updateChange((d) => {
            d.open = v;
          })
        }
      >
        <DialogContent className="sm:max-w-[720px]">
          <DialogHeader>
            <DialogTitle>
              {t(`library.change.${change.mode}Title`, {
                name: app?.name ?? "",
                from: change.data?.from ?? "",
                to: change.data?.to ?? "",
              })}
            </DialogTitle>
            <DialogDescription>{t(`library.change.${change.mode}Text`)}</DialogDescription>
          </DialogHeader>
          {change.loading ? (
            <Skeleton className="h-40" />
          ) : (
            change.data && (
              <>
                {!change.data.valid && (
                  <Alert variant="destructive">
                    <CircleAlert />
                    <AlertDescription className="font-mono text-xs whitespace-pre-wrap">
                      {change.data.error}
                    </AlertDescription>
                  </Alert>
                )}
                {change.pooled !== undefined && (
                  <p className="flex items-start gap-2 text-sm">
                    <Network className="text-muted-foreground mt-0.75 size-3.5 shrink-0" />
                    {t(change.pooled ? "library.change.toPooler" : "library.change.toDirect")}
                  </p>
                )}
                {change.data.services.length > 0 && (
                  <div className="flex flex-wrap gap-1.5">
                    {change.data.services.map((s) => (
                      <Badge
                        key={s.name}
                        variant={s.action === "unchanged" ? "outline" : "secondary"}
                        className="font-mono"
                      >
                        {s.name}
                        {" · "}
                        {t(`stacks.action.${s.action}`, { n: s.action })}
                      </Badge>
                    ))}
                  </div>
                )}
                <CodeView
                  text={change.data.diff}
                  diff
                  maxHeight="320px"
                  empty={t("library.change.noDiff")}
                />
                {change.data.hook && (
                  <p className="text-muted-foreground text-sm">
                    {t("library.change.hook")}
                    {": "}
                    <span className="font-mono text-xs">{change.data.hook}</span>
                  </p>
                )}
                {change.data.backup && change.mode !== "configure" && (
                  <label className="flex items-center gap-2 text-xs">
                    <Checkbox
                      checked={change.backup}
                      onCheckedChange={(v) =>
                        updateChange((d) => {
                          d.backup = v === true;
                        })
                      }
                    />
                    {t("library.change.backup")}
                  </label>
                )}
                {change.mode === "rollback" && (
                  <Alert variant="warning">
                    <TriangleAlert />
                    <AlertDescription>{t("library.change.rollbackWarn")}</AlertDescription>
                  </Alert>
                )}
              </>
            )
          )}
          {change.error && <ErrorAlert>{change.error}</ErrorAlert>}
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                updateChange((d) => {
                  d.open = false;
                });
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button disabled={change.loading || change.busy || !change.data?.valid} onClick={apply}>
              {change.busy && <Spinner />}
              {t(`library.change.${change.mode}Apply`)}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={removing.open}
        onOpenChange={(v) =>
          updateRemoving((d) => {
            d.open = v;
          })
        }
        title={t("library.uninstall.title", {
          name: app?.name ?? "",
        })}
        message={t("library.uninstall.text")}
        items={removeItems}
        confirmText={app?.name}
        action={t("library.uninstall.action")}
        busy={removing.busy}
        error={removing.error}
        onConfirm={uninstall}
      >
        <div className="flex flex-col gap-2.5 text-xs">
          <label className="flex items-center gap-2">
            <Checkbox
              checked={removing.volumes}
              onCheckedChange={(v) =>
                updateRemoving((d) => {
                  d.volumes = v === true;
                })
              }
            />
            <HardDrive className="text-muted-foreground size-3.5" />
            {t("library.uninstall.volumes")}
          </label>
          {app?.pg_database && (
            <label className="flex items-center gap-2">
              <Checkbox
                checked={removing.database}
                onCheckedChange={(v) =>
                  updateRemoving((d) => {
                    d.database = v === true;
                  })
                }
              />
              <Database className="text-muted-foreground size-3.5" />
              {t("library.uninstall.database", {
                name: app.pg_database,
              })}
            </label>
          )}
          {app?.backup_set && (
            <label className="flex items-center gap-2">
              <Checkbox
                checked={removing.backups}
                onCheckedChange={(v) =>
                  updateRemoving((d) => {
                    d.backups = v === true;
                  })
                }
              />
              <FolderX className="text-muted-foreground size-3.5" />
              {t("library.uninstall.backups")}
            </label>
          )}
        </div>
      </ConfirmDialog>
    </>
  );
}
