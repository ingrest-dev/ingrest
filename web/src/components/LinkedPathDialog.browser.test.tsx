import { expect, test } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { confirmLinkedPaths } from "@/composables/linkedPath";
import LinkedPathDialog from "./LinkedPathDialog";

test("the real paths are shown and each question gets its own answer", async () => {
  await using _screen = await render(<LinkedPathDialog />);
  const first = confirmLinkedPaths(["/etc/one", "/srv/sites/b"]);
  const second = confirmLinkedPaths(["/etc/two"]);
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
  const answer = confirmLinkedPaths(paths);
  await expect.element(page.getByRole("listitem").first()).toBeVisible();
  expect(document.querySelectorAll("[role=alertdialog] li")).toHaveLength(200);
  await expect.element(page.getByRole("button", { name: "Continue" })).toBeInViewport({ ratio: 1 });
  await page.getByRole("button", { name: "Continue" }).click();
  expect(await answer).toBe(true);
});
