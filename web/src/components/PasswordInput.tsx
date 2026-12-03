import { useTranslation } from "react-i18next";
import { useState, type ComponentProps } from "react";
import { Eye, EyeOff } from "lucide-react";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";

type Props = Omit<ComponentProps<typeof InputGroupInput>, "value" | "onChange" | "type"> & {
  invalid?: boolean;
  value?: string;
  onValueChange?: (value: string) => void;
};

export default function PasswordInput({
  invalid,
  value: model = "",
  onValueChange,
  ...rest
}: Props) {
  const { t } = useTranslation();
  const [visible, setVisible] = useState(false);
  return (
    <InputGroup>
      <InputGroupInput
        value={model}
        onChange={(e) => onValueChange?.(e.target.value)}
        {...rest}
        type={visible ? "text" : "password"}
        aria-invalid={invalid || undefined}
      />
      <InputGroupAddon align="inline-end">
        <InputGroupButton
          size="icon-xs"
          title={visible ? t("auth.hidePassword") : t("auth.showPassword")}
          onClick={() => {
            setVisible(!visible);
          }}
        >
          {visible ? <EyeOff /> : <Eye />}
        </InputGroupButton>
      </InputGroupAddon>
    </InputGroup>
  );
}
