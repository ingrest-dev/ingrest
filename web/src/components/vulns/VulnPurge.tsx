import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Box, Database, HardDrive, TriangleAlert } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { tx } from "@/i18n";
import { clearVulnData, type VulnPurge as Purge } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import { SheetSection } from "@/components/kit/sheet-layout";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { formatBytes } from "@/components/containers/ctr";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { isSudoCanceled, withSudo } from "@/composables/sudo";

export function purgeItems(p: Purge) {
  const items = [
    {
      icon: Database,
      text: tx("vulns.purge.counts", {
        findings: p.findings,
        targets: p.targets,
        ignores: p.ignores,
        responses: p.responses,
      }),
    },
    { icon: HardDrive, text: tx("vulns.purge.disk", { size: formatBytes(p.disk_bytes) }) },
  ];
  if (p.images?.length)
    items.push({ icon: Box, text: tx("vulns.purge.images", { list: p.images.join(", ") }) });
  if (p.kept?.length)
    items.push({
      icon: TriangleAlert,
      text: tx("vulns.purge.kept", {
        list: p.kept.map((k) => tx(`vulns.purge.kept_${k.kind}`, { name: k.name })).join(", "),
      }),
    });
  return items;
}

type Props = Record<string, never>;
export default function VulnPurge(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [preview, setPreview] = useState<Purge | null>(null);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  async function open() {
    setLoading(true);
    try {
      const res = await withSudo(() => clearVulnData({ query: { dry_run: true } }));
      setPreview(res.data);
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setLoading(false);
    }
  }
  async function purge() {
    setBusy(true);
    try {
      const res = await withSudo(() => clearVulnData());
      setPreview(null);
      await qc.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith("vuln") });
      if (res.data.errors?.length)
        notifyError(new Error(t("vulns.purge.errors", { list: res.data.errors.join("; ") })));
      else notifySuccess(t("vulns.purge.done"));
    } catch (err) {
      if (!isSudoCanceled(err)) notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <SheetSection
      title={t("vulns.purge.title")}
      description={t("vulns.purge.hint")}
      action={
        <Button variant="outline" disabled={loading} onClick={open}>
          {loading ? <Spinner /> : null}
          {t("common.delete")}
        </Button>
      }
    >
      <ConfirmDialog
        open={!!preview}
        onOpenChange={(v) => {
          if (!v) setPreview(null);
        }}
        destructive
        title={t("vulns.purge.confirmTitle")}
        message={t("vulns.purge.hint")}
        items={preview ? purgeItems(preview) : []}
        confirmText={t("common.delete")}
        busy={busy}
        onConfirm={purge}
      />
    </SheetSection>
  );
}
