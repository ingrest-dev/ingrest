import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import type { ContainerSummary } from "@/api/gen";
import StatusBadge from "@/components/StatusBadge";
import { statusView } from "./status";

type Props = {
  container: ContainerSummary;
};
export default function ContainerStatus({ container }: Props) {
  useTranslation();
  const view = statusView(container, tx);
  return (
    <StatusBadge tone={view.tone} title={view.hint || undefined} detail={view.detail}>
      {view.label}
    </StatusBadge>
  );
}
