import { QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { enableMapSet } from "immer";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "@/api/http";
import { TooltipProvider } from "@/components/ui/tooltip";
import { reportCrash, watchCrashes } from "@/composables/crash";
import { forgetLegacy, restorePersisted } from "@/composables/persist";
import { startI18n } from "@/i18n";
import { queryClient } from "@/queryClient";
import { router } from "@/router";
import "./style.css";

enableMapSet();
restorePersisted();
forgetLegacy();
await startI18n();
watchCrashes();

createRoot(document.getElementById("root")!, {
  onUncaughtError: (error, info) => {
    console.error(error);
    reportCrash(error, info.componentStack);
  },
  onCaughtError: (error, info) => {
    console.error(error);
    reportCrash(error, info.componentStack);
  },
}).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>
  </StrictMode>,
);
