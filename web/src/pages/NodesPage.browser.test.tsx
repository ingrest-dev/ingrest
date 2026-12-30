import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { NodeItem } from "@/api/gen";
import SettingsPanelName from "@/components/settings/SettingsPanelName";
import NodeSwitcher from "@/components/shell/NodeSwitcher";
import { SidebarProvider } from "@/components/ui/sidebar";
import { currentNode, LOCAL_NODE, setCurrentNode } from "@/composables/node";
import { useRoute } from "@/lib/nav";
import { render } from "../../test/render";
import NodesPage from "./NodesPage";

const REMOTE = "01a1d000-0000-7000-8000-000000000002";
const host = (hostname: string) => ({
  hostname,
  os: "linux",
  platform: "debian",
  version: "13",
  kernel: "6.12",
  arch: "x86_64",
  cpus: 1,
  memory_total: 1,
  swap_total: 0,
  uptime_seconds: 60,
  addrs: [],
});
let nodes: NodeItem[];
let patches: { id: string; name: string; header: string | null }[];

function item(id: string) {
  return nodes.find((n) => n.id === id)!;
}

beforeEach(() => {
  patches = [];
  nodes = [
    {
      id: "local",
      name: "local",
      remote: false,
      online: true,
      created_at: "2026-11-01T00:00:00Z",
      host: host("web1"),
      runtimes: [],
    },
    {
      id: REMOTE,
      name: "edge-2",
      remote: true,
      online: true,
      address: "198.51.100.2",
      created_at: "2026-11-01T00:00:00Z",
      host: host("edge2"),
      runtimes: [],
    },
  ];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const json = (body: unknown, status = 200) =>
      Response.json(body, {
        status,
        headers: {
          "Content-Type": status >= 400 ? "application/problem+json" : "application/json",
        },
      });
    if (input.method === "PATCH" && path.startsWith("/nodes/")) {
      const id = path.slice("/nodes/".length);
      const name = ((await input.json()) as { name: string }).name.trim();
      patches.push({ id, name, header: input.headers.get("X-Ingrest-Node") });
      const next = name || (id === "local" ? "local" : "");
      if (!next)
        return json(
          { status: 400, code: "name_required", detail: "a remote node needs a name" },
          400,
        );
      if (nodes.some((n) => n.id !== id && n.name === next))
        return json(
          { status: 409, code: "name_taken", detail: "another node already has this name" },
          409,
        );
      item(id).name = next;
      return json(item(id));
    }
    if (path === "/nodes") return json({ items: nodes });
    if (path === "/nodes/local") return json(item("local"));
    if (path === "/agent") return json({ controllers: [], fingerprint: "" });
    if (path === "/nodes/endpoint")
      return json({
        enabled: true,
        port: 42010,
        listening: true,
        address: "203.0.113.7:42010",
        fingerprint: "",
      });
    return json({ items: [] });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

const hostCount = (name: string, hostname: string) => {
  const row = [...document.querySelectorAll("tbody tr")].find((r) => r.textContent?.includes(name));
  return row?.textContent?.split(hostname).length ?? 0;
};

const switcher = () => document.querySelector('[data-sidebar="menu-button"]')?.textContent ?? "";

async function rename(row: string, value: string) {
  await page
    .getByRole("row", { name: new RegExp(row) })
    .getByRole("button", { name: "Rename" })
    .click();
  const input = page.getByRole("dialog").getByLabelText("Name", { exact: true });
  await expect.element(input).toBeVisible();
  await userEvent.clear(input);
  if (value) await userEvent.fill(input, value);
  await page.getByRole("dialog").getByRole("button", { name: "Save" }).click();
}

async function renamePanel(value: string) {
  const input = page.getByLabelText("Name", { exact: true });
  await userEvent.clear(input);
  if (value) await userEvent.fill(input, value);
  await page.getByRole("button", { name: "Save" }).click();
  await expect.element(input).toHaveValue(value);
  await expect.element(page.getByRole("button", { name: "Save" })).toBeDisabled();
}

it("renames the panel in settings and a remote node here; every step shows the same name in the switcher", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(
    <SidebarProvider>
      <div className="w-60">
        <NodeSwitcher />
      </div>
      <NodesPage />
      <SettingsPanelName />
    </SidebarProvider>,
    { path: "/nodes" },
  );
  await expect.poll(switcher).toContain("web1");
  await expect
    .element(page.getByRole("row", { name: /web1/ }).getByText("203.0.113.7:42010"))
    .toBeVisible();
  await expect
    .element(page.getByRole("row", { name: /edge-2/ }).getByText("198.51.100.2"))
    .toBeVisible();
  expect(
    page
      .getByRole("row", { name: /edge-2/ })
      .getByRole("button", { name: "Reconnect" })
      .elements(),
  ).toHaveLength(1);
  expect(
    page.getByRole("row", { name: /web1/ }).getByRole("button", { name: "Reconnect" }).elements(),
  ).toHaveLength(0);
  expect(
    page.getByRole("row", { name: /web1/ }).getByRole("button", { name: "Rename" }).elements(),
  ).toHaveLength(0);
  expect(
    page
      .getByRole("row", { name: /edge-2/ })
      .getByRole("button", { name: "Rename" })
      .elements(),
  ).toHaveLength(1);
  await expect.element(page.getByLabelText("Name", { exact: true })).toHaveValue("");
  expect(hostCount("web1", "web1")).toBe(2);
  expect(hostCount("edge-2", "edge2")).toBe(2);
  await page.getByRole("button", { name: "web1" }).click();
  const item = page.getByRole("menuitem", { name: /web1/ });
  await expect.element(item).toBeVisible();
  expect(item.element().textContent?.split("web1").length).toBe(2);
  await userEvent.keyboard("{Escape}");
  await expect.element(page.getByRole("menu")).not.toBeInTheDocument();

  await renamePanel("Prod panel");
  await expect.element(page.getByRole("row", { name: /Prod panel/ })).toBeVisible();
  await expect.poll(switcher).toContain("Prod panel");
  expect(hostCount("Prod panel", "web1")).toBe(2);
  expect(patches.at(-1)).toEqual({ id: "local", name: "Prod panel", header: "local" });

  await rename("edge-2", "edge-west");
  await expect.element(page.getByRole("row", { name: /edge-west/ })).toBeVisible();
  await expect.poll(switcher).toContain("Prod panel");

  await rename("edge-west", "Prod panel");
  await expect.element(page.getByText("another node already has this name")).toBeVisible();
  expect(nodes.map((n) => n.name)).toEqual(["Prod panel", "edge-west"]);
  await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
  await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
  expect(
    page
      .getByRole("row", { name: /Prod panel/ })
      .getByRole("button", { name: "Rename" })
      .elements(),
  ).toHaveLength(0);

  await renamePanel("");
  await expect.element(page.getByRole("row", { name: /web1/ })).toBeVisible();
  await expect.poll(switcher).toContain("web1");
  expect(nodes.map((n) => n.name)).toEqual(["local", "edge-west"]);
  expect(hostCount("web1", "web1")).toBe(2);
});

it("marks a node whose API level differs from the controller", async () => {
  const badge = () =>
    [...document.querySelectorAll("tbody tr")]
      .find((r) => r.textContent?.includes("edge-2"))
      ?.querySelector("[data-slot=node-compat]");
  const steps: [string, Partial<NodeItem>, string | null][] = [
    ["same level", { version: "0.3.0", compat: "current", api_level: 1 }, null],
    ["release before levels", { version: "0.2.0", compat: "behind", api_level: 0 }, "older"],
    ["far behind", { version: "0.1.0", compat: "unsupported", api_level: -1 }, "too old"],
    [
      "newer node",
      { version: "0.4.0", compat: "ahead", api_level: 2 },
      "newer than the controller",
    ],
    [
      "offline, level unknown",
      { online: false, version: undefined, compat: undefined, api_level: undefined },
      null,
    ],
  ];
  for (const [name, patch, want] of steps) {
    Object.assign(item(REMOTE), { online: true }, patch);
    await using screen = await render(<NodesPage />);
    await vi.waitFor(() => expect(screen.container.textContent, name).toContain("edge-2"));
    expect(badge()?.textContent ?? null, name).toBe(want);
    if (want) expect(badge()?.getAttribute("title"), name).toContain(item(REMOTE).version!);
    expect(
      [...document.querySelectorAll("tbody tr")]
        .find((r) => r.textContent?.includes("web1"))
        ?.querySelector("[data-slot=node-compat]"),
      `${name}: local row`,
    ).toBeNull();
  }
});

function Where() {
  return <output>{useRoute().fullPath}</output>;
}

it.each([
  { name: "a connected node", wanted: REMOTE, online: true, path: "/", node: REMOTE },
  { name: "this server", wanted: "local", online: true, path: "/", node: LOCAL_NODE },
  { name: "a node that is offline", wanted: REMOTE, online: false, path: "/nodes", node: "" },
  { name: "an unknown node", wanted: "nope", online: true, path: "/nodes", node: "" },
])("opens $name from a link and drops it from the address", async (c) => {
  const start = c.wanted === "local" ? REMOTE : LOCAL_NODE;
  setCurrentNode(start);
  item(REMOTE).online = c.online;
  try {
    await using screen = await render(
      <>
        <Where />
        <NodesPage />
      </>,
      { path: `/nodes?node=${c.wanted}` },
    );
    const where = () => screen.container.querySelector("output")?.textContent;
    await expect.poll(where).toBe(c.path);
    expect(currentNode.get()).toBe(c.node || start);
  } finally {
    setCurrentNode(LOCAL_NODE);
  }
});
