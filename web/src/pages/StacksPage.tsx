import { useTranslation } from "react-i18next";
import { useRoute, useRouter } from "@/lib/nav";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { CircleAlert, Eye, FileInput, GitBranch, Pencil, Plus } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { importStack, type StackSummary } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import RuntimeIcon from "@/components/containers/RuntimeIcon";
import { useRuntimeEvents, runtimeLabel, runtimeNames } from "@/components/containers/ctr";
import StackCreateSheet from "@/components/stacks/StackCreateSheet";
import StackSheet from "@/components/stacks/StackSheet";
import StatusDot from "@/components/StatusDot";
import {
  importBody,
  serviceBars,
  stackKey,
  stackTone,
  suggestStackName,
} from "@/components/stacks/stack";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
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
import { formatRelative } from "@/composables/datetime";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import { useCurrentNode } from "@/composables/node";
import SearchInput from "@/components/SearchInput";

type Props = Record<string, never>;
export default function StacksPage(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const route = useRoute();
  const router = useRouter();
  useRuntimeEvents();
  const list = useQuery(queries.stacks());
  const node = useCurrentNode();
  const items = list.data?.items ?? [];
  const runtimes = runtimeNames(node.data?.runtimes);
  const external = items.filter((s) => !s.managed);
  const [q, setQ] = useState("");
  const filtered = (() => {
    const needle = q.trim().toLowerCase();
    return items.filter(
      (s) =>
        !needle || s.name.toLowerCase().includes(needle) || s.dir.toLowerCase().includes(needle),
    );
  })();
  const selectedKey = typeof route.query.s === "string" ? route.query.s : "";
  const selected = items.find((s) => stackKey(s) === selectedKey);
  const [shown, setShown] = useState<StackSummary | undefined>(selected);
  if (selected && selected !== shown) setShown(selected);
  const sheetOpen = !!selected;
  const setSheetOpen = (v: boolean) => {
    if (!v) select(null);
  };
  function select(s: StackSummary | string | null) {
    const key = s === null ? undefined : typeof s === "string" ? s : stackKey(s);
    void router.patch({ s: key });
  }
  const sourceIcon = {
    manual: Pencil,
    import: FileInput,
    external: Eye,
    git: GitBranch,
  };
  const [createOpen, setCreateOpen] = useState(false);
  const [importOpen, setImportOpen] = useState(false);
  const [importing, setImporting] = useState("");
  async function doImport(s: StackSummary) {
    setImporting(stackKey(s));
    try {
      const res = await withSudo(() =>
        importStack({
          body: importBody(s),
        }),
      );
      notifySuccess(
        t("stacks.imported", {
          name: res.data.name,
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["stacks"],
      });
      setImportOpen(false);
      select(res.data.id!);
    } catch (err) {
      notifyError(err);
    } finally {
      setImporting("");
    }
  }
  function created(id: string) {
    select(id);
  }
  function deleted() {
    select(null);
    void qc.invalidateQueries({
      queryKey: ["stacks"],
    });
  }
  return (
    <>
      <PageHeader title={t("stacks.title")} subtitle={t("stacks.subtitle")}>
        <Button
          variant="outline"
          onClick={() => {
            setImportOpen(true);
          }}
        >
          <FileInput />
          {t("stacks.importCompose")}
        </Button>
        <Button
          disabled={!runtimes.length}
          onClick={() => {
            setCreateOpen(true);
          }}
        >
          <Plus />
          {t("stacks.new")}
        </Button>
      </PageHeader>
      {items.length > 6 && (
        <div className="flex flex-wrap items-center gap-2">
          <SearchInput
            className="w-full sm:w-[280px]"
            value={q}
            onValueChange={setQ}
            placeholder={t("stacks.search")}
          />
        </div>
      )}
      {list.isError && <ErrorAlert>{list.error?.message}</ErrorAlert>}
      <ListCard>
        <Table className="min-w-[760px]">
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className="pl-4">{t("stacks.col.stack")}</TableHead>
              <TableHead>{t("stacks.col.services")}</TableHead>
              <TableHead>{t("stacks.col.source")}</TableHead>
              <TableHead>{t("containers.col.runtime")}</TableHead>
              <TableHead className="pr-4 text-right">{t("stacks.col.changed")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending ? (
              Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                <TableRow key={i}>
                  <TableCell colSpan={5}>
                    <Skeleton className="h-9" />
                  </TableCell>
                </TableRow>
              ))
            ) : !filtered.length ? (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={5} className="p-0">
                  <EmptyRow>
                    {items.length
                      ? t("stacks.emptyFilter")
                      : `${t("stacks.empty")}. ${t("stacks.emptyHint")}`}
                  </EmptyRow>
                </TableCell>
              </TableRow>
            ) : (
              filtered.map((s) => (
                <TableRow
                  key={stackKey(s)}
                  onActivate={() => {
                    select(s);
                  }}
                  className={cn(["cursor-pointer", stackKey(s) === selectedKey && "bg-muted/50"])}
                >
                  <TableCell className="max-w-[360px] pl-4">
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <span className="flex items-center gap-2">
                        <StatusDot tone={stackTone(s)} />
                        <span className="truncate font-medium">{s.name}</span>
                        {s.error && (
                          <CircleAlert className="text-destructive size-3.5 shrink-0">
                            <title>{s.error}</title>
                          </CircleAlert>
                        )}
                      </span>
                      <span
                        title={s.dir}
                        className="text-muted-foreground truncate font-mono text-xs"
                      >
                        {s.dir || "—"}
                      </span>
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className="flex items-center gap-2">
                      <span className="flex gap-0.75">
                        {serviceBars(s)
                          .slice(0, 12)
                          .map((c, i) => (
                            <span key={i} className={cn(["h-4 w-[7px] rounded-xs", c])} />
                          ))}
                      </span>
                      <span className="font-mono text-xs tabular-nums">
                        {s.running}/{s.services}
                      </span>
                    </div>
                  </TableCell>
                  <TableCell>
                    <span className="text-foreground/80 flex items-center gap-1.5 text-xs">
                      <Dynamic
                        is={sourceIcon[s.source]}
                        className="text-muted-foreground size-3.5"
                      />
                      {t(`stacks.source.${s.source}`)}
                    </span>
                  </TableCell>
                  <TableCell>
                    <span className="flex items-center gap-1.5 text-xs">
                      <RuntimeIcon kind={s.runtime} className="text-muted-foreground size-3.5" />
                      {runtimeLabel(s.runtime)}
                    </span>
                  </TableCell>
                  <TableCell className="text-muted-foreground pr-4 text-right whitespace-nowrap">
                    {s.updated_at ? formatRelative(s.updated_at) : "—"}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </ListCard>
      {shown && (
        <StackSheet
          key={stackKey(shown)}
          open={sheetOpen}
          onOpenChange={setSheetOpen}
          stack={shown}
          onImported={select}
          onDeleted={deleted}
        />
      )}
      <StackCreateSheet
        open={createOpen}
        onOpenChange={setCreateOpen}
        runtimes={runtimes}
        root={list.data?.root ?? "/srv/stacks"}
        onCreated={created}
      />
      <Dialog open={importOpen} onOpenChange={setImportOpen}>
        <DialogContent className="sm:max-w-[560px]">
          <DialogHeader>
            <DialogTitle>{t("stacks.importTitle")}</DialogTitle>
            <DialogDescription>{t("stacks.importHint")}</DialogDescription>
          </DialogHeader>
          {!external.length ? (
            <div className="rounded-lg border">
              <EmptyRow>
                {t("stacks.importEmpty")}
                {". "}
                {t("stacks.importEmptyHint")}
              </EmptyRow>
            </div>
          ) : (
            <div className="flex max-h-[50vh] flex-col overflow-auto rounded-lg border">
              {external.map((s) => (
                <div
                  key={stackKey(s)}
                  className="flex items-center gap-3 border-b px-3 py-2.5 last:border-b-0"
                >
                  <RuntimeIcon kind={s.runtime} className="text-muted-foreground size-4 shrink-0" />
                  <div className="flex min-w-0 flex-1 flex-col">
                    <span className="truncate text-sm font-medium">{s.name}</span>
                    <span className="text-muted-foreground truncate font-mono text-xs">
                      {s.dir}/{s.file}
                    </span>
                    {(s.shared_with?.length ?? 0) > 0 && (
                      <span className="text-muted-foreground text-xs text-pretty">
                        {t("stacks.sharedImportAs", {
                          name: suggestStackName(s),
                        })}
                      </span>
                    )}
                  </div>
                  <span className="text-muted-foreground font-mono text-xs">
                    {s.running}/{s.services}
                  </span>
                  <Button
                    variant="outline"
                    disabled={!!importing}
                    onClick={() => {
                      void doImport(s);
                    }}
                  >
                    {importing === stackKey(s) && <Spinner />}
                    {t("stacks.import")}
                  </Button>
                </div>
              ))}
            </div>
          )}
        </DialogContent>
      </Dialog>
    </>
  );
}
