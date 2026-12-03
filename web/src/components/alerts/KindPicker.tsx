import { useTranslation } from "react-i18next";
import OptionPicker from "./OptionPicker";
import { kindGroups, type Choice } from "./rules";

type Props = {
  id?: string;
  value: Choice;
  disabled?: boolean;
  onValueChange: (kind: Choice) => void;
};
export default function KindPicker({ id, value, disabled, onValueChange }: Props) {
  const { t } = useTranslation();
  return (
    <OptionPicker
      id={id}
      value={value}
      disabled={disabled}
      search={t("alerts.rule.kindSearch")}
      empty={t("alerts.rule.kindEmpty")}
      groups={kindGroups.map(([group, kinds]) => ({
        heading: t(`alerts.groups.${group}`),
        options: kinds.map((k) => ({
          value: k,
          label: t(`alerts.choices.${k}`),
          hint: t(`alerts.hints.${k}`),
        })),
      }))}
      onValueChange={(v) => onValueChange(v as Choice)}
    />
  );
}
