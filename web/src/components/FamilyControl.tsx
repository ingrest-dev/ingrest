import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import SegmentedControl from "@/components/SegmentedControl";

export type IpFamily = "any" | "ipv4" | "ipv6";

const families: IpFamily[] = ["any", "ipv4", "ipv6"];

export function familyLabel(t: TFunction, family: IpFamily) {
  return t(`listen.family.${family}`);
}

export function fitsFamily(address: string, family: IpFamily) {
  return family === "any" || (family === "ipv6") === address.includes(":");
}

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
      options={families.map((f) => ({ value: f, label: familyLabel(t, f) }))}
    />
  );
}
