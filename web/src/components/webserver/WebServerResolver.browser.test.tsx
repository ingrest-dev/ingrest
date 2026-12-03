import { afterEach, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import WebServerResolver from "./WebServerResolver";

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

afterEach(() => vi.unstubAllGlobals());

it("drops a dry run that the form outgrew and applies only what was reviewed", async () => {
  const puts: { dryRun: boolean; servers: string[] }[] = [];
  let stored = ["9.9.9.9"];
  let release = () => {};
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (!url.pathname.endsWith("/webserver/resolver")) return json({ items: [] });
    if (input.method === "GET")
      return json({ custom: stored.length > 0, servers: stored, host: ["192.0.2.53"] });
    const dryRun = url.searchParams.get("dry_run") === "true";
    const body = (await input.json()) as { servers: string[] };
    puts.push({ dryRun, servers: body.servers });
    if (dryRun && puts.length === 1) await new Promise<void>((r) => (release = r));
    if (!dryRun) stored = body.servers;
    return json({ diff: `-resolver 9.9.9.9\n+resolver ${body.servers.join(" ") || "host"}\n` });
  });
  await using screen = await render(<WebServerResolver />);
  const selected = () =>
    document.querySelector("[role=tab][aria-selected=true]")?.textContent ?? "";
  const check = screen.getByRole("button", { name: "Check and apply" });
  const discard = screen.getByRole("button", { name: "Discard" });
  const dialog = () => document.querySelector("[role=dialog]");

  await expect.poll(selected).toBe("Custom");
  await expect.element(discard).not.toBeInTheDocument();
  await screen.getByRole("tab", { name: "MagicDNS" }).click();
  await expect.element(discard).toBeEnabled();
  await check.click();
  await expect.poll(() => puts.length).toBe(1);
  await screen.getByRole("tab", { name: "System" }).click();
  release();
  await expect.element(check).toBeEnabled();
  expect(dialog()).toBeNull();

  await check.click();
  await expect.poll(() => dialog()?.textContent).toContain("host");
  await screen.getByRole("button", { name: "Apply" }).click();
  await expect.poll(dialog).toBeNull();
  expect(puts).toEqual([
    { dryRun: true, servers: ["100.100.100.100"] },
    { dryRun: true, servers: [] },
    { dryRun: false, servers: [] },
  ]);
  await expect.element(discard).not.toBeInTheDocument();
  expect(selected()).toBe("System");
});
