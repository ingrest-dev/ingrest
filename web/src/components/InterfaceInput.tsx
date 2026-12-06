import type { ComponentProps } from "react";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import SuggestInput from "@/components/SuggestInput";
import { queries } from "@/queries";

type Props = Omit<ComponentProps<typeof SuggestInput>, "options" | "mono">;

export default function InterfaceInput(props: Props) {
  const { t } = useTranslation();
  const list = useQuery({ ...queries.hostInterfaces(), retry: false });
  const options = (list.data ?? []).map((i) => ({
    value: i.name,
    hint: [
      i.kind === "physical" ? "" : t(`listen.kind.${i.kind}`),
      i.up ? (i.addresses[0]?.address ?? "") : t("listen.down"),
    ]
      .filter(Boolean)
      .join(" · "),
  }));
  return <SuggestInput maxLength={15} {...props} options={options} mono />;
}
