import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useEffect } from "react";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import type { NodeItem } from "@/api/gen";
import { SidebarProvider } from "@/components/ui/sidebar";
import { setCurrentNode, LOCAL_NODE } from "@/composables/node";
import { usePanelTitle } from "@/composables/nodeSwitch";
import { act, render } from "../../../test/render";
import NodeSwitcher from "./NodeSwitcher";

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
let client: QueryClient;

beforeEach(() => {
  nodes = [
    {
      id: LOCAL_NODE,
      name: "local",
      remote: false,
      online: true,
      created_at: "2026-11-01T00:00:00Z",
      version: "0.1.2-dev.56.gcb2850fc-with-a-long-tail",
      host: host("rosy-pezzottaite28106"),
      runtimes: [],
    },
    {
      id: REMOTE,
      name: "vm237",
      remote: true,
      online: false,
      error: "the agent of this node is not connected to the controller right now",
      created_at: "2026-11-01T00:00:00Z",
      host: host("vm237"),
      runtimes: [],
    },
  ];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    const body = path === "/nodes" ? { items: nodes } : nodes.find((n) => path.endsWith(n.id));
    return Response.json(body ?? {}, { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(async () => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
  await page.viewport(1440, 900);
});

function Title({ onClient }: { onClient: (c: QueryClient) => void }) {
  const qc = useQueryClient();
  useEffect(() => onClient(qc), [qc, onClient]);
  usePanelTitle();
  return null;
}

const rename = async (name: string) => {
  nodes[0] = { ...nodes[0]!, name };
  await act(() => client.invalidateQueries({ queryKey: ["nodes"] }));
};

it("keeps the menu heading on one line next to a long version", async () => {
  await using screen = await render(
    <SidebarProvider>
      <div className="w-60">
        <NodeSwitcher />
      </div>
    </SidebarProvider>,
  );
  await screen.getByRole("button", { name: "rosy-pezzottaite28106" }).click();
  const layout = () => {
    const version = document.querySelector<HTMLElement>("[data-slot=node-version]");
    const label = version?.parentElement;
    const heading = label?.firstElementChild;
    if (!version || !label || !heading) return null;
    const v = version.getBoundingClientRect();
    const h = heading.getBoundingClientRect();
    return {
      heading: heading.textContent,
      apart: h.right <= v.left,
      inside: v.right <= label.getBoundingClientRect().right,
      oneLine: h.height === v.height,
      clipped: version.scrollWidth > version.clientWidth,
    };
  };
  await expect
    .poll(layout)
    .toEqual({ heading: "Nodes", apart: true, inside: true, oneLine: true, clipped: true });
  const version = document.querySelector<HTMLElement>("[data-slot=node-version]")!;
  expect(version.title).toBe("ingrest 0.1.2-dev.56.gcb2850fc-with-a-long-tail");
});

it("titles the browser tab with this panel's name", async () => {
  const screen = await render(
    <Title
      onClient={(c) => {
        client = c;
      }}
    />,
  );
  await expect.poll(() => document.title).toBe("rosy-pezzottaite28106");
  await rename("Prod panel");
  await expect.poll(() => document.title).toBe("Prod panel");
  setCurrentNode(REMOTE);
  await act(() => client.invalidateQueries());
  expect(document.title).toBe("Prod panel");
  await rename("local");
  await expect.poll(() => document.title).toBe("rosy-pezzottaite28106");
  await screen[Symbol.asyncDispose]();
  expect(document.title).toBe("Ingrest");
});
