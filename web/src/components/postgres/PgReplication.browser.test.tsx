import { createRef } from "react";
import { beforeEach, expect, it, vi } from "vite-plus/test";
import type { PgInstance, PgReplication as Repl } from "@/api/gen";
import { act, render } from "../../../test/render";
import PgReplication, { type PgReplicationHandle } from "./PgReplication";
import PgReplicationSettings from "./PgReplicationSettings";
import DatabaseInstancePage from "@/pages/DatabaseInstancePage";

const ID = "01960000-0000-7000-8000-0000000000aa";
const REP = "01960000-0000-7000-8000-0000000000bb";
let repl: Repl;
let offlineOnly: boolean;
let listed: PgInstance[];
let posts: { method: string; path: string; body: Record<string, unknown> }[];

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const endpoint = {
  advertise: "192.0.2.10",
  port: 15432,
  applied: true,
  slot_keep_mb: 4096,
  created_at: "2026-11-14T10:00:00Z",
};
const replica = {
  id: "r1",
  label: "second / main",
  role: "ingrest_repl_0000000000bb",
  replica_instance: REP,
  sources: ["198.51.100.4"],
  client_addr: "198.51.100.4",
  state: "streaming" as const,
  lag_bytes: 2048,
  replay_lag_ms: 300,
  created_at: "2026-11-14T10:00:00Z",
};
const primary = { id: ID, name: "main", kind: "managed" } as unknown as PgInstance;

beforeEach(() => {
  posts = [];
  offlineOnly = false;
  listed = [];
  repl = { addresses: ["192.0.2.10", "10.0.0.5"], blockers: [], replicas: [] };
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method !== "GET") {
      const text = await input.text();
      posts.push({ method: input.method, path, body: text ? JSON.parse(text) : {} });
      if (path === "/replication")
        return respond({ node: "n2", instance: REP, replica: "r2", source: "", job_id: "j1" });
      if (path === "/replication/remove") return respond({ problems: [] });
      if (path === "/replication/resync") return new Response(null, { status: 204 });
      if (path === "/replication/promote")
        return respond({ node: "local", job_id: "jp", fenced: true, lsn: "" });
      if (path.endsWith("/unfence")) return new Response(null, { status: 204 });
      return respond({ job_id: "job1" }, 202);
    }
    if (path === `/postgres/${ID}/replication`) return respond(repl);
    if (path === "/postgres") return respond({ items: listed, extensions: [], runtimes: [] });
    if (/^\/postgres\/[^/]+\/(databases|roles|activity|dumps)$/.test(path)) return respond([]);
    if (path === "/nodes")
      return respond({
        items: [
          { id: "local", name: "local", online: true, remote: false, host: { hostname: "fra" } },
          { id: "n3", name: "third", online: false, remote: true, host: {} },
          ...(offlineOnly
            ? []
            : [{ id: "n2", name: "second", online: true, remote: true, host: {} }]),
        ],
      });
    if (path.startsWith("/jobs/")) return respond({ id: "job1", status: "running", lines: [] });
    return respond({ items: [] });
  });
});

it("asks to turn the endpoint on when it is off", async () => {
  const configure = vi.fn();
  await using screen = await render(<PgReplication instance={primary} onConfigure={configure} />);
  await expect.element(screen.getByText("Replication is off")).toBeVisible();
  await screen.getByRole("button", { name: "Turn on" }).click();
  expect(configure).toHaveBeenCalledOnce();
});

it("lists replicas and removes one with or without its standby", async () => {
  repl = { ...repl, endpoint, replicas: [replica] };
  await using screen = await render(<PgReplication instance={primary} />);
  await expect.element(screen.getByText("second / main")).toBeVisible();
  await expect.element(screen.getByText("Streaming")).toBeVisible();
  await expect.element(screen.getByText("192.0.2.10:15432")).toBeVisible();
  for (const keep of [false, true]) {
    await screen.getByRole("button", { name: "Actions" }).click();
    await screen.getByRole("menuitem", { name: "Remove replica" }).click();
    const dialog = screen.getByRole("alertdialog");
    await expect.element(dialog.getByText("Remove replica second / main?")).toBeVisible();
    if (keep) await dialog.getByRole("checkbox").click();
    await dialog.getByRole("button", { name: "Remove replica" }).click();
    await vi.waitFor(() =>
      expect(posts.filter((p) => p.path === "/replication/remove")).toHaveLength(keep ? 2 : 1),
    );
    await expect.element(screen.getByRole("alertdialog")).not.toBeInTheDocument();
  }
  const bodies = posts.filter((p) => p.path === "/replication/remove").map((p) => p.body);
  expect(bodies).toEqual([
    { primary_node: "local", primary_instance: ID, replica_instance: REP, keep_standby: false },
    { primary_node: "local", primary_instance: ID, replica_instance: REP, keep_standby: true },
  ]);
});

it("adds a replica on the first online node and points to its job", async () => {
  repl = { ...repl, endpoint };
  const ref = createRef<PgReplicationHandle>();
  await using screen = await render(<PgReplication ref={ref} instance={primary} />);
  await expect.element(screen.getByText("No replicas yet")).toBeVisible();
  await act(() => ref.current?.add());
  const dialog = screen.getByRole("dialog");
  await expect
    .element(dialog.getByRole("combobox").getByText("second", { exact: true }))
    .toBeVisible();
  await dialog.getByLabelText("Extra source addresses").fill("203.0.113.7, 203.0.113.8");
  await dialog.getByRole("button", { name: "Add replica" }).click();
  await expect.element(dialog.getByText("The copy runs on second")).toBeVisible();
  expect(posts.find((p) => p.path === "/replication")?.body).toEqual({
    primary_node: "local",
    primary_instance: ID,
    replica_node: "n2",
    name: "main",
    extra_sources: ["203.0.113.7", "203.0.113.8"],
  });
  await expect
    .element(dialog.getByRole("button", { name: "Open the job on second" }))
    .toBeVisible();
});

it("says why no node can be picked when the others are offline", async () => {
  repl = { ...repl, endpoint };
  offlineOnly = true;
  const ref = createRef<PgReplicationHandle>();
  await using screen = await render(<PgReplication ref={ref} instance={primary} />);
  await expect.element(screen.getByText("No replicas yet")).toBeVisible();
  await act(() => ref.current?.add());
  const dialog = screen.getByRole("dialog");
  await expect.element(dialog.getByText("No other node is online")).toBeVisible();
  await expect.element(dialog.getByRole("button", { name: "Add replica" })).toBeDisabled();
});

it("shows a standby and copies the admin password from its primary", async () => {
  const standby = {
    ...primary,
    id: REP,
    standby: {
      state: "streaming",
      receiver: "",
      host: "192.0.2.10",
      port: 15432,
      primary_instance: ID,
      primary_label: "fra / main",
    },
  } as unknown as PgInstance;
  await using screen = await render(<PgReplication instance={standby} />);
  await expect.element(screen.getByText("Not connected")).toBeVisible();
  await expect.element(screen.getByText("fra / main")).toBeVisible();
  await screen.getByRole("button", { name: "Copy admin password" }).click();
  await vi.waitFor(() =>
    expect(posts.find((p) => p.path === "/replication/resync")?.body).toEqual({
      replica_node: "local",
      replica_instance: REP,
      primary_instance: ID,
    }),
  );
});

it("holds the endpoint back while a blocker stands and saves it after", async () => {
  repl = { ...repl, blockers: ["hba_open"] };
  const access = vi.fn();
  await using screen = await render(<PgReplicationSettings instance={primary} onAccess={access} />);
  await expect
    .element(screen.getByText("Server access allows any address: pick a stricter preset first."))
    .toBeVisible();
  await expect.element(screen.getByRole("button", { name: "Turn on" })).toBeDisabled();
  await screen.getByRole("button", { name: "Server access" }).click();
  expect(access).toHaveBeenCalledOnce();
});

it("turns the endpoint on with the picked address", async () => {
  await using screen = await render(<PgReplicationSettings instance={primary} />);
  const input = screen.getByLabelText("Address for replicas");
  await expect.element(input).toHaveValue("192.0.2.10");
  await input.fill("203.0.113.1");
  await screen.getByLabelText("WAL kept, MB").fill("1024");
  await screen.getByRole("button", { name: "Turn on" }).click();
  await vi.waitFor(() =>
    expect(posts.find((p) => p.path === `/postgres/${ID}/replication/endpoint`)).toEqual({
      method: "PUT",
      path: `/postgres/${ID}/replication/endpoint`,
      body: { advertise: "203.0.113.1", slot_keep_mb: 1024 },
    }),
  );
});

it("locks turning the endpoint off while replicas exist", async () => {
  repl = { ...repl, endpoint, replicas: [replica] };
  await using screen = await render(<PgReplicationSettings instance={primary} />);
  await expect.element(screen.getByRole("button", { name: "Turn off" })).toBeDisabled();
});

const standbyInstance = {
  ...primary,
  id: REP,
  name: "rep",
  state: "running",
  standby: {
    state: "streaming",
    receiver: "streaming",
    host: "192.0.2.10",
    port: 15432,
    primary_instance: ID,
    primary_label: "fra / main",
  },
} as unknown as PgInstance;

it("promotes a standby from the page, with the primary marked down", async () => {
  listed = [standbyInstance];
  await using screen = await render(<DatabaseInstancePage id={REP} />, {
    path: `/database/${REP}#replication`,
  });
  await expect.element(screen.getByText("Standby of fra / main: read only")).toBeVisible();
  const nav = screen.getByRole("navigation", { name: "Sections" });
  for (const name of ["PITR", "Pooler"])
    await expect.element(nav.getByRole("button", { name: new RegExp(`^${name}`) })).toBeDisabled();
  await expect
    .element(nav.getByRole("button", { name: /^Replication/ }))
    .toHaveAttribute("aria-current", "page");
  await screen.getByRole("button", { name: "Promote" }).click();
  const dialog = screen.getByRole("alertdialog");
  await expect.element(dialog.getByText("Make rep the primary?")).toBeVisible();
  await dialog.getByRole("checkbox").click();
  await dialog.getByRole("button", { name: "Promote" }).click();
  await expect.element(screen.getByRole("dialog").getByText("Promoting rep")).toBeVisible();
  expect(posts.find((p) => p.path === "/replication/promote")?.body).toEqual({
    replica_node: "local",
    replica_instance: REP,
    primary_dead: true,
  });
});

it("shows a fenced instance and unfences it after the warning", async () => {
  listed = [
    {
      ...primary,
      state: "stopped",
      fenced: { at: "2026-11-14T10:00:00Z", reason: "failover to second / rep", clean: true },
    } as unknown as PgInstance,
  ];
  await using screen = await render(<DatabaseInstancePage id={ID} />, {
    path: `/database/${ID}#databases`,
  });
  await expect.element(screen.getByText("main is fenced")).toBeVisible();
  await expect.element(screen.getByText(/failover to second \/ rep/)).toBeVisible();
  await screen.getByRole("button", { name: "Unfence" }).click();
  const dialog = screen.getByRole("alertdialog");
  await expect.element(dialog.getByText("Unfence main?")).toBeVisible();
  expect(posts.some((p) => p.path.endsWith("/unfence"))).toBe(false);
  await dialog.getByRole("button", { name: "Unfence" }).click();
  await vi.waitFor(() => expect(posts.map((p) => p.path)).toContain(`/postgres/${ID}/unfence`));
});
