import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArchiveRestore,
  ArrowUpRight,
  Check,
  Box,
  CircleAlert,
  Copy,
  Database,
  Eraser,
  GitBranch,
  GitPullRequest,
  Globe,
  Hammer,
  LayoutDashboard,
  ListChecks,
  Pause,
  Play,
  Rocket,
  RotateCw,
  ScrollText,
  Trash2,
  TriangleAlert,
  Variable,
  Webhook,
} from "lucide-react";
import {
  deleteApp,
  deployApp,
  pruneAppBuildCache,
  restartApp,
  rollbackApp,
  setAppPaused,
  updateApp,
  type App,
  type AppRelease,
} from "@/api/gen";
import { ApiError } from "@/api/http";
import { useRoute, useRouter } from "@/lib/nav";
import ConfirmDialog from "@/components/ConfirmDialog";
import FormSection from "@/components/FormSection";
import Held from "@/components/Held";
import SectionNav, { SectionMark } from "@/components/SectionNav";
import EntityFallback from "@/components/EntityFallback";
import EntityHeader from "@/components/EntityHeader";
import EntityLayout from "@/components/EntityLayout";
import EntitySwitcher from "@/components/EntitySwitcher";
import StatusBadge from "@/components/StatusBadge";
import StickyApplyBar from "@/components/StickyApplyBar";
import { deployRuntimes, formatBytes } from "@/components/containers/ctr";
import AppEnv from "@/components/deploy/AppEnv";
import AppLog from "@/components/deploy/AppLog";
import AppOverview from "@/components/deploy/AppOverview";
import AppPreviews from "@/components/deploy/AppPreviews";
import AppReleases from "@/components/deploy/AppReleases";
import AppTriggers from "@/components/deploy/AppTriggers";
import {
  activeRelease,
  appTones,
  envRows,
  envInput,
  isPrebuilt,
  repoLabel,
  useAppEvents,
  useApps,
  useReleases,
  type EnvRow,
} from "@/components/deploy/app";
import { buildSpec, previewPasswordInput } from "@/components/deploy/appForm";
import {
  AppFormProvider,
  changedPaths,
  draftView,
  initialForm,
  sectionOf,
  useAppForm,
  type AppSection,
} from "@/components/deploy/editor";
import BuildFields from "@/components/deploy/fields/BuildFields";
import DomainFields from "@/components/deploy/fields/DomainFields";
import RunFields from "@/components/deploy/fields/RunFields";
import ObjectBackups from "@/components/backups/ObjectBackups";
import { appTargets } from "@/components/backups/coverage";
import SourceFields from "@/components/deploy/fields/SourceFields";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { queries } from "@/queries";
import { useCrumbs } from "@/composables/crumbs";
import {
  copyText,
  describeError,
  fieldErrors,
  notifyError,
  notifySuccess,
} from "@/composables/feedback";
import { useLeaveGuard } from "@/composables/leaveGuard";
import { useCurrentNode } from "@/composables/node";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

const legacySections: Record<string, AppSection> = {
  webhook: "triggers",
  env: "variables",
};
const activitySections = new Set(["", "overview", "releases", "log"]);

function settingsOf(a: App) {
  return JSON.stringify([a.name, a.spec, a.env, a.host_key, a.has_token, a.deploy_key]);
}
function older(a: App, b: App) {
  return Date.parse(a.updated_at) < Date.parse(b.updated_at);
}

type Props = {
  id: string;
};
export default function DeployAppPage({ id }: Props) {
  const { t } = useTranslation();
  useAppEvents();
  const list = useApps();
  const all = list.data?.items ?? [];
  const app = all.find((a) => a.id === id);
  const node = useCurrentNode();
  useCrumbs(app ? [app.name] : []);
  return list.isError ? (
    <EntityFallback kind="error" message={describeError(list.error)} />
  ) : list.isPending || node.isPending ? (
    <EntityFallback kind="loading" />
  ) : !app ? (
    <EntityFallback
      kind="missing"
      icon={Rocket}
      title={t("deploy.notFound")}
      back={{ label: t("deploy.backToList"), to: "/deploy" }}
    />
  ) : (
    <AppPage
      key={app.id}
      app={app}
      runtimes={deployRuntimes(node.data?.runtimes)}
      parent={all.find((a) => a.id === app.parent_id)}
      siblings={all
        .filter((a) => (a.parent_id ?? "") === (app.parent_id ?? ""))
        .sort((a, b) => (b.preview?.number ?? 0) - (a.preview?.number ?? 0))}
      previews={all
        .filter((a) => a.parent_id === id)
        .sort((a, b) => (b.preview?.number ?? 0) - (a.preview?.number ?? 0))}
    />
  );
}

function AppPage({
  app: live,
  runtimes,
  parent,
  siblings,
  previews,
}: {
  app: App;
  runtimes: string[];
  parent?: App;
  siblings: App[];
  previews: App[];
}) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const [base, setBase] = useState(live);
  const [seen, setSeen] = useState(live);
  const [env, setEnv] = useState<EnvRow[]>(() => envRows(live.env));
  const isPreview = !!live.preview;
  const hashKey = route.hash.slice(1);
  const [settingsSeen, setSettingsSeen] = useState(false);
  if (!settingsSeen && !isPreview && !activitySections.has(legacySections[hashKey] ?? hashKey))
    setSettingsSeen(true);
  const form = useAppForm({
    app: base,
    runtimes,
    enabled: settingsSeen,
  });
  const { f, updateF, errors, setErrors, prebuilt, isCompose, statusToken } = form;
  const baseView = draftView(initialForm(base, runtimes), envRows(base.env));
  const view = draftView(f, env);
  const changed = isPreview ? [] : changedPaths(view, baseView);
  const viewKey = JSON.stringify(view);
  const [errorAt, setErrorAt] = useState("");
  if (errorAt && viewKey !== errorAt) {
    setErrorAt("");
    setErrors({});
  }
  const dirty = changed.length > 0;
  const [remoteChanged, setRemoteChanged] = useState(false);
  function reset(a: App) {
    setBase(a);
    updateF(() => initialForm(a, runtimes));
    setEnv(envRows(a.env));
    setErrors({});
    setRemoteChanged(false);
  }
  if (live !== seen) {
    setSeen(live);
    if (!older(live, base)) {
      if (settingsOf(live) === settingsOf(base)) {
        setBase(live);
        setRemoteChanged(false);
      } else if (dirty) setRemoteChanged(true);
      else reset(live);
    }
  }
  const guard = useLeaveGuard(dirty);

  const releases = useReleases(live.id);
  const items = releases.data ?? [];
  const running = !!live.latest && activeRelease.has(live.latest.status);
  const sections = (() => {
    const all: {
      key: AppSection;
      icon: typeof Globe;
      count?: number;
      group: "activity" | "settings";
      hidden?: boolean;
    }[] = [
      { key: "overview", icon: LayoutDashboard, group: "activity" },
      {
        key: "releases",
        icon: ListChecks,
        group: "activity",
        count: releases.data ? items.length : undefined,
      },
      { key: "log", icon: ScrollText, group: "activity" },
      {
        key: "previews",
        icon: GitPullRequest,
        group: "activity",
        count: previews.length,
        hidden: isPreview || prebuilt || isCompose,
      },
      { key: "source", icon: GitBranch, group: "settings", hidden: isPreview },
      { key: "triggers", icon: Webhook, group: "settings", hidden: isPreview },
      { key: "build", icon: Hammer, group: "settings", hidden: isPreview || prebuilt },
      { key: "run", icon: Box, group: "settings", hidden: isPreview },
      { key: "domain", icon: Globe, group: "settings", hidden: isPreview },
      {
        key: "variables",
        icon: Variable,
        group: "settings",
        count: env.length,
        hidden: isPreview,
      },
      {
        key: "backups",
        icon: ArchiveRestore,
        group: "settings",
        hidden: isPreview || !appTargets(live, live.kind === "compose").length,
      },
    ];
    return all.filter((s) => !s.hidden);
  })();
  const section: AppSection = (() => {
    const key = (legacySections[hashKey] ?? hashKey) as AppSection;
    return sections.some((s) => s.key === key) ? key : "overview";
  })();
  function go(key: AppSection) {
    void router.patch({}, `#${key}`);
  }
  const dirtySections = new Set(changed.map((p) => sectionOf(p, prebuilt)));
  const errorSections = new Set(Object.keys(errors).map((p) => sectionOf(p, prebuilt)));
  const shown = new Set<string>(sections.map((s) => s.key));
  const orphanErrors = Object.entries(errors).filter(
    ([p]) => !shown.has(sectionOf(p, prebuilt) ?? ""),
  );

  const [saving, setSaving] = useState(false);
  async function save() {
    if (saving) return false;
    setSaving(true);
    setErrors({});
    try {
      const { data } = await withSudo(() =>
        updateApp({
          path: { id: base.id },
          body: {
            name: base.name,
            spec: buildSpec(f),
            env: envInput(env),
            base_updated_at: base.updated_at,
            token:
              (f.auth === "token" || statusToken) && f.token
                ? f.token
                : f.auth === "github_app" && base.has_token
                  ? ""
                  : undefined,
            key_id: f.auth === "key" && f.keyId ? f.keyId : undefined,
            host_key: f.hostKey || undefined,
            preview_password: previewPasswordInput(f),
          },
        }),
      );
      notifySuccess(t("deploy.saved"));
      reset(data);
      void qc.invalidateQueries({ queryKey: ["apps"] });
      return true;
    } catch (e) {
      if (isSudoCanceled(e)) return false;
      if (e instanceof ApiError && e.code === "stale") {
        setRemoteChanged(true);
        notifyError(e);
        void qc.invalidateQueries({ queryKey: ["apps"] });
        return false;
      }
      const fe = fieldErrors(e);
      setErrors(fe.fields);
      setErrorAt(viewKey);
      const first = Object.keys(fe.fields)[0];
      const target = first ? sectionOf(first, prebuilt) : undefined;
      if (target && shown.has(target)) go(target);
      notifyError(e);
      return false;
    } finally {
      setSaving(false);
    }
  }

  function refresh() {
    void qc.invalidateQueries({ queryKey: ["apps"] });
    void qc.invalidateQueries({ queryKey: ["app-releases"] });
  }
  const [logRelease, setLogRelease] = useState<string>();
  const logRel = logRelease ? items.find((x) => x.id === logRelease) : (items[0] ?? live.latest);
  function showLog(r?: AppRelease) {
    setLogRelease(r?.id);
    go("log");
  }
  const [deploying, setDeploying] = useState(false);
  async function deploy() {
    setDeploying(true);
    try {
      await deployApp({ path: { id: live.id }, body: {} });
      notifySuccess(t("deploy.queued", { name: live.name }));
      showLog();
      refresh();
    } catch (err) {
      notifyError(err);
    } finally {
      setDeploying(false);
    }
  }
  const [restarting, setRestarting] = useState(false);
  async function restart() {
    setRestarting(true);
    try {
      await restartApp({ path: { id: live.id } });
      notifySuccess(t("deploy.restartQueued", { name: live.name }));
      showLog();
      refresh();
    } catch (err) {
      notifyError(err);
    } finally {
      setRestarting(false);
    }
  }
  const [rollbackTarget, setRollbackTarget] = useState<AppRelease>();
  const [rollingBack, setRollingBack] = useState(false);
  async function rollback() {
    const r = rollbackTarget;
    if (!r) return;
    setRollingBack(true);
    try {
      await rollbackApp({ path: { id: live.id, release: r.id } });
      setRollbackTarget(undefined);
      notifySuccess(t("deploy.rollbackQueued", { n: r.seq }));
      showLog();
      refresh();
    } catch (err) {
      notifyError(err);
    } finally {
      setRollingBack(false);
    }
  }
  const [pausing, setPausing] = useState(false);
  async function togglePause() {
    setPausing(true);
    try {
      await setAppPaused({ path: { id: live.id }, body: { paused: !live.paused } });
      await qc.invalidateQueries({ queryKey: ["apps"] });
      notifySuccess(live.paused ? t("deploy.hook.resumed") : t("deploy.hook.pausedNote"));
    } catch (e) {
      notifyError(e);
    } finally {
      setPausing(false);
    }
  }
  const [unsavedFor, setUnsavedFor] = useState<"deploy" | "restart">();
  function guarded(run: "deploy" | "restart") {
    if (dirty) setUnsavedFor(run);
    else void (run === "deploy" ? deploy() : restart());
  }
  async function saveThen() {
    const run = unsavedFor;
    if (!run || !(await save())) return;
    setUnsavedFor(undefined);
    await (run === "deploy" ? deploy() : restart());
  }
  const [pruneOpen, setPruneOpen] = useState(false);
  const cache = useQuery({
    ...queries.appBuildCache(),
    enabled: pruneOpen,
  });
  const [pruning, setPruning] = useState(false);
  async function pruneCache() {
    setPruning(true);
    try {
      const { data } = await pruneAppBuildCache({ body: { keep_days: 0 } });
      notifySuccess(t("deploy.danger.cacheFreed", { size: formatBytes(data.freed) }));
      setPruneOpen(false);
      await qc.invalidateQueries({ queryKey: ["apps", "build-cache"] });
    } catch (e) {
      notifyError(e);
    } finally {
      setPruning(false);
    }
  }
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [deleteSite, setDeleteSite] = useState(true);
  const [deleteForce, setDeleteForce] = useState(false);
  const [deleteVolumes, setDeleteVolumes] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  function askDelete() {
    setDeleteSite(isPreview || !!live.site_id);
    setDeleteForce(false);
    setDeleteVolumes(false);
    setDeleteError("");
    setDeleteOpen(true);
  }
  async function doDelete() {
    setDeleting(true);
    setDeleteError("");
    try {
      await withSudo(() =>
        deleteApp({
          path: { id: live.id },
          query: isPreview
            ? { site: true }
            : { site: deleteSite, force: deleteForce, volumes: deleteVolumes },
        }),
      );
      notifySuccess(
        isPreview
          ? t("deploy.preview.removing", { name: live.name })
          : t("deploy.deleting", { name: live.name }),
      );
      setDeleteOpen(false);
      refresh();
      guard.pass(live.parent_id ? `/deploy/${live.parent_id}` : "/deploy");
    } catch (e) {
      setDeleteError(describeError(e));
    } finally {
      setDeleting(false);
    }
  }
  const deleteItems = isPreview
    ? []
    : [
        {
          icon: Database,
          text: deleteVolumes ? t("deploy.danger.removesVolumes") : t("deploy.danger.keepsVolumes"),
        },
        ...(live.spec.run.domain && !deleteSite
          ? [{ icon: Globe, text: t("deploy.danger.siteStays", { domain: live.spec.run.domain }) }]
          : []),
      ];
  const url = live.spec.run.domain
    ? `${live.spec.run.tls ? "https" : "http"}://${live.spec.run.domain}`
    : undefined;
  const subtitle = isPrebuilt(live.spec)
    ? (live.spec.build.image ?? "")
    : [repoLabel(live.spec.source.url ?? ""), live.preview?.branch ?? live.spec.source.branch ?? ""]
        .filter(Boolean)
        .join(" · ");
  const failed = live.latest?.status === "failed" ? live.latest : undefined;
  return (
    <AppFormProvider value={form}>
      <EntityLayout
        back={
          parent
            ? { label: parent.name, to: `/deploy/${parent.id}` }
            : { label: t("deploy.all"), to: "/deploy" }
        }
        section={section}
        switcher={
          <EntitySwitcher
            label={t("deploy.switcher")}
            value={live.id}
            subtitle={subtitle || undefined}
            items={siblings.map((a) => ({
              key: a.id,
              label: a.name,
              meta: a.preview
                ? `#${a.preview.number}`
                : isPrebuilt(a.spec)
                  ? undefined
                  : a.spec.source.branch || undefined,
              tone: a.paused ? "warn" : appTones[a.status],
            }))}
            to={(key) => ({ path: `/deploy/${key}`, hash: route.hash })}
          />
        }
        nav={
          <SectionNav
            label={t("common.sections")}
            items={sections.map((s, i) => ({
              key: s.key,
              icon: s.icon,
              label: t(`deploy.sections.${s.key}`),
              count: s.count,
              heading:
                i === 0 || sections[i - 1]!.group !== s.group
                  ? t(`deploy.groups.${s.group}`)
                  : undefined,
            }))}
            value={section}
            onSelect={go}
            mark={(key) => (
              <SectionMark
                kind={errorSections.has(key) ? "error" : dirtySections.has(key) && "dirty"}
              />
            )}
          />
        }
      >
        <EntityHeader
          title={live.name}
          badges={
            <>
              <StatusBadge tone={live.paused ? "warn" : appTones[live.status]}>
                {live.paused ? t("deploy.overview.paused") : t(`deploy.status.${live.status}`)}
              </StatusBadge>
              {live.preview && (
                <Badge variant="secondary">
                  {t("deploy.preview.badge", { n: live.preview.number })}
                </Badge>
              )}
            </>
          }
          subtitle={subtitle || undefined}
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
                  {t("deploy.open")}
                </Button>
              )}
              <Button
                disabled={deploying || running}
                onClick={() => {
                  guarded("deploy");
                }}
              >
                {deploying || running ? <Spinner swap /> : <Rocket />}
                {t("deploy.deploy")}
              </Button>
              <DropdownMenu>
                <ActionsTrigger header />
                <DropdownMenuContent align="end">
                  {live.current && (
                    <DropdownMenuItem
                      disabled={restarting || running}
                      onClick={() => {
                        guarded("restart");
                      }}
                    >
                      <RotateCw />
                      {t("deploy.restart")}
                    </DropdownMenuItem>
                  )}
                  {!isPreview && (
                    <DropdownMenuItem disabled={pausing} onClick={togglePause}>
                      {live.paused ? <Play /> : <Pause />}
                      {live.paused ? t("deploy.danger.resumeBtn") : t("deploy.danger.pauseBtn")}
                    </DropdownMenuItem>
                  )}
                  {!isPreview && !prebuilt && (
                    <DropdownMenuItem
                      onClick={() => {
                        setPruneOpen(true);
                      }}
                    >
                      <Eraser />
                      {t("deploy.danger.cacheBtn")}
                    </DropdownMenuItem>
                  )}
                  <DropdownMenuItem
                    onClick={() => {
                      void copyText(live.name);
                    }}
                  >
                    <Copy />
                    {t("deploy.copyName")}
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem variant="destructive" onClick={askDelete}>
                    <Trash2 />
                    {t("common.delete")}
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </>
          }
        />
        {remoteChanged && (
          <Alert variant="warning">
            <TriangleAlert />
            <AlertTitle>{t("deploy.edit.remoteChanged")}</AlertTitle>
            <AlertDescription>{t("deploy.edit.remoteChangedHint")}</AlertDescription>
            <AlertAction>
              <Button
                variant="outline"
                onClick={() => {
                  reset(live);
                }}
              >
                {t("deploy.edit.reload")}
              </Button>
            </AlertAction>
          </Alert>
        )}
        {live.container_state && (
          <Alert variant="warning">
            <TriangleAlert />
            <AlertTitle>{t(`deploy.outside.${live.container_state}`)}</AlertTitle>
            <AlertDescription>
              {t("deploy.outside.hint", { n: live.current?.seq ?? "" })}
            </AlertDescription>
            <AlertAction>
              <Button
                variant="outline"
                disabled={deploying || running}
                onClick={() => {
                  guarded("deploy");
                }}
              >
                {t("deploy.outside.redeploy")}
              </Button>
            </AlertAction>
          </Alert>
        )}
        {live.poll_error && (
          <Alert variant="warning">
            <TriangleAlert />
            <AlertTitle>{t("deploy.pollFailed")}</AlertTitle>
            <AlertDescription className="break-words">{live.poll_error}</AlertDescription>
          </Alert>
        )}
        {orphanErrors.length > 0 && (
          <Alert variant="destructive">
            <CircleAlert />
            <AlertTitle>{t("deploy.edit.saveFailed")}</AlertTitle>
            <AlertDescription>
              {orphanErrors.map(([p, m]) => (
                <span key={p} className="block font-mono text-xs break-all">
                  {p}: {m}
                </span>
              ))}
            </AlertDescription>
          </Alert>
        )}
        {failed && section !== "log" && (
          <Alert variant="destructive">
            <CircleAlert />
            <AlertTitle>{t("deploy.failedRelease", { n: failed.seq })}</AlertTitle>
            <AlertDescription>
              <span className="line-clamp-3 font-mono text-xs break-all">{failed.error}</span>
            </AlertDescription>
            <AlertAction>
              <Button
                variant="outline"
                onClick={() => {
                  showLog(failed);
                }}
              >
                {t("deploy.openLog")}
              </Button>
            </AlertAction>
          </Alert>
        )}
        <Held value={section} className="flex min-w-0 flex-col gap-4">
          {({ value: held }) => {
            const value = held as AppSection;
            return value === "overview" ? (
              <AppOverview
                app={live}
                releases={items}
                pending={releases.isPending}
                running={running}
                go={go}
                onShowLog={showLog}
                onRollback={setRollbackTarget}
              />
            ) : value === "releases" ? (
              <AppReleases
                app={live}
                parent={parent}
                items={items}
                pending={releases.isPending}
                running={running}
                title={t("deploy.sections.releases")}
                onShowLog={showLog}
                onRollback={setRollbackTarget}
              />
            ) : value === "log" ? (
              <AppLog release={logRel} onRefresh={refresh} />
            ) : value === "previews" ? (
              <AppPreviews previews={previews} />
            ) : value === "source" ? (
              <FormSection title={t("deploy.sections.source")}>
                <SourceFields />
              </FormSection>
            ) : value === "triggers" ? (
              <AppTriggers app={live} pausing={pausing} onResume={togglePause} />
            ) : value === "build" ? (
              <FormSection title={t("deploy.sections.build")}>
                <BuildFields />
              </FormSection>
            ) : value === "run" ? (
              <FormSection title={t("deploy.sections.run")}>
                <RunFields />
              </FormSection>
            ) : value === "domain" ? (
              <FormSection title={t("deploy.sections.domain")}>
                <DomainFields />
              </FormSection>
            ) : value === "backups" ? (
              <ObjectBackups targets={appTargets(live, live.kind === "compose")} />
            ) : (
              <AppEnv
                app={live}
                rows={env}
                previews={f.previews}
                onChange={setEnv}
                restartable={!running && !deploying}
                restarting={restarting}
                onRestart={() => {
                  guarded("restart");
                }}
              />
            );
          }}
        </Held>
        {dirty && (
          <StickyApplyBar
            text={t("deploy.edit.changed", { count: changed.length })}
            sub={t("deploy.form.editHint")}
            busy={saving}
            action={t("common.save")}
            actionIcon={Check}
            onDiscard={() => {
              reset(live);
            }}
            onApply={() => {
              void save();
            }}
          />
        )}
      </EntityLayout>
      <ConfirmDialog
        open={!!unsavedFor}
        onOpenChange={(v) => {
          if (!v) setUnsavedFor(undefined);
        }}
        title={t("deploy.edit.unsavedTitle")}
        message={
          unsavedFor === "restart"
            ? t("deploy.edit.unsavedRestart")
            : t("deploy.edit.unsavedDeploy")
        }
        action={
          unsavedFor === "restart" ? t("deploy.edit.saveRestart") : t("deploy.edit.saveDeploy")
        }
        destructive={false}
        busy={saving || deploying || restarting}
        onConfirm={saveThen}
      />
      <ConfirmDialog
        open={!!rollbackTarget}
        onOpenChange={(v) => {
          if (!v) setRollbackTarget(undefined);
        }}
        title={t("deploy.rollbackTitle", { n: rollbackTarget?.seq ?? "" })}
        message={t("deploy.rollbackHint")}
        action={t("deploy.rollback")}
        destructive={false}
        busy={rollingBack}
        onConfirm={rollback}
      />
      <ConfirmDialog
        open={pruneOpen}
        onOpenChange={setPruneOpen}
        title={t("deploy.danger.cache")}
        message={
          cache.data?.present
            ? t(cache.data.stopped ? "deploy.danger.cacheHintStopped" : "deploy.danger.cacheHint", {
                size: formatBytes(cache.data.reclaimable),
              })
            : t("deploy.danger.cacheNone")
        }
        action={t("deploy.danger.cacheBtn")}
        destructive={false}
        busy={pruning || cache.isPending}
        onConfirm={pruneCache}
      />
      <ConfirmDialog
        open={deleteOpen}
        onOpenChange={setDeleteOpen}
        title={
          isPreview
            ? t("deploy.preview.deleteTitle", { name: live.name })
            : t("deploy.danger.deleteTitle")
        }
        message={isPreview ? t("deploy.preview.deleteText") : t("deploy.danger.deleteMessage")}
        items={deleteItems}
        confirmText={isPreview ? undefined : live.name}
        action={t("common.delete")}
        busy={deleting}
        error={deleteError}
        onConfirm={doDelete}
      >
        {!isPreview && live.site_id && (
          <Label className="flex items-center gap-2 text-sm font-normal">
            <Checkbox checked={deleteSite} onCheckedChange={(v) => setDeleteSite(v === true)} />
            {t("deploy.danger.withSite", { domain: live.spec.run.domain || live.name })}
          </Label>
        )}
        {!isPreview && !!live.spec.run.volumes?.length && (
          <Label className="flex items-center gap-2 text-sm font-normal">
            <Checkbox
              checked={deleteVolumes}
              onCheckedChange={(v) => setDeleteVolumes(v === true)}
            />
            {t("deploy.danger.withVolumes")}
          </Label>
        )}
        {!isPreview && (
          <Label className="flex items-center gap-2 text-sm font-normal">
            <Checkbox checked={deleteForce} onCheckedChange={(v) => setDeleteForce(v === true)} />
            {t("deploy.danger.force")}
          </Label>
        )}
      </ConfirmDialog>
      <ConfirmDialog
        open={!!guard.leaveTo}
        title={t("deploy.edit.leaveTitle")}
        message={t("deploy.edit.leaveHint")}
        action={t("deploy.edit.leaveAction")}
        onOpenChange={(v) => {
          if (!v) guard.stay();
        }}
        onConfirm={guard.leave}
      />
    </AppFormProvider>
  );
}
