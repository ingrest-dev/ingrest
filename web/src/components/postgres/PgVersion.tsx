import { useTranslation } from "react-i18next";
import { useState } from "react";
import { CircleArrowUp, CircleCheck } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { upgradePgInstance, type PgInstance } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import { Button } from "@/components/ui/button";
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemFooter,
  ItemMedia,
  ItemTitle,
} from "@/components/ui/item";
import { Spinner } from "@/components/kit/spinner";
import { notifyError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import PgMajorUpgrade from "./PgMajorUpgrade";

type Props = {
  instance: PgInstance;
};
export default function PgVersion({ instance }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const [busy, setBusy] = useState(false);
  const [job, setJob] = useState<string>();
  const [confirm, setConfirm] = useState(false);
  const [recreating, setRecreating] = useState(false);
  async function upgrade() {
    setBusy(true);
    setRecreating(!instance.upgrade);
    try {
      const { data } = await withSudo(() =>
        upgradePgInstance({
          path: {
            id: id,
          },
        }),
      );
      setJob(data.job_id);
      setConfirm(false);
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  const title = (() => {
    if (instance.upgrade)
      return t("postgres.settings.minor", {
        v: instance.upgrade,
      });
    if (instance.recreate) return t("postgres.settings.recreate");
    return recreating
      ? t("postgres.settings.recreated")
      : t("postgres.settings.upgraded", {
          v: instance.version ?? "",
        });
  })();
  const action = instance.upgrade
    ? t("postgres.settings.upgradeTo", {
        v: instance.upgrade,
      })
    : t("postgres.settings.recreateAction");
  const current =
    !instance.upgrade &&
    !instance.recreate &&
    !job &&
    !instance.previous &&
    !instance.majors?.length;
  function done() {
    void qc.invalidateQueries({
      queryKey: ["postgres"],
    });
    void qc.invalidateQueries({
      queryKey: ["pg-settings", id],
    });
  }
  return (
    <>
      {current ? (
        <Item variant="outline">
          <ItemMedia variant="icon">
            <CircleCheck />
          </ItemMedia>
          <ItemContent className="min-w-0">
            <ItemTitle>
              {t("postgres.settings.current", {
                v: instance.version || instance.major,
              })}
            </ItemTitle>
            <ItemDescription className="text-xs text-pretty">
              {t("postgres.settings.currentHint")}
            </ItemDescription>
          </ItemContent>
        </Item>
      ) : null}
      {instance.upgrade || instance.recreate || job ? (
        <Item variant="outline" className="items-start">
          <ItemMedia variant="icon">
            <CircleArrowUp />
          </ItemMedia>
          <ItemContent className="min-w-0">
            <ItemTitle>{title}</ItemTitle>
            <ItemDescription className="text-xs text-pretty">
              {!instance.upgrade && (instance.recreate || recreating)
                ? t("postgres.settings.recreateHint")
                : t("postgres.settings.minorHint", {
                    next: instance.major + 1,
                  })}
            </ItemDescription>
          </ItemContent>
          {instance.upgrade || instance.recreate ? (
            <ItemActions>
              <Button
                size="sm"
                disabled={busy || !!job}
                onClick={() => {
                  setConfirm(true);
                }}
              >
                {busy ? <Spinner /> : null}
                {action}
              </Button>
            </ItemActions>
          ) : null}
          {job ? (
            <ItemFooter className="block">
              <JobLog jobId={job} maxHeight="240px" onFinished={done} />
            </ItemFooter>
          ) : null}
        </Item>
      ) : null}
      <PgMajorUpgrade instance={instance} />
      <ConfirmDialog
        open={confirm}
        onOpenChange={setConfirm}
        destructive={false}
        title={
          instance.upgrade
            ? t("postgres.settings.upgradeTitle", {
                v: instance.upgrade,
              })
            : t("postgres.settings.recreateTitle")
        }
        message={
          instance.upgrade
            ? t("postgres.settings.upgradeWarn")
            : t("postgres.settings.recreateWarn")
        }
        action={action}
        busy={busy}
        onConfirm={upgrade}
      />
    </>
  );
}
