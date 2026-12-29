import { useQuery } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import "@/api/http";
import { listJobs } from "@/api/gen";
import { render } from "../../test/render";
import { currentNode, LOCAL_NODE, NODE_HEADER, setCurrentNode, useNode } from "./node";
import { useSwitchNode } from "./nodeSwitch";

const seen: string[] = [];

function Probe({ node }: { node: string }) {
  const data = useQuery({
    queryKey: ["probe"],
    queryFn: async () => {
      const asked = currentNode.get();
      await new Promise((r) => setTimeout(r, 20));
      return asked;
    },
    staleTime: Infinity,
  });
  if (data.data) seen.push(`${node}:${data.data}`);
  return <p>{data.data ?? "…"}</p>;
}

function Sites({ node }: { node: string }) {
  const jobs = useQuery({
    queryKey: ["probe"],
    queryFn: async () => (await listJobs()).data.items.map((j) => j.kind).join(),
    staleTime: Infinity,
  });
  if (jobs.data) seen.push(`${node}:${jobs.data}`);
  return <p>{jobs.data ?? "…"}</p>;
}

function Shell({ probe: Probe }: { probe: typeof Sites }) {
  const node = useNode();
  const switchNode = useSwitchNode();
  return (
    <>
      <button onClick={() => void switchNode("n2")}>switch</button>
      <Probe key={node} node={node} />
    </>
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
});

describe("useSwitchNode", () => {
  it("never shows data of the previous node under the new one", async () => {
    await using screen = await render(<Shell probe={Probe} />);
    await expect.element(screen.getByText(LOCAL_NODE)).toBeVisible();
    seen.length = 0;
    await userEvent.click(screen.getByRole("button", { name: "switch" }));
    await expect.element(screen.getByText("n2")).toBeVisible();
    expect(seen.filter((s) => s.startsWith("n2:") && s !== "n2:n2")).toEqual([]);
  });

  it("loads the new node while a request to the previous one still runs", async () => {
    let old: (() => void) | undefined;
    vi.stubGlobal("fetch", (req: Request) => {
      const node = req.headers.get(NODE_HEADER) ?? LOCAL_NODE;
      const reply = () => Response.json({ items: [{ id: node, kind: `jobs of ${node}` }] });
      if (node === "n2") return Promise.resolve(reply());
      return new Promise<Response>((resolve) => (old = () => resolve(reply())));
    });
    await using screen = await render(<Shell probe={Sites} />);
    await vi.waitFor(() => expect(old).toBeDefined());
    seen.length = 0;
    await userEvent.click(screen.getByRole("button", { name: "switch" }));
    await expect.element(screen.getByText("jobs of n2")).toBeVisible();
    old!();
    await new Promise((r) => setTimeout(r, 50));
    expect(new Set(seen)).toEqual(new Set(["n2:jobs of n2"]));
  });
});
