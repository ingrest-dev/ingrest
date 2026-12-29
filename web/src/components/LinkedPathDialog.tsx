import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Link2 } from "lucide-react";
import ConfirmDialog from "@/components/ConfirmDialog";
import { answerLinkedPath, linkedPaths } from "@/composables/linkedPath";
import { useStore } from "@/lib/store";

export default function LinkedPathDialog() {
  const { t } = useTranslation();
  const current = useStore(linkedPaths)[0];
  const [path, setPath] = useState("");
  if (current && current.path !== path) setPath(current.path);
  return (
    <ConfirmDialog
      open={!!current}
      onOpenChange={(open) => {
        if (!open) answerLinkedPath(false);
      }}
      onConfirm={() => answerLinkedPath(true)}
      destructive={false}
      icon={Link2}
      title={t("files.linked.title")}
      message={t("files.linked.message")}
      action={t("files.linked.confirm")}
    >
      <code className="bg-muted block rounded px-2 py-1.5 font-mono text-xs break-all">{path}</code>
    </ConfirmDialog>
  );
}
