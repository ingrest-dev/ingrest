import { type ReactNode } from "react";
import SegmentedControl from "@/components/SegmentedControl";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";

type Props<M extends string> = {
  label: string;
  options: {
    value: M;
    label: string;
  }[];
  hint?: string;
} & {
  value: M;
  onValueChange?: (value: M) => void;
  children?: ReactNode | ((props: { mode: M }) => ReactNode);
};
export default function OverrideField<M extends string>({
  label,
  options,
  hint,
  value: mode,
  onValueChange,
  children,
}: Props<M>) {
  return (
    <>
      <Field>
        <FieldLabel>{label}</FieldLabel>
        <SegmentedControl value={mode} onValueChange={onValueChange} options={options} />
        {hint && <FieldDescription>{hint}</FieldDescription>}
      </Field>
      {typeof children === "function" ? children({ mode }) : children}
    </>
  );
}
