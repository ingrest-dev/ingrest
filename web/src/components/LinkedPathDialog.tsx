import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery } from "@tanstack/react-query";
import { Link2 } from "lucide-react";
import { getNode } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import { answerLinkedPath, linkedPaths } from "@/composables/linkedPath";
import { LOCAL_NODE, nodeLabel, useNode } from "@/composables/node";
import { useStore } from "@/lib/store";

export default function LinkedPathDialog() {
  const { t } = useTranslation();
  const here = useNode();
  const current = useStore(linkedPaths)[0];
  const [shown, setShown] = useState({ node: LOCAL_NODE, paths: [] as string[] });
  if (current && current.paths !== shown.paths) setShown(current);
  const elsewhere = !!current && shown.node !== here;
  const node = useQuery({
    queryKey: ["nodes", shown.node],
    queryFn: async () => (await getNode({ path: { id: shown.node } })).data,
    staleTime: 60_000,
    enabled: elsewhere,
  });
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
      <div className="flex flex-col gap-2">
        {elsewhere ? (
          <p className="text-sm">
            {t("files.linked.server", { name: nodeLabel(node.data) || shown.node })}
          </p>
        ) : null}
        <ul className="bg-muted flex max-h-40 flex-col gap-1 overflow-y-auto rounded px-2 py-1.5">
          {shown.paths.map((path) => (
            <li key={path} className="font-mono text-xs break-all">
              {path}
            </li>
          ))}
        </ul>
      </div>
    </ConfirmDialog>
  );
}
