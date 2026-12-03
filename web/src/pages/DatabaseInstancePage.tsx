import JobDialog from "@/components/JobDialog";
import { useTranslation } from "react-i18next";
import { useEffect, useEffectEvent, useRef, useState } from "react";
import { useImmer } from "use-immer";
import {
  Activity,
  ArchiveRestore,
  CircleAlert,
  CircleArrowUp,
  Copy,
  Crown,
  Database,
  HardDriveDownload,
  HardDriveUpload,
  History,
  Network,
  Pencil,
  Play,
  Plug,
  Plus,
  PowerOff,
  RotateCcw,
  RotateCw,
  ShieldOff,
  SlidersHorizontal,
  Square,
  Trash2,
  TriangleAlert,
  Upload,
  UserPlus,
  Users,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deletePgInstance,
  getPgPitr,
  pgInstanceAction,
  removePgReplication,
  restorePgAccess,
  resyncPgReplication,
  unfencePgInstance,
  upgradePgInstance,
  type PgInstance,
  type PgListOutBody,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EntityFallback from "@/components/EntityFallback";
import EntityHeader from "@/components/EntityHeader";
import EntityLayout from "@/components/EntityLayout";
import EntitySwitcher from "@/components/EntitySwitcher";
import Held from "@/components/Held";
import ListCard from "@/components/ListCard";
import SectionNav, { SectionMark, type SectionNavItem } from "@/components/SectionNav";
import StatusBadge from "@/components/StatusBadge";
import StatusDot from "@/components/StatusDot";
import type { StatusTone } from "@/components/status";
import PgActivity from "@/components/postgres/PgActivity";
import PgConnection from "@/components/postgres/PgConnection";
import PgDatabases, { type PgDatabasesHandle } from "@/components/postgres/PgDatabases";
import PgDumps from "@/components/postgres/PgDumps";
import PgInstanceSheet from "@/components/postgres/PgInstanceSheet";
import PgPendingAlert from "@/components/postgres/PgPendingAlert";
import PgPitr from "@/components/postgres/PgPitr";
import PgPooler from "@/components/postgres/PgPooler";
import PgReplication, { type PgReplicationHandle } from "@/components/postgres/PgReplication";
import PgRoles, { type PgRolesHandle } from "@/components/postgres/PgRoles";
import PgSettingsSheet, { type PgSettingsTab } from "@/components/postgres/PgSettingsSheet";
import {
  componentAvailable,
  componentState,
  kindLine,
  stateTones,
  type PgComponent,
} from "@/components/postgres/instance";
import { formatBytes, isStandby, percent } from "@/components/postgres/pg";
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
import { useCrumbs } from "@/composables/crumbs";
import { describeError, notifyError, notifySuccess, notifyWarning } from "@/composables/feedback";
import { useNode } from "@/composables/node";
import { withSudo } from "@/composables/sudo";
import { useRoute, useRouter } from "@/lib/nav";
import { queries } from "@/queries";

type Section = "databases" | "roles" | "activity" | "dumps" | PgComponent;
type PitrHandle = { backup: () => void; restore: () => void };
type PoolerHandle = { disable: () => void };

const dataSections = [
  { key: "databases", icon: Database },
  { key: "roles", icon: Users },
  { key: "activity", icon: Activity },
  { key: "dumps", icon: HardDriveDownload },
] as const;
const componentSections = [
  { key: "pitr", icon: History },
  { key: "pooler", icon: Network },
  { key: "replication", icon: Copy },
] as const;
const settingsTabs: Partial<Record<Section, PgSettingsTab>> = {
  roles: "access",
  pitr: "pitr",
  pooler: "pooler",
  replication: "replication",
};
function settingsFor(instance: PgInstance, section: Section): PgSettingsTab {
  if (instance.kind !== "managed") return "tuning";
  if (isStandby(instance)) return section === "roles" ? "access" : "version";
  return settingsTabs[section] ?? "version";
}
const markKinds: Record<StatusTone, "ok" | "off" | "error" | "dirty"> = {
  ok: "ok",
  off: "off",
  err: "error",
  warn: "dirty",
  busy: "dirty",
};

type Props = { id: string };
export default function DatabaseInstancePage({ id }: Props) {
  const { t } = useTranslation();
  const list = useQuery(queries.postgres());
  const instances = list.data?.items ?? [];
  const current = instances.find((i) => i.id === id);
  useCrumbs([current?.name]);
  if (list.isPending || (!current && list.isFetching)) return <EntityFallback kind="loading" />;
  if (list.isError) return <EntityFallback kind="error" message={describeError(list.error)} />;
  if (!current)
    return (
      <EntityFallback
        kind="missing"
        icon={Database}
        title={t("postgres.page.notFound")}
        hint={t("postgres.page.notFoundHint")}
        back={{ label: t("postgres.page.back"), to: "/database" }}
      />
    );
  return <InstanceView key={current.id} current={current} data={list.data} />;
}

type ViewProps = { current: PgInstance; data: PgListOutBody };
function InstanceView({ current, data }: ViewProps) {
  const instances = data.items;
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const node = useNode();
  const id = current.id;
  const managed = current.kind === "managed";
  const standby = isStandby(current);
  const online = current.state === "running";
  const available = (s: Section) =>
    s === "pitr" || s === "pooler" || s === "replication" ? componentAvailable(current, s) : true;
  const section = (() => {
    const h = route.hash.slice(1) as Section;
    return [...dataSections, ...componentSections].some((s) => s.key === h) && available(h)
      ? h
      : "databases";
  })();
  function go(s: Section) {
    void router.patch({}, `#${s}`);
  }
  const settingsTab = route.query.settings
    ? (String(route.query.settings) as PgSettingsTab)
    : undefined;
  function setSettingsTab(v: PgSettingsTab | undefined) {
    void router.patch({ settings: v });
  }
  const settingsHash = route.hash === "#settings";
  const fixSettingsHash = useEffectEvent(() => {
    void router.patch({ settings: "tuning" }, "");
  });
  useEffect(() => {
    if (settingsHash) fixSettingsHash();
  }, [settingsHash]);

  const dbs = useQuery({ ...queries.pgDatabases(id), enabled: online });
  const roles = useQuery({ ...queries.pgRoles(id), enabled: online });
  const activity = useQuery({ ...queries.pgActivity(id), enabled: online });
  const dumps = useQuery({ ...queries.pgDumps(id) });
  const counts: Partial<Record<Section, number>> = {
    databases: dbs.data?.filter((d) => !d.system).length,
    roles: roles.data?.length,
    activity: activity.data?.length,
    dumps: dumps.data?.length,
  };
  const pitrQuery = useQuery({
    queryKey: ["pg-pitr", id],
    queryFn: async () => (await getPgPitr({ path: { id } })).data,
    enabled: managed && section === "pitr",
  });
  const pitr = {
    ready: !!pitrQuery.data?.configured,
    canRestore: !!pitrQuery.data?.backups.length,
    enabled: !!pitrQuery.data?.enabled,
  };
  const poolerQuery = useQuery({
    ...queries.pgPooler(id),
    enabled: managed && section === "pooler",
  });
  const replQuery = useQuery({
    ...queries.pgReplication(id),
    enabled: managed && !standby && section === "replication",
  });
  const replReady =
    !!replQuery.data?.endpoint?.applied && !replQuery.data.endpoint.removing && !current.fenced;

  const dbRef = useRef<PgDatabasesHandle>(null);
  const rolesRef = useRef<PgRolesHandle>(null);
  const pitrRef = useRef<PitrHandle>(null);
  const poolerRef = useRef<PoolerHandle>(null);
  const replRef = useRef<PgReplicationHandle>(null);

  const [busy, setBusy] = useState("");
  const [conn, setConn] = useState(false);
  const [edit, setEdit] = useState(false);
  const [recreateJob, updateRecreateJob] = useImmer({ open: false, id: "" });
  const outside = (() => {
    if (!managed) return null;
    if (current.state === "missing") return "missing";
    if (current.auth_failed) return "auth";
    return null;
  })();
  async function fixOutside() {
    setBusy("fix");
    try {
      if (outside === "auth" && isStandby(current)) {
        await withSudo(() =>
          resyncPgReplication({
            body: {
              replica_node: node,
              replica_instance: id,
              primary_instance: current.standby.primary_instance,
            },
          }),
        );
        notifySuccess(t("postgres.repl.resynced", { name: current.name }));
      } else if (outside === "missing") {
        const { data } = await withSudo(() => upgradePgInstance({ path: { id } }));
        if (data) updateRecreateJob({ open: true, id: data.job_id });
      } else {
        await withSudo(() => restorePgAccess({ path: { id } }));
        notifySuccess(t("postgres.outside.restored", { name: current.name }));
      }
      await qc.invalidateQueries({ queryKey: ["postgres"] });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  async function action(a: "start" | "stop" | "restart") {
    setBusy(a);
    try {
      await pgInstanceAction({ path: { id }, body: { action: a } });
      notifySuccess(
        t(
          `postgres.instance.${a === "start" ? "started" : a === "stop" ? "stopped" : "restarted"}`,
          { name: current.name },
        ),
      );
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
      await Promise.all(
        ["postgres", "pg-settings", "pg-config"].map((key) =>
          qc.invalidateQueries({ queryKey: [key] }),
        ),
      );
    }
  }
  const [unfence, updateUnfence] = useImmer({ open: false, busy: false, error: "" });
  async function doUnfence() {
    updateUnfence((d) => {
      d.busy = true;
      d.error = "";
    });
    try {
      await withSudo(() => unfencePgInstance({ path: { id } }));
      updateUnfence((d) => {
        d.open = false;
      });
      notifySuccess(t("postgres.repl.unfenced", { name: current.name }));
      await qc.invalidateQueries({ queryKey: ["postgres"] });
    } catch (err) {
      updateUnfence((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateUnfence((d) => {
        d.busy = false;
      });
    }
  }
  const [remove, updateRemove] = useImmer({ open: false, volume: false, busy: false, error: "" });
  async function doRemove() {
    updateRemove((d) => {
      d.busy = true;
      d.error = "";
    });
    try {
      if (isStandby(current)) {
        const { data } = await withSudo(() =>
          removePgReplication({
            body: {
              replica_node: node,
              replica_instance: id,
              primary_instance: current.standby.primary_instance,
            },
          }),
        );
        if (data.problems.length) notifyWarning(data.problems.join("; "));
      } else {
        await withSudo(() => deletePgInstance({ path: { id }, query: { volume: remove.volume } }));
      }
      updateRemove((d) => {
        d.open = false;
      });
      notifySuccess(t("postgres.instance.deleting", { name: current.name }));
      void router.push("/database");
    } catch (err) {
      updateRemove((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateRemove((d) => {
        d.busy = false;
      });
    }
  }

  const navItems: SectionNavItem<Section>[] = [
    ...dataSections.map((s, i) => ({
      key: s.key,
      icon: s.icon,
      label: t(`postgres.tabs.${s.key}`),
      count: online || s.key === "dumps" ? counts[s.key] : undefined,
      heading: i === 0 ? t("postgres.page.groups.data") : undefined,
    })),
    ...componentSections.map((s, i) => ({
      key: s.key,
      icon: s.icon,
      label: t(`postgres.tabs.${s.key}`),
      hint: t(`postgres.page.comp.${s.key}.tech`),
      heading: i === 0 ? t("postgres.page.groups.components") : undefined,
      disabled: !available(s.key),
      title: available(s.key)
        ? undefined
        : managed
          ? t("postgres.page.standbyOnly")
          : t("postgres.page.managedOnly"),
    })),
  ];
  const isComponent = section === "pitr" || section === "pooler" || section === "replication";
  const settingsButton = (
    <Button
      variant="outline"
      onClick={() => {
        setSettingsTab(settingsFor(current, section));
      }}
    >
      <SlidersHorizontal />
      {t("postgres.page.configure")}
    </Button>
  );
  const sectionActions =
    section === "databases" && online && !standby ? (
      <>
        <Button variant="outline" onClick={() => dbRef.current?.restore()}>
          <Upload />
          {t("postgres.db.import")}
        </Button>
        <Button onClick={() => dbRef.current?.create()}>
          <Plus />
          {t("postgres.db.create")}
        </Button>
      </>
    ) : section === "roles" && online && !standby ? (
      <Button onClick={() => rolesRef.current?.create()}>
        <UserPlus />
        {t("postgres.roles.create")}
      </Button>
    ) : section === "pitr" ? (
      <>
        {pitr.ready && (
          <>
            <Button
              variant="outline"
              disabled={!pitr.enabled || !online}
              onClick={() => pitrRef.current?.backup()}
            >
              <HardDriveUpload />
              {t("postgres.pitr.backupNow")}
            </Button>
            <Button disabled={!pitr.canRestore} onClick={() => pitrRef.current?.restore()}>
              <ArchiveRestore />
              {t("postgres.pitr.restoreButton")}
            </Button>
          </>
        )}
        {settingsButton}
      </>
    ) : section === "pooler" ? (
      <>
        {poolerQuery.data?.enabled && (
          <Button variant="outline" onClick={() => poolerRef.current?.disable()}>
            <PowerOff />
            {t("postgres.pooler.disable")}
          </Button>
        )}
        {settingsButton}
      </>
    ) : section === "replication" ? (
      <>
        {isStandby(current) && current.standby.state === "streaming" ? (
          <Button onClick={() => replRef.current?.promote()}>
            <Crown />
            {t("postgres.repl.promote")}
          </Button>
        ) : replReady ? (
          <Button variant="outline" onClick={() => replRef.current?.add()}>
            <Plus />
            {t("postgres.repl.add")}
          </Button>
        ) : null}
        {settingsButton}
      </>
    ) : null;
  const pitrFailing = current.components?.pitr === "failing" && available("pitr");
  const upgrade = current.upgrade || current.recreate;
  return (
    <EntityLayout
      back={{ label: t("postgres.page.back"), to: "/database" }}
      section={section}
      switcher={
        <EntitySwitcher
          label={t("postgres.page.switcher")}
          value={id}
          subtitle={kindLine(t, current)}
          items={instances.map((i) => ({
            key: i.id,
            label: i.name,
            meta: i.version || (i.major ? String(i.major) : undefined),
            tone: stateTones[i.state],
          }))}
          to={(key) => ({ path: `/database/${key}`, hash: route.hash })}
        />
      }
      nav={
        <SectionNav
          label={t("common.sections")}
          items={navItems}
          value={section}
          onSelect={go}
          mark={(key) =>
            (key === "pitr" || key === "pooler" || key === "replication") && available(key) ? (
              <SectionMark kind={markKinds[componentState(t, current, key).tone]} />
            ) : null
          }
        />
      }
    >
      <EntityHeader
        title={current.name}
        badges={
          <>
            <Badge variant="outline" className="gap-1.5 tabular-nums">
              <StatusDot tone={stateTones[current.state]} className="size-1.5" />
              {current.version || (current.major ? String(current.major) : "—")}
            </Badge>
            <span className="text-muted-foreground text-xs font-medium tracking-normal">
              {t(`postgres.state.${current.state}`)}
            </span>
          </>
        }
        subtitle={kindLine(t, current)}
        actions={
          <>
            <Button
              variant="outline"
              disabled={!online}
              onClick={() => {
                setConn(true);
              }}
            >
              <Plug />
              {t("postgres.page.connection")}
            </Button>
            <Button
              variant="outline"
              onClick={() => {
                setSettingsTab(
                  isComponent ? settingsFor(current, "databases") : settingsFor(current, section),
                );
              }}
            >
              <SlidersHorizontal />
              {t("postgres.page.server")}
            </Button>
            <DropdownMenu>
              <ActionsTrigger
                header
                busy={busy === "start" || busy === "stop" || busy === "restart"}
              />
              <DropdownMenuContent align="end">
                {managed ? (
                  <>
                    {!online && (
                      <DropdownMenuItem
                        disabled={current.state === "missing"}
                        onClick={() => void action("start")}
                      >
                        <Play />
                        {t("postgres.instance.start")}
                      </DropdownMenuItem>
                    )}
                    {online && (
                      <DropdownMenuItem onClick={() => void action("restart")}>
                        <RotateCw />
                        {t("postgres.instance.restart")}
                      </DropdownMenuItem>
                    )}
                    {online && (
                      <DropdownMenuItem onClick={() => void action("stop")}>
                        <Square />
                        {t("postgres.instance.stop")}
                      </DropdownMenuItem>
                    )}
                  </>
                ) : (
                  <>
                    <DropdownMenuItem onClick={() => setEdit(true)}>
                      <Pencil />
                      {t("postgres.instance.edit")}
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      onClick={() => void qc.invalidateQueries({ queryKey: ["postgres"] })}
                    >
                      <RotateCcw />
                      {t("postgres.instance.recheck")}
                    </DropdownMenuItem>
                  </>
                )}
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  variant="destructive"
                  onClick={() => {
                    updateRemove({ open: true, volume: false, busy: false, error: "" });
                  }}
                >
                  <Trash2 />
                  {managed ? t("postgres.instance.delete") : t("postgres.instance.forget")}
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </>
        }
        facts={[
          { k: t("postgres.card.size"), v: online ? formatBytes(current.size) : "—" },
          {
            k: t("postgres.card.conns"),
            v: online ? `${current.connections} / ${current.max_connections}` : "—",
          },
          { k: t("postgres.card.cacheHit"), v: online ? percent(current.cache_hit) : "—" },
        ]}
      />
      {outside && (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertTitle>{t(`postgres.outside.${outside}`, { name: current.name })}</AlertTitle>
          <AlertDescription>{t(`postgres.outside.${outside}Hint`)}</AlertDescription>
          <AlertAction>
            <Button variant="outline" disabled={busy !== ""} onClick={() => void fixOutside()}>
              {busy === "fix" ? <Spinner /> : null}
              {t(`postgres.outside.${outside}Action`)}
            </Button>
          </AlertAction>
        </Alert>
      )}
      <PgPendingAlert instance={current} />
      {current.fenced && (
        <Alert variant="warning">
          <ShieldOff />
          <AlertTitle>{t("postgres.repl.fenced", { name: current.name })}</AlertTitle>
          <AlertDescription>
            {current.fenced.reason}
            {". "}
            {t("postgres.repl.fencedHint")}
          </AlertDescription>
          <AlertAction>
            <Button
              variant="outline"
              onClick={() => updateUnfence({ open: true, busy: false, error: "" })}
            >
              {t("postgres.repl.unfence")}
            </Button>
          </AlertAction>
        </Alert>
      )}
      {isStandby(current) && (
        <Alert>
          <Copy />
          <AlertTitle>
            {t("postgres.repl.readOnly", { primary: current.standby.primary_label })}
          </AlertTitle>
          <AlertDescription>{t("postgres.repl.readOnlyHint")}</AlertDescription>
        </Alert>
      )}
      {pitrFailing && section !== "pitr" && (
        <Alert variant="destructive">
          <CircleAlert />
          <AlertTitle>{t("postgres.page.pitrFailing")}</AlertTitle>
          {current.components?.pitr_error && (
            <AlertDescription className="wrap-anywhere">
              {current.components.pitr_error}
            </AlertDescription>
          )}
          <AlertAction>
            <Button variant="outline" onClick={() => go("pitr")}>
              {t("postgres.page.openPitr")}
            </Button>
          </AlertAction>
        </Alert>
      )}
      {upgrade && !outside && (
        <Alert variant="warning">
          <CircleArrowUp />
          <AlertTitle>
            {current.upgrade
              ? t("postgres.page.upgrade", { v: current.upgrade })
              : t("postgres.settings.recreate")}
          </AlertTitle>
          <AlertDescription>{t("postgres.page.upgradeHint")}</AlertDescription>
          <AlertAction>
            <Button variant="outline" onClick={() => setSettingsTab("version")}>
              {t("postgres.page.openSettings")}
            </Button>
          </AlertAction>
        </Alert>
      )}
      <Held value={section}>
        {({ value }) => (
          <ListCard
            icon={componentSections.find((s) => s.key === value)?.icon}
            title={
              value === "pitr" || value === "pooler" || value === "replication" ? (
                <>
                  {t(`postgres.page.comp.${value}.title`)}
                  <Badge variant="outline" className="font-mono">
                    {t(`postgres.page.comp.${value}.tech`)}
                  </Badge>
                  <StatusBadge tone={componentState(t, current, value).tone}>
                    {componentState(t, current, value).status}
                  </StatusBadge>
                </>
              ) : (
                <>
                  {t(`postgres.tabs.${value}`)}
                  {counts[value] !== undefined && (online || value === "dumps") && (
                    <span className="text-muted-foreground text-sm font-normal tabular-nums">
                      {counts[value]}
                    </span>
                  )}
                </>
              )
            }
            description={
              value === "pitr" || value === "pooler" || value === "replication"
                ? t(`postgres.page.comp.${value}.desc`)
                : undefined
            }
            action={sectionActions}
          >
            {value === "databases" ? (
              <PgDatabases ref={dbRef} instance={current} extensions={data.extensions} />
            ) : value === "roles" ? (
              <PgRoles ref={rolesRef} instance={current} />
            ) : value === "activity" ? (
              <PgActivity instance={current} active />
            ) : value === "pitr" ? (
              <PgPitr
                ref={pitrRef}
                instance={current}
                onConfigure={() => setSettingsTab("pitr")}
                onRestored={(i) => {
                  void qc.invalidateQueries({ queryKey: ["postgres"] });
                  void router.push(`/database/${i}`);
                }}
              />
            ) : value === "replication" ? (
              <PgReplication
                ref={replRef}
                instance={current}
                onConfigure={() => setSettingsTab("replication")}
              />
            ) : value === "pooler" ? (
              <PgPooler
                ref={poolerRef}
                instance={current}
                onConfigure={() => setSettingsTab("pooler")}
              />
            ) : (
              <PgDumps instance={current} />
            )}
          </ListCard>
        )}
      </Held>
      <PgConnection open={conn} onOpenChange={setConn} instanceId={id} database={current.dbname} />
      {!managed && (
        <PgInstanceSheet
          open={edit}
          onOpenChange={setEdit}
          mode="connect"
          instance={current}
          majors={data.majors}
          versions={data.versions}
          defaultMajor={data.default_major}
          runtimes={data.runtimes}
          onSaved={() => void qc.invalidateQueries({ queryKey: ["postgres"] })}
        />
      )}
      <JobDialog
        open={recreateJob.open}
        onOpenChange={(v) =>
          updateRecreateJob((d) => {
            d.open = v;
          })
        }
        title={t("postgres.outside.recreating", { name: current.name })}
        hint={t("postgres.instance.creatingHint")}
        jobId={recreateJob.id}
        onFinished={() => void qc.invalidateQueries({ queryKey: ["postgres"] })}
      />
      <ConfirmDialog
        open={remove.open}
        onOpenChange={(v) =>
          updateRemove((d) => {
            d.open = v;
          })
        }
        title={
          managed
            ? t("postgres.instance.deleteTitle", { name: current.name })
            : t("postgres.instance.forgetTitle", { name: current.name })
        }
        message={
          isStandby(current)
            ? t("postgres.repl.deleteStandbyWarn")
            : managed
              ? t("postgres.instance.deleteWarn")
              : t("postgres.instance.forgetWarn")
        }
        confirmText={current.name}
        action={managed ? t("postgres.instance.delete") : t("postgres.instance.forget")}
        busy={remove.busy}
        error={remove.error}
        onConfirm={doRemove}
      >
        {managed && !isStandby(current) ? (
          <label className="flex cursor-pointer items-start gap-2 text-xs">
            <Checkbox
              checked={remove.volume}
              onCheckedChange={(v) =>
                updateRemove((d) => {
                  d.volume = v === true;
                })
              }
              className="mt-0.5"
            />
            <span>
              {t("postgres.instance.deleteVolume", { name: `ingrest-pg-${current.name}` })}
            </span>
          </label>
        ) : null}
      </ConfirmDialog>
      <ConfirmDialog
        open={unfence.open}
        onOpenChange={(v) =>
          updateUnfence((d) => {
            d.open = v;
          })
        }
        title={t("postgres.repl.unfenceTitle", { name: current.name })}
        message={t("postgres.repl.unfenceWarn")}
        action={t("postgres.repl.unfence")}
        busy={unfence.busy}
        error={unfence.error}
        onConfirm={doUnfence}
      />
      <PgSettingsSheet tab={settingsTab} onTabChange={setSettingsTab} instance={current} />
    </EntityLayout>
  );
}
