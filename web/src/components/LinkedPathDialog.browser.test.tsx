import { expect, test } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { confirmLinkedPath } from "@/composables/linkedPath";
import LinkedPathDialog from "./LinkedPathDialog";

test("the real path is shown and each question gets its own answer", async () => {
  await using _screen = await render(<LinkedPathDialog />);
  const first = confirmLinkedPath("/etc/one");
  const second = confirmLinkedPath("/etc/two");
  await expect.element(page.getByText("/etc/one")).toBeVisible();
  await page.getByRole("button", { name: "Write there" }).click();
  expect(await first).toBe(true);
  await expect.element(page.getByText("/etc/two")).toBeVisible();
  await page.getByRole("button", { name: "Cancel" }).click();
  expect(await second).toBe(false);
  await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
});
