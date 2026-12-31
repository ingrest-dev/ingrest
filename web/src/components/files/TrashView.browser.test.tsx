import { afterEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import type { TrashItem } from "@/api/gen";
import SudoDialog from "@/components/SudoDialog";
import { updateSession } from "@/session";
import { render } from "../../../test/render";
import TrashView from "./TrashView";

afterEach(() => {
  vi.unstubAllGlobals();
  updateSession({ sudoUntil: 0 });
});

function item(id: string, name: string): TrashItem {
  return {
    id,
    name,
    path: `/srv/sites/a/${name}`,
    type: "file",
    size: 10,
    actor: "admin",
    deleted_at: "2026-12-29T10:00:00Z",
    expires_at: "2027-01-05T10:00:00Z",
  };
}

function trashServer(items: TrashItem[]) {
  const state = { items, sudo: false, calls: [] as string[] };
  vi.stubGlobal("fetch", async (req: Request) => {
    const path = new URL(req.url).pathname.replace("/api/v1", "");
    if (req.method === "GET") return Response.json({ items: state.items, retention_days: 7 });
    state.calls.push(`${req.method} ${path}`);
    if (path === "/account/sudo/password") {
      state.sudo = true;
      return Response.json({ sudo_until: "2030-01-01T00:00:00Z" });
    }
    const id = path.split("/")[3];
    const hit = state.items.filter((i) => !id || i.id === id);
    if (!state.sudo && hit.some((i) => i.name === ".env"))
      return Response.json({ status: 403, code: "sudo_required" }, { status: 403 });
    state.items = state.items.filter((i) => !hit.includes(i));
    return id ? new Response(null, { status: 204 }) : Response.json({ removed: hit.length });
  });
  return state;
}

async function confirmSudo() {
  await vi.waitFor(() =>
    expect(document.querySelector("[role=dialog] input[type=password]")).not.toBeNull(),
  );
  const box = document.querySelector<HTMLElement>("[role=dialog]")!;
  box.querySelector<HTMLInputElement>("input[type=password]")!.focus();
  document.execCommand("insertText", false, "a very long password");
  box.querySelector<HTMLButtonElement>("button[type=submit]")!.click();
}

async function cancelSudo() {
  await vi.waitFor(() =>
    expect(document.querySelector("[role=dialog] input[type=password]")).not.toBeNull(),
  );
  document.querySelector<HTMLButtonElement>("[role=dialog] [data-slot=dialog-close]")!.click();
  await vi.waitFor(() =>
    expect(document.querySelector("[role=dialog] input[type=password]")).toBeNull(),
  );
}

it("deleting a secret file for good asks for sudo, a plain file does not", async () => {
  await page.viewport(1280, 800);
  const server = trashServer([item("i1", ".env"), item("i2", "note")]);
  await using screen = await render(
    <>
      <TrashView />
      <SudoDialog />
    </>,
  );
  const purge = async (name: string) => {
    const row = screen.getByRole("row").filter({ hasText: name });
    await row.getByRole("button", { name: "Delete permanently" }).click();
    await page.getByRole("alertdialog").getByRole("button", { name: "Delete permanently" }).click();
  };
  await purge("note");
  await vi.waitFor(() => expect(server.items.map((i) => i.id)).toEqual(["i1"]));
  await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
  expect(server.calls).toEqual(["DELETE /files/trash/i2"]);

  await purge(".env");
  await cancelSudo();
  expect(server.items.map((i) => i.id)).toEqual(["i1"]);
  const again = page.getByRole("alertdialog").getByRole("button", { name: "Delete permanently" });
  await expect.element(again).toBeEnabled();
  await again.click();
  await confirmSudo();
  await expect.element(screen.getByText("The trash is empty")).toBeVisible();
  await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
  expect(server.calls.slice(1)).toEqual([
    "DELETE /files/trash/i1",
    "DELETE /files/trash/i1",
    "POST /account/sudo/password",
    "DELETE /files/trash/i1",
  ]);
});

it("emptying a trash with a secret file asks for sudo once", async () => {
  await page.viewport(1280, 800);
  const server = trashServer([item("i1", ".env"), item("i2", "note")]);
  await using screen = await render(
    <>
      <TrashView />
      <SudoDialog />
    </>,
  );
  await screen.getByRole("button", { name: "Empty trash" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Empty trash" }).click();
  await confirmSudo();
  await expect.element(screen.getByText("The trash is empty")).toBeVisible();
  expect(server.items).toEqual([]);
  expect(server.calls).toEqual([
    "DELETE /files/trash",
    "POST /account/sudo/password",
    "DELETE /files/trash",
  ]);
});
