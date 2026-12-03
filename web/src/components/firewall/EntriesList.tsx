import { useTranslation } from "react-i18next";
import { useState } from "react";
import FormActions from "@/components/FormActions";
import { useImmer } from "use-immer";
import { Dynamic } from "@/lib/dynamic";
import { LockOpen, ShieldAlert, Terminal, Trash2, User } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deleteFirewallEntry,
  listFirewallEntries,
  unbanFail2Ban,
  updateFirewallEntry,
  type Entry,
} from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { tx } from "@/i18n";
import { fail2banBans, fwTtls } from "./fw";

type Props = {
  set: "allowlist" | "blocklist";
};
export default function EntriesList({ set }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const key = ["firewall-entries", set];
  const list = useQuery({
    queryKey: key,
    queryFn: async () =>
      (
        await listFirewallEntries({
          path: {
            set: set,
          },
        })
      ).data.items,
  });
  const fail2ban = useQuery({
    ...queries.fail2ban(),
    enabled: set === "blocklist",
  });
  const sshBans = set === "blocklist" ? fail2banBans(fail2ban.data) : [];
  async function unban(jail: string, ip: string) {
    setBusy(`${jail}:${ip}`);
    try {
      await withSudo(() =>
        unbanFail2Ban({
          path: {
            jail,
            ip,
          },
        }),
      );
      notifySuccess(
        t("firewall.fail2ban.unbanned", {
          ip,
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["fail2ban"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  const editTtls = [
    {
      value: -1,
      label: t("firewall.ttl.keep"),
    },
    ...fwTtls(tx),
  ];
  const [busy, setBusy] = useState("");
  const [edit, setEdit] = useState<Entry | null>(null);
  const [editForm, updateEditForm] = useImmer({
    comment: "",
    ttl: -1,
  });
  const [editError, setEditError] = useState("");
  async function refresh() {
    await qc.invalidateQueries({
      queryKey: key,
    });
    await qc.invalidateQueries({
      queryKey: ["firewall-exposure"],
    });
  }
  async function remove(e: Entry) {
    setBusy(e.id);
    try {
      await withSudo(() =>
        deleteFirewallEntry({
          path: {
            set: set,
            id: e.id,
          },
        }),
      );
      notifySuccess(
        t(`firewall.sets.${set}Removed`, {
          cidr: e.cidr,
        }),
      );
      await refresh();
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  function openEdit(e: Entry) {
    setEdit(e);
    updateEditForm((d) => {
      Object.assign(d, {
        comment: e.comment,
        ttl: -1,
      });
    });
    setEditError("");
  }
  async function saveEdit() {
    const e = edit;
    if (!e) return;
    setBusy("edit");
    setEditError("");
    try {
      await withSudo(() =>
        updateFirewallEntry({
          path: {
            set: set,
            id: e.id,
          },
          body: {
            comment: editForm.comment.trim(),
            ttl: editForm.ttl < 0 ? undefined : editForm.ttl,
          },
        }),
      );
      notifySuccess(t("common.saved"));
      setEdit(null);
      await refresh();
    } catch (err) {
      setEditError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      <ListCard
        title={`${t(`firewall.sets.${set}Title`)} · ${list.data ? list.data.length + sshBans.length : "…"}`}
        description={t(`firewall.sets.${set}Hint`)}
      >
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="w-48">{t("firewall.sets.cols.address")}</TableHead>
              <TableHead>{t("firewall.sets.cols.reason")}</TableHead>
              <TableHead className="hidden w-36 sm:table-cell">
                {t("firewall.sets.cols.expires")}
              </TableHead>
              <TableHead className="w-12" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              <TableRow>
                <TableCell colSpan={4}>
                  <Skeleton className="h-9" />
                </TableCell>
              </TableRow>
            ) : list.isError ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={4} className="text-destructive-fg">
                  {describeError(list.error)}
                </TableCell>
              </TableRow>
            ) : (
              <>
                {list.data.map((e) => (
                  <TableRow
                    key={e.id}
                    onActivate={() => {
                      openEdit(e);
                    }}
                    className="cursor-pointer"
                  >
                    <TableCell className="font-mono text-xs font-medium whitespace-nowrap">
                      {e.cidr}
                    </TableCell>
                    <TableCell className="w-full max-w-0">
                      <span className="flex min-w-0 items-center gap-1.5 text-xs">
                        <Dynamic
                          is={e.source === "manual" ? User : ShieldAlert}
                          className="text-muted-foreground size-3.5 shrink-0"
                        />
                        <span className="text-foreground/90 truncate">
                          {e.comment ||
                            tx(`firewall.origins.${e.source}`, { defaultValue: e.source })}
                        </span>
                      </span>
                    </TableCell>
                    <TableCell
                      title={e.expires_at ? formatDate(e.expires_at) : undefined}
                      className="text-muted-foreground hidden text-xs whitespace-nowrap sm:table-cell"
                    >
                      {e.expires_at ? formatRelative(e.expires_at) : t("firewall.ttl.forever")}
                    </TableCell>
                    <TableCell
                      onClick={(ev) => {
                        ev.stopPropagation();
                      }}
                    >
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        disabled={busy === e.id}
                        aria-label={t(`firewall.sets.${set}Remove`)}
                        title={t(`firewall.sets.${set}Remove`)}
                        onClick={() => {
                          void remove(e);
                        }}
                      >
                        {busy === e.id ? <Spinner swap /> : <Trash2 />}
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
                {sshBans.map((b) => (
                  <TableRow key={`${b.jail}:${b.ip}`}>
                    <TableCell className="font-mono text-xs font-medium whitespace-nowrap">
                      {b.ip}
                    </TableCell>
                    <TableCell className="w-full max-w-0">
                      <span className="flex min-w-0 items-center gap-1.5 text-xs">
                        <Terminal className="text-muted-foreground size-3.5 shrink-0" />
                        <span className="text-foreground/90 truncate">
                          {t("firewall.origins.fail2ban")}
                        </span>
                        <Badge variant="outline">{t("firewall.sets.sshOnly")}</Badge>
                      </span>
                    </TableCell>
                    <TableCell
                      title={b.until ? formatDate(b.until) : undefined}
                      className="text-muted-foreground hidden text-xs whitespace-nowrap sm:table-cell"
                    >
                      {b.until ? formatRelative(b.until) : ""}
                    </TableCell>
                    <TableCell>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        disabled={busy === `${b.jail}:${b.ip}`}
                        aria-label={t("firewall.fail2ban.unban")}
                        title={t("firewall.fail2ban.unban")}
                        onClick={() => {
                          void unban(b.jail, b.ip);
                        }}
                      >
                        {busy === `${b.jail}:${b.ip}` ? <Spinner swap /> : <LockOpen />}
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
                {!list.data?.length && !sshBans.length ? (
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={4} className="p-0">
                      <EmptyRow>{t(`firewall.sets.${set}Empty`)}</EmptyRow>
                    </TableCell>
                  </TableRow>
                ) : null}
              </>
            )}
          </TableBody>
        </Table>
      </ListCard>
      <Dialog
        open={!!edit}
        onOpenChange={(v) => {
          if (!v) setEdit(null);
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="font-mono">{edit?.cidr}</DialogTitle>
            <DialogDescription>
              {edit?.expires_at
                ? t("firewall.sets.expires", {
                    at: formatDate(edit.expires_at),
                  })
                : t("firewall.sets.permanent")}
            </DialogDescription>
          </DialogHeader>
          <form
            id="fw-entry"
            onSubmit={(e) => {
              e.preventDefault();
              void saveEdit();
            }}
          >
            <FieldGroup className="gap-4">
              <Field>
                <FieldLabel htmlFor="fw-entry-comment">{t("firewall.comment")}</FieldLabel>
                <Input
                  id="fw-entry-comment"
                  value={editForm.comment}
                  onChange={(e) =>
                    updateEditForm((d) => {
                      d.comment = e.target.value;
                    })
                  }
                  maxLength={128}
                />
              </Field>
              <Field>
                <FieldLabel>{t("firewall.ttl.label")}</FieldLabel>
                <div>
                  <SegmentedControl
                    value={editForm.ttl}
                    onValueChange={(v) =>
                      updateEditForm((d) => {
                        d.ttl = v;
                      })
                    }
                    options={editTtls}
                  />
                </div>
              </Field>
              {editError ? <FieldError>{editError}</FieldError> : null}
            </FieldGroup>
          </form>
          <DialogFooter>
            <FormActions form="fw-entry" busy={busy === "edit"} onCancel={() => setEdit(null)}>
              {t("common.save")}
            </FormActions>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
