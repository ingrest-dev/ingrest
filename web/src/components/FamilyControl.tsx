import { useTranslation } from "react-i18next";
import SegmentedControl from "@/components/SegmentedControl";
import { FAMILIES, familyLabel, type IpFamily } from "@/lib/family";

type Props = {
  value: IpFamily;
  onValueChange?: (value: IpFamily) => void;
  disabled?: boolean;
  className?: string;
};

export default function FamilyControl({ value, onValueChange, disabled, className }: Props) {
  const { t } = useTranslation();
  return (
    <SegmentedControl
      value={value}
      onValueChange={onValueChange}
      disabled={disabled}
      className={className}
      options={FAMILIES.map((f) => ({ value: f, label: familyLabel(t, f) }))}
    />
  );
}
