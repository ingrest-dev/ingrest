import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getHostSwap, removeHostSwap, setHostSwap } from "@/api/gen";
import { formatBytes } from "@/components/containers/ctr";
import ConfirmDialog from "@/components/ConfirmDialog";
import JobLog from "@/components/JobLog";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import SettingRow from "@/components/SettingRow";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import {
  SWAP_CUSTOM,
  SWAP_MIN_MB,
  type SwapChoice,
  swapCanApply,
  swapInitialChoice,
  swapInitialSize,
  swapMaxMb,
  swapPresets,
  swapRecommendedMb,
  swapTooBig,
} from "./swap";

type Task = "create" | "resize" | "remove";
import { tx } from "@/i18n";
type Props = Record<string, never>;
export default function SettingsSwap(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const swap = useQuery({
    queryKey: ["system", "swap"],
    queryFn: async () => (await getHostSwap()).data,
  });
  const st = swap.data;
  const [choice, setChoice] = useState<SwapChoice>();
  const [customMb, setCustomMb] = useState<number>();
  const [task, setTask] = useState<Task>();
  const [jobId, setJobId] = useState<string>();
  const [removeOpen, setRemoveOpen] = useState(false);
  const [removeError, setRemoveError] = useState("");
  function resetSize() {
    if (!st) return;
    setChoice(swapInitialChoice(st));
    setCustomMb(swapInitialSize(st));
  }
  const sizeKey = st ? `${st.managed}|${st.size}` : "";
  const [prevSizeKey, setPrevSizeKey] = useState<string>();
  if (sizeKey !== prevSizeKey) {
    setPrevSizeKey(sizeKey);
    resetSize();
  }
  const sizeMb = choice === SWAP_CUSTOM ? (customMb ?? 0) : (choice ?? 0);
  const options = (() => {
    const list = st ? swapPresets(st) : [];
    return [
      ...list.map((mb) => ({
        value: mb as SwapChoice,
        label: formatBytes(mb * 2 ** 20),
      })),
      {
        value: SWAP_CUSTOM as SwapChoice,
        label: t("settings.swap.custom"),
      },
    ];
  })();
  const managedDevice = (path: string) => !!st?.managed && path === st.path;
  const showTotal = st?.devices?.length !== 1;
  const tooBig = !!st && swapTooBig(st, sizeMb);
  const canApply = !!st && swapCanApply(st, sizeMb);
  const recommended = st ? swapRecommendedMb(st) : 0;
  const pagesStuck = !!st && st.swap_used > st.mem_available;
  const hint = (() => {
    const v = st;
    if (!v) return "";
    const max = formatBytes(v.max_size);
    if (v.managed)
      return t("settings.swap.resizeHint", {
        max,
      });
    const line = t("settings.swap.createHint", {
      path: v.path,
      fs: v.filesystem ?? "",
      max,
    });
    return recommended
      ? `${line} ${t("settings.swap.recommended", {
          size: formatBytes(recommended * 2 ** 20),
        })}`
      : line;
  })();
  async function start(
    next: Task,
    run: () => Promise<{
      data: {
        job_id: string;
      };
    }>,
  ) {
    setTask(next);
    setJobId(undefined);
    try {
      const { data } = await withSudo(run);
      setJobId(data.job_id);
      return true;
    } catch (err) {
      setTask(undefined);
      throw err;
    }
  }
  async function save() {
    if (!st) return;
    try {
      await start(st.managed ? "resize" : "create", () =>
        setHostSwap({
          body: {
            size_mb: sizeMb,
          },
        }),
      );
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    }
  }
  async function remove() {
    setRemoveError("");
    try {
      await start("remove", () => removeHostSwap());
      setRemoveOpen(false);
    } catch (err) {
      if (!isSudoCanceled(err)) setRemoveError(describeError(err));
    }
  }
  async function finished(status: string) {
    const done = task;
    await qc.invalidateQueries({
      queryKey: ["system"],
    });
    setTask(undefined);
    if (status !== "succeeded") return;
    setJobId(undefined);
    if (done) notifySuccess(t(`settings.swap.done.${done}`));
  }
  return (
    <>
      <ListCard title={t("settings.swap.title")} description={t("settings.swap.description")}>
        {swap.isPending ? (
          <Skeleton className="m-4 h-24" />
        ) : st ? (
          <div className="divide-y">
            <SettingRow label={t("settings.swap.memory")}>
              <span className="text-xs">
                {t("settings.swap.memoryValue", {
                  available: formatBytes(st.mem_available),
                  total: formatBytes(st.mem_total),
                })}
              </span>
            </SettingRow>
            {showTotal ? (
              <SettingRow label={t("settings.swap.title")}>
                <span className="text-xs">
                  {st.swap_total
                    ? t("settings.swap.used", {
                        used: formatBytes(st.swap_used),
                        total: formatBytes(st.swap_total),
                      })
                    : t("settings.swap.none")}
                </span>
              </SettingRow>
            ) : null}
            {st.devices.map((d) => (
              <SettingRow
                key={d.path}
                mono
                label={d.path}
                hint={t(`settings.swap.types.${d.type}`)}
              >
                <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
                  <span className="text-xs">
                    {t("settings.swap.used", {
                      used: formatBytes(d.used),
                      total: formatBytes(managedDevice(d.path) ? st.size : d.size),
                    })}
                  </span>
                  {managedDevice(d.path) ? (
                    <Button
                      variant="outline"
                      disabled={!!task}
                      onClick={() => {
                        setRemoveOpen(true);
                      }}
                    >
                      {task === "remove" ? <Spinner /> : null}
                      {task === "remove"
                        ? t("settings.swap.running.remove")
                        : t("settings.swap.removeAction")}
                    </Button>
                  ) : null}
                </div>
              </SettingRow>
            ))}
            {!st.supported ? (
              <p className="text-muted-foreground text-sm px-4 py-3.5">
                {tx(`settings.swap.reasons.${st.reason}`, {
                  fs: st.filesystem ?? "",
                })}
              </p>
            ) : (
              <SettingRow
                label={st.managed ? t("settings.swap.resize") : t("settings.swap.create")}
                hint={hint}
                error={
                  tooBig
                    ? t("settings.swap.tooBig", {
                        max: formatBytes(st.max_size),
                      })
                    : undefined
                }
                below={
                  <div className="flex flex-wrap items-center gap-2">
                    {choice !== undefined ? (
                      <SegmentedControl
                        value={choice}
                        onValueChange={setChoice}
                        disabled={!!task}
                        options={options}
                      />
                    ) : null}
                    {choice === SWAP_CUSTOM ? (
                      <>
                        <Input
                          value={customMb}
                          onChange={(e) => setCustomMb(Number(e.target.value))}
                          type="number"
                          min={SWAP_MIN_MB}
                          max={swapMaxMb(st)}
                          disabled={!!task}
                          aria-label={t("settings.swap.sizeLabel")}
                          className="w-28"
                        />
                        <span className="text-muted-foreground text-xs">
                          {t("settings.swap.mib")}
                        </span>
                      </>
                    ) : null}
                    <Button variant="outline" disabled={!!task || !canApply} onClick={save}>
                      {task === "create" || task === "resize" ? <Spinner /> : null}
                      {task === "create" || task === "resize"
                        ? t(`settings.swap.running.${task}`)
                        : st.managed
                          ? t("settings.swap.resizeAction")
                          : t("settings.swap.createAction")}
                    </Button>
                  </div>
                }
              />
            )}
          </div>
        ) : null}
        {jobId ? (
          <div className="border-t p-4">
            <JobLog jobId={jobId} maxHeight="30vh" onFinished={finished} />
          </div>
        ) : null}
      </ListCard>
      <ConfirmDialog
        open={removeOpen}
        onOpenChange={setRemoveOpen}
        title={t("settings.swap.removeTitle")}
        message={pagesStuck ? t("settings.swap.removeStuck") : t("settings.swap.removeMessage")}
        action={t("settings.swap.removeAction")}
        busy={task === "remove"}
        error={removeError}
        onConfirm={remove}
      />
    </>
  );
}
