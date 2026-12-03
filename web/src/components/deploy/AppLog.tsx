import { useState } from "react";
import { useTranslation } from "react-i18next";
import { CircleX } from "lucide-react";
import { cancelJob, type AppRelease } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import { activeRelease } from "@/components/deploy/app";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { notifyError } from "@/composables/feedback";

type Props = {
  release?: AppRelease;
  onRefresh: () => void;
};
export default function AppLog({ release, onRefresh }: Props) {
  const { t } = useTranslation();
  const job = release?.job_id;
  const active = !!release && activeRelease.has(release.status);
  const [canceling, setCanceling] = useState(false);
  async function cancel() {
    if (!job) return;
    setCanceling(true);
    try {
      await cancelJob({ path: { id: job } });
      onRefresh();
    } catch (err) {
      notifyError(err);
    } finally {
      setCanceling(false);
    }
  }
  if (!job || !release)
    return (
      <ListCard title={t("deploy.sections.log")}>
        <EmptyRow>{t("deploy.noLog")}</EmptyRow>
      </ListCard>
    );
  return (
    <div className="flex flex-col gap-2">
      <div className="flex min-h-7 items-center gap-2 px-1">
        <h2 className="text-sm font-semibold">{t("deploy.sections.log")}</h2>
        <span className="text-muted-foreground min-w-0 truncate font-mono text-xs">
          #{release.seq} · {release.commit?.slice(0, 7) ?? release.ref}
        </span>
        {active && (
          <Button
            variant="outline"
            size="xs"
            disabled={canceling}
            onClick={cancel}
            className="ml-auto"
          >
            {canceling ? <Spinner swap /> : <CircleX />}
            {t("deploy.cancelBuild")}
          </Button>
        )}
      </div>
      <JobLog jobId={job} maxHeight="640px" onFinished={onRefresh} />
    </div>
  );
}
