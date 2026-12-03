import EmptyRow from "@/components/EmptyRow";
import { TextButton } from "@/components/kit/text-button";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Dynamic } from "@/lib/dynamic";
import { RotateCcw, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  deleteTrashItem,
  emptyTrash,
  listTrash,
  restoreTrashItem,
  type TrashItem,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import { fileIcon, formatSize, parentPath } from "@/components/files/files";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

type Props = { onOpen?: (dir: string) => void };
export default function TrashView({ onOpen }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const trash = useQuery({
    queryKey: ["files", "trash"],
    queryFn: async () => (await listTrash()).data,
  });
  const items = trash.data?.items ?? [];
  const total = items.reduce((n, i) => n + i.size, 0);
  const [busy, setBusy] = useState("");
  const [purgeItem, setPurgeItem] = useState<TrashItem>();
  const [purgeOpen, setPurgeOpen] = useState(false);
  const [emptyOpen, setEmptyOpen] = useState(false);
  const [emptyError, setEmptyError] = useState("");
  async function restore(item: TrashItem) {
    setBusy(item.id);
    try {
      await withSudo(() =>
        restoreTrashItem({
          path: {
            id: item.id,
          },
        }),
      );
      notifySuccess(
        t("files.trash.restored", {
          path: item.path,
        }),
      );
      void qc.invalidateQueries({
        queryKey: ["files"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  async function purge() {
    const item = purgeItem;
    if (!item) return;
    setBusy(item.id);
    try {
      await deleteTrashItem({
        path: {
          id: item.id,
        },
      });
      setPurgeOpen(false);
      void qc.invalidateQueries({
        queryKey: ["files", "trash"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  async function empty() {
    setBusy("all");
    setEmptyError("");
    try {
      await emptyTrash();
      setEmptyOpen(false);
      void qc.invalidateQueries({
        queryKey: ["files", "trash"],
      });
    } catch (err) {
      setEmptyError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex h-13 shrink-0 items-center gap-2 border-b px-4">
        <Trash2 className="text-muted-foreground size-4" />
        <span className="flex-1 text-sm font-medium">{t("files.trash.title")}</span>
        <Button
          variant="outline"
          disabled={!items.length}
          onClick={() => {
            setEmptyOpen(true);
          }}
        >
          <Trash2 />
          {t("files.trash.empty")}
        </Button>
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        <table className="w-full min-w-[640px] border-collapse">
          <thead className="bg-background sticky top-0 z-[1]">
            <tr className="bg-muted/50 border-b">
              <th className="text-muted-foreground h-9 w-[40%] pr-2 pl-4 text-left text-xs font-medium">
                {t("files.col.name")}
              </th>
              <th className="text-muted-foreground px-2 text-left text-xs font-medium">
                {t("files.trash.from")}
              </th>
              <th className="text-muted-foreground px-2 text-right text-xs font-medium">
                {t("files.col.size")}
              </th>
              <th className="text-muted-foreground px-2 text-left text-xs font-medium">
                {t("files.trash.deleted")}
              </th>
              <th className="w-24 pr-4" />
            </tr>
          </thead>
          <tbody>
            {trash.isPending
              ? Array.from({ length: 4 }, (_, i) => i + 1).map((i) => (
                  <tr key={i} className="border-b">
                    <td colSpan={5} className="px-4 py-2">
                      <Skeleton className="h-5" />
                    </td>
                  </tr>
                ))
              : null}
            {items.map((item) => (
              <tr key={item.id} className="group hover:bg-muted/40 border-accent border-b">
                <td className="py-1.75 pr-2 pl-4">
                  <div className="flex min-w-0 items-center gap-2.5">
                    <Dynamic
                      is={fileIcon(item)}
                      className="text-muted-foreground size-4 shrink-0"
                    />
                    <span className="truncate text-xs">{item.name}</span>
                  </div>
                </td>
                <td className="max-w-[280px] px-2 py-1.75 text-xs">
                  <TextButton
                    muted
                    onClick={() => {
                      onOpen?.(parentPath(item.path));
                    }}
                    className="block max-w-full truncate font-mono"
                  >
                    {parentPath(item.path)}
                  </TextButton>
                </td>
                <td className="text-muted-foreground px-2 py-1.75 text-right text-xs whitespace-nowrap tabular-nums">
                  {formatSize(item.size)}
                </td>
                <td
                  title={t("files.trash.expires", {
                    when: formatRelative(item.expires_at),
                  })}
                  className="text-muted-foreground px-2 py-1.75 text-xs whitespace-nowrap"
                >
                  {formatRelative(item.deleted_at)}
                  {" · "}
                  {item.actor}
                </td>
                <td className="py-1.25 pr-3 text-right whitespace-nowrap">
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={!!busy}
                    onClick={() => {
                      void restore(item);
                    }}
                  >
                    {busy === item.id ? <Spinner swap /> : <RotateCcw />}
                    {t("files.trash.restore")}
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon"
                    aria-label={t("files.trash.purge")}
                    onClick={() => {
                      setPurgeItem(item);
                      setPurgeOpen(true);
                    }}
                  >
                    <Trash2 />
                  </Button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {trash.isSuccess && !items.length ? (
          <EmptyRow className="py-12">{t("files.trash.none")}</EmptyRow>
        ) : null}
      </div>
      <div className="text-muted-foreground flex h-8 shrink-0 items-center gap-4 border-t px-4 text-xs">
        <span>
          {t("files.count", { count: items.length })}
          {" · "}
          {formatSize(total)}
        </span>
        <span className="ml-auto">{t("files.trashNote")}</span>
      </div>
      <ConfirmDialog
        open={purgeOpen}
        onOpenChange={setPurgeOpen}
        title={t("files.trash.purgeTitle", {
          name: purgeItem?.name ?? "",
        })}
        message={t("files.trash.purgeText")}
        action={t("files.trash.purge")}
        busy={!!busy}
        onConfirm={purge}
      />
      <ConfirmDialog
        open={emptyOpen}
        onOpenChange={setEmptyOpen}
        title={t("files.trash.emptyTitle")}
        message={t("files.trash.emptyText", { n: items.length, size: formatSize(total) })}
        action={t("files.trash.empty")}
        busy={busy === "all"}
        error={emptyError}
        onConfirm={empty}
      />
    </div>
  );
}
