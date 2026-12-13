import EmptyRow from "@/components/EmptyRow";
import { Toggle } from "@/components/kit/toggle";
import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useEffect, useRef, useState } from "react";
import { cn } from "@/lib/utils";
import {
  CircleAlert,
  CirclePlay,
  PanelRight,
  Plus,
  ShieldAlert,
  ShieldCheck,
  SquareTerminal,
  Trash2,
  UserRoundPlus,
  UsersRound,
  X,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deleteTerminalRecording,
  getTerminalShells,
  listTerminalRecordings,
  type Recording,
  type TermUser,
  updateTerminalSettings,
} from "@/api/gen";
import HostTerminal, {
  type HostTerminalHandle,
  type HostTerminalStatus,
} from "@/components/terminal/HostTerminal";
import RecordingPlayer from "@/components/terminal/RecordingPlayer";
import TerminalUsersSheet from "@/components/terminal/TerminalUsersSheet";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/kit/dropdown-menu";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Skeleton } from "@/components/ui/skeleton";
import { formatRelative } from "@/composables/datetime";
import { describeError, notifyError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import ConfirmDialog from "@/components/ConfirmDialog";
import { Card } from "@/components/ui/card";
import { Spinner } from "@/components/kit/spinner";
import { Alert, AlertAction, AlertDescription } from "@/components/kit/alert";
import { TextButton } from "@/components/kit/text-button";
import { useCurrentNode } from "@/composables/node";
import { queries } from "@/queries";
import { RowButton } from "@/components/kit/row-button";

interface Tab {
  id: number;
  shell?: string;
  cwd?: string;
  user?: { id: string; name: string };
}
const idleStatus: HostTerminalStatus = {
  state: "gate",
  recording: "",
  cols: 0,
  rows: 0,
  sudoLeft: 0,
  sudoText: "",
};
export default function TerminalPage() {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const qc = useQueryClient();
  const node = useCurrentNode();
  const shells = useQuery({
    queryKey: ["terminal-shells"],
    queryFn: async () => (await getTerminalShells()).data,
    staleTime: 300_000,
  });
  const recordings = useQuery({
    queryKey: ["terminal-recordings"],
    queryFn: async () =>
      (
        await listTerminalRecordings({
          query: {
            limit: 50,
          },
        })
      ).data.items,
  });
  const termUsers = useQuery(queries.terminalUsers());
  const settings = useQuery(queries.terminalSettings());
  const rootAllowed = !!settings.data?.root_shell;
  const usersOpen = route.hash === "#users";
  const setUsersOpen = (v: boolean) => void router.patch({}, v ? "#users" : "");
  const hostname = node.data?.host.hostname || node.data?.name || "host";
  const user = shells.data?.user || "root";
  const maxTabs = 4;
  const seq = useRef(1);
  const [startCwd] = useState(() =>
    typeof route.query.cwd === "string" && route.query.cwd.startsWith("/")
      ? route.query.cwd
      : undefined,
  );
  const [tabState, setTabs] = useState<Tab[] | null>(null);
  const [active, setActive] = useState(1);
  const [status, setStatus] = useState<HostTerminalStatus>(idleStatus);
  const openUsers = (termUsers.data ?? []).filter((u) => u.state === "ok");
  function defaultTab(): Omit<Tab, "id"> | null {
    const first = openUsers[0];
    if (first) return { user: { id: first.id, name: first.name } };
    return rootAllowed ? {} : null;
  }
  if (tabState === null && termUsers.isSuccess && settings.isSuccess) {
    const d = defaultTab();
    setTabs(d ? [{ id: 1, cwd: startCwd, ...d }] : []);
  }
  const tabs = tabState ?? [];
  const hasCwd = route.query.cwd !== undefined;
  useEffect(() => {
    if (hasCwd) void router.patch({ cwd: undefined });
  }, [hasCwd, router]);
  const refs = useRef<Record<number, HostTerminalHandle | null>>({});
  function addTab(shell?: string, as?: TermUser) {
    if (tabs.length >= maxTabs) return;
    const id = ++seq.current;
    setTabs([...tabs, { id, shell, user: as ? { id: as.id, name: as.name } : undefined }]);
    setActive(id);
  }
  const [rootAsk, setRootAsk] = useState(false);
  const [rootBusy, setRootBusy] = useState(false);
  const [rootError, setRootError] = useState("");
  async function allowRoot() {
    setRootBusy(true);
    setRootError("");
    try {
      await withSudo(() => updateTerminalSettings({ body: { root_shell: true } }));
      await qc.invalidateQueries({ queryKey: queries.terminalSettings().queryKey });
      setRootAsk(false);
      const id = ++seq.current;
      setTabs([...tabs, { id, cwd: tabs.length ? undefined : startCwd }]);
      setActive(id);
    } catch (err) {
      if (!isSudoCanceled(err)) setRootError(describeError(err));
    } finally {
      setRootBusy(false);
    }
  }
  const choices = openUsers.length + (rootAllowed ? (shells.data?.shells.length ?? 1) : 0);
  function closeTab(id: number) {
    const i = tabs.findIndex((x) => x.id === id);
    if (i < 0) return;
    const next = tabs.filter((x) => x.id !== id);
    delete refs.current[id];
    const d = next.length ? null : defaultTab();
    if (d) next.push({ id: ++seq.current, ...d });
    setTabs(next);
    if (!next.length) setStatus(idleStatus);
    if (active === id && next.length) setActive(next[Math.max(0, i - 1)]!.id);
    void qc.invalidateQueries({
      queryKey: ["terminal-recordings"],
    });
  }
  function shellName(sh?: string) {
    return (sh || shells.data?.default || "").split("/").pop();
  }
  useEffect(() => {
    if (status.state !== "closed") return;
    const id = setTimeout(
      () =>
        void qc.invalidateQueries({
          queryKey: ["terminal-recordings"],
        }),
      500,
    );
    return () => clearTimeout(id);
  }, [status.state, qc]);
  const [panel, setPanel] = useState(true);
  const snippets = [
    {
      group: t("terminal.snippets.state"),
      items: [
        {
          label: t("terminal.snippets.load"),
          cmd: "uptime",
        },
        {
          label: t("terminal.snippets.memory"),
          cmd: "free -h",
        },
        {
          label: t("terminal.snippets.disks"),
          cmd: "df -h -x tmpfs -x overlay",
        },
        {
          label: t("terminal.snippets.updates"),
          cmd: "apt list --upgradable",
        },
      ],
    },
    {
      group: t("terminal.snippets.services"),
      items: [
        {
          label: t("terminal.snippets.panel"),
          cmd: "systemctl status ingrest --no-pager",
        },
        {
          label: t("terminal.snippets.panelLog"),
          cmd: "journalctl -u ingrest -n 50 --no-pager",
        },
        {
          label: t("terminal.snippets.containers"),
          cmd: 'docker ps --format "table {{.Names}}\\t{{.Status}}\\t{{.Ports}}"',
        },
      ],
    },
    {
      group: t("terminal.snippets.security"),
      items: [
        {
          label: t("terminal.snippets.nft"),
          cmd: "nft list ruleset | head -50",
        },
        {
          label: t("terminal.snippets.ssh"),
          cmd: "journalctl -u ssh -n 20 --no-pager",
        },
        {
          label: t("terminal.snippets.ports"),
          cmd: "ss -tlnp",
        },
      ],
    },
  ];
  function runSnippet(cmd: string) {
    refs.current[active]?.paste(cmd);
  }
  const [playing, setPlaying] = useState<Recording>();
  const [playerOpen, setPlayerOpen] = useState(false);
  function openRecording(r: Recording) {
    setPlaying(r);
    setPlayerOpen(true);
  }
  async function removeRecording(r: Recording) {
    try {
      await withSudo(() =>
        deleteTerminalRecording({
          path: {
            id: r.id,
          },
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["terminal-recordings"],
      });
    } catch (err) {
      notifyError(err);
    }
  }
  function duration(sec: number) {
    const s = Math.round(sec);
    return s >= 3600
      ? `${Math.floor(s / 3600)}:${String(Math.floor((s % 3600) / 60)).padStart(2, "0")}:${String(s % 60).padStart(2, "0")}`
      : `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
  }
  return (
    <>
      <div className="flex min-h-0 flex-1">
        <div className="flex min-w-0 flex-1 flex-col">
          <div className="flex h-11 shrink-0 items-center gap-1.5 border-b px-2">
            <div className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto py-1">
              {tabs.map((tab, i) => (
                <div
                  key={tab.id}
                  className={cn([
                    "flex h-7 shrink-0 items-center rounded-md pr-0.5 font-mono text-xs",
                    active === tab.id
                      ? "bg-muted text-foreground"
                      : "text-muted-foreground hover:bg-muted/50",
                  ])}
                >
                  <RowButton
                    aria-current={active === tab.id ? "true" : undefined}
                    onClick={() => {
                      setActive(tab.id);
                    }}
                    className="flex h-full items-center gap-1.5 rounded-md pr-1.5 pl-2.5"
                  >
                    <SquareTerminal className="size-3.5" />
                    <span>
                      {tab.user?.name ?? user}@{hostname}
                      {" · "}
                      {i + 1}
                    </span>
                    {tab.shell ? (
                      <span className="text-muted-foreground">{shellName(tab.shell)}</span>
                    ) : null}
                    {tab.cwd ? (
                      <span title={tab.cwd} className="text-muted-foreground max-w-40 truncate">
                        {tab.cwd}
                      </span>
                    ) : null}
                  </RowButton>
                  <Button
                    variant="ghost"
                    size="icon-xs"
                    aria-label={t("common.close")}
                    onClick={() => {
                      closeTab(tab.id);
                    }}
                  >
                    <X />
                  </Button>
                </div>
              ))}
              {choices > 1 ? (
                <DropdownMenu>
                  <DropdownMenuTrigger
                    render={
                      <Button
                        variant="ghost"
                        size="icon-xs"
                        disabled={tabs.length >= maxTabs}
                        aria-label={t("terminal.newTab")}
                      />
                    }
                  >
                    <Plus />
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="start">
                    {openUsers.length ? (
                      <DropdownMenuGroup>
                        <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">
                          {t("terminal.users.user")}
                        </DropdownMenuLabel>
                        {openUsers.map((u) => (
                          <DropdownMenuItem
                            key={u.id}
                            onClick={() => {
                              addTab(undefined, u);
                            }}
                            className="font-mono text-xs"
                          >
                            {u.name}
                          </DropdownMenuItem>
                        ))}
                      </DropdownMenuGroup>
                    ) : null}
                    {openUsers.length && rootAllowed ? <DropdownMenuSeparator /> : null}
                    {rootAllowed ? (
                      <DropdownMenuGroup>
                        <DropdownMenuLabel className="text-muted-foreground text-xs font-normal">
                          {t("terminal.rootShell", { user })}
                        </DropdownMenuLabel>
                        {(shells.data?.shells ?? []).map((sh) => (
                          <DropdownMenuItem
                            key={sh}
                            onClick={() => {
                              addTab(sh);
                            }}
                            className="font-mono text-xs"
                          >
                            {sh}
                          </DropdownMenuItem>
                        ))}
                      </DropdownMenuGroup>
                    ) : null}
                  </DropdownMenuContent>
                </DropdownMenu>
              ) : choices === 1 ? (
                <Button
                  variant="ghost"
                  size="icon-xs"
                  disabled={tabs.length >= maxTabs}
                  aria-label={t("terminal.newTab")}
                  onClick={() => {
                    addTab(undefined, openUsers[0]);
                  }}
                >
                  <Plus />
                </Button>
              ) : null}
            </div>
            {status.sudoLeft > 0 && status.sudoLeft < 3_600_000 ? (
              <span className="text-success flex items-center gap-1 text-xs">
                <ShieldCheck className="size-3.5" />
                {"sudo · "}
                {status.sudoText}
              </span>
            ) : null}
            {status.state === "live" && status.recording ? (
              <span className="text-muted-foreground flex items-center gap-1.5 text-xs">
                <span className="bg-destructive size-1.5 rounded-full" />
                {t("terminal.rec")}
              </span>
            ) : null}
            <Button
              variant="ghost"
              size="icon-xs"
              aria-label={t("terminal.users.title")}
              onClick={() => {
                setUsersOpen(true);
              }}
            >
              <UsersRound />
            </Button>
            <Toggle
              size="icon-xs"
              aria-label={t("terminal.snippets.title")}
              pressed={panel}
              onPressedChange={setPanel}
            >
              <PanelRight />
            </Toggle>
          </div>
          <div className="flex min-h-0 flex-1 flex-col">
            {tabState === null && (termUsers.isError || settings.isError) ? (
              <div className="flex flex-1 items-center justify-center p-6">
                <Alert variant="destructive" className="max-w-[480px]">
                  <CircleAlert />
                  <AlertDescription>
                    {describeError(termUsers.error ?? settings.error)}
                  </AlertDescription>
                  <AlertAction>
                    <Button
                      variant="outline"
                      onClick={() => {
                        void termUsers.refetch();
                        void settings.refetch();
                      }}
                    >
                      {t("app.retry")}
                    </Button>
                  </AlertAction>
                </Alert>
              </div>
            ) : tabState === null ? (
              <div className="flex flex-1 items-center justify-center">
                <Spinner className="text-muted-foreground" />
              </div>
            ) : !tabs.length ? (
              <div className="flex flex-1 items-center justify-center p-6">
                <Card
                  data-slot="terminal-empty"
                  className="w-full max-w-[420px] items-center gap-3 px-7 text-center"
                >
                  <span className="bg-muted flex size-11 items-center justify-center rounded-xl">
                    <UsersRound className="size-5" />
                  </span>
                  <span className="text-sm font-semibold">{t("terminal.empty.title")}</span>
                  <span className="text-muted-foreground text-sm text-pretty">
                    {t("terminal.empty.hint")}
                  </span>
                  <Button
                    onClick={() => {
                      setUsersOpen(true);
                    }}
                    className="mt-1"
                  >
                    <UserRoundPlus />
                    {termUsers.data?.length ? t("terminal.empty.manage") : t("terminal.users.add")}
                  </Button>
                  {!rootAllowed ? (
                    <TextButton
                      muted
                      onClick={() => {
                        setRootError("");
                        setRootAsk(true);
                      }}
                    >
                      {t("terminal.empty.root", { user })}
                    </TextButton>
                  ) : null}
                </Card>
              </div>
            ) : null}
            {tabs.map((tab) => (
              <HostTerminal
                key={tab.id}
                ref={(el) => {
                  refs.current[tab.id] = el;
                }}
                shell={tab.shell}
                cwd={tab.cwd}
                user={tab.user?.id}
                userName={tab.user?.name}
                host={hostname}
                active={active === tab.id}
                onState={setStatus}
                className={cn(!(active === tab.id) && "hidden")}
              />
            ))}
          </div>
          <div className="text-muted-foreground flex h-8 shrink-0 items-center gap-4 border-t bg-terminal px-4 font-mono text-xs dark:bg-terminal">
            <span>
              {(() => {
                const tab = tabs.find((x) => x.id === active);
                if (!tab) return null;
                return tab.user
                  ? (termUsers.data?.find((u) => u.id === tab.user?.id)?.shell ?? "")
                      .split("/")
                      .pop()
                  : shellName(tab.shell);
              })()}
            </span>
            {status.cols ? (
              <span>
                {status.cols}×{status.rows}
              </span>
            ) : null}
            <span>UTF-8</span>
            <span className="ml-auto hidden sm:inline">{t("terminal.hints")}</span>
          </div>
        </div>
        {panel ? (
          <aside className="hidden w-[280px] shrink-0 flex-col border-l lg:flex">
            <ScrollArea className="min-h-0 flex-1">
              <div className="flex flex-col gap-4 p-4">
                <span className="text-sm font-semibold">{t("terminal.snippets.title")}</span>
                {snippets.map((g) => (
                  <div key={g.group} className="flex flex-col gap-1">
                    <span className="text-muted-foreground mb-1 text-xs">{g.group}</span>
                    {g.items.map((s) => (
                      <RowButton
                        key={s.cmd}
                        disabled={status.state !== "live"}
                        title={t("terminal.snippets.paste")}
                        onClick={() => {
                          runSnippet(s.cmd);
                        }}
                        className="hover:bg-muted/60 -mx-2 flex flex-col gap-0.5 rounded-md px-2 py-1.5 text-left disabled:opacity-50"
                      >
                        <span className="text-xs">{s.label}</span>
                        <code className="text-muted-foreground truncate font-mono text-xs">
                          {s.cmd}
                        </code>
                      </RowButton>
                    ))}
                  </div>
                ))}
              </div>
            </ScrollArea>
            <div className="flex max-h-[40%] flex-col border-t">
              <span className="px-4 pt-3 pb-2 text-xs font-semibold">
                {t("terminal.recordings")}
              </span>
              <div className="min-h-0 overflow-auto px-2 pb-2">
                {recordings.isPending ? (
                  Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                    <Skeleton key={i} className="mx-2 mb-1.5 h-6" />
                  ))
                ) : !recordings.data?.length ? (
                  <EmptyRow className="py-4">{t("terminal.noRecordings")}</EmptyRow>
                ) : (
                  recordings.data.map((r) => (
                    <div
                      key={r.id}
                      className="group hover:bg-muted/60 flex items-center gap-2 rounded-md px-2 py-1"
                    >
                      <RowButton
                        onClick={() => {
                          openRecording(r);
                        }}
                        className="flex min-w-0 flex-1 items-center gap-2 text-left text-xs"
                      >
                        <CirclePlay className="text-muted-foreground size-3.5 shrink-0" />
                        <span className="truncate">{r.actor || "—"}</span>
                        {r.kind === "container" ? (
                          <span className="text-muted-foreground truncate font-mono text-xs">
                            {r.target}
                          </span>
                        ) : null}
                        <span className="text-muted-foreground ml-auto shrink-0 tabular-nums">
                          {duration(r.duration)}
                          {" · "}
                          {formatRelative(r.started_at)}
                        </span>
                      </RowButton>
                      <Button
                        variant="ghost"
                        size="icon-xs"
                        aria-label={t("common.delete")}
                        onClick={() => {
                          void removeRecording(r);
                        }}
                        className="-my-1 hidden group-focus-within:inline-flex group-hover:inline-flex"
                      >
                        <Trash2 />
                      </Button>
                    </div>
                  ))
                )}
              </div>
            </div>
          </aside>
        ) : null}
      </div>
      <RecordingPlayer open={playerOpen} onOpenChange={setPlayerOpen} recording={playing} />
      <ConfirmDialog
        open={rootAsk}
        onOpenChange={setRootAsk}
        title={t("terminal.empty.rootTitle")}
        message={t("terminal.empty.rootMessage", { user })}
        action={t("terminal.empty.rootAction")}
        icon={ShieldAlert}
        busy={rootBusy}
        error={rootError}
        onConfirm={() => void allowRoot()}
      />
      <TerminalUsersSheet
        open={usersOpen}
        rootShell={rootAllowed}
        onOpenChange={setUsersOpen}
        shells={shells.data?.login_shells ?? []}
        defaultShell={shells.data?.login_default ?? ""}
        panelUser={user}
        onOpenShell={(u) => {
          addTab(undefined, u);
        }}
      />
    </>
  );
}
