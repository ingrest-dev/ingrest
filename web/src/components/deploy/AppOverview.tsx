import { useId } from "react";
import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { ArrowRight, Box, GitBranch, Package } from "lucide-react";
import type { App, AppRelease } from "@/api/gen";
import KpiStrip from "@/components/KpiStrip";
import AppReleases from "@/components/deploy/AppReleases";
import {
  composeDir,
  formatMemory,
  isPrebuilt,
  releaseDuration,
  repoLabel,
} from "@/components/deploy/app";
import type { AppSection } from "@/components/deploy/editor";
import { Badge } from "@/components/kit/badge";
import { TextButton } from "@/components/kit/text-button";
import { Tile } from "@/components/kit/tile";
import { formatRelative } from "@/composables/datetime";

type Props = {
  app: App;
  releases: AppRelease[];
  pending: boolean;
  running: boolean;
  go: (s: AppSection) => void;
  onShowLog: (r: AppRelease) => void;
  onRollback?: (r: AppRelease) => void;
};
export default function AppOverview({
  app,
  releases,
  pending,
  running,
  go,
  onShowLog,
  onRollback,
}: Props) {
  const { t } = useTranslation();
  const id = useId();
  const s = app.spec;
  const prebuilt = isPrebuilt(s);
  const current = app.current;
  const latest = app.latest;
  const preview = !!app.preview;
  const limits = (cpu?: number, memory?: number) => {
    const parts = [cpu ? `${cpu} CPU` : "", formatMemory(memory)].filter(Boolean);
    return parts.length ? parts.join(" · ") : t("deploy.noLimit");
  };
  const builder =
    s.build.builder === "railpack"
      ? "Railpack"
      : s.build.builder === "dockerfile"
        ? "Dockerfile"
        : s.build.builder === "compose"
          ? ["Compose", s.build.compose, ...(s.build.profiles ?? [])].filter(Boolean).join(" · ")
          : s.build.builder === "image"
            ? t("deploy.form.builderImage")
            : `${t("deploy.kind.static")} · ${s.build.image ?? ""}`;
  const kpis = [
    {
      label: t("deploy.overview.state"),
      value: app.paused ? t("deploy.overview.paused") : t(`deploy.status.${app.status}`),
      sub: app.paused
        ? t("deploy.overview.pausedSub")
        : t(`deploy.triggerMode.${s.source.trigger ?? "manual"}`),
      tone:
        app.status === "failed"
          ? ("destructive" as const)
          : app.paused || app.container_state
            ? ("warning" as const)
            : app.status === "live"
              ? ("success" as const)
              : ("default" as const),
    },
    {
      label: t("deploy.overview.current"),
      value: current ? `#${current.seq}` : t("deploy.noReleases"),
      sub: current
        ? [current.commit?.slice(0, 7), formatRelative(current.created_at)]
            .filter(Boolean)
            .join(" · ")
        : undefined,
    },
    {
      label: t("deploy.overview.latest"),
      value: latest ? t(`deploy.releaseStatus.${latest.status}`) : t("deploy.noReleases"),
      sub: latest ? `#${latest.seq} · ${releaseDuration(latest)}` : undefined,
      tone: latest?.status === "failed" ? ("destructive" as const) : ("default" as const),
    },
    {
      label: t("deploy.cols.domain"),
      value: s.run.domain || t("deploy.noDomain"),
      sub: s.run.domain ? (s.run.tls ? "HTTPS" : "HTTP") : undefined,
    },
  ];
  const card = "hover:border-input min-w-0 gap-2 px-5 py-4 text-left transition-colors";
  const row = (k: string, v: string, mono = false) => (
    <span key={k} className="flex justify-between gap-2.5 text-xs">
      <span className="text-muted-foreground shrink-0">{k}</span>
      <span title={v} className={cn(["truncate", mono && "font-mono"])}>
        {v}
      </span>
    </span>
  );
  return (
    <>
      <KpiStrip items={kpis} />
      <div className="grid gap-4 lg:grid-cols-2">
        <Tile
          className={card}
          render={
            preview ? undefined : (
              <button
                type="button"
                aria-labelledby={`${id}-source`}
                onClick={() => {
                  go("source");
                }}
              />
            )
          }
        >
          <span className="flex items-center gap-2">
            {prebuilt ? (
              <Package className="text-muted-foreground size-4" />
            ) : (
              <GitBranch className="text-muted-foreground size-4" />
            )}
            <span id={`${id}-source`} className="flex-1 text-xs font-semibold">
              {t("deploy.sections.source")}
            </span>
            <Badge variant="secondary">
              {prebuilt ? t("deploy.form.originImage") : (s.source.provider ?? "git")}
            </Badge>
            {!preview && <ArrowRight className="text-muted-foreground/70 size-3.5" />}
          </span>
          {prebuilt
            ? row(t("deploy.fact.image"), s.build.image ?? "", true)
            : row(t("deploy.fact.repo"), repoLabel(s.source.url ?? ""), true)}
          {!prebuilt &&
            (app.preview
              ? row(
                  t("deploy.fact.branch"),
                  app.preview.base
                    ? `${app.preview.branch} → ${app.preview.base}`
                    : app.preview.branch,
                  true,
                )
              : row(
                  s.source.trigger === "tag" ? t("deploy.fact.tag") : t("deploy.fact.branch"),
                  s.source.branch ?? "",
                  true,
                ))}
          {app.preview
            ? row(t("deploy.preview.expires"), formatRelative(app.preview.expires_at))
            : row(
                t("deploy.fact.trigger"),
                t(`deploy.triggerMode.${s.source.trigger ?? "manual"}`),
              )}
        </Tile>
        <Tile
          className={card}
          render={
            preview ? undefined : (
              <button
                type="button"
                aria-labelledby={`${id}-run`}
                onClick={() => {
                  go("run");
                }}
              />
            )
          }
        >
          <span className="flex items-center gap-2">
            <Box className="text-muted-foreground size-4" />
            <span id={`${id}-run`} className="flex-1 text-xs font-semibold">
              {t("deploy.sections.run")}
            </span>
            <Badge variant="secondary">{t(`deploy.kind.${app.kind}`)}</Badge>
            {!preview && <ArrowRight className="text-muted-foreground/70 size-3.5" />}
          </span>
          {row(t("deploy.fact.builder"), builder)}
          {app.kind === "static"
            ? row(
                t("deploy.fact.resources"),
                `${t("deploy.buildRes")}: ${limits(s.build.cpu, s.build.memory)}`,
              )
            : row(t("deploy.fact.resources"), limits(s.run.cpu, s.run.memory))}
          {app.kind === "compose"
            ? row(t("deploy.fact.data"), `${composeDir(app)}/shared`, true)
            : app.kind === "container" && s.run.port
              ? row(t("deploy.form.port"), String(s.run.port), true)
              : null}
        </Tile>
      </div>
      <AppReleases
        app={app}
        items={releases}
        pending={pending}
        running={running}
        limit={3}
        title={t("deploy.overview.releases")}
        action={
          releases.length > 3 && (
            <span className="text-xs">
              <TextButton
                muted
                onClick={() => {
                  go("releases");
                }}
              >
                {t("deploy.overview.allReleases", { count: releases.length })}
              </TextButton>
            </span>
          )
        }
        onShowLog={onShowLog}
        onRollback={onRollback}
      />
    </>
  );
}
