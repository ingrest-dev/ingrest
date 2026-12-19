import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ChevronRight, Download, File, FileQuestion, Folder, Link2 } from "lucide-react";
import {
  listBackupSnapshotFiles,
  type BackupFileEntry,
  type BackupItem,
  type BackupSet,
} from "@/api/gen";
import { ApiError } from "@/api/http";
import EmptyRow from "@/components/EmptyRow";
import SkeletonRows from "@/components/SkeletonRows";
import { formatBytes } from "@/components/containers/ctr";
import { ErrorAlert } from "@/components/kit/alert";
import { RowButton } from "@/components/kit/row-button";
import { SheetBody } from "@/components/kit/sheet-layout";
import { SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/kit/sheet";
import { TextButton } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { formatServerTime } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { Dynamic } from "@/lib/dynamic";
import { downloadBackup } from "./download";
import { coveredBy, itemTitle, joinRel, togglePath } from "./restore";

const icons: Record<BackupFileEntry["type"], typeof File> = {
  dir: Folder,
  file: File,
  symlink: Link2,
  other: FileQuestion,
};

type Props = {
  set: BackupSet;
  storage: string;
  snapshot: string;
  at?: string;
  item: BackupItem;
  picked: string[];
  onPick: (next: string[]) => void;
  onDone: () => void;
};
export default function RestoreFiles({
  set,
  storage,
  snapshot,
  at,
  item,
  picked,
  onPick,
  onDone,
}: Props) {
  const { t } = useTranslation();
  const [dir, setDir] = useState("");
  const files = useQuery({
    queryKey: ["backup-files", set.id, storage, snapshot, item.key, dir, at],
    queryFn: async () =>
      (
        await withSudo(() =>
          listBackupSnapshotFiles({
            path: { id: set.id, snapshot },
            query: { storage, item: item.key, path: dir || undefined, at },
          }),
        )
      ).data,
    staleTime: Infinity,
    retry: false,
  });
  const parts = dir ? dir.split("/") : [];
  const title = itemTitle(item);
  const entries = files.data?.entries ?? [];
  return (
    <>
      <SheetHeader>
        <SheetTitle>{t("backups.restore.files.title")}</SheetTitle>
        <SheetDescription>
          {t("backups.restore.files.hint", { item: title.detail || title.title })}
        </SheetDescription>
      </SheetHeader>
      <SheetBody>
        <nav
          aria-label={t("backups.restore.files.title")}
          className="flex flex-wrap items-center gap-1 border-b px-5 py-2.5 text-sm"
        >
          <TextButton muted={!!dir} onClick={() => setDir("")}>
            {t("backups.restore.files.root")}
          </TextButton>
          {parts.map((p, i) => (
            <span key={parts.slice(0, i + 1).join("/")} className="flex items-center gap-1">
              <ChevronRight className="text-muted-foreground size-3.5" />
              <TextButton
                muted={i < parts.length - 1}
                className="font-mono break-all"
                onClick={() => setDir(parts.slice(0, i + 1).join("/"))}
              >
                {p}
              </TextButton>
            </span>
          ))}
        </nav>
        {set.spec.format === "archive" ? (
          <p className="text-muted-foreground border-b px-5 py-2.5 text-sm">
            {t("backups.restore.files.archive")}
          </p>
        ) : null}
        {files.isPending ? (
          <SkeletonRows count={6} className="gap-2 p-5" row="h-8" />
        ) : files.isError ? (
          <div className="flex flex-col items-start gap-3 p-5">
            <ErrorAlert>
              {files.error instanceof ApiError && [404, 405].includes(files.error.status)
                ? t("backups.restore.files.unsupported")
                : describeError(files.error)}
            </ErrorAlert>
            {isSudoCanceled(files.error) ? (
              <Button variant="outline" onClick={() => void files.refetch()}>
                {t("backups.restore.plan.sudoAction")}
              </Button>
            ) : null}
          </div>
        ) : !entries.length ? (
          <EmptyRow>{t("backups.restore.files.empty")}</EmptyRow>
        ) : (
          <ul className="divide-y">
            {entries.map((e) => {
              const rel = joinRel(dir, e.name);
              const parent = coveredBy(picked, rel);
              const checked = !!parent || picked.includes(rel);
              return (
                <li key={e.name} className="flex min-w-0 items-center gap-3 px-5 py-1.5">
                  <Checkbox
                    aria-label={e.name}
                    checked={checked}
                    disabled={!!parent}
                    title={parent ? t("backups.restore.files.covered", { parent }) : undefined}
                    onCheckedChange={() => onPick(togglePath(picked, rel))}
                  />
                  <Dynamic is={icons[e.type]} className="text-muted-foreground size-4 shrink-0" />
                  {e.type === "dir" ? (
                    <RowButton
                      aria-label={t("backups.restore.files.open", { name: e.name })}
                      className="flex min-w-0 flex-1 items-center gap-1 rounded-sm py-1 font-mono text-sm break-all"
                      onClick={() => setDir(rel)}
                    >
                      {e.name}
                      <ChevronRight className="text-muted-foreground size-3.5 shrink-0" />
                    </RowButton>
                  ) : (
                    <span className="min-w-0 flex-1 py-1 font-mono text-sm break-all">
                      {e.name}
                    </span>
                  )}
                  <span className="text-muted-foreground shrink-0 text-xs tabular-nums max-sm:hidden">
                    {e.type === "file" ? `${formatBytes(e.size)} · ` : ""}
                    {formatServerTime(e.mtime)}
                  </span>
                  {e.type === "dir" || e.type === "file" ? (
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("backups.restore.files.download", { name: e.name })}
                      onClick={() =>
                        void downloadBackup({
                          set: set.id,
                          storage,
                          snapshot,
                          item: item.key,
                          at,
                          path: rel,
                        })
                      }
                    >
                      <Download />
                    </Button>
                  ) : null}
                </li>
              );
            })}
          </ul>
        )}
        {files.data?.truncated ? (
          <p className="text-muted-foreground border-t px-5 py-2.5 text-sm">
            {t("backups.restore.files.truncated")}
          </p>
        ) : null}
        {files.data?.skipped ? (
          <p className="text-muted-foreground border-t px-5 py-2.5 text-sm">
            {t("backups.restore.files.skipped", { count: files.data.skipped })}
          </p>
        ) : null}
      </SheetBody>
      <SheetFooter className="justify-between">
        <span className="text-muted-foreground flex items-center gap-3 text-sm">
          {t("backups.restore.files.picked", { count: picked.length })}
          {picked.length ? (
            <TextButton muted onClick={() => onPick([])}>
              {t("backups.restore.files.clear")}
            </TextButton>
          ) : null}
        </span>
        <Button onClick={onDone}>{t("backups.restore.files.done")}</Button>
      </SheetFooter>
    </>
  );
}
