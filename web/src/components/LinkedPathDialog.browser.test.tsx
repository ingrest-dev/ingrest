import { afterEach, expect, test, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { confirmLinkedPaths } from "@/composables/linkedPath";
import { LOCAL_NODE } from "@/composables/node";
import LinkedPathDialog from "./LinkedPathDialog";

afterEach(() => vi.unstubAllGlobals());

test("the real paths are shown and each question gets its own answer", async () => {
  await using _screen = await render(<LinkedPathDialog />);
  const first = confirmLinkedPaths(LOCAL_NODE, ["/etc/one", "/srv/sites/b"]);
  const second = confirmLinkedPaths(LOCAL_NODE, ["/etc/two"]);
  await expect.element(page.getByText("/etc/one")).toBeVisible();
  await expect.element(page.getByText("/srv/sites/b")).toBeVisible();
  expect(page.getByText("/etc/two").query()).toBeNull();
  await page.getByRole("button", { name: "Continue" }).click();
  expect(await first).toBe(true);
  await expect.element(page.getByText("/etc/two")).toBeVisible();
  await page.getByRole("button", { name: "Cancel" }).click();
  expect(await second).toBe(false);
  await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
});

test("a long list scrolls and keeps the buttons in reach", async () => {
  await using _screen = await render(<LinkedPathDialog />);
  const paths = Array.from({ length: 200 }, (_, i) => `/srv/sites/b/${i}/${"x".repeat(80)}`);
  const answer = confirmLinkedPaths(LOCAL_NODE, paths);
  await expect.element(page.getByRole("listitem").first()).toBeVisible();
  expect(document.querySelectorAll("[role=alertdialog] li")).toHaveLength(200);
  await expect.element(page.getByRole("button", { name: "Continue" })).toBeInViewport({ ratio: 1 });
  await page.getByRole("button", { name: "Continue" }).click();
  expect(await answer).toBe(true);
});

test("the same path on another server is a question of its own that names the server", async () => {
  const seen: string[] = [];
  vi.stubGlobal("fetch", async (req: Request) => {
    seen.push(new URL(req.url).pathname);
    return Response.json({ id: "n1", name: "backup-host", remote: true });
  });
  await using _screen = await render(<LinkedPathDialog />);
  const here = confirmLinkedPaths(LOCAL_NODE, ["/srv/sites/b"]);
  const there = confirmLinkedPaths("n1", ["/srv/sites/b"]);
  await expect.element(page.getByText("/srv/sites/b")).toBeVisible();
  expect(page.getByText("Server:", { exact: false }).query()).toBeNull();
  await page.getByRole("button", { name: "Continue" }).click();
  expect(await here).toBe(true);
  await expect.element(page.getByText("Server: backup-host")).toBeVisible();
  await page.getByRole("button", { name: "Cancel" }).click();
  expect(await there).toBe(false);
  expect(seen).toEqual(["/api/v1/nodes/n1"]);
  await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
});
