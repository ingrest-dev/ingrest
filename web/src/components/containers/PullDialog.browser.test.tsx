import { afterEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import PullDialog from "./PullDialog";

afterEach(() => {
  vi.unstubAllGlobals();
});

function serve() {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    let body: unknown = {};
    if (path === "/registries") body = { items: [] };
    else if (path.startsWith("/nodes/")) body = { name: "local", runtimes: [{ name: "docker" }] };
    return new Response(JSON.stringify(body), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });
  });
}

const digest =
  "ghcr.io/example-org/very-long-application-name@sha256:4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945";

it("keeps image suggestions inside the dialog and fills the field from a cut one", async () => {
  serve();
  for (const width of [414, 1440]) {
    await page.viewport(width, 900);
    for (const suggestions of [["nginx:1.29"], ["nginx:1.29", digest], [digest, digest + "0"]]) {
      await using screen = await render(<PullDialog open suggestions={suggestions} />);
      const box = await vi.waitFor(() => {
        const el = document.querySelector<HTMLElement>("[data-slot=dialog-content]");
        expect(el?.querySelectorAll("[data-chip]")).toHaveLength(suggestions.length);
        return el!;
      });
      const limit = box.getBoundingClientRect();
      const chips = [...box.querySelectorAll<HTMLElement>("[data-chip]")];
      expect({
        width,
        suggestions,
        inside: chips.map((c) => c.getBoundingClientRect().right <= limit.right + 1),
        titles: chips.map((c) => c.title),
      }).toEqual({
        width,
        suggestions,
        inside: suggestions.map(() => true),
        titles: suggestions,
      });
      chips.at(-1)!.click();
      await expect.element(screen.getByLabelText("Image")).toHaveValue(suggestions.at(-1));
    }
  }
  await page.viewport(414, 896);
});
