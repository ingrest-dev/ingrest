import { useTranslation } from "react-i18next";
import { useState, useRef, useEffect, useEffectEvent } from "react";
import { RotateCw, ShieldCheck } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { execContainer, getContainerShells } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { useXterm } from "@/composables/xterm";

type Props = {
  id: string;
  name: string;
  user?: string;
};
export default function ContainerTerminal({ id, user: userProp }: Props) {
  const { t } = useTranslation();
  const shells = useQuery({
    queryKey: ["containers", id, "shells"],
    queryFn: async () =>
      (
        await getContainerShells({
          path: {
            id: id,
          },
        })
      ).data,
  });
  const [shell, setShellValue] = useState("");
  const shellRef = useRef("");
  const shellOptions = (shells.data?.shells ?? []).map((s) => ({
    value: s,
    label: s,
  }));
  const user = userProp || shells.data?.user || "root";
  const host = useRef<HTMLDivElement | null>(null);
  const { state, failure, sudoLeft, sudoText, connect } = useXterm(host, async () => {
    const res = (
      await execContainer({
        path: {
          id: id,
        },
        body: {
          shell: shellRef.current || undefined,
        },
      })
    ).data;
    if (!shellRef.current) {
      shellRef.current = res.shell;
      setShellValue(res.shell);
    }
    return res;
  });
  function setShell(v: string) {
    const old = shellRef.current;
    shellRef.current = v;
    setShellValue(v);
    if (old && v !== old) void connect();
  }
  const connectIfSudo = useEffectEvent(() => {
    if (sudoLeft > 0) void connect();
  });
  useEffect(() => {
    connectIfSudo();
  }, []);
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {state === "gate" ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <span className="bg-muted flex size-11 items-center justify-center rounded-xl">
            <ShieldCheck className="size-5" />
          </span>
          <span className="font-semibold">{t("containers.terminal.sudoTitle")}</span>
          <span className="text-muted-foreground max-w-sm text-sm text-pretty">
            {t("containers.terminal.sudoHint")}
          </span>
          {failure && <span className="text-destructive-fg text-xs">{failure}</span>}
          <Button onClick={connect} className="mt-1">
            {t("containers.terminal.unlock")}
          </Button>
        </div>
      ) : (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b px-5 py-2">
          {shellOptions.length > 1 ? (
            <SegmentedControl
              value={shell}
              onValueChange={setShell}
              options={shellOptions}
              className="font-mono"
            />
          ) : (
            shell && <span className="font-mono text-xs">{shell}</span>
          )}
          <span className="text-muted-foreground text-xs">
            {"user: "}
            {user}
            {" · "}
            {t("containers.terminal.recorded")}
          </span>
          <span className="ml-auto flex items-center gap-2">
            {state === "closed" && (
              <Button variant="outline" onClick={connect}>
                <RotateCw />
                {t("containers.terminal.reconnect")}
              </Button>
            )}
            {state === "connecting" && <Spinner className="text-muted-foreground" />}
            {sudoLeft > 0 && sudoLeft < 3_600_000 && (
              <span className="text-success flex items-center gap-1 text-xs">
                <ShieldCheck className="size-3.5" />
                {"sudo · "}
                {sudoText}
              </span>
            )}
          </span>
        </div>
      )}
      <div hidden={state === "gate"} className="min-h-0 flex-1 bg-terminal py-3 pr-1 pl-5">
        <div ref={host} className="size-full" />
      </div>
    </div>
  );
}
