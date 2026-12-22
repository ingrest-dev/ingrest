import { useTranslation } from "react-i18next";
import {
  CircleCheck,
  CircleX,
  Container,
  Database,
  FileKey,
  FolderOpen,
  GitBranch,
  Globe,
  HardDrive,
  KeyRound,
  Rocket,
  TriangleAlert,
  UserRound,
} from "lucide-react";
import { TextLink } from "@/components/kit/text-button";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";

type MigrateOutcome = {
  kind:
    | "dns_credential"
    | "certificate"
    | "files"
    | "site"
    | "pg_instance"
    | "pg_role"
    | "database"
    | "app"
    | "data"
    | "registry"
    | "github_app"
    | "deploy";
  name: string;
  id?: string;
  action: "imported" | "reused" | "skipped" | "failed" | "started";
  notes?: string[];
  error?: string;
};
export type MigrateResult = { outcomes: MigrateOutcome[] };
export type MigrateDone = { status: "succeeded" | "failed"; result?: MigrateResult };

const kindIcons = {
  dns_credential: KeyRound,
  certificate: FileKey,
  files: FolderOpen,
  site: Globe,
  pg_instance: Database,
  pg_role: UserRound,
  database: Database,
  app: GitBranch,
  data: HardDrive,
  registry: Container,
  github_app: KeyRound,
  deploy: Rocket,
};

type Link = { to: string; label: "openSite" | "openApp" | "openDeploy" | "openInstance" };

function link(o: MigrateOutcome): Link | null {
  if (!o.id || o.action === "failed" || o.action === "skipped") return null;
  switch (o.kind) {
    case "site":
      return { to: `/sites/${o.id}`, label: "openSite" };
    case "app":
      return { to: `/deploy/${o.id}`, label: "openApp" };
    case "deploy":
      return { to: `/jobs/${o.id}`, label: "openDeploy" };
    case "pg_instance":
      return { to: `/database/${o.id}`, label: "openInstance" };
    case "database":
      return { to: `/database/${o.id.split("/")[0]}`, label: "openInstance" };
    default:
      return null;
  }
}

export default function MigrateSummary({ done }: { done: MigrateDone }) {
  const { t } = useTranslation();
  const outcomes = done.result?.outcomes ?? [];
  const moved = (kind: string) => outcomes.some((o) => o.kind === kind && o.action === "imported");
  return (
    <div className="flex flex-col gap-3">
      <span
        className={cn([
          "flex items-center gap-1.5 text-sm font-medium",
          done.status === "succeeded" ? "text-success" : "text-warning-fg",
        ])}
      >
        <Dynamic
          is={done.status === "succeeded" ? CircleCheck : TriangleAlert}
          className="size-4"
        />
        {t(`backups.panelRestore.move.done.${done.status}`)}
      </span>
      <ul className="flex flex-col gap-3 text-sm">
        {outcomes.map((o, i) => (
          <OutcomeRow key={`${o.kind}:${o.name}:${i}`} outcome={o} />
        ))}
      </ul>
      {(moved("site") || moved("app")) && (
        <p className="text-muted-foreground text-sm">{t("backups.panelRestore.move.next")}</p>
      )}
      {moved("app") && (
        <p className="text-muted-foreground text-sm">{t("backups.panelRestore.move.nextApps")}</p>
      )}
    </div>
  );
}

function OutcomeRow({ outcome: o }: { outcome: MigrateOutcome }) {
  const { t } = useTranslation();
  const bad = o.action === "failed" || !!o.error;
  const to = link(o);
  return (
    <li className="flex gap-2">
      <Dynamic
        is={bad ? CircleX : (kindIcons[o.kind] ?? FolderOpen)}
        className={cn([
          "mt-0.5 size-4 shrink-0",
          bad ? "text-destructive-fg" : "text-muted-foreground",
        ])}
      />
      <div className="flex min-w-0 flex-col gap-0.5">
        <span className="wrap-anywhere">
          <span className="font-medium">{o.name}</span>
          <span className="text-muted-foreground">
            {" · "}
            {t(`backups.panelRestore.move.kinds.${o.kind}`, { defaultValue: o.kind })}
            {" · "}
            {t(`backups.panelRestore.move.actions.${o.action}`, { defaultValue: o.action })}
          </span>
        </span>
        {o.error ? (
          <span className="text-destructive-fg text-xs break-words">{o.error}</span>
        ) : null}
        {(o.notes ?? []).map((n) => (
          <span key={n} className="text-muted-foreground text-xs wrap-anywhere">
            {n}
          </span>
        ))}
        {to ? (
          <TextLink to={to.to} className="self-start text-xs">
            {t(`backups.panelRestore.move.${to.label}`)}
          </TextLink>
        ) : null}
      </div>
    </li>
  );
}
