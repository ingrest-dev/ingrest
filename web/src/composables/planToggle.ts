import { useState } from "react";
import { useQueryFlag } from "@/composables/queryFlag";

export function usePlanToggle() {
  const [settingsOpen, setSettingsOpen] = useQueryFlag("settings");
  const [planOpen, setPlanOpen] = useState(false);
  const [planEnable, setPlanEnable] = useState(true);
  function plan(enable: boolean) {
    setPlanEnable(enable);
    setPlanOpen(true);
    setSettingsOpen(false);
  }
  return {
    settingsOpen,
    setSettingsOpen,
    plan,
    planDialog: { open: planOpen, onOpenChange: setPlanOpen, enable: planEnable },
  };
}
