import type * as React from "react";
import { Search } from "lucide-react";
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group";

type Props = Omit<React.ComponentProps<typeof InputGroupInput>, "value" | "onChange"> & {
  value: string;
  onValueChange: (value: string) => void;
  inputClassName?: string;
};

export default function SearchInput({
  value,
  onValueChange,
  className,
  inputClassName,
  ...props
}: Props) {
  return (
    <InputGroup className={className}>
      <InputGroupAddon>
        <Search />
      </InputGroupAddon>
      <InputGroupInput
        value={value}
        onChange={(e) => onValueChange(e.target.value)}
        className={inputClassName}
        {...props}
      />
    </InputGroup>
  );
}
