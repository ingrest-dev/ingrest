import DiffReviewDialog from "@/components/DiffReviewDialog";
import { useTranslation } from "react-i18next";
import StickyApplyBar from "@/components/StickyApplyBar";
import { useTuning } from "./tuning";

type Props = Record<string, never>;
export default function WebServerTuningApply(_props: Props) {
  const { t } = useTranslation();
  const { changes, busy, flow, reset, check, saved, draft } = useTuning();
  const restart = !!saved?.quic_bpf !== !!draft?.quic_bpf;
  return (
    <>
      {changes > 0 && (
        <StickyApplyBar
          text={t("webserver.tuning.changed", { count: changes })}
          busy={busy}
          onDiscard={reset}
          onApply={check}
        />
      )}
      <DiffReviewDialog
        {...flow.dialog}
        title={t("webserver.tuning.reviewTitle")}
        hint={t(restart ? "webserver.tuning.restartHint" : "webserver.resolver.reviewHint")}
      />
    </>
  );
}
