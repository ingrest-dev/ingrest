import SegmentedControl from "@/components/SegmentedControl";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { runtimeLabel } from "./ctr";

type Props = {
  runtimes: string[];
  disabled?: boolean;
} & { value: string; onValueChange?: (value: string) => void };
export default function RuntimePicker({ runtimes, disabled, value: model, onValueChange }: Props) {
  const options = runtimes.map((value) => ({
    value,
    label: runtimeLabel(value),
  }));
  return runtimes.length <= 2 ? (
    <SegmentedControl
      value={model}
      onValueChange={onValueChange}
      options={options}
      disabled={disabled}
      className="w-full"
    />
  ) : (
    <Select value={model} onValueChange={onValueChange} disabled={disabled}>
      <SelectTrigger className="w-full">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {options.map((o) => (
          <SelectItem key={o.value} value={o.value}>
            {o.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}
