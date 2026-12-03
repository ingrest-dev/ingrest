import { useTranslation } from "react-i18next";
import { useEffect, useEffectEvent, useImperativeHandle, useRef, type Ref } from "react";
import { cn } from "@/lib/utils";
import { SquareTerminal } from "lucide-react";
import { openTerminal } from "@/api/gen";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Spinner } from "@/components/kit/spinner";
import { useXterm, type TerminalState } from "@/composables/xterm";

export interface HostTerminalStatus {
  state: TerminalState;
  recording: string;
  cols: number;
  rows: number;
  sudoLeft: number;
  sudoText: string;
}

export interface HostTerminalHandle {
  paste: (text: string) => boolean;
  connect: () => Promise<void>;
}

type Props = {
  shell?: string;
  user?: string;
  userName?: string;
  cwd?: string;
  host: string;
  active: boolean;
  className?: string;
  ref?: Ref<HostTerminalHandle>;
  onState?: (s: HostTerminalStatus) => void;
};
export default function HostTerminal({
  shell,
  user,
  userName,
  cwd,
  host,
  active,
  className,
  ref,
  onState,
}: Props) {
  const { t } = useTranslation();
  const el = useRef<HTMLDivElement | null>(null);
  const xt = useXterm(
    el,
    async () =>
      (
        await openTerminal({
          body: {
            shell: shell || undefined,
            cwd: cwd || undefined,
            user: user || undefined,
          },
        })
      ).data,
  );
  const { state, failure, connect } = xt;
  const report = useEffectEvent(() =>
    onState?.({
      state: xt.state,
      recording: xt.recording,
      cols: xt.size.cols,
      rows: xt.size.rows,
      sudoLeft: xt.sudoLeft,
      sudoText: xt.sudoText,
    }),
  );
  useEffect(() => {
    if (active) report();
  }, [xt.state, xt.recording, xt.size, xt.sudoLeft, active]);
  const refocus = useEffectEvent(() => {
    xt.refit();
    xt.focus();
  });
  const mounted = useRef(false);
  useEffect(() => {
    if (!mounted.current) {
      mounted.current = true;
      return;
    }
    if (!active) return;
    const id = requestAnimationFrame(() => refocus());
    return () => cancelAnimationFrame(id);
  }, [active]);
  const connectOnMount = useEffectEvent(() => {
    if (xt.sudoLeft > 0) void connect();
  });
  useEffect(() => {
    connectOnMount();
  }, []);
  useImperativeHandle(ref, () => ({ paste: xt.paste, connect }));
  return (
    <div className={cn("relative flex min-h-0 flex-1 flex-col", className)}>
      {state === "gate" ? (
        <div className="flex flex-1 items-center justify-center p-6">
          <Card className="w-full max-w-[380px] items-center gap-3 px-7 text-center">
            <span className="bg-muted flex size-11 items-center justify-center rounded-xl">
              <SquareTerminal className="size-5" />
            </span>
            <span className="text-base font-semibold">{t("terminal.gateTitle")}</span>
            <span className="text-muted-foreground text-sm text-pretty">
              {userName
                ? t("terminal.gateUserHint", { host, user: userName })
                : t("terminal.gateHint", { host })}
            </span>
            {failure ? (
              <span className="text-destructive-fg text-sm text-pretty">{failure}</span>
            ) : null}
            <Button onClick={() => void connect()} className="mt-1">
              {t("terminal.unlock")}
            </Button>
          </Card>
        </div>
      ) : null}
      <div hidden={state === "gate"} className="min-h-0 flex-1 bg-terminal py-3 pr-1 pl-4">
        <div ref={el} className="size-full" />
      </div>
      {state === "connecting" ? (
        <div className="absolute inset-0 flex items-center justify-center">
          <Spinner className="text-muted-foreground" />
        </div>
      ) : null}
    </div>
  );
}
