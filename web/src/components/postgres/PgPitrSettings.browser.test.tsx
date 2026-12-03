import { beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { PgInstance, PgPitr } from "@/api/gen";
import { render } from "../../../test/render";
import PgPitrSettings, { walOverhead } from "./PgPitrSettings";

const ID = "01960000-0000-7000-8000-0000000000cc";
const instance = { id: ID, name: "main", kind: "managed", major: 18 } as unknown as PgInstance;
let pitr: PgPitr;
let sent: unknown[];

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  sent = [];
  pitr = {
    configured: true,
    enabled: true,
    storage: "s1",
    storage_name: "box",
    storage_kind: "sftp",
    schedule: "@daily",
    keep_full: 7,
    compression: "lz4",
    archive_timeout: 120,
    backups: [],
  } as unknown as PgPitr;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === `/postgres/${ID}/pitr` && input.method === "PUT") {
      const body = await input.json();
      sent.push(body);
      pitr = { ...pitr, ...body };
      return respond({ pitr });
    }
    if (path === `/postgres/${ID}/pitr`) return respond(pitr);
    if (path === "/backups")
      return respond({
        storages: [
          { id: "s1", name: "box", kind: "sftp", url: "sftp://u1@box", features: { pitr: true } },
        ],
        sets: [],
      });
    return respond({ items: [] });
  });
});

function cost() {
  return document.querySelector("[data-testid=pitr-wal-cost]")?.textContent ?? "";
}

it("explains the cost of each choice and saves both settings", async () => {
  await page.viewport(400, 800);
  await using screen = await render(<PgPitrSettings instance={instance} />);
  const trigger = (id: string) => () =>
    JSON.stringify(document.getElementById(id)?.textContent ?? "");
  await expect.poll(trigger("pitr-interval")).toContain("2 minutes");
  await expect.poll(trigger("pitr-compression")).toContain("lz4");
  expect(cost()).toContain("at most 2 minutes of changes");
  expect(cost()).toContain(
    "lz4 stores a nearly empty one in about 64\u00a0KB, up to 45\u00a0MB a day",
  );

  await screen.getByLabelText("Archive WAL at least every").click();
  await screen.getByRole("option", { name: "5 minutes", exact: true }).click();
  await expect.poll(cost).toContain("up to 18\u00a0MB a day");
  await screen.getByLabelText("Compression").click();
  await screen.getByRole("option", { name: /^zstd/ }).click();
  await expect.poll(cost).toContain("zstd stores a nearly empty one in about 1\u00a0KB");
  expect(document.body.scrollWidth).toBeLessThanOrEqual(400);

  await userEvent.click(screen.getByRole("button", { name: "Save" }));
  await expect.poll(() => sent.at(-1)).toMatchObject({ compression: "zstd", archive_timeout: 300 });
});

it("keeps the numbers in one place", () => {
  expect(walOverhead("lz4", 60)).toEqual({ each: 65536, day: 1440 * 65536 });
  expect(walOverhead("zstd", 3600)).toEqual({ each: 1024, day: 24 * 1024 });
});
