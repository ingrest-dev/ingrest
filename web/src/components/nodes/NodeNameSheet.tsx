import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import { renameNode, type NodeItem } from "@/api/gen";
import NameSheet from "@/components/NameSheet";
import { notifySuccess } from "@/composables/feedback";
import { LOCAL_NODE, NODE_HEADER } from "@/composables/node";

type Props = {
  node: NodeItem | null;
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
};
export default function NodeNameSheet({ node, open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  return (
    <NameSheet
      open={open && !!node}
      onOpenChange={onOpenChange}
      id="node-rename"
      title={t("nodes.name.title")}
      hint={t("nodes.name.hint")}
      label={t("nodes.name.label")}
      current={node?.name ?? ""}
      onSave={async (name) => {
        if (!node) return;
        await renameNode({
          path: { id: node.id },
          body: { name },
          headers: { [NODE_HEADER]: LOCAL_NODE },
        });
        await qc.invalidateQueries({ queryKey: ["nodes"] });
        notifySuccess(t("nodes.name.saved"));
      }}
    />
  );
}
