import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent, type Locator } from "vite-plus/test/browser";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  getAgent,
  getNodeEndpoint,
  type AgentStatus,
  type NodeEndpointStatus,
  type NodeItem,
} from "@/api/gen";
import { render } from "../../../test/render";
import { LOCAL_NODE, setCurrentNode } from "@/composables/node";
import AddNodeSheet from "./AddNodeSheet";
import AgentSheet from "./AgentSheet";
import EndpointSheet from "./EndpointSheet";

const NODE = "01a1d000-0000-7000-8000-000000000002";
const CTL = "01a1d000-0000-7000-8000-0000000000c1";

let endpoint: NodeEndpointStatus;
let agent: AgentStatus;
let nodes: NodeItem[];
let sent: { path: string; method: string; body: unknown }[];

const host = {
  hostname: "edge",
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
};

function remote(name: string, online: boolean, last_seen?: string): NodeItem {
  return {
    id: NODE,
    name,
    remote: true,
    online,
    last_seen,
    created_at: "2026-11-01T00:00:00Z",
    host,
    runtimes: [],
  };
}

function json(body: unknown, status = 200) {
  return Response.json(body, {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });
}

let ifaceNodes: (string | null)[] = [];

beforeEach(() => {
  sent = [];
  nodes = [];
  endpoint = { enabled: false, port: 42010, listening: false, fingerprint: "cd".repeat(32) };
  agent = { fingerprint: "ab".repeat(32), controllers: [] };
  ifaceNodes = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "GET") {
      if (path === "/nodes/endpoint") return json(endpoint);
      if (path === "/nodes") return json({ items: nodes });
      if (path === "/agent") return json(agent);
      if (path === "/system/interfaces") {
        ifaceNodes.push(input.headers.get("X-Ingrest-Node"));
        return json({
          items: [
            {
              name: "eth0",
              kind: "physical",
              up: true,
              addresses: [
                { address: "203.0.113.7", family: "ipv4" },
                { address: "2001:db8::7", family: "ipv6" },
              ],
            },
            {
              name: "lo",
              kind: "loopback",
              up: true,
              addresses: [{ address: "127.0.0.1", family: "ipv4" }],
            },
            {
              name: "wg0",
              kind: "wireguard",
              up: false,
              addresses: [{ address: "10.8.0.1", family: "ipv4" }],
            },
          ],
        });
      }
      return json({});
    }
    const body = await input.json().catch(() => ({}));
    sent.push({ path, method: input.method, body });
    if (path === "/nodes/endpoint") {
      const b = body as { enabled: boolean; port: number; host: string };
      if (b.port < 1024)
        return json(
          {
            status: 400,
            detail: "port: use 1024 to 65535",
            errors: [{ location: "body.port", message: "use 1024 to 65535" }],
          },
          400,
        );
      endpoint = {
        ...endpoint,
        ...b,
        listening: b.enabled,
        address: b.enabled ? `${b.host || "203.0.113.7"}:${b.port}` : undefined,
      };
      return json(endpoint);
    }
    if (path === "/nodes/join-codes") {
      const b = body as { name?: string; node_id?: string };
      if (b.name === "local")
        return json(
          {
            status: 400,
            detail: "name: this name is reserved for the panel itself",
            errors: [
              { location: "body.name", message: "this name is reserved for the panel itself" },
            ],
          },
          400,
        );
      return json({
        code: "igj_testcode",
        address: endpoint.address,
        name: b.node_id ? nodes.find((n) => n.id === b.node_id)?.name : b.name,
        expires_at: "2026-11-11T12:00:00Z",
      });
    }
    if (path === "/agent/controllers") {
      if ((body as { code: string }).code !== "igj_good")
        return json({ status: 400, detail: "join code expired or already used" }, 400);
      const c = {
        id: CTL,
        name: "main",
        address: "203.0.113.7:42010",
        fingerprint: "cd".repeat(32),
        created_at: "2026-11-11T11:00:00Z",
        connected: false,
        outdated: false,
      };
      agent = { ...agent, controllers: [c] };
      return json(c);
    }
    if (path === `/agent/controllers/${CTL}`) {
      agent = { ...agent, controllers: [] };
      return new Response(null, { status: 204 });
    }
    return json({});
  });
});
afterEach(() => vi.unstubAllGlobals());

async function click(l: Locator) {
  await expect.element(l).toBeVisible();
  await l.click();
}

function sheets() {
  return document.querySelectorAll("[role=dialog]:not([data-slot=toast])").length;
}

function footerHeights() {
  return [...document.querySelectorAll<HTMLElement>("[data-slot=sheet-footer] button")].map(
    (b) => b.getBoundingClientRect().height,
  );
}

function noOverflow() {
  const body = document.querySelector<HTMLElement>("[data-slot=sheet-content]");
  return !!body && body.scrollWidth <= body.clientWidth;
}

function AddHarness({ reconnect }: { reconnect?: NodeItem }) {
  const [open, setOpen] = useState(true);
  const ep = useQuery({
    queryKey: ["node-endpoint"],
    queryFn: async () => (await getNodeEndpoint()).data,
  });
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        reopen
      </button>
      <AddNodeSheet
        open={open}
        onOpenChange={setOpen}
        node={reconnect}
        endpoint={ep.data}
        onEndpoint={() => void ep.refetch()}
      />
    </>
  );
}

function AgentHarness() {
  const [open, setOpen] = useState(true);
  const st = useQuery({ queryKey: ["agent"], queryFn: async () => (await getAgent()).data });
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        reopen
      </button>
      <AgentSheet
        open={open}
        onOpenChange={setOpen}
        status={st.data}
        onChanged={() => void st.refetch()}
      />
    </>
  );
}

describe("add node", () => {
  it("turns the endpoint on, creates a code, waits for the node and resets on reopen", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<AddHarness />);
    await expect
      .element(screen.getByText("The node endpoint is off", { exact: false }))
      .toBeVisible();
    expect(sheets()).toBe(1);
    expect(footerHeights()).toEqual([32, 32]);
    await userEvent.fill(screen.getByLabelText("Name"), "edge-01");
    await expect.element(screen.getByRole("button", { name: "Create join code" })).toBeDisabled();

    await click(screen.getByRole("button", { name: "Turn on" }));
    await expect
      .poll(() => sent.at(-1))
      .toEqual({
        path: "/nodes/endpoint",
        method: "PUT",
        body: { enabled: true, port: 42010 },
      });
    await expect.element(screen.getByText("203.0.113.7:42010")).toBeVisible();
    expect(document.body.textContent).not.toContain("The node endpoint is off");
    await expect.element(screen.getByLabelText("Name")).toHaveValue("edge-01");

    await userEvent.fill(screen.getByLabelText("Name"), "local");
    await screen.getByLabelText("Name").click();
    await userEvent.keyboard("{Enter}");
    await expect
      .element(screen.getByText("this name is reserved for the panel itself"))
      .toBeVisible();
    expect(sheets()).toBe(1);

    await userEvent.fill(screen.getByLabelText("Name"), "edge-02");
    await userEvent.keyboard("{Enter}");
    await expect.poll(() => sent.at(-1)?.body).toEqual({ name: "edge-02" });
    await expect.element(screen.getByText("Join code for edge-02")).toBeVisible();
    await expect
      .element(screen.getByText("ingrest node join igj_testcode", { exact: false }))
      .toBeVisible();
    await expect.element(screen.getByText("Waiting for the node to connect…")).toBeVisible();
    expect(sheets()).toBe(1);
    expect(footerHeights()).toEqual([32]);
    expect(noOverflow()).toBe(true);

    nodes = [remote("edge-02", true, "2026-11-11T11:01:00Z")];
    await expect
      .poll(() => document.body.textContent, { timeout: 8000 })
      .toContain("Node edge-02 connected");
    expect(document.body.textContent).not.toContain("Waiting for the node");

    await click(page.elementLocator(document.querySelector("[data-slot=sheet-footer] button")!));
    await expect.element(screen.getByRole("dialog")).not.toBeInTheDocument();
    await click(screen.getByRole("button", { name: "reopen" }));
    await expect.element(screen.getByLabelText("Name")).toHaveValue("");
    expect(document.body.textContent).not.toContain("igj_testcode");
  });

  it("reconnects an existing node by id and spots its next connection", async () => {
    await page.viewport(400, 800);
    endpoint = { ...endpoint, enabled: true, listening: true, address: "203.0.113.7:42010" };
    nodes = [remote("edge-03", false, "2026-11-10T10:00:00Z")];
    await using screen = await render(<AddHarness reconnect={nodes[0]} />);
    await expect.element(screen.getByText("Reconnect edge-03")).toBeVisible();
    expect(document.querySelector("#node-name")).toBeNull();
    await click(screen.getByRole("button", { name: "Create join code" }));
    await expect.poll(() => sent.at(-1)?.body).toEqual({ node_id: NODE });
    await expect.element(screen.getByText("Reconnect code for edge-03")).toBeVisible();
    expect(noOverflow()).toBe(true);

    nodes = [remote("edge-03", false, "2026-11-10T10:00:00Z")];
    await new Promise((r) => setTimeout(r, 3500));
    expect(document.body.textContent).toContain("Waiting for the node");
    nodes = [remote("edge-03", true, "2026-11-11T11:05:00Z")];
    await expect
      .poll(() => document.body.textContent, { timeout: 8000 })
      .toContain("Node edge-03 connected");
  });
});

describe("reconnect an online node", () => {
  it("confirms only a new connection, never a health check", async () => {
    await page.viewport(1440, 900);
    endpoint = { ...endpoint, enabled: true, listening: true, address: "203.0.113.7:42010" };
    const fp = "ee".repeat(32);
    const at = (seen: string, since: string): NodeItem => ({
      ...remote("edge-04", true, seen),
      fingerprint: fp,
      connected_at: since,
    });
    nodes = [at("2026-11-11T11:00:00Z", "2026-11-11T09:00:00Z")];
    await using screen = await render(<AddHarness reconnect={nodes[0]} />);
    await click(screen.getByRole("button", { name: "Create join code" }));
    await expect.element(screen.getByText("Waiting for the node to connect…")).toBeVisible();
    nodes = [at("2026-11-11T11:00:30Z", "2026-11-11T09:00:00Z")];
    await new Promise((r) => setTimeout(r, 3500));
    expect(document.body.textContent).not.toContain("Node edge-04 connected");
    nodes = [at("2026-11-11T11:01:00Z", "2026-11-11T11:01:00Z")];
    await expect
      .poll(() => document.body.textContent, { timeout: 8000 })
      .toContain("Node edge-04 connected");
  });
});

describe("endpoint sheet", () => {
  it("suggests the controller's own addresses for the host, even with another node chosen", async () => {
    await page.viewport(1440, 900);
    setCurrentNode("n2");
    try {
      await using screen = await render(<EndpointSheet open status={endpoint} nodes={0} />);
      const host = screen.getByLabelText("Host");
      await userEvent.click(host);
      await expect
        .poll(() =>
          page
            .getByRole("option")
            .elements()
            .map((o) => o.textContent),
        )
        .toEqual(["203.0.113.7eth0", "2001:db8::7eth0"]);
      expect(ifaceNodes).toEqual(["local"]);
      await userEvent.click(page.getByRole("option", { name: /2001:db8::7/ }));
      await expect.element(host).toHaveValue("2001:db8::7");
      await userEvent.fill(host, "panel.example.com");
      await expect.element(host).toHaveValue("panel.example.com");
    } finally {
      setCurrentNode(LOCAL_NODE);
    }
  });

  it("shows field errors under the field and saves host and port", async () => {
    await page.viewport(1440, 900);
    endpoint = { ...endpoint, enabled: true, listening: true, address: "203.0.113.7:42010" };
    const saved: NodeEndpointStatus[] = [];
    await using screen = await render(
      <EndpointSheet open status={endpoint} nodes={2} onSaved={(s) => saved.push(s)} />,
    );
    await expect.element(screen.getByText("Listening")).toBeVisible();
    await expect.element(screen.getByLabelText("Port")).toHaveValue("42010");
    expect(footerHeights()).toEqual([32, 32]);
    expect(document.body.textContent).not.toContain("keep connecting");
    await userEvent.fill(screen.getByLabelText("Port"), "4201O");
    await userEvent.keyboard("{Enter}");
    await expect.element(screen.getByText("Use a number from 1024 to 65535")).toBeVisible();
    expect(sent).toEqual([]);
    await userEvent.fill(screen.getByLabelText("Port"), "80");
    await expect
      .element(
        screen.getByText("2 nodes that joined before keep connecting to 203.0.113.7:42010", {
          exact: false,
        }),
      )
      .toBeVisible();
    await userEvent.keyboard("{Enter}");
    await expect.element(screen.getByText("use 1024 to 65535")).toBeVisible();
    expect(saved).toEqual([]);
    await userEvent.fill(screen.getByLabelText("Port"), "42011");
    await userEvent.fill(screen.getByLabelText("Host"), "panel.example.com");
    await userEvent.keyboard("{Enter}");
    await expect.poll(() => saved.length).toBe(1);
    expect(sent.at(-1)?.body).toEqual({ enabled: true, port: 42011, host: "panel.example.com" });
    expect(saved[0].address).toBe("panel.example.com:42011");
  });
});

describe("agent sheet", () => {
  it("joins with a code inside the sheet, lists the controller and revokes it", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<AgentHarness />);
    await expect.element(screen.getByText("This server as a node")).toBeVisible();
    await expect.element(screen.getByText("None yet", { exact: false })).toBeVisible();

    await click(screen.getByRole("button", { name: "Connect", exact: true }));
    await expect.element(screen.getByText("Connect to a controller")).toBeVisible();
    expect(sheets()).toBe(1);
    expect(footerHeights()).toEqual([32, 32]);
    await expect.poll(() => document.activeElement?.id).toBe("agent-code");
    await userEvent.fill(screen.getByLabelText("Join code"), "igj_old");
    await userEvent.keyboard("{Enter}");
    await expect.element(screen.getByText("join code expired or already used")).toBeVisible();
    expect(sheets()).toBe(1);

    await userEvent.fill(screen.getByLabelText("Join code"), "igj_good");
    await userEvent.keyboard("{Enter}");
    await expect.poll(() => sent.at(-1)?.body).toEqual({ code: "igj_good" });
    await expect.element(screen.getByText("This server as a node")).toBeVisible();
    await expect.element(screen.getByText("203.0.113.7:42010")).toBeVisible();
    await expect.element(screen.getByText("Connecting…")).toBeVisible();

    agent = {
      ...agent,
      controllers: [
        { ...agent.controllers[0], connected: false, error: "dial tcp: connection refused" },
      ],
    };
    await screen.client.refetchQueries({ queryKey: ["agent"] });
    await expect.element(screen.getByText("dial tcp: connection refused")).toBeVisible();

    const outdated = () =>
      document.querySelector("[data-slot=controller-outdated]")?.textContent ?? null;
    expect(outdated()).toBeNull();
    for (const [name, patch, want] of [
      [
        "release before levels",
        { outdated: true, api_level: 0, version: undefined },
        "Runs an older release",
      ],
      ["older release", { outdated: true, api_level: 0, version: "0.2.0" }, "Runs 0.2.0"],
      ["updated", { outdated: false, api_level: 1, version: "0.3.0" }, null],
    ] as const) {
      agent = { ...agent, controllers: [{ ...agent.controllers[0]!, ...patch }] };
      await screen.client.refetchQueries({ queryKey: ["agent"] });
      await vi.waitFor(() =>
        expect(outdated(), name).toEqual(want ? expect.stringContaining(want) : null),
      );
    }

    await click(screen.getByRole("button", { name: "Revoke" }));
    await click(screen.getByRole("alertdialog").getByRole("button", { name: "Revoke" }));
    await expect.poll(() => sent.at(-1)?.method).toBe("DELETE");
    await expect.element(screen.getByText("None yet", { exact: false })).toBeVisible();

    await click(screen.getByRole("button", { name: "Connect", exact: true }));
    await userEvent.keyboard("{Escape}");
    await expect.element(screen.getByRole("dialog")).not.toBeInTheDocument();
    await click(screen.getByRole("button", { name: "reopen" }));
    await expect.element(screen.getByText("This server as a node")).toBeVisible();
    expect(sheets()).toBe(1);
  });
});
