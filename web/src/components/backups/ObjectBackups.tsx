import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/api/http";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import SkeletonRows from "@/components/SkeletonRows";
import { ErrorAlert } from "@/components/kit/alert";
import { LinkButton } from "@/components/kit/link-button";
import { TextLink } from "@/components/kit/text-button";
import { Button } from "@/components/ui/button";
import { formatServerTime } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { queries } from "@/queries";
import { coverage, snapshotsOf, type BackupTarget, type Covered } from "./coverage";
import { keyTitle } from "./restore";
import RestoreSheet from "./RestoreSheet";

export default function ObjectBackups({ targets }: { targets: BackupTarget[] }) {
  const { t } = useTranslation();
  const data = useQuery(queries.backups());
  const [open, setOpen] = useState(false);
  const [start, setStart] = useState<Covered | null>(null);
  if (data.error instanceof ApiError && data.error.status === 403) return null;
  const covered = coverage(data.data?.sets ?? [], targets);
  function what(c: Covered) {
    return c.items
      .map((key) => {
        const subs = c.subpaths[key];
        return subs?.length
          ? `${key.slice("path:".length)} · ${t("backups.restore.only", { count: subs.length, paths: subs.join(", ") })}`
          : keyTitle(key);
      })
      .join(", ");
  }
  return (
    <ListCard title={t("backups.object.title")} description={t("backups.object.hint")}>
      {data.isPending ? (
        <SkeletonRows count={2} className="gap-3 p-4" row="h-10" />
      ) : data.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(data.error)}</ErrorAlert>
      ) : !covered.length ? (
        <EmptyRow
          action={
            <LinkButton variant="outline" to="/backups">
              {t("backups.object.open")}
            </LinkButton>
          }
        >
          {t("backups.object.none")}
        </EmptyRow>
      ) : (
        <ul className="divide-y">
          {covered.map((c) => {
            const count = snapshotsOf(c);
            return (
              <li key={c.set.id} className="flex items-center gap-3 px-4 py-3">
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <TextLink to={`/backups?set=${c.set.id}`} className="font-medium">
                    {c.set.name}
                  </TextLink>
                  <span className="text-muted-foreground text-xs">
                    {t("backups.snapshots", { count })}
                    {c.last
                      ? ` · ${t("backups.object.last", { when: formatServerTime(c.last) })}`
                      : ""}
                  </span>
                  <span className="text-muted-foreground text-xs break-words">{what(c)}</span>
                </div>
                <Button
                  variant="outline"
                  className="shrink-0"
                  disabled={!count}
                  onClick={() => {
                    setStart(c);
                    setOpen(true);
                  }}
                >
                  {t("backups.object.restore")}
                </Button>
              </li>
            );
          })}
        </ul>
      )}
      <RestoreSheet open={open} onOpenChange={setOpen} start={start} />
    </ListCard>
  );
}

export function useBackupRestore() {
  const data = useQuery(queries.backups());
  const [open, setOpen] = useState(false);
  const [start, setStart] = useState<Covered | null>(null);
  return {
    find: (targets: BackupTarget[]) =>
      coverage(data.data?.sets ?? [], targets).find((c) => snapshotsOf(c) > 0),
    open: (c: Covered) => {
      setStart(c);
      setOpen(true);
    },
    sheet: <RestoreSheet open={open} onOpenChange={setOpen} start={start} />,
  };
}
