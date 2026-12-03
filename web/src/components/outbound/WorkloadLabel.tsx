import { useTranslation } from "react-i18next";
import { Dynamic } from "@/lib/dynamic";
import { workloadIcons, workloadKind, workloadName } from "@/components/outbound/outbound";

type Props = {
  workload: string;
};
export default function WorkloadLabel({ workload }: Props) {
  const { t } = useTranslation();
  const kind = workloadKind(workload);
  const name =
    kind === "host" || kind === "unknown" ? t(`outbound.workload.${kind}`) : workloadName(workload);
  return (
    <span
      title={t(`outbound.workload.${kind}Hint`)}
      className="inline-flex min-w-0 items-center gap-2"
    >
      <Dynamic is={workloadIcons[kind]} className="text-muted-foreground size-3.5 shrink-0" />
      <span className="min-w-0 break-words">{name}</span>
    </span>
  );
}
