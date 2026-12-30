import { notifyError } from "@/composables/feedback";
import { startDownload } from "@/composables/download";
import { LinkButton } from "@/components/kit/link-button";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { BookOpen, FileJson, MonitorSmartphone, Plus, Settings2 } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { listTokenScopes, type TokenItem } from "@/api/gen";
import ApiCalls from "@/components/api/ApiCalls";
import ApiTokens from "@/components/api/ApiTokens";
import McpApprovals from "@/components/api/McpApprovals";
import McpConnect from "@/components/api/McpConnect";
import McpSettingsSheet from "@/components/api/McpSettingsSheet";
import McpTools from "@/components/api/McpTools";
import OAuthGrants from "@/components/api/OAuthGrants";
import PairAppSheet from "@/components/api/PairAppSheet";
import TokenSheet from "@/components/api/TokenSheet";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import { Button } from "@/components/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import { useNewQuery } from "@/composables/newQuery";
import { queries } from "@/queries";

type Tab = "tokens" | "oauth" | "approvals" | "calls" | "tools";
type Props = Record<string, never>;
export default function TokensPage(_props: Props) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const tokens = useQuery(queries.tokens());
  const grants = useQuery(queries.oauthGrants());
  const approvals = useQuery(queries.mcpApprovals());
  const tools = useQuery(queries.mcpTools());
  const scopes = useQuery({
    queryKey: ["token-scopes"],
    queryFn: async () => (await listTokenScopes()).data.scopes,
    staleTime: Infinity,
  });
  const [dialogOpen, setDialogOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [pairing, setPairing] = useState(false);
  const [editing, setEditing] = useState<TokenItem | null>(null);
  const allTabs: Tab[] = ["tokens", "oauth", "approvals", "calls", "tools"];
  const tab = (() => {
    const h = route.hash.slice(1) as Tab;
    return allTabs.includes(h) ? h : "tokens";
  })();
  const setTab = (v: string) => router.patch({}, `#${v}`);
  const pending = (approvals.data ?? []).filter(
    (x) => x.status === "pending" && new Date(x.expires_at) > new Date(),
  ).length;
  const tabs = [
    {
      value: "tokens" as Tab,
      count: tokens.data?.length,
    },
    {
      value: "oauth" as Tab,
      count: grants.data?.length,
    },
    {
      value: "approvals" as Tab,
      count: pending || undefined,
      warn: true,
    },
    {
      value: "calls" as Tab,
    },
    {
      value: "tools" as Tab,
      count: tools.data?.items.length,
    },
  ];
  function openDialog(tk: TokenItem | null) {
    setEditing(tk);
    setDialogOpen(true);
  }
  useNewQuery(() => openDialog(null));
  return (
    <>
      <PageHeader title={t("apiPage.title")} subtitle={t("apiPage.subtitle")}>
        <LinkButton variant="outline" to="/api-reference">
          <BookOpen />
          {t("nav.apiReference")}
        </LinkButton>
        <Button
          variant="outline"
          onClick={() =>
            void startDownload("/api/openapi.json", "ingrest-openapi.json").catch(notifyError)
          }
        >
          <FileJson />
          OpenAPI 3.1
        </Button>
        <Button
          variant="outline"
          onClick={() => {
            setSettingsOpen(true);
          }}
        >
          <Settings2 />
          {t("apiPage.mcp.settingsButton")}
        </Button>
        <Button variant="outline" onClick={() => setPairing(true)}>
          <MonitorSmartphone />
          {t("apiPage.pair.button")}
        </Button>
        {tab === "tokens" ? (
          <Button
            onClick={() => {
              openDialog(null);
            }}
          >
            <Plus />
            {t("apiPage.token.createTitle")}
          </Button>
        ) : null}
      </PageHeader>
      <McpConnect />
      <Tabs value={tab} onValueChange={setTab} className="gap-5">
        <TabsList variant="line">
          {tabs.map((x) => (
            <TabsTrigger key={x.value} value={x.value}>
              {t(`apiPage.tabs.${x.value}`)}{" "}
              {x.count !== undefined ? (
                <span
                  className={cn([
                    "text-xs tabular-nums",
                    x.warn ? "text-warning-fg" : "text-muted-foreground",
                  ])}
                >
                  {x.count}
                </span>
              ) : null}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="tokens">
          <ListCard>
            <ApiTokens onEdit={openDialog} />
          </ListCard>
        </TabsContent>
        <TabsContent value="oauth">
          <ListCard>
            <OAuthGrants />
          </ListCard>
        </TabsContent>
        <TabsContent value="approvals">
          <ListCard>
            <McpApprovals />
          </ListCard>
        </TabsContent>
        <TabsContent value="calls">
          <ListCard>
            <ApiCalls />
          </ListCard>
        </TabsContent>
        <TabsContent value="tools">
          <ListCard>
            <McpTools />
          </ListCard>
        </TabsContent>
      </Tabs>
      <TokenSheet
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        token={editing}
        scopes={scopes.data ?? []}
      />
      <PairAppSheet open={pairing} onOpenChange={setPairing} />
      <McpSettingsSheet open={settingsOpen} onOpenChange={setSettingsOpen} />
    </>
  );
}
