import { Outlet } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import LinkedPathDialog from "@/components/LinkedPathDialog";
import SudoDialog from "@/components/SudoDialog";
import { Button } from "@/components/ui/button";
import { Toaster } from "@/components/ui/toast";
import { datePref, hourPref } from "@/composables/datetime";
import { useApplyTheme } from "@/composables/theme";
import { useStore } from "@/lib/store";
import { useSession } from "@/session";

export default function App() {
  const { t, i18n } = useTranslation();
  const session = useSession();
  const hours = useStore(hourPref);
  const dates = useStore(datePref);
  useApplyTheme();
  return (
    <>
      {session.unreachable ? (
        <div className="bg-background flex min-h-dvh flex-col items-center justify-center gap-4 p-6 text-center">
          <h1 className="text-lg font-medium">{t("app.unreachable")}</h1>
          <p className="text-muted-foreground text-sm max-w-sm">{t("app.unreachableHint")}</p>
          <Button onClick={() => location.reload()}>{t("app.reload")}</Button>
        </div>
      ) : (
        <Outlet key={`${i18n.language}:${hours}:${dates}`} />
      )}
      <LinkedPathDialog />
      <SudoDialog />
      <Toaster />
    </>
  );
}
