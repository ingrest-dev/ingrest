import { beforeEach, expect, it, vi } from "vite-plus/test";
import type { PgInstance, PgPitr as Pitr } from "@/api/gen";
import { render } from "../../../test/render";
import PgPitr from "./PgPitr";

const ID = "01960000-0000-7000-8000-0000000000bb";
const instance = { id: ID, name: "main", kind: "managed", major: 18 } as unknown as PgInstance;
let pitr: Pitr;
let pulls: number;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function state(upload: Pitr["upload"]): Pitr {
  return {
    configured: true,
    enabled: true,
    storage: "s1",
    storage_name: "nextcloud",
    storage_kind: "rclone",
    schedule: "@daily",
    keep_full: 7,
    backups: [],
    upload,
  } as unknown as Pitr;
}

beforeEach(() => {
  pulls = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "POST" && path === `/postgres/${ID}/pitr/pull`) {
      pulls++;
      return respond({ job_id: "job1", status: "queued" }, 202);
    }
    if (path === `/postgres/${ID}/pitr`) return respond(pitr);
    if (path.startsWith("/jobs/")) return respond({ id: "job1", status: "running", lines: [] });
    return respond({ items: [] });
  });
});

it("shows when WAL-G files were uploaded", async () => {
  pitr = state({
    remote: "igx:pg/pitr/i",
    uploaded_at: new Date(Date.now() - 120_000).toISOString(),
    pending: 0,
    size: 1024,
    local: true,
  });
  await using screen = await render(<PgPitr instance={instance} />);
  await expect.element(screen.getByText("uploaded 2 minutes ago")).toBeVisible();
  expect(document.body.textContent).not.toContain("Download from storage");
});

it("reports a failing upload", async () => {
  pitr = state({
    remote: "igx:pg/pitr/i",
    error: "connection refused",
    pending: 3,
    size: 1024,
    local: true,
  });
  await using screen = await render(<PgPitr instance={instance} />);
  await expect
    .element(screen.getByText("Upload to the storage fails: connection refused"))
    .toBeVisible();
  await expect.element(screen.getByText("not uploaded yet")).toBeVisible();
});

it("offers the download on a new server", async () => {
  pitr = state({ remote: "igx:pg/pitr/i", pending: 0, size: 0, local: false });
  await using screen = await render(<PgPitr instance={instance} />);
  const button = screen.getByRole("button", { name: "Download from storage" });
  await expect.element(button).toBeVisible();
  await button.click();
  await vi.waitFor(() => expect(pulls).toBe(1));
});

it("has no upload line for storages WAL-G writes itself", async () => {
  pitr = state(undefined);
  await using screen = await render(<PgPitr instance={instance} />);
  await expect.element(screen.getByText("nextcloud")).toBeVisible();
  expect(document.body.textContent).not.toContain("uploaded");
  expect(document.body.textContent).not.toContain("Download from storage");
});
