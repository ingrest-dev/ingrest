import { useTranslation } from "react-i18next";
import { useImperativeHandle, useState, type Ref } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { ClockAlert, Info, KeyRound, Pencil, RefreshCw, Trash2, UserRound } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  dropPgRole,
  rotatePgPassword,
  type PgCredentials,
  type PgInstance,
  type PgLinkUpdate,
  type PgRole,
} from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ConfirmDialog from "@/components/ConfirmDialog";
import { Badge } from "@/components/kit/badge";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyWarning } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import PgLinkChips from "./PgLinkChips";
import PgRoleDialog from "./PgRoleDialog";
import PgSecretDialog from "./PgSecretDialog";
import { daysSince, staleDays } from "./pg";
import SkeletonRows from "@/components/SkeletonRows";

export type PgRolesHandle = { create: () => void };
type Props = {
  instance: PgInstance;
  ref?: Ref<PgRolesHandle>;
};
export default function PgRoles({ instance, ref }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const online = instance.state === "running";
  const roles = useQuery({
    ...queries.pgRoles(id),
    enabled: online,
  });
  const dbs = useQuery({
    ...queries.pgDatabases(id),
    enabled: online,
  });
  const links = useQuery(queries.pgLinks(id));
  const items = roles.data ?? [];
  const users = (role: string) =>
    (links.data ?? []).filter((l) => l.role === role && l.kind !== "backup");
  function attrs(r: PgRole) {
    const out: string[] = [];
    if (r.superuser) out.push("superuser");
    else if (r.login) out.push("login");
    else out.push("nologin");
    if (!r.superuser && r.createdb) out.push("createdb");
    if (!r.superuser && r.createrole) out.push("createrole");
    if (r.member_of.includes("pg_read_all_data")) out.push("read-only");
    if (r.connects.length)
      out.push(
        t("postgres.roles.access", {
          names: r.connects.join(", "),
        }),
      );
    if (r.connection_limit >= 0) out.push(t("postgres.roles.limit", { n: r.connection_limit }));
    return out;
  }
  function stale(r: PgRole) {
    return r.managed && r.login && (daysSince(r.rotated_at) ?? 0) > staleDays;
  }
  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<PgRole | null>(null);
  function openForm(r: PgRole | null) {
    setEditing(r);
    setFormOpen(true);
  }
  useImperativeHandle(ref, () => ({ create: () => openForm(null) }));
  const [secret, updateSecret] = useImmer({
    open: false,
    title: "",
    role: "",
    password: "",
    updates: [] as PgLinkUpdate[],
  });
  function created(c: PgCredentials) {
    if (c.warning) notifyWarning(c.warning);
    void qc.invalidateQueries({
      queryKey: ["pg-roles", id],
    });
    if (c.password)
      updateSecret({
        open: true,
        title: t("postgres.roles.createdTitle", {
          name: c.role,
        }),
        role: c.role,
        password: c.password,
        updates: [],
      });
  }
  const [rotating, setRotating] = useState("");
  const [rotate, updateRotate] = useImmer({
    open: false,
    role: "",
    error: "",
  });
  async function doRotate() {
    const role = rotate.role;
    setRotating(role);
    updateRotate((d) => {
      d.error = "";
    });
    try {
      const { data } = await withSudo(() =>
        rotatePgPassword({
          path: {
            id: id,
            role,
          },
        }),
      );
      updateRotate((d) => {
        d.open = false;
      });
      void qc.invalidateQueries({
        queryKey: ["pg-roles", id],
      });
      void qc.invalidateQueries({
        queryKey: ["apps"],
      });
      updateSecret({
        open: true,
        title: t("postgres.roles.rotatedTitle", {
          name: role,
        }),
        role,
        password: data.password,
        updates: data.updates,
      });
    } catch (err) {
      updateRotate((d) => {
        d.error = describeError(err);
      });
    } finally {
      setRotating("");
    }
  }
  const [drop, updateDrop] = useImmer({
    open: false,
    role: "",
    error: "",
    busy: false,
  });
  async function doDrop() {
    updateDrop((d) => {
      d.busy = true;
    });
    updateDrop((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        dropPgRole({
          path: {
            id: id,
            role: drop.role,
          },
        }),
      );
      updateDrop((d) => {
        d.open = false;
      });
      void qc.invalidateQueries({
        queryKey: ["pg-roles", id],
      });
    } catch (err) {
      updateDrop((d) => {
        d.error = describeError(err);
      });
    } finally {
      updateDrop((d) => {
        d.busy = false;
      });
    }
  }
  return (
    <>
      {roles.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(roles.error)}</ErrorAlert>
      ) : null}
      {roles.isPending && online ? (
        <SkeletonRows className="p-4" row="h-9" />
      ) : !items.length ? (
        <EmptyRow>
          {online
            ? t("postgres.roles.empty")
            : `${t("postgres.offline")}. ${t("postgres.offlineHint")}`}
        </EmptyRow>
      ) : (
        <>
          <div className="divide-accent divide-y">
            {items.map((r) => (
              <div key={r.name} className="flex flex-wrap items-center gap-x-3 gap-y-1.5 px-4 py-3">
                <UserRound className="text-muted-foreground size-4 shrink-0" />
                <span className="w-[160px] min-w-0 truncate font-mono text-xs font-medium">
                  {r.name}
                </span>
                <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
                  {attrs(r).map((a) => (
                    <Badge key={a} variant="secondary">
                      {a}
                    </Badge>
                  ))}
                  {r.owns.length ? (
                    <span className="text-muted-foreground text-xs">
                      {"→ "}
                      {r.owns.join(", ")}
                    </span>
                  ) : null}
                  {users(r.name).length ? <PgLinkChips links={users(r.name)} /> : null}
                </div>
                {r.login ? (
                  <span
                    title={r.rotated_at ? formatDate(r.rotated_at) : undefined}
                    className={cn([
                      "inline-flex items-center gap-1 text-xs whitespace-nowrap",
                      stale(r) ? "text-warning-fg" : "text-muted-foreground",
                    ])}
                  >
                    {stale(r) ? <ClockAlert className="size-3" /> : null}
                    {!r.managed
                      ? t("postgres.roles.unmanaged")
                      : r.rotated_at
                        ? t("postgres.roles.password", {
                            when: formatRelative(r.rotated_at),
                          })
                        : t("postgres.roles.passwordInitial")}
                  </span>
                ) : null}
                <div className="flex items-center gap-1">
                  {r.login ? (
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={rotating === r.name}
                      onClick={() => {
                        updateRotate({
                          open: true,
                          role: r.name,
                          error: "",
                        });
                      }}
                    >
                      {rotating === r.name ? <Spinner swap /> : <KeyRound />}
                      {t("postgres.roles.rotate")}
                    </Button>
                  ) : null}
                  <DropdownMenu>
                    <ActionsTrigger />
                    <DropdownMenuContent align="end">
                      <DropdownMenuItem
                        disabled={r.superuser}
                        onClick={() => {
                          openForm(r);
                        }}
                      >
                        <Pencil />
                        {t("common.edit")}
                      </DropdownMenuItem>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem
                        variant="destructive"
                        disabled={r.superuser || r.name === instance.user}
                        onClick={() => {
                          updateDrop({
                            open: true,
                            role: r.name,
                            error: "",
                            busy: false,
                          });
                        }}
                      >
                        <Trash2 />
                        {t("common.delete")}
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                </div>
              </div>
            ))}
          </div>
          <div className="text-muted-foreground flex items-start gap-1.5 border-t px-4 py-3 text-sm">
            <Info className="mt-0.5 size-3 shrink-0" />
            {t("postgres.roles.footnote", { n: staleDays })}
          </div>
        </>
      )}
      <PgRoleDialog
        open={formOpen}
        onOpenChange={setFormOpen}
        instanceId={id}
        role={editing}
        databases={dbs.data ?? []}
        onCreated={created}
      />
      <PgSecretDialog
        open={secret.open}
        onOpenChange={(v) =>
          updateSecret((d) => {
            d.open = v;
          })
        }
        title={secret.title}
        role={secret.role}
        password={secret.password}
        updates={secret.updates}
      />
      <ConfirmDialog
        open={rotate.open}
        onOpenChange={(v) =>
          updateRotate((d) => {
            d.open = v;
          })
        }
        destructive={false}
        title={t("postgres.roles.rotateTitle", {
          name: rotate.role,
        })}
        message={
          users(rotate.role).length
            ? t("postgres.roles.rotateLinked")
            : t("postgres.roles.rotateWarn")
        }
        items={users(rotate.role).map((l) => ({
          icon: RefreshCw,
          text: l.name,
        }))}
        action={t("postgres.roles.rotate")}
        busy={!!rotating}
        error={rotate.error}
        onConfirm={doRotate}
      />
      <ConfirmDialog
        open={drop.open}
        onOpenChange={(v) =>
          updateDrop((d) => {
            d.open = v;
          })
        }
        title={t("postgres.roles.dropTitle", {
          name: drop.role,
        })}
        message={t("postgres.roles.dropWarn")}
        busy={drop.busy}
        error={drop.error}
        onConfirm={doDrop}
      />
    </>
  );
}
