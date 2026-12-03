import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { cn } from "@/lib/utils";
import {
  CircleAlert,
  FileCode2,
  FileLock2,
  FileWarning,
  Gauge,
  HardDrive,
  History,
  LayoutDashboard,
  Network,
  Puzzle,
  RotateCw,
  Rocket,
  Trash2,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deployWebServer,
  getWebServerUsage,
  listJobs,
  reloadWebServer,
  removeWebServer,
} from "@/api/gen";
import ConfigHistory from "@/components/ConfigHistory";
import ListCard from "@/components/ListCard";
import ConfirmDialog from "@/components/ConfirmDialog";
import FormSection from "@/components/FormSection";
import KpiStrip from "@/components/KpiStrip";
import PageHeader from "@/components/PageHeader";
import SideTabs from "@/components/SideTabs";
import WebServerBuild from "@/components/webserver/WebServerBuild";
import WebServerCacheZones from "@/components/webserver/WebServerCacheZones";
import WebServerKernel from "@/components/webserver/WebServerKernel";
import WebServerHiddenFiles from "@/components/webserver/WebServerHiddenFiles";
import WebServerConf from "@/components/webserver/WebServerConf";
import WebServerFiles from "@/components/webserver/WebServerFiles";
import WebServerNetwork from "@/components/webserver/WebServerNetwork";
import WebServerPerformance from "@/components/webserver/WebServerPerformance";
import WebServerStubs from "@/components/webserver/WebServerStubs";
import WebServerTuningApply from "@/components/webserver/WebServerTuningApply";
import WebServerZones from "@/components/webserver/WebServerZones";
import { TuningProvider, useTuningState } from "@/components/webserver/tuning";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { TabsContent } from "@/components/kit/tabs";
import { formatDate, formatDuration, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { currentLocale } from "@/i18n";
import { queries } from "@/queries";

type Tab =
  | "general"
  | "performance"
  | "network"
  | "cache"
  | "files"
  | "modules"
  | "stubs"
  | "config"
  | "history";
type Props = Record<string, never>;
export default function WebServerPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  const status = useQuery({
    ...queries.webServer(),
    refetchInterval: 15_000,
  });
  const tuning = useTuningState();
  const usage = useQuery({
    queryKey: ["webserver", "usage"],
    queryFn: async () => (await getWebServerUsage()).data,
    refetchInterval: 15_000,
  });
  const deployJobs = useQuery({
    queryKey: ["jobs", "kind", "edge.deploy"],
    queryFn: async () =>
      (
        await listJobs({
          query: {
            kind: "edge.deploy",
            limit: 1,
          },
        })
      ).data.items,
  });
  const [busy, setBusy] = useState("");
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [removeError, setRemoveError] = useState("");
  const [jobId, setJobId] = useState<string>();
  const lastJobId = deployJobs.data?.[0]?.id;
  if (lastJobId && !jobId) setJobId(lastJobId);
  const tabs = [
    {
      value: "general" as Tab,
      label: t("webserver.tabs.general"),
      icon: LayoutDashboard,
    },
    {
      value: "performance" as Tab,
      label: t("webserver.tabs.performance"),
      icon: Gauge,
    },
    {
      value: "network" as Tab,
      label: t("webserver.tabs.network"),
      icon: Network,
    },
    {
      value: "cache" as Tab,
      label: t("webserver.tabs.cache"),
      icon: HardDrive,
    },
    {
      value: "files" as Tab,
      label: t("webserver.tabs.files"),
      icon: FileLock2,
    },
    {
      value: "modules" as Tab,
      label: t("webserver.tabs.modules"),
      icon: Puzzle,
    },
    {
      value: "stubs" as Tab,
      label: t("webserver.tabs.stubs"),
      icon: FileWarning,
    },
    {
      value: "config" as Tab,
      label: t("webserver.tabs.config"),
      icon: FileCode2,
    },
    {
      value: "history" as Tab,
      label: t("webserver.tabs.history"),
      icon: History,
    },
  ];
  const tab = (() => {
    const key = route.hash.slice(1) as Tab;
    return tabs.some((x) => x.value === key) ? key : "general";
  })();
  function setTab(v: string) {
    void router.replace({
      hash: `#${v}`,
    });
  }
  const s = status.data;
  const formatNumber = (n: number) => new Intl.NumberFormat(currentLocale()).format(n);
  const kpis = (() => {
    const d = s;
    if (!d) return [];
    const c = d.container;
    const conns = usage.data?.connections;
    const tu = tuning.saved;
    return [
      {
        label: t("webserver.version"),
        value: d.version ? `nginx ${d.version}` : "—",
        sub: d.runtime ? d.runtime[0]!.toUpperCase() + d.runtime.slice(1) : undefined,
      },
      {
        label: t("webserver.status"),
        value: !d.deployed
          ? t("webserver.notDeployed")
          : d.healthy
            ? t("webserver.healthy")
            : t("webserver.unhealthy"),
        sub: c ? [c.status, c.health].filter(Boolean).join(" · ") : undefined,
        tone: !d.deployed
          ? ("default" as const)
          : d.healthy
            ? ("success" as const)
            : ("destructive" as const),
      },
      {
        label: t("webserver.connections"),
        value: conns ? formatNumber(conns.active) : "—",
        sub: conns ? t("webserver.accepted", { n: formatNumber(conns.accepted) }) : undefined,
      },
      {
        label: t("webserver.workers"),
        value: tu ? `${tu.workers || "auto"} × ${formatNumber(tu.connections)}` : "—",
        sub: tu && !tu.workers ? t("webserver.workersAuto") : undefined,
      },
      {
        label: t("webserver.uptime"),
        value: formatDuration(c?.started),
        sub: d.load_time
          ? t("webserver.reloadedAgo", {
              when: formatRelative(d.load_time),
            })
          : undefined,
      },
    ];
  })();
  const containerRows = (() => {
    const d = s;
    if (!d) return [];
    const rows: {
      k: string;
      v: string;
      mono?: boolean;
    }[] = [
      {
        k: t("webserver.runtime"),
        v: d.runtime ?? "—",
      },
      {
        k: t("webserver.image"),
        v: d.image ?? "—",
        mono: true,
      },
      {
        k: t("webserver.desiredImage"),
        v: d.desired_image,
        mono: true,
      },
      {
        k: t("webserver.deployedAt"),
        v: d.deployed_at ? formatDate(d.deployed_at) : "—",
      },
      {
        k: t("webserver.loaded"),
        v: d.load_time ? formatDate(d.load_time) : "—",
      },
      {
        k: t("webserver.config"),
        v: d.config ?? "—",
        mono: true,
      },
    ];
    return rows;
  })();
  async function deploy() {
    setBusy("deploy");
    try {
      const { data } = await deployWebServer();
      setJobId(data.job_id);
      notifySuccess(t("webserver.deployStarted"));
      if (tab !== "modules") setTab("modules");
    } catch (e) {
      notifyError(e);
    } finally {
      setBusy("");
    }
  }
  async function reload() {
    setBusy("reload");
    try {
      await reloadWebServer();
      notifySuccess(t("webserver.reloaded"));
      await qc.invalidateQueries({
        queryKey: ["webserver"],
      });
    } catch (e) {
      notifyError(e);
    } finally {
      setBusy("");
    }
  }
  async function remove() {
    setBusy("remove");
    setRemoveError("");
    try {
      await withSudo(() => removeWebServer());
      notifySuccess(t("webserver.removed"));
      setConfirmRemove(false);
      await qc.invalidateQueries({
        queryKey: ["webserver"],
      });
    } catch (e) {
      setRemoveError(describeError(e));
    } finally {
      setBusy("");
    }
  }
  function onFinished() {
    void qc.invalidateQueries({
      queryKey: ["webserver"],
    });
    void qc.invalidateQueries({
      queryKey: ["jobs", "kind", "edge.deploy"],
    });
  }
  return (
    <TuningProvider value={tuning}>
      <PageHeader title={t("webserver.title")} subtitle={t("webserver.subtitle")}>
        {s?.deployed && (
          <Button variant="outline" disabled={!!busy} onClick={reload}>
            {busy === "reload" ? <Spinner swap /> : <RotateCw />}
            {t("webserver.reload")}
          </Button>
        )}
        {s && (
          <Button disabled={!!busy} onClick={deploy}>
            {busy === "deploy" ? <Spinner swap /> : <Rocket />}
            {!s.deployed
              ? t("webserver.deploy")
              : s.update_available
                ? t("webserver.redeploy")
                : t("webserver.redeployPlain")}
          </Button>
        )}
      </PageHeader>
      {status.isError && <ErrorAlert>{describeError(status.error)}</ErrorAlert>}
      {status.isPending ? (
        <Skeleton className="h-[78px] rounded-lg" />
      ) : (
        s && (
          <>
            {s.error && (
              <Alert variant="destructive">
                <CircleAlert />
                <AlertTitle>{t("webserver.problem")}</AlertTitle>
                <AlertDescription className="break-words">{s.error}</AlertDescription>
              </Alert>
            )}
            {!s.deployed ? (
              <Empty className="border">
                <EmptyHeader>
                  <EmptyMedia variant="icon">
                    <Rocket />
                  </EmptyMedia>
                  <EmptyTitle>{t("webserver.emptyTitle")}</EmptyTitle>
                  <EmptyDescription>{t("webserver.emptyHint")}</EmptyDescription>
                </EmptyHeader>
                <EmptyContent>
                  <Button disabled={!!busy} onClick={deploy}>
                    {busy === "deploy" ? <Spinner swap /> : <Rocket />}
                    {t("webserver.deploy")}
                  </Button>
                </EmptyContent>
              </Empty>
            ) : (
              <KpiStrip items={kpis} />
            )}
            <SideTabs value={tab} onValueChange={setTab} items={tabs}>
              <TabsContent value="general" className="flex flex-col gap-6">
                <div className="grid items-start gap-6 lg:grid-cols-2">
                  <ListCard
                    title={t("webserver.container")}
                    description={t("webserver.containerHint")}
                  >
                    <dl className="divide-y text-xs">
                      {containerRows.map((r) => (
                        <div
                          key={r.k}
                          className="grid grid-cols-[9rem_minmax(0,1fr)] gap-3 px-4 py-2.5"
                        >
                          <dt className="text-muted-foreground">{r.k}</dt>
                          <dd
                            className={cn(["break-all", r.mono && "font-mono text-xs leading-5"])}
                          >
                            {r.v}
                          </dd>
                        </div>
                      ))}
                    </dl>
                  </ListCard>
                  <WebServerZones />
                </div>
                {s.deployed && (
                  <FormSection
                    title={t("webserver.danger")}
                    description={t("webserver.removeHint")}
                    bodyClass="items-start"
                    className="border-destructive-border"
                  >
                    <Button
                      variant="outline"
                      onClick={() => {
                        setConfirmRemove(true);
                      }}
                    >
                      <Trash2 />
                      {t("webserver.remove")}
                    </Button>
                  </FormSection>
                )}
              </TabsContent>
              <TabsContent value="performance">
                <WebServerPerformance />
              </TabsContent>
              <TabsContent value="network">
                <WebServerNetwork />
              </TabsContent>
              <TabsContent value="cache">
                <WebServerCacheZones />
              </TabsContent>
              <TabsContent value="files" className="flex flex-col gap-6">
                <WebServerKernel />
                <WebServerHiddenFiles />
              </TabsContent>
              <TabsContent value="modules" className="flex flex-col gap-6">
                <WebServerBuild
                  status={s}
                  jobId={jobId}
                  deploying={busy === "deploy"}
                  onDeploy={deploy}
                  onFinished={onFinished}
                />
              </TabsContent>
              <TabsContent value="stubs">
                <WebServerStubs />
              </TabsContent>
              <TabsContent value="config" className="flex flex-col gap-6">
                <WebServerConf />
                <ListCard
                  title={t("webserver.conf.otherTitle")}
                  description={t("webserver.conf.otherHint")}
                >
                  <div className="p-4">
                    <WebServerFiles />
                  </div>
                </ListCard>
              </TabsContent>
              <TabsContent value="history">
                <ListCard>
                  <ConfigHistory pageSize={20} />
                </ListCard>
              </TabsContent>
            </SideTabs>
            <WebServerTuningApply />
          </>
        )
      )}
      <ConfirmDialog
        open={confirmRemove}
        onOpenChange={setConfirmRemove}
        title={t("webserver.removeTitle")}
        message={t("webserver.removeConfirm")}
        items={[
          {
            icon: CircleAlert,
            text: t("webserver.removeKeeps"),
          },
        ]}
        confirmText="nginx"
        action={t("webserver.remove")}
        busy={busy === "remove"}
        error={removeError}
        onConfirm={remove}
      />
    </TuningProvider>
  );
}
