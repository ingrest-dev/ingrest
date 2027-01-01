import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Database, GitBranch, Globe, History, Info } from "lucide-react";
import {
  getJob,
  getMigrationInventory,
  importMigration,
  type MigrateApp,
  type MigrateDatabase,
  type MigrateSite,
  type PanelRestoreReport,
} from "@/api/gen";
import { ApiError } from "@/api/http";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import SkeletonRows from "@/components/SkeletonRows";
import MigrateSummary, {
  type MigrateDone,
  type MigrateResult,
} from "@/components/backups/MigrateSummary";
import {
  AppRow,
  DatabaseRow,
  NONE,
  SiteRow,
  appTargets,
  dbMovable,
  movable,
  pickOf as dataPick,
  type AppPick,
  type Pick,
} from "@/components/backups/MigrateRows";
import RestoreOffers from "@/components/backups/RestoreOffers";
import PanelRestoreText, {
  type PanelRestoreTextValue,
} from "@/components/backups/PanelRestoreText";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { FieldGroup } from "@/components/ui/field";
import { formatRelative, formatServerTime } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { isSudoCanceled } from "@/composables/sudo";

type Props = {
  report: PanelRestoreReport;
  keys: PanelRestoreTextValue;
  access: PanelRestoreTextValue;
  onKeys: (v: PanelRestoreTextValue) => void;
  onAccess: (v: PanelRestoreTextValue) => void;
  discarding: boolean;
  onDiscard: () => void;
  onStageChanged: () => void;
};

export default function MigrateView({
  report,
  keys,
  access,
  onKeys,
  onAccess,
  discarding,
  onDiscard,
  onStageChanged,
}: Props) {
  const { t } = useTranslation();
  const [round, setRound] = useState(() => (keys.text.trim() ? 1 : 0));
  const [picks, setPicks] = useState<Record<string, Pick>>({});
  const [appPicks, setAppPicks] = useState<Record<string, AppPick>>({});
  const [dbPicks, setDbPicks] = useState<Record<string, Pick>>({});
  const [confirm, setConfirm] = useState({ open: false, busy: false, error: "" });
  const [job, setJob] = useState("");
  const [done, setDone] = useState<MigrateDone | null>(null);
  const inv = useQuery({
    queryKey: ["migrate-inventory", report.stage, round],
    queryFn: async () =>
      (
        await getMigrationInventory({
          body: { keys: keys.text, access: access.text || undefined },
        })
      ).data,
    enabled: round > 0,
    retry: false,
    refetchOnWindowFocus: false,
    staleTime: Infinity,
    gcTime: 0,
  });
  const sites = inv.data?.sites ?? [];
  const pickOf = (s: MigrateSite): Pick => ({
    on: movable(s) && (picks[s.id]?.on ?? true),
    data: picks[s.id]?.data ?? (s.data.length ? "0" : NONE),
  });
  const apps = inv.data?.apps ?? [];
  const appPickOf = (a: MigrateApp): AppPick => ({
    on: movable(a) && (appPicks[a.id]?.on ?? true),
    deploy: appPicks[a.id]?.deploy ?? true,
    data: Object.fromEntries(
      appTargets(a).map((x) => [
        x.item,
        appPicks[a.id]?.data[x.item] ?? (x.data.length ? "0" : NONE),
      ]),
    ),
  });
  const dbs = inv.data?.databases ?? [];
  const dbPickOf = (d: MigrateDatabase): Pick => ({
    on: dbMovable(d) && (dbPicks[d.key]?.on ?? !d.exists),
    data: dbPicks[d.key]?.data ?? "0",
  });
  const chosen = sites.filter((s) => pickOf(s).on);
  const chosenApps = apps.filter((a) => appPickOf(a).on);
  const chosenDbs = dbs.filter((d) => dbPickOf(d).on);
  const count = chosen.length + chosenApps.length + chosenDbs.length;
  const names = new Set(chosen.map((s) => s.name));
  const certs = (inv.data?.certificates ?? []).filter((c) => c.sites.some((n) => names.has(n)));
  const short = report.snapshot.slice(0, 8);
  const startLabel = count
    ? t("backups.panelRestore.move.startN", { n: count })
    : t("backups.panelRestore.move.start");
  function pick(s: MigrateSite, p: Partial<Pick>) {
    setPicks((all) => ({ ...all, [s.id]: { ...pickOf(s), ...p } }));
  }
  function pickApp(a: MigrateApp, p: Partial<AppPick>) {
    setAppPicks((all) => ({ ...all, [a.id]: { ...appPickOf(a), ...p } }));
  }
  function pickDb(d: MigrateDatabase, p: Partial<Pick>) {
    setDbPicks((all) => ({ ...all, [d.key]: { ...dbPickOf(d), ...p } }));
  }
  async function start() {
    setConfirm((c) => ({ ...c, busy: true, error: "" }));
    try {
      const { data } = await importMigration({
        body: {
          keys: keys.text,
          access: access.text || undefined,
          stage: report.stage,
          sites: chosen.map((s) => ({ id: s.id, data: dataPick(s.data[Number(pickOf(s).data)]) })),
          ...(chosenApps.length > 0 && {
            apps: chosenApps.map((a) => {
              const p = appPickOf(a);
              const data = appTargets(a).flatMap((x) => {
                const d = dataPick(x.data[Number(p.data[x.item])]);
                return d ? [d] : [];
              });
              return {
                id: a.id,
                data: data.length ? data : undefined,
                deploy: !a.paused && p.deploy ? true : undefined,
              };
            }),
          }),
          ...(chosenDbs.length > 0 && {
            databases: chosenDbs.map((d) => ({
              key: d.key,
              data: dataPick(d.data[Number(dbPickOf(d).data)] ?? d.data[0])!,
              replace: d.exists ? true : undefined,
            })),
          }),
        },
      });
      setConfirm({ open: false, busy: false, error: "" });
      setDone(null);
      setJob(data.job_id);
    } catch (err) {
      if (err instanceof ApiError && err.code === "stage_changed") {
        setConfirm({ open: false, busy: false, error: "" });
        onStageChanged();
        return;
      }
      setConfirm((c) => ({
        ...c,
        busy: false,
        error: isSudoCanceled(err) ? "" : describeError(err),
      }));
    }
  }
  async function finished(status: string) {
    let result: MigrateResult | undefined;
    try {
      result = (await getJob({ path: { id: job } })).data.result as MigrateResult | undefined;
    } catch {
      result = undefined;
    }
    setDone({ status: status === "succeeded" ? "succeeded" : "failed", result });
  }
  function again() {
    setJob("");
    setDone(null);
    setPicks({});
    setAppPicks({});
    setDbPicks({});
    setRound((r) => r + 1);
  }
  const hint = t("backups.panelRestore.move.hint", {
    set: report.set,
    snapshot: short,
    taken: formatServerTime(report.taken),
    prepared: formatRelative(report.prepared_at),
  });
  if (job)
    return (
      <div className="flex flex-col gap-6">
        <FormSection
          title={t("backups.panelRestore.move.title")}
          description={hint}
          bodyClass="gap-4"
        >
          <JobLog jobId={job} maxHeight="30vh" serverTime onFinished={(s) => void finished(s)} />
          {done && <MigrateSummary done={done} />}
        </FormSection>
        {done && (
          <div className="flex flex-wrap justify-end gap-2">
            <Button variant="outline" disabled={discarding} onClick={onDiscard}>
              {discarding && <Spinner />}
              {t("backups.panelRestore.move.discard")}
            </Button>
            <Button variant="outline" onClick={again}>
              {t("backups.panelRestore.move.again")}
            </Button>
          </div>
        )}
      </div>
    );
  if (!round)
    return (
      <div className="flex flex-col gap-6">
        <RestoreOffers
          disabled={discarding}
          onUse={(v) => {
            onKeys(v);
            setRound(1);
          }}
        />
        <FormSection
          title={t("backups.panelRestore.move.keysTitle")}
          description={t("backups.panelRestore.move.keysHint")}
        >
          <form
            id="migrate-keys"
            onSubmit={(e) => {
              e.preventDefault();
              setRound(1);
            }}
          >
            <FieldGroup>
              <PanelRestoreText
                id="mv-keys"
                label={t("backups.panelRestore.keys.keys")}
                hint={t("backups.panelRestore.keys.keysHint")}
                value={keys}
                onChange={onKeys}
              />
              <PanelRestoreText
                id="mv-access"
                label={t("backups.panelRestore.keys.access")}
                hint={t("backups.panelRestore.keys.accessHint")}
                value={access}
                onChange={onAccess}
              />
              <div className="flex flex-wrap justify-end gap-2">
                <Button type="button" variant="outline" disabled={discarding} onClick={onDiscard}>
                  {discarding && <Spinner />}
                  {t("backups.panelRestore.move.discard")}
                </Button>
                <Button type="submit" disabled={!keys.text.trim()}>
                  {t("backups.panelRestore.move.read")}
                </Button>
              </div>
            </FieldGroup>
          </form>
        </FormSection>
      </div>
    );
  if (inv.isPending)
    return (
      <ListCard title={t("backups.panelRestore.move.sites")}>
        <SkeletonRows className="gap-3 p-4" />
      </ListCard>
    );
  if (inv.isError)
    return (
      <div className="flex flex-col gap-4">
        <ErrorAlert>{describeError(inv.error)}</ErrorAlert>
        <div className="flex flex-wrap justify-end gap-2">
          <Button variant="outline" disabled={discarding} onClick={onDiscard}>
            {discarding && <Spinner />}
            {t("backups.panelRestore.move.discard")}
          </Button>
          <Button variant="outline" onClick={() => setRound(0)}>
            {t("backups.panelRestore.move.keysAgain")}
          </Button>
        </div>
      </div>
    );
  const data = inv.data;
  return (
    <div className="flex flex-col gap-6">
      <p className="text-muted-foreground text-sm">{hint}</p>
      {data.notes.length > 0 && (
        <Alert>
          <Info />
          <AlertDescription>
            <ul className="flex list-disc flex-col gap-1 pl-4">
              {data.notes.map((n) => (
                <li key={n} className="wrap-anywhere">
                  {n}
                </li>
              ))}
            </ul>
          </AlertDescription>
        </Alert>
      )}
      <ListCard
        title={t("backups.panelRestore.move.sites")}
        description={t("backups.panelRestore.move.sitesHint")}
      >
        {sites.length ? (
          <ul className="divide-y">
            {sites.map((s) => (
              <SiteRow key={s.id} site={s} pick={pickOf(s)} onPick={(p) => pick(s, p)} />
            ))}
          </ul>
        ) : (
          <EmptyRow>{t("backups.panelRestore.move.none")}</EmptyRow>
        )}
        {data.owned.length > 0 && (
          <div className="text-muted-foreground flex flex-col gap-1 border-t px-4 py-3 text-xs">
            <span>{t("backups.panelRestore.move.owned")}</span>
            {data.owned.map((o) => (
              <span key={o.name} className="wrap-anywhere">
                <span className="text-foreground font-medium">{o.name}</span> · {o.reason}
              </span>
            ))}
          </div>
        )}
      </ListCard>
      {certs.length > 0 && (
        <ListCard
          title={t("backups.panelRestore.move.certificates")}
          description={t("backups.panelRestore.move.certificatesHint")}
        >
          <ul className="divide-y">
            {certs.map((c) => (
              <li key={c.id} className="flex min-w-0 flex-col gap-0.5 px-4 py-3">
                <span className="text-sm font-medium wrap-anywhere">{c.name}</span>
                <span className="text-muted-foreground text-xs wrap-anywhere">
                  {[
                    c.subjects.join(", "),
                    c.not_after
                      ? t("backups.panelRestore.move.until", {
                          date: formatServerTime(c.not_after),
                        })
                      : "",
                    c.dns_credential
                      ? t("backups.panelRestore.move.dnsCredential", { name: c.dns_credential })
                      : "",
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                </span>
                {c.notes.map((n) => (
                  <span key={n} className="text-muted-foreground text-xs wrap-anywhere">
                    {n}
                  </span>
                ))}
              </li>
            ))}
          </ul>
        </ListCard>
      )}
      {apps.length > 0 && (
        <ListCard
          title={t("backups.panelRestore.move.apps")}
          description={t("backups.panelRestore.move.appsHint")}
        >
          <ul className="divide-y">
            {apps.map((a) => (
              <AppRow key={a.id} app={a} pick={appPickOf(a)} onPick={(p) => pickApp(a, p)} />
            ))}
          </ul>
        </ListCard>
      )}
      {dbs.length > 0 && (
        <ListCard
          title={t("backups.panelRestore.move.databases")}
          description={t("backups.panelRestore.move.databasesHint")}
        >
          <ul className="divide-y">
            {dbs.map((d) => (
              <DatabaseRow key={d.key} db={d} pick={dbPickOf(d)} onPick={(p) => pickDb(d, p)} />
            ))}
          </ul>
        </ListCard>
      )}
      <div className="flex flex-wrap justify-end gap-2">
        <Button variant="outline" disabled={discarding} onClick={onDiscard}>
          {discarding && <Spinner />}
          {t("backups.panelRestore.move.discard")}
        </Button>
        <Button
          disabled={!count || discarding}
          onClick={() => setConfirm({ open: true, busy: false, error: "" })}
        >
          {startLabel}
        </Button>
      </div>
      <ConfirmDialog
        open={confirm.open}
        onOpenChange={(v) => {
          if (!confirm.busy) setConfirm((c) => ({ ...c, open: v }));
        }}
        title={t("backups.panelRestore.move.confirmTitle")}
        message={t("backups.panelRestore.move.confirmText")}
        items={[
          ...chosen.map((s) => ({ icon: Globe, text: s.name })),
          ...chosenApps.map((a) => ({ icon: GitBranch, text: a.name })),
          ...chosenDbs.map((d) => ({
            icon: Database,
            text: [d.name, d.instance, d.exists ? t("backups.panelRestore.move.replaced") : ""]
              .filter(Boolean)
              .join(" · "),
          })),
        ]}
        action={startLabel}
        icon={History}
        busy={confirm.busy}
        error={confirm.error}
        onConfirm={() => void start()}
      />
    </div>
  );
}
