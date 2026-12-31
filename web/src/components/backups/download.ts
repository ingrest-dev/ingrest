import { startDownload } from "@/composables/download";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, requestSudo } from "@/composables/sudo";
import { t } from "@/i18n";
import { session } from "@/session";

type Download = {
  set: string;
  storage: string;
  snapshot: string;
  item: string;
  at?: string;
  path?: string;
};

export async function downloadBackup({ set, storage, snapshot, item, at, path }: Download) {
  try {
    if (session().sudoUntil <= Date.now()) await requestSudo();
    const q = new URLSearchParams({ storage, item });
    if (at) q.set("at", at);
    if (path) q.set("path", path);
    await startDownload(
      `/api/v1/backups/sets/${set}/snapshots/${snapshot}/download?${q.toString()}`,
    );
    notifySuccess(t("backups.download.started"));
  } catch (err) {
    if (!isSudoCanceled(err)) notifyError(err);
  }
}
