import { afterEach, expect, it, vi } from "vite-plus/test";
import { sudoDone, sudoOpen } from "@/composables/sudo";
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

it("asks for sudo at the check and keeps the draft when it is canceled", async () => {
  let stored: string[] = [];
  let locked = true;
  let confirm = false;
  let asked = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (!url.pathname.endsWith("/webserver/resolver")) return json({ items: [] });
    if (input.method === "GET")
      return json({ custom: stored.length > 0, servers: stored, host: ["192.0.2.53"] });
    if (locked) return Response.json({ status: 403, code: "sudo_required" }, { status: 403 });
    const body = (await input.json()) as { servers: string[] };
    if (url.searchParams.get("dry_run") !== "true") stored = body.servers;
    return json({ diff: "+resolver 100.100.100.100\n" });
  });
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    asked++;
    if (confirm) locked = false;
    queueMicrotask(() => sudoDone(confirm));
  });
  try {
    await using screen = await render(<WebServerResolver />);
    const check = screen.getByRole("button", { name: "Check and apply" });
    const magic = screen.getByRole("tab", { name: "MagicDNS" });
    await magic.click();
    await check.click();
    await expect.poll(() => asked).toBe(1);
    await expect.element(check).toBeEnabled();
    await expect.element(magic).toHaveAttribute("aria-selected", "true");
    expect(document.querySelector("[role=dialog]")).toBeNull();

    confirm = true;
    await check.click();
    await screen.getByRole("button", { name: "Apply" }).click();
    await expect.poll(() => stored).toEqual(["100.100.100.100"]);
    expect(asked).toBe(2);
  } finally {
    stop();
  }
});
