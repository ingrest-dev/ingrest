import { afterEach, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import { i18n } from "@/i18n";
import WorkloadSheet from "./WorkloadSheet";

afterEach(() => {
  vi.unstubAllGlobals();
});

function serve(retention: number) {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const body =
      path === "/outbound"
        ? { connections: { settings: { retention_days: retention, learn_days: 0 } }, dns: {} }
        : { items: [] };
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
}

it("names the history it really has, capped by the 30-day view", async () => {
  for (const [retention, en, ru] of [
    [7, "over the last 7 days", "за последние 7 дней"],
    [90, "over the last 30 days", "за последние 30 дней"],
  ] as const) {
    for (const [lang, want] of [
      ["en", en],
      ["ru", ru],
    ] as const) {
      await i18n.changeLanguage(lang);
      serve(retention);
      await using _screen = await render(
        <WorkloadSheet workload="app" bothOn={false} pendingStart={false} open />,
      );
      await vi.waitFor(() => expect(document.body.textContent).toContain(want));
    }
  }
  await i18n.changeLanguage("en");
});
