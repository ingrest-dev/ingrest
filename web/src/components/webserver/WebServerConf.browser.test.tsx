import { afterEach, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import WebServerConf from "./WebServerConf";

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

afterEach(() => vi.unstubAllGlobals());

it("drops a dry run that the editor outgrew and applies only what was reviewed", async () => {
  const puts: { dryRun: boolean; conf: string; base: string }[] = [];
  let server = { content: "a;\n", base: "b1" };
  let release = () => {};
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (!url.pathname.endsWith("/webserver/conf")) return json({ items: [] });
    if (input.method === "GET") return json({ ...server, drift: [], extra: [] });
    const dryRun = url.searchParams.get("dry_run") === "true";
    const body = (await input.json()) as { conf: string; base: string };
    puts.push({ dryRun, ...body });
    if (dryRun && puts.length === 1) await new Promise<void>((r) => (release = r));
    if (!dryRun) server = { content: `${body.conf}\n`, base: "b2" };
    return json({ dry_run: dryRun, diff: `+${body.conf}` });
  });
  await using screen = await render(<WebServerConf />);
  const editor = () => document.querySelector<HTMLElement>(".cm-content")!;
  const check = screen.getByRole("button", { name: "Check and apply" });
  const dialog = () => document.querySelector("[role=dialog]");
  await expect.poll(() => editor()?.textContent).toContain("a;");
  await userEvent.click(editor());
  await userEvent.keyboard("{Control+End}x;");
  await check.click();
  await expect.poll(() => puts.length).toBe(1);
  await userEvent.click(editor());
  await userEvent.keyboard("{Control+End}y;");
  release();
  await expect.element(check).toBeEnabled();
  expect(dialog()).toBeNull();

  await check.click();
  await expect.poll(() => dialog()?.textContent).toContain("x;y;");
  await screen.getByRole("button", { name: "Apply" }).click();
  await expect.poll(dialog).toBeNull();
  await expect.element(check).toBeDisabled();
  await expect.element(screen.getByRole("button", { name: "Discard" })).toBeDisabled();
  expect(puts.map((p) => [p.dryRun, p.conf, p.base])).toEqual([
    [true, "a;\nx;", "b1"],
    [true, "a;\nx;y;", "b1"],
    [false, "a;\nx;y;", "b1"],
  ]);
  expect(server).toEqual({ content: "a;\nx;y;\n", base: "b2" });
});
