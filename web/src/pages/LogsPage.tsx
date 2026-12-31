import { startDownload } from "@/composables/download";
import EmptyRow from "@/components/EmptyRow";
import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { Toggle } from "@/components/kit/toggle";
import { RouterLink, useRoute, useRouter } from "@/lib/nav";
import { useImmer } from "use-immer";
import { useState, useEffect, useEffectEvent, useRef, Fragment } from "react";
import { produce, type Draft } from "immer";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { nextTick } from "@/lib/hooks";
import {
  Ban,
  Bookmark,
  RotateCw,
  Container,
  Database,
  Download,
  Globe,
  LayoutDashboard,
  List,
  Search,
  Server,
  ShieldHalf,
  X,
  type LucideIcon,
} from "lucide-react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import {
  searchLogs,
  type LogBucket,
  type LogEntry,
  type LogSourceCount,
  type SearchLogsData,
} from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import LogRotationSheet from "@/components/logs/LogRotationSheet";
import LogStorageSheet from "@/components/logs/LogStorageSheet";
import ShieldIpSheet from "@/components/shield/ShieldIpSheet";
import { Button } from "@/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { Spinner } from "@/components/kit/spinner";
import { formatDateTime, formatDay, formatTime } from "@/composables/datetime";
import { describeError, notifyError } from "@/composables/feedback";
import { queries } from "@/queries";
import { tx } from "@/i18n";
import { Chip } from "@/components/kit/chip";

type Source = LogEntry["source"];
type Level = LogEntry["level"];
type Range = "15m" | "1h" | "6h" | "24h" | "7d" | "30d" | "90d";
type LogState = {
  q: string;
  range: Range;
  sources: Source[];
  levels: Level[];
  from: string;
  to: string;
};
type Props = Record<string, never>;
export default function LogsPage(_props: Props) {
  const sources: {
    key: Source;
    icon: LucideIcon;
  }[] = [
    {
      key: "web",
      icon: Globe,
    },
    {
      key: "web_err",
      icon: Globe,
    },
    {
      key: "container",
      icon: Container,
    },
    {
      key: "system",
      icon: Server,
    },
    {
      key: "panel",
      icon: LayoutDashboard,
    },
    {
      key: "security",
      icon: ShieldHalf,
    },
  ];
  const levels: {
    key: Level;
    dot: string;
    text: string;
  }[] = [
    {
      key: "error",
      dot: "bg-destructive",
      text: "text-destructive",
    },
    {
      key: "warn",
      dot: "bg-warning",
      text: "text-warning-fg",
    },
    {
      key: "info",
      dot: "bg-input",
      text: "text-muted-foreground",
    },
    {
      key: "debug",
      dot: "bg-accent",
      text: "text-muted-foreground/70",
    },
  ];
  const presets = [
    {
      key: "5xx",
      q: "status:>=500",
    },
    {
      key: "slow",
      q: "request_time:>=1",
    },
    {
      key: "bans",
      q: "source:security action:ban",
    },
    {
      key: "ssh",
      q: "source:security who:sshd",
    },
    {
      key: "sshFail",
      q: "source:security who:sshd action:fail",
    },
  ];
  const sourceIcon = Object.fromEntries(sources.map((s) => [s.key, s.icon])) as Record<
    Source,
    LucideIcon
  >;
  const levelText = Object.fromEntries(levels.map((l) => [l.key, l.text])) as Record<Level, string>;
  const LIVE_MS = 2000;
  const MAX_LINES = 2000;
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const str = (v: unknown) => (typeof v === "string" ? v : "");
  const list = <T extends string>(v: unknown, allowed: readonly string[]) =>
    str(v)
      .split(",")
      .filter((x): x is T => allowed.includes(x));
  const ranges: Range[] = ["15m", "1h", "6h", "24h", "7d", "30d", "90d"];
  const longRanges: Range[] = ["30d", "90d"];
  const [state, setState] = useState<LogState>(() => ({
    q: str(route.query.q),
    range: (ranges.includes(route.query.range as Range) ? route.query.range : "1h") as Range,
    sources: list<Source>(
      route.query.sources,
      sources.map((s) => s.key),
    ),
    levels: list<Level>(
      route.query.levels,
      levels.map((l) => l.key),
    ),
    from: str(route.query.from),
    to: str(route.query.to),
  }));
  const stateRef = useRef(state);
  const [draft, setDraft] = useState(state.q);
  const custom = !!state.from;
  const [live, setLive] = useState(!custom);
  const [open, updateOpen] = useImmer(new Set<string>());
  function change(recipe: (d: Draft<LogState>) => void) {
    const s = produce(stateRef.current, recipe);
    if (s === stateRef.current) return;
    stateRef.current = s;
    setState(s);
    const query: Record<string, string> = {};
    if (s.q) query.q = s.q;
    if (s.range !== "1h") query.range = s.range;
    if (s.sources.length) query.sources = s.sources.join(",");
    if (s.levels.length) query.levels = s.levels.join(",");
    if (s.from) query.from = s.from;
    if (s.to) query.to = s.to;
    void router.replace({
      query,
    });
  }
  function paramsOf(s: LogState): NonNullable<SearchLogsData["query"]> {
    return {
      range: s.range,
      from: s.from || undefined,
      to: s.to || undefined,
      sources: s.sources.length ? s.sources : undefined,
      levels: s.levels.length ? s.levels : undefined,
      q: s.q || undefined,
    };
  }
  const params = () => paramsOf(state);
  const knownCounts = useRef<{
    key: string;
    sources: LogSourceCount[];
  } | null>(null);
  async function runSearch() {
    const key = JSON.stringify([state.q, state.range, state.levels, state.from, state.to]);
    const narrow = state.sources.length > 0 && knownCounts.current?.key === key;
    const { data } = await searchLogs({
      query: {
        ...params(),
        limit: 1000,
        only: narrow || undefined,
      },
    });
    if (!narrow || !knownCounts.current) {
      knownCounts.current = {
        key,
        sources: data.sources,
      };
      return data;
    }
    const known = Object.fromEntries(knownCounts.current.sources.map((s) => [s.source, s]));
    return {
      ...data,
      sources: data.sources.map((s) =>
        state.sources.includes(s.source) ? s : (known[s.source] ?? s),
      ),
    };
  }
  const search = useQuery({
    queryKey: [
      "logs",
      state.q,
      state.range,
      state.sources.join(),
      state.levels.join(),
      state.from,
      state.to,
    ],
    queryFn: runSearch,
    placeholderData: keepPreviousData,
    refetchOnWindowFocus: false,
    staleTime: 0,
  });
  const [lines, setLines] = useState<LogEntry[]>([]);
  const [hist, setHist] = useState<LogBucket[]>([]);
  const [matched, setMatched] = useState(0);
  const [scrollReq, setScrollReq] = useState({ n: 0, force: false });
  const [seenData, setSeenData] = useState<typeof search.data | null>(null);
  if (search.data !== seenData) {
    const d = search.data;
    setSeenData(d);
    if (d) {
      setLines(d.lines);
      setHist(d.histogram);
      setMatched(d.matched);
      updateOpen((o) => {
        o.clear();
      });
      setScrollReq((r) => ({ n: r.n + 1, force: true }));
    }
  }
  const listEl = useRef<HTMLDivElement | null>(null);
  const [atBottom, setAtBottom] = useState(true);
  function onScroll() {
    const e = listEl.current;
    if (e) setAtBottom(e.scrollHeight - e.scrollTop - e.clientHeight < 32);
  }
  function scrollToEnd(force = false) {
    setScrollReq((r) => ({ n: r.n + 1, force }));
  }
  const doScroll = useEffectEvent((force: boolean) => {
    const e = listEl.current;
    if (e && (force || atBottom)) e.scrollTop = e.scrollHeight;
  });
  useEffect(() => {
    if (scrollReq.n) doScroll(scrollReq.force);
  }, [scrollReq]);
  const [pollFailed, setPollFailed] = useState(false);
  const poll = useEffectEvent(async () => {
    if (!live || custom || !search.data) return;
    const seen = new Set(lines.map((l) => l.id));
    try {
      const last = lines.at(-1)?.t ?? search.data.to;
      const filter = JSON.stringify(params());
      const { data } = await searchLogs({
        query: {
          ...params(),
          after: last,
          limit: 1000,
        },
      });
      setPollFailed(false);
      if (filter !== JSON.stringify(paramsOf(stateRef.current))) return;
      const fresh = data.lines.filter((l) => !seen.has(l.id));
      if (fresh.length) {
        setLines((prev) => [...prev, ...fresh].slice(-MAX_LINES));
        setMatched((m) => m + fresh.length);
        setHist((h) => {
          const b = h.at(-1);
          if (!b) return h;
          const n = { ...b };
          for (const l of fresh) {
            if (l.level === "error") n.error++;
            else if (l.level === "warn") n.warn++;
            else n.info++;
          }
          return [...h.slice(0, -1), n];
        });
        scrollToEnd();
      }
    } catch {
      setPollFailed(true);
    }
  });
  useEffect(() => {
    const loop: { stopped: boolean; timer?: ReturnType<typeof setTimeout> } = { stopped: false };
    const tick = async () => {
      await poll();
      if (!loop.stopped) loop.timer = setTimeout(() => void tick(), LIVE_MS);
    };
    loop.timer = setTimeout(() => void tick(), LIVE_MS);
    return () => {
      loop.stopped = true;
      clearTimeout(loop.timer);
    };
  }, []);
  function apply(q = draft) {
    change((d) => {
      d.q = q.trim();
    });
  }
  function setQuery(q: string) {
    setDraft(q);
    apply(q);
  }
  function toggle<T>(arr: T[], v: T) {
    const i = arr.indexOf(v);
    if (i >= 0) arr.splice(i, 1);
    else arr.push(v);
  }
  function setRange(r: Range) {
    change((d) => {
      d.range = r;
      d.from = "";
      d.to = "";
    });
    setLive(true);
  }
  function toggleLive() {
    if (custom) {
      setRange(state.range);
      return;
    }
    const next = !live;
    setLive(next);
    if (next) scrollToEnd(true);
  }
  function toggleLine(l: LogEntry) {
    if (open.has(l.id))
      updateOpen((d) => {
        d.delete(l.id);
      });
    else {
      updateOpen((d) => {
        d.add(l.id);
      });
      setLive(false);
      void nextTick().then(() =>
        listEl.current?.querySelector(`[data-id="${l.id}"]`)?.scrollIntoView({
          block: "nearest",
        }),
      );
    }
  }
  function filterField(k: string, v: string) {
    const val = /\s/.test(v) ? `"${v}"` : v;
    setQuery(`${state.q ? state.q + " " : ""}${k}:=${val}`);
  }
  function context(l: LogEntry) {
    const at = new Date(l.t).getTime();
    change((d) => {
      d.from = new Date(at - 5 * 60_000).toISOString();
      d.to = new Date(at + 5 * 60_000).toISOString();
      d.sources = [l.source];
      d.levels = [];
      d.q = "";
    });
    setDraft("");
    setLive(false);
  }
  const [shieldIp, setShieldIp] = useState<string | null>(null);
  const [shieldOpen, setShieldOpen] = useState(false);
  const shield = useQuery({
    ...queries.shield(),
    enabled: shieldOpen,
  });
  function banIp(ip: string) {
    setShieldIp(ip);
    setShieldOpen(true);
  }
  const lineIp = (l: LogEntry) => l.fields?.ip ?? l.fields?.remote_addr ?? l.fields?.client;
  const counts = Object.fromEntries((search.data?.sources ?? []).map((s) => [s.source, s]));
  const sourceNotes = (search.data?.sources ?? []).filter((s) => s.error || s.truncated);
  const histMax = Math.max(1, ...hist.map((b) => b.error + b.warn + b.info));
  const spanMs = (() => {
    const d = search.data;
    return d ? new Date(d.to).getTime() - new Date(d.from).getTime() : 0;
  })();
  const wide = spanMs > 86_400_000;
  function clock(iso: string) {
    const time = formatTime(iso, {
      millis: true,
    });
    return wide
      ? `${formatDay(iso, {
          year: false,
        })} ${time}`
      : time;
  }
  function edge(iso?: string) {
    if (!iso) return "";
    return spanMs > 86_400_000
      ? formatDateTime(iso, {
          year: false,
          seconds: false,
        })
      : formatTime(iso);
  }
  const downloadUrl = (() => {
    const p = new URLSearchParams();
    for (const [k, v] of Object.entries(params())) {
      if (v === undefined) continue;
      p.set(k, Array.isArray(v) ? v.join(",") : String(v));
    }
    return `/api/v1/logs/download?${p}`;
  })();
  const [storageOpen, setStorageOpen] = useState(false);
  const [rotationOpen, setRotationOpen] = useState(false);
  const storage = useQuery(queries.logStorage());
  const remote = !!storage.data && storage.data.mode !== "off";
  const backend = search.data?.backend ?? "local";
  const rangeOptions = ranges
    .filter((r) => remote || r === state.range || !longRanges.includes(r))
    .map((r) => ({
      value: r,
      label: t(`logs.ranges.${r}`),
    }));
  const rangeModel = state.range;
  const setRangeModel = (r: Range) => setRange(r);
  return (
    <>
      <div className="bg-background flex min-h-0 flex-1 flex-col">
        <div className="flex flex-col gap-3 border-b px-4 pt-4 pb-3 md:px-6">
          <div className="flex flex-wrap items-center gap-2">
            <form
              onSubmit={(e) => {
                e.preventDefault();
                apply();
              }}
              className="min-w-0 flex-[1_1_360px]"
            >
              <InputGroup>
                <InputGroupAddon>
                  <Search />
                </InputGroupAddon>
                <InputGroupInput
                  value={draft}
                  onChange={(e) => setDraft(e.target.value)}
                  placeholder={t("logs.placeholder")}
                  spellCheck="false"
                  autoComplete="off"
                  onBlur={() => apply()}
                  className="font-mono text-xs"
                />
                {draft ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      size="icon-xs"
                      aria-label={t("logs.clear")}
                      onClick={() => {
                        setQuery("");
                      }}
                    >
                      <X />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
              </InputGroup>
            </form>
            <SegmentedControl
              value={rangeModel}
              onValueChange={setRangeModel}
              options={rangeOptions}
            />
            {custom ? (
              <Button variant="outline" onClick={toggleLive}>
                <span className="bg-input size-1.5 rounded-full" />
                {t("logs.backToLive")}
              </Button>
            ) : (
              <Toggle variant="outline" pressed={live} onPressedChange={toggleLive}>
                <span
                  className={cn([
                    "size-1.5 rounded-full",
                    live && !pollFailed ? "bg-success" : "bg-input",
                  ])}
                />
                {t("logs.live")}
              </Toggle>
            )}
            <Button
              variant="outline"
              onClick={() => void startDownload(downloadUrl).catch(notifyError)}
            >
              <Download />
              {t("logs.download")}
            </Button>
            <Button
              variant="outline"
              onClick={() => {
                setStorageOpen(true);
              }}
            >
              <Database />
              {t("logs.storage.button")}
            </Button>
            <Button
              variant="outline"
              onClick={() => {
                setRotationOpen(true);
              }}
            >
              <RotateCw />
              {t("logs.rotation")}
            </Button>
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            {sources.map((s) => (
              <Chip
                selected={state.sources.includes(s.key)}
                key={s.key}
                title={counts[s.key]?.error || undefined}
                onClick={() => {
                  change((d) => {
                    toggle(d.sources, s.key);
                  });
                }}
              >
                <Dynamic is={s.icon} />
                {t(`logs.sources.${s.key}`)}{" "}
                <span
                  className={cn([
                    "tabular-nums opacity-60",
                    counts[s.key]?.error && "text-destructive opacity-100",
                  ])}
                >
                  {counts[s.key]?.error ? "!" : (counts[s.key]?.count ?? "")}
                </span>
              </Chip>
            ))}
            <div className="bg-border mx-1 h-4.5 w-px" />
            {levels.map((l) => (
              <Chip
                selected={state.levels.includes(l.key)}
                key={l.key}
                onClick={() => {
                  change((d) => {
                    toggle(d.levels, l.key);
                  });
                }}
              >
                <span className={cn(["size-1.5 rounded-full", l.dot])} />
                {t(`logs.levels.${l.key}`)}
              </Chip>
            ))}
            <div className="ml-auto flex flex-wrap gap-1.5">
              {presets.map((p) => (
                <Chip
                  key={p.key}
                  onClick={() => {
                    setQuery(p.q);
                  }}
                  className="text-foreground/80 border-dashed"
                >
                  <Bookmark />
                  {tx(`logs.presets.${p.key}`)}
                </Chip>
              ))}
            </div>
          </div>
          <div className="flex flex-col gap-1">
            <div className="flex h-12 items-end gap-0.5">
              {hist.map((b) => (
                <div
                  key={b.t}
                  title={t("logs.bucket", {
                    time: edge(b.t),
                    error: b.error,
                    warn: b.warn,
                    info: b.info,
                  })}
                  className="flex h-full flex-1 flex-col justify-end gap-px"
                >
                  <div
                    className="bg-destructive rounded-xs"
                    style={{ height: `${(b.error / histMax) * 100}%` }}
                  />
                  <div
                    className="bg-warning rounded-xs"
                    style={{ height: `${(b.warn / histMax) * 100}%` }}
                  />
                  <div
                    className="bg-input rounded-xs"
                    style={{ height: `${(b.info / histMax) * 100}%` }}
                  />
                </div>
              ))}
            </div>
            <div className="text-muted-foreground/70 flex justify-between text-xs">
              <span>{edge(search.data?.from)}</span>
              <span>{t("logs.events", { count: matched })}</span>
              <span>{custom ? edge(search.data?.to) : t("logs.now")}</span>
            </div>
          </div>
        </div>
        <div
          ref={listEl}
          tabIndex={0}
          onScroll={onScroll}
          className="min-h-0 flex-1 overflow-auto font-mono text-xs leading-relaxed"
        >
          {search.isPending ? (
            <div className="text-muted-foreground flex items-center justify-center gap-2 p-12 font-sans">
              <Spinner />
              {t("common.loading")}
            </div>
          ) : search.isError ? (
            <div className="text-destructive-fg p-12 text-center font-sans">
              {describeError(search.error)}
            </div>
          ) : (
            <>
              {lines.map((l) => (
                <div
                  key={l.id}
                  data-id={l.id}
                  className={cn([
                    "border-accent border-b",
                    open.has(l.id)
                      ? "bg-muted/50"
                      : l.level === "error"
                        ? "bg-destructive/[0.04]"
                        : "",
                  ])}
                >
                  <div
                    role="button"
                    tabIndex={0}
                    aria-expanded={open.has(l.id)}
                    onClick={() => {
                      toggleLine(l);
                    }}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") toggleLine(l);
                      else if (e.key === " ") {
                        e.preventDefault();
                        toggleLine(l);
                      }
                    }}
                    className={cn([
                      "hover:bg-muted/50 grid cursor-pointer items-baseline gap-3 px-4 py-1 md:px-6 focus-visible:ring-ring/50 outline-none focus-visible:ring-3 focus-visible:ring-inset",
                      wide
                        ? "grid-cols-[136px_120px_44px_minmax(0,1fr)]"
                        : "grid-cols-[96px_120px_44px_minmax(0,1fr)]",
                    ])}
                  >
                    <span className="text-muted-foreground tabular-nums">{clock(l.t)}</span>
                    <span className="text-foreground/80 flex items-center gap-1.5 truncate">
                      <Dynamic is={sourceIcon[l.source]} className="size-2.75 shrink-0" />
                      <span className="truncate">{l.who}</span>
                    </span>
                    <span className={cn(["font-medium", levelText[l.level]])}>
                      {t(`logs.short.${l.level}`)}
                    </span>
                    <span
                      className={cn([
                        "break-all",
                        open.has(l.id) ? "whitespace-pre-wrap" : "truncate",
                      ])}
                    >
                      {l.msg}
                    </span>
                  </div>
                  {open.has(l.id) ? (
                    <div
                      className={cn([
                        "flex flex-col gap-2 px-4 pt-1.5 pb-3 md:pr-6",
                        wide ? "md:pl-[300px]" : "md:pl-[260px]",
                      ])}
                    >
                      <div className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-0.5">
                        {[["source", l.source], ...Object.entries(l.fields ?? {})].map(([k, v]) => (
                          <Fragment key={k}>
                            <TextButton
                              title={t("logs.filterBy")}
                              onClick={() => {
                                filterField(k, v);
                              }}
                              className="text-info justify-start"
                            >
                              {k}
                            </TextButton>
                            <span className="text-foreground/90 [overflow-wrap:anywhere]">{v}</span>
                          </Fragment>
                        ))}
                      </div>
                      <div className="flex flex-wrap gap-1.5 font-sans">
                        {l.fields?.container ? (
                          <Button
                            variant="outline"
                            size="xs"
                            render={
                              <RouterLink
                                to={{
                                  path: "/containers",
                                  query: {
                                    c: l.fields.container,
                                    tab: "logs",
                                  },
                                }}
                              />
                            }
                            nativeButton={false}
                          >
                            <Container />
                            {t("logs.actions.container")}
                          </Button>
                        ) : null}
                        {lineIp(l) ? (
                          <Button
                            variant="outline"
                            size="xs"
                            onClick={() => {
                              banIp(lineIp(l)!);
                            }}
                          >
                            <Ban />
                            {t("logs.actions.ip")}
                          </Button>
                        ) : null}
                        <Button
                          variant="outline"
                          size="xs"
                          onClick={() => {
                            context(l);
                          }}
                        >
                          <List />
                          {t("logs.actions.context")}
                        </Button>
                      </div>
                    </div>
                  ) : null}
                </div>
              ))}
              {!lines.length ? (
                <EmptyRow className="py-12 font-sans">{t("logs.empty")}</EmptyRow>
              ) : null}
            </>
          )}
        </div>
        <div className="text-muted-foreground flex flex-wrap gap-x-4 gap-y-1 border-t px-4 py-2 text-xs md:px-6">
          <span>
            {t("logs.shown", { n: lines.length, total: matched })}
            {" · "}
            {custom ? t("logs.window") : live ? t("logs.liveHint") : t("logs.paused")}
          </span>
          {live && !custom && pollFailed ? (
            <span className="text-destructive-fg">{t("logs.disconnected")}</span>
          ) : null}
          {sourceNotes.map((s) => (
            <span
              key={s.source}
              className={cn(s.error ? "text-destructive-fg" : "text-warning-fg")}
            >
              {t(`logs.sources.${s.source}`)}
              {": "}
              {s.error || t("logs.truncated")}
            </span>
          ))}
          {search.data?.backend_error ? (
            <span title={search.data.backend_error} className="text-warning-fg">
              {t("logs.backendFallback")}
            </span>
          ) : null}
          <span className="ml-auto">{t("logs.footer")}</span>
          <TextButton
            muted
            title={storage.data?.endpoint}
            onClick={() => {
              setStorageOpen(true);
            }}
            className="gap-1.5"
          >
            <Database />
            <span
              className={cn([
                "size-1.5 rounded-full",
                backend === "victorialogs" ? "bg-success" : remote ? "bg-warning" : "bg-input",
              ])}
            />{" "}
            {backend === "victorialogs" ? "VictoriaLogs" : t("logs.backendLocal")}
          </TextButton>
        </div>
      </div>
      <LogStorageSheet open={storageOpen} onOpenChange={setStorageOpen} />
      <LogRotationSheet open={rotationOpen} onOpenChange={setRotationOpen} />
      <ShieldIpSheet
        open={shieldOpen}
        onOpenChange={setShieldOpen}
        ip={shieldIp}
        rules={shield.data?.rules ?? []}
      />
    </>
  );
}
