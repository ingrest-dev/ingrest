import { useEffect, useRef } from "react";
import { nextTick } from "@/lib/hooks";
import { InputOTP, InputOTPGroup, InputOTPSlot } from "@/components/ui/input-otp";

type Props = {
  value?: string;
  onValueChange?: (value: string) => void;
  onComplete?: (value: string) => void;
  className?: string;
};

export default function OtpInput({ value = "", onValueChange, onComplete, className }: Props) {
  const root = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    void nextTick().then(() => root.current?.querySelector("input")?.focus());
  }, []);
  return (
    <div ref={root} className={className}>
      <InputOTP
        value={value}
        onChange={(v) => onValueChange?.(v)}
        maxLength={6}
        inputMode="numeric"
        autoComplete="one-time-code"
        onComplete={(v: string) => onComplete?.(v)}
      >
        <InputOTPGroup className="gap-2">
          {Array.from({ length: 6 }, (_, i) => (
            <InputOTPSlot
              key={i}
              index={i}
              className="h-13 w-[46px] rounded-lg border first:rounded-lg last:rounded-lg font-mono text-2xl font-semibold"
            />
          ))}
        </InputOTPGroup>
      </InputOTP>
    </div>
  );
}
