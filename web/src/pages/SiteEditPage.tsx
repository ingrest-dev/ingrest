import SectionBadges from "@/components/sites/SectionBadges";
import ObjectBackups from "@/components/backups/ObjectBackups";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import {
  ArchiveRestore,
  ArrowUpRight,
  ChartColumn,
  Lightbulb,
  Copy,
  FileCode2,
  FileX,
  FolderLock,
  Gauge,
  Globe,
  Heading,
  KeyRound,
  LayoutDashboard,
  Lock,
  PencilLine,
  Route,
  ScrollText,
  Server,
  ShieldCheck,
  Trash2,
  TriangleAlert,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { deleteSite, getSiteConfig, updateSite, type Site } from "@/api/gen";
import { ApiError } from "@/api/http";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import CodeView from "@/components/CodeView";
import ConfirmDialog from "@/components/ConfirmDialog";
import Held from "@/components/Held";
import EntityFallback from "@/components/EntityFallback";
import EntityHeader from "@/components/EntityHeader";
import EntityLayout from "@/components/EntityLayout";
import EntitySwitcher from "@/components/EntitySwitcher";
import SectionNav, { SectionMark } from "@/components/SectionNav";
import StatusBadge from "@/components/StatusBadge";
import StickyApplyBar from "@/components/StickyApplyBar";
import SiteAccess from "@/components/sites/SiteAccess";
import SiteAnalytics from "@/components/sites/SiteAnalytics";
import SiteRecommendations from "@/components/sites/SiteRecommendations";
import SiteBackend from "@/components/sites/SiteBackend";
import SiteConfig from "@/components/sites/SiteConfig";
import SiteDomains from "@/components/sites/SiteDomains";
import SiteFiles from "@/components/sites/SiteFiles";
import SiteHeaders from "@/components/sites/SiteHeaders";
import SiteSecurity from "@/components/sites/SiteSecurity";
import SiteLogs from "@/components/sites/SiteLogs";
import SiteOverview from "@/components/sites/SiteOverview";
import SitePerformance from "@/components/sites/SitePerformance";
import SiteRouting from "@/components/sites/SiteRouting";
import SiteTls from "@/components/sites/SiteTls";
import SiteQuarantine from "@/components/vulns/SiteQuarantine";
import {
  countChanges,
  draftOf,
  normalize,
  SiteEditorProvider,
  sectionFieldsFor,
  sectionOf,
  type Section,
  type SiteDraft,
} from "@/components/sites/editor";
import { primaryDomain, siteTone, siteUrl, tlsState } from "@/components/sites/site";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Spinner } from "@/components/kit/spinner";
import { useCrumbs } from "@/composables/crumbs";
import { useLeaveGuard } from "@/composables/leaveGuard";
import { useSubmit } from "@/composables/submit";
import {
  copyText,
  describeError,
  fieldErrors,
  notifyError,
  notifySuccess,
} from "@/composables/feedback";
import { queries } from "@/queries";

type Props = {
  id: string;
};
type Review = {
  diff: string;
  invalid: boolean;
  message: string;
  fields: Record<string, string>;
  conflict?: Section[];
  force?: boolean;
};
const emptyDraft: SiteDraft = { type: "proxy", enabled: true, spec: {} };

function shape(v: unknown): unknown {
  if (Array.isArray(v)) return [v.length, ...v.map(shape)];
  if (v && typeof v === "object")
    return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, shape(x)]));
  return 0;
}

export default function SiteEditPage({ id }: Props) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const qc = useQueryClient();
  const query = useQuery(queries.site(id));
  const listQuery = useQuery(queries.sites());
  const certsQuery = useQuery(queries.certificates());
  const confQuery = useQuery({
    queryKey: ["sites", id, "config", query.data?.updated_at],
    queryFn: async () => (await getSiteConfig({ path: { id } })).data,
    enabled: !!query.data,
  });
  const [site, setSite] = useState<Site | undefined>(query.data);
  const [seen, setSeen] = useState<Site | undefined>(query.data);
  const [draft, setDraft] = useState<SiteDraft>(() =>
    query.data ? draftOf(query.data) : emptyDraft,
  );
  const driftSections = new Set((confQuery.data?.drift ?? []).map((f) => sectionOf(f, draft.type)));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const { busy: deleting, message: deleteError, run: runDelete } = useSubmit({ known: [] });
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [review, setReview] = useState<Review | null>(null);
  const certs = certsQuery.data ?? [];
  const changes = site ? countChanges(normalize(draft), normalize(draftOf(site))) : 0;
  const dirty = changes > 0;
  const [confDirty, setConfDirty] = useState(false);
  const unsaved = dirty || confDirty;
  const [remoteChanged, setRemoteChanged] = useState(false);
  const [draftShape, setDraftShape] = useState(() => JSON.stringify(shape(draft.spec)));

  if (query.data && query.data !== seen) {
    const s = query.data;
    setSeen(s);
    if (
      dirty &&
      site?.id === s.id &&
      s.updated_at !== site.updated_at &&
      countChanges(normalize(draft), normalize(draftOf(s))) > 0
    ) {
      setRemoteChanged(true);
    } else {
      setSite(s);
      setDraft(draftOf(s));
      setRemoteChanged(false);
    }
  }
  const nextShape = JSON.stringify(shape(draft.spec));
  if (nextShape !== draftShape) {
    setDraftShape(nextShape);
    if (Object.keys(errors).length) setErrors({});
  }

  useCrumbs(query.data ? [primaryDomain(query.data)] : []);
  const guard = useLeaveGuard(unsaved, confDirty);
  const sections = (() => {
    const stream = draft.type === "stream";
    const all: {
      key: Section;
      icon: typeof Globe;
      group: "activity" | "settings" | "files";
      hidden?: boolean;
    }[] = [
      { key: "overview", icon: LayoutDashboard, group: "activity" },
      { key: "analytics", icon: ChartColumn, group: "activity", hidden: stream },
      {
        key: "recommendations",
        icon: Lightbulb,
        group: "activity",
        hidden: stream || draft.type === "redirect",
      },
      { key: "logs", icon: ScrollText, group: "activity", hidden: stream },
      {
        key: "domains",
        icon: Globe,
        group: "settings",
        hidden: stream && !draft.spec.stream?.passthrough,
      },
      { key: "backend", icon: Server, group: "settings", hidden: !stream },
      { key: "routes", icon: Route, group: "settings", hidden: stream },
      { key: "performance", icon: Gauge, group: "settings", hidden: stream },
      { key: "security", icon: ShieldCheck, group: "settings", hidden: stream },
      { key: "access", icon: KeyRound, group: "settings", hidden: stream },
      { key: "tls", icon: Lock, group: "settings", hidden: stream },
      { key: "headers", icon: Heading, group: "settings", hidden: stream },
      {
        key: "files",
        icon: FolderLock,
        group: "files",
        hidden: !site?.dir || !["static", "proxy"].includes(draft.type),
      },
      { key: "backups", icon: ArchiveRestore, group: "files", hidden: !site?.dir },
      { key: "config", icon: FileCode2, group: "files" },
    ];
    return all.filter((s) => !s.hidden);
  })();
  const legacySections: Record<string, Section> = {
    general: "backend",
    network: "domains",
    routing: "routes",
    cache: "performance",
  };
  const section: Section = (() => {
    const hash = route.hash.slice(1);
    const named = (legacySections[hash] ?? hash) as Section;
    const isStream = draft.type === "stream";
    const key =
      named === "backend" && !isStream
        ? "routes"
        : named === "routes" && isStream
          ? "backend"
          : named;
    return sections.some((s) => s.key === key) ? key : "overview";
  })();
  function go(key: string) {
    void router.replace({ hash: `#${key}` });
  }
  function pick(obj: SiteDraft, fields: string[]) {
    const all = obj as unknown as Record<string, unknown>;
    return fields.map((f) =>
      f
        .split(".")
        .reduce<unknown>(
          (v, k) => (v && typeof v === "object" ? (v as Record<string, unknown>)[k] : undefined),
          all,
        ),
    );
  }
  function sectionDirty(key: Section) {
    const fields = sectionFieldsFor(key, draft.type);
    return (
      !!site &&
      fields.length > 0 &&
      countChanges(pick(normalize(draft), fields), pick(normalize(draftOf(site)), fields)) > 0
    );
  }
  function sectionError(key: Section) {
    return Object.keys(errors).some((loc) => sectionOf(loc, draft.type) === key);
  }
  const certMap = new Map(certs.map((c) => [c.id, c]));
  const tone = !site ? "off" : siteTone(site, tlsState(site, certMap));
  const url = query.data && site ? siteUrl(site) : undefined;
  function body(s: Site) {
    return {
      type: draft.type,
      enabled: draft.enabled,
      spec: draft.spec,
      base_updated_at: s.updated_at,
    };
  }
  function failed(e: unknown, diff: string) {
    if (isSudoCanceled(e)) {
      setReview(null);
      return;
    }
    if (e instanceof ApiError && e.code === "stale") {
      setReview(null);
      setRemoteChanged(true);
      void qc.invalidateQueries({
        queryKey: ["sites", id],
      });
      notifyError(e);
      return;
    }
    const fe = fieldErrors(e);
    if (e instanceof ApiError && e.code === "conf_conflict") {
      const conflict = [
        ...new Set(Object.keys(fe.fields).map((loc) => sectionOf(loc, draft.type) ?? "config")),
      ];
      setReview({
        diff: "",
        invalid: false,
        message: "",
        fields: {},
        conflict,
      });
      return;
    }
    setErrors(fe.fields);
    setReview({
      diff,
      invalid: true,
      message: fe.message,
      fields: fe.fields,
    });
  }
  async function check(force = false) {
    if (!site) return;
    const s = site;
    setBusy(true);
    setErrors({});
    try {
      const { data } = await withSudo(() =>
        updateSite({
          path: {
            id: s.id,
          },
          query: {
            dry_run: true,
            force,
          },
          body: body(s),
        }),
      );
      setReview({
        diff: data.diff,
        invalid: false,
        message: "",
        fields: {},
        force,
      });
    } catch (e) {
      failed(e, "");
    } finally {
      setBusy(false);
    }
  }
  async function apply() {
    if (!site) return;
    const s = site;
    setBusy(true);
    try {
      const force = review?.force ?? false;
      const { data } = await withSudo(() =>
        updateSite({
          path: {
            id: s.id,
          },
          query: {
            force,
          },
          body: body(s),
        }),
      );
      notifySuccess(data.changed ? t("sites.applied") : t("common.saved"));
      setReview(null);
      setErrors({});
      setRemoteChanged(false);
      if (data.site) {
        setSite(data.site);
        setDraft(draftOf(data.site));
        qc.setQueryData(["sites", id], data.site);
      }
      await qc.invalidateQueries({
        queryKey: ["sites"],
      });
    } catch (e) {
      failed(e, review?.diff ?? "");
    } finally {
      setBusy(false);
    }
  }
  function openConf() {
    setReview(null);
    go("config");
  }
  function discard() {
    const s = query.data ?? site;
    if (!s) return;
    setSite(s);
    setDraft(draftOf(s));
    setErrors({});
    setRemoteChanged(false);
  }
  async function remove() {
    if (!site) return;
    const s = site;
    await runDelete(async () => {
      await deleteSite({
        path: {
          id: s.id,
        },
      });
      notifySuccess(
        t("sites.deleted", {
          name: primaryDomain(s),
        }),
      );
      setConfirmDelete(false);
      setDraft(draftOf(s));
      qc.removeQueries({
        queryKey: ["sites", id],
      });
      await qc.invalidateQueries({
        queryKey: ["sites"],
      });
      void router.push("/sites");
    });
  }
  const notFound = query.error instanceof ApiError && query.error.status === 404;
  const deleteItems = [
    {
      icon: FileX,
      text: t("sites.edit.deleteItemConfig"),
    },
    {
      icon: ShieldCheck,
      text: t("sites.edit.deleteItemCert"),
    },
  ];
  return (
    <>
      {notFound ? (
        <EntityFallback
          kind="missing"
          icon={Globe}
          title={t("sites.edit.notFound")}
          hint={t("sites.edit.notFoundHint")}
          back={{ label: t("sites.backToList"), to: "/sites" }}
        />
      ) : query.isError ? (
        <EntityFallback kind="error" message={describeError(query.error)} />
      ) : query.isPending || !site ? (
        <EntityFallback kind="loading" />
      ) : (
        <SiteEditorProvider
          value={{
            site,
            draft,
            setDraft,
            errors,
            certs,
            busy,
            confDirty,
            setConfDirty,
            remove: () => {
              setConfirmDelete(true);
            },
            go,
          }}
        >
          <EntityLayout
            back={{ label: t("sites.all"), to: "/sites" }}
            section={section}
            switcher={
              <EntitySwitcher
                label={t("sites.switcher")}
                value={site.id}
                subtitle={`${site.name} · ${t(`sites.types.${site.type}`)}`}
                items={(listQuery.data?.some((x) => x.id === site.id)
                  ? listQuery.data
                  : [site, ...(listQuery.data ?? [])]
                ).map((x) => ({
                  key: x.id,
                  label: primaryDomain(x),
                  meta: t(`sites.types.${x.type}`),
                  tone: siteTone(x, tlsState(x, certMap)),
                }))}
                to={(key) => ({ path: `/sites/${key}`, hash: route.hash })}
              />
            }
            nav={
              <SectionNav
                label={t("common.sections")}
                items={sections.map((s, i) => ({
                  key: s.key,
                  icon: s.icon,
                  label: t(`sites.sections.${s.key}`),
                  heading:
                    i === 0 || sections[i - 1]!.group !== s.group
                      ? t(`sites.groups.${s.group}`)
                      : undefined,
                }))}
                value={section}
                onSelect={go}
                mark={(key) => (
                  <SectionMark
                    kind={
                      sectionError(key)
                        ? "error"
                        : sectionDirty(key)
                          ? "dirty"
                          : driftSections.has(key) && "drift"
                    }
                  />
                )}
              />
            }
          >
            <EntityHeader
              title={primaryDomain(site)}
              badges={
                <StatusBadge tone={tone}>
                  {!site.enabled
                    ? t("sites.off")
                    : site.spec.maintenance
                      ? t("sites.maintenanceShort")
                      : t("sites.on")}
                </StatusBadge>
              }
              subtitle={`${site.name} · ${t(`sites.types.${site.type}`)}`}
              mono
              actions={
                <>
                  {url && (
                    <Button
                      variant="outline"
                      render={<a href={url} target="_blank" rel="noopener" />}
                      nativeButton={false}
                    >
                      <ArrowUpRight />
                      {t("sites.open")}
                    </Button>
                  )}
                  <Button
                    variant="outline"
                    disabled={busy}
                    onClick={() => {
                      void check();
                    }}
                  >
                    {busy && !review ? <Spinner swap /> : <ShieldCheck />}
                    {t("sites.edit.checkConfig")}
                  </Button>
                  <DropdownMenu>
                    <ActionsTrigger header />
                    <DropdownMenuContent align="end">
                      <DropdownMenuItem
                        onClick={() => {
                          void copyText(site.name);
                        }}
                      >
                        <Copy />
                        {t("sites.copyName")}
                      </DropdownMenuItem>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem
                        variant="destructive"
                        onClick={() => {
                          setConfirmDelete(true);
                        }}
                      >
                        <Trash2 />
                        {t("common.delete")}
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                </>
              }
            />
            <SiteQuarantine siteId={site.id} />
            {remoteChanged && (
              <Alert variant="warning">
                <TriangleAlert />
                <AlertTitle>{t("sites.edit.remoteChanged")}</AlertTitle>
                <AlertDescription>{t("sites.edit.remoteChangedHint")}</AlertDescription>
                <AlertAction>
                  <Button variant="outline" onClick={discard}>
                    {t("sites.edit.reload")}
                  </Button>
                </AlertAction>
              </Alert>
            )}
            <Held value={section} className="flex min-w-0 flex-col gap-4">
              {({ value: held }) => {
                const value = held as Section;
                return (
                  <>
                    {draft.spec.custom !== undefined &&
                    !["analytics", "recommendations", "files", "backups", "config"].includes(
                      value,
                    ) ? (
                      <Alert variant="warning">
                        <TriangleAlert />
                        <AlertTitle>{t("sites.mode.detached")}</AlertTitle>
                        <AlertDescription>{t("sites.mode.detachedHint")}</AlertDescription>
                        <AlertAction>
                          <Button
                            variant="outline"
                            onClick={() => {
                              go("config");
                            }}
                          >
                            {t("sites.mode.detachedOpen")}
                          </Button>
                        </AlertAction>
                      </Alert>
                    ) : (
                      driftSections.has(value) &&
                      value !== "config" && (
                        <Alert variant="warning">
                          <PencilLine />
                          <AlertTitle>{t("sites.conf.sectionEdited")}</AlertTitle>
                          <AlertDescription>{t("sites.conf.editedHint")}</AlertDescription>
                          <AlertAction>
                            <Button
                              variant="outline"
                              onClick={() => {
                                go("config");
                              }}
                            >
                              {t("sites.conf.open")}
                            </Button>
                          </AlertAction>
                        </Alert>
                      )
                    )}
                    {value === "overview" ? (
                      <SiteOverview />
                    ) : value === "analytics" ? (
                      <SiteAnalytics />
                    ) : value === "recommendations" ? (
                      <SiteRecommendations />
                    ) : value === "domains" ? (
                      <SiteDomains />
                    ) : value === "backend" ? (
                      <SiteBackend />
                    ) : value === "routes" ? (
                      <SiteRouting />
                    ) : value === "performance" ? (
                      <SitePerformance />
                    ) : value === "security" ? (
                      <SiteSecurity />
                    ) : value === "access" ? (
                      <SiteAccess />
                    ) : value === "logs" ? (
                      <SiteLogs />
                    ) : value === "files" ? (
                      <SiteFiles />
                    ) : value === "backups" ? (
                      <ObjectBackups targets={[{ kind: "path", path: site.dir! }]} />
                    ) : value === "tls" ? (
                      <SiteTls />
                    ) : value === "headers" ? (
                      <SiteHeaders />
                    ) : (
                      <SiteConfig />
                    )}
                  </>
                );
              }}
            </Held>
            {dirty && (
              <StickyApplyBar
                text={t("sites.edit.changed", { count: changes })}
                busy={busy}
                onDiscard={discard}
                onApply={() => {
                  void check();
                }}
              />
            )}
          </EntityLayout>
        </SiteEditorProvider>
      )}
      <Dialog
        open={!!review}
        onOpenChange={(v) => {
          if (!v) setReview(null);
        }}
      >
        <DialogContent className="sm:max-w-3xl">
          <DialogHeader>
            <DialogTitle>
              {review?.conflict
                ? t("sites.conf.conflictTitle")
                : review?.invalid
                  ? t("sites.edit.invalid")
                  : t("sites.edit.reviewTitle")}
            </DialogTitle>
            <DialogDescription>
              {review?.conflict
                ? t("sites.conf.conflictHint")
                : review?.invalid
                  ? t("sites.edit.invalidHint")
                  : t("sites.edit.reviewHint")}
            </DialogDescription>
          </DialogHeader>
          {review?.conflict && <SectionBadges sections={review.conflict} />}
          {review?.invalid && (
            <ErrorAlert>
              {review.message && <p className="whitespace-pre-wrap">{review.message}</p>}
              {Object.entries(review.fields).map(([loc, m]) => (
                <p key={loc}>
                  <span className="font-mono text-xs">{loc}</span>
                  {" — "}
                  {m}
                </p>
              ))}
            </ErrorAlert>
          )}
          {review && !review.invalid && !review.conflict && (
            <CodeView text={review.diff} diff maxHeight="55vh" empty={t("config.noChanges")} />
          )}
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setReview(null);
              }}
            >
              {review?.invalid ? t("common.close") : t("common.cancel")}
            </Button>
            {review?.conflict ? (
              <>
                <Button variant="outline" onClick={openConf}>
                  {t("sites.conf.open")}
                </Button>
                <Button
                  disabled={busy}
                  onClick={() => {
                    void check(true);
                  }}
                >
                  {busy && <Spinner />}
                  {t("sites.conf.usePanel")}
                </Button>
              </>
            ) : (
              review &&
              !review.invalid &&
              dirty && (
                <Button
                  disabled={busy || remoteChanged}
                  onClick={() => {
                    void apply();
                  }}
                >
                  {busy && <Spinner />}
                  {t("sites.apply")}
                </Button>
              )
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={t("sites.edit.deleteConfirmTitle")}
        message={t("sites.edit.deleteConfirmHint")}
        items={deleteItems}
        confirmText={site?.name}
        action={t("sites.edit.deleteAction")}
        busy={deleting}
        error={deleteError}
        onConfirm={() => {
          void remove();
        }}
      />
      <ConfirmDialog
        open={!!guard.leaveTo}
        title={t("sites.edit.leaveTitle")}
        message={t("sites.edit.leaveHint")}
        action={t("sites.edit.leaveAction")}
        onOpenChange={(v) => {
          if (!v) guard.stay();
        }}
        onConfirm={guard.leave}
      />
    </>
  );
}
