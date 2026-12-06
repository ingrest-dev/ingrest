import { useTranslation } from "react-i18next";
import { TriangleAlert } from "lucide-react";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { useNodeCompat } from "@/composables/nodeSwitch";

const HINTS = {
  behind: "nodes.compat.behindHint",
  unsupported: "nodes.compat.unsupportedHint",
  ahead: "nodes.compat.aheadHint",
} as const;

export default function NodeCompatAlert() {
  const { t } = useTranslation();
  const { compat, version } = useNodeCompat();
  const hint = compat && compat !== "current" ? HINTS[compat] : undefined;
  if (!hint) return null;
  return (
    <Alert variant="warning" data-slot="node-compat">
      <TriangleAlert />
      <AlertDescription className="text-pretty">
        {t(hint, { version: version || "?" })}
      </AlertDescription>
    </Alert>
  );
}
