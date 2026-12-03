import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Site } from "@/api/gen";
import { render } from "../../../test/render";
import SiteEditPage from "@/pages/SiteEditPage";

const ID = "01960000-0000-7000-8000-0000000000d1";

const site = {
  id: ID,
  node_id: "local",
  name: "web",
  type: "static",
  enabled: true,
  spec: { domains: ["web.test"], static: {} },
  created_at: "2026-11-01T00:00:00Z",
  updated_at: "2026-11-01T00:00:00Z",
} as unknown as Site;

let puts: Site["spec"][] = [];
let kernel: Record<string, unknown> | null = null;
let kernelReads = 0;
let globalOff = false;

beforeEach(() => {
  puts = [];
  kernel = null;
  globalOff = false;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (path === "/webserver/kernel") kernelReads++;
    if (path === "/webserver/kernel")
      return kernel ? Response.json(kernel) : Response.json({}, { status: 403 });
    if (path === "/webserver/files")
      return Response.json({
        groups: [],
        hidden: globalOff ? { off: true } : {},
        symlinks: "owner",
      });
    if (input.method === "PUT" && path === `/sites/${ID}`) {
      const body = (await input.json()) as Site;
      puts.push(body.spec);
      const allow = body.spec.hidden?.allow ?? [];
      const bad = allow.findIndex((p) => p.includes("*") && !p.startsWith("*") && !p.endsWith("*"));
      if (bad >= 0)
        return Response.json(
          {
            status: 422,
            title: "Unprocessable Entity",
            errors: [
              {
                location: `body.spec.hidden.allow[${bad}]`,
                message: "* goes at the start or the end",
              },
            ],
          },
          { status: 422 },
        );
      return Response.json({ dry_run: true, changed: true, diff: "+x", site: body });
    }
    if (path === `/sites/${ID}`) return Response.json(site);
    if (path === "/sites") return Response.json({ items: [site] });
    if (path === "/certificates") return Response.json({ items: [] });
    if (path.endsWith("/config"))
      return Response.json({
        applied: true,
        content: "",
        drift: [],
        extra: [],
        path: "http.d/web.conf",
        routes: [],
      });
    return Response.json({}, { status: 404 });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("edits the site exceptions as part of the draft", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#security` },
  );
  const hide = screen.getByRole("switch", { name: "Hide service files" });
  const input = screen.getByRole("textbox", { name: "Exceptions" });
  const changes = () =>
    [...document.querySelectorAll("p,span")].find((e) => /^\d+ changes?$/.test(e.textContent ?? ""))
      ?.textContent;
  await expect.element(hide).toBeChecked();
  expect(changes()).toBeUndefined();

  await hide.click();
  await expect.element(input).toBeDisabled();
  await expect.poll(changes).toBe("1 change");
  await hide.click();
  await expect.element(input).toBeEnabled();
  await expect.poll(changes).toBeUndefined();

  await userEvent.click(input);
  await userEvent.keyboard("env.local{Enter}a*b{Enter}");
  await expect.poll(changes).toBe("1 change");
  await expect.element(screen.getByText("env.local", { exact: true })).toBeVisible();
  await expect.element(screen.getByText("a*b", { exact: true })).toBeVisible();
  await screen.getByRole("button", { name: "Check and apply" }).click();
  await expect.element(screen.getByText("a*b: * goes at the start or the end")).toBeVisible();
  expect(puts.at(-1)?.hidden).toEqual({ allow: ["env.local", "a*b"] });
  await page.getByRole("dialog").getByRole("button", { name: "Close" }).first().click();
  await expect.poll(() => document.querySelector("[role=dialog]")).toBeNull();

  await hide.click();
  await screen.getByRole("button", { name: "Check and apply" }).click();
  await expect.poll(() => puts.length).toBe(2);
  expect(puts.at(-1)?.hidden).toEqual({ off: true, allow: ["env.local", "a*b"] });
});

it("says the kernel rules close hidden files only while they run", async () => {
  await page.viewport(1440, 900);
  const note = /The web server process itself cannot open them either/;
  for (const [state, off, shown] of [
    ["active", false, true],
    ["active", true, false],
    ["pending", false, false],
    ["unavailable", false, false],
    ["off", false, false],
  ] as const) {
    kernel = { state, denials: true };
    globalOff = off;
    kernelReads = 0;
    await using screen = await render(
      <div className="flex h-[900px] flex-col">
        <SiteEditPage id={ID} />
      </div>,
      { path: `/sites/${ID}#security` },
    );
    const hide = screen.getByRole("switch", { name: "Hide service files" });
    await expect.element(hide).toBeChecked();
    if (shown) {
      await expect.element(screen.getByText(note)).toBeVisible();
      await hide.click();
      await expect.element(screen.getByText(note)).not.toBeInTheDocument();
    } else {
      await expect.element(screen.getByText("Exceptions")).toBeVisible();
      await expect.poll(() => kernelReads).toBeGreaterThan(0);
      await new Promise((r) => setTimeout(r, 100));
      expect(document.body.textContent).not.toMatch(note);
    }
  }
});
