import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState, useEffect, useEffectEvent } from "react";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { ChevronDown, Minus, Plus, X } from "lucide-react";
import {
  createBackupSet,
  listPgDatabases,
  listPgInstances,
  listVolumes,
  updateBackupSet,
  type BackupSet,
  type BackupSource,
  type BackupStorage,
  type VolumeItem,
} from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { formatBytes } from "@/components/containers/ctr";
import { describeSchedule } from "@/components/cron/cron";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Chip } from "@/components/kit/chip";
import { ButtonGroup, ButtonGroupText } from "@/components/ui/button-group";
import { Checkbox } from "@/components/ui/checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { kindIcons, ownStorages, setDevice, sourceIcons, sourceKey } from "./backups";
import SkeletonRows from "@/components/SkeletonRows";

type Item = {
  key: string;
  source: BackupSource;
  name: string;
  note?: string;
  size?: number;
};
type Group = {
  kind: "pg" | "volume" | "path" | "panel";
  items: Item[];
};
type Props = {
  set?: BackupSet | null;
  storages: BackupStorage[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onSaved?: (set: BackupSet) => void };
export default function SetSheet({
  set = null,
  storages,
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const presets = [
    {
      value: "0 * * * *",
      label: () => t("backups.set.schedules.hourly"),
    },
    {
      value: "0 */6 * * *",
      label: () => t("backups.set.schedules.every6h"),
    },
    {
      value: "0 3 * * *",
      label: () => t("backups.set.schedules.daily"),
    },
    {
      value: "0 3 * * 0",
      label: () => t("backups.set.schedules.weekly"),
    },
    {
      value: "custom",
      label: () => t("backups.set.schedules.custom"),
    },
    {
      value: "",
      label: () => t("backups.set.schedules.manual"),
    },
  ];
  const [form, updateForm] = useImmer({
    name: "",
    format: "restic" as "restic" | "archive",
    enabled: true,
    selected: new Set<string>(),
    pause: new Set<string>(),
    extraPaths: [] as string[],
    newPath: "",
    storages: [] as string[],
    preset: "0 3 * * *",
    custom: "",
    keep: {
      hourly: 0,
      daily: 7,
      weekly: 4,
      monthly: 3,
      yearly: 0,
    },
    check: true,
    test: true,
    notify: true,
    excludes: "",
    pre: "",
    post: "",
  });
  const { busy, errors, message, run, clear } = useSubmit({
    prefix: /^body\.(spec\.)?|\[\d+\]$/g,
  });
  const [loading, setLoading] = useState(false);
  const [groups, setGroups] = useState<Group[]>([]);
  const editing = !!set;
  const device = set ? setDevice(set, storages) : undefined;
  async function loadSources() {
    setLoading(true);
    const out: Group[] = [];
    try {
      const pg = await listPgInstances().catch(() => null);
      const items: Item[] = [];
      for (const inst of pg?.data.items ?? []) {
        if (inst.state !== "running") continue;
        const dbs = await listPgDatabases({
          path: {
            id: inst.id,
          },
        }).catch(() => null);
        for (const d of dbs?.data.items ?? []) {
          if (d.system) continue;
          const source: BackupSource = {
            kind: "pg",
            instance: inst.id,
            database: d.name,
          };
          items.push({
            key: sourceKey(source),
            source,
            name: `${inst.name}/${d.name}`,
            size: d.size,
          });
        }
      }
      out.push({
        kind: "pg",
        items,
      });
      const vols = await listVolumes().catch(() => null);
      out.push({
        kind: "volume",
        items: (vols?.data.items ?? [])
          .filter(
            (v: VolumeItem) =>
              !v.system && !v.runtime.includes("@") && (!v.anonymous || v.containers.length),
          )
          .map((v: VolumeItem) => {
            const source: BackupSource = {
              kind: "volume",
              runtime: "docker",
              volume: v.name,
            };
            const note = v.system
              ? t("backups.set.systemVolume")
              : v.containers.length
                ? v.containers.map((c) => c.name).join(", ")
                : t("backups.set.unused");
            return {
              key: sourceKey(source),
              source,
              name: v.name,
              note,
              size: v.size >= 0 ? v.size : undefined,
            };
          }),
      });
    } finally {
      setLoading(false);
    }
    out.push({
      kind: "path",
      items: [],
    });
    out.push({
      kind: "panel",
      items: [
        {
          key: "panel",
          source: {
            kind: "panel",
          },
          name: t("backups.set.panelItem"),
          note: t("backups.set.panelNote"),
        },
      ],
    });
    setGroups(out);
  }
  const pathItems: Item[] = form.extraPaths.map((p) => ({
    key: `path:${p}`,
    source: {
      kind: "path",
      path: p,
    },
    name: p,
  }));
  function itemsOf(g: Group): Item[] {
    if (g.kind === "path") return pathItems;
    if (g.kind === "pg" || g.kind === "volume") {
      const known = new Set(g.items.map((i) => i.key));
      const missing = (set?.spec.sources ?? [])
        .filter((s) => s.kind === g.kind && !known.has(sourceKey(s)))
        .map((s) => ({
          key: sourceKey(s),
          source: s,
          name: s.kind === "pg" ? `?/${s.database}` : (s.volume ?? ""),
          note: t("backups.set.missing"),
        }));
      return [...g.items, ...missing];
    }
    return g.items;
  }
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) reset();
  }
  const load = useEffectEvent(() => void loadSources());
  useEffect(() => {
    if (open) load();
  }, [open]);
  function reset() {
    const s = set;
    const sp = s?.spec;
    const schedule = sp ? sp.schedule : "0 3 * * *";
    const preset = presets.find((p) => p.value === schedule && p.value !== "custom");
    updateForm((d) => {
      Object.assign(d, {
        name: s?.name ?? "",
        format: sp?.format === "archive" ? "archive" : "restic",
        enabled: s?.enabled ?? true,
        selected: new Set(sp?.sources.map(sourceKey) ?? []),
        pause: new Set(sp?.sources.filter((x) => x.pause).map(sourceKey) ?? []),
        extraPaths: sp?.sources.filter((x) => x.kind === "path").map((x) => x.path ?? "") ?? [],
        newPath: "",
        storages: sp
          ? [...sp.storages]
          : ownStorages(storages)
              .slice(0, 1)
              .map((x) => x.id),
        preset: preset ? preset.value : "custom",
        custom: preset ? "" : schedule,
        keep: {
          hourly: 0,
          daily: 7,
          weekly: 4,
          monthly: 3,
          yearly: 0,
          ...sp?.keep,
        },
        check: sp?.check ?? true,
        test: sp?.test_restore ?? true,
        notify: sp?.notify ?? true,
        excludes: (sp?.excludes ?? []).join("\n"),
        pre: sp?.pre_command ?? "",
        post: sp?.post_command ?? "",
      });
    });
    clear();
  }
  function toggle(key: string) {
    updateForm((d) => {
      if (d.selected.has(key)) d.selected.delete(key);
      else d.selected.add(key);
    });
  }
  function togglePause(key: string) {
    updateForm((d) => {
      if (d.pause.has(key)) d.pause.delete(key);
      else d.pause.add(key);
    });
  }
  function addPath() {
    const p = form.newPath.trim().replace(/\/+$/, "") || "/";
    if (!p.startsWith("/") || p === "/") return;
    updateForm((d) => {
      if (!d.extraPaths.includes(p)) d.extraPaths.push(p);
      d.selected.add(`path:${p}`);
      d.newPath = "";
    });
  }
  function removePath(p: string) {
    updateForm((d) => {
      d.extraPaths = d.extraPaths.filter((x) => x !== p);
      d.selected.delete(`path:${p}`);
    });
  }
  function toggleStorage(id: string) {
    updateForm((d) => {
      const i = d.storages.indexOf(id);
      if (i >= 0) d.storages.splice(i, 1);
      else d.storages.push(id);
    });
  }
  const archive = form.format === "archive";
  const usable = device
    ? storages.filter((s) => set?.spec.storages.includes(s.id))
    : ownStorages(storages).filter((s) => !archive || s.features.archive);
  const allItems = groups.flatMap((g) => itemsOf(g));
  const chosen = allItems.filter((i) => form.selected.has(i.key));
  const totalSize = chosen.reduce((s, i) => s + (i.size ?? 0), 0);
  const schedule = form.preset === "custom" ? form.custom.trim() : form.preset;
  const scheduleOptions = presets.map((p) => ({
    value: p.value,
    label: p.label(),
  }));
  const keeps = [
    {
      key: "hourly",
      label: () => t("backups.set.keep.hourly"),
    },
    {
      key: "daily",
      label: () => t("backups.set.keep.daily"),
    },
    {
      key: "weekly",
      label: () => t("backups.set.keep.weekly"),
    },
    {
      key: "monthly",
      label: () => t("backups.set.keep.monthly"),
    },
  ] as const;
  const bars = (() => {
    const k = form.keep;
    return Array.from(
      {
        length: 90,
      },
      (_, i) =>
        (i === 0 && k.hourly > 0) ||
        i < k.daily ||
        (i % 7 === 0 && i / 7 < k.weekly) ||
        (i % 30 === 0 && i / 30 < k.monthly),
    );
  })();
  const keepTotal = form.keep.hourly + form.keep.daily + form.keep.weekly + form.keep.monthly;
  const keepDepth = (() => {
    const k = form.keep;
    if (k.monthly) return t("backups.set.depthMonths", { count: k.monthly });
    if (k.weekly) return t("backups.set.depthWeeks", { count: k.weekly });
    if (k.daily) return t("backups.set.depthDays", { count: k.daily });
    return t("backups.set.depthHours", { count: k.hourly });
  })();
  function step(key: (typeof keeps)[number]["key"], delta: number) {
    updateForm((d) => {
      d.keep[key] = Math.min(1000, Math.max(0, d.keep[key] + delta));
    });
  }
  async function submit() {
    const sources = chosen.map((i) => ({
      ...i.source,
      pause: i.source.kind === "volume" ? form.pause.has(i.key) : undefined,
    }));
    const body = {
      name: form.name.trim(),
      enabled: form.enabled,
      spec: {
        format: form.format,
        sources,
        storages: form.storages.filter((id) => usable.some((s) => s.id === id)),
        schedule: schedule,
        keep: form.keep,
        check: form.check,
        test_restore: form.test,
        notify: form.notify,
        excludes: form.excludes
          .split("\n")
          .map((x) => x.trim())
          .filter(Boolean),
        pre_command: form.pre.trim(),
        post_command: form.post.trim(),
      },
    };
    await run(async () => {
      const { data } = editing
        ? await withSudo(() =>
            updateBackupSet({
              path: {
                id: set!.id,
              },
              body,
            }),
          )
        : await withSudo(() =>
            createBackupSet({
              body,
            }),
          );
      notifySuccess(
        editing
          ? t("backups.set.saved", {
              name: data.name,
            })
          : t("backups.set.created", {
              name: data.name,
            }),
      );
      onSaved?.(data);
      onOpenChange?.(false);
    });
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent>
        <SheetHeader>
          <SheetTitle>
            {editing
              ? t("backups.set.editTitle", {
                  name: set?.name ?? "",
                })
              : t("backups.set.createTitle")}
          </SheetTitle>
          <SheetDescription>
            {device ? t("backups.device.setHint") : t("backups.set.hint")}
          </SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          <form
            id="backup-set"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <FieldGroup className="gap-6">
              <Field data-invalid={!!errors.name}>
                <FieldLabel htmlFor="set-name">{t("backups.set.name")}</FieldLabel>
                <Input
                  id="set-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  placeholder={t("backups.set.namePlaceholder")}
                  autoComplete="off"
                />
                {errors.name ? <FieldError>{errors.name}</FieldError> : null}
              </Field>
              {device ? null : (
                <Field data-invalid={!!errors.format}>
                  <FieldLabel>{t("backups.set.format")}</FieldLabel>
                  {editing ? (
                    <span className="text-sm">{t(`backups.set.formats.${form.format}`)}</span>
                  ) : (
                    <SegmentedControl
                      value={form.format}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.format = v === "archive" ? "archive" : "restic";
                        })
                      }
                      options={[
                        { value: "restic", label: t("backups.set.formats.restic") },
                        { value: "archive", label: t("backups.set.formats.archive") },
                      ]}
                    />
                  )}
                  <FieldDescription>
                    {t(`backups.set.formatHints.${form.format}`)}
                    {editing ? ` ${t("backups.set.formatFixed")}` : ""}
                  </FieldDescription>
                  {errors.format ? <FieldError>{errors.format}</FieldError> : null}
                </Field>
              )}
              <Field data-invalid={!!errors.sources}>
                <div className="flex items-baseline justify-between gap-2">
                  <FieldLabel>{t("backups.set.sources")}</FieldLabel>
                  <span className="text-muted-foreground text-xs">
                    {t("backups.set.selected", { n: chosen.length })}
                    {totalSize ? (
                      <>
                        {" · ~"}
                        {formatBytes(totalSize)}
                      </>
                    ) : null}
                  </span>
                </div>
                {loading ? (
                  <SkeletonRows count={4} className="gap-1.5" row="h-9" />
                ) : (
                  <div className="overflow-hidden rounded-lg border">
                    {groups.map((g) => (
                      <div key={g.kind}>
                        <div className="bg-muted/50 text-muted-foreground flex items-center gap-1.5 border-b px-3 py-2 text-xs [&:not(:first-child)]:border-t">
                          <Dynamic is={sourceIcons[g.kind]} className="size-3" />
                          {t(`backups.set.groups.${g.kind}`)}{" "}
                          <span className="ml-auto">
                            {t(`backups.set.${archive ? "archiveMethods" : "methods"}.${g.kind}`)}
                          </span>
                        </div>
                        {itemsOf(g).map((it) => (
                          <div
                            key={it.key}
                            role="checkbox"
                            aria-checked={form.selected.has(it.key)}
                            tabIndex={0}
                            onClick={() => {
                              toggle(it.key);
                            }}
                            onKeyDown={(e) => {
                              if (e.key !== " ") return;
                              e.preventDefault();
                              toggle(it.key);
                            }}
                            className="hover:bg-muted/50 flex min-h-8.75 cursor-pointer items-center gap-2.5 border-b px-3 py-1.5 text-xs last:border-b-0 focus-visible:ring-ring/50 outline-none focus-visible:ring-3 focus-visible:ring-inset"
                          >
                            <Checkbox
                              checked={form.selected.has(it.key)}
                              tabIndex={-1}
                              aria-hidden="true"
                              className="pointer-events-none"
                            />
                            <span
                              className={cn([
                                "min-w-0 truncate",
                                g.kind === "panel" ? "" : "font-mono",
                              ])}
                            >
                              {it.name}
                            </span>
                            <span className="text-muted-foreground ml-auto min-w-0 truncate text-xs">
                              {it.note}
                            </span>
                            {g.kind === "volume" && form.selected.has(it.key) ? (
                              <Chip
                                selected={form.pause.has(it.key)}
                                title={t("backups.set.pauseHint")}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  togglePause(it.key);
                                }}
                                className="shrink-0"
                              >
                                {t("backups.set.pause")}
                              </Chip>
                            ) : null}
                            {g.kind === "path" ? (
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={t("common.delete")}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  removePath(it.source.path ?? "");
                                }}
                                className="-my-1"
                              >
                                <X />
                              </Button>
                            ) : null}
                            {it.size !== undefined ? (
                              <span className="text-muted-foreground w-16 shrink-0 text-right text-xs tabular-nums">
                                {formatBytes(it.size)}
                              </span>
                            ) : null}
                          </div>
                        ))}
                        {g.kind === "path" ? (
                          <div className="flex gap-2 border-b px-3 py-2">
                            <Input
                              className="font-mono"
                              value={form.newPath}
                              onChange={(e) =>
                                updateForm((d) => {
                                  d.newPath = e.target.value;
                                })
                              }
                              placeholder="/srv/sites"
                              onKeyDown={(e) => {
                                if (e.key !== "Enter") return;
                                e.preventDefault();
                                addPath();
                              }}
                            />
                            <Button
                              type="button"
                              variant="outline"
                              disabled={!form.newPath.trim().startsWith("/")}
                              onClick={addPath}
                            >
                              <Plus />
                              {t("backups.set.addPath")}
                            </Button>
                          </div>
                        ) : !itemsOf(g).length ? (
                          <div className="text-muted-foreground border-b px-3 py-2 text-xs">
                            {t(`backups.set.none.${g.kind}`)}
                          </div>
                        ) : null}
                      </div>
                    ))}
                  </div>
                )}
                {errors.sources ? <FieldError>{errors.sources}</FieldError> : null}
              </Field>
              {device ? null : (
                <Field data-invalid={!!errors.storages}>
                  <FieldLabel>{t("backups.set.storages")}</FieldLabel>
                  <div className="flex flex-wrap gap-1.5">
                    {usable.map((s) => (
                      <Chip
                        key={s.id}
                        selected={form.storages.includes(s.id)}
                        onClick={() => {
                          toggleStorage(s.id);
                        }}
                      >
                        <Dynamic is={kindIcons[s.kind]} />
                        {s.name}
                      </Chip>
                    ))}
                  </div>
                  <FieldDescription>
                    {!usable.length
                      ? t("backups.set.noStorages")
                      : archive
                        ? t("backups.set.archiveStoragesHint")
                        : t("backups.set.storagesHint")}
                  </FieldDescription>
                  {errors.storages ? <FieldError>{errors.storages}</FieldError> : null}
                </Field>
              )}
              <Field data-invalid={!!errors.schedule}>
                <FieldLabel>{t("backups.set.schedule")}</FieldLabel>
                <SegmentedControl
                  value={form.preset}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.preset = v;
                    })
                  }
                  options={scheduleOptions}
                />
                {form.preset === "custom" ? (
                  <Input
                    className="font-mono"
                    value={form.custom}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.custom = e.target.value;
                      })
                    }
                    placeholder="30 2 * * *"
                  />
                ) : null}
                <span className="text-muted-foreground font-mono text-xs">
                  {schedule ? (
                    <>
                      {"cron: "}
                      {schedule}
                      {" · "}
                      {describeSchedule(schedule)}
                    </>
                  ) : (
                    t("backups.set.manualHint")
                  )}
                </span>
                {errors.schedule ? <FieldError>{errors.schedule}</FieldError> : null}
              </Field>
              {device ? null : (
                <Field data-invalid={!!errors.keep}>
                  <div className="flex items-baseline justify-between gap-2">
                    <FieldLabel>{t("backups.set.retention")}</FieldLabel>
                    <span className="text-muted-foreground text-xs">
                      {"≈ "}
                      {t("backups.set.snapshots", { count: keepTotal })}
                      {" · "}
                      {t("backups.set.depth", {
                        d: keepDepth,
                      })}
                    </span>
                  </div>
                  <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
                    {keeps.map((k) => (
                      <div key={k.key} className="flex flex-col gap-1.5">
                        <span className="text-muted-foreground text-sm">{k.label()}</span>
                        <ButtonGroup className="w-full">
                          <Button
                            type="button"
                            variant="outline"
                            size="icon"
                            aria-label={`${k.label()} −`}
                            onClick={() => {
                              step(k.key, -1);
                            }}
                          >
                            <Minus />
                          </Button>
                          <ButtonGroupText className="bg-background flex-1 justify-center px-2 font-normal tabular-nums">
                            {form.keep[k.key]}
                          </ButtonGroupText>
                          <Button
                            type="button"
                            variant="outline"
                            size="icon"
                            aria-label={`${k.label()} +`}
                            onClick={() => {
                              step(k.key, 1);
                            }}
                          >
                            <Plus />
                          </Button>
                        </ButtonGroup>
                      </div>
                    ))}
                  </div>
                  <div className="flex h-4 items-end gap-px">
                    {bars.map((on, i) => (
                      <div
                        key={i}
                        className={cn([
                          "flex-1 rounded-xs",
                          on ? "bg-foreground h-4" : "bg-border h-1.5",
                        ])}
                      />
                    ))}
                  </div>
                  <FieldDescription>{t("backups.set.barsHint")}</FieldDescription>
                  {errors.keep ? <FieldError>{errors.keep}</FieldError> : null}
                </Field>
              )}
              <div className="flex flex-col gap-3">
                <span className="text-sm font-medium">{t("backups.set.extra")}</span>
                {device ? null : (
                  <>
                    <label className="flex cursor-pointer items-start justify-between gap-4">
                      <span className="flex flex-col">
                        <span className="text-sm">
                          {archive ? t("backups.set.archiveCheck") : "restic check"}
                        </span>
                        <span className="text-muted-foreground text-sm">
                          {archive ? t("backups.set.archiveCheckHint") : t("backups.set.checkHint")}
                        </span>
                      </span>
                      <Switch
                        checked={form.check}
                        onCheckedChange={(v) =>
                          updateForm((d) => {
                            d.check = v;
                          })
                        }
                        className="mt-px"
                      />
                    </label>
                    <label className="flex cursor-pointer items-start justify-between gap-4">
                      <span className="flex flex-col">
                        <span className="text-sm">{t("backups.set.test")}</span>
                        <span className="text-muted-foreground text-sm">
                          {archive ? t("backups.set.archiveTestHint") : t("backups.set.testHint")}
                        </span>
                      </span>
                      <Switch
                        checked={form.test}
                        onCheckedChange={(v) =>
                          updateForm((d) => {
                            d.test = v;
                          })
                        }
                        className="mt-px"
                      />
                    </label>
                  </>
                )}
                <label className="flex cursor-pointer items-start justify-between gap-4">
                  <span className="flex flex-col">
                    <span className="text-sm">{t("backups.set.notify")}</span>
                    <span className="text-muted-foreground text-sm">
                      {t("backups.set.notifyHint")}
                    </span>
                  </span>
                  <Switch
                    checked={form.notify}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.notify = v;
                      })
                    }
                    className="mt-px"
                  />
                </label>
                {editing ? (
                  <label className="flex cursor-pointer items-start justify-between gap-4">
                    <span className="flex flex-col">
                      <span className="text-sm">{t("backups.set.enabled")}</span>
                      <span className="text-muted-foreground text-sm">
                        {t("backups.set.enabledHint")}
                      </span>
                    </span>
                    <Switch
                      checked={form.enabled}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.enabled = v;
                        })
                      }
                      className="mt-px"
                    />
                  </label>
                ) : null}
              </div>
              <Collapsible defaultOpen={!!(form.excludes || form.pre || form.post)}>
                <CollapsibleTrigger className="group flex items-center gap-1.5 text-sm font-medium">
                  {device ? t("backups.device.excludes") : t("backups.set.advanced")}
                  <ChevronDown className="size-4 transition-transform group-data-panel-open:rotate-180" />
                </CollapsibleTrigger>
                <CollapsibleContent>
                  <FieldGroup className="mt-4">
                    <Field data-invalid={!!errors.excludes}>
                      <FieldLabel htmlFor="set-ex">
                        {archive ? t("backups.set.archiveExcludes") : t("backups.set.excludes")}
                      </FieldLabel>
                      <Textarea
                        className="font-mono"
                        id="set-ex"
                        value={form.excludes}
                        onChange={(e) =>
                          updateForm((d) => {
                            d.excludes = e.target.value;
                          })
                        }
                        rows={3}
                        placeholder="*.tmp\nnode_modules"
                      />
                      {errors.excludes ? <FieldError>{errors.excludes}</FieldError> : null}
                    </Field>
                    {device ? null : (
                      <>
                        <Field>
                          <FieldLabel htmlFor="set-pre">{t("backups.set.pre")}</FieldLabel>
                          <Input
                            className="font-mono"
                            id="set-pre"
                            value={form.pre}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.pre = e.target.value;
                              })
                            }
                            placeholder="docker exec app /app/bin/dump /data/dump.sql"
                          />
                          <FieldDescription>{t("backups.set.preHint")}</FieldDescription>
                        </Field>
                        <Field>
                          <FieldLabel htmlFor="set-post">{t("backups.set.post")}</FieldLabel>
                          <Input
                            className="font-mono"
                            id="set-post"
                            value={form.post}
                            onChange={(e) =>
                              updateForm((d) => {
                                d.post = e.target.value;
                              })
                            }
                          />
                        </Field>
                      </>
                    )}
                  </FieldGroup>
                </CollapsibleContent>
              </Collapsible>
            </FieldGroup>
            {message ? <ErrorAlert className="mt-4">{message}</ErrorAlert> : null}
          </form>
        </SheetBody>
        <SheetFooter>
          <span className="text-muted-foreground mr-auto truncate text-xs">
            {totalSize
              ? t(archive ? "backups.set.archiveEstimate" : "backups.set.estimate", {
                  size: formatBytes(totalSize),
                })
              : ""}
          </span>
          <FormActions
            form="backup-set"
            busy={busy}
            disabled={
              !form.name.trim() ||
              !chosen.length ||
              !form.storages.some((id) => usable.some((s) => s.id === id))
            }
            onCancel={() => onOpenChange?.(false)}
          >
            {editing ? t("common.save") : t("backups.set.create")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
