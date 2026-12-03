import { useTranslation } from "react-i18next";
import { useEffect, useRef } from "react";
import { useDeadline } from "@/composables/deadline";
import { Check, Timer } from "lucide-react";
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { confirmSshPort, revertSshPort } from "@/api/gen";
import StickyApplyBar from "@/components/StickyApplyBar";
import { notifyError, notifySuccess, notifyWarning } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";

const SSH_FINISH = ["ssh", "finish"];
let finished: string | undefined;

export function useSshFinishing() {
  return useIsMutating({ mutationKey: SSH_FINISH }) > 0;
}

type Props = Record<string, never>;
export default function SshPendingBar(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery(queries.ssh());
  const pending = status.data?.pending;
  const portMoved = !!pending && pending.port !== pending.previous;
  const run = useMutation({
    mutationKey: SSH_FINISH,
    mutationFn: (action: "confirm" | "revert") =>
      withSudo(() => (action === "confirm" ? confirmSshPort() : revertSshPort())),
    onSettled: async () => {
      await qc.invalidateQueries({ queryKey: ["ssh"] });
      await qc.invalidateQueries({ queryKey: ["firewall"] });
    },
  });
  const secondsLeft = useDeadline(pending?.deadline, () => {
    setTimeout(() => void qc.invalidateQueries({ queryKey: ["ssh"] }), 1500);
  });
  const windowSeconds = 180;
  const lastPending = useRef(pending);
  useEffect(() => {
    const before = lastPending.current;
    lastPending.current = pending;
    if (before && !pending && before.deadline !== finished)
      notifyWarning(
        before.port !== before.previous
          ? t("ssh.pending.expired", { previous: before.previous })
          : t("ssh.pending.listenExpired"),
      );
  }, [pending, t]);
  async function finish(action: "confirm" | "revert") {
    const p = pending;
    if (!p) return;
    finished = p.deadline;
    try {
      await run.mutateAsync(action);
      const moved = p.port !== p.previous;
      notifySuccess(
        action === "confirm"
          ? moved
            ? t("ssh.pending.confirmed", { port: p.port, previous: p.previous })
            : t("ssh.pending.listenConfirmed")
          : moved
            ? t("ssh.pending.reverted", { previous: p.previous })
            : t("ssh.pending.listenReverted"),
      );
    } catch (err) {
      notifyError(err);
    }
  }
  return (
    <>
      {pending && secondsLeft > 0 ? (
        <StickyApplyBar
          icon={Timer}
          text={
            portMoved
              ? t("ssh.pending.title", { n: secondsLeft, port: pending.port })
              : t("ssh.pending.listenTitle", { n: secondsLeft })
          }
          sub={
            portMoved
              ? t("ssh.pending.sub", { port: pending.port, previous: pending.previous })
              : t("ssh.pending.listenSub")
          }
          progress={secondsLeft / windowSeconds}
          discardLabel={
            portMoved
              ? t("ssh.pending.revert", { previous: pending.previous })
              : t("ssh.pending.listenRevert")
          }
          action={t("ssh.pending.confirm")}
          actionIcon={Check}
          busy={run.isPending}
          onDiscard={() => {
            void finish("revert");
          }}
          onApply={() => {
            void finish("confirm");
          }}
        />
      ) : null}
    </>
  );
}
