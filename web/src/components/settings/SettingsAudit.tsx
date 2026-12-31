import { startDownload } from "@/composables/download";
import { useDebounced } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useState, Fragment } from "react";
import { Dynamic } from "@/lib/dynamic";
import { Download, ShieldCheck, ShieldX, UserRound } from "lucide-react";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { listAudit, verifyAudit, type AuditItem } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import CodeView from "@/components/CodeView";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/kit/dropdown-menu";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatDate } from "@/composables/datetime";
import { describeError, notifyError } from "@/composables/feedback";
import { tx } from "@/i18n";
import { auditSubject, shortTime, sourceIcons } from "./audit";
import { RowButton } from "@/components/kit/row-button";
import SearchInput from "@/components/SearchInput";

type Props = Record<string, never>;
export default function SettingsAudit(_props: Props) {
  const { t } = useTranslation();
  const pageSize = 50;
  const [q, setQ] = useState("");
  const query = useDebounced(q, 300);
  const [source, setSource] = useState("all");
  const sources = ["all", "ui", "token", "mcp", "cli"].map((v) => ({
    value: v,
    label: tx(`settings.audit.sources.${v}`),
  }));
  const audit = useInfiniteQuery({
    queryKey: ["audit", source, query.trim()],
    initialPageParam: "",
    queryFn: async ({ pageParam }) =>
      (
        await listAudit({
          query: {
            limit: pageSize,
            before: pageParam || undefined,
            source: source === "all" ? undefined : source,
            q: query.trim() || undefined,
          },
        })
      ).data.items,
    getNextPageParam: (last) => (last.length === pageSize ? last[last.length - 1]?.id : undefined),
  });
  const items = audit.data?.pages.flat() ?? [];
  const chain = useQuery({
    queryKey: ["audit", "verify"],
    queryFn: async () => (await verifyAudit()).data,
  });
  const chainHint = (() => {
    const c = chain.data;
    if (!c) return "";
    const main = c.ok
      ? t("settings.audit.chain.okHint", { n: c.checked })
      : t("settings.audit.chain.brokenHint", {
          id: c.broken_at ?? "",
          reason: tx(`settings.audit.chain.reasons.${c.reason}`),
        });
    return c.legacy ? `${main} ${t("settings.audit.chain.legacy", { n: c.legacy })}` : main;
  })();
  const [open, setOpen] = useState("");
  function details(e: AuditItem) {
    return Object.keys(e.details ?? {}).length ? JSON.stringify(e.details, null, 2) : "";
  }
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <SearchInput
          className="w-[260px] max-w-full"
          value={q}
          onValueChange={setQ}
          placeholder={t("settings.audit.search")}
          inputClassName="text-xs"
        />
        <SegmentedControl value={source} onValueChange={setSource} options={sources} />
        <DropdownMenu>
          <DropdownMenuTrigger render={<Button variant="outline" className="ml-auto" />}>
            <Download />
            {t("settings.audit.export")}
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {["jsonl", "csv"].map((f) => (
              <DropdownMenuItem
                key={f}
                onClick={() =>
                  void startDownload(`/api/v1/audit/export?format=${f}`).catch(notifyError)
                }
              >
                {f.toUpperCase()}
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      {chain.isPending ? (
        <div className="text-muted-foreground flex items-center gap-2 text-xs">
          <Spinner />
          {t("settings.audit.chain.checking")}
        </div>
      ) : chain.data ? (
        <Alert variant={chain.data.ok ? "default" : "destructive"}>
          {chain.data.ok ? <ShieldCheck /> : <ShieldX />}
          <AlertTitle>
            {t(chain.data.ok ? "settings.audit.chain.ok" : "settings.audit.chain.broken")}
          </AlertTitle>
          <AlertDescription>{chainHint}</AlertDescription>
        </Alert>
      ) : null}
      {audit.isPending ? (
        <Skeleton className="h-64 rounded-lg" />
      ) : audit.isError ? (
        <ErrorAlert>{describeError(audit.error)}</ErrorAlert>
      ) : (
        <div className="overflow-hidden rounded-lg border">
          {items.map((e) => (
            <Fragment key={e.id}>
              <RowButton
                aria-expanded={open === e.id}
                onClick={() => {
                  setOpen(open === e.id ? "" : e.id);
                }}
                className="border-accent hover:bg-muted/50 grid w-full cursor-pointer grid-cols-[90px_minmax(0,1fr)] items-center gap-x-3 gap-y-0.5 border-b px-4 py-2.5 text-left text-xs sm:grid-cols-[110px_110px_minmax(0,1fr)_110px]"
              >
                <span
                  title={formatDate(e.created_at)}
                  className="text-muted-foreground text-xs tabular-nums"
                >
                  {shortTime(e.created_at)}
                </span>
                <span className="flex min-w-0 items-center gap-1.5 text-xs font-medium">
                  <Dynamic
                    is={sourceIcons[e.source] ?? UserRound}
                    className="text-muted-foreground size-3.5 shrink-0"
                  />
                  <span className="truncate">{e.actor || e.source}</span>
                </span>
                <span className="col-span-2 truncate sm:col-span-1">
                  <span className="text-foreground/80 font-mono text-xs">{e.operation}</span>
                  {e.status >= 400 ? (
                    <span className="bg-destructive-bg text-destructive-fg ml-1.5 rounded px-1 font-mono text-xs">
                      {e.status}
                    </span>
                  ) : null}{" "}
                  {auditSubject(e)}
                </span>
                <span className="text-muted-foreground hidden text-right font-mono text-xs sm:block">
                  {e.ip}
                </span>
              </RowButton>
              {open === e.id ? (
                <div className="bg-muted/50 border-accent flex flex-col gap-2 border-b px-4 py-3 text-xs">
                  <div className="text-muted-foreground flex flex-wrap gap-x-4 gap-y-1">
                    <span>{formatDate(e.created_at)}</span>
                    <span>
                      {tx(`settings.audit.sources.${e.source}`, { defaultValue: e.source })}
                    </span>
                    <span>
                      {"HTTP "}
                      {e.status}
                    </span>
                    <span className="font-mono">{e.ip}</span>
                    {e.target ? <span className="font-mono">{e.target}</span> : null}
                  </div>
                  {details(e) ? (
                    <CodeView
                      text={details(e)}
                      language="json"
                      lineNumbers={false}
                      maxHeight="none"
                      className="bg-background"
                    />
                  ) : null}
                </div>
              ) : null}
            </Fragment>
          ))}
          {!items.length ? <EmptyRow>{t("settings.audit.empty")}</EmptyRow> : null}
        </div>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-muted-foreground text-sm">{t("settings.audit.note")}</span>
        {audit.hasNextPage ? (
          <Button
            variant="outline"
            disabled={audit.isFetchingNextPage}
            onClick={() => {
              void audit.fetchNextPage();
            }}
          >
            {audit.isFetchingNextPage ? <Spinner /> : null}
            {t("common.loadMore")}
          </Button>
        ) : null}
      </div>
    </div>
  );
}
