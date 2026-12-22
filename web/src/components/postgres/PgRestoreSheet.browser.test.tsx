import { beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { useState } from "react";
import type { PgDatabase, PgDump, PgRole } from "@/api/gen";
import { render } from "../../../test/render";
import PgRestoreSheet from "./PgRestoreSheet";

const ID = "01960000-0000-7000-8000-0000000000aa";
const dumps = [
  {
    id: "d1",
    file: "shop.dump",
    database: "shop",
    status: "succeeded",
    size: 1024,
    created_at: "2026-11-10T10:00:00Z",
  },
] as unknown as PgDump[];
const databases = [{ name: "shop", system: false }] as unknown as PgDatabase[];
const roles = [{ name: "app", login: true }] as unknown as PgRole[];
let sent: { path: string; body: Record<string, unknown> }[];

beforeEach(() => {
  sent = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method !== "GET") sent.push({ path, body: await input.json() });
    return new Response(JSON.stringify({ job_id: "job1" }), {
      status: 202,
      headers: { "Content-Type": "application/json" },
    });
  });
});

function layout() {
  const content = document.querySelector('[data-slot="sheet-content"]');
  expect(content, "restore opens as a sheet").not.toBeNull();
  expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
  const body = content!.querySelector('[data-slot="sheet-body"]');
  expect(body?.querySelector("form#pg-restore")).not.toBeNull();
  const footer = content!.querySelector('[data-slot="sheet-footer"]');
  expect(footer?.querySelector('button[form="pg-restore"]')).not.toBeNull();
  expect(body?.contains(footer!)).toBe(false);
  return footer!.querySelector<HTMLButtonElement>('button[form="pg-restore"]')!;
}

it("keeps the sheet layout through source and mode switches", async () => {
  function Host() {
    const [open, setOpen] = useState(false);
    return (
      <>
        <button type="button" onClick={() => setOpen(true)}>
          open
        </button>
        <PgRestoreSheet
          open={open}
          onOpenChange={setOpen}
          instanceId={ID}
          dumps={dumps}
          databases={databases}
          roles={roles}
        />
      </>
    );
  }
  render(<Host />);
  await userEvent.click(page.getByText("open", { exact: true }));
  await expect.element(page.getByText("Restore from a dump")).toBeVisible();
  expect(layout().disabled).toBe(false);

  await userEvent.click(page.getByText("File on the server"));
  expect(layout().disabled).toBe(true);
  await userEvent.fill(page.getByPlaceholder("/root/backup.dump"), "/root/x.dump");
  expect(layout().disabled).toBe(false);

  await userEvent.click(page.getByText("Into a new database"));
  expect(layout().disabled).toBe(true);
  await userEvent.fill(page.getByLabelText("New database name"), "shop_copy");
  expect(layout().disabled).toBe(false);

  await userEvent.click(page.getByText("Over the current database"));
  expect(layout().disabled).toBe(false);
  await userEvent.click(page.getByText("Into a new database"));
  await userEvent.click(page.getByText("Panel dump"));
  const submit = layout();
  expect(submit.disabled).toBe(false);

  await userEvent.click(submit);
  await expect.poll(() => sent.length).toBe(1);
  expect(sent[0]).toEqual({
    path: `/postgres/${ID}/restore`,
    body: { dump: "d1", path: "", mode: "new", database: "shop_copy", owner: "" },
  });
});
