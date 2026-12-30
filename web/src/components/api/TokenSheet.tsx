import { type ElementType, useState } from "react";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { Dynamic } from "@/lib/dynamic";
import {
  Activity,
  Archive,
  ArrowUpRight,
  Bell,
  BrickWall,
  Bug,
  CalendarClock,
  CircleArrowUp,
  ClipboardList,
  ChartPie,
  Check,
  Container,
  Copy,
  Cpu,
  Database,
  Earth,
  Eye,
  FileClock,
  Folder,
  GitBranch,
  Globe,
  KeyRound,
  LibraryBig,
  ListChecks,
  MonitorCog,
  Package,
  PanelsTopLeft,
  Radio,
  ScanEye,
  ScrollText,
  Server,
  Settings,
  ShieldCheck,
  ShieldHalf,
  Signpost,
  Sparkles,
  SquareTerminal,
  TriangleAlert,
  Waypoints,
} from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { createToken, updateToken, type TokenItem } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { notifySuccess, writeText } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import {
  areasOf,
  DESTRUCTIVE,
  DEVICE_BACKUPS,
  levelsFrom,
  rootAccess,
  scopesFrom,
  SUDO,
  type Level,
} from "./scopes";
import { tx } from "@/i18n";
import { Chip } from "@/components/kit/chip";
import SourcesFields from "@/components/api/SourcesFields";

const AREA_ICONS: Record<string, ElementType> = {
  ai: Sparkles,
  alerts: Bell,
  audit: FileClock,
  backups: Archive,
  certificates: ShieldCheck,
  containers: Container,
  cron: CalendarClock,
  deploy: GitBranch,
  disk: ChartPie,
  dns: Signpost,
  egress: ArrowUpRight,
  events: Radio,
  files: Folder,
  firewall: BrickWall,
  geoip: Earth,
  jobs: ListChecks,
  library: LibraryBig,
  logs: ScrollText,
  mesh: Waypoints,
  metrics: Activity,
  nodes: Server,
  panel: Settings,
  postgres: Database,
  processes: Cpu,
  runtime: ScanEye,
  registries: Package,
  report: ClipboardList,
  shield: ShieldHalf,
  sites: PanelsTopLeft,
  ssh: KeyRound,
  system: MonitorCog,
  terminal: SquareTerminal,
  updates: CircleArrowUp,
  vulns: Bug,
  webserver: Globe,
};

function expiresAt(days: number, keep?: string) {
  if (days < 0) return keep;
  return days > 0 ? new Date(Date.now() + days * 86_400_000).toISOString() : undefined;
}

type Props = {
  token: TokenItem | null;
  scopes: string[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function TokenSheet({ token, scopes, open = false, onOpenChange }: Props) {
  const { t, i18n } = useTranslation();
  const qc = useQueryClient();
  const label = (key: string) => tx(`apiPage.areas.${key}`, { defaultValue: key });
  const areas = areasOf(scopes).sort((a, b) =>
    label(a.key).localeCompare(label(b.key), i18n.language),
  );
  const [form, updateForm] = useImmer({
    name: "",
    levels: {} as Record<string, Level>,
    destructive: false,
    sudo: false,
    device: false,
    expires: 90,
    sources: [] as string[],
    blocked: [] as string[],
  });
  const { busy, errors, message, run, clear } = useSubmit();
  const [secret, setSecret] = useState("");
  const [copied, setCopied] = useState(false);
  function reset() {
    const tk = token;
    const initial = tk?.scopes ?? ["*:read"];
    updateForm((d) => {
      Object.assign(d, {
        name: tk?.name ?? "",
        levels: levelsFrom(initial, areas),
        destructive: initial.includes(DESTRUCTIVE),
        sudo: initial.includes(SUDO),
        device: initial.includes(DEVICE_BACKUPS),
        expires: tk ? -1 : 90,
        sources: tk?.sources ?? tk?.allowed_cidrs ?? [],
        blocked: tk?.blocked_sources ?? [],
      });
    });
    clear();
    setSecret("");
    setCopied(false);
  }
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open) reset();
  }
  if (open && areas.some((a) => !(a.key in form.levels)))
    updateForm((d) => {
      d.levels = levelsFrom(token?.scopes ?? ["*:read"], areas);
    });
  const expiries = [
    ...(token
      ? [
          {
            value: -1,
            label: t("apiPage.token.keep"),
          },
        ]
      : []),
    {
      value: 30,
      label: t("apiPage.token.days", { n: 30 }),
    },
    {
      value: 90,
      label: t("apiPage.token.days", { n: 90 }),
    },
    {
      value: 365,
      label: t("apiPage.token.year"),
    },
    {
      value: 0,
      label: t("apiPage.token.never"),
    },
  ];
  function levelOptions(write: boolean) {
    return [
      {
        value: "none" as Level,
        label: t("apiPage.token.none"),
      },
      {
        value: "read" as Level,
        label: t("apiPage.token.read"),
      },
      ...(write
        ? [
            {
              value: "write" as Level,
              label: t("apiPage.token.write"),
            },
          ]
        : []),
    ];
  }
  function preset(level: "read" | "write") {
    updateForm((d) => {
      d.levels = Object.fromEntries(
        areas.map((a) => [a.key, level === "write" && a.write ? "write" : "read"]),
      );
    });
  }
  const selected = scopesFrom(
    form.levels,
    areas,
    form.destructive,
    form.sudo,
    !!token?.app && form.device,
  );
  const valid = form.name.trim() && selected.some((s) => s !== DESTRUCTIVE && s !== SUDO);
  const wide = rootAccess(form.levels);
  async function save() {
    const body = {
      name: form.name.trim(),
      scopes: selected,
      sources: form.sources,
      blocked_sources: form.blocked,
      expires_at: expiresAt(form.expires, token?.expires_at),
    };
    await run(async () => {
      if (token) {
        const id = token.id;
        await withSudo(() =>
          updateToken({
            path: {
              id,
            },
            body,
          }),
        );
        notifySuccess(t("common.saved"));
        onOpenChange?.(false);
      } else {
        setSecret(
          (
            await withSudo(() =>
              createToken({
                body,
              }),
            )
          ).data.token,
        );
      }
      await qc.invalidateQueries({
        queryKey: ["tokens"],
      });
    });
  }
  async function copy() {
    if (await writeText(secret)) setCopied(true);
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>
            {secret
              ? t("apiPage.token.createdTitle")
              : token
                ? t("apiPage.token.editTitle")
                : t("apiPage.token.createTitle")}
          </SheetTitle>
          <SheetDescription>
            {secret ? t("apiPage.token.createdHint") : t("apiPage.token.hint")}
          </SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          {secret ? (
            <div className="flex flex-col gap-3">
              <div className="flex gap-1.5">
                <code className="bg-muted/50 min-h-10 min-w-0 flex-1 rounded-lg border px-3 py-2.5 font-mono text-xs [overflow-wrap:anywhere]">
                  {secret}
                </code>
                <Button
                  variant="outline"
                  size="icon-lg"
                  aria-label={t("common.copy")}
                  onClick={copy}
                  className="shrink-0"
                >
                  {copied ? <Check /> : <Copy />}
                </Button>
              </div>
              <Alert variant="warning">
                <Eye />
                <AlertDescription>{t("apiPage.token.onceWarning")}</AlertDescription>
              </Alert>
            </div>
          ) : (
            <form
              id="token-form"
              onSubmit={(e) => {
                e.preventDefault();
                void save();
              }}
              className="flex flex-col gap-4.5"
            >
              <Field data-invalid={!!errors.name || undefined} className="gap-1.5">
                <FieldLabel htmlFor="tk-name" className="text-sm">
                  {t("common.name")}
                </FieldLabel>
                <Input
                  id="tk-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  required
                  maxLength={64}
                  placeholder={t("apiPage.token.namePlaceholder")}
                />
                {errors.name ? <FieldError>{errors.name}</FieldError> : null}
              </Field>
              <div className="flex flex-col gap-2">
                <div className="flex items-baseline justify-between gap-2">
                  <span className="text-sm font-medium">{t("apiPage.token.scopes")}</span>
                  <div className="flex gap-1">
                    <Chip
                      onClick={() => {
                        preset("read");
                      }}
                    >
                      {t("apiPage.token.presetRead")}
                    </Chip>
                    <Chip
                      onClick={() => {
                        preset("write");
                      }}
                    >
                      {t("apiPage.token.presetWrite")}
                    </Chip>
                  </div>
                </div>
                <div className="overflow-hidden rounded-lg border">
                  {areas.map((a) => (
                    <div
                      key={a.key}
                      className="border-accent flex flex-wrap items-center gap-x-3 gap-y-1 border-b py-1.5 pr-1.5 pl-3"
                    >
                      <Dynamic
                        is={AREA_ICONS[a.key] ?? Package}
                        data-area-icon={a.key in AREA_ICONS ? a.key : undefined}
                        className="text-muted-foreground size-3.5 shrink-0"
                      />
                      <span className="flex-1 text-xs">{label(a.key)}</span>
                      <div data-slot="area-level" className="ml-auto shrink-0">
                        <SegmentedControl
                          value={form.levels[a.key] ?? "none"}
                          onValueChange={(v) =>
                            updateForm((d) => {
                              d.levels[a.key] = v;
                            })
                          }
                          options={levelOptions(a.write)}
                        />
                      </div>
                    </div>
                  ))}
                  <label className="flex cursor-pointer items-start gap-3 px-3 py-2.5">
                    <span className="flex flex-1 flex-col gap-0.5">
                      <span className="text-xs">{t("apiPage.token.destructive")}</span>
                      <span className="text-muted-foreground text-sm">
                        {t("apiPage.token.destructiveHint")}
                      </span>
                    </span>
                    <Switch
                      checked={form.destructive}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.destructive = v;
                        })
                      }
                      className="mt-px"
                    />
                  </label>
                  <label className="border-accent flex cursor-pointer items-start gap-3 border-t px-3 py-2.5">
                    <span className="flex flex-1 flex-col gap-0.5">
                      <span className="text-xs">{t("apiPage.token.sudo")}</span>
                      <span className="text-muted-foreground text-sm">
                        {t("apiPage.token.sudoHint")}
                      </span>
                    </span>
                    <Switch
                      checked={form.sudo}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.sudo = v;
                        })
                      }
                      className="mt-px"
                    />
                  </label>
                  {token?.app ? (
                    <label className="border-accent flex cursor-pointer items-start gap-3 border-t px-3 py-2.5">
                      <span className="flex flex-1 flex-col gap-0.5">
                        <span className="text-xs">{t("apiPage.pair.scope")}</span>
                        <span className="text-muted-foreground text-sm">
                          {t("apiPage.pair.scopeHint")}
                        </span>
                      </span>
                      <Switch
                        checked={form.device}
                        onCheckedChange={(v) =>
                          updateForm((d) => {
                            d.device = v;
                          })
                        }
                        className="mt-px"
                      />
                    </label>
                  ) : null}
                </div>
                <span className="text-muted-foreground font-mono text-xs [overflow-wrap:anywhere]">
                  {selected.join(" ") || "—"}
                </span>
              </div>
              <div className="flex flex-wrap gap-3">
                <div className="flex max-w-full flex-col gap-1.5">
                  <span className="text-sm font-medium">{t("apiPage.token.expires")}</span>
                  <SegmentedControl
                    value={form.expires}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.expires = v;
                      })
                    }
                    options={expiries}
                  />
                </div>
              </div>
              <SourcesFields
                id="tk"
                enabled={open}
                sources={form.sources}
                blocked={form.blocked}
                onSourcesChange={(v) =>
                  updateForm((d) => {
                    d.sources = v;
                  })
                }
                onBlockedChange={(v) =>
                  updateForm((d) => {
                    d.blocked = v;
                  })
                }
                errors={{
                  sources: errors.sources || errors.allowed_cidrs,
                  blocked: errors.blocked_sources,
                }}
              />
              {wide ? (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertDescription>{t("apiPage.token.rootWarning")}</AlertDescription>
                </Alert>
              ) : null}
              {message || errors.scopes ? (
                <FieldError>{message || errors.scopes}</FieldError>
              ) : null}
            </form>
          )}
        </SheetBody>
        <SheetFooter>
          <Button
            variant="outline"
            onClick={() => {
              onOpenChange?.(false);
            }}
          >
            {secret ? t("common.close") : t("common.cancel")}
          </Button>
          {!secret ? (
            <Button type="submit" form="token-form" disabled={busy || !valid}>
              {busy ? <Spinner /> : null}
              {token ? t("common.save") : t("apiPage.token.create")}
            </Button>
          ) : null}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
