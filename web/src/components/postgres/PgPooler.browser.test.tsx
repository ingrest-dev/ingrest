import { createRef } from "react";
import { beforeEach, expect, it, vi } from "vite-plus/test";
import type { PgInstance } from "@/api/gen";
import { act, render } from "../../../test/render";
import PgPooler from "./PgPooler";

const ID = "01960000-0000-7000-8000-0000000000aa";
let deletes: number;
let pooled: { id: string; kind: string; name: string; database: string; pooled: boolean }[];
let serverSocket: boolean;
let upgrade: boolean;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  deletes = 0;
  serverSocket = false;
  upgrade = false;
  pooled = [{ id: "lib1", kind: "library", name: "wiki", database: "wiki", pooled: true }];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "DELETE" && path === `/postgres/${ID}/pooler`) {
      deletes++;
      return respond({ job_id: "job1" }, 202);
    }
    if (path === `/postgres/${ID}/pooler`)
      return respond({
        enabled: true,
        state: "running",
        host: "ingrest-pgb-main",
        port: 6432,
        settings: { pool_mode: "transaction", databases: [] },
        pooled,
        server_socket: serverSocket,
        upgrade,
      });
    if (path === `/postgres/${ID}/pooler/pools`) return respond([]);
    if (path.startsWith("/jobs/")) return respond({ id: "job1", status: "running", lines: [] });
    return respond({ items: [], points: [] });
  });
});

it("turns the pooler off while apps are pooled, after the warning", async () => {
  const ref = createRef<{ disable: () => void }>();
  const instance = { id: ID, name: "main", kind: "managed" } as unknown as PgInstance;
  await using screen = await render(<PgPooler ref={ref} instance={instance} />);
  await expect.element(screen.getByText("wiki", { exact: true }).first()).toBeVisible();
  await act(() => ref.current?.disable());
  const dialog = screen.getByRole("alertdialog");
  await expect
    .element(dialog.getByText(/apps that connect through the pooler lose the database/))
    .toBeVisible();
  expect(deletes).toBe(0);
  await dialog.getByRole("button", { name: "Turn off" }).click();
  await vi.waitFor(() => expect(deletes).toBe(1));
  await expect
    .element(screen.getByRole("dialog").getByText("Turning off the pooler of main"))
    .toBeVisible();
});

const paths = [
  {
    name: "the socket",
    socket: true,
    recreate: false,
    upgrade: false,
    text: "To the server over its unix socket",
  },
  {
    name: "TCP before the instance recreate",
    socket: false,
    recreate: true,
    upgrade: true,
    text: "To the server over TCP; recreate the instance for the socket",
  },
  {
    name: "TCP before the pooler recreate",
    socket: false,
    recreate: false,
    upgrade: true,
    text: "To the server over TCP until the pooler is recreated",
  },
  {
    name: "TCP for a hand-made hba",
    socket: false,
    recreate: false,
    upgrade: false,
    text: "To the server over TCP: pg_hba.conf is not a panel preset or has a local trust rule",
  },
];

for (const c of paths) {
  it(`says the pooler reaches the server over ${c.name}`, async () => {
    serverSocket = c.socket;
    upgrade = c.upgrade;
    const instance = {
      id: ID,
      name: "main",
      kind: "managed",
      recreate: c.recreate,
    } as unknown as PgInstance;
    await using screen = await render(<PgPooler instance={instance} />);
    await expect.element(screen.getByText(c.text, { exact: true })).toBeVisible();
  });
}
