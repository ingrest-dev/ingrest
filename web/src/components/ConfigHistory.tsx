import DiffReviewDialog from "@/components/DiffReviewDialog";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import EmptyRow from "@/components/EmptyRow";
import { History, RotateCcw } from "lucide-react";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import {
  getConfigVersion,
  listConfigVersions,
  rollbackConfigVersion,
  type VersionDetail,
  type VersionItem,
} from "@/api/gen";
import CodeView from "@/components/CodeView";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { withSudo } from "@/composables/sudo";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { notifyError, notifySuccess, notifyWarning } from "@/composables/feedback";
import SkeletonRows from "@/components/SkeletonRows";

type Props = {
  pageSize?: number;
};
export default function ConfigHistory({ pageSize = 10 }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const versions = useInfiniteQuery({
    queryKey: ["config-versions", pageSize],
    initialPageParam: "",
    queryFn: async ({ pageParam }) =>
      (
        await listConfigVersions({
          query: {
            before: pageParam || undefined,
            limit: pageSize,
          },
        })
      ).data.items,
    getNextPageParam: (last) => (last.length === pageSize ? last[last.length - 1]?.id : undefined),
  });
  const items = versions.data?.pages.flat() ?? [];
  const [detail, setDetail] = useState<VersionDetail | null>(null);
  const [rollback, setRollback] = useState<{
    item: VersionItem;
    diff: string;
    notes: string[];
  } | null>(null);
  const [busy, setBusy] = useState("");
  async function show(item: VersionItem) {
    setBusy(item.id);
    try {
      setDetail(
        (
          await getConfigVersion({
            path: {
              id: item.id,
            },
          })
        ).data,
      );
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  async function prepare(item: VersionItem) {
    setBusy(item.id);
    try {
      const { data } = await withSudo(() =>
        rollbackConfigVersion({
          path: {
            id: item.id,
          },
          query: {
            dry_run: true,
          },
        }),
      );
      setRollback({
        item,
        diff: data.diff,
        notes: data.notes ?? [],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  async function confirm() {
    if (!rollback) return;
    const id = rollback.item.id;
    setBusy("rollback");
    try {
      const { data } = await withSudo(() =>
        rollbackConfigVersion({
          path: {
            id,
          },
        }),
      );
      notifySuccess(t("config.rolledBack"));
      for (const note of data.notes ?? []) notifyWarning(note);
      setRollback(null);
      await qc.invalidateQueries({
        queryKey: ["config-versions"],
      });
      await qc.invalidateQueries({
        queryKey: ["sites"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      <div className="flex flex-col">
        {versions.isPending ? (
          <SkeletonRows className="p-4" />
        ) : !items.length ? (
          <EmptyRow>{t("common.empty")}</EmptyRow>
        ) : (
          <div className="divide-y">
            {items.map((v) => (
              <div key={v.id} className="flex flex-wrap items-center gap-3 px-4 py-2.5">
                <History className="text-muted-foreground size-4 shrink-0" />
                <div className="flex min-w-0 flex-1 flex-col">
                  <span className="truncate text-sm font-medium">{v.message}</span>
                  <span title={formatDate(v.created_at)} className="text-muted-foreground text-xs">
                    {v.actor}
                    {" · "}
                    {formatRelative(v.created_at)}
                  </span>
                </div>
                {v.current ? (
                  <Badge variant="secondary">{t("config.current")}</Badge>
                ) : (
                  v.status === "rolled_back" && <Badge variant="danger">{t("config.failed")}</Badge>
                )}
                <div className="flex gap-1">
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={!!busy}
                    onClick={() => {
                      void show(v);
                    }}
                  >
                    {t("config.changes")}
                  </Button>
                  {!v.current && v.status !== "rolled_back" && (
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={!!busy}
                      onClick={() => {
                        void prepare(v);
                      }}
                    >
                      {busy === v.id ? <Spinner swap /> : <RotateCcw />}
                      {t("config.restore")}
                    </Button>
                  )}
                </div>
              </div>
            ))}
          </div>
        )}
        {versions.hasNextPage && (
          <Button
            variant="ghost"
            disabled={versions.isFetchingNextPage}
            onClick={() => {
              void versions.fetchNextPage();
            }}
            className="my-2 self-center"
          >
            {t("common.loadMore")}
          </Button>
        )}
      </div>
      <Sheet
        open={!!detail}
        onOpenChange={(v) => {
          if (!v) setDetail(null);
        }}
      >
        <SheetContent size="lg">
          <SheetHeader>
            <SheetTitle>{detail?.message}</SheetTitle>
            <SheetDescription>
              {detail?.actor}
              {" · "}
              {formatDate(detail?.created_at)}
            </SheetDescription>
          </SheetHeader>
          <SheetBody className="gap-4 p-5">
            {detail && (
              <CodeView
                text={detail.diff}
                diff
                title={t("config.changes")}
                maxHeight="none"
                empty={t("config.noChanges")}
              />
            )}
          </SheetBody>
        </SheetContent>
      </Sheet>
      <DiffReviewDialog
        open={!!rollback}
        onOpenChange={(v) => {
          if (!v) setRollback(null);
        }}
        title={t("config.restoreTitle")}
        hint={t("config.restoreHint", { message: rollback?.item.message ?? "" })}
        diff={rollback?.diff}
        notes={rollback?.notes}
        action={t("config.restore")}
        busy={busy === "rollback"}
        onConfirm={() => void confirm()}
      />
    </>
  );
}
