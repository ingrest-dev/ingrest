import { Fragment, useState } from "react";
import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import {
  ArrowRight,
  ArrowUp,
  ArrowUpRight,
  ChevronDown,
  ChevronUp,
  Play,
  RotateCw,
  Undo2,
} from "lucide-react";
import {
  applyPanelUpdate,
  rollbackComponent,
  rollbackPanelUpdate,
  rollbackWebServerImage,
  runOsAutoUpdates,
  updateComponent,
  updateWebServerImage,
  type UpdateItem,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import StatusBadge from "@/components/StatusBadge";
import { Dynamic } from "@/lib/dynamic";
import { useRouter } from "@/lib/nav";
import { Badge } from "@/components/kit/badge";
import { LinkButton } from "@/components/kit/link-button";
import { Spinner } from "@/components/kit/spinner";
import { TextLink } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatRelative } from "@/composables/datetime";
import { notifyAction, notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { tx } from "@/i18n";
import { GROUPS, itemIcon, itemLink, stateTone } from "./updates";
import { panelStart, trackPanel } from "./panelUpdate";

const PACKAGES_SHOWN = 30;

type Props = {
  items: UpdateItem[];
  filtered: boolean;
};

export default function UpdatesTable({ items, filtered }: Props) {
  const { t } = useTranslation();
  const router = useRouter();
  const qc = useQueryClient();
  const [busy, setBusy] = useState("");
  const [open, setOpen] = useState(false);
  const [rollback, setRollback] = useState<UpdateItem>();
  const groups = GROUPS.map((g) => ({ g, rows: items.filter((i) => i.group === g) })).filter(
    (g) => g.rows.length,
  );

  async function run(
    key: string,
    call: () => Promise<{ data: unknown }>,
    onStarted?: (job: string) => void,
  ) {
    setBusy(key);
    try {
      const { data } = await withSudo(call);
      const job =
        typeof data === "object" && data !== null && "job_id" in data ? String(data.job_id) : "";
      if (onStarted) onStarted(job);
      else if (job)
        notifyAction(t("updatesPage.started"), {
          label: t("updatesPage.jobLog"),
          onClick: () => void router.push(`/jobs/${job}`),
        });
      else notifySuccess(t("updatesPage.started"));
      void qc.invalidateQueries({ queryKey: ["updates"] });
      return true;
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
      return false;
    } finally {
      setBusy("");
    }
  }

  function watch(it: UpdateItem, jobId: string, startedAt?: string) {
    const from = it.current ?? "";
    trackPanel({ from, to: it.available ?? "", jobId, rollback: false, startedAt });
  }

  async function update(it: UpdateItem) {
    if (it.kind === "panel") {
      let startedAt: string | undefined;
      await run(
        it.key,
        async () => {
          startedAt = await panelStart();
          return applyPanelUpdate();
        },
        (job) => watch(it, job, startedAt),
      );
    } else if (it.kind === "edge") await run(it.key, () => updateWebServerImage());
    else if (it.kind === "component")
      await run(it.key, () => updateComponent({ path: { name: it.name } }));
    else if (it.kind === "os") await run(it.key, () => runOsAutoUpdates());
  }

  async function confirmRollback() {
    const it = rollback;
    if (!it) return;
    let startedAt: string | undefined;
    const ok =
      it.kind === "panel"
        ? await run(
            it.key,
            async () => {
              startedAt = await panelStart();
              return rollbackPanelUpdate();
            },
            () =>
              trackPanel({
                from: it.current ?? "",
                to: it.previous ?? "",
                rollback: true,
                startedAt,
              }),
          )
        : it.kind === "component"
          ? await run(it.key, () => rollbackComponent({ path: { name: it.name } }))
          : await run(it.key, () => rollbackWebServerImage());
    if (ok) setRollback(undefined);
  }

  function version(it: UpdateItem) {
    if (it.kind === "os") {
      const os = it.os;
      return (
        <div className="flex flex-col">
          <span>
            {os?.total
              ? t("updatesPage.packages", { count: os.total })
              : t("updatesPage.noPackages")}
          </span>
          {os?.total ? (
            <span className="text-muted-foreground">
              {t("updatesPage.securityCount", { count: os.security })}
            </span>
          ) : null}
        </div>
      );
    }
    if (it.available)
      return (
        <span className="flex flex-wrap items-center gap-1 font-mono">
          <span className="text-muted-foreground">{it.current}</span>
          <ArrowRight className="text-muted-foreground size-3" />
          <span>{it.available}</span>
          {it.rebuild ? (
            <span className="text-muted-foreground font-sans">{t("updatesPage.rebuilt")}</span>
          ) : null}
        </span>
      );
    return <span className="font-mono">{it.current}</span>;
  }

  function state(it: UpdateItem) {
    const label =
      it.state === "available" && it.security
        ? t("updatesPage.states.security")
        : tx(`updatesPage.states.${it.state}`);
    const note =
      it.state === "stuck"
        ? it.stuck?.error || t("updatesPage.stuckGuard")
        : it.error
          ? it.error
          : it.held
            ? t("updatesPage.held")
            : it.held_by
              ? t("updatesPage.heldByController", {
                  controller: it.held_by.controller,
                  version: it.held_by.version || t("updatesPage.olderRelease"),
                })
              : it.kind === "docker" && it.available
                ? t("updatesPage.dockerRestart")
                : it.os?.reboot_required
                  ? t("updatesPage.reboot")
                  : "";
    return (
      <div className="flex min-w-0 flex-col items-start gap-1">
        <StatusBadge tone={stateTone(it)}>{label}</StatusBadge>
        {note ? (
          <span
            className={
              it.state === "stuck" || it.error
                ? "text-destructive-fg line-clamp-2 break-words"
                : "text-muted-foreground"
            }
            title={note}
          >
            {note}
          </span>
        ) : null}
        {it.waiting_nodes ? (
          <span className="text-muted-foreground">
            {t("updatesPage.waitingNodes", { count: it.waiting_nodes })}
          </span>
        ) : null}
      </div>
    );
  }

  function actions(it: UpdateItem) {
    if (it.state === "running")
      return (
        <TableCell className="text-right">
          {it.kind === "panel" && it.job_id ? (
            <Button variant="outline" size="sm" onClick={() => watch(it, it.job_id ?? "")}>
              <Spinner />
              {t("updatesPage.actions.progress")}
            </Button>
          ) : (
            <Spinner />
          )}
        </TableCell>
      );
    const link = itemLink(it);
    const canUpdate = it.actions.includes("update");
    const inPlace =
      it.kind === "panel" || it.kind === "edge" || it.kind === "os" || it.kind === "component";
    return (
      <TableCell className="text-right">
        <div className="flex flex-wrap justify-end gap-1.5">
          {it.kind === "os" && it.os?.total ? (
            <Button variant="outline" size="sm" onClick={() => setOpen(!open)} aria-expanded={open}>
              {open ? <ChevronUp /> : <ChevronDown />}
              {open ? t("updatesPage.actions.collapse") : t("updatesPage.actions.details")}
            </Button>
          ) : null}
          {canUpdate && inPlace && it.kind !== "os" ? (
            <Button
              variant={it.security || it.state === "stuck" ? "default" : "outline"}
              size="sm"
              disabled={busy === it.key}
              onClick={() => void update(it)}
            >
              {busy === it.key ? (
                <Spinner swap />
              ) : it.state === "stuck" ? (
                <RotateCw />
              ) : (
                <ArrowUp />
              )}
              {it.state === "stuck"
                ? t("updatesPage.actions.retry")
                : t("updatesPage.actions.update")}
            </Button>
          ) : null}
          {canUpdate && !inPlace && link ? (
            <LinkButton variant="outline" size="sm" to={link}>
              <ArrowUpRight />
              {t("updatesPage.actions.open")}
            </LinkButton>
          ) : null}
          {it.actions.includes("rollback") && !canUpdate ? (
            <Button variant="outline" size="sm" onClick={() => setRollback(it)}>
              <Undo2 />
              {t("updatesPage.actions.rollback")}
            </Button>
          ) : null}
        </div>
      </TableCell>
    );
  }

  function packages(it: UpdateItem) {
    const list = it.os?.packages ?? [];
    const manual = it.os?.manager === "dnf" ? "dnf upgrade" : "apt-get update && apt-get upgrade";
    return (
      <TableRow className="hover:bg-transparent">
        <TableCell colSpan={4} className="px-4">
          <div className="flex flex-col gap-3 py-1">
            <div className="grid grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)_minmax(0,1fr)] gap-x-3 gap-y-1 font-mono">
              <span className="text-muted-foreground font-sans">
                {t("settings.updates.package")}
              </span>
              <span className="text-muted-foreground font-sans">
                {t("settings.updates.installed")}
              </span>
              <span className="text-muted-foreground font-sans">
                {t("settings.updates.available")}
              </span>
              {list.slice(0, PACKAGES_SHOWN).map((p) => (
                <Fragment key={p.name}>
                  <span className="flex min-w-0 items-center gap-1.5 break-all">
                    {p.name}
                    {p.security ? <Badge variant="warning">security</Badge> : null}
                  </span>
                  <span className="text-muted-foreground break-all">{p.from}</span>
                  <span className="break-all" title={p.source}>
                    {p.version}
                  </span>
                </Fragment>
              ))}
            </div>
            {list.length > PACKAGES_SHOWN ? (
              <span className="text-muted-foreground">
                {t("updatesPage.morePackages", { count: list.length - PACKAGES_SHOWN })}
              </span>
            ) : null}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-muted-foreground">
                {t("settings.updates.install")}{" "}
                <code className="bg-muted rounded px-1 font-mono">{manual}</code>{" "}
                <TextLink to="/terminal">{t("nav.terminal")}</TextLink>
              </span>
              {it.actions.includes("update") ? (
                <Button
                  variant="outline"
                  size="sm"
                  disabled={busy === it.key}
                  onClick={() => void update(it)}
                >
                  {busy === it.key ? <Spinner swap /> : <Play />}
                  {t("updatesPage.actions.runOs")}
                </Button>
              ) : it.os && !it.os.auto ? (
                <TextLink to="/updates?settings=policy">{t("updatesPage.autoOff")}</TextLink>
              ) : null}
            </div>
          </div>
        </TableCell>
      </TableRow>
    );
  }

  return (
    <>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{t("updatesPage.cols.object")}</TableHead>
            <TableHead>{t("updatesPage.cols.version")}</TableHead>
            <TableHead>{t("updatesPage.cols.state")}</TableHead>
            <TableHead>
              <span className="sr-only">{t("common.actions")}</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {groups.length === 0 ? (
            <TableRow className="hover:bg-transparent">
              <TableCell colSpan={4} className="px-4">
                <EmptyRow title={filtered ? undefined : t("updatesPage.allCurrent")}>
                  {filtered ? t("updatesPage.emptyFilter") : t("updatesPage.allCurrentHint")}
                </EmptyRow>
              </TableCell>
            </TableRow>
          ) : null}
          {groups.map(({ g, rows }) => (
            <Fragment key={g}>
              <TableRow className="hover:bg-transparent">
                <TableCell
                  colSpan={4}
                  className="bg-muted/50 text-muted-foreground px-4 text-xs font-medium"
                >
                  {tx(`updatesPage.groups.${g}`)}
                </TableCell>
              </TableRow>
              {rows.map((it) => (
                <Fragment key={it.key}>
                  <TableRow data-key={it.key}>
                    <TableCell>
                      <div className="flex min-w-0 items-center gap-2.5">
                        <Dynamic
                          is={itemIcon(it)}
                          className="text-muted-foreground size-4 shrink-0"
                        />
                        <div className="flex min-w-0 flex-col">
                          <span className="font-medium break-words">
                            {it.kind === "panel" || it.kind === "os" || it.kind === "docker"
                              ? tx(`updatesPage.names.${it.kind}`)
                              : it.name}
                          </span>
                          <span className="text-muted-foreground text-xs">
                            {sub(it)}
                            {it.checked_at && (it.kind === "panel" || it.kind === "os")
                              ? ` · ${t("settings.updates.checked", { when: formatRelative(it.checked_at) })}`
                              : ""}
                          </span>
                        </div>
                      </div>
                    </TableCell>
                    <TableCell>{version(it)}</TableCell>
                    <TableCell className="max-w-[320px]">{state(it)}</TableCell>
                    {actions(it)}
                  </TableRow>
                  {it.kind === "os" && open && it.os?.total ? packages(it) : null}
                </Fragment>
              ))}
            </Fragment>
          ))}
        </TableBody>
      </Table>
      <ConfirmDialog
        open={!!rollback}
        onOpenChange={(v) => {
          if (!v) setRollback(undefined);
        }}
        title={t("updatesPage.rollbackTitle", {
          name: rollback ? displayName(rollback) : "",
          version: rollback?.previous ?? "",
        })}
        message={
          rollback?.kind === "panel"
            ? t("updatesPage.rollbackPanel")
            : rollback?.kind === "component"
              ? t("updatesPage.rollbackComponent")
              : t("updatesPage.rollbackEdge")
        }
        action={t("updatesPage.actions.rollback")}
        busy={!!rollback && busy === rollback.key}
        onConfirm={() => void confirmRollback()}
      />
    </>
  );
}

function displayName(it: UpdateItem) {
  return it.kind === "panel" || it.kind === "os" || it.kind === "docker"
    ? tx(`updatesPage.names.${it.kind}`)
    : it.name;
}

function sub(it: UpdateItem) {
  if (it.kind === "component") return tx(`updatesPage.subs.${it.name}`);
  if (it.kind === "os") return it.os?.auto ? "unattended-upgrades" : (it.os?.manager ?? "");
  return tx(`updatesPage.subs.${it.kind}`);
}
