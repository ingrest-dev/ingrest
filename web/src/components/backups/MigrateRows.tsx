import { useTranslation } from "react-i18next";
import type { ReactNode } from "react";
import type { MigrateApp, MigrateData, MigrateDatabase, MigratePick, MigrateSite } from "@/api/gen";
import StatusBadge from "@/components/StatusBadge";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Checkbox } from "@/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import { formatServerTime } from "@/composables/datetime";
import { cn } from "@/lib/utils";

export type Pick = { on: boolean; data: string };
export type AppPick = { on: boolean; deploy: boolean; data: Record<string, string> };
export type AppTarget = { item: string; label: string; data: MigrateData[] };

export const NONE = "none";
const folderless = ["redirect", "stream"];

const builders: Record<string, string> = {
  railpack: "Railpack",
  dockerfile: "Dockerfile",
  compose: "Compose",
};

export function movable(x: { blocker?: string; imported?: boolean }) {
  return !x.blocker && !x.imported;
}

export function dbMovable(d: MigrateDatabase) {
  return movable(d) && d.data.length > 0;
}

export function appTargets(a: MigrateApp): AppTarget[] {
  return a.items.map((item) => {
    const folder = item.startsWith("path:");
    return {
      item,
      label: folder ? item.slice("path:".length) : (item.split("/").pop() ?? item),
      data: a.data.filter((d) => (folder ? d.item.startsWith("path:") : d.item === item)),
    };
  });
}

export function pickOf(d: MigrateData | undefined): MigratePick | undefined {
  return d
    ? { source: d.source, snapshot: d.snapshot, item: d.item, subpath: d.subpath }
    : undefined;
}

function Row({
  id,
  can,
  on,
  onCheck,
  name,
  badge,
  meta,
  blocker,
  notes,
  children,
}: {
  id: string;
  can: boolean;
  on: boolean;
  onCheck: (v: boolean) => void;
  name: string;
  badge: ReactNode;
  meta: string[];
  blocker?: string;
  notes: string[];
  children?: ReactNode;
}) {
  return (
    <li className="flex min-w-0 items-start gap-3 px-4 py-3">
      <Checkbox
        id={id}
        checked={on}
        disabled={!can}
        onCheckedChange={(v) => onCheck(v)}
        className="mt-0.5"
      />
      <div className="flex min-w-0 flex-1 flex-col gap-2">
        <div className="flex min-w-0 flex-col gap-0.5">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            <label
              htmlFor={id}
              className={cn(["text-sm font-medium wrap-anywhere", can && "cursor-pointer"])}
            >
              {name}
            </label>
            {badge}
          </div>
          <span className="text-muted-foreground text-xs wrap-anywhere">
            {meta.filter(Boolean).join(" · ")}
          </span>
          {blocker ? <span className="text-xs wrap-anywhere">{blocker}</span> : null}
          {notes.map((n) => (
            <span key={n} className="text-muted-foreground text-xs wrap-anywhere">
              {n}
            </span>
          ))}
        </div>
        {children}
      </div>
    </li>
  );
}

function DataSelect({
  title,
  label,
  data,
  value,
  none,
  onChange,
}: {
  title: string;
  label: string;
  data: MigrateData[];
  value: string;
  none?: string;
  onChange: (v: string) => void;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <span className="text-muted-foreground text-sm wrap-anywhere">{title}</span>
      <Select value={value} onValueChange={(v) => onChange(String(v))}>
        <SelectTrigger aria-label={label} className="w-full sm:w-96">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {data.map((d, i) => (
            <SelectItem
              key={`${d.source}:${d.item}`}
              value={String(i)}
              hint={d.subpath ? `${d.item} · ${d.subpath}` : d.item}
            >
              {`${d.set} · ${formatServerTime(d.time)}`}
            </SelectItem>
          ))}
          {none ? <SelectItem value={NONE}>{none}</SelectItem> : null}
        </SelectContent>
      </Select>
    </div>
  );
}

function StateBadge({
  x,
  other,
}: {
  x: { imported?: boolean; blocker?: string };
  other: ReactNode;
}) {
  const { t } = useTranslation();
  if (x.imported)
    return <StatusBadge tone="ok">{t("backups.panelRestore.move.moved")}</StatusBadge>;
  if (x.blocker)
    return <StatusBadge tone="warn">{t("backups.panelRestore.move.blocked")}</StatusBadge>;
  return other;
}

export function SiteRow({
  site,
  pick,
  onPick,
}: {
  site: MigrateSite;
  pick: Pick;
  onPick: (p: Partial<Pick>) => void;
}) {
  const { t } = useTranslation();
  const can = movable(site);
  return (
    <Row
      id={`mv-site-${site.id}`}
      can={can}
      on={pick.on}
      onCheck={(v) => onPick({ on: v })}
      name={site.name}
      badge={
        <StateBadge
          x={site}
          other={
            !site.enabled ? (
              <StatusBadge tone="off">{t("backups.panelRestore.move.off")}</StatusBadge>
            ) : null
          }
        />
      }
      meta={[
        site.domains.join(", "),
        t(`sites.types.${site.type}`, { defaultValue: site.type }),
        site.certificate
          ? t("backups.panelRestore.move.certificate", { name: site.certificate })
          : "",
      ]}
      blocker={site.blocker}
      notes={site.notes}
    >
      {can && pick.on && !site.data.length && !folderless.includes(site.type) ? (
        <span className="text-muted-foreground text-sm wrap-anywhere">
          {t("backups.panelRestore.move.noData", { folder: site.folder })}
        </span>
      ) : null}
      {can && pick.on && site.data.length ? (
        <DataSelect
          title={t("backups.panelRestore.move.files", { folder: site.folder })}
          label={t("backups.panelRestore.move.filesOf", { name: site.name })}
          data={site.data}
          value={pick.data}
          none={t("backups.panelRestore.move.noFiles")}
          onChange={(v) => onPick({ data: v })}
        />
      ) : null}
    </Row>
  );
}

export function AppRow({
  app,
  pick,
  onPick,
}: {
  app: MigrateApp;
  pick: AppPick;
  onPick: (p: Partial<AppPick>) => void;
}) {
  const { t } = useTranslation();
  const can = movable(app);
  const open = can && pick.on;
  const deployId = `mv-deploy-${app.id}`;
  return (
    <Row
      id={`mv-app-${app.id}`}
      can={can}
      on={pick.on}
      onCheck={(v) => onPick({ on: v })}
      name={app.name}
      badge={
        <StateBadge
          x={app}
          other={
            app.paused ? (
              <StatusBadge tone="off">{t("backups.panelRestore.move.paused")}</StatusBadge>
            ) : null
          }
        />
      }
      meta={[
        app.source ?? "",
        app.builder === "image"
          ? t("deploy.form.builderImage")
          : app.builder === "static"
            ? t("deploy.kind.static")
            : (builders[app.builder] ?? app.builder),
        app.domain ?? "",
        app.certificate
          ? t("backups.panelRestore.move.certificate", { name: app.certificate })
          : "",
      ]}
      blocker={app.blocker}
      notes={app.notes}
    >
      {open
        ? appTargets(app).map((x) =>
            x.data.length ? (
              <DataSelect
                key={x.item}
                title={t("backups.panelRestore.move.appData", { item: x.label })}
                label={t("backups.panelRestore.move.appDataOf", { item: x.label })}
                data={x.data}
                value={pick.data[x.item]}
                none={t("backups.panelRestore.move.empty")}
                onChange={(v) => onPick({ data: { ...pick.data, [x.item]: v } })}
              />
            ) : (
              <span key={x.item} className="text-muted-foreground text-sm wrap-anywhere">
                {t("backups.panelRestore.move.noAppData", { item: x.label })}
              </span>
            ),
          )
        : null}
      {open && app.paused ? (
        <span className="text-muted-foreground text-sm wrap-anywhere">
          {t("backups.panelRestore.move.pausedHint")}
        </span>
      ) : null}
      {open && !app.paused ? (
        <Field orientation="horizontal" className="items-start">
          <Checkbox
            id={deployId}
            checked={pick.deploy}
            onCheckedChange={(v) => onPick({ deploy: v })}
            className="mt-0.5"
          />
          <div className="flex min-w-0 flex-col gap-0.5">
            <FieldLabel htmlFor={deployId}>
              {t("backups.panelRestore.move.deploy", { name: app.name })}
            </FieldLabel>
            <FieldDescription className="text-pretty">
              {t("backups.panelRestore.move.deployHint")}
            </FieldDescription>
          </div>
        </Field>
      ) : null}
    </Row>
  );
}

export function DatabaseRow({
  db,
  pick,
  onPick,
}: {
  db: MigrateDatabase;
  pick: Pick;
  onPick: (p: Partial<Pick>) => void;
}) {
  const { t } = useTranslation();
  const can = dbMovable(db);
  const open = can && pick.on;
  const label = `${db.name} · ${db.instance}`;
  return (
    <Row
      id={`mv-db-${db.key}`}
      can={can}
      on={pick.on}
      onCheck={(v) => onPick({ on: v })}
      name={label}
      badge={
        <StateBadge
          x={db}
          other={
            db.exists ? (
              <StatusBadge tone="warn">{t("backups.panelRestore.move.exists")}</StatusBadge>
            ) : null
          }
        />
      }
      meta={[
        t("backups.panelRestore.move.postgres", { major: db.major }),
        db.create ? t("backups.panelRestore.move.newInstance", { name: db.instance }) : "",
        db.role ? t("backups.panelRestore.move.role", { role: db.role }) : "",
      ]}
      blocker={db.blocker}
      notes={db.notes}
    >
      {open && db.exists ? (
        <span className="text-muted-foreground text-sm wrap-anywhere">
          {t("backups.panelRestore.move.replace")}
        </span>
      ) : null}
      {open ? (
        <DataSelect
          title={t("backups.panelRestore.move.dump")}
          label={t("backups.panelRestore.move.dumpOf", { name: label })}
          data={db.data}
          value={pick.data}
          onChange={(v) => onPick({ data: v })}
        />
      ) : null}
    </Row>
  );
}
