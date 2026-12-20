import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Check, Copy } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import CodeView from "@/components/CodeView";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import StatusDot from "@/components/StatusDot";
import { Button } from "@/components/ui/button";
import PublicUnreachable from "@/components/settings/PublicUnreachable";
import { usePublicOrigin } from "@/composables/publicOrigin";
import { queries } from "@/queries";
import { writeText } from "@/composables/feedback";

type Client = "code" | "codex" | "opencode" | "desktop" | "chatgpt" | "cursor" | "ssh" | "curl";
type Props = Record<string, never>;
export default function McpConnect(_props: Props) {
  const { t } = useTranslation();
  const tools = useQuery(queries.mcpTools());
  const settings = useQuery(queries.mcpSettings());
  const enabled = settings.data?.enabled ?? true;
  const items = (tools.data?.items ?? []).filter((x) => !settings.data?.read_only || x.read_only);
  const available = items.length;
  const compact = (settings.data?.profile ?? "compact") === "compact";
  const metaCount =
    2 + (["write", "destroy"] as const).filter((k) => items.some((x) => x.kind === k)).length;
  const [client, setClient] = useState<Client>("code");
  const [copied, setCopied] = useState("");
  const origin = usePublicOrigin();
  const url = `${origin}${tools.data?.path ?? "/mcp"}`;
  const api = `${origin}/api/v1`;
  const oauthUrl = tools.data?.oauth_path ? `${origin}${tools.data.oauth_path}` : "";
  const host = location.hostname;
  const endpoints = [
    {
      key: "mcp",
      label: t("apiPage.connect.mcp"),
      value: url,
    },
    {
      key: "oauth",
      label: t("apiPage.connect.oauth"),
      value: oauthUrl,
      hint: tools.data?.consent_origin
        ? t("apiPage.connect.oauthBrowser", {
            origin: tools.data.consent_origin,
          })
        : "",
    },
    {
      key: "rest",
      label: t("apiPage.connect.rest"),
      value: api,
    },
  ].filter((x) => x.value);
  const clients = (
    ["code", "codex", "opencode", "desktop", "chatgpt", "cursor", "ssh", "curl"] as Client[]
  ).map((v) => ({
    value: v,
    label: t(`apiPage.mcp.clients.${v}`),
  }));
  const snippet = (() => {
    switch (client) {
      case "code":
        return [
          `claude mcp add --transport http ingrest \\`,
          `  ${url}?profile=full \\`,
          `  --header "Authorization: Bearer $INGREST_TOKEN"`,
        ];
      case "codex":
        return [
          "# ~/.codex/config.toml",
          "[mcp_servers.ingrest]",
          `url = "${url}"`,
          'bearer_token_env_var = "INGREST_TOKEN"',
          "",
          "# OAuth sign-in instead of a token: codex mcp login ingrest",
          `# url = "${oauthUrl || url}"`,
        ];
      case "opencode":
        return [
          `opencode mcp add ingrest --url ${url} \\`,
          `  --header 'Authorization=Bearer {env:INGREST_TOKEN}'`,
          "",
          "# OAuth sign-in instead of a token: opencode mcp auth ingrest",
          `# opencode mcp add ingrest --url ${oauthUrl || url}`,
        ];
      case "chatgpt":
        return [`# ChatGPT: Settings → Connectors → Create (custom MCP, OAuth)`, oauthUrl || url];
      case "desktop":
        return [
          `# Claude Desktop, claude.ai: Settings → Connectors → Add custom connector`,
          oauthUrl,
          "",
          `# Claude Code with OAuth sign-in (/mcp → Authenticate)`,
          `claude mcp add --transport http ingrest \\`,
          `  ${oauthUrl}?profile=full`,
        ];
      case "cursor":
        return [
          "// .cursor/mcp.json",
          "{",
          '  "mcpServers": {',
          '    "ingrest": {',
          `      "url": "${url}",`,
          '      "headers": { "Authorization": "Bearer ${env:INGREST_TOKEN}" }',
          "    }",
          "  }",
          "}",
        ];
      case "ssh":
        return [`claude mcp add ingrest -- \\`, `  ssh root@${host} ingrest mcp --profile=full`];
      default:
        return [
          `curl ${api}/sites \\`,
          `  -H "Authorization: Bearer $INGREST_TOKEN" \\`,
          `  -H "Accept: application/json"`,
        ];
    }
  })();
  async function copy(key: string, text: string) {
    if (!(await writeText(text))) return;
    setCopied(key);
    setTimeout(() => setCopied((c) => (c === key ? "" : c)), 1500);
  }
  return (
    <ListCard title={t("apiPage.connect.title")} description={t("apiPage.connect.hint")}>
      {origin === null ? (
        <div className="p-4">
          <PublicUnreachable />
        </div>
      ) : (
        <div className="grid lg:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]">
          <div className="flex min-w-0 flex-col divide-y border-b lg:border-r lg:border-b-0">
            <div className="flex items-center gap-2.5 px-4 py-3.5">
              <StatusDot tone={enabled ? "ok" : "off"} />
              <span className="text-xs font-medium">
                {enabled ? t("apiPage.connect.on") : t("apiPage.connect.off")}
              </span>
              {enabled && tools.data ? (
                <span className="text-muted-foreground text-xs">
                  {"· "}
                  {compact
                    ? `${t("apiPage.mcp.toolCount", { count: metaCount })} · ${t("apiPage.mcp.operationCount", { count: available })}`
                    : t("apiPage.mcp.toolCount", { count: available })}
                </span>
              ) : null}
            </div>
            {endpoints.map((e) => (
              <div key={e.key} className="flex min-w-0 flex-col gap-0.5 px-4 py-2.5">
                <span className="text-muted-foreground text-xs">{e.label}</span>
                <div className="flex min-w-0 items-center gap-2">
                  <span title={e.value} className="min-w-0 flex-1 truncate font-mono text-xs">
                    {e.value}
                  </span>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={t("common.copy")}
                    onClick={() => {
                      void copy(e.key, e.value);
                    }}
                  >
                    {copied === e.key ? <Check /> : <Copy />}
                  </Button>
                </div>
                {"hint" in e && e.hint ? (
                  <span className="text-muted-foreground text-xs">{e.hint}</span>
                ) : null}
              </div>
            ))}
          </div>
          <div className="flex min-w-0 flex-col">
            <div className="scroll-fade-x scrollbar-thin overflow-x-auto border-b px-4 py-2.5">
              <SegmentedControl value={client} onValueChange={setClient} options={clients} />
            </div>
            <CodeView
              text={snippet.join("\n")}
              language={client === "cursor" ? "javascript" : client === "codex" ? "ini" : "bash"}
              lineNumbers={false}
              maxHeight="none"
              className="bg-muted/50 flex-1 rounded-none border-0"
            />
            <div className="text-muted-foreground border-t px-4 py-2.5 text-sm">
              {t(`apiPage.mcp.notes.${client}`)}
            </div>
          </div>
        </div>
      )}
    </ListCard>
  );
}
