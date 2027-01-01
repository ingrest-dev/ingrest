import { useTranslation } from "react-i18next";
import { useState } from "react";
import { KeyRound, Server, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  dropPanelRestore,
  getPanelRestore,
  inspectPanelRestore,
  listBackupSnapshots,
  stagePanelRestore,
  stageSetPanelRestore,
  type PanelRestoreReport,
  type PanelRestoreSource,
} from "@/api/gen";
import { ApiError } from "@/api/http";
import FormSection from "@/components/FormSection";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SkeletonRows from "@/components/SkeletonRows";
import PanelRestoreReportView, {
  type PanelRestoreApplied,
} from "@/components/backups/PanelRestoreReport";
import PanelRestoreSources, {
  firstChoice,
  newestSnapshots,
  type PanelRestoreChoice,
} from "@/components/backups/PanelRestoreSources";
import PanelRestoreText, {
  type PanelRestoreTextValue,
} from "@/components/backups/PanelRestoreText";
import PanelRestoreWaiting from "@/components/backups/PanelRestoreWaiting";
import MigrateView from "@/components/backups/MigrateView";
import RestoreOffers from "@/components/backups/RestoreOffers";
import RestoreView from "@/components/backups/RestoreView";
import { Sheet, SheetContent } from "@/components/kit/sheet";
import { Alert, AlertAction, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { FieldGroup } from "@/components/ui/field";
import { describeError } from "@/composables/feedback";
import { LOCAL_NODE, useNode } from "@/composables/node";
import { useSwitchNode } from "@/composables/nodeSwitch";
import { useSubmit } from "@/composables/submit";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { session } from "@/session";
import { clearPanelRestore } from "@/composables/panelRestore";
import { formatServerTime } from "@/composables/datetime";
import { TextButton } from "@/components/kit/text-button";
import { useRoute, useRouter } from "@/lib/nav";
import { queries } from "@/queries";

const preparedKey = ["panel-restore"] as const;
const empty: PanelRestoreTextValue = { text: "", file: "" };

type Props = Record<string, never>;
export default function PanelRestorePage(_props: Props) {
  const { t } = useTranslation();
  const node = useNode();
  const switchNode = useSwitchNode();
  const own = ownOf(useRoute().query);
  return (
    <>
      <PageHeader
        title={t(own ? "backups.panelRestore.title" : "backups.panelRestore.keysTitle")}
        subtitle={t(own ? "backups.panelRestore.subtitle" : "backups.panelRestore.keysSubtitle")}
      />
      {node !== LOCAL_NODE ? (
        <Alert>
          <Server />
          <AlertDescription>{t("backups.panelRestore.remote")}</AlertDescription>
          <AlertAction>
            <Button variant="outline" onClick={() => void switchNode(LOCAL_NODE)}>
              {t("backups.panelRestore.switchLocal")}
            </Button>
          </AlertAction>
        </Alert>
      ) : (
        <PanelRestoreFlow />
      )}
    </>
  );
}

type Own = { set: string; storage: string; snapshot: string; at?: string };

function ownOf(query: Record<string, unknown>): Own | null {
  const [set, storage, snapshot, at] = [query.set, query.storage, query.snapshot, query.at].map(
    (v) => (typeof v === "string" ? v : ""),
  );
  return set && storage && snapshot ? { set, storage, snapshot, at: at || undefined } : null;
}

function sameStage(r: PanelRestoreReport, own: Own) {
  return r.purpose !== "import" && r.set_id === own.set && r.snapshot.startsWith(own.snapshot);
}

function PanelRestoreFlow() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const own = ownOf(route.query);
  useQuery(queries.backups());
  const [asked, setAsked] = useState(() => session().sudoUntil > Date.now());
  const [applied, setApplied] = useState<PanelRestoreApplied | null>(null);
  const prepared = useQuery({
    queryKey: preparedKey,
    queryFn: async () => {
      try {
        return (await withSudo(() => getPanelRestore())).data;
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null;
        throw err;
      }
    },
    retry: false,
    refetchOnWindowFocus: false,
    enabled: asked && !applied,
  });
  const [keys, setKeys] = useState(empty);
  const [access, setAccess] = useState(empty);
  const [sources, setSources] = useState<PanelRestoreSource[] | null>(null);
  const [choice, setChoice] = useState<PanelRestoreChoice | null>(null);
  const [stageJob, setStageJob] = useState({ id: "", running: false });
  const [discarding, setDiscarding] = useState(false);
  const [purpose, setPurpose] = useState<"import" | undefined>(undefined);
  const [changed, setChanged] = useState(false);
  const [data, setData] = useState({ open: false, round: 0 });
  const find = useSubmit({ known: ["keys", "access"] });
  const stage = useSubmit({ known: [] });
  const staging = stageJob.running;
  const source = sources?.find((x) => x.id === choice?.source);
  const chosen = source?.snapshots.find((x) => x.id === choice?.snapshot);
  async function inspect(text = keys.text) {
    await find.run(async () => {
      const { data } = await inspectPanelRestore({
        body: { keys: text, access: access.text || undefined },
      });
      setSources(data.sources);
      setChoice(firstChoice(data.sources));
    });
  }
  async function prepare(want?: "import") {
    if (!choice) return;
    setChanged(false);
    setPurpose(want);
    setStageJob({ id: "", running: false });
    await stage.run(async () => {
      const { data } = await stagePanelRestore({
        body: {
          keys: keys.text,
          access: access.text || undefined,
          source: choice.source,
          snapshot: choice.snapshot,
          purpose: want,
        },
      });
      setStageJob({ id: data.job_id, running: true });
    });
  }
  async function discard() {
    setDiscarding(true);
    setChanged(false);
    try {
      await dropPanelRestore();
      setStageJob({ id: "", running: false });
      await qc.invalidateQueries({ queryKey: preparedKey });
    } catch (err) {
      if (!isSudoCanceled(err)) stage.setMessage(describeError(err));
    } finally {
      setDiscarding(false);
    }
  }
  if (applied)
    return (
      <PanelRestoreWaiting
        applied={applied}
        onBack={() => {
          clearPanelRestore();
          setApplied(null);
          void qc.invalidateQueries({ queryKey: preparedKey });
        }}
      />
    );
  if (!asked || (prepared.isError && isSudoCanceled(prepared.error)))
    return (
      <Alert>
        <KeyRound />
        <AlertDescription>{t("backups.panelRestore.sudo")}</AlertDescription>
        <AlertAction>
          <Button
            variant="outline"
            onClick={() => {
              if (asked) void prepared.refetch();
              else setAsked(true);
            }}
          >
            {t("backups.panelRestore.sudoConfirm")}
          </Button>
        </AlertAction>
      </Alert>
    );
  if (prepared.isPending)
    return (
      <ListCard>
        <SkeletonRows className="gap-3 p-4" />
      </ListCard>
    );
  if (prepared.isError) return <ErrorAlert>{describeError(prepared.error)}</ErrorAlert>;
  if (own && !(prepared.data && sameStage(prepared.data, own) && !staging))
    return (
      <OwnSnapshot
        own={own}
        prepared={prepared.data ?? null}
        job={stageJob}
        busy={stage.busy}
        message={stage.message}
        onPrepare={() =>
          void stage.run(async () => {
            setChanged(false);
            setStageJob({ id: "", running: false });
            const { data } = await stageSetPanelRestore({
              path: { id: own.set },
              body: { storage: own.storage, snapshot: own.snapshot, at: own.at },
            });
            setStageJob({ id: data.job_id, running: true });
          })
        }
        onFinished={(ok) => {
          setStageJob((j) => ({ ...j, running: false }));
          if (ok) void qc.invalidateQueries({ queryKey: preparedKey });
        }}
        onKeys={() =>
          router.patch({ set: undefined, storage: undefined, snapshot: undefined, at: undefined })
        }
      />
    );
  if (prepared.data)
    return (
      <div className="flex flex-col gap-6">
        {stage.message && <ErrorAlert>{stage.message}</ErrorAlert>}
        {changed && (
          <Alert variant="warning">
            <TriangleAlert />
            <AlertDescription>{t("backups.panelRestore.report.changed")}</AlertDescription>
          </Alert>
        )}
        {prepared.data.purpose === "import" ? (
          <MigrateView
            key={prepared.data.stage}
            report={prepared.data}
            keys={keys}
            access={access}
            onKeys={setKeys}
            onAccess={setAccess}
            discarding={discarding}
            onDiscard={() => void discard()}
            onStageChanged={() => {
              setChanged(true);
              void qc.invalidateQueries({ queryKey: preparedKey });
            }}
          />
        ) : (
          <PanelRestoreReportView
            key={prepared.data.stage}
            report={prepared.data}
            discarding={discarding}
            onDiscard={() => void discard()}
            onApplied={(a) => {
              setChanged(false);
              setApplied(a);
            }}
            onStageChanged={() => setChanged(true)}
          />
        )}
      </div>
    );
  return (
    <div className="flex flex-col gap-6">
      <RestoreOffers
        disabled={find.busy || stage.busy || staging}
        busy={find.busy ? keys.text : ""}
        onUse={(v) => {
          setSources(null);
          setChoice(null);
          setKeys(v);
          void inspect(v.text);
        }}
      />
      <FormSection
        title={t("backups.panelRestore.keys.title")}
        description={t("backups.panelRestore.keys.hint")}
      >
        <form
          id="panel-restore-keys"
          onSubmit={(e) => {
            e.preventDefault();
            void inspect();
          }}
        >
          <FieldGroup>
            <PanelRestoreText
              id="pr-keys"
              label={t("backups.panelRestore.keys.keys")}
              hint={t("backups.panelRestore.keys.keysHint")}
              value={keys}
              error={find.errors.keys}
              disabled={staging}
              onChange={setKeys}
            />
            <PanelRestoreText
              id="pr-access"
              label={t("backups.panelRestore.keys.access")}
              hint={t("backups.panelRestore.keys.accessHint")}
              value={access}
              error={find.errors.access}
              disabled={staging}
              onChange={setAccess}
            />
            {find.message && <ErrorAlert>{find.message}</ErrorAlert>}
            <div className="flex justify-end">
              <Button
                type="submit"
                variant={sources ? "outline" : "default"}
                disabled={!keys.text.trim() || find.busy || staging}
              >
                {find.busy && <Spinner />}
                {t("backups.panelRestore.keys.find")}
              </Button>
            </div>
          </FieldGroup>
        </form>
      </FormSection>
      {sources && (
        <FormSection
          title={t("backups.panelRestore.sources.title")}
          description={t("backups.panelRestore.sources.hint")}
        >
          {sources.length ? (
            <PanelRestoreSources
              sources={sources}
              choice={choice}
              disabled={staging || stage.busy}
              onChoose={setChoice}
            />
          ) : (
            <p className="text-muted-foreground text-sm">
              {t("backups.panelRestore.sources.empty")}
            </p>
          )}
          {stage.message && <ErrorAlert>{stage.message}</ErrorAlert>}
          {stageJob.id && (
            <JobLog
              jobId={stageJob.id}
              maxHeight="30vh"
              onFinished={(s) => {
                setStageJob((j) => ({ ...j, running: false }));
                if (s === "succeeded") void qc.invalidateQueries({ queryKey: preparedKey });
              }}
            />
          )}
          {chosen && !chosen.panel ? (
            <p className="text-muted-foreground text-sm">
              {t("backups.panelRestore.sources.dataOnly")}
            </p>
          ) : null}
          <div className="flex flex-wrap justify-end gap-3">
            <Button
              variant="outline"
              disabled={!chosen || find.busy || staging}
              onClick={() => setData((d) => ({ open: true, round: d.round + 1 }))}
            >
              {t("backups.panelRestore.sources.data")}
            </Button>
            <Button
              variant="outline"
              disabled={!chosen?.panel || find.busy || stage.busy || staging}
              onClick={() => void prepare("import")}
            >
              {(stage.busy || staging) && purpose && <Spinner />}
              {t("backups.panelRestore.sources.move")}
            </Button>
            <Button
              disabled={!chosen?.panel || find.busy || stage.busy || staging}
              onClick={() => void prepare()}
            >
              {(stage.busy || staging) && !purpose && <Spinner />}
              {t("backups.panelRestore.sources.prepare")}
            </Button>
          </div>
        </FormSection>
      )}
      <Sheet open={data.open} onOpenChange={(open) => setData((d) => ({ ...d, open }))}>
        <SheetContent size="md">
          {source && chosen ? (
            <RestoreView
              key={data.round}
              foreign={{
                keys: keys.text,
                access: access.text,
                source: source.id,
                set: source.set,
                snapshots: newestSnapshots(source),
              }}
              snapshot={chosen.id}
              onClose={() => setData((d) => ({ ...d, open: false }))}
            />
          ) : null}
        </SheetContent>
      </Sheet>
    </div>
  );
}

function OwnSnapshot({
  own,
  prepared,
  job,
  busy,
  message,
  onPrepare,
  onFinished,
  onKeys,
}: {
  own: Own;
  prepared: PanelRestoreReport | null;
  job: { id: string; running: boolean };
  busy: boolean;
  message: string;
  onPrepare: () => void;
  onFinished: (ok: boolean) => void;
  onKeys: () => void;
}) {
  const { t } = useTranslation();
  const sets = useQuery(queries.backups());
  const snaps = useQuery({
    queryKey: ["backup-snapshots", own.set, own.storage, own.at],
    queryFn: async () =>
      (
        await listBackupSnapshots({
          path: { id: own.set },
          query: { storage: own.storage, at: own.at },
        })
      ).data.items,
    staleTime: 30_000,
  });
  const set = sets.data?.sets.find((x) => x.id === own.set);
  const snap = snaps.data?.find((x) => x.id === own.snapshot);
  const gone = snaps.isSuccess && !snap;
  return (
    <FormSection
      title={t("backups.panelRestore.own.title")}
      description={t("backups.panelRestore.own.hint")}
    >
      <div className="flex flex-col gap-4">
        {snaps.isPending || sets.isPending ? (
          <SkeletonRows count={1} row="h-10" />
        ) : snaps.isError ? (
          <ErrorAlert>{describeError(snaps.error)}</ErrorAlert>
        ) : gone ? (
          <ErrorAlert>{t("backups.panelRestore.own.gone")}</ErrorAlert>
        ) : (
          <div className="flex flex-col gap-0.5">
            <span className="font-medium">{set?.name ?? own.set}</span>
            <span className="text-muted-foreground text-sm">
              {formatServerTime(snap?.time)} · <span className="font-mono">{snap?.short_id}</span>
            </span>
          </div>
        )}
        {prepared && !job.id ? (
          <Alert variant="warning">
            <TriangleAlert />
            <AlertDescription>
              {t(
                prepared.purpose === "import"
                  ? "backups.panelRestore.own.replacesMove"
                  : "backups.panelRestore.own.replaces",
                {
                  set: prepared.set,
                  snapshot: prepared.snapshot.slice(0, 8),
                },
              )}
            </AlertDescription>
          </Alert>
        ) : null}
        {message && <ErrorAlert>{message}</ErrorAlert>}
        {job.id && (
          <JobLog
            jobId={job.id}
            maxHeight="30vh"
            serverTime
            onFinished={(s) => onFinished(s === "succeeded")}
          />
        )}
        <div className="flex flex-wrap items-center justify-end gap-3">
          <TextButton className="mr-auto" onClick={onKeys}>
            {t("backups.panelRestore.own.keys")}
          </TextButton>
          <Button disabled={!snap || busy || job.running} onClick={onPrepare}>
            {(busy || job.running) && <Spinner />}
            {t("backups.panelRestore.sources.prepare")}
          </Button>
        </div>
      </div>
    </FormSection>
  );
}
