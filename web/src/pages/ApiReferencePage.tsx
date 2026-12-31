import { useEffect } from "react";
import { ApiReferenceReact } from "@scalar/api-reference-react";
import "@scalar/api-reference-react/style.css";
import { signedFetch } from "@/api/csrf";
import { useTheme } from "@/composables/theme";

type Props = Record<string, never>;
export default function ApiReferencePage(_props: Props) {
  const { resolved } = useTheme();
  useEffect(() => {
    return () => {
      document.body.classList.remove("dark-mode", "light-mode");
    };
  }, []);
  const customCss = `
.scalar-app {
  --scalar-font: var(--font-sans);
  --scalar-font-code: var(--font-mono);
  --scalar-radius: 6px;
  --scalar-radius-lg: 10px;
  --scalar-radius-xl: 12px;
}
.light-mode, .dark-mode {
  --scalar-background-1: var(--background);
  --scalar-background-2: var(--muted);
  --scalar-background-3: var(--accent);
  --scalar-background-accent: color-mix(in oklab, var(--primary) 8%, transparent);
  --scalar-border-color: var(--border);
  --scalar-color-1: var(--foreground);
  --scalar-color-2: var(--muted-foreground);
  --scalar-color-3: var(--muted-foreground);
  --scalar-color-accent: var(--primary);
  --scalar-sidebar-background-1: var(--background);
  --scalar-sidebar-border-color: var(--border);
  --scalar-sidebar-item-hover-background: var(--muted);
  --scalar-sidebar-item-active-background: var(--muted);
  --scalar-sidebar-color-active: var(--foreground);
  --scalar-sidebar-search-background: var(--background);
  --scalar-sidebar-search-border-color: var(--border);
}
`;
  const configuration = {
    url: "/api/openapi.json",
    fetch: signedFetch,
    theme: "none" as const,
    customCss,
    forceDarkModeState: resolved === "dark" ? ("dark" as const) : ("light" as const),
    hideDarkModeToggle: true,
    hideClientButton: true,
    withDefaultFonts: false,
    telemetry: false,
    agent: {
      disabled: true,
    },
    showDeveloperTools: "never" as const,
    documentDownloadType: "json" as const,
    authentication: {
      preferredSecurityScheme: "bearer",
    },
    defaultOpenAllTags: false,
  };
  return (
    <div
      data-slot="api-reference"
      className="bg-background min-h-0 flex-1 scroll-py-1 overflow-auto"
    >
      <ApiReferenceReact configuration={configuration} />
    </div>
  );
}
