import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CircleAlert, RefreshCw, Settings2 } from "lucide-react";
import { checkUpdates } from "@/api/gen";
import { ApiError } from "@/api/http";
import KpiStrip from "@/components/KpiStrip";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import UpdateHistory from "@/components/updates/UpdateHistory";
import UpdateSettingsSheet, {
  SETTINGS_TABS,
  type UpdateSettingsTab,
} from "@/components/updates/UpdateSettingsSheet";
import UpdatesTable from "@/components/updates/UpdatesTable";
import { counts, pending } from "@/components/updates/updates";
import { useRoute, useRouter } from "@/lib/nav";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Spinner } from "@/components/kit/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { TextLink } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError } from "@/composables/feedback";
import { queries } from "@/queries";
import { tx } from "@/i18n";

type Tab = "available" | "history";
type Filter = "all" | "available" | "security";

type Props = Record<string, never>;
export default function UpdatesPage(_props: Props) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const qc = useQueryClient();
  const data = useQuery(queries.updates());
  const [starting, setStarting] = useState(false);
  const [filter, setFilter] = useState<Filter>("all");
  const tab = (() => {
    const key = route.hash.slice(1) as Tab;
    return ["available", "history"].includes(key) ? key : "available";
  })();
  const setTab = (v: string) => router.patch({}, `#${v}`);
  const settingsTab = SETTINGS_TABS.find((k) => k === route.query.settings);
  const setSettingsTab = (v: UpdateSettingsTab | undefined) => void router.patch({ settings: v });
  useEffect(() => {
    if (route.hash === "#policy") void router.replace({ query: { settings: "policy" }, hash: "" });
  }, [route.hash, router]);
  const items = data.data?.items ?? [];
  const n = counts(items);
  const shown = items.filter(
    (i) => filter === "all" || (filter === "available" ? pending(i) : pending(i) && i.security),
  );
  const checking = starting || !!data.data?.checking;
  const missing = data.error instanceof ApiError && data.error.status === 404;

  async function check() {
    setStarting(true);
    try {
      await checkUpdates();
      await qc.invalidateQueries({ queryKey: ["updates"] });
    } catch (err) {
      notifyError(err);
    } finally {
      setStarting(false);
    }
  }

  const checkedAt = data.data?.checked_at;
  return (
    <>
      <PageHeader title={t("updatesPage.title")} subtitle={t("updatesPage.subtitle")}>
        <Button variant="outline" disabled={missing} onClick={() => setSettingsTab("policy")}>
          <Settings2 />
          {t("updatesPage.settings.button")}
        </Button>
        <Button variant="outline" disabled={checking || missing} onClick={() => void check()}>
          {checking ? <Spinner swap /> : <RefreshCw />}
          {checking ? t("updatesPage.checking") : t("updatesPage.check")}
        </Button>
      </PageHeader>
      {missing ? (
        <Alert variant="warning">
          <CircleAlert />
          <AlertDescription>{t("updatesPage.oldNode")}</AlertDescription>
        </Alert>
      ) : data.isError ? (
        <ErrorAlert>{describeError(data.error)}</ErrorAlert>
      ) : null}
      <KpiStrip
        pending={data.isPending}
        items={[
          {
            label: t("updatesPage.kpi.available"),
            value: n.available,
            sub: n.available
              ? t("updatesPage.kpi.of", { count: items.length })
              : t("updatesPage.kpi.current"),
          },
          {
            label: t("updatesPage.kpi.security"),
            value: n.security,
            tone: n.security ? "warning" : "default",
          },
          {
            label: t("updatesPage.kpi.stuck"),
            value: n.stuck.length,
            tone: n.stuck.length ? "destructive" : "default",
          },
          {
            label: t("updatesPage.kpi.checked"),
            value: checkedAt ? formatRelative(checkedAt) : t("updatesPage.kpi.never"),
            sub: checkedAt ? formatDate(checkedAt) : undefined,
          },
        ]}
      />
      <Tabs value={tab} onValueChange={setTab} className="gap-5">
        <TabsList variant="line">
          <TabsTrigger value="available">
            {t("updatesPage.tabs.available")}
            {n.available ? (
              <span className="text-muted-foreground text-xs tabular-nums">{n.available}</span>
            ) : null}
          </TabsTrigger>
          <TabsTrigger value="history">{t("updatesPage.tabs.history")}</TabsTrigger>
        </TabsList>
        <TabsContent value="available" className="flex flex-col gap-4">
          {n.stuck.map((it) => (
            <Alert key={it.key} variant="destructive">
              <CircleAlert />
              <AlertTitle>
                {t("updatesPage.stuckTitle", {
                  name:
                    it.kind === "panel" || it.kind === "os" || it.kind === "docker"
                      ? tx(`updatesPage.names.${it.kind}`)
                      : it.name,
                  version: it.kind === "os" ? "" : (it.available ?? ""),
                })}
              </AlertTitle>
              <AlertDescription className="break-words">
                {it.stuck?.error || t("updatesPage.stuckGuard")}
                {it.stuck?.since ? ` · ${formatRelative(it.stuck.since)}` : ""}
                {it.stuck?.job_id ? (
                  <>
                    {" · "}
                    <TextLink to={`/jobs/${it.stuck.job_id}`}>{t("updatesPage.jobLog")}</TextLink>
                  </>
                ) : null}
              </AlertDescription>
            </Alert>
          ))}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <SegmentedControl
              value={filter}
              onValueChange={setFilter}
              options={[
                { value: "all" as const, label: t("updatesPage.filters.all"), count: items.length },
                {
                  value: "available" as const,
                  label: t("updatesPage.filters.available"),
                  count: n.available,
                },
                {
                  value: "security" as const,
                  label: t("updatesPage.filters.security"),
                  count: n.security,
                },
              ]}
            />
            <span className="text-muted-foreground text-sm">
              {t("updatesPage.own")} <TextLink to="/containers">{t("nav.containers")}</TextLink>
              {", "}
              <TextLink to="/deploy">{t("nav.deploy")}</TextLink>
            </span>
          </div>
          <ListCard>
            {data.isPending ? (
              <div className="flex flex-col gap-3 p-4">
                {Array.from({ length: 5 }, (_, i) => (
                  <Skeleton key={i} className="h-10" />
                ))}
              </div>
            ) : (
              <UpdatesTable items={shown} filtered={filter !== "all"} />
            )}
          </ListCard>
        </TabsContent>
        <TabsContent value="history">
          <UpdateHistory />
        </TabsContent>
      </Tabs>
      <UpdateSettingsSheet tab={settingsTab} onTabChange={setSettingsTab} />
    </>
  );
}
