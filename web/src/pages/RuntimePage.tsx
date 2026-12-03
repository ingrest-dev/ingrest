import { useTranslation } from "react-i18next";
import { currentLocale, tx } from "@/i18n";
import { ScanEye, Settings2, TriangleAlert } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import type { RuntimeStatus } from "@/api/gen";
import { formatBytes } from "@/components/containers/ctr";
import KpiStrip from "@/components/KpiStrip";
import FeatureOffCard from "@/components/FeatureOffCard";
import PageHeader from "@/components/PageHeader";
import FindingsTab from "@/components/runtime/FindingsTab";
import RulesTab from "@/components/runtime/RulesTab";
import RuntimePlanDialog from "@/components/runtime/RuntimePlanDialog";
import RuntimeSettingsSheet from "@/components/runtime/RuntimeSettingsSheet";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { formatDuration } from "@/composables/datetime";
import { usePlanToggle } from "@/composables/planToggle";
import { useRoute, useRouter } from "@/lib/nav";
import { queries } from "@/queries";

const tones = {
  running: "success",
  starting: "default",
  absent: "warning",
  stopped: "destructive",
  unhealthy: "destructive",
} as const;

type Props = Record<string, never>;
export default function RuntimePage(_props: Props) {
  const { t } = useTranslation();
  const status = useQuery(queries.runtime());
  const st = status.data;
  const { settingsOpen: settingsFlag, setSettingsOpen, plan, planDialog } = usePlanToggle();
  const settingsOpen = settingsFlag && !!st?.enabled;
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("runtime.title")}
        subtitle={t("runtime.subtitle")}
        tag={st?.enabled ? `Tetragon ${st.agent.version}` : undefined}
        tagHref={st?.enabled ? "https://tetragon.io" : undefined}
      >
        {st?.enabled ? (
          <Button variant="outline" onClick={() => setSettingsOpen(true)}>
            <Settings2 />
            {t("nav.settings")}
          </Button>
        ) : null}
      </PageHeader>
      {status.isPending ? (
        <div className="grid gap-6 xl:grid-cols-2">
          <Skeleton className="h-44" />
        </div>
      ) : st ? (
        st.enabled ? (
          <Enabled status={st} />
        ) : (
          <FeatureOffCard
            title={t("runtime.card.title")}
            icon={ScanEye}
            text={t("runtime.card.text")}
            more={st.prereq ? tx(`runtime.prereq.${st.prereq}`) : t("runtime.card.more")}
          >
            <Button variant="outline" disabled={!!st.prereq} onClick={() => plan(true)}>
              {t("runtime.turnOn")}
            </Button>
          </FeatureOffCard>
        )
      ) : null}
      <RuntimePlanDialog {...planDialog} />
      {st?.enabled ? (
        <RuntimeSettingsSheet
          status={st}
          open={settingsOpen}
          onOpenChange={setSettingsOpen}
          onTurnOff={() => plan(false)}
        />
      ) : null}
    </div>
  );
}

function Enabled({ status }: { status: RuntimeStatus }) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const settings = useQuery(queries.runtimeSettings());
  const a = status.agent;
  const bad = a.state === "stopped" || a.state === "unhealthy" || a.state === "absent";
  const tabs = ["findings", "rules"];
  const tab = tabs.includes(route.hash.slice(1)) ? route.hash.slice(1) : "findings";
  const n = (v: number) => new Intl.NumberFormat(currentLocale()).format(v);
  return (
    <>
      {bad ? (
        <ErrorAlert>
          {t("runtime.agentError", { error: a.error || tx(`runtime.state.${a.state}`) })}
        </ErrorAlert>
      ) : !status.stream.connected && status.stream.error ? (
        <Alert variant="warning">
          <TriangleAlert />
          <AlertDescription className="break-words">
            {t("runtime.streamError", { error: status.stream.error })}
          </AlertDescription>
        </Alert>
      ) : null}
      <KpiStrip
        items={[
          {
            label: t("runtime.kpi.agent"),
            value: tx(`runtime.state.${a.state}`),
            tone: tones[a.state],
            sub: a.started_at
              ? t("runtime.kpi.uptime", { at: formatDuration(a.started_at) })
              : undefined,
          },
          {
            label: t("runtime.kpi.critical"),
            value: n(status.day.critical),
            tone: status.day.critical ? "destructive" : "default",
            sub: t("runtime.kpi.day"),
          },
          {
            label: t("runtime.kpi.warning"),
            value: n(status.day.warning),
            tone: status.day.warning ? "warning" : "default",
            sub: t("runtime.kpi.day"),
          },
          {
            label: t("runtime.kpi.memory"),
            value: a.memory_bytes ? formatBytes(a.memory_bytes) : "—",
            sub: t("runtime.kpi.memoryOf", { limit: formatBytes(a.memory_limit) }),
          },
        ]}
      />
      <Tabs value={tab} onValueChange={(v) => void router.patch({}, `#${v}`)} className="gap-5">
        <TabsList variant="line">
          <TabsTrigger value="findings">{t("runtime.tabs.findings")}</TabsTrigger>
          <TabsTrigger value="rules">{t("runtime.tabs.rules")}</TabsTrigger>
        </TabsList>
        <TabsContent value="findings">
          <FindingsTab />
        </TabsContent>
        <TabsContent value="rules">
          {settings.data ? (
            <RulesTab settings={settings.data} customError={status.stream.custom_error} />
          ) : (
            <Skeleton className="h-60" />
          )}
        </TabsContent>
      </Tabs>
    </>
  );
}
