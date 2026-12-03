import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { listPgExtensions, setPgExtension, type PgExtension } from "@/api/gen";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { describeError, notifyError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import SearchInput from "@/components/SearchInput";

type Props = {
  instanceId: string;
  database: string;
  curated: string[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function PgExtensionsSheet({
  instanceId,
  database,
  curated,
  open = false,
  onOpenChange,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const query = useQuery({
    queryKey: ["pg-extensions", instanceId, database],
    queryFn: async () =>
      (
        await listPgExtensions({
          path: {
            id: instanceId,
          },
          query: {
            database: database,
          },
        })
      ).data.items,
    enabled: open && !!database,
  });
  const [search, setSearch] = useState("");
  const [busy, setBusy] = useState("");
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) setSearch("");
  }
  const items = (() => {
    const q = search.trim().toLowerCase();
    const rank = (e: PgExtension) => (e.installed_version ? 0 : curated.includes(e.name) ? 1 : 2);
    return (query.data ?? [])
      .filter((e) => !q || e.name.includes(q) || e.comment?.toLowerCase().includes(q))
      .sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
  })();
  async function toggle(e: PgExtension, enabled: boolean) {
    setBusy(e.name);
    try {
      await withSudo(() =>
        setPgExtension({
          path: {
            id: instanceId,
            database: database,
            name: e.name,
          },
          body: {
            enabled,
          },
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["pg-extensions", instanceId, database],
      });
      void qc.invalidateQueries({
        queryKey: ["pg-databases", instanceId],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md">
        <SheetHeader>
          <SheetTitle>
            {t("postgres.ext.title", {
              name: database,
            })}
          </SheetTitle>
          <SheetDescription>{t("postgres.ext.hint")}</SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          <SearchInput
            value={search}
            onValueChange={setSearch}
            placeholder={t("postgres.ext.search")}
          />
          {query.isError ? <ErrorAlert>{describeError(query.error)}</ErrorAlert> : null}
          {query.isPending ? (
            <Skeleton className="h-60" />
          ) : (
            <div className="divide-y rounded-lg border">
              {items.map((e) => (
                <label key={e.name} className="flex cursor-pointer items-center gap-3 px-3 py-2.5">
                  <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                    <span className="flex items-baseline gap-2">
                      <span className="font-mono text-xs">{e.name}</span>
                      <span className="text-muted-foreground shrink-0 font-mono text-xs whitespace-nowrap">
                        {e.installed_version || e.default_version}
                      </span>
                    </span>
                    {e.comment ? (
                      <span className="text-muted-foreground truncate text-xs">{e.comment}</span>
                    ) : null}
                  </div>
                  <Switch
                    checked={!!e.installed_version}
                    disabled={busy === e.name}
                    onCheckedChange={(v: boolean) => toggle(e, v)}
                  />
                </label>
              ))}
              {!items.length ? <EmptyRow>{t("postgres.ext.none")}</EmptyRow> : null}
            </div>
          )}
        </SheetBody>
      </SheetContent>
    </Sheet>
  );
}
