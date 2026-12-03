import { beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import CatalogsSheet from "./CatalogsSheet";

const GIT = "01960000-0000-7000-8000-0000000000c1";

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/library/catalogs")
      return respond({
        items: [
          { id: "builtin", name: "Ingrest", kind: "builtin", apps: 3, url: "", public_key: "" },
          {
            id: GIT,
            name: "acme",
            kind: "git",
            apps: 2,
            url: "https://github.com/acme/apps.git",
            branch: "main",
            public_key: "RWQkey",
          },
        ],
      });
    return respond({});
  });
});

function dialogs() {
  return document.querySelectorAll('[role="dialog"]');
}

function assertOneSheet() {
  const all = dialogs();
  expect(all.length).toBe(1);
  expect(all[0]!.getAttribute("data-slot")).toBe("sheet-content");
}

function footerHeights() {
  const footer = document.querySelector('[data-slot="sheet-footer"]')!;
  return [...footer.querySelectorAll("button")].map((b) => b.getBoundingClientRect().height);
}

it("edits a catalog in a view inside the sheet and goes back", async () => {
  await using _screen = await render(<CatalogsSheet open />);
  const ui = page;
  await expect.element(ui.getByTitle("Edit")).toBeVisible();
  assertOneSheet();

  await ui.getByTitle("Edit").click();
  const url = ui.getByLabelText("Repository URL");
  await expect.element(url).toHaveValue("https://github.com/acme/apps.git");
  await expect.element(ui.getByRole("heading", { name: "Edit catalog" })).toBeVisible();
  assertOneSheet();
  expect(footerHeights()).toEqual([32, 32]);

  await url.fill("https://github.com/acme/other.git");
  await ui.getByRole("button", { name: "Back" }).click();
  await expect.element(ui.getByTitle("Edit")).toBeVisible();
  await expect.element(ui.getByLabelText("Repository URL")).not.toBeInTheDocument();
  assertOneSheet();

  await ui.getByTitle("Edit").click();
  await expect
    .element(ui.getByLabelText("Repository URL"))
    .toHaveValue("https://github.com/acme/apps.git");
  assertOneSheet();

  await ui.getByRole("button", { name: "Back" }).click();
  await ui.getByRole("button", { name: "Add catalog" }).click();
  await expect.element(ui.getByRole("heading", { name: "New catalog" })).toBeVisible();
  await expect.element(ui.getByLabelText("Repository URL")).toHaveValue("");
  const save = ui.getByRole("button", { name: "Add catalog" });
  await expect.element(save).toBeDisabled();
  await ui.getByLabelText("Name").fill("x");
  await ui.getByLabelText("Repository URL").fill("https://example.com/x.git");
  await ui.getByLabelText("minisign public key").fill("RWQ");
  await expect.element(save).toBeEnabled();
  assertOneSheet();
  expect(footerHeights()).toEqual([32, 32]);
});

it("reopening the sheet starts on the list", async () => {
  await using screen = await render(<CatalogsSheet open />);
  const ui = page;
  await ui.getByTitle("Edit").click();
  await expect.element(ui.getByLabelText("Repository URL")).toBeVisible();
  await screen.rerender(<CatalogsSheet open={false} />);
  await screen.rerender(<CatalogsSheet open />);
  await expect.element(ui.getByRole("heading", { name: "Catalogs" })).toBeVisible();
  await expect.element(ui.getByLabelText("Repository URL")).not.toBeInTheDocument();
});
