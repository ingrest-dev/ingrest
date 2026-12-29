import { useState } from "react";
import { useTranslation } from "react-i18next";
import { Link2 } from "lucide-react";
import ConfirmDialog from "@/components/ConfirmDialog";
import { answerLinkedPath, linkedPaths } from "@/composables/linkedPath";
import { useStore } from "@/lib/store";

export default function LinkedPathDialog() {
  const { t } = useTranslation();
  const current = useStore(linkedPaths)[0];
  const [paths, setPaths] = useState<string[]>([]);
  if (current && current.paths !== paths) setPaths(current.paths);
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
      <ul className="bg-muted flex max-h-40 flex-col gap-1 overflow-y-auto rounded px-2 py-1.5">
        {paths.map((path) => (
          <li key={path} className="font-mono text-xs break-all">
            {path}
          </li>
        ))}
      </ul>
    </ConfirmDialog>
  );
}
