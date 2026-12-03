import { useTranslation } from "react-i18next";
import { useState } from "react";
import FormActions from "@/components/FormActions";
import { KeyRound, Plus, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { addSshKey, deleteSshKey, listSshKeys, listSshUsers, type Key } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import SearchSelect from "@/components/SearchSelect";
import { Badge } from "@/components/kit/badge";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Button } from "@/components/ui/button";
import { FieldError } from "@/components/ui/field";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

type Props = Record<string, never>;
export default function SshKeys(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const users = useQuery({
    queryKey: ["ssh-users"],
    queryFn: async () => (await listSshUsers()).data.items,
  });
  const userOptions = (users.data ?? []).map((u) => ({
    value: u.name,
    label: u.name,
    hint: String(u.keys),
  }));
  const [busy, setBusy] = useState("");
  const [user, setUser] = useState("root");
  const [newKey, setNewKey] = useState("");
  const [keyError, setKeyError] = useState("");
  const [toDelete, setToDelete] = useState<Key | null>(null);
  const [addOpen, setAddOpen] = useState(false);
  function openAdd() {
    setNewKey("");
    setKeyError("");
    setAddOpen(true);
  }
  const keys = useQuery({
    queryKey: ["ssh-keys", user],
    queryFn: async () =>
      (
        await listSshKeys({
          path: {
            user: user,
          },
        })
      ).data.items,
    enabled: !!user,
  });
  async function refreshKeys() {
    await qc.invalidateQueries({
      queryKey: ["ssh-keys"],
    });
    await qc.invalidateQueries({
      queryKey: ["ssh-users"],
    });
  }
  async function add() {
    setBusy("key");
    setKeyError("");
    try {
      await withSudo(() =>
        addSshKey({
          path: {
            user: user,
          },
          body: {
            key: newKey.trim(),
          },
        }),
      );
      setNewKey("");
      setAddOpen(false);
      notifySuccess(t("ssh.keyAdded"));
      await refreshKeys();
    } catch (err) {
      setKeyError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  async function remove() {
    if (!toDelete) return;
    setBusy("delete");
    try {
      await withSudo(() =>
        deleteSshKey({
          path: {
            user: user,
            id: toDelete!.id,
          },
        }),
      );
      setToDelete(null);
      notifySuccess(t("common.deleted"));
      await refreshKeys();
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      <ListCard
        description={t("ssh.keysHint")}
        title={<>{t("ssh.keys")}</>}
        action={
          <>
            <SearchSelect
              value={user}
              onValueChange={setUser}
              options={userOptions}
              aria-label={t("ssh.user")}
              className="w-28 sm:w-40"
            />
            <Button variant="outline" disabled={!user} onClick={openAdd}>
              <Plus />
              {t("ssh.addShort")}
            </Button>
          </>
        }
      >
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>{t("ssh.cols.key")}</TableHead>
              <TableHead className="hidden md:table-cell">{t("ssh.cols.fingerprint")}</TableHead>
              <TableHead className="w-12" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {keys.isPending ? (
              <TableRow>
                <TableCell colSpan={3}>
                  <Skeleton className="h-9" />
                </TableCell>
              </TableRow>
            ) : keys.error ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={3} className="text-destructive-fg">
                  {describeError(keys.error)}
                </TableCell>
              </TableRow>
            ) : (
              <>
                {keys.data.map((k) => (
                  <TableRow key={k.id}>
                    <TableCell className="max-w-0 w-full md:w-auto md:max-w-none">
                      <span className="flex min-w-0 flex-col gap-0.5">
                        <span className="flex min-w-0 items-center gap-2 text-sm font-medium">
                          <KeyRound className="text-muted-foreground size-3.5 shrink-0" />
                          <span className="truncate">{k.comment || k.type}</span>
                          <Badge variant="outline">{k.type}</Badge>
                        </span>
                        {k.options ? (
                          <span className="text-muted-foreground truncate font-mono text-xs">
                            {k.options}
                          </span>
                        ) : null}
                        <span className="text-muted-foreground truncate font-mono text-xs md:hidden">
                          {k.fingerprint}
                        </span>
                      </span>
                    </TableCell>
                    <TableCell className="text-muted-foreground hidden font-mono text-xs md:table-cell">
                      {k.fingerprint}
                    </TableCell>
                    <TableCell>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("common.delete")}
                        onClick={() => {
                          setToDelete(k);
                        }}
                      >
                        <Trash2 />
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
                {!keys.data?.length ? (
                  <TableRow className="hover:bg-transparent">
                    <TableCell colSpan={3} className="p-0">
                      <EmptyRow>{t("ssh.noKeys")}</EmptyRow>
                    </TableCell>
                  </TableRow>
                ) : null}
              </>
            )}
          </TableBody>
        </Table>
      </ListCard>
      <Dialog open={addOpen} onOpenChange={setAddOpen}>
        <DialogContent className="sm:max-w-[560px]">
          <DialogHeader>
            <DialogTitle>{t("ssh.addKey")}</DialogTitle>
            <DialogDescription>
              {t("ssh.addKeyHint", {
                user,
              })}
            </DialogDescription>
          </DialogHeader>
          <form
            id="ssh-key"
            onSubmit={(e) => {
              e.preventDefault();
              void add();
            }}
            className="flex flex-col gap-2"
          >
            <Textarea
              className="font-mono"
              value={newKey}
              onChange={(e) => setNewKey(e.target.value)}
              rows={4}
              required
              spellCheck="false"
              placeholder="ssh-ed25519 AAAA… user@host"
              aria-invalid={!!keyError}
            />
            {keyError ? <FieldError>{keyError}</FieldError> : null}
          </form>
          <DialogFooter>
            <FormActions
              form="ssh-key"
              busy={busy === "key"}
              disabled={!newKey.trim()}
              onCancel={() => setAddOpen(false)}
            >
              {t("ssh.addKey")}
            </FormActions>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={!!toDelete}
        busy={busy === "delete"}
        title={t("ssh.deleteTitle")}
        message={t("ssh.deleteConfirm", {
          name: toDelete?.comment || toDelete?.fingerprint || "",
          user,
        })}
        action={t("common.delete")}
        onOpenChange={(v) => {
          if (!v) setToDelete(null);
        }}
        onConfirm={remove}
      />
    </>
  );
}
