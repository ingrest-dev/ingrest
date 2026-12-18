import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Check, Copy, Download, TriangleAlert } from "lucide-react";
import { markBackupExportSaved, type BackupExport } from "@/api/gen";
import CodeView from "@/components/CodeView";
import { Alert, AlertDescription } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Button } from "@/components/ui/button";
import { notifyError, writeText } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

export type BackupExportKind = "keys" | "storage-access";
export type BackupExportView = BackupExport & { kind: BackupExportKind };

export const exportFileName: Record<BackupExportKind, string> = {
  keys: "ingrest-backup-keys.txt",
  "storage-access": "ingrest-storage-access.conf",
};

type Props = {
  view: BackupExportView | null;
  onOpenChange: (open: boolean) => void;
};
export default function BackupExportDialog({ view, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [shown, setShown] = useState(view);
  const [copied, setCopied] = useState(false);
  if (view && view !== shown) {
    setShown(view);
    setCopied(false);
  }
  async function saved(v: BackupExportView) {
    if (!v.complete) return;
    try {
      await withSudo(() =>
        markBackupExportSaved({
          path: { kind: v.kind },
          body: { version: v.version },
        }),
      );
      void qc.invalidateQueries({ queryKey: ["backups"] });
    } catch (err) {
      notifyError(err);
    }
  }
  async function copy() {
    if (!shown) return;
    if (!(await writeText(shown.text))) return;
    setCopied(true);
    await saved(shown);
  }
  function download() {
    if (!shown) return;
    const url = URL.createObjectURL(new Blob([shown.text], { type: "text/plain;charset=utf-8" }));
    const a = document.createElement("a");
    a.href = url;
    a.download = exportFileName[shown.kind];
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    void saved(shown);
  }
  const keys = shown?.kind === "keys";
  return (
    <Dialog open={!!view} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {keys ? t("backups.export.keysTitle") : t("backups.export.accessTitle")}
          </DialogTitle>
          <DialogDescription>
            {keys ? t("backups.export.keysHint") : t("backups.export.accessHint")}{" "}
            {t("backups.export.hint")}
          </DialogDescription>
        </DialogHeader>
        {shown && !shown.complete ? (
          <Alert variant="warning">
            <TriangleAlert />
            <AlertDescription>{t("backups.export.incomplete")}</AlertDescription>
          </Alert>
        ) : null}
        {shown ? (
          <CodeView
            text={shown.text}
            title={exportFileName[shown.kind]}
            language=""
            lineNumbers={false}
            wrap
            copy={false}
            maxHeight="50vh"
          />
        ) : null}
        <DialogFooter>
          <Button variant="outline" onClick={download}>
            <Download />
            {t("backups.export.download")}
          </Button>
          <Button onClick={() => void copy()}>
            {copied ? <Check /> : <Copy />}
            {copied ? t("common.copied") : t("backups.export.copy")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
