import { afterEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { tx } from "@/i18n";
import WebServerCacheZones from "./WebServerCacheZones";

afterEach(() => vi.unstubAllGlobals());

it("tells why a zone in use cannot be deleted", async () => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (url.pathname.endsWith("/webserver/cache-zones"))
      return Response.json({ items: [{ name: "shared" }, { name: "spare" }] });
    if (url.pathname.endsWith("/sites"))
      return Response.json({
        items: [{ id: "s1", name: "blog.example.com", spec: { cache: { zone: "shared" } } }],
      });
    return Response.json({ items: [] });
  });
  await using screen = await render(<WebServerCacheZones />);
  const remove = screen.getByRole("button", { name: tx("common.delete") });
  await expect.poll(() => remove.elements().length).toBe(2);
  await expect.element(remove.nth(0)).toBeDisabled();
  await expect.element(remove.nth(1)).toBeEnabled();
  await userEvent.hover(remove.nth(0).element().parentElement!);
  await expect
    .element(page.getByText(tx("webserver.cacheZones.inUse", { list: "blog.example.com" })))
    .toBeVisible();
});

it("discards an edit and checks it before applying", async () => {
  const puts: unknown[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (url.pathname.endsWith("/webserver/cache-zones")) {
      if (input.method === "PUT") {
        puts.push(await input.json());
        return Response.json({ dry_run: true, diff: "+ proxy_cache_path" });
      }
      return Response.json({ items: [{ name: "shared" }] });
    }
    return Response.json({ items: [] });
  });
  await using screen = await render(<WebServerCacheZones />);
  const check = screen.getByRole("button", { name: tx("common.checkApply") });
  const discard = screen.getByRole("button", { name: tx("common.discard") });
  const name = screen.getByRole("textbox", { name: tx("webserver.cacheZones.name") });
  await expect.element(name).toHaveValue("shared");
  await expect.element(check).toBeDisabled();
  await expect.element(discard).not.toBeInTheDocument();

  await userEvent.fill(name, "other");
  await expect.element(check).toBeEnabled();
  await discard.click();
  await expect.element(name).toHaveValue("shared");
  await expect.element(check).toBeDisabled();
  await expect.element(discard).not.toBeInTheDocument();

  await userEvent.fill(name, "other");
  await check.click();
  await expect.poll(() => puts.length).toBe(1);
});
